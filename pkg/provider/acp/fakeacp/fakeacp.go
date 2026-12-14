// Package fakeacp is a stand-in for an ACP agent in tests, by default one
// like `agy acp`. A test binary runs it from TestMain when FAKE_AGY=1 and
// points the agent's command at itself.
//
// FAKE_ACP_GENERIC=1 makes it an agent without Antigravity's extensions:
// HTTP MCP always, models and efforts as configOptions whose values contain
// "/", conversations reopened with session/load (which replays the history
// first), a "compact" command advertised, and FAKE_ACP_NO_PERMISSION=1 runs
// the tool call without asking.
package fakeacp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Params struct {
		Meta   json.RawMessage `json:"_meta,omitempty"`
		Prompt []struct {
			Text string `json:"text"`
		} `json:"prompt"`
		ConfigID string `json:"configId"`
		Value    string `json:"value"`
	} `json:"params,omitempty"`
}

// generic: an agent without Antigravity's extensions (FAKE_ACP_GENERIC).
var generic bool

// Like agy, each model offers its own thought levels, and an orchestrator
// none; setting a level the current model doesn't offer is an error. The
// generic agent's model values carry the vendor ("vendor/neon").
var modelLevels = map[string][]string{
	"neon":         {"low", "medium", "high", "xhigh"},
	"carbon":       {"low", "medium", "high"},
	"orchestrator": nil,
}

var levelNames = map[string]string{"low": "Low", "medium": "Medium", "high": "High", "xhigh": "Extra"}

func configOptions(model, level string) []any {
	prefix, thought := "", "thought"
	if generic {
		prefix, thought = "vendor/", "effort"
	}
	opts := []any{map[string]any{"id": "model", "category": "model", "currentValue": prefix + model, "options": []any{
		map[string]any{"value": prefix + "neon", "name": "Gemini 4 Neon"},
		map[string]any{"value": prefix + "carbon", "name": "Gemini 4 Carbon"},
		map[string]any{"value": prefix + "orchestrator", "name": "Orchestrator"},
	}}}
	if levels := modelLevels[model]; len(levels) > 0 {
		var choices []any
		for _, l := range levels {
			choices = append(choices, map[string]any{"value": l, "name": levelNames[l]})
		}
		opts = append(opts, map[string]any{"id": thought, "category": "thought_level", "currentValue": level, "options": choices})
	}
	return opts
}

// Active reports whether this process was started as the fake agy.
func Active() bool { return os.Getenv("FAKE_AGY") == "1" }

// Serve speaks the agent side of ACP on stdin/stdout: one turn per prompt
// with a tool call that needs permission. Every line it receives is appended
// to the file named by FAKE_AGY_LOG, so tests can check the wire.
func Serve() {
	if slices.Contains(os.Args, "-p") || (len(os.Args) > 1 && os.Args[1] == "usage") {
		printMode()
		return
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 0, 1<<20), 1<<24)
	send := func(v any) {
		b, _ := json.Marshal(v)
		fmt.Println(string(b))
	}
	update := func(u map[string]any) {
		send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "s1", "update": u}})
	}
	var promptID json.RawMessage
	model, level := "neon", "high"
	logPath := os.Getenv("FAKE_AGY_LOG")
	if logPath == "" {
		logPath = "wire.log" // one log per process, in the session's cwd
	}
	log, _ := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if log != nil {
		b, _ := json.Marshal(os.Args[1:])
		_, _ = fmt.Fprintf(log, "{\"argv\":%s}\n", b)
	}
	mode := os.Getenv("FAKE_AGY_MODE")
	generic = os.Getenv("FAKE_ACP_GENERIC") == "1"
	prompts := 0
	// A resumed executor can have a stale key even when configOptions
	// reports Neon. Another prompt alone must not repair the binding.
	stale := strings.HasPrefix(mode, "stale")
	for in.Scan() {
		var m message
		_ = json.Unmarshal(in.Bytes(), &m)
		if log != nil {
			_, _ = fmt.Fprintln(log, in.Text())
			if m.Method == "session/prompt" {
				b, _ := json.Marshal(map[string]string{"model": model, "level": level})
				_, _ = fmt.Fprintf(log, "{\"state\":%s}\n", b)
			}
		}
		// FAKE_AGY_MODE scripts the first prompt of a process.
		// agy expands slash commands: /compact shrinks the context.
		// FAKE_ACP_COMPACT=fail answers it with an error, =hang holds it
		// until session/cancel; FAKE_ACP_COMPACT_USED is the usage it leaves.
		if m.Method == "session/prompt" && len(m.Params.Prompt) == 1 && m.Params.Prompt[0].Text == "/compact" {
			switch os.Getenv("FAKE_ACP_COMPACT") {
			case "fail":
				send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32603, "message": "compaction failed"}})
				continue
			case "hang":
				promptID = m.ID
				continue
			}
			update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "compacted"}})
			update(map[string]any{"sessionUpdate": "usage_update", "used": envInt("FAKE_ACP_COMPACT_USED", 2000), "size": envInt("FAKE_ACP_SIZE", 100000)})
			send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"stopReason": "end_turn"}})
			continue
		}
		if mode != "" && m.Method == "session/prompt" {
			prompts++
			switch {
			case stale:
				msg := "failed to construct executor: unknown model key MODEL_PLACEHOLDER_M533: model not found"
				switch mode {
				case "stale-key":
					msg = "unknown model key foo: model not found"
				case "stale-text", "stale-thought":
					kind := "agent_message_chunk"
					if mode == "stale-thought" {
						kind = "agent_thought_chunk"
					}
					update(map[string]any{"sessionUpdate": kind, "content": map[string]any{"type": "text", "text": "partial"}})
				case "stale-tool":
					update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "t1", "status": "pending"})
				}
				send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32603, "message": msg}})
				continue
			case mode == "stream" && prompts == 1:
				// A long turn: one chunk, then wait for session/cancel.
				promptID = m.ID
				update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "first"}})
				continue
			case mode == "silent" && prompts == 1:
				// A long turn that has produced nothing yet.
				promptID = m.ID
				continue
			case mode == "gate" && prompts == 1:
				// REVIEW2: two mirrored calls, each released by a file.
				id := m.ID
				go func() {
					for i, gate := range []string{"gate1", "gate2"} {
						tid := fmt.Sprintf("g%d", i)
						update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": tid, "title": "Read " + tid, "kind": "read", "status": "in_progress"})
						update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": tid, "status": "completed", "content": []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "ok"}}}})
						for {
							if _, err := os.Stat(os.Getenv("FAKE_GATE_DIR") + "/" + gate); err == nil {
								break
							}
							time.Sleep(10 * time.Millisecond)
						}
					}
					send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
				}()
				continue
			case mode == "steer" && prompts == 1:
				// A mirrored call, then, once FAKE_GATE_DIR/reply exists, the
				// turn's closing reply: a message queued meanwhile waits for it.
				id := m.ID
				go func() {
					update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "s1", "title": "Read a.go", "kind": "read", "status": "in_progress"})
					update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "s1", "status": "completed", "content": []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "ok"}}}})
					for {
						if _, err := os.Stat(os.Getenv("FAKE_GATE_DIR") + "/reply"); err == nil {
							break
						}
						time.Sleep(10 * time.Millisecond)
					}
					update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "first reply."}})
					send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
				}()
				continue
			case mode == "second-silent" && prompts == 2:
				// REVIEW3: the second prompt runs until session/cancel.
				promptID = m.ID
				continue
			case mode == "crash":
				os.Exit(3)
			case mode == "unknown" && prompts == 1:
				send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32603, "message": "unknown error"}})
				continue
			case mode == "tool429" && prompts == 1:
				update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "t1", "title": "Read a.go", "kind": "read", "status": "in_progress"})
				time.Sleep(300 * time.Millisecond)
				update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "t1", "status": "completed", "content": []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "package a"}}}})
				time.Sleep(200 * time.Millisecond)
				update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "partial"}})
				send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": 429, "message": "Resource exhausted"}})
				continue
			case mode == "question" && prompts == 1:
				// agy's ask_question: the call stays open for an answer
				// that never comes over ACP, and the turn ends.
				update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "q1", "title": "Run ask_question", "kind": "other", "status": "in_progress", "rawInput": map[string]any{"questions": []any{map[string]any{"question": "Does this direction work?", "options": []any{"Yes", "No"}}}}})
				send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"stopReason": "end_turn"}})
				continue
			case mode == "files" && prompts == 1:
				for i := 1; i <= 4; i++ {
					id := fmt.Sprintf("f%d", i)
					result := fmt.Sprintf(`{"name":"%s.png","mime":"image/png","size":4096,"url":"/api/files/%s"}`, id, id)
					update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": id, "title": "Run mcp_moa_send_file", "kind": "other", "status": "in_progress"})
					update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": "completed", "content": []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": result}}}})
				}
				update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "Sent four images."}})
				send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"stopReason": "end_turn"}})
				continue
			case mode == "repeat" && prompts == 1:
				for i := 0; i < 4; i++ {
					id := fmt.Sprintf("r%d", i)
					update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": id, "title": "Run git status", "kind": "execute", "status": "in_progress", "rawInput": map[string]any{"command": "git status"}})
					update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": "completed", "content": []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "clean"}}}})
					time.Sleep(100 * time.Millisecond)
				}
				send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"stopReason": "end_turn"}})
				continue
			case mode != "":
				update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "reply"}})
				if _, ok := os.LookupEnv("FAKE_ACP_USED"); ok {
					update(map[string]any{"sessionUpdate": "usage_update", "used": envInt("FAKE_ACP_USED", 25000), "size": envInt("FAKE_ACP_SIZE", 100000)})
				}
				send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"stopReason": "end_turn"}})
				continue
			}
		}
		if mode != "" && m.Method == "session/cancel" && promptID != nil {
			update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "late"}})
			send(map[string]any{"jsonrpc": "2.0", "id": promptID, "result": map[string]any{"stopReason": "cancelled"}})
			promptID = nil
			continue
		}
		switch m.Method {
		case "initialize":
			caps := map[string]any{"sessionCapabilities": map[string]any{"resume": map[string]any{}}}
			if _, ok := os.LookupEnv("FAKE_ACP_LOAD_MODEL"); ok {
				caps = map[string]any{"loadSession": true}
			}
			if slices.Contains(os.Args, "--process-per-session") {
				caps["mcpCapabilities"] = map[string]any{"http": true}
			}
			if generic {
				caps = map[string]any{"loadSession": true, "mcpCapabilities": map[string]any{"http": true}, "promptCapabilities": map[string]any{"image": true}}
			} else if os.Getenv("FAKE_AGY_NO_APPEND") != "1" {
				caps["_meta"] = map[string]any{
					"antigravity": map[string]any{
						"systemPrompt": map[string]any{"append": true},
					},
				}
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      m.ID,
				"result": map[string]any{
					"protocolVersion":   1,
					"agentCapabilities": caps,
				},
			})
		case "session/load":
			if current, ok := os.LookupEnv("FAKE_ACP_LOAD_MODEL"); ok {
				model = current
			}
			// The history comes back as updates before the answer.
			update(map[string]any{"sessionUpdate": "user_message_chunk", "content": map[string]any{"type": "text", "text": "old question"}})
			update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "replayed"}})
			update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "old1", "title": "Run old", "kind": "execute", "status": "completed"})
			send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"configOptions": configOptions(model, level)}})
			update(map[string]any{"sessionUpdate": "available_commands_update", "availableCommands": []any{map[string]any{"name": "compact", "description": "compact the session"}}})
		case "session/resume", "session/new":
			if len(m.Params.Meta) > 0 && os.Getenv("FAKE_AGY_REJECT_META") == "1" {
				send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32602, "message": "unsupported _meta"}})
				continue
			}
			if m.Method == "session/resume" && os.Getenv("FAKE_AGY_NORESUME") == "1" { // REVIEW2
				send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32002, "message": "conversation not found"}})
				continue
			}
			send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"sessionId": "s1", "configOptions": configOptions(model, level)}})
			if generic && os.Getenv("FAKE_ACP_NO_COMMANDS") != "1" {
				update(map[string]any{"sessionUpdate": "available_commands_update", "availableCommands": []any{map[string]any{"name": "compact", "description": "compact the session"}}})
			}
			// Since agy 1.5.8: context usage at start, after each model call
			// and after a model or thinking change.
			update(map[string]any{"sessionUpdate": "usage_update", "used": envInt("FAKE_ACP_USED", 25000), "size": envInt("FAKE_ACP_SIZE", 100000)})
		case "session/set_config_option":
			switch m.Params.ConfigID {
			case "model":
				previous := model
				model = strings.TrimPrefix(m.Params.Value, "vendor/")
				// Simulate an agent that ignores setting an unchanged model.
				if stale && previous != model && model == "neon" && mode != "stale-always" {
					stale = false
					if mode == "stale-late" {
						update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "late"}})
					}
					if mode == "stale-restore-failed" {
						model = previous // the agent silently kept the temporary selection
					}
				}
				if !slices.Contains(modelLevels[model], level) {
					level = "high"
				}
			case "thought", "effort":
				if !slices.Contains(modelLevels[model], m.Params.Value) {
					send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32602, "message": fmt.Sprintf("Thinking level %q is not offered for model %q", m.Params.Value, model)}})
					continue
				}
				level = m.Params.Value
				if mode == "stale-gate" && prompts == 1 && level == "high" {
					// Hold the final repair response while still serving the new run.
					id, opts := m.ID, configOptions(model, level)
					go func() {
						for {
							if _, err := os.Stat(os.Getenv("FAKE_GATE_DIR") + "/release"); err == nil {
								send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"configOptions": opts}})
								return
							}
							time.Sleep(5 * time.Millisecond)
						}
					}()
					continue
				}
			}
			send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"configOptions": configOptions(model, level)}})
		case "session/prompt":
			promptID = m.ID
			update(map[string]any{"sessionUpdate": "agent_thought_chunk", "content": map[string]any{"type": "text", "text": "thinking"}})
			update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "hello"}})
			if os.Getenv("FAKE_ACP_NO_PERMISSION") == "1" {
				update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "t1", "title": "Run ls", "kind": "execute", "status": "in_progress", "rawInput": map[string]any{"command": "ls"}})
				update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "t1", "status": "completed", "content": []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "file.txt"}}}})
				update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "done"}})
				send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"stopReason": "end_turn"}})
				continue
			}
			update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "t1", "title": "Run ls", "kind": "execute", "status": "pending", "rawInput": map[string]any{"command": "ls"}})
			send(map[string]any{"jsonrpc": "2.0", "id": 100, "method": "session/request_permission", "params": map[string]any{
				"sessionId": "s1", "toolCall": map[string]any{"toolCallId": "t1"},
				"options": []any{map[string]any{"optionId": "yes", "kind": "allow_once"}, map[string]any{"optionId": "no", "kind": "reject_once"}},
			}})
		case "":
			// The answer to our permission request.
			var r struct {
				Outcome struct {
					OptionID string `json:"optionId"`
				} `json:"outcome"`
			}
			_ = json.Unmarshal(m.Result, &r)
			if r.Outcome.OptionID == "yes" {
				update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "t1", "status": "completed", "content": []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "file.txt"}}}})
				update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "done"}})
			} else {
				update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "t1", "status": "failed"})
				update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "denied"}})
			}
			send(map[string]any{"jsonrpc": "2.0", "id": promptID, "result": map[string]any{"stopReason": "end_turn"}})
		}
	}
}

// printMode answers `agy -p /usage --output-format json` as agy does, with
// the quota FAKE_AGY_USAGE names: "" a used Gemini group and an unused Claude
// and GPT one, "3p" both used, "signed_out" no sign-in. Each run is logged.
func printMode() {
	if path := os.Getenv("FAKE_AGY_LOG"); path != "" {
		if log, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			b, _ := json.Marshal(os.Args[1:])
			_, _ = fmt.Fprintf(log, "{\"print\":%s}\n", b)
			_ = log.Close()
		}
	}
	mode := os.Getenv("FAKE_AGY_USAGE")
	if mode == "signed_out" {
		fmt.Fprintln(os.Stderr, "Error: you are not logged in. Run agy to sign in.")
		os.Exit(1)
	}
	unused := "1970-01-01T00:00:00Z"
	thirdRemaining, thirdReset := 1.0, unused
	if mode == "3p" {
		thirdRemaining, thirdReset = 0.75, "2026-11-30T10:00:00Z"
	}
	bucket := func(id, window string, remaining float64, reset string) map[string]any {
		return map[string]any{"id": id, "window": window, "remaining_fraction": remaining, "reset_time": reset}
	}
	b, _ := json.Marshal(map[string]any{"status": "SUCCESS", "command": map[string]any{"name": "usage", "data": map[string]any{"groups": []any{
		map[string]any{"name": "Gemini Models", "buckets": []any{
			bucket("gemini-weekly", "weekly", 0.84, "2026-12-03T08:08:42Z"),
			bucket("gemini-5h", "5h", 0.39, "2026-11-26T13:08:42Z"),
		}},
		map[string]any{"name": "Claude and GPT models", "buckets": []any{
			bucket("3p-weekly", "weekly", thirdRemaining, thirdReset),
			bucket("3p-5h", "5h", thirdRemaining, thirdReset),
		}},
	}}}})
	fmt.Println(string(b))
}

// envInt is the integer in the environment variable name, or def.
func envInt(name string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return def
}
