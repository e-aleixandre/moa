package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// agentSession is one agent process serving one moa session.
type agentSession struct {
	agent *Agent
	key   string
	cwd   string
	cmd   *exec.Cmd
	conn  *rpcConn
	id    string // ACP session id
	// argv is the command line the process runs: a change (permission
	// mode, MCP) reopens it at the next prompt.
	argv []string
	// onUsage receives the agent's context usage reports (usage_update).
	onUsage func(used, size int)

	mu     sync.Mutex
	queue  []turnEvent
	signal chan struct{} // non-blocking wake for the queue reader
	tools  map[string]*toolState
	// turn is true while a session/prompt is in flight; the goroutine that
	// sent it clears it. gen numbers the prompts; the output of every prompt
	// up to dropGen (a stopped turn) is discarded.
	turn    bool
	output  bool // this turn has produced output or started a tool, even if not yet relayed
	gen     int
	dropGen int
	// waiting is the prompt that arrived during a turn, sent when it ends.
	waiting *prompt
	// mark is the last user message the agent received (see messageKey).
	mark                 string
	options              []configOption
	lastUsed             time.Time
	closeOnce            sync.Once
	runSeq               int // numbers the requests; the last one owns the open turn
	configDigest         string
	fallbackSystemPrefix string
	// systemDigest identifies fallbackSystemPrefix, saved once it is sent.
	systemDigest string
	// commands are the slash commands the agent advertised.
	commands map[string]bool
}

type prompt struct {
	ctx             context.Context
	blocks          []any
	mark            string
	model, thinking string
	deferConfig     bool // Stream couldn't configure while the previous turn was active
}

type turnEvent struct {
	kind   string // text, thought, tool, permission, next, done
	text   string
	toolID string
	stop   string
	err    error
}

type toolState struct {
	id       string
	title    string
	kind     string
	status   string
	rawInput json.RawMessage
	content  []json.RawMessage
	rawOut   json.RawMessage
	perm     *permRequest
	emitted  bool // mirrored as a card
	gen      int  // the turn the call belongs to
	// orphaned: the agent ended the call's turn with the call still open (its
	// ask_question does); it will never finish.
	orphaned bool
	changed  chan struct{}
}

type permRequest struct {
	rpcID    json.RawMessage
	options  []permOption
	answered bool
	shown    bool // an approval card was emitted for it
}

type permOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

type configOption struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Category     string `json:"category"`
	CurrentValue string `json:"currentValue"`
	Options      []struct {
		Value string `json:"value"`
		Name  string `json:"name"`
	} `json:"options"`
}

// quiet reports whether the agent has no turn in flight and nothing left unread.
func (s *agentSession) quiet() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.turn && len(s.queue) == 0
}

// push queues the agent's output for the relay, dropping a stopped turn's.
func (s *agentSession) push(ev turnEvent) {
	s.mu.Lock()
	if s.gen <= s.dropGen && ev.kind != "done" {
		s.mu.Unlock()
		return
	}
	s.pushLocked(ev)
	s.mu.Unlock()
}

func (s *agentSession) pushLocked(ev turnEvent) {
	s.queue = append(s.queue, ev)
	select {
	case s.signal <- struct{}{}:
	default:
	}
}

// next blocks until an event is queued or ctx ends.
func (s *agentSession) next(ctx context.Context) (turnEvent, error) {
	for {
		s.mu.Lock()
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return turnEvent{}, err
		}
		if len(s.queue) > 0 {
			ev := s.queue[0]
			s.queue[0] = turnEvent{}
			s.queue = s.queue[1:]
			if len(s.queue) == 0 {
				s.queue = nil
			}
			s.mu.Unlock()
			return ev, nil
		}
		s.mu.Unlock()
		select {
		case <-s.signal:
		case <-s.conn.done:
			return turnEvent{}, errConnClosed
		case <-ctx.Done():
			return turnEvent{}, ctx.Err()
		}
	}
}

func (s *agentSession) tool(id string) *toolState {
	t := s.tools[id]
	if t == nil {
		t = &toolState{id: id, gen: s.gen, changed: make(chan struct{})}
		s.tools[id] = t
	}
	return t
}

// touch wakes whoever waits on t. Caller holds s.mu.
func (t *toolState) touch() {
	close(t.changed)
	t.changed = make(chan struct{})
}

type toolUpdate struct {
	SessionUpdate string            `json:"sessionUpdate"`
	ToolCallID    string            `json:"toolCallId"`
	Title         *string           `json:"title"`
	Kind          *string           `json:"kind"`
	Status        *string           `json:"status"`
	RawInput      json.RawMessage   `json:"rawInput"`
	RawOutput     json.RawMessage   `json:"rawOutput"`
	Content       []json.RawMessage `json:"content"`
}

func (s *agentSession) mergeTool(u toolUpdate) *toolState {
	s.output = true // pending calls and permission requests also preclude replay
	t := s.tool(u.ToolCallID)
	if u.Title != nil {
		t.title = *u.Title
	}
	if u.Kind != nil {
		t.kind = *u.Kind
	}
	if u.Status != nil {
		t.status = *u.Status
	}
	if len(u.RawInput) > 0 {
		t.rawInput = u.RawInput
	}
	if len(u.RawOutput) > 0 {
		t.rawOut = u.RawOutput
	}
	if u.Content != nil {
		t.content = u.Content
	}
	t.touch()
	return t
}

// onMessage handles what the agent sends: session/update notifications and its
// requests to the client.
func (s *agentSession) onMessage(m rpcMessage) {
	switch m.Method {
	case "session/update":
		var p struct {
			Update json.RawMessage `json:"update"`
		}
		if json.Unmarshal(m.Params, &p) != nil {
			return
		}
		var head struct {
			SessionUpdate string `json:"sessionUpdate"`
			Content       struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		_ = json.Unmarshal(p.Update, &head)
		switch head.SessionUpdate {
		case "agent_message_chunk", "agent_thought_chunk":
			s.mu.Lock()
			s.output = true // even content moa doesn't render precludes replay
			s.mu.Unlock()
			if head.Content.Type == "text" && head.Content.Text != "" {
				kind := "text"
				if head.SessionUpdate == "agent_thought_chunk" {
					kind = "thought"
				}
				s.push(turnEvent{kind: kind, text: head.Content.Text})
			}
		case "available_commands_update":
			var u struct {
				Commands []struct {
					Name string `json:"name"`
				} `json:"availableCommands"`
			}
			if json.Unmarshal(p.Update, &u) == nil {
				s.mu.Lock()
				if s.commands == nil {
					s.commands = map[string]bool{}
				}
				for _, c := range u.Commands {
					s.commands[strings.TrimPrefix(c.Name, "/")] = true
				}
				s.mu.Unlock()
			}
		case "usage_update":
			var u struct {
				Used int `json:"used"`
				Size int `json:"size"`
			}
			if json.Unmarshal(p.Update, &u) == nil && u.Size > 0 && s.onUsage != nil {
				s.onUsage(u.Used, u.Size)
			}
		case "tool_call", "tool_call_update":
			var u toolUpdate
			if json.Unmarshal(p.Update, &u) != nil || u.ToolCallID == "" {
				return
			}
			s.mu.Lock()
			t := s.mergeTool(u)
			ready := !t.emitted && t.status != "" && t.status != "pending"
			s.mu.Unlock()
			if ready {
				s.push(turnEvent{kind: "tool", toolID: u.ToolCallID})
			}
		default:
			slog.Debug("acp: update ignored", "type", head.SessionUpdate)
		}
	case "session/request_permission":
		var p struct {
			ToolCall toolUpdate   `json:"toolCall"`
			Options  []permOption `json:"options"`
		}
		if json.Unmarshal(m.Params, &p) != nil || p.ToolCall.ToolCallID == "" {
			_ = s.conn.replyError(m.ID, -32602, "invalid params")
			return
		}
		s.mu.Lock()
		t := s.mergeTool(p.ToolCall)
		t.perm = &permRequest{rpcID: m.ID, options: p.Options}
		s.mu.Unlock()
		s.push(turnEvent{kind: "permission", toolID: p.ToolCall.ToolCallID})
	default:
		if len(m.ID) > 0 {
			// moa advertises no fs, terminal or elicitation capability.
			_ = s.conn.replyError(m.ID, -32601, "method not supported by moa: "+m.Method)
		}
	}
}

// answer resolves a pending permission request with the first option of the
// wanted kind ("allow" or "reject"), once.
func (s *agentSession) answer(t *toolState, allow bool) {
	s.mu.Lock()
	perm := t.perm
	if perm == nil || perm.answered {
		s.mu.Unlock()
		return
	}
	perm.answered = true
	s.mu.Unlock()
	want := "reject"
	if allow {
		want = "allow"
	}
	for _, kind := range []string{want + "_once", want + "_always"} {
		for _, o := range perm.options {
			if o.Kind == kind {
				_ = s.conn.reply(perm.rpcID, map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": o.OptionID}})
				return
			}
		}
	}
	_ = s.conn.reply(perm.rpcID, map[string]any{"outcome": map[string]any{"outcome": "cancelled"}})
}

// startPrompt sends one prompt and owns its turn: when the agent answers, it ends
// the turn, sends the prompt that waited for it, or reports the end to the
// relay. Caller holds s.mu.
func (s *agentSession) startPrompt(p prompt) {
	s.turn = true
	s.output = false
	s.gen++
	gen := s.gen
	s.mark = p.mark
	key, acpID, mark, done := s.key, s.id, s.mark, s.conn.done
	go func() {
		s.agent.saveMarkForSession(key, acpID, mark, done)
		stop, err := s.sendPrompt(p, gen)
		s.mu.Lock()
		s.turn = false
		next := s.waiting
		s.waiting = nil
		stopped := gen <= s.dropGen || p.ctx.Err() != nil
		if stopped {
			s.dropGen = gen
			s.queue = nil
		}
		// Stop may have been followed by a new run while the old RPC was
		// unwinding. Its prompt owns a separate context and must not inherit
		// the old error or a reply boundary.
		if next != nil && next.ctx.Err() == nil && (err == nil || stopped) {
			if !stopped {
				s.pushLocked(turnEvent{kind: "next"})
			}
			s.startPrompt(*next)
		} else if !stopped {
			// Publish the end before releasing a tool watcher or a new turn.
			s.pushLocked(turnEvent{kind: "done", stop: stop, err: err})
		}
		s.orphanOpenCalls(gen)
		s.mu.Unlock()
	}()
}

// orphanOpenCalls releases whoever watches a call of turn gen that the agent left
// open. Caller holds s.mu.
func (s *agentSession) orphanOpenCalls(gen int) {
	for _, t := range s.tools {
		if t.gen == gen && t.status != "completed" && t.status != "failed" && !t.orphaned {
			t.orphaned = true
			t.touch()
		}
	}
}

// stop ends what moa waits on (Stop): it cancels the agent's turn, answers its
// pending permission requests "cancelled" as ACP asks, and drops the prompt
// that waited and the stopped turn's remaining output.
func (s *agentSession) stop(run int) {
	s.mu.Lock()
	// The callback and relay can both outlive the Stream that owns them.
	if s.runSeq != run {
		s.mu.Unlock()
		return
	}
	turn, gen := s.turn && s.gen > s.dropGen, s.gen
	s.dropGen = s.gen
	s.queue = nil
	s.waiting = nil
	var pending []*permRequest
	for _, t := range s.tools {
		if t.perm != nil && !t.perm.answered {
			t.perm.answered = true
			pending = append(pending, t.perm)
		}
	}
	s.mu.Unlock()
	if turn {
		_ = s.conn.notifyIf("session/cancel", map[string]any{"sessionId": s.id}, func() error {
			s.mu.Lock()
			defer s.mu.Unlock()
			if gen != s.gen {
				return context.Canceled
			}
			return nil
		})
	}
	for _, perm := range pending {
		_ = s.conn.reply(perm.rpcID, map[string]any{"outcome": map[string]any{"outcome": "cancelled"}})
	}
}

// Retry a rejected prompt inside its original turn, without moving the mark,
// rebuilding the blocks or disturbing a waiting prompt. Never recurse.
func (s *agentSession) sendPrompt(p prompt, gen int) (string, error) {
	// A stopped repair may have left the agent on the temporary model.
	if p.deferConfig {
		if err := s.configure(p.ctx, p.model, p.thinking, false); err != nil {
			return "", err
		}
	}
	params := map[string]any{"sessionId": s.id, "prompt": p.blocks}
	send := func(guard func() error) (string, error) {
		var res struct {
			StopReason string `json:"stopReason"`
		}
		err := s.conn.callIf(p.ctx, "session/prompt", params, &res, guard)
		return res.StopReason, err
	}
	stop, err := send(nil)
	re, ok := err.(*rpcError)
	if !ok || s.agent.StaleModelError == nil || !s.agent.StaleModelError(re.Error()) || !s.canRepair(p.ctx, gen) {
		return stop, err
	}
	ctx, cancel := context.WithTimeout(p.ctx, 30*time.Second)
	repairErr := s.configure(ctx, p.model, p.thinking, true)
	cancel()
	if repairErr != nil {
		return "", fmt.Errorf("%w; refreshing model: %w", err, repairErr)
	}
	return send(func() error {
		if !s.canRepair(p.ctx, gen) {
			return err
		}
		return nil
	})
}

// The reader processes updates in wire order before delivering the RPC
// error. Check again after configuring in case Stop arrived meanwhile.
func (s *agentSession) canRepair(ctx context.Context, gen int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return ctx.Err() == nil && gen > s.dropGen && !s.output && findOption(s.options, "model") != nil
}

// configure applies the requested model, then selects the thought level
// from that model's options. Only the turn owner touches options during a
// prompt; Stream configures them only between turns.
func (s *agentSession) configure(ctx context.Context, model, thinking string, refresh bool) error {
	o := findOption(s.options, "model")
	if refresh && model == "" && o != nil {
		model = o.CurrentValue // refresh the agent's own default
		if model == "" {
			return fmt.Errorf("agent did not report a model to refresh")
		}
	}
	// Never fall back to another model: it may use a different quota.
	if o != nil && model != "" && !o.offers(model) {
		return fmt.Errorf("%s doesn't offer the model %q right now: pick one of its models", s.agent.Label, model)
	}
	setModel := o != nil && model != "" && (refresh || o.CurrentValue != model)
	if setModel {
		if refresh && o.CurrentValue == model {
			s.switchAway(ctx, o)
		}
		if err := s.setOption(ctx, o, model); err != nil {
			// Don't trust a cached selection after a failed restore.
			o.CurrentValue = ""
			return err
		}
		if got := findOption(s.options, "model"); refresh && (got == nil || got.CurrentValue != model) {
			return fmt.Errorf("agent did not restore model %q", model)
		}
	}
	if lvl := thoughtLevel(s, thinking); lvl != "" {
		o := findOption(s.options, "thought_level")
		// Setting the model can reset the effective thought level.
		if setModel || o.CurrentValue != lvl {
			return s.setOption(ctx, o, lvl)
		}
	}
	return nil
}

// An agent can ignore an unchanged selection. As in model discovery, switch
// away without prompting the other model. Even if this is rejected the caller
// always sets the target, also covering agents with just one model.
func (s *agentSession) switchAway(ctx context.Context, o *configOption) {
	for _, c := range o.Options {
		if c.Value != "" && c.Value != o.CurrentValue {
			_, _ = s.setConfigOption(ctx, o.ID, c.Value)
			return
		}
	}
}

func (s *agentSession) setOption(ctx context.Context, o *configOption, value string) error {
	opts, err := s.setConfigOption(ctx, o.ID, value)
	if err != nil {
		return fmt.Errorf("set %s: %w", o.Category, err)
	}
	if len(opts) > 0 {
		s.options = opts
	} else {
		o.CurrentValue = value
	}
	return nil
}

func (o *configOption) offers(value string) bool {
	for _, c := range o.Options {
		if c.Value == value {
			return true
		}
	}
	return false
}

// setConfigOption returns the options that come with the new selection.
func (s *agentSession) setConfigOption(ctx context.Context, configID, value string) ([]configOption, error) {
	var res struct {
		ConfigOptions []configOption `json:"configOptions"`
	}
	err := s.conn.call(ctx, "session/set_config_option", map[string]any{"sessionId": s.id, "configId": configID, "value": value}, &res)
	return res.ConfigOptions, err
}

func (s *agentSession) close() {
	s.closeOnce.Do(func() {
		if s.cmd != nil && s.cmd.Process != nil {
			killProcessGroup(s.cmd)
			_ = s.cmd.Wait()
		}
	})
}

// resultText renders an the agent tool call's outcome for its card. Caller holds
// the session's mu.
func (t *toolState) resultText() string {
	var b strings.Builder
	for _, raw := range t.content {
		var c struct {
			Type    string `json:"type"`
			Content struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			Path    string  `json:"path"`
			OldText *string `json:"oldText"`
			NewText string  `json:"newText"`
		}
		if json.Unmarshal(raw, &c) != nil {
			continue
		}
		switch c.Type {
		case "content":
			if c.Content.Type == "text" {
				b.WriteString(c.Content.Text)
				b.WriteString("\n")
			}
		case "diff":
			fmt.Fprintf(&b, "--- %s\n", c.Path)
			if c.OldText != nil {
				for _, l := range strings.Split(*c.OldText, "\n") {
					b.WriteString("-" + l + "\n")
				}
			}
			for _, l := range strings.Split(c.NewText, "\n") {
				b.WriteString("+" + l + "\n")
			}
		}
	}
	if b.Len() == 0 && len(t.rawOut) > 0 {
		b.WriteString(rawString(t.rawOut))
	}
	if b.Len() == 0 {
		b.WriteString(t.status)
	}
	return strings.TrimRight(b.String(), "\n")
}
