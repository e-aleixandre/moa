package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
)

func effortReply(model, level string) core.Message {
	return core.Message{Role: "assistant", Provider: "anthropic", Model: model, Effort: level, Content: []core.Content{core.TextContent("ok")}}
}

func effortBody(t *testing.T, r core.Request, top, effective string, overrides ...string) []byte {
	t.Helper()
	var facts requestFacts
	body, err := buildRequestBodyWith(r, true, true, func(ar *anthropicRequest) { facts = ar.facts })
	if err != nil {
		t.Fatal(err)
	}
	if facts.effort != effective || facts.topLevel != top || facts.perMessage != (len(overrides) > 0) {
		t.Fatalf("facts %+v, want top=%s effective=%s overrides=%v", facts, top, effective, overrides)
	}
	var got struct {
		OutputConfig *outputConfig `json:"output_config"`
		Messages     []struct {
			Role         string
			Content      []any
			OutputConfig *outputConfig `json:"output_config"`
		}
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if top == "off" {
		if got.OutputConfig != nil {
			t.Fatal("off with output config")
		}
	} else if got.OutputConfig == nil || got.OutputConfig.Effort != top {
		t.Fatalf("bad output config: %+v", got.OutputConfig)
	}
	for _, msg := range got.Messages {
		if msg.Role == "system" {
			if len(overrides) == 0 || msg.OutputConfig == nil || msg.OutputConfig.Effort != overrides[0] || msg.Content == nil || len(msg.Content) != 0 {
				t.Fatalf("unexpected override %+v", msg)
			}
			overrides = overrides[1:]
		}
	}
	if len(overrides) != 0 {
		t.Fatal("missing overrides", overrides)
	}
	return body
}

// A moving cache marker isn't part of the prefix. Compare all other bytes,
// including the relative position of effort overrides and merged user blocks.
func checkWirePrefix(t *testing.T, before, after []byte) {
	t.Helper()
	before = bytes.ReplaceAll(before, []byte(`"cache_control":{"type":"ephemeral"},`), nil)
	after = bytes.ReplaceAll(after, []byte(`"cache_control":{"type":"ephemeral"},`), nil)
	end := bytes.Index(before, []byte(`],"max_tokens":`))
	if end < 0 || !bytes.HasPrefix(after, before[:end]) {
		t.Fatal("wire prefix changed")
	}
}

func TestEffortThroughToolContinuationsAndSteer(t *testing.T) {
	const model = "claude-opus-5-6"
	r := core.Request{Model: core.Model{ID: model}, Messages: []core.Message{core.NewUserMessage("start")}, Options: core.StreamOptions{ThinkingLevel: "medium"}}
	first := effortBody(t, r, "medium", "medium")
	addTool := func(id, effort string) {
		a := effortReply(model, effort)
		a.Content = []core.Content{core.ToolCallContent(id, "read", map[string]any{})}
		r.Messages = append(r.Messages, a, core.NewToolResultMessage(id, "read", []core.Content{core.TextContent("ok")}, false))
	}
	addTool("a", "medium")
	r.Options.ThinkingLevel = "low"
	continuation := effortBody(t, r, "medium", "medium")
	checkWirePrefix(t, first, continuation)
	addTool("b", "medium")
	r.Messages = append(r.Messages, core.NewUserMessage("steer"))
	steer := effortBody(t, r, "medium", "low", "low")
	checkWirePrefix(t, continuation, steer)
	if !bytes.Contains(steer, []byte(`"text":"steer","type":"text"}],"role":"user"},{"content":[],"output_config":{"effort":"low"},"role":"system"}`)) {
		t.Fatal("override must follow the merged result + steer")
	}
	addTool("c", "low")
	r.Options.ThinkingLevel = "high"
	later := effortBody(t, r, "medium", "low", "low")
	checkWirePrefix(t, steer, later)
	r.Messages = append(r.Messages, effortReply(model, "low"), core.NewUserMessage("next"))
	next := effortBody(t, r, "medium", "high", "low", "high")
	checkWirePrefix(t, later, next)
	if !bytes.Contains(next, []byte(`"effort":"high"},"role":"system"},{"content":[{"cache_control"`)) {
		t.Fatal("override must precede ordinary user input")
	}
}

func TestEffortBoundaries(t *testing.T) {
	for _, model := range []string{"claude-opus-5", "claude-haiku-5-5", "claude-sonnet-5-5", "claude-opus-5-6", "claude-sonnet-5-6", "claude-opus-5-5", "claude-fable-5-1", "claude-fable-5-2", "claude-mythos-5-1", "claude-mythos-5-2", "claude-opus-4-8", "claude-sonnet-5", "claude-opus-5-7", "claude-fable-5"} {
		t.Run(model, func(t *testing.T) {
			r := prewarmRequest()
			r.Model.ID = model
			before := effortBody(t, r, "high", "high")
			r.Messages[1].Provider = "anthropic"
			r.Messages[1].Model = model
			if after := effortBody(t, r, "high", "high"); !bytes.Equal(before, after) {
				t.Fatal("legacy request changed")
			}
			r.Messages[1].Effort = "low"
			switch model {
			case "claude-opus-4-8", "claude-sonnet-5", "claude-opus-5-7", "claude-fable-5":
				effortBody(t, r, "high", "high")
				return
			}
			effortBody(t, r, "low", "high", "high")
			r.Options.ThinkingLevel = "off"
			spec, _ := core.AnthropicThinkingFor(r.Model)
			if spec.AlwaysOn {
				effortBody(t, r, "low", spec.DefaultEffort, spec.DefaultEffort)
			} else {
				effortBody(t, r, "off", "off")
				r.Messages = append(r.Messages, effortReply(model, "off"), core.NewUserMessage("enable"))
				r.Options.ThinkingLevel = "medium"
				effortBody(t, r, "medium", "medium")
			}
			r.Messages = append(r.Messages, effortReply("other", "high"), core.NewUserMessage("return"))
			r.Options.ThinkingLevel = "medium"
			effortBody(t, r, "medium", "medium")
		})
	}
}

func TestEffortStreamAndKeepAlive(t *testing.T) {
	for _, key := range []string{"sk-ant-oat-test", "sk-ant-api-test"} {
		srv, got := prewarmFixture(t)
		a := NewWithBaseURL(key, srv.URL)
		r := prewarmRequest()
		for _, level := range []string{"high", "medium"} {
			r.Messages[1] = effortReply(r.Model.ID, level)
			ch, err := a.Stream(context.Background(), r)
			if err != nil {
				t.Fatal(err)
			}
			var m *core.Message
			for e := range ch {
				if e.Message != nil {
					m = e.Message
				}
			}
			if m == nil || m.Effort != "high" || m.TopLevelEffort != level {
				t.Fatalf("wrong stamp: %+v", m)
			}
			if _, err = a.Prewarm(context.Background(), r); err != nil {
				t.Fatal(err)
			}
			for _, c := range *got {
				if strings.Contains(c.header.Get("anthropic-beta"), perMessageEffortBeta) != (level != "high") {
					t.Fatal("wrong beta")
				}
			}
			stream, ping := (*got)[0].body, (*got)[1].body
			ping["stream"], ping["max_tokens"] = stream["stream"], stream["max_tokens"]
			x, _ := json.Marshal(stream)
			y, _ := json.Marshal(ping)
			if !bytes.Equal(x, y) {
				t.Fatal("ping changed wire input")
			}
			*got = nil
		}
	}
}

func TestEffortTreeReplay(t *testing.T) {
	const model = "claude-opus-5-6"
	tree := session.NewTree()
	add := func(m core.Message) string {
		return tree.Append(session.Entry{Type: session.EntryMessage, Message: core.AgentMessage{Message: m}})
	}
	add(core.NewUserMessage("first"))
	a := effortReply(model, "medium")
	a.Content = []core.Content{core.ToolCallContent("a", "read", map[string]any{})}
	add(a)
	result := add(core.NewToolResultMessage("a", "read", []core.Content{core.TextContent(strings.Repeat("long\n", 2000))}, false))
	add(effortReply(model, "medium"))
	keep := add(core.NewUserMessage("second"))
	add(effortReply(model, "low"))
	leaf := add(core.NewUserMessage("third"))
	wire := func(tr *session.Tree) []byte {
		msgs, _ := tr.BuildContext()
		r := core.Request{Model: core.Model{ID: model}, Options: core.StreamOptions{ThinkingLevel: "high"}}
		for _, m := range msgs {
			if m.Role == "compaction_summary" {
				r.Messages = append(r.Messages, core.NewUserMessage("summary"))
			} else {
				r.Messages = append(r.Messages, m.Message)
			}
		}
		b, err := buildRequestBody(r, false)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	check := func(want string) []byte {
		t.Helper()
		before := wire(tree)
		entries, id := tree.Snapshot()
		raw, err := json.Marshal(entries)
		if err != nil {
			t.Fatal(err)
		}
		var decoded []session.Entry
		if err = json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		restored, err := session.NewTreeFromEntries(decoded, id)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, wire(restored)) || !bytes.HasSuffix(before, []byte(`"output_config":{"effort":"`+want+`"}}`)) {
			t.Fatal("effort replay mismatch")
		}
		return before
	}
	original := check("medium")
	tree.Append(session.Entry{Type: session.EntryTrim, Trim: session.TrimData{WatermarkEntryID: keep, ProjectionVersion: core.TrimProjectionVersion}})
	trimmed := check("medium")
	if bytes.Equal(trimmed, original) {
		t.Fatal("trim had no effect")
	}
	tree.Append(session.Entry{Type: session.EntryPrune, Prune: session.PruneData{Spec: core.PruneSpec{Elides: []core.PruneElide{{MsgID: result, Text: "pruned"}}}}})
	if !bytes.Contains(check("medium"), []byte("pruned")) {
		t.Fatal("prune had no effect")
	}
	tree.Append(session.Entry{Type: session.EntryCompaction, Compaction: session.CompactionData{Summary: "summary", FirstKeptEntryID: keep, TokensBefore: 50000}})
	check("low")
	if err := tree.Branch(leaf); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(original, check("medium")) {
		t.Fatal("rewind changed request")
	}
}

func TestEffortAcrossInterruptionMarker(t *testing.T) {
	const model = "claude-opus-5-6"
	r := core.Request{Model: core.Model{ID: model}, Options: core.StreamOptions{ThinkingLevel: "low"}, Messages: []core.Message{
		core.NewUserMessage("first"), effortReply(model, "medium"), core.NewUserMessage("second"), effortReply(model, "low"), core.NewUserMessage("cancelled"),
	}}
	before := effortBody(t, r, "medium", "low", "low")
	r.Messages = append(r.Messages, core.Message{Role: "assistant", Content: []core.Content{core.TextContent("(interrupted by user)")}}, core.NewUserMessage("resume"))
	checkWirePrefix(t, before, effortBody(t, r, "medium", "low", "low"))
	r.Options.ThinkingLevel = "high"
	checkWirePrefix(t, before, effortBody(t, r, "medium", "high", "low", "high"))
}
