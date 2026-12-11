package prune

import (
	"fmt"
	"strings"

	"github.com/e-aleixandre/moa/pkg/core"
)

// elidePointer stands in for the note on every result of an elided unit but
// its first.
const elidePointer = "see the note on the first result of this step"

// Plan turns a validated call into the substitutions the session stores.
// msgs, us and a are the ones given to Validate, res its result. Every
// message in a folded span or elided unit needs a MsgID.
//
// historyAvailable says whether the model can read the literal messages back
// (the history tool); when it cannot, the notes do not promise it.
//
// Folds are never allowed to contain user units (ForbidFoldAcrossUser, which
// Validate enforces for V15), so a fold replaces its whole span.
func Plan(msgs []core.AgentMessage, us []Unit, a ApplyArgs, res Result, pruneID string, historyAvailable bool) core.PruneSpec {
	idx := map[string]int{}
	for i, u := range us {
		idx[u.ID] = i
	}
	var spec core.PruneSpec
	for fi, f := range a.Folds {
		s, e := idx[f.From], idx[f.To]
		tok := 0
		for k := s; k <= e; k++ {
			if q, ok := res.InFold[us[k].ID]; ok && q == fi && !us[k].Human {
				tok += us[k].Tok
			}
		}
		text := fmt.Sprintf("[Pruned by you: units %s–%s (%s → %s), ~%s tokens. Your note:]\n%s", f.From, f.To, us[s].TS, us[e].TS, fmtK(tok), f.Note)
		if len(f.BookRefs) > 0 {
			text += "\n[book: " + strings.Join(f.BookRefs, ", ") + "]"
		}
		if historyAvailable {
			text += "\n[The literal messages stay in history.]"
		}
		// The endpoints are found again by MsgID after a reload, so they
		// must be messages the tree rebuilds; live-only ones at the edges
		// stay outside the fold. A span with none cannot be replayed.
		first, last := us[s].Start, us[e].End-1
		for first <= last && !core.RebuiltOnReload(msgs[first]) {
			first++
		}
		for last >= first && !core.RebuiltOnReload(msgs[last]) {
			last--
		}
		if first > last {
			continue
		}
		spec.Folds = append(spec.Folds, core.PruneFold{
			FromMsgID: msgs[first].MsgID,
			ToMsgID:   msgs[last].MsgID,
			NoteMsgID: fmt.Sprintf("prune-%s-f%d", pruneID, fi),
			Text:      text,
			Timestamp: msgs[last].Timestamp,
		})
	}
	for _, u := range us {
		note := res.Elide[u.ID]
		if note == "" {
			continue
		}
		unitTok := rawTok(msgs[u.Start:u.End])
		// The note describes the whole unit, so only its first result carries
		// it; the others point there instead of repeating it.
		first := true
		for k := u.Start; k < u.End; k++ {
			m := msgs[k]
			if m.Role != "tool_result" {
				continue
			}
			tok := fmtK(int(float64(core.EstimateTokens(m.Message)) * float64(u.Tok) / float64(max(1, unitTok))))
			text := fmt.Sprintf("[Output pruned by you (~%s tokens): ", tok)
			if first {
				text += note
			} else {
				text += elidePointer
			}
			if historyAvailable {
				text += ". Full output in history"
			}
			first = false
			spec.Elides = append(spec.Elides, core.PruneElide{MsgID: m.MsgID, Text: text + "]"})
		}
	}
	return spec
}
