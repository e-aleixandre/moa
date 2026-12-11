package prune

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/e-aleixandre/moa/pkg/core"
)

// Fold is one range the model folds into a note.
type Fold struct {
	Range    string   `json:"range,omitempty"`
	From     string   `json:"from"`
	To       string   `json:"to"`
	Note     string   `json:"note"`
	BookRefs []string `json:"book_refs"`
}

// Elide replaces the tool outputs of one unit with a note.
type Elide struct {
	Unit string `json:"unit"`
	Note string `json:"note"`
}

// ApplyArgs are the arguments of a prune tool call.
type ApplyArgs struct {
	Action   string   `json:"action"`
	Folds    []Fold   `json:"folds"`
	Elide    []Elide  `json:"elide"`
	DropUser []string `json:"drop_user"`
}

// ParseArgs decodes the arguments of a prune tool call.
func ParseArgs(args map[string]any) (ApplyArgs, error) {
	var a ApplyArgs
	b, err := json.Marshal(args)
	if err != nil {
		return a, err
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return ApplyArgs{}, err
	}
	return a, nil
}

// Result is what Validate found out. Codes has one rule code per rejection,
// in the order of the messages (empty when the call is valid).
type Result struct {
	InFold map[string]int    // unit id -> index of the fold that contains it
	Drop   map[string]bool   // user units dropped (only for variants that allow it)
	Elide  map[string]string // unit id -> elide note
	After  int               // estimated tokens left after applying
	Codes  []string
}

func inFoldHas(m map[string]int, id string) bool { _, ok := m[id]; return ok }

func userStateEcho(v Variant) bool {
	return v.UserRefPolicy == "forbid_all" && v.ForbidUserStateEcho
}

// Validate checks args against every rule. On rejection the error text is
// what the model reads ("prune rejected:\n- ...") and Result.Codes names the
// rule of each line. args must already have its ranges resolved.
func Validate(msgs []core.AgentMessage, us []Unit, a ApplyArgs, v Variant, texts map[string]string) (Result, error) {
	idx := map[string]int{}
	for i, u := range us {
		idx[u.ID] = i
	}
	inFold := map[string]int{}
	var errs []issue
	fail := func(code, msg string) { errs = append(errs, issue{code, msg}) }
	failAll := func(prefix string, is []issue) {
		for _, q := range is {
			fail(q.code, prefix+q.msg)
		}
	}
	for fi, f := range a.Folds {
		s, ok1 := idx[f.From]
		e, ok2 := idx[f.To]
		if !ok1 || !ok2 || s > e {
			fail("bad_range", fmt.Sprintf("fold %d: bad range %s..%s", fi, f.From, f.To))
			continue
		}
		if strings.TrimSpace(f.Note) == "" {
			fail("empty_note", fmt.Sprintf("fold %d: empty note", fi))
		}
		nUnits, foldTok := e-s+1, 0
		for k := s; k <= e; k++ {
			if !us[k].Human {
				foldTok += us[k].Tok
			}
		}
		if v.ForbidFoldAcrossUser {
			for k := s; k <= e; k++ {
				if us[k].Human {
					fail("cross_user", fmt.Sprintf("fold %s..%s crosses user unit %s; split the fold before and after %s so user messages remain outside folds.", f.From, f.To, us[k].ID, us[k].ID))
					break
				}
			}
		}
		if v.MinFoldUnits > 0 && nUnits < v.MinFoldUnits {
			fail("min_units", fmt.Sprintf("fold %d (%s..%s) spans %d units; the minimum is %d", fi, f.From, f.To, nUnits, v.MinFoldUnits))
		}
		if v.MaxFoldUnits > 0 && nUnits > v.MaxFoldUnits {
			fail("max_units", fmt.Sprintf("fold %d (%s..%s) spans %d units; the maximum is %d — split it", fi, f.From, f.To, nUnits, v.MaxFoldUnits))
		}
		// MaxFoldTokens splits long spans into notes of a manageable size.
		// A single unit cannot be split: FoldRanges offers one over the limit
		// as a range of its own, so its fold is accepted (the note floor
		// still applies) instead of asking for an impossible split.
		if v.MaxFoldTokens > 0 && foldTok > v.MaxFoldTokens && nUnits > 1 {
			fail("max_fold", fmt.Sprintf("fold %d (%s..%s) folds ~%s tokens; the maximum per note is %s — split it", fi, f.From, f.To, fmtK(foldTok), fmtK(v.MaxFoldTokens)))
		}
		if need := minNoteChars(foldTok, v); need > 0 {
			if len([]rune(f.Note)) < need {
				fail("min_chars", fmt.Sprintf("fold %d (%s..%s) folds ~%s tokens into a %d-character note; it needs at least %d characters (keep the facts, ids, figures and changes)", fi, f.From, f.To, fmtK(foldTok), len([]rune(f.Note)), need))
			}
		}
		prefix := fmt.Sprintf("fold %d: ", fi)
		failAll(prefix, checkUserRefs(f.Note, texts, v.UserRefPolicy))
		if userStateEcho(v) {
			failAll(prefix, checkUserStateEcho(f.Note, adjUserText(us, s, e, texts)))
		}
		if v.LiteralUserQuotes {
			failAll(prefix, checkQuotes(f.Note, us, texts, v.UserRefPolicy))
		}
		// Not in the experiment: a fold must not cut a tool call from its
		// result. Units are built so this never fires.
		if !core.FoldBalanced(msgs, us[s].Start, us[e].End-1) {
			fail("unbalanced", fmt.Sprintf("fold %d (%s..%s) would separate a tool call from its result", fi, f.From, f.To))
		}
		for k := s; k <= e; k++ {
			if p, ok := inFold[us[k].ID]; ok {
				fail("overlap", fmt.Sprintf("fold %d overlaps fold %d at %s", fi, p, us[k].ID))
				break
			}
			if us[k].Protected == "open-turn" || us[k].Protected == "human-answer" {
				fail("protected", fmt.Sprintf("fold %d includes %s, which is PROTECTED (%s)", fi, us[k].ID, strings.Replace(us[k].Protected, "-", " ", 1)))
				break
			}
			inFold[us[k].ID] = fi
		}
	}
	if v.MinFolds > 0 && len(a.Folds) < v.MinFolds {
		fail("min_folds", fmt.Sprintf("%d folds; at least %d are required", len(a.Folds), v.MinFolds))
	}
	if v.MaxFolds > 0 && len(a.Folds) > v.MaxFolds {
		fail("max_folds", fmt.Sprintf("%d folds; at most %d are allowed", len(a.Folds), v.MaxFolds))
	}
	if !v.AllowDropUser && len(a.DropUser) > 0 {
		fail("drop_user", "drop_user is not allowed in this session")
	}
	if !v.AllowElide && len(a.Elide) > 0 {
		fail("elide", "elide is not allowed in this session")
	}
	drop := map[string]bool{}
	for _, id := range a.DropUser {
		k, ok := idx[id]
		switch {
		case !ok:
			fail("drop_user", "drop_user: unknown unit "+id)
		case !us[k].Human:
			fail("drop_user", "drop_user: "+id+" is not a USER unit (fold it instead)")
		case us[k].Protected != "":
			fail("drop_user", "drop_user: "+id+" is PROTECTED ("+us[k].Protected+") and cannot be removed")
		default:
			drop[id] = true
		}
	}
	elide := map[string]string{}
	for _, el := range a.Elide {
		k, ok := idx[el.Unit]
		switch {
		case !ok:
			fail("elide", "elide: unknown unit "+el.Unit)
		case !us[k].HasOutput:
			fail("elide", "elide: "+el.Unit+" has no tool output")
		case us[k].Protected != "" && (us[k].Protected != "open-turn" || !v.AllowElideOpenTurn):
			fail("elide", "elide: "+el.Unit+" is PROTECTED")
		default:
			if _, f := inFold[el.Unit]; f {
				fail("elide", "elide: "+el.Unit+" is already inside a fold")
			} else {
				elide[el.Unit] = el.Note
				prefix := "elide " + el.Unit + ": "
				failAll(prefix, checkUserRefs(el.Note, texts, v.UserRefPolicy))
				if userStateEcho(v) {
					failAll(prefix, checkUserStateEcho(el.Note, adjUserText(us, k, k, texts)))
				}
				if v.LiteralUserQuotes {
					failAll(prefix, checkQuotes(el.Note, us, texts, v.UserRefPolicy))
				}
			}
		}
	}
	before, after := 0, 0
	for _, u := range us {
		before += u.Tok
		switch {
		case drop[u.ID]:
			after += 30
		case inFoldHas(inFold, u.ID):
			if u.Human {
				after += u.Tok
			}
		case elide[u.ID] != "":
			after += u.Tok - u.OutTok + 40
		default:
			after += u.Tok
		}
	}
	// Per-fold header overhead, calibrated against count_tokens.
	perFold := 40
	if v.MaxKeepAdditiveFloor > 0 {
		perFold = 65
	}
	for _, f := range a.Folds {
		after += len(f.Note)/4 + perFold
	}
	for _, n := range elide {
		after += len(n) / 4
	}
	if len(errs) == 0 && float64(after) > float64(before)*v.MaxKeepRatio {
		fail("ratio", fmt.Sprintf("the result would keep ~%s of ~%s tokens (%.0f%%); the goal is at most %.0f%%. Prune more.", fmtK(after), fmtK(before), 100*float64(after)/float64(before), v.MaxKeepRatio*100))
	}
	if len(errs) == 0 && v.MinKeepRatio > 0 && float64(after) < float64(before)*v.MinKeepRatio {
		fail("min_ratio", fmt.Sprintf("the result would keep only ~%s of ~%s tokens (%.0f%%); keep at least %.0f%%. Prune less, or write fuller notes.", fmtK(after), fmtK(before), 100*float64(after)/float64(before), v.MinKeepRatio*100))
	}
	if c := Ceiling(us, v); len(errs) == 0 && c > 0 && after > c {
		fail("ceiling", fmt.Sprintf("remaining conversation is ~%s tokens, above the ceiling (%s); fold more closed spans or elide heavy tool outputs.", fmtK(after), fmtK(c)))
	}
	res := Result{InFold: inFold, Drop: drop, Elide: elide, After: after}
	if len(errs) == 0 {
		return res, nil
	}
	msgsOut := make([]string, len(errs))
	for i, q := range errs {
		msgsOut[i] = q.msg
		res.Codes = append(res.Codes, q.code)
	}
	return res, RejectedError(msgsOut)
}
