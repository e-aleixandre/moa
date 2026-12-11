package acp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// idleTimeout closes an agent process nobody has used for this long; the
// next message resumes its conversation in a new process.
const idleTimeout = 15 * time.Minute

// Provider runs one agent: one process per moa session.
type Provider struct {
	Version string // moa's version, sent as clientInfo
	// CWD returns a moa session's working directory, where the agent runs
	// (and finds the project's AGENTS.md). Set by the server.
	CWD func(sessionID string) string
	// FullAccess reports whether a moa session approves every tool call
	// itself (permission mode yolo). Set by the server.
	FullAccess func(sessionID string) bool
	// SessionSetup returns what moa adds to a session's agent (MCP servers,
	// context). Set by the server.
	SessionSetup func(sessionID string) SessionConfig

	agent      Agent
	configured bool // from "acp_agents"

	mu       sync.Mutex
	sessions map[string]*agentSession
	calls    map[string]call   // moa tool call id → agent call, for the mirror tools
	usage    map[string][2]int // moa session → the agent's last context usage (used, size)
	reaper   sync.Once
	reapStop chan struct{}
	closed   bool
}

// New returns a provider for agent.
func New(agent Agent, version string) *Provider {
	return &Provider{Version: version, agent: agent, sessions: map[string]*agentSession{}, calls: map[string]call{}, usage: map[string][2]int{}}
}

// Name is the provider id of the agent's models.
func (p *Provider) Name() string { return p.agent.Name }

// Label names the agent in the UI.
func (p *Provider) Label() string { return p.agent.Label }

// Stream sends the agent the user messages that came after the last one it
// received (the mark), as one prompt, or continues the the agent turn whose tool
// call moa just mirrored; it streams the agent's output until its next tool call or
// the end of its turn.
func (p *Provider) Stream(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
	sessionID := sessionIDFromKey(req.Options.PromptCacheKey)
	if sessionID == "" {
		return nil, core.NoAutoRetry(fmt.Errorf("a %s model runs as a session of its own, not as a subagent or helper model", p.agent.Label))
	}
	a := &p.agent
	s := p.existing(sessionID)
	saved := a.loadEntry(sessionID)
	mark := saved.Mark
	freshCut := s == nil && saved.ACP == "" && saved.Mark != ""
	if s != nil {
		s.mu.Lock()
		mark = s.mark
		s.mu.Unlock()
	}
	next, needFreshACP, err := a.planPrompt(req.Messages, mark, freshCut)
	if err != nil {
		return nil, core.NoAutoRetry(p.labeled(err))
	}
	p.rejectDenied(sessionID, req.Messages)

	// A changed command line (permission mode), a bridged switch back to
	// this agent, or updated MCP/prompt setup takes effect at the next
	// prompt, reopening the agent cleanly.
	fullAccess := p.FullAccess != nil && p.FullAccess(sessionID)
	var setup SessionConfig
	if p.SessionSetup != nil {
		setup = p.SessionSetup(sessionID)
	}
	if s != nil && next != nil && s.quiet() && (!slices.Equal(s.argv, p.argv(fullAccess, setup)) || needFreshACP || s.configDigest != setup.ConfigDigest) {
		p.drop(sessionID, s)
		s = nil
	}
	opened := false
	if s == nil {
		if next == nil {
			return nil, core.NoAutoRetry(p.labeled(ErrNothingToSend))
		}
		var err error
		if s, err = p.open(ctx, sessionID, fullAccess, needFreshACP, setup); err != nil {
			return nil, core.NoAutoRetry(err)
		}
		opened = true
	}
	s.mu.Lock()
	s.lastUsed = time.Now()
	s.runSeq++
	run := s.runSeq
	idle := !s.turn && len(s.queue) == 0
	s.mu.Unlock()
	if idle && next == nil {
		return nil, core.NoAutoRetry(p.labeled(ErrNothingToSend))
	}
	if !s.turnRunning() && next != nil {
		// A model picked by name runs on that model or not at all: running
		// the agent's current one instead could spend another plan's quota.
		if value := a.modelValue(req.Model.ID); value != "" && !s.offers("model", value) {
			return nil, core.NoAutoRetry(fmt.Errorf("%s doesn't offer the model %q right now: pick one of its models", a.Label, value))
		}
		if err := s.setOption(ctx, "model", a.modelValue(req.Model.ID)); err != nil {
			return nil, core.NoAutoRetry(p.labeled(err))
		}
		if lvl := thoughtLevel(s, req.Options.ThinkingLevel); lvl != "" {
			if err := s.setOption(ctx, "thought_level", lvl); err != nil {
				return nil, core.NoAutoRetry(p.labeled(err))
			}
		}
	}
	if next != nil {
		s.mu.Lock()
		if !opened {
			// Recomputed under the lock that decides: the turn may have ended
			// meanwhile and sent the earlier waiting prompt, moving the mark.
			// Avoid overwriting a freshly bridged prompt whose open cleared mark.
			next, _, err = a.planPrompt(req.Messages, s.mark)
			if err != nil {
				s.mu.Unlock()
				return nil, core.NoAutoRetry(p.labeled(err))
			}
		}
		switch {
		case next == nil:
		case s.turn:
			next = s.withFallbackSystem(next)
			// A message that arrives during a turn waits for it to end: a
			// session/prompt sent mid-turn can kill the session
			// (antigravity-cli #1448). It replaces an earlier waiting one,
			// since it carries every message after the mark.
			s.waiting = next
		default:
			next = s.withFallbackSystem(next)
			s.startPrompt(*next)
		}
		s.mu.Unlock()
	}
	// The run's context ends with the run. If the agent's turn is still open then
	// (Stop, even on an approval card, an error, a deleted session), cancel
	// it; after a normal end there is no turn and this does nothing.
	context.AfterFunc(ctx, func() {
		s.mu.Lock()
		mine := s.turn && s.runSeq == run
		s.mu.Unlock()
		if mine {
			s.stop()
		}
	})

	ch := make(chan core.AssistantEvent, 64)
	go p.relay(ctx, s, req.Model, ch)
	return ch, nil
}

// agentError is an error whose message names the agent (%s): the provider
// returns it labeled (labeled), and errors.Is still finds it.
type agentError struct {
	format string
	model  bool // named by its models' label, not the agent's
}

func (e *agentError) Error() string { return fmt.Sprintf(e.format, "the agent") }

type labeledError struct {
	err   *agentError
	label string
}

func (e *labeledError) Error() string { return fmt.Sprintf(e.err.format, e.label) }
func (e *labeledError) Unwrap() error { return e.err }

// labeled names the agent in err when err is one of the agentErrors.
func (p *Provider) labeled(err error) error {
	ae, ok := err.(*agentError)
	if !ok {
		return err
	}
	label := p.agent.Label
	if ae.model {
		label = p.agent.modelLabel()
	}
	return &labeledError{err: ae, label: label}
}

// ErrNothingToSend is returned when a request carries no new user message
// and the agent has no turn in flight: there is nothing to ask it, and moa
// never repeats an earlier prompt on its own.
var ErrNothingToSend error = &agentError{format: "nothing new to send to %s: write a message"}

// ErrResumeFailed is returned when the agent can't reopen the conversation
// of a session that already has one.
var ErrResumeFailed error = &agentError{format: "this conversation couldn't be reopened in %s: start a new session to continue", model: true}

// ErrHistoryDiverged is returned when the last message the agent received is
// no longer in the session's history (it was rewound or edited elsewhere).
var ErrHistoryDiverged error = &agentError{format: "this conversation no longer matches %s's own history. Start a new session to continue", model: true}

// withFallbackSystem prepends the session's context the agent did not take
// at session open to the first prompt that goes, once, and records that the
// conversation has it. Caller holds s.mu.
func (s *agentSession) withFallbackSystem(next *prompt) *prompt {
	if s.fallbackSystemPrefix == "" {
		return next
	}
	next = prependFallbackSystemPrefix(next, s.fallbackSystemPrefix)
	s.fallbackSystemPrefix = ""
	a, key, acpID, digest := s.agent, s.key, s.id, s.systemDigest
	a.updateEntry(key, func(e *entry) {
		if e.ACP == acpID {
			e.System = digest
		}
	})
	return next
}

func (s *agentSession) turnRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turn
}

// newPrompt collects the user messages after the one keyed mark (all of them
// when mark is empty). ok is false when mark is not in msgs.
func newPrompt(msgs []core.Message, mark string) (*prompt, bool) {
	start := 0
	if mark != "" {
		start = -1
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role == "user" && messageKey(msgs[i]) == mark {
				start = i + 1
				break
			}
		}
		if start < 0 {
			return nil, false
		}
	}
	var blocks []any
	last := ""
	for _, m := range msgs[start:] {
		if b := promptBlocks(m); len(b) > 0 {
			blocks = append(blocks, b...)
			last = messageKey(m)
		}
	}
	if len(blocks) == 0 {
		return nil, true
	}
	return &prompt{blocks: blocks, mark: last}, true
}

// messageKey identifies a user message across requests: its MsgID, which the
// loop assigns to every message it keeps, or a digest of it otherwise.
func messageKey(m core.Message) string {
	if m.MsgID != "" {
		return m.MsgID
	}
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%d\x00", m.Timestamp)
	for _, c := range m.Content {
		_, _ = fmt.Fprintf(h, "%s\x00%s\x00%s\x00", c.Type, c.Text, c.Data)
	}
	return "h:" + hex.EncodeToString(h.Sum(nil)[:12])
}

// rejectDenied answers "reject" to the approvals the gate denied: their tool
// results follow the last assistant message.
func (p *Provider) rejectDenied(sessionID string, msgs []core.Message) {
	for i := len(msgs) - 1; i >= 0 && msgs[i].Role != "assistant"; i-- {
		m := msgs[i]
		if m.Role != "tool_result" || m.ToolName != p.agent.ApprovalTool || !m.IsError {
			continue
		}
		if c, ok := p.takeCall(sessionID, m.ToolCallID); ok {
			c.s.mu.Lock()
			t := c.s.tools[c.toolID]
			c.s.mu.Unlock()
			if t != nil {
				c.s.answer(t, false)
			}
		}
	}
}

// call is a mirrored the agent tool call, by its moa tool call id.
type call struct {
	session string
	s       *agentSession
	toolID  string
	approve bool
}

// callID names the agent's call toolID in moa: unique per moa session (the agent's ids
// are only unique within its own process) and in the charset every
// provider accepts for tool call ids.
func callID(sessionID, toolID string, approval bool) string {
	id := sessionID + "_" + toolID
	if approval {
		id += "_approve"
	}
	return strings.Map(func(r rune) rune {
		if r == '_' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, id)
}

func (p *Provider) takeCall(sessionID, id string) (call, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.calls[id]
	if ok && c.session == sessionID {
		delete(p.calls, id)
		return c, true
	}
	return call{}, false
}

// relay turns the agent's events into one assistant message.
func (p *Provider) relay(ctx context.Context, s *agentSession, model core.Model, ch chan<- core.AssistantEvent) {
	defer close(ch)
	emit := func(ev core.AssistantEvent) bool {
		select {
		case ch <- ev:
			return true
		case <-ctx.Done():
			s.stop()
			return false
		}
	}
	msg := core.Message{Role: "assistant", Provider: p.agent.Name, Model: model.ID, Timestamp: time.Now().Unix()}
	start := msg
	if !emit(core.AssistantEvent{Type: core.ProviderEventStart, Partial: &start}) {
		return
	}
	cur := "" // kind of the open block
	appendDelta := func(kind, delta string) bool {
		if cur != kind {
			cur = kind
			if kind == "text" {
				msg.Content = append(msg.Content, core.TextContent(""))
				if !emit(core.AssistantEvent{Type: core.ProviderEventTextStart, ContentIndex: len(msg.Content) - 1}) {
					return false
				}
			} else {
				msg.Content = append(msg.Content, core.ThinkingContent(""))
				if !emit(core.AssistantEvent{Type: core.ProviderEventThinkingStart, ContentIndex: len(msg.Content) - 1}) {
					return false
				}
			}
		}
		i := len(msg.Content) - 1
		if kind == "text" {
			msg.Content[i].Text += delta
			return emit(core.AssistantEvent{Type: core.ProviderEventTextDelta, ContentIndex: i, Delta: delta})
		}
		msg.Content[i].Thinking += delta
		return emit(core.AssistantEvent{Type: core.ProviderEventThinkingDelta, ContentIndex: i, Delta: delta})
	}
	// finishCall ends the message with the agent's call as a tool call moa runs.
	finishCall := func(toolID string, approval bool) {
		s.mu.Lock()
		t := s.tools[toolID]
		args := map[string]any{"title": t.title, "kind": t.kind, "agent": p.agent.Label}
		var in any
		if len(t.rawInput) > 0 && json.Unmarshal(t.rawInput, &in) == nil {
			args["input"] = in
		}
		s.mu.Unlock()
		name := p.agent.MirrorTool
		if approval {
			name = p.agent.ApprovalTool
		}
		id := callID(s.key, toolID, approval)
		p.mu.Lock()
		p.calls[id] = call{session: s.key, s: s, toolID: toolID, approve: approval}
		p.mu.Unlock()
		msg.Content = append(msg.Content, core.ToolCallContent(id, name, args))
		i := len(msg.Content) - 1
		msg.StopReason = "tool_use"
		emitted := emit(core.AssistantEvent{Type: core.ProviderEventToolCallStart, ContentIndex: i, ToolCallID: id, ToolName: name}) &&
			emit(core.AssistantEvent{Type: core.ProviderEventToolCallEnd, ContentIndex: i, ToolCallID: id, ToolName: name}) &&
			emit(core.AssistantEvent{Type: core.ProviderEventDone, Message: &msg})
		if !emitted {
			p.mu.Lock()
			delete(p.calls, id)
			p.mu.Unlock()
		}
	}

	for {
		ev, err := s.next(ctx)
		if err != nil {
			if ctx.Err() != nil {
				s.stop()
				return
			}
			emit(core.AssistantEvent{Type: core.ProviderEventError, Error: core.NoAutoRetry(fmt.Errorf("%s: %w", p.agent.Name, err))})
			return
		}
		switch ev.kind {
		case "text", "thought":
			if !appendDelta(ev.kind, ev.text) {
				return
			}
		case "tool", "permission":
			approval := ev.kind == "permission"
			s.mu.Lock()
			t := s.tools[ev.toolID]
			emitCall := false
			if t != nil && !approval && !t.emitted {
				emitCall = true
			}
			if t != nil && approval && t.perm != nil && !t.perm.answered && !t.perm.shown {
				t.perm.shown = true
				emitCall = true
			}
			if emitCall {
				t.emitted = true
			}
			s.mu.Unlock()
			if emitCall {
				finishCall(ev.toolID, approval)
				return
			}
		case "next":
			// The turn ended and the prompt that waited for it started. A
			// reply already streamed ends with "continue" so the loop asks
			// for the next one; with nothing streamed yet, this message is
			// the next reply.
			if len(msg.Content) == 0 {
				continue
			}
			msg.StopReason = "continue"
			emit(core.AssistantEvent{Type: core.ProviderEventDone, Message: &msg})
			return
		case "done":
			if ev.err != nil {
				emit(core.AssistantEvent{Type: core.ProviderEventError, Error: core.NoAutoRetry(fmt.Errorf("%s: %w", p.agent.Name, ev.err))})
				return
			}
			msg.StopReason = "stop"
			if ev.stop == "max_tokens" {
				msg.StopReason = "max_tokens"
			}
			if len(msg.Content) == 0 {
				msg.Content = append(msg.Content, core.TextContent(""))
			}
			emit(core.AssistantEvent{Type: core.ProviderEventDone, Message: &msg})
			return
		}
	}
}

// ProviderTool resolves the mirror tools of the agent's tool calls.
func (p *Provider) ProviderTool(name string) (core.Tool, bool) {
	if name != p.agent.MirrorTool && name != p.agent.ApprovalTool {
		return core.Tool{}, false
	}
	return core.Tool{
		Name:        name,
		Label:       p.agent.Label,
		Description: "A tool call " + p.agent.Label + " runs itself; moa shows it.",
		Parameters:  json.RawMessage(`{"type":"object"}`),
		Execute: func(ctx context.Context, _ map[string]any, _ func(core.Result)) (core.Result, error) {
			return p.watch(ctx, core.ToolCallIDFromContext(ctx))
		},
	}, true
}

// watch waits for the agent's tool call to finish, approving it first when the
// user allowed its approval card.
func (p *Provider) watch(ctx context.Context, id string) (core.Result, error) {
	p.mu.Lock()
	c, ok := p.calls[id]
	delete(p.calls, id)
	p.mu.Unlock()
	if !ok {
		return core.ErrorResult(p.agent.Label + " no longer runs this call (moa restarted or the session closed)."), nil
	}
	s := c.s
	s.mu.Lock()
	t := s.tools[c.toolID]
	s.mu.Unlock()
	if t == nil {
		return core.ErrorResult("unknown " + p.agent.Label + " call"), nil
	}
	if c.approve {
		s.answer(t, true)
	}
	for {
		s.mu.Lock()
		status, changed := t.status, t.changed
		asking := t.perm != nil && !t.perm.answered
		orphaned, question := t.orphaned, p.agent.QuestionTitle != "" && t.title == p.agent.QuestionTitle
		var text string
		if status == "completed" || status == "failed" {
			text = t.resultText()
			// The card keeps the result; the agent's copy is no longer needed.
			t.content, t.rawOut, t.rawInput = nil, nil, nil
		}
		s.mu.Unlock()
		switch {
		case status == "completed":
			return core.TextResult(text), nil
		case status == "failed":
			return core.ErrorResult(text), nil
		case asking:
			// The agent now asks about this call: the approval card comes next.
			return core.TextResult(p.agent.Label + " asks for your approval."), nil
		case orphaned && question:
			// The card shows the question; the answer is the next message.
			return core.TextResult(p.agent.modelLabel() + " is waiting for your answer: reply in a message."), nil
		case orphaned:
			return core.TextResult(p.agent.Label + " ended its turn before this call finished."), nil
		}
		select {
		case <-changed:
		case <-s.conn.done:
			return core.ErrorResult(p.agent.Label + " stopped."), nil
		case <-ctx.Done():
			s.stop()
			return core.Result{}, ctx.Err()
		}
	}
}

func (p *Provider) existing(sessionID string) *agentSession {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.sessions[sessionID]
	if s != nil {
		select {
		case <-s.conn.done:
			delete(p.sessions, sessionID)
			p.purgeCallsLocked("", s)
			go s.close() // the agent exited on its own: reap it
			return nil
		default:
		}
	}
	return s
}

// argv is the command line of a process for a session.
func (p *Provider) argv(fullAccess bool, setup SessionConfig) []string {
	path, args := p.agent.Command(fullAccess, len(setup.MCPServers) > 0)
	return append([]string{path}, args...)
}

// initialize opens the protocol and returns what the agent advertised.
func (p *Provider) initialize(ctx context.Context, s *agentSession) (Capabilities, error) {
	type caps struct {
		LoadSession     bool `json:"loadSession"`
		MCPCapabilities struct {
			HTTP bool `json:"http"`
		} `json:"mcpCapabilities"`
		SessionCapabilities struct {
			Resume json.RawMessage `json:"resume"`
		} `json:"sessionCapabilities"`
		Meta json.RawMessage `json:"_meta"`
	}
	var res struct {
		AgentCapabilities caps `json:"agentCapabilities"`
	}
	if err := s.conn.call(ctx, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{},
		"clientInfo":         map[string]any{"name": "moa", "version": p.Version},
	}, &res); err != nil {
		return Capabilities{}, fmt.Errorf("%s: initialize: %w", p.agent.Name, err)
	}
	c := res.AgentCapabilities
	resume := len(c.SessionCapabilities.Resume) > 0 && string(c.SessionCapabilities.Resume) != "null"
	return Capabilities{HTTPMCP: c.MCPCapabilities.HTTP, LoadSession: c.LoadSession, Resume: resume, Meta: c.Meta}, nil
}

// open starts the agent for a moa session and reopens its previous
// conversation when there is one, unless forceNew starts a fresh one (e.g.
// after switching back from another model).
func (p *Provider) open(ctx context.Context, sessionID string, fullAccess, forceNew bool, setup SessionConfig) (*agentSession, error) {
	p.reaper.Do(func() {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return
		}
		stop := make(chan struct{})
		p.reapStop = stop
		p.mu.Unlock()
		go p.reap(stop)
	})
	a := &p.agent
	var cwd string
	if p.CWD != nil {
		cwd = p.CWD(sessionID)
	}
	if cwd == "" {
		cwd, _ = os.UserHomeDir()
	}
	s, err := p.start(cwd, fullAccess, len(setup.MCPServers) > 0)
	if err != nil {
		return nil, err
	}
	saved := a.loadEntry(sessionID)
	s.key = sessionID
	s.mark = saved.Mark
	s.configDigest = setup.ConfigDigest
	s.onUsage = func(used, size int) {
		p.mu.Lock()
		p.usage[sessionID] = [2]int{used, size}
		p.mu.Unlock()
	}
	fail := func(err error) (*agentSession, error) {
		s.close()
		return nil, p.labeled(err)
	}
	initCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	caps, err := p.initialize(initCtx, s)
	if err != nil {
		return fail(err)
	}

	system := setup.SystemPrompt
	if system != "" && a.SystemNote != "" {
		system += "\n\n" + a.SystemNote
	}
	setup.SystemPrompt = system
	type openRes struct {
		SessionID     string         `json:"sessionId"`
		ConfigOptions []configOption `json:"configOptions"`
	}
	var res openRes
	params := map[string]any{"cwd": cwd, "mcpServers": []any{}}
	if len(setup.MCPServers) > 0 {
		if caps.HTTPMCP {
			servers := make([]MCPServer, len(setup.MCPServers))
			for i, srv := range setup.MCPServers {
				if srv.Headers == nil {
					srv.Headers = []MCPHeader{}
				}
				servers[i] = srv
			}
			params["mcpServers"] = servers
		} else {
			slog.Warn("acp: agent did not advertise mcpCapabilities.http; omitting mcpServers", "agent", a.Name, "session", sessionID)
		}
	}
	carried := false
	if a.SessionMeta != nil {
		var meta map[string]any
		if meta, carried = a.SessionMeta(caps, setup); len(meta) > 0 {
			params["_meta"] = meta
		}
	}
	fallback := func() {
		if system != "" && !carried {
			s.fallbackSystemPrefix = system
			s.systemDigest = digest(system)
		}
	}

	callSessionOpen := func(method string) error {
		err := s.conn.call(initCtx, method, params, &res)
		var re *rpcError
		if err != nil && errors.As(err, &re) && re.Code == -32602 && params["_meta"] != nil {
			slog.Warn("acp: session open rejected _meta; retrying without _meta", "agent", a.Name, "method", method, "session", sessionID, "error", err)
			delete(params, "_meta")
			carried = false
			res = openRes{}
			err = s.conn.call(initCtx, method, params, &res)
		}
		return err
	}

	resumed := false
	if prev := saved.ACP; prev != "" && !forceNew {
		// session/resume reopens the conversation as it is; session/load
		// replays it first, which push drops: no prompt has been sent yet.
		method := ""
		switch {
		case caps.Resume:
			method = "session/resume"
		case caps.LoadSession:
			method = "session/load"
		}
		err := errors.New("the agent can't reopen a conversation")
		if method != "" {
			params["sessionId"] = prev
			err = callSessionOpen(method)
			delete(params, "sessionId")
		}
		if err == nil {
			res.SessionID = prev
			resumed = true
			if method == "session/load" {
				// Calls the replay recreated are over; their ids may come again.
				s.mu.Lock()
				s.tools = map[string]*toolState{}
				s.mu.Unlock()
			}
		} else if saved.Mark != "" {
			// A new conversation would not know what moa's transcript shows.
			slog.Warn("acp: resume failed", "agent", a.Name, "session", sessionID, "error", err)
			return fail(ErrResumeFailed)
		}
	}
	if !resumed {
		if err := callSessionOpen("session/new"); err != nil {
			var re *rpcError
			if errors.As(err, &re) && re.Code == -32000 {
				// ACP's auth_required.
				if a.SignInHint != "" {
					return fail(errors.New(a.SignInHint))
				}
				return fail(fmt.Errorf("%s is not signed in: sign in to it on the server (%w)", a.Label, err))
			}
			return fail(fmt.Errorf("%s: session/new: %w", a.Name, err))
		}
		if forceNew {
			s.mark = ""
		}
		a.updateEntry(sessionID, func(e *entry) {
			e.ACP, e.System = res.SessionID, ""
			if forceNew {
				e.Mark = ""
			}
		})
	}
	// A reopened conversation already has the context it was given, unless
	// it changed since.
	if !resumed || saved.System != digest(system) {
		fallback()
	}
	s.id = res.SessionID
	s.options = res.ConfigOptions
	s.learnModels(initCtx)
	p.mu.Lock()
	prev := p.sessions[sessionID]
	p.sessions[sessionID] = s
	if prev != nil && prev != s {
		p.purgeCallsLocked("", prev)
	}
	p.mu.Unlock()
	if prev != nil && prev != s {
		prev.close()
	}
	return s, nil
}

func digest(text string) string {
	if text == "" {
		return ""
	}
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:12])
}

// purgeCallsLocked removes pending mirror/approval call entries belonging to
// sessionID or s. Caller holds p.mu.
func (p *Provider) purgeCallsLocked(sessionID string, s *agentSession) {
	for id, c := range p.calls {
		if (sessionID != "" && c.session == sessionID) || (s != nil && c.s == s) {
			delete(p.calls, id)
		}
	}
}

// CloseSession terminates any running the agent process for sessionID.
func (p *Provider) CloseSession(sessionID string) {
	if p == nil || sessionID == "" {
		return
	}
	p.mu.Lock()
	s := p.sessions[sessionID]
	delete(p.sessions, sessionID)
	p.purgeCallsLocked(sessionID, s)
	p.mu.Unlock()
	if s != nil {
		s.close()
	}
	p.mu.Lock()
	delete(p.usage, sessionID)
	p.mu.Unlock()
}

// Close terminates all running the agent processes owned by this provider.
func (p *Provider) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = true
	if p.reapStop != nil {
		close(p.reapStop)
		p.reapStop = nil
	}
	all := make([]*agentSession, 0, len(p.sessions))
	for id, s := range p.sessions {
		delete(p.sessions, id)
		if s != nil {
			all = append(all, s)
		}
	}
	clear(p.calls)
	clear(p.usage)
	p.mu.Unlock()
	for _, s := range all {
		s.close()
	}
}

// drop closes s, the the agent process of sessionID.
func (p *Provider) drop(sessionID string, s *agentSession) {
	p.mu.Lock()
	if p.sessions[sessionID] == s {
		delete(p.sessions, sessionID)
	}
	p.purgeCallsLocked("", s)
	p.mu.Unlock()
	s.close()
}

func (p *Provider) reap(stop <-chan struct{}) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
		p.mu.Lock()
		for id, s := range p.sessions {
			s.mu.Lock()
			idle := !s.turn && time.Since(s.lastUsed) > idleTimeout
			s.mu.Unlock()
			if idle {
				delete(p.sessions, id)
				p.purgeCallsLocked("", s)
				go s.close()
			}
		}
		p.mu.Unlock()
	}
}

// thoughtLevel is the agent's value for moa's thinking level among the levels the
// session's current model offers: the same level by name (moa's xhigh is
// the agent's xhigh), else the highest one below it; off, which the agent doesn't have,
// is the lowest. "" when the model offers no levels (an orchestrator).
func thoughtLevel(s *agentSession, level string) string {
	o := findOption(s.options, "thought_level")
	if level == "" || o == nil || len(o.Options) == 0 {
		return ""
	}
	want := slices.Index(core.ThinkingLevels, level)
	if want < 0 {
		return ""
	}
	best := o.Options[0].Value
	for _, c := range o.Options {
		if strings.EqualFold(c.Value, level) {
			return c.Value
		}
		if rank := slices.Index(core.ThinkingLevels, strings.ToLower(c.Value)); rank >= 0 && rank <= want {
			best = c.Value
		}
	}
	return best
}

// The conversation of each moa session in the agent, the last user message
// it received there, and the context it was given, so a restart reopens all
// three. One file per agent.
var storeMu sync.Mutex

type entry struct {
	ACP  string `json:"acp_session"`
	Mark string `json:"mark,omitempty"`
	// System identifies the context the conversation was given in a prompt.
	System string `json:"system,omitempty"`
}

func (a *Agent) storePath() string { return a.statePath("sessions") }

func (a *Agent) loadStore() map[string]entry {
	m := map[string]entry{}
	if b, err := os.ReadFile(a.storePath()); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func (a *Agent) loadEntry(sessionID string) entry {
	storeMu.Lock()
	defer storeMu.Unlock()
	return a.loadStore()[sessionID]
}

func (a *Agent) updateEntry(sessionID string, f func(*entry)) {
	storeMu.Lock()
	defer storeMu.Unlock()
	m := a.loadStore()
	e := m[sessionID]
	f(&e)
	m[sessionID] = e
	b, _ := json.MarshalIndent(m, "", "  ")
	path := a.storePath()
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	tmp := path + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, path)
	}
}

func (a *Agent) saveACP(sessionID, acpID string) {
	a.updateEntry(sessionID, func(e *entry) { e.ACP = acpID })
}

func (a *Agent) saveMark(sessionID, mark string) {
	a.updateEntry(sessionID, func(e *entry) { e.Mark = mark })
}

// saveMarkForSession persists mark only if the owning ACP session is still
// alive and has not been superseded on disk (e.g. by forceNew / StartFresh).
func (a *Agent) saveMarkForSession(sessionID, acpID, mark string, done <-chan struct{}) {
	a.updateEntry(sessionID, func(e *entry) {
		if done != nil {
			select {
			case <-done:
				return
			default:
			}
		}
		if acpID != "" && e.ACP != "" && e.ACP != acpID {
			return
		}
		e.Mark = mark
	})
}

// ContextUsage is the last context usage the agent reported for the session.
func (p *Provider) ContextUsage(key string) (used, window int, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	u, ok := p.usage[sessionIDFromKey(key)]
	return u[0], u[1], ok
}

// compactCommand is the prompt that has the agent compact its context: its
// profile's, or "/compact" once the agent advertised that command (which it
// does shortly after a conversation opens). Empty when it has none.
func (s *agentSession) compactCommand(ctx context.Context) string {
	if s.agent.CompactCommand != "" {
		return s.agent.CompactCommand
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		s.mu.Lock()
		ok := s.commands["compact"]
		s.mu.Unlock()
		if ok {
			return "/compact"
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return ""
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// CompactContext sends the agent its own compact command, which is not a
// user message: the mark stays where it is. Its output is not part of moa's
// transcript; the usage the agent reports afterwards is.
func (p *Provider) CompactContext(ctx context.Context, key string) error {
	sessionID := sessionIDFromKey(key)
	label := p.agent.modelLabel()
	s := p.existing(sessionID)
	if s == nil {
		if p.agent.loadEntry(sessionID).Mark == "" {
			return fmt.Errorf("nothing to compact: %s has not received a message yet", label)
		}
		var setup SessionConfig
		if p.SessionSetup != nil {
			setup = p.SessionSetup(sessionID)
		}
		var err error
		if s, err = p.open(ctx, sessionID, p.FullAccess != nil && p.FullAccess(sessionID), false, setup); err != nil {
			return core.NoAutoRetry(err)
		}
	}
	command := s.compactCommand(ctx)
	if command == "" {
		return core.NoAutoRetry(fmt.Errorf("%s has no command to compact its context: start fresh instead", p.agent.Label))
	}
	s.mu.Lock()
	if s.turn || len(s.queue) > 0 {
		s.mu.Unlock()
		return fmt.Errorf("the %s session is still working: compact when it is done", label)
	}
	if s.mark == "" {
		s.mu.Unlock()
		return fmt.Errorf("nothing to compact: %s has not received a message yet", label)
	}
	s.lastUsed = time.Now()
	s.startPrompt(prompt{blocks: []any{map[string]any{"type": "text", "text": command}}, mark: s.mark})
	s.mu.Unlock()
	for {
		ev, err := s.next(ctx)
		if err != nil {
			if ctx.Err() != nil {
				s.stop()
			}
			return err
		}
		switch ev.kind {
		case "permission":
			s.mu.Lock()
			t := s.tools[ev.toolID]
			s.mu.Unlock()
			if t != nil {
				s.answer(t, false)
			}
		case "done":
			if ev.err != nil {
				return core.NoAutoRetry(fmt.Errorf("%s: %w", p.agent.Name, ev.err))
			}
			return nil
		}
	}
}

// StartFreshContext makes the next turn open a new conversation in the agent
// that starts after msgs: the mark moves to their last user message, so only
// what is written next reaches the agent.
func (p *Provider) StartFreshContext(key string, msgs []core.Message) (bool, error) {
	sessionID := sessionIDFromKey(key)
	mark := ""
	for i := len(msgs) - 1; i >= 0 && mark == ""; i-- {
		if len(promptBlocks(msgs[i])) > 0 {
			mark = messageKey(msgs[i])
		}
	}
	if mark == "" {
		return false, nil
	}
	if s := p.existing(sessionID); s != nil {
		if !s.quiet() {
			return false, fmt.Errorf("the %s session is still working: start fresh when it is done", p.agent.modelLabel())
		}
		p.drop(sessionID, s)
	}
	p.agent.updateEntry(sessionID, func(e *entry) { e.ACP, e.Mark, e.System = "", mark, "" })
	p.mu.Lock()
	if u, ok := p.usage[sessionID]; ok {
		p.usage[sessionID] = [2]int{0, u[1]}
	}
	p.mu.Unlock()
	return true, nil
}
