package prune

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

// testdata/golden.json.gz is produced by the experiment's own code (the
// generator lives outside the repo) on synthetic conversations: the port must
// reproduce it byte for byte except for the explicit changes below.

type goldenApply struct {
	Name        string              `json:"name"`
	Args        ApplyArgs           `json:"args"`
	Resolve     bool                `json:"resolve"`
	ResolveErrs []string            `json:"resolve_errs"`
	Resolved    ApplyArgs           `json:"resolved"`
	Error       string              `json:"error"`
	After       int                 `json:"after"`
	ArmB        []core.AgentMessage `json:"arm_b"`
}

type goldenCase struct {
	Name       string              `json:"name"`
	Msgs       []core.AgentMessage `json:"msgs"`
	ConvTokens int                 `json:"conv_tokens"`
	Before     int                 `json:"tokens_before"`
	Keep       int                 `json:"keep_recent"`
	Units      []Unit              `json:"units"`
	Texts      map[string]string   `json:"texts"`
	Outline    string              `json:"outline"`
	Trigger    string              `json:"trigger"`
	Floor      int                 `json:"floor"`
	Ceiling    int                 `json:"ceiling"`
	Ranges     []FoldRange         `json:"ranges"`
	Applies    []goldenApply       `json:"applies"`
}

type golden struct {
	Regexps map[string]string `json:"regexps"`
	Cases   []goldenCase      `json:"cases"`
}

func loadGolden(t *testing.T) golden {
	t.Helper()
	f, err := os.Open("testdata/golden.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var g golden
	if err := json.NewDecoder(zr).Decode(&g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) < 3 {
		t.Fatalf("golden has %d cases", len(g.Cases))
	}
	return g
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestGoldenRegexps(t *testing.T) {
	g := loadGolden(t)
	port := map[string]string{
		"idQuoteRe": idQuoteRe.String(), "bareGuillRe": bareGuillRe.String(), "curlyQuoteRe": curlyQuoteRe.String(), "asciiQuoteRe": asciiQuoteRe.String(),
		"unitRefRe": unitRefRe.String(), "qidRe": qidRe.String(), "taskIDRe": taskIDRe.String(), "choiceRe": choiceRe.String(),
		"passiveOrderRe": passiveOrderRe.String(), "passiveDecisionRe": passiveDecisionRe.String(), "techContextRe": techContextRe.String(),
		"decisionLabelRe": decisionLabelRe.String(), "stateDecisionRe": stateDecisionRe.String(), "codeArtifactRe": codeArtifactRe.String(),
		"clauseSplitRe": clauseSplitRe.String(), "tokenSplitRe": tokenSplitRe.String(), "digitsRe": digitsRe.String(), "spaceRe": spaceRe.String(),
		"attribRes0": attribRes[0].String(), "attribRes1": attribRes[1].String(), "attribRes2": attribRes[2].String(),
	}
	if len(g.Regexps) != len(port) {
		t.Fatalf("golden has %d regexps, port checks %d", len(g.Regexps), len(port))
	}
	for name, want := range g.Regexps {
		got, ok := port[name]
		if !ok {
			t.Errorf("%s missing in port", name)
			continue
		}
		if name == "codeArtifactRe" {
			// The one intended deviation: IPv4 and versions are artifacts too.
			want += "|" + techValueRe
		}
		if got != want {
			t.Errorf("%s differs from the experiment:\n got %s\nwant %s", name, got, want)
		}
	}
}

func TestGoldenUnitsOutlineTrigger(t *testing.T) {
	g := loadGolden(t)
	v := V15()
	for _, c := range g.Cases {
		t.Run(c.Name, func(t *testing.T) {
			us := BuildUnits(c.Msgs, c.ConvTokens, c.Keep)
			if got, want := mustJSON(t, us), mustJSON(t, c.Units); got != want {
				t.Fatalf("units differ:\n got %s\nwant %s", got, want)
			}
			if got := Outline(us, v); got != c.Outline {
				t.Errorf("outline differs:\n got %q\nwant %q", got, c.Outline)
			}
			// The target replaces the former hard cap. Keep the user rules,
			// note guidance and outline identical to the experiment.
			got := Trigger(us, c.Before, v)
			_, suffix, ok := strings.Cut(c.Trigger, "STRICT SEPARATION")
			if !ok || !strings.HasSuffix(got, "STRICT SEPARATION"+suffix) || len(got) >= len(c.Trigger) ||
				!strings.Contains(got, "Target: ~"+fmtK(Target(us, v))) || !strings.Contains(got, "35%") || strings.Contains(got, "{{") {
				t.Errorf("unexpected prune instructions: %s", got)
			}
			if got, want := mustJSON(t, Texts(c.Msgs, us)), mustJSON(t, c.Texts); got != want {
				t.Errorf("texts differ")
			}
			if got := Floor(us, v); got != c.Floor {
				t.Errorf("floor %d, want %d", got, c.Floor)
			}
			if got := Ceiling(us, v); got != c.Ceiling {
				t.Errorf("ceiling %d, want %d", got, c.Ceiling)
			}
			if got, want := mustJSON(t, FoldRanges(us, v)), mustJSON(t, c.Ranges); got != want {
				t.Errorf("ranges differ:\n got %s\nwant %s", got, want)
			}
		})
	}
}

// normalized strips what a fold note legitimately gets from the spec instead
// of the experiment: its message id and timestamp.
func normalized(ms []core.AgentMessage) []core.AgentMessage {
	out := make([]core.AgentMessage, len(ms))
	for i, m := range ms {
		if core.IsPruneNote(m) {
			m.MsgID, m.Timestamp = "", 0
		}
		out[i] = m
	}
	return out
}

func TestGoldenApplies(t *testing.T) {
	g := loadGolden(t)
	v := V15()
	valid, rejected, resolveFail, aboveTarget := 0, 0, 0, 0
	for _, c := range g.Cases {
		us := BuildUnits(c.Msgs, c.ConvTokens, c.Keep)
		texts := Texts(c.Msgs, us)
		for _, a := range c.Applies {
			t.Run(c.Name+"/"+a.Name, func(t *testing.T) {
				args := a.Args
				args.Folds = append([]Fold(nil), a.Args.Folds...)
				if a.Resolve {
					errs := ResolveRanges(us, &args, v)
					if strings.Join(errs, "\n") != strings.Join(a.ResolveErrs, "\n") {
						t.Fatalf("resolve errors differ:\n got %q\nwant %q", errs, a.ResolveErrs)
					}
					if len(errs) > 0 {
						resolveFail++
						return
					}
				}
				if got, want := mustJSON(t, args), mustJSON(t, a.Resolved); got != want {
					t.Fatalf("resolved args differ:\n got %s\nwant %s", got, want)
				}
				res, err := Validate(c.Msgs, us, args, v, texts)
				if res.After != a.After {
					t.Errorf("after %d, want %d", res.After, a.After)
				}
				// v15 returned no projection for these otherwise valid plans.
				if strings.Contains(a.Error, "above the ceiling") {
					aboveTarget++
					if err != nil || len(res.Codes) != 0 || res.After <= c.Ceiling {
						t.Fatalf("above-target prune: after=%d, codes=%v, err=%v", res.After, res.Codes, err)
					}
					return
				}
				if a.Error != "" {
					rejected++
					// Allow the new range labels and size guidance. Check all
					// unrelated errors in the same response verbatim.
					want := strings.Split(a.Error, "\n- ")
					if err == nil || len(res.Codes) != len(want)-1 {
						t.Fatalf("want %s, got %v", a.Error, err)
					}
					got := strings.Split(err.Error(), "\n- ")
					if len(got) != len(want) {
						t.Fatalf("unexpected errors: %v", err)
					}
					for i, code := range res.Codes {
						for fi, fold := range args.Folds {
							if fold.Range != "" && strings.HasPrefix(want[i+1], fmt.Sprintf("fold %d: ", fi)) {
								want[i+1] = strings.Replace(want[i+1], fmt.Sprintf("fold %d:", fi), fold.Range+":", 1)
							}
						}
						if code == "ratio" && strings.Contains(want[i+1], "the goal is at most") {
							var total int
							for _, u := range us {
								total += u.Tok
							}
							want[i+1] = fmt.Sprintf("hard limit: 35%% of the conversation; free at least %d more tokens", res.After-total*35/100)
						}
						if (code == "empty_note" && strings.HasSuffix(want[i+1], ": empty note")) || (code == "min_chars" && strings.Contains(want[i+1], "-character note")) {
							want[i+1] = got[i+1]
						}
					}
					if err.Error() != strings.Join(want, "\n- ") {
						t.Fatalf("error differs:\n got %v\nwant %s", err, a.Error)
					}
					return
				}
				if err != nil {
					t.Fatalf("unexpected rejection: %v", err)
				}
				if len(res.Codes) != 0 {
					t.Errorf("codes on a valid call: %v", res.Codes)
				}
				valid++
				spec := Plan(c.Msgs, us, args, res, "t1", true)
				// Deliberate divergence from the experiment: the note of a unit
				// with several tool results is written once, not on each.
				for _, e := range spec.Elides {
					if strings.Contains(e.Text, elidePointer) {
						t.Skip("multi-result elide: arm B repeats the note on every result")
					}
				}
				got := normalized(core.ApplyPrune(c.Msgs, spec))
				want := normalized(a.ArmB)
				if mustJSON(t, got) != mustJSON(t, want) {
					t.Fatalf("projection differs from the experiment's arm B (%d vs %d messages)", len(got), len(want))
				}
				for i, f := range spec.Folds {
					if want := fmt.Sprintf("prune-t1-f%d", i); f.NoteMsgID != want {
						t.Errorf("note id %q, want %q", f.NoteMsgID, want)
					}
				}
				// Without a history tool the notes must not promise one.
				spec = Plan(c.Msgs, us, args, res, "t1", false)
				got = normalized(core.ApplyPrune(c.Msgs, spec))
				wantNoHist := strings.NewReplacer("\\n[The literal messages stay in history.]", "", ". Full output in history]", "]")
				var wantMsgs []core.AgentMessage
				if err := json.Unmarshal([]byte(wantNoHist.Replace(mustJSON(t, want))), &wantMsgs); err != nil {
					t.Fatal(err)
				}
				if mustJSON(t, got) != mustJSON(t, wantMsgs) {
					t.Fatalf("projection without history differs")
				}
				if strings.Contains(mustJSON(t, got), "in history") {
					t.Errorf("history promised without a history tool")
				}
			})
		}
	}
	if valid != 25 || rejected != 116 || aboveTarget != 18 || resolveFail != 3 {
		t.Fatalf("golden too thin: valid=%d rejected=%d resolveFail=%d", valid, rejected, resolveFail)
	}
	t.Logf("golden applies: valid=%d aboveTarget=%d rejected=%d resolveFail=%d", valid, aboveTarget, rejected, resolveFail)
}
