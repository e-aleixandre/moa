package agent

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/prune"
)

// Each range is separated by a user message. The last 20 are large
// enough to require a minimum note length.
func pruneTargetInput(small int) *pruneInput {
	v := prune.V15()
	v.Attempts = pruneMaxAttempts
	in := &pruneInput{variant: v, window: 500000, settings: pfSettings(true), log: slog.Default()}
	for i := range small + 20 {
		tok := 100
		if i >= small {
			tok = 20000
		}
		for _, u := range []prune.Unit{{Tok: tok, Kind: "assistant"}, {Tok: 5, Human: true, Kind: "USER"}} {
			u.Start = len(in.msgs)
			u.End = u.Start + 1
			u.ID = fmt.Sprintf("u%03d", u.End)
			msg := core.NewUserMessage("keep this request intact")
			if !u.Human {
				msg = core.Message{Role: "assistant", Content: []core.Content{core.TextContent("probe result")}}
			}
			in.msgs = append(in.msgs, core.WrapMessage(msg))
			in.units = append(in.units, u)
			in.estimate += u.Tok
		}
	}
	ensureMsgIDs(in.msgs)
	in.texts = prune.Texts(in.msgs, in.units)
	in.req.Messages = []core.Message{core.NewUserMessage(prune.Trigger(in.units, in.estimate, v))}
	return in
}

// Synthetic calls shaped like the eleven failed turns. Where rejection logs
// lacked attempt boundaries these splits are examples, not recovered replies.
// A valid over-target call ends the turn: later corrections must not run.
func TestPruneSizeTarget(t *testing.T) {
	type reply struct {
		empty, short int
		extra        string
	}
	over := reply{}
	cases := []struct {
		name    string
		replies []reply
		failure string
	}{
		{"target first", []reply{over}, ""},
		{"six short", []reply{{short: 6}, over}, ""},
		{"three short", []reply{{short: 3}, over}, ""},
		{"fifteen short", []reply{{short: 15}, over}, ""},
		{"one short", []reply{{short: 1}, over}, ""},
		{"empty and passive", []reply{{52, 2, "passive"}, over}, ""},
		{"empty and short", []reply{{39, 1, ""}, over}, ""},
		{"empty twice", []reply{{32, 4, ""}, {short: 3}, over}, ""},
		{"partial correction", []reply{{26, 6, ""}, {short: 1}, over}, ""},
		{"attribution", []reply{{0, 13, "passive"}, {0, 6, "attrib"}, {short: 6}}, "invalid"},
		{"elision", []reply{{short: 11}, {extra: "elide"}, {0, 8, "passive"}}, "invalid"},
		{"ratio", []reply{{extra: "ratio"}, {extra: "ratio"}, {extra: "ratio"}}, "invalid"},
		{"minimum gain exhausted", []reply{over, over, over}, "no_gain"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Leave two large ranges verbatim: above target but below 35%.
			in := pruneTargetInput(52)
			if tc.failure == "no_gain" {
				in.window = 40000
			}
			in.provider = &pfProvider{prune: func(n int, req core.Request) *core.Message {
				if n > len(tc.replies) {
					t.Fatal("unexpected retry")
				}
				r := tc.replies[n-1]
				var ids []string
				limit := 70
				if r.extra == "ratio" {
					limit = 60
				}
				for i := 1; i <= limit; i++ {
					ids = append(ids, fmt.Sprintf("R%d", i))
				}
				m := pfApply(ids...)
				args := m.Content[0].Arguments
				for i, f := range args["folds"].([]any) {
					fold := f.(map[string]any)
					switch {
					case i < r.empty:
						fold["note"] = ""
					case i >= 52 && i < 52+r.short:
						fold["note"] = "éé"
					case i == 52+r.short && r.extra == "passive":
						fold["note"] = "as ordered. " + pfNote
					case i == 52+r.short && r.extra == "attrib":
						fold["note"] = "el dueño. " + pfNote
					}
				}
				if r.extra == "elide" {
					args["elide"] = []any{map[string]any{"unit": "u999", "note": "irrelevant"}}
				}
				return m
			}}
			out := runPruneTurn(t.Context(), in, func(*core.Usage) {})
			tel := out.tel
			if tel.Reason != tc.failure || (out.spec == nil) != (tc.failure != "") || tel.Calls != len(tc.replies) || len(tel.AttemptDetails) != tel.Calls || tel.FreeRetries != min(1, tel.Calls-1) {
				t.Fatalf("unexpected result: %+v", tel)
			}
			if tel.TargetTokens != 20620 {
				t.Fatalf("target %d", tel.TargetTokens)
			}
			for i, a := range tel.AttemptDetails {
				r := tc.replies[i]
				want := r.empty + r.short
				if r.extra != "" {
					want++
					if !slices.Contains(a.Rejections, r.extra) {
						t.Fatalf("missing %s: %v", r.extra, a)
					}
				}
				if tc.failure == "no_gain" {
					want++
					if !slices.Contains(a.Rejections, "no_gain") {
						t.Fatal(a)
					}
				}
				if len(a.Rejections) != want || a.TokensAfterEst <= tel.TargetTokens {
					t.Fatalf("attempt %d: %+v", i, a)
				}
			}
			if out.spec != nil {
				users := 0
				for _, m := range core.ApplyPrune(in.msgs, *out.spec) {
					if m.Role == "user" && !core.IsPruneNote(m) {
						users++
						if m.Content[0].Text != "keep this request intact" {
							t.Fatal("user text changed")
						}
					}
				}
				if users != 72 {
					t.Fatalf("kept %d user messages", users)
				}
			}
			b, err := json.Marshal(tel)
			if err != nil || strings.Contains(string(b), "probe") || strings.Contains(string(b), "keep this") {
				t.Fatalf("unexpected telemetry: %s %v", b, err)
			}
		})
	}
}

// A smaller model window can make a plan that respects the 35% ratio
// insufficient. A second plan may still fit without hitting the soft target.
func TestPruneGainCorrection(t *testing.T) {
	for _, tc := range []struct {
		name     string
		first    int
		overhead int
		calls    int
	}{
		{"over target", 14, 0, 2},
		{"within target", 20, 87000, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := pruneTargetInput(0)
			in.window = 110000
			in.overhead = tc.overhead
			in.estimate += tc.overhead
			in.provider = &pfProvider{prune: func(n int, req core.Request) *core.Message {
				lim := tc.first
				if n > 1 {
					if n > tc.calls {
						t.Fatal("unexpected retry")
					}
					tr := req.Messages[len(req.Messages)-1]
					// Effective window 109000, required headroom 21800.
					deficit := 6*20000 + 20*5 + 14*(65+len(pfNote)/4) - 87200
					if !tr.IsError || !strings.Contains(tr.Content[0].Text, fmt.Sprintf("%d more tokens", deficit)) {
						t.Fatalf("wrong correction: %+v", tr)
					}
					lim = 19
				}
				var ids []string
				for i := 1; i <= lim; i++ {
					ids = append(ids, fmt.Sprintf("R%d", i))
				}
				return pfApply(ids...)
			}}
			out := runPruneTurn(t.Context(), in, func(*core.Usage) {})
			tel := out.tel
			if tel.Calls != tc.calls || tel.Attempts != 1 || tel.FreeRetries != tc.calls-1 || len(tel.AttemptDetails) != tc.calls || len(tel.Rejections) != 0 || !slices.Equal(tel.AttemptDetails[0].Rejections, []string{"no_gain"}) {
				t.Fatalf("wrong accounting: %+v", tel)
			}
			if tc.calls == 1 {
				if out.spec != nil || tel.Reason != "no_gain" || tel.AttemptDetails[0].TokensAfterEst > tel.TargetTokens {
					t.Fatalf("expected immediate fallback: %+v", tel)
				}
			} else if out.spec == nil || len(out.spec.Folds) != 19 || tel.Reason != "" || tel.TokensAfterEst <= tel.TargetTokens || tel.TokensAfterEst > 87200 {
				t.Fatalf("second plan not applied: %+v", tel)
			}
		})
	}
}
