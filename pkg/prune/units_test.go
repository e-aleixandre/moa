package prune

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
)

// toolPair is assistant(call a), result a, assistant(call b), result b.
func toolPair() ([]core.AgentMessage, []Unit) {
	mk := func(id, call string) []core.AgentMessage {
		return []core.AgentMessage{
			{Message: core.Message{MsgID: "a" + id, Role: "assistant", Content: []core.Content{{Type: "tool_call", ToolCallID: call, ToolName: "read"}}}},
			{Message: core.Message{MsgID: "r" + id, Role: "tool_result", ToolCallID: call, Content: []core.Content{core.TextContent("out")}}},
		}
	}
	return append(mk("1", "c1"), mk("2", "c2")...), nil
}

func synthUnits(toks []int, human map[int]bool, protected map[int]string) []Unit {
	var us []Unit
	for i, tok := range toks {
		us = append(us, Unit{ID: fmt.Sprintf("u%03d", i+1), Tok: tok, Human: human[i], Protected: protected[i]})
	}
	return us
}

func TestFoldRanges(t *testing.T) {
	v := V15()
	us := synthUnits(
		[]int{10000, 10000, 10000, 10000, 500, 9000, 9000, 9000, 9000, 100},
		map[int]bool{4: true},
		map[int]string{8: "recent-user", 9: "open-turn"})
	us[8].Human = true
	rs := FoldRanges(us, v)
	// 28K split: [0,1] (20K, a third would make 30K), [2,3]; human 4 breaks; [5,6,7] = 27K
	want := [][2]int{{0, 1}, {2, 3}, {5, 7}}
	if len(rs) != len(want) {
		t.Fatalf("ranges %+v, want %v", rs, want)
	}
	for i, r := range rs {
		if r.From != want[i][0] || r.To != want[i][1] || r.ID != fmt.Sprintf("R%d", i+1) {
			t.Errorf("range %d = %+v, want %v", i, r, want[i])
		}
		if r.Tok > v.MaxFoldTokens {
			t.Errorf("range %d has %d tokens > %d", i, r.Tok, v.MaxFoldTokens)
		}
		for k := r.From; k <= r.To; k++ {
			if us[k].Human || us[k].Protected != "" {
				t.Errorf("range %d contains protected/human unit %s", i, us[k].ID)
			}
		}
	}
	// Exactly the limit still fits; one more token splits.
	if rs := FoldRanges(synthUnits([]int{14000, 14000}, nil, nil), v); len(rs) != 1 {
		t.Errorf("28000 tokens must fit in one range: %+v", rs)
	}
	if rs := FoldRanges(synthUnits([]int{14000, 14001}, nil, nil), v); len(rs) != 2 {
		t.Errorf("28001 tokens must split: %+v", rs)
	}
	// A unit alone bigger than the limit still forms its own range.
	big := synthUnits([]int{40000, 100}, nil, nil)
	if rs := FoldRanges(big, v); len(rs) != 2 || rs[0].Tok != 40000 {
		t.Errorf("oversize unit: %+v", rs)
	}
}

func TestCeiling(t *testing.T) {
	v := V15()
	cases := []struct {
		name string
		us   []Unit
		want int
	}{
		{"additive floor of 10K", synthUnits([]int{1000, 20000, 20000}, map[int]bool{0: true}, map[int]string{0: "recent-user"}), 1000 + 10000},
		{"5% of the foldable beats 10K", func() []Unit {
			toks := []int{1000}
			prot := map[int]string{0: "recent-user"}
			hum := map[int]bool{0: true}
			for i := 0; i < 20; i++ { // 20 ranges of 28K = 560K foldable, separated by humans
				toks = append(toks, 28000, 10)
				hum[len(toks)-1] = true
				prot[len(toks)-1] = "recent-user"
			}
			return synthUnits(toks, hum, prot)
		}(), 0}, // computed below
		{"never below floor + 4K", synthUnits([]int{30000, 5000}, map[int]bool{0: true}, map[int]string{0: "recent-user"}), 34000},
		{"capped at 32K", synthUnits([]int{25000, 5000}, map[int]bool{0: true}, map[int]string{0: "recent-user"}), 32000},
	}
	// 20 humans of 10 + 1000 = floor 1200; foldable 560000*5% = 28000 > 10000
	cases[1].want = 1200 + 28000
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Ceiling(c.us, v); got != c.want {
				t.Errorf("ceiling %d, want %d (floor %d)", got, c.want, Floor(c.us, v))
			}
		})
	}
	// Without the additive rule the ceiling is the flat cap, lifted over the floor.
	flat := Variant{MaxKeepTokens: 32000, MaxKeepOverFloor: 4000}
	if got := Ceiling(synthUnits([]int{40000}, map[int]bool{0: true}, map[int]string{0: "recent-user"}), flat); got != 44000 {
		t.Errorf("flat ceiling %d", got)
	}
	if got := Ceiling(nil, Variant{}); got != 0 {
		t.Errorf("no ceiling = %d", got)
	}
}

func TestFloorSubtractsElidableOpenTurnOutput(t *testing.T) {
	v := V15()
	us := synthUnits([]int{1000, 50000}, map[int]bool{0: true}, map[int]string{0: "recent-user", 1: "open-turn"})
	us[1].HasOutput, us[1].OutTok = true, 45000
	if got := Floor(us, v); got != 6000 {
		t.Errorf("floor %d, want 6000", got)
	}
	v.AllowElideOpenTurn = false
	if got := Floor(us, v); got != 51000 {
		t.Errorf("floor %d, want 51000", got)
	}
}

func TestOutlineMinNoteOnlyFromTwelveK(t *testing.T) {
	v := V15()
	us := synthUnits([]int{11999, 500, 12000, 500, 30000, 40}, map[int]bool{1: true, 3: true, 5: true}, map[int]string{1: "recent-user", 3: "recent-user", 5: "recent-user"})
	out := Outline(us, v)
	lines := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "R") {
			lines[strings.SplitN(l, " ", 2)[0]] = l
		}
	}
	if len(lines) != 3 {
		t.Fatalf("ranges in outline: %v\n%s", lines, out)
	}
	if strings.Contains(lines["R1"], "(min") {
		t.Errorf("11999 tokens must not show a minimum: %s", lines["R1"])
	}
	if !strings.Contains(lines["R2"], "12.0K (min 180c)") {
		t.Errorf("12000 tokens need 180c: %s", lines["R2"])
	}
	if !strings.Contains(lines["R3"], "(min 450c)") {
		t.Errorf("30000 tokens need 450c: %s", lines["R3"])
	}
	v.OutlineMinNoteChars = false
	if strings.Contains(Outline(us, v), "(min") {
		t.Error("minimum shown with the flag off")
	}
}

func TestBuildUnits(t *testing.T) {
	user := func(id, text, src string) core.AgentMessage {
		m := core.AgentMessage{Message: core.Message{MsgID: id, Role: "user", Content: []core.Content{core.TextContent(text)}}}
		if src != "" {
			m.Custom = map[string]any{"source": src}
		}
		return m
	}
	msgs := []core.AgentMessage{
		user("m1", "hola", ""),
		user("m2", "respuesta", "question_answer"),
		user("m3", "del dueño", "owner"),
		user("m4", "informe", "report"),
		user("m5", "aviso", "compaction_notice"),
		user("m6", "", ""),
		{Message: core.Message{MsgID: "m7", Role: "assistant", Content: []core.Content{core.TextContent("trabajo"), {Type: "tool_call", ToolCallID: "c1", ToolName: "read"}, {Type: "tool_call", ToolCallID: "c2", ToolName: "read"}, {Type: "tool_call", ToolCallID: "c3", ToolName: "bash"}}}},
		{Message: core.Message{MsgID: "m8", Role: "tool_result", ToolCallID: "c1", Content: []core.Content{core.TextContent(strings.Repeat("a", 400))}}},
		{Message: core.Message{MsgID: "m9", Role: "tool_result", ToolCallID: "c2", Content: []core.Content{core.TextContent("b")}}},
		{Message: core.Message{MsgID: "m10", Role: "tool_result", ToolCallID: "c3", Content: []core.Content{core.TextContent("c")}}},
		user("m11", "último", ""),
		{Message: core.Message{MsgID: "m12", Role: "assistant", Content: []core.Content{core.TextContent("sigo")}}},
	}
	us := BuildUnits(msgs, 1000, 2)
	kinds := []string{"USER", "USER-answer", "USER-owner", "user-role:report", "user-role:compaction_notice", "user-role:empty", "assistant→read×2,bash", "USER", "assistant"}
	if len(us) != len(kinds) {
		t.Fatalf("%d units: %s", len(us), mustJSON(t, us))
	}
	for i, k := range kinds {
		if us[i].Kind != k {
			t.Errorf("unit %d kind %q, want %q", i, us[i].Kind, k)
		}
	}
	wantHuman := []bool{true, true, true, false, false, false, false, true, false}
	for i, h := range wantHuman {
		if us[i].Human != h {
			t.Errorf("unit %d human=%v", i, us[i].Human)
		}
	}
	if u := us[6]; u.Start != 6 || u.End != 10 || !u.HasOutput || u.OutTok == 0 || u.OutTok >= u.Tok {
		t.Errorf("tool unit: %+v", u)
	}
	// keep 2 recent humans: u008 (last) and u003; open turn from u008 on.
	wantProt := []string{"", "", "recent-user", "", "", "", "", "recent-user", "open-turn"}
	for i, p := range wantProt {
		if us[i].Protected != p {
			t.Errorf("unit %d protected %q, want %q", i, us[i].Protected, p)
		}
	}
	sum := 0
	for _, u := range us {
		sum += u.Tok
	}
	if sum < 990 || sum > 1000 {
		t.Errorf("units add up to %d, want ~1000", sum)
	}
	if us := BuildUnits(nil, 100, 4); len(us) != 0 {
		t.Errorf("empty conversation: %v", us)
	}
}

func TestV15AndToolSpec(t *testing.T) {
	v := V15()
	if v.Name != "v15-v13-sin-estado-usuario" || !v.FoldByRange || !v.ForbidFoldAcrossUser || v.AllowDropUser || v.UserRefPolicy != "forbid_all" || !v.ForbidUserStateEcho {
		t.Errorf("unexpected variant: %+v", v)
	}
	if v.KeepRecentUser != 4 || v.MaxFoldTokens != 28000 || v.MaxKeepTokens != 32000 || v.MinFolds != 2 {
		t.Errorf("unexpected thresholds: %+v", v)
	}
	if !FreeRetry(v, 0) || FreeRetry(v, 1) {
		t.Error("free validation retries: want exactly one")
	}
	s := ToolSpec()
	if s.Name != "prune" || s.Description != pruneDesc {
		t.Errorf("tool spec %q", s.Name)
	}
	// The description must not promise what v15 forbids or moa lacks: user
	// messages are never dropped, and subagents have no history tool.
	for _, lie := range []string{"drops user", "stays in history", "check"} {
		if strings.Contains(s.Description, lie) || strings.Contains(string(s.Parameters), `"`+lie+`"`) {
			t.Errorf("tool spec still says %q", lie)
		}
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(s.Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"action", "folds", "elide"} {
		if _, ok := schema.Properties[k]; !ok {
			t.Errorf("schema lacks %q", k)
		}
	}
	if _, ok := schema.Properties["drop_user"]; ok {
		t.Error("drop_user must not be offered")
	}
}

func TestParseArgs(t *testing.T) {
	a, err := ParseArgs(map[string]any{
		"action": "apply",
		"folds":  []any{map[string]any{"range": "R1", "note": "n", "book_refs": []any{"work/x.md"}}},
		"elide":  []any{map[string]any{"unit": "u003", "note": "e"}},
	})
	if err != nil || a.Action != "apply" || a.Folds[0].Range != "R1" || a.Folds[0].BookRefs[0] != "work/x.md" || a.Elide[0].Unit != "u003" {
		t.Fatalf("%+v %v", a, err)
	}
	if _, err := ParseArgs(map[string]any{"folds": "not a list"}); err == nil {
		t.Error("want an error for a malformed fold list")
	}
}

func TestDropUserRejected(t *testing.T) {
	g := loadGolden(t)
	c := g.Cases[0]
	v := V15()
	us := BuildUnits(c.Msgs, c.ConvTokens, c.Keep)
	res, err := Validate(c.Msgs, us, ApplyArgs{DropUser: []string{"u001"}}, v, Texts(c.Msgs, us))
	if err == nil || !hasStr(res.Codes, "drop_user") || !strings.Contains(err.Error(), "drop_user is not allowed in this session") {
		t.Fatalf("%v %v", res.Codes, err)
	}
}

// End to end through Validate and Plan, with the IP/version exemption.
func TestValidateStatusLineWithIPAndVersion(t *testing.T) {
	v := V15()
	v.MinNoteCharsPer10K, v.MinFolds, v.MaxKeepRatio, v.MaxKeepTokens, v.MaxKeepAdditiveFloor = 0, 1, 1, 0, 0
	mk := func(id string, role string, text string) core.AgentMessage {
		return core.AgentMessage{Message: core.Message{MsgID: id, Role: role, Content: []core.Content{core.TextContent(text)}}}
	}
	msgs := []core.AgentMessage{
		mk("m1", "user", "pausar el runner 4412 hasta mañana"),
		mk("m2", "assistant", "pauso el runner"),
		mk("m3", "assistant", "hecho"),
		mk("m4", "user", "gracias"),
	}
	us := BuildUnits(msgs, 400, 1)
	texts := Texts(msgs, us)
	fold := func(note string) ApplyArgs {
		return ApplyArgs{Folds: []Fold{{From: "u002", To: "u003", Note: note}}}
	}
	_, err := Validate(msgs, us, fold("runner 4412 pausado"), v, texts)
	if err == nil || !strings.Contains(err.Error(), "restates a decision") {
		t.Fatalf("control line must be rejected, got %v", err)
	}
	for _, note := range []string{"runner 4412 pausado en 10.0.0.12:8443", "runner 4412 pausado con v0.49.0", "runner 4412 pausado con 2.4.1"} {
		res, err := Validate(msgs, us, fold(note), v, texts)
		if err != nil {
			t.Fatalf("%q rejected: %v", note, err)
		}
		spec := Plan(msgs, us, fold(note), res, "p1", true)
		got := core.ApplyPrune(msgs, spec)
		if len(got) != 3 || !core.IsPruneNote(got[1]) || !strings.Contains(got[1].Content[0].Text, note) {
			t.Errorf("projection: %s", mustJSON(t, got))
		}
	}
}

// A person's ask_user answer cannot be regenerated by re-running a tool, so
// its unit is neither folded nor elided (core.trimEligible protects it too).
func TestHumanAnswerUnitIsProtected(t *testing.T) {
	v := relaxedV15()
	v.MinFolds = 0
	text := func(s string) []core.Content { return []core.Content{core.TextContent(s)} }
	msgs := []core.AgentMessage{
		{Message: core.Message{MsgID: "m1", Role: "user", Content: text("pregunta")}},
		{Message: core.Message{MsgID: "a1", Role: "assistant", Content: []core.Content{{Type: "tool_call", ToolCallID: "c1", ToolName: "ask_user"}}}},
		{Message: core.Message{MsgID: "r1", Role: "tool_result", ToolCallID: "c1", ToolName: "ask_user", Content: text(strings.Repeat("respuesta ", 400))}},
		{Message: core.Message{MsgID: "a2", Role: "assistant", Content: []core.Content{{Type: "tool_call", ToolCallID: "c2", ToolName: "read"}}}},
		{Message: core.Message{MsgID: "r2", Role: "tool_result", ToolCallID: "c2", ToolName: "read", Content: text(strings.Repeat("log ", 400))}},
		{Message: core.Message{MsgID: "m6", Role: "user", Content: text("sigue")}},
		{Message: core.Message{MsgID: "a7", Role: "assistant", Content: text("sigo")}},
	}
	us := BuildUnits(msgs, 2000, 1)
	if us[1].Protected != "human-answer" || us[2].Protected != "" {
		t.Fatalf("protection: %+v", us)
	}
	texts := Texts(msgs, us)
	note := strings.Repeat("Read the server logs in pkg/server/log.go, request ids 7781-7790. ", 3)
	if _, err := Validate(msgs, us, ApplyArgs{Folds: []Fold{{From: us[1].ID, To: us[1].ID, Note: note}}}, v, texts); err == nil {
		t.Error("fold of a human answer accepted")
	}
	if _, err := Validate(msgs, us, ApplyArgs{Elide: []Elide{{Unit: us[1].ID, Note: note}}}, v, texts); err == nil {
		t.Error("elide of a human answer accepted")
	}
	if _, err := Validate(msgs, us, ApplyArgs{Elide: []Elide{{Unit: us[2].ID, Note: note}}}, v, texts); err != nil {
		t.Errorf("elide of an ordinary tool unit rejected: %v", err)
	}
	if len(FoldRanges(us, v)) != 1 || FoldRanges(us, v)[0].From != 2 {
		t.Errorf("ranges %+v must leave the answer out", FoldRanges(us, v))
	}
}
