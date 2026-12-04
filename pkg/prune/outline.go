package prune

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/e-aleixandre/moa/pkg/core"
)

// ToolName is the name of the prune tool.
const ToolName = "prune"

// ToolSpec is the definition of the prune tool, registered in every request
// of a session in prune mode so the tool list (and the prompt cache) never
// changes between a normal turn and a prune turn.
func ToolSpec() core.ToolSpec {
	return core.ToolSpec{Name: ToolName, Description: pruneDesc, Parameters: json.RawMessage(pruneSchemaRanges)}
}

// pruneSchemaRanges is the experiment's schema minus the "check" action: v15
// ran with allow_check off, so the bench never honoured it either, and a model
// that trusted the description lost an attempt to it.
const pruneSchemaRanges = `{
 "type": "object",
 "properties": {
  "action": {"type": "string", "enum": ["outline", "apply"], "description": "outline lists the units and foldable ranges again without counting as an attempt; apply prunes."},
  "folds": {"type": "array", "description": "Foldable ranges replaced by one note you write each. Name ranges only by the ids listed under FOLDABLE RANGES in the outline.", "items": {"type": "object", "properties": {
     "range": {"type": "string", "description": "A range id from FOLDABLE RANGES, e.g. R3."},
     "note": {"type": "string", "description": "Your own words: facts, ids, status, pending items, book pointers. Never quote or paraphrase the user."},
     "book_refs": {"type": "array", "items": {"type": "string"}, "description": "Book files (e.g. work/x.md) that hold what this range settled."}
    }, "required": ["range", "note"]}},
  "elide": {"type": "array", "description": "Units whose tool outputs are replaced by a short note; your text and tool calls stay.", "items": {"type": "object", "properties": {
     "unit": {"type": "string"}, "note": {"type": "string"}}, "required": ["unit", "note"]}}
 },
 "required": ["action"]
}`

// pruneDesc says only what the tool does in moa: it runs when the harness asks
// for a prune (a call at any other time is refused), it never folds or rewords
// a user message (v15: allow_drop_user off), and it does not promise history,
// which subagents do not have; the notes say it where it holds.
const pruneDesc = "Prune your own context when the harness asks for it. 'outline' lists the units and foldable ranges; 'apply' folds ranges into notes you write and elides tool outputs. The user's own messages are never folded or reworded."

// FoldRange is a precomputed span of consecutive units with no human or
// protected unit inside, at most MaxFoldTokens unless it is a single unit
// that alone exceeds it (a unit cannot be split; Validate accepts its fold).
type FoldRange struct {
	ID       string
	From, To int // unit indexes, inclusive
	Tok      int
}

// FoldRanges lists the foldable ranges of us.
func FoldRanges(us []Unit, v Variant) []FoldRange {
	var rs []FoldRange
	cur := FoldRange{From: -1}
	flush := func() {
		if cur.From >= 0 {
			cur.ID = fmt.Sprintf("R%d", len(rs)+1)
			rs = append(rs, cur)
		}
		cur = FoldRange{From: -1}
	}
	for i, u := range us {
		if u.Human || u.Protected != "" {
			flush()
			continue
		}
		if cur.From >= 0 && v.MaxFoldTokens > 0 && cur.Tok+u.Tok > v.MaxFoldTokens {
			flush()
		}
		if cur.From < 0 {
			cur.From = i
		}
		cur.To = i
		cur.Tok += u.Tok
	}
	flush()
	return rs
}

// ResolveRanges turns the range ids of a fold-by-range call into unit bounds.
// Each returned message is a rejection with code "bad_range".
func ResolveRanges(us []Unit, a *ApplyArgs, v Variant) []string {
	if !v.FoldByRange {
		return nil
	}
	byID := map[string]FoldRange{}
	for _, r := range FoldRanges(us, v) {
		byID[r.ID] = r
	}
	var errs []string
	for i := range a.Folds {
		f := &a.Folds[i]
		r, ok := byID[strings.ToUpper(strings.TrimSpace(f.Range))]
		if !ok {
			errs = append(errs, fmt.Sprintf("fold %d: range %q is not one of the FOLDABLE RANGES ids in the outline (R1..R%d); folds are given only by range id", i, f.Range, len(byID)))
			continue
		}
		f.Range = r.ID
		f.From, f.To = us[r.From].ID, us[r.To].ID
	}
	return errs
}

// RejectedError formats resolution or validation messages the way the model
// reads them.
func RejectedError(errs []string) error {
	return fmt.Errorf("prune rejected:\n- %s", strings.Join(errs, "\n- "))
}

// minNoteChars is the minimum note length for a fold of tok tokens (0 = none).
func minNoteChars(tok int, v Variant) int {
	if v.MinNoteCharsPer10K > 0 && tok >= v.MinNoteCharsMinFoldTokens {
		return tok * v.MinNoteCharsPer10K / 10000
	}
	return 0
}

// Outline is the unit listing plus, for fold-by-range variants, the ranges.
func Outline(us []Unit, v Variant) string {
	o := outlineUnits(us)
	if !v.FoldByRange {
		return o
	}
	var sb strings.Builder
	sb.WriteString(o)
	rs := FoldRanges(us, v)
	sum := 0
	for _, r := range rs {
		sum += r.Tok
	}
	all := 0
	for _, u := range us {
		all += u.Tok
	}
	fmt.Fprintf(&sb, "\nFOLDABLE RANGES (%d; ~%s in total). A fold names exactly one range id (\"range\": \"R3\"); the harness already excluded USER and PROTECTED units, so every range is valid. Remaining after the prune ≈ %s − sum(tokens of the ranges you fold) − (tool outputs you elide) + (your notes).\n", len(rs), fmtK(sum), fmtK(all))
	sb.WriteString("range | units | ~tokens | from → to (UTC)\n")
	for _, r := range rs {
		tok := fmtK(r.Tok)
		if need := minNoteChars(r.Tok, v); v.OutlineMinNoteChars && need > 0 {
			tok += fmt.Sprintf(" (min %dc)", need)
		}
		fmt.Fprintf(&sb, "%s | %s..%s (%d) | %s | %s → %s\n", r.ID, us[r.From].ID, us[r.To].ID, r.To-r.From+1, tok, us[r.From].TS, us[r.To].TS)
	}
	return sb.String()
}

func outlineUnits(us []Unit) string {
	var sb strings.Builder
	total := 0
	for _, u := range us {
		total += u.Tok
	}
	fmt.Fprintf(&sb, "prune(outline): %d units, ~%s tokens of conversation (system prompt and tools not included).\n", len(us), fmtK(total))
	sb.WriteString("cum = running total up to and including that unit; a range a..b holds cum(b) - cum(a) + tok(a) tokens.\n")
	sb.WriteString("id | time (UTC) | kind | ~tokens (tool output part) | cum ~tok | flags | preview\n")
	cum := 0
	for _, u := range us {
		cum += u.Tok
		flags := ""
		if u.Protected != "" {
			flags = "PROTECTED:" + u.Protected
		} else if u.Human {
			flags = "USER-WORDS"
		}
		tok := fmtK(u.Tok)
		if u.HasOutput {
			tok += " (" + fmtK(u.OutTok) + ")"
		}
		fmt.Fprintf(&sb, "%s | %s | %s | %s | %s | %s | %s\n", u.ID, u.TS, u.Kind, tok, fmtK(cum), flags, u.Preview)
	}
	return sb.String()
}

func aimPct(v Variant) int {
	if v.TargetAimPct > 0 {
		return v.TargetAimPct
	}
	return 85
}

// Trigger is the final user message of the prune turn. tokensBefore is the
// size of the whole context (system prompt and tools included).
func Trigger(us []Unit, tokensBefore int, v Variant) string {
	var sb strings.Builder
	sb.WriteString("<system-reminder>\n")
	// The prompt target must be the binding one: the ceiling, when lower than
	// the ratio, is what validation enforces.
	target := int(float64(tokensBefore) * v.MaxKeepRatio)
	if c := Ceiling(us, v); c > 0 && c < target {
		target = c
	}
	floor := Floor(us, v)
	kv := map[string]string{
		"TOKENS":         fmtK(tokensBefore),
		"TARGET_MAX":     fmtK(target),
		"TARGET_AIM":     fmtK(target * aimPct(v) / 100),
		"FLOOR":          fmtK(floor),
		"TARGET_MIN":     fmtK(int(float64(tokensBefore) * v.MinKeepRatio)),
		"KEEP_RECENT":    fmt.Sprint(v.KeepRecentUser),
		"MAX_FOLD":       fmtK(v.MaxFoldTokens),
		"MIN_FOLD_UNITS": fmt.Sprint(v.MinFoldUnits),
		"MAX_FOLD_UNITS": fmt.Sprint(v.MaxFoldUnits),
	}
	sb.WriteString(render(v.Intro, kv))
	sb.WriteString("\n\n")
	sb.WriteString(render(strings.TrimSpace(v.Rules), kv))
	if g := strings.TrimSpace(v.NoteGuidance); g != "" {
		sb.WriteString("\n\n" + render(g, kv))
	}
	sb.WriteString("\n\n")
	sb.WriteString(Outline(us, v))
	sb.WriteString("</system-reminder>")
	return sb.String()
}

// Floor is the conversation no valid prune can remove.
func Floor(us []Unit, v Variant) int {
	f := 0
	for _, u := range us {
		if u.Human || u.Protected != "" {
			f += u.Tok
			if !u.Human && u.Protected == "open-turn" && v.AllowElideOpenTurn && u.HasOutput {
				f -= u.OutTok
			}
		}
	}
	return f
}

// Ceiling is the largest remaining conversation validation accepts (0 = no
// ceiling). The caller can compare it with the context size to see whether a
// prune is feasible at all.
func Ceiling(us []Unit, v Variant) int {
	if v.MaxKeepAdditiveFloor > 0 {
		floor := Floor(us, v)
		foldable := 0
		for _, r := range FoldRanges(us, v) {
			foldable += r.Tok
		}
		ceil := floor + max(v.MaxKeepAdditiveFloor, foldable*v.MaxKeepFoldablePct/100)
		if v.MaxKeepTokens > 0 && ceil > v.MaxKeepTokens {
			ceil = v.MaxKeepTokens
		}
		if v.MaxKeepOverFloor > 0 && ceil < floor+v.MaxKeepOverFloor {
			ceil = floor + v.MaxKeepOverFloor
		}
		return ceil
	}
	if v.MaxKeepTokens <= 0 {
		return 0
	}
	if v.MaxKeepOverFloor > 0 {
		return max(v.MaxKeepTokens, Floor(us, v)+v.MaxKeepOverFloor)
	}
	return v.MaxKeepTokens
}
