package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/history"
	"github.com/e-aleixandre/moa/pkg/session"
)

// Coming back to a conversation whose cache expired: the old tool work leaves
// the model's context, what was said stays, and nothing leaves the transcript.
// Every session here is built by real runs of the real read tool.

// crResultBytes is ~11k tokens of tool output per read, under read's own limit.
const crResultBytes = 44_000

type crEnv struct {
	t    *testing.T
	mgr  *Manager
	prov *scriptedProvider
	sess *ManagedSession
	// said is how much the user writes per turn, in bytes.
	said int
}

func newCREnv(t *testing.T, modelID string) *crEnv {
	t.Helper()
	t.Setenv("MOA_CONFIG_DIR", t.TempDir())
	model, ok := core.ResolveModel(modelID)
	if !ok || model.Pricing == nil {
		t.Fatalf("harness: %s has no pricing", modelID)
	}
	e := &crEnv{t: t, said: 16_000}
	e.prov = &scriptedProvider{fn: func(req core.Request) <-chan core.AssistantEvent { return e.reply(model.Provider, req) }}
	moaCfg := core.MoaConfig{DisableSandbox: true, AutoTitleModel: "off", SessionBriefModel: "off"}
	e.mgr = NewManager(context.Background(), ManagerConfig{
		ProviderFactory: func(core.Model) (core.Provider, error) { return e.prov, nil },
		DefaultModel:    model,
		WorkspaceRoot:   t.TempDir(),
		MoaCfg:          moaCfg,
		ConfigLoader:    isolatedTestConfigLoader(t, moaCfg),
		SessionBaseDir:  t.TempDir(),
		SchedulePath:    filepath.Join(t.TempDir(), "schedules.json"),
	})
	t.Cleanup(e.mgr.Shutdown)
	sess, err := e.mgr.CreateSession(CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	e.sess = sess
	return e
}

// reply answers "work-<tag> …" with a line of text and a read of <tag>.txt
// (work-both-<tag>: two reads; work-mute-<tag>: no text), and anything else,
// tool results included, with a closing line.
func (e *crEnv) reply(provider string, req core.Request) <-chan core.AssistantEvent {
	msg := core.Message{Role: "assistant", Provider: provider, StopReason: "end_turn", Timestamp: time.Now().Unix()}
	last := lastMessage(req)
	text := rsText(&core.AgentMessage{Message: last})
	switch tag, _, _ := strings.Cut(text, " "); {
	case last.Role == "user" && strings.HasPrefix(tag, "work-"):
		if !strings.HasPrefix(tag, "work-mute-") {
			msg.Content = append(msg.Content, core.TextContent("Looking into "+tag+"."))
		}
		calls := 1
		if strings.HasPrefix(tag, "work-both-") {
			calls = 2
		}
		for i := range calls {
			msg.Content = append(msg.Content, core.ToolCallContent(fmt.Sprintf("%s-%d", tag, i), "read", map[string]any{"path": tag + ".txt"}))
		}
		msg.StopReason = "tool_use"
	case last.Role == "tool_result":
		msg.Content = []core.Content{core.TextContent("Conclusion of " + last.ToolCallID + ".")}
	default:
		msg.Content = []core.Content{core.TextContent("ok")}
	}
	ch := make(chan core.AssistantEvent, 2)
	ch <- core.AssistantEvent{Type: core.ProviderEventStart, Partial: &msg}
	ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: &msg}
	close(ch)
	return ch
}

func (e *crEnv) requests() int {
	e.prov.mu.Lock()
	defer e.prov.mu.Unlock()
	return len(e.prov.reqs)
}

func (e *crEnv) lastRequest() core.Request {
	e.prov.mu.Lock()
	defer e.prov.mu.Unlock()
	return e.prov.reqs[len(e.prov.reqs)-1]
}

func crOutput(tag string) string { return "OUTPUT-OF-" + tag + "-END" }

// work runs one turn per tag, each reading a file full of its own sentinel.
func (e *crEnv) work(tags ...string) {
	e.t.Helper()
	for _, tag := range tags {
		line := crOutput(tag) + " " + strings.Repeat("y", 70) + "\n"
		body := strings.Repeat(line, crResultBytes/len(line))
		if err := os.WriteFile(filepath.Join(e.sess.CWD, tag+".txt"), []byte(body), 0o600); err != nil {
			e.t.Fatal(err)
		}
		sendAndWait(e.t, e.mgr, e.sess, tag+" "+strings.Repeat("x", e.said))
	}
}

// goCold moves the last request far enough into the past for any provider.
func (e *crEnv) goCold() { e.idleFor(3 * time.Hour) }

func (e *crEnv) idleFor(d time.Duration) {
	e.sess.mu.Lock()
	defer e.sess.mu.Unlock()
	e.sess.lastRunAt = time.Now().Add(-d)
}

func (e *crEnv) look() core.ColdReturn {
	e.t.Helper()
	res, err := e.sess.coldQuote()
	if err != nil {
		e.t.Fatalf("coldReturn(false): %v", err)
	}
	return res
}

// drop checks the offer, takes it, and checks no model was called for it.
func (e *crEnv) drop() {
	e.t.Helper()
	before := e.requests()
	offer := e.look()
	if !offer.CanDrop || offer.BeforeUSD <= 0 || offer.AfterUSD <= 0 || offer.AfterUSD > offer.BeforeUSD*.75 || offer.BeforeUSD-offer.AfterUSD < .25 {
		e.t.Fatalf("offer = %+v, want at least 25%% and $0.25 saved", offer)
	}
	if _, err := e.applyForProjectionTest(); err != nil {
		e.t.Fatalf("coldReturn(true): %v", err)
	}
	e.sess.runtime.Bus.Drain(2 * time.Second)
	if got := e.requests(); got != before {
		e.t.Fatalf("dropping old tool work called the model %d time(s)", got-before)
	}
}

// restart closes the session, checks the file rebuilds exactly the context
// the agent held, and resumes it from there.
func (e *crEnv) restart() {
	e.t.Helper()
	live := crContextJSON(e.t, e.context())
	id := e.sess.ID
	if err := e.mgr.CloseSession(id); err != nil {
		e.t.Fatal(err)
	}
	msgs, _ := e.saved().BuildContext()
	if got := crContextJSON(e.t, msgs); got != live {
		e.t.Fatalf("the file rebuilds another context: %s", crFirstDiff(live, got))
	}
	resumed, err := e.mgr.ResumeSession(id)
	if err != nil {
		e.t.Fatal(err)
	}
	e.sess = resumed
	if got := crContextJSON(e.t, e.context()); got != live {
		e.t.Fatalf("the resumed agent holds another context: %s", crFirstDiff(live, got))
	}
}

// saved loads the session's tree from disk.
func (e *crEnv) saved() *session.Tree {
	e.t.Helper()
	store, err := session.FindSessionStoreReadOnly(e.mgr.sessionBaseDir, e.sess.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	rec, err := store.LoadReadOnly(e.sess.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	tree, err := session.NewTreeFromEntries(rec.Entries, rec.LeafID)
	if err != nil {
		e.t.Fatal(err)
	}
	return tree
}

func (e *crEnv) context() []core.AgentMessage { return e.sess.runtime.Context().Agent.Messages() }

func (e *crEnv) rewindBefore(userTag string) {
	e.t.Helper()
	id := f1EntryWhere(e.t, e.sess, func(m core.AgentMessage) bool {
		return m.Role == "user" && strings.HasPrefix(rsText(&m), userTag)
	})
	if err := e.mgr.questions.branch(e.sess, bus.BranchTo{EntryID: id, Before: true}); err != nil {
		e.t.Fatalf("rewind before %s: %v", userTag, err)
	}
	e.sess.runtime.Bus.Drain(2 * time.Second)
}

func crJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// crContextJSON leaves out the date of a compaction summary, which the live
// agent stamps and a rebuilt one lacks, with or without a drop.
func crContextJSON(t *testing.T, msgs []core.AgentMessage) string {
	t.Helper()
	msgs = append([]core.AgentMessage(nil), msgs...)
	for i := range msgs {
		if msgs[i].Role == "compaction_summary" {
			msgs[i].Timestamp = 0
		}
	}
	return crJSON(t, msgs)
}

func crFirstDiff(want, got string) string {
	i := 0
	for i < len(want) && i < len(got) && want[i] == got[i] {
		i++
	}
	cut := func(s string) string { return s[max(0, min(i, len(s))-150):min(len(s), i+150)] }
	return fmt.Sprintf("at byte %d\nwant …%s…\ngot  …%s…", i, cut(want), cut(got))
}

func crCalls(m core.AgentMessage) int {
	n := 0
	for _, c := range m.Content {
		if c.Type == "tool_call" {
			n++
		}
	}
	return n
}

func crMarkers(shown []core.AgentMessage) int {
	n := 0
	for _, m := range shown {
		if m.Role == "session_event" && m.Custom["type"] == "trim_marker" {
			n++
		}
	}
	return n
}

func crSavedDrops(tree *session.Tree) int {
	n := 0
	for _, en := range tree.Path() {
		if en.Type == session.EntryPrune {
			n++
		}
	}
	return n
}

// The old tool calls and results become internal pointers. Check the
// dialogue separately, including the text in a parallel tool batch.
func crCheckProjection(t *testing.T, original, projected []core.AgentMessage) (gone, whole []string) {
	t.Helper()
	var refs strings.Builder
	var rest []core.AgentMessage
	oldIDs := map[string]bool{}
	for _, m := range original {
		oldIDs[m.MsgID] = true
	}
	for _, m := range projected {
		if !oldIDs[m.MsgID] {
			if !core.IsHiddenInternalPrompt(m) || m.Custom["internal"] != true || !strings.HasPrefix(rsText(&m), "<removed_tool_work>") {
				t.Fatalf("unexpected message: %s", m.MsgID)
			}
			refs.WriteString(rsText(&m))
			continue
		}
		rest = append(rest, m)
	}
	var want []core.AgentMessage
	for i := 0; i < len(original); i++ {
		m := original[i]
		n := crCalls(m)
		if n > 0 {
			results := original[i+1 : i+1+n]
			tag := strings.TrimSuffix(results[0].ToolCallID, "-0")
			if strings.Contains(refs.String(), "["+m.MsgID+"/") {
				gone = append(gone, tag)
				for _, r := range results {
					if !strings.Contains(refs.String(), "["+m.MsgID+"/"+r.MsgID+"]") {
						t.Fatalf("missing reference for %s", r.MsgID)
					}
				}
				if !strings.Contains(refs.String(), tag+".txt") || strings.Contains(refs.String(), crOutput(tag)) {
					t.Fatalf("wrong trace for %s", tag)
				}
				i += n
				m.Content = nil
				for _, c := range original[i-n].Content {
					if c.Type == "text" {
						m.Content = append(m.Content, c)
					}
				}
				if len(m.Content) == 0 {
					continue
				}
			} else {
				whole = append(whole, tag)
			}
		}
		want = append(want, m)
	}
	if a, b := crJSON(t, want), crJSON(t, rest); a != b {
		t.Fatal(crFirstDiff(a, b))
	}
	return gone, whole
}

// crCheckRequest checks what reached the provider: no output of the tags gone,
// all of the whole ones, and no call or result without its counterpart.
func crCheckRequest(t *testing.T, req core.Request, gone, whole []string) {
	t.Helper()
	raw := crJSON(t, req.Messages)
	for _, tag := range gone {
		if strings.Contains(raw, crOutput(tag)) {
			t.Fatalf("the request still carries the output of %s", tag)
		}
	}
	for _, tag := range whole {
		if !strings.Contains(raw, crOutput(tag)) {
			t.Fatalf("the request lost the output of %s", tag)
		}
	}
	open := map[string]bool{}
	for i, m := range req.Messages {
		if len(m.Content) == 0 {
			t.Fatalf("request message %d (%s) is empty", i, m.Role)
		}
		if m.Role == "tool_result" {
			if !open[m.ToolCallID] {
				t.Fatalf("result %s has no call", m.ToolCallID)
			}
			delete(open, m.ToolCallID)
			continue
		}
		if len(open) > 0 {
			t.Fatalf("calls %v have no result", open)
		}
		for _, c := range m.Content {
			if c.Type == "tool_call" {
				open[c.ToolCallID] = true
			}
		}
	}
	if len(open) > 0 {
		t.Fatalf("calls %v have no result", open)
	}
}

func crFirstTurns() []string {
	return []string{"work-a", "work-both-b", "work-mute-c", "work-d", "work-e", "work-f", "work-g", "work-h"}
}

// Scenario: come back cold, drop the old tool work, restart, go on, rewind on
// both sides of the drop.
func TestColdReturn_DropsOldToolWorkAcrossRestartAndRewind(t *testing.T) {
	e := newCREnv(t, "claude-opus-5-6")
	tags := crFirstTurns()
	e.work(tags...)

	original := e.context()
	transcript := displayed(t, e.sess)
	for _, m := range original {
		if m.MsgID == "" {
			t.Fatalf("harness: %s without an ID", m.Role)
		}
	}
	e.refused("the cache is still warm")
	e.goCold()
	if !e.look().CanDrop {
		t.Fatal("expected cold quote")
	}
	if got := crJSON(t, e.context()); got != crJSON(t, original) {
		t.Fatal("asking for the price changed the context")
	}
	e.drop()

	gone, whole := crCheckProjection(t, original, e.context())
	if len(gone) < 4 || !reflect.DeepEqual(append(append([]string{}, gone...), whole...), tags) {
		t.Fatalf("gone %v, whole %v: want the oldest turns dropped, in one block", gone, whole)
	}
	if len(whole) == 0 {
		t.Fatal("the latest tool work was dropped too")
	}

	// The transcript is the same, byte for byte, plus one marker at its end.
	checkTranscript := func(when string) {
		t.Helper()
		shown := displayed(t, e.sess)
		if len(shown) < len(transcript)+1 {
			t.Fatalf("%s: transcript has %d messages, want at least %d", when, len(shown), len(transcript)+1)
		}
		if a, b := crJSON(t, transcript), crJSON(t, shown[:len(transcript)]); a != b {
			t.Fatalf("%s: transcript changed: %s", when, crFirstDiff(a, b))
		}
		if mark := shown[len(transcript)]; mark.Role != "session_event" || mark.Custom["type"] != "trim_marker" {
			t.Fatalf("%s: after the transcript comes %s %v, want the marker", when, mark.Role, mark.Custom)
		}
		if n := crMarkers(shown); n != 1 {
			t.Fatalf("%s: %d markers, want 1", when, n)
		}
	}
	checkTranscript("after the drop")

	// On disk without waiting for another message or a clean close.
	pollUntil(t, 5*time.Second, "drop saved", func() bool { return crSavedDrops(e.saved()) == 1 })
	msgs, _ := e.saved().BuildContext()
	if a, b := crJSON(t, e.context()), crJSON(t, msgs); a != b {
		t.Fatalf("saved context differs from the live one: %s", crFirstDiff(a, b))
	}

	// Nothing left to drop, and insisting changes nothing.
	if e.look().CanDrop {
		t.Fatal("still offered right after dropping")
	}
	_, _ = e.applyForProjectionTest()
	e.sess.runtime.Bus.Drain(2 * time.Second)
	checkTranscript("after dropping twice")

	e.restart()
	checkTranscript("after a restart")
	// Read both sides by the actual IDs shown in the pointer, not by search.
	tool := history.NewTool(func(visit func(*core.AgentMessage)) error {
		e.sess.runtime.Context().VisitTranscript(visit)
		return nil
	})
	readPair := false
	for _, m := range e.context() {
		_, line, found := strings.Cut(rsText(&m), "id=<either id>.\n[")
		if !found {
			continue
		}
		call, right, _ := strings.Cut(line, "/")
		result, _, _ := strings.Cut(right, "]")
		for id, want := range map[string]string{call: tags[0] + ".txt", result: crOutput(tags[0])} {
			got, err := tool.Execute(t.Context(), map[string]any{"action": "read", "id": id}, nil)
			if err != nil || got.IsError || !strings.Contains(got.Content[0].Text, want) {
				t.Fatalf("history read %s did not recover %s: %v", id, want, err)
			}
		}
		readPair = true
		break
	}
	if !readPair {
		t.Fatal("no reference to read")
	}
	e.goCold()
	if e.look().CanDrop {
		t.Fatal("offered again after a restart")
	}

	sendAndWait(t, e.mgr, e.sess, "after the drop")
	crCheckRequest(t, e.lastRequest(), gone, whole)
	checkTranscript("after going on")

	// Back to right after the drop: it still holds.
	e.rewindBefore("after the drop")
	checkTranscript("rewound to the drop")
	if g, w := crCheckProjection(t, original, e.context()); !reflect.DeepEqual(g, gone) || !reflect.DeepEqual(w, whole) {
		t.Fatalf("rewound to the drop: gone %v, whole %v; want %v, %v", g, w, gone, whole)
	}

	// Back to before it, among the dropped turns: their output is whole again.
	e.rewindBefore("work-d ")
	early := original[:len(e.context())]
	if g, w := crCheckProjection(t, early, e.context()); len(g) != 0 || !reflect.DeepEqual(w, tags[:3]) {
		t.Fatalf("rewound before the drop: gone %v, whole %v; want %v whole", g, w, tags[:3])
	}
	if n := crMarkers(displayed(t, e.sess)); n != 0 {
		t.Fatalf("rewound before the drop: %d markers, want 0", n)
	}
	e.restart()
	sendAndWait(t, e.mgr, e.sess, "another way")
	crCheckRequest(t, e.lastRequest(), nil, tags[:3])
}

// Scenario: a second cold return drops the work done since the first one.
func TestColdReturn_SecondDropOnTopOfTheFirst(t *testing.T) {
	e := newCREnv(t, "claude-opus-5-6")
	e.said = 2_000 // what was said is never dropped, and has to stay under half
	e.work(crFirstTurns()...)
	literal := e.context()
	e.goCold()
	e.drop()
	first := e.context()
	goneFirst, _ := crCheckProjection(t, literal, first)

	e.work("work-i", "work-j", "work-k", "work-l", "work-m", "work-n", "work-o", "work-p")
	original := e.context()
	if a, b := crJSON(t, first), crJSON(t, original[:len(first)]); a != b {
		t.Fatalf("working on changed the dropped part: %s", crFirstDiff(a, b))
	}
	transcript := displayed(t, e.sess)
	e.goCold()
	e.drop()

	// Against the context left by the first drop: its pointers stay verbatim.
	gone, whole := crCheckProjection(t, original, e.context())
	if len(gone) < 4 || len(whole) == 0 {
		t.Fatalf("second drop: gone %v, whole %v", gone, whole)
	}
	shown := displayed(t, e.sess)
	if a, b := crJSON(t, transcript), crJSON(t, shown[:len(transcript)]); a != b {
		t.Fatalf("second drop changed the transcript: %s", crFirstDiff(a, b))
	}
	if n := crMarkers(shown); n != 2 || len(shown) != len(transcript)+1 {
		t.Fatalf("%d markers and %d messages, want 2 and %d", n, len(shown), len(transcript)+1)
	}

	e.restart()
	if n := crSavedDrops(e.saved()); n != 2 {
		t.Fatalf("%d drops on disk, want 2", n)
	}
	sendAndWait(t, e.mgr, e.sess, "after both")
	crCheckRequest(t, e.lastRequest(), append(goneFirst, gone...), whole)
}

// Scenario: compact right after a drop. The summarizer reads the reduced
// context, and the cut survives a restart.
func TestColdReturn_CompactionOnTopOfADrop(t *testing.T) {
	e := newCREnv(t, "claude-opus-5-6")
	e.work(crFirstTurns()...)
	original := e.context()
	e.goCold()
	e.drop()
	gone, _ := crCheckProjection(t, original, e.context())
	transcript := displayed(t, e.sess)

	calls := e.requests()
	res, err := e.mgr.ExecCommand(e.sess.ID, "/compact", "")
	if err != nil || !res.OK {
		t.Fatalf("compact = %+v, %v", res, err)
	}
	pollUntil(t, 10*time.Second, "compaction recorded", func() bool {
		for _, m := range displayed(t, e.sess) {
			if m.Custom["type"] == "compaction_marker" {
				return sessState(e.sess) == StateIdle
			}
		}
		return false
	})
	e.sess.runtime.Bus.Drain(2 * time.Second)
	if e.requests() == calls {
		t.Fatal("harness: the compaction called no model")
	}
	e.prov.mu.Lock()
	summarized := append([]core.Request(nil), e.prov.reqs[calls:]...)
	e.prov.mu.Unlock()
	for _, req := range summarized {
		raw := crJSON(t, req.Messages)
		for _, tag := range gone {
			if strings.Contains(raw, crOutput(tag)) {
				t.Fatalf("the summarizer was sent the dropped output of %s", tag)
			}
		}
	}

	check := func(when string) {
		t.Helper()
		shown := displayed(t, e.sess)
		if a, b := crJSON(t, transcript), crJSON(t, shown[:len(transcript)]); a != b {
			t.Fatalf("%s: transcript changed: %s", when, crFirstDiff(a, b))
		}
	}
	check("after compacting")
	e.restart()
	check("after the restart")
	sendAndWait(t, e.mgr, e.sess, "after compacting")
	crCheckRequest(t, e.lastRequest(), gone, nil)
}

// refused checks that neither asking nor insisting touches the conversation.
func (e *crEnv) refused(why string) {
	e.t.Helper()
	ctxBefore, calls := crJSON(e.t, e.context()), e.requests()
	if res, err := e.sess.coldQuote(); err == nil && res.CanDrop {
		e.t.Fatalf("%s: offered %+v", why, res)
	}
	if res, err := e.applyForProjectionTest(); err == nil && res.CanDrop {
		e.t.Fatalf("%s: applied %+v", why, res)
	}
	e.sess.runtime.Bus.Drain(2 * time.Second)
	if crJSON(e.t, e.context()) != ctxBefore || crMarkers(displayed(e.t, e.sess)) != 0 || crSavedDrops(e.sess.runtime.Context().Tree) != 0 {
		e.t.Fatalf("%s: the conversation changed", why)
	}
	if e.requests() != calls {
		e.t.Fatalf("%s: the model was called", why)
	}
}

func TestColdReturn_OnlyWhenColdAndWorthIt(t *testing.T) {
	t.Run("warm, then cold, openai", func(t *testing.T) {
		e := newCREnv(t, "gpt-6-sol")
		e.work(append(crFirstTurns(), "work-i", "work-j", "work-k", "work-l")...)
		e.refused("just answered")
		e.idleFor(25 * time.Minute)
		e.refused("inside OpenAI's 30 minutes")
		e.idleFor(35 * time.Minute)
		e.drop()
	})
	t.Run("provider without a known window", func(t *testing.T) {
		e := newCREnv(t, "grok-4.7")
		e.work(crFirstTurns()...)
		e.goCold()
		e.refused("xai")
	})
	t.Run("mostly conversation", func(t *testing.T) {
		e := newCREnv(t, "claude-opus-5-6")
		e.work("work-a")
		for i := range 8 {
			sendAndWait(t, e.mgr, e.sess, turn(i))
		}
		e.goCold()
		if q := e.look(); q.AfterUSD <= 0 || q.AfterUSD >= q.BeforeUSD {
			t.Fatalf("harness: %+v, want something to drop that is not worth it", q)
		}
		e.refused("saves less than a quarter")
	})
	t.Run("nothing said yet", func(t *testing.T) {
		e := newCREnv(t, "claude-opus-5-6")
		e.goCold()
		e.refused("empty")
	})
}

func TestColdReturn_RefusedWhileBusy(t *testing.T) {
	e := newCREnv(t, "claude-opus-5-6")
	e.work(crFirstTurns()...)
	release := make(chan struct{})
	next := e.prov.fn
	e.prov.mu.Lock()
	e.prov.fn = func(req core.Request) <-chan core.AssistantEvent {
		<-release
		return next(req)
	}
	e.prov.mu.Unlock()
	if _, _, _, err := e.mgr.Send(e.sess.ID, "work on", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "running", func() bool { return sessState(e.sess) == StateRunning })
	pollUntil(t, 5*time.Second, "request sent", func() bool {
		return e.requests() > 0 && lastMessage(e.lastRequest()).Role == "user" && strings.HasPrefix(rsText(&core.AgentMessage{Message: lastMessage(e.lastRequest())}), "work on")
	})
	e.goCold()
	e.refused("running")
	close(release)
	pollUntil(t, 10*time.Second, "run finished", func() bool { return sessState(e.sess) == StateIdle })
}

func TestColdReturn_IgnoreOffer(t *testing.T) {
	e := newCREnv(t, "claude-opus-5-6")
	e.work(crFirstTurns()...)
	e.goCold()
	if !e.look().CanDrop {
		t.Fatal("expected an offer")
	}
	sendAndWait(t, e.mgr, e.sess, "continue")
	crCheckRequest(t, e.lastRequest(), nil, crFirstTurns())
}

func TestColdReturn_OpenQuestion(t *testing.T) {
	pinAsyncAskUser(t)
	e := newCREnv(t, "claude-opus-5-6")
	e.prov.fn = func(req core.Request) <-chan core.AssistantEvent {
		if f1LastUser(req) == "F1-TRIGGER" || f1LastUserIsAnswer(req) {
			return f1Script(false)(req)
		}
		return e.reply("anthropic", req)
	}
	sendAndWait(t, e.mgr, e.sess, "F1-TRIGGER")
	qid, _ := f1AwaitAck(t, e.sess)
	e.work(crFirstTurns()...)
	e.goCold()
	e.drop()
	e.restart()
	if ask := f1Pending(e.sess); ask == nil || ask.ID != qid || len(f1Results(e.context())) != 0 || !strings.Contains(f1Blob(e.context()), f1Question) {
		t.Fatal("question was not projected and restored open")
	}
	srv := httptest.NewServer(NewServer(e.mgr))
	defer srv.Close()
	if code, body := f1PostAsk(t, &f1Env{srv: srv}, e.sess.ID, qid, "only blue"); !f1Is2xx(code) {
		t.Fatalf("answer: %d %s", code, body)
	}
	pollUntil(t, 10*time.Second, "answer in next request", func() bool { return strings.Contains(f1LastUser(e.lastRequest()), "only blue") })
	f1Settle(t, e.sess)
}

// Exercise the projection alone, at the same admission boundary as a human
// send but without adding another turn to the fixtures.
func (e *crEnv) applyForProjectionTest() (core.ColdReturn, error) {
	q, err := e.sess.coldQuote()
	if err != nil || !q.CanDrop {
		return q, err
	}
	e.sess.onHumanAdmission(true)
	return q, e.sess.runtime.Flush()
}
