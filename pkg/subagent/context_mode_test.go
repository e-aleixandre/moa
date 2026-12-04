package subagent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	agentcontext "github.com/e-aleixandre/moa/pkg/context"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/prune"
	"github.com/e-aleixandre/moa/pkg/session"
)

// A child runs in its parent's context mode: in prune mode it carries the
// prune tool (and prunes where it would compact); in compact mode nothing
// changes.
func TestNewChildAgentContextMode(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want bool
	}{{core.ContextModePrune, true}, {core.ContextModeCompact, false}, {"", false}} {
		reg := core.NewRegistry()
		if _, _, err := newChildAgent(
			Config{ContextMode: tc.mode}, newMockProvider(textResponse("hi")), core.Model{ID: "m", Provider: "mock"},
			"medium", 0, "sys", reg, "job-test", "", nil,
		); err != nil {
			t.Fatal(err)
		}
		if _, got := reg.Get(prune.ToolName); got != tc.want {
			t.Errorf("mode %q: child has the prune tool = %v, want %v", tc.mode, got, tc.want)
		}
		if got := childCompactionSettings(0, tc.mode); got.Prune != tc.want || !got.TrimDisabled {
			t.Errorf("mode %q: settings %+v", tc.mode, got)
		}
	}
}

// pruneChildProvider answers a prune turn by folding every range it offers
// and any other request with a closing text, recording every request.
type pruneChildProvider struct {
	mu   sync.Mutex
	reqs []core.Request
}

const pruneChildNote = "Probe batch over the corpus: the probe tool ran with exit status zero and returned bulk filler output, " +
	"no defects or identifiers worth keeping, nothing pending from this span. Later checks continue from the next step " +
	"with the remaining corpus files; the raw output is only filler and carries no figures, paths or commits to remember. " +
	"Each call read one shard of the corpus in order, shards a to d, and none of them raised a warning or a retry."

func (p *pruneChildProvider) Stream(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
	p.mu.Lock()
	p.reqs = append(p.reqs, req)
	p.mu.Unlock()
	m := &core.Message{Role: "assistant", Content: []core.Content{core.TextContent("done")}, StopReason: "end_turn"}
	for _, msg := range req.Messages {
		if msg.Role != "user" || len(msg.Content) == 0 {
			continue
		}
		text := msg.Content[0].Text
		i := strings.Index(text, "FOLDABLE RANGES")
		if i < 0 {
			continue
		}
		var folds []any
		seen := map[string]bool{}
		for _, r := range regexp.MustCompile(`\bR\d+\b`).FindAllString(text[i:], -1) {
			if !seen[r] {
				seen[r] = true
				folds = append(folds, map[string]any{"range": r, "note": pruneChildNote})
			}
		}
		m = &core.Message{Role: "assistant", StopReason: "tool_use",
			Content: []core.Content{core.ToolCallContent("prune-"+core.NewMsgID(), prune.ToolName, map[string]any{"action": "apply", "folds": folds})}}
	}
	m.Timestamp = time.Now().Unix()
	ch := make(chan core.AssistantEvent, 2)
	ch <- core.AssistantEvent{Type: core.ProviderEventStart, Partial: m}
	ch <- core.AssistantEvent{Type: core.ProviderEventDone, Message: m}
	close(ch)
	return ch, nil
}

func (p *pruneChildProvider) requests() []core.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]core.Request(nil), p.reqs...)
}

// A child in prune mode keeps only its pruned projection: the sidecar holds
// the notes in place of the folded spans, and a child resumed from it sends
// those notes, not the literal outputs. (Children have no session tree, so
// the sidecar is their only record, as with a compaction summary.)
func TestSubagentPrune_SidecarKeepsPrunedProjection(t *testing.T) {
	big := strings.Repeat("filler bytes ", 6200)
	seed := []core.AgentMessage{core.WrapMessage(core.NewUserMessage("probe the corpus"))}
	for i := range 4 {
		id := fmt.Sprintf("probe-%d", i)
		seed = append(seed,
			core.WrapMessage(core.Message{Role: "assistant", Content: []core.Content{core.ToolCallContent(id, "probe", map[string]any{"n": i})}, StopReason: "tool_use"}),
			core.WrapMessage(core.NewToolResultMessage(id, "probe", []core.Content{core.TextContent(big)}, false)))
	}
	seed = append(seed, core.WrapMessage(core.Message{Role: "assistant", Content: []core.Content{core.TextContent("probes finished")}, StopReason: "end_turn"}))

	model := core.Model{ID: "prune-child", Provider: "mock", MaxInput: 200000}
	prov := &pruneChildProvider{}
	store := session.NewSubagentStore(t.TempDir(), "parent")
	if err := store.Save(session.SubagentTranscript{JobID: "seed-job", Status: "completed", Messages: seed}); err != nil {
		t.Fatal(err)
	}
	jobs := newJobStore()
	var ended []string
	cfg := Config{
		DefaultModel: model, ParentTools: core.NewRegistry(), WorkspaceRoot: t.TempDir(), ContextMode: core.ContextModePrune,
		InheritedCompactAt: func() int { return 60000 },
		PromptBuilder:      func(agentcontext.SystemPromptOptions) string { return "Child system prompt." },
		ProviderFactory:    func(core.Model) (core.Provider, error) { return prov, nil },
		TranscriptLoader:   resumeReplayLoader(store),
		// What serve's persistSubagentTranscript saves: the job's messages.
		OnChildEnd: func(jobID, _ string, _ bool, status, _, _ string, _ time.Time, _ *core.Usage, _, _ float64, _ uint64) {
			if err := store.Save(session.SubagentTranscript{JobID: jobID, Status: status, Messages: jobs.messages(jobID)}); err != nil {
				t.Error(err)
			}
			ended = append(ended, jobID)
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg.AppCtx = ctx

	res, err := newSubagent(cfg, jobs).Execute(ctx, map[string]any{"task": "continue with the next shard", "resume": "seed-job"}, nil)
	if err != nil || res.IsError || len(ended) != 1 {
		t.Fatalf("pruning child: %+v %v (ended %v)", res, err, ended)
	}
	saved, err := store.Load(ended[0])
	if err != nil {
		t.Fatal(err)
	}
	notes := 0
	for _, m := range saved.Messages {
		if core.IsPruneNote(m) {
			notes++
		}
		if m.Role == "tool_result" && len(m.Content) > 0 && m.Content[0].Text == big {
			t.Fatal("the sidecar kept a folded output literally")
		}
	}
	if notes == 0 {
		t.Fatalf("the sidecar holds no prune note (%d requests)", len(prov.requests()))
	}

	before := len(prov.requests())
	res, err = newSubagent(cfg, jobs).Execute(ctx, map[string]any{"task": "and the last one", "resume": ended[0]}, nil)
	if err != nil || res.IsError {
		t.Fatalf("resumed child: %+v %v", res, err)
	}
	reqs := prov.requests()
	if len(reqs) <= before {
		t.Fatal("the resumed child sent no request")
	}
	body, _ := json.Marshal(reqs[before].Messages)
	if !strings.Contains(string(body), "[Pruned by you:") || strings.Contains(string(body), big) {
		t.Fatalf("the resumed child does not see the notes in place of the outputs: %.300s", body)
	}
}

func TestChildLoggerNamesParentSessionAndJob(t *testing.T) {
	var buf strings.Builder
	parent := slog.New(slog.NewTextHandler(&buf, nil)).With("session", "s-1")
	childLogger(parent, "sa-42").Info("context prune")
	if out := buf.String(); !strings.Contains(out, "session=s-1") || !strings.Contains(out, "subagent=sa-42") {
		t.Fatalf("child log line %q", out)
	}
	if childLogger(nil, "sa-1") == nil {
		t.Fatal("nil parent must fall back to slog.Default")
	}
}
