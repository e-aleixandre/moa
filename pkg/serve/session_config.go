package serve

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/subagent"
)

// ReconfigureSession changes the model and/or thinking level of a session.
// Allowed while it runs, including while a permission request is pending
// (which stays pending): the agent's next provider request uses the new
// settings, and the request already in flight keeps the ones it was sent with.
func (m *Manager) ReconfigureSession(sessionID, modelSpec, thinking string) (map[string]string, error) {
	sess, ok := m.Get(sessionID)
	if !ok {
		return nil, ErrNotFound
	}
	// Match Send and ExecCommand: a close cannot unload the runtime while this
	// configuration operation is querying or changing it.
	sess.lifecycle.RLock()
	defer sess.lifecycle.RUnlock()
	if sess.closing.Load() {
		return nil, ErrNotFound
	}
	// Keep the whole operation ordered with fast-mode PATCHes. In particular,
	// SwitchModel's fast-mode clamp and ConfigChanged event cannot be separated
	// from a PATCH's model lookup and SetFast event.
	if sess.beforeFastConfigLock != nil {
		sess.beforeFastConfigLock()
	}
	sess.fastConfigMu.Lock()
	defer sess.fastConfigMu.Unlock()
	if sess.afterFastConfigLock != nil {
		sess.afterFastConfigLock()
	}

	result := map[string]string{}
	application := "applies-next"

	if modelSpec != "" {
		if err := core.ValidateModelSpec(modelSpec); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidModel, err)
		}
		// Thinking travels with the model: a running agent must never send a
		// request with one of them changed and not the other, and an invalid
		// level must reject the whole change.
		if err := sess.runtime.Bus.Execute(bus.SwitchModel{ModelSpec: modelSpec, Thinking: normalizeThinkingLevel(thinking), Application: &application}); err != nil {
			return nil, err
		}
		model, _ := bus.QueryTyped[bus.GetModel, core.Model](sess.runtime.Bus, bus.GetModel{})
		sess.setProviderName(model.Provider)
		result["model"] = modelDisplayName(model)
		result["provider"] = model.Provider
	} else if thinking != "" {
		normalized := normalizeThinkingLevel(thinking)
		if err := sess.runtime.Bus.Execute(bus.SetThinking{Level: normalized, Application: &application}); err != nil {
			return nil, err
		}
		result["thinking"], _ = bus.QueryTyped[bus.GetThinkingLevel, string](sess.runtime.Bus, bus.GetThinkingLevel{})
	}

	// Fill in current values for non-changed fields.
	if result["model"] == "" || result["provider"] == "" {
		model, _ := bus.QueryTyped[bus.GetModel, core.Model](sess.runtime.Bus, bus.GetModel{})
		if result["model"] == "" {
			result["model"] = modelDisplayName(model)
		}
		if result["provider"] == "" {
			result["provider"] = model.Provider
		}
	}
	if result["thinking"] == "" {
		t, _ := bus.QueryTyped[bus.GetThinkingLevel, string](sess.runtime.Bus, bus.GetThinkingLevel{})
		result["thinking"] = t
	}

	result["application"] = application
	return result, nil
}

func normalizeThinkingLevel(level string) string {
	normalized := strings.ToLower(strings.TrimSpace(level))
	switch normalized {
	case "none":
		return "off"
	default:
		return normalized
	}
}

// SetTitle renames a session, marking the title as manually set so background
// auto-titling won't overwrite it, and persists the change immediately.
func (m *Manager) SetTitle(sessionID, title string) (string, error) {
	sess, ok := m.Get(sessionID)
	if !ok {
		return "", ErrNotFound
	}
	// Rename under the same lifecycle guard a send uses. saveTitle refuses to
	// write for a closing runtime (its final flush owns the file, and a resumed
	// runtime may already have replaced it), so without this a rename admitted
	// during a close could report success and never reach disk.
	sess.lifecycle.RLock()
	defer sess.lifecycle.RUnlock()
	return m.setTitle(sess, title)
}

// setTitle is SetTitle's body. Callers must hold sess.lifecycle for read.
func (m *Manager) setTitle(sess *ManagedSession, title string) (string, error) {
	if sess.closing.Load() {
		return "", ErrNotFound
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return "", fmt.Errorf("title cannot be empty")
	}
	if len(title) > maxTitleLength {
		title = title[:maxTitleLength] + "…"
	}
	sess.mu.Lock()
	sess.Title = title
	sess.TitleSource = session.TitleSourceManual
	sess.Updated = time.Now()
	sess.mu.Unlock()
	// One-shot auto-title (if it hasn't fired yet) must not later clobber a
	// manual rename; claim the guard.
	sess.autoTitled.Store(true)
	if sess.persister != nil {
		sess.persister.saveTitle()
	}
	m.invalidateSavedCache()
	m.rosterChanged()
	return title, nil
}

// SetCompactAt changes a session's soft compaction threshold (tokens), so the
// agent compacts once context passes it rather than waiting for the full model
// window. 0 restores the window-based default. Like model/thinking this
// reconfigures the agent, so it is only allowed while the session is idle.
func (m *Manager) SetCompactAt(sessionID string, tokens int) (int, error) {
	sess, ok := m.Get(sessionID)
	if !ok {
		return 0, ErrNotFound
	}
	state := sess.runtime.State.Current()
	if state == bus.StateRunning || state == bus.StatePermission {
		return 0, ErrBusy
	}
	if err := sess.runtime.Bus.Execute(bus.SetCompactAt{Tokens: tokens}); err != nil {
		return 0, err
	}
	current, _ := bus.QueryTyped[bus.GetCompactAt, int](sess.runtime.Bus, bus.GetCompactAt{})
	return current, nil
}

// SetPermissionMode changes the permission mode for a session via bus command.
func (m *Manager) SetPermissionMode(sessionID, modeStr string) (string, error) {
	sess, ok := m.Get(sessionID)
	if !ok {
		return "", ErrNotFound
	}
	if err := sess.runtime.Bus.Execute(bus.SetPermissionMode{Mode: modeStr}); err != nil {
		return "", err
	}
	mode, _ := bus.QueryTyped[bus.GetPermissionMode, string](sess.runtime.Bus, bus.GetPermissionMode{})
	return mode, nil
}

// errNotRunning is what Stop reports for a session with nothing to stop.
var errNotRunning = errors.New("session is not running")

// Cancel aborts the running agent in a session via bus command.
func (m *Manager) Cancel(sessionID string) error {
	_, err := m.CancelWithDiscardedSteers(sessionID, "")
	return err
}

// CancelWithDiscardedSteers aborts the running agent and returns the queued
// steers atomically discarded by that operation.
func (m *Manager) CancelWithDiscardedSteers(sessionID, stopID string) ([]core.SteerItem, error) {
	// Stop cancels the call an open question was escalating to (and stops it
	// ringing), whether or not a run is going or the session is loaded; the
	// question stays open. That alone is a successful Stop of an idle owner.
	callsCancelled, err := m.cancelQuestionCalls(m.baseCtx, sessionID)
	if err != nil {
		slog.Warn("stop: cancelling the session's question calls failed", "session", sessionID, "error", err)
	}
	sess, ok := m.Get(sessionID)
	if !ok {
		if callsCancelled {
			return nil, nil
		}
		return nil, ErrNotFound
	}

	state := sess.runtime.State.Current()
	if state != bus.StateRunning && state != bus.StatePermission && !sess.runtime.Context().Agent.IsRunning() {
		// Stop on an idle session that is still summarizing in the background
		// discards that summary; no run is started or reported.
		cancelled := false
		if err := sess.runtime.Bus.Execute(bus.CancelBackgroundCompaction{Cancelled: &cancelled}); err != nil {
			return nil, err
		}
		if cancelled || callsCancelled {
			return nil, nil
		}
		return nil, errNotRunning
	}

	runGen, err := bus.QueryTyped[bus.GetRunGeneration, uint64](sess.runtime.Bus, bus.GetRunGeneration{})
	if err != nil {
		return nil, err
	}
	// Durable first: what Stop decides about answers already accepted must be
	// committed before the run is aborted, or an attempt reserved a moment ago
	// could still wake the model after the user said stop.
	fenceErr := m.questions.Fence(m.baseCtx, sessionID, true)
	var discarded []core.SteerItem
	if err := sess.runtime.Bus.Execute(bus.AbortAndRecall{RunGen: runGen, DiscardedSteers: &discarded, StopID: stopID}); err != nil {
		return nil, err
	}
	// The run is stopped either way; a fence that is not on disk is reported,
	// not confirmed.
	return discarded, fenceErr
}

// CancelSubagent requests cancellation of a single (async) subagent job
// belonging to a session, without aborting the parent run.
func (m *Manager) CancelSubagent(sessionID, jobID string) error {
	sess, ok := m.Get(sessionID)
	if !ok {
		return ErrNotFound
	}
	if sess.subagents == nil {
		return ErrNotFound
	}
	if !sess.subagents.Cancel(jobID) {
		return ErrNotFound
	}
	return nil
}

func (m *Manager) ReconfigureSubagent(sessionID, jobID, modelSpec, thinking string) (map[string]string, error) {
	sess, ok := m.Get(sessionID)
	if !ok || sess.subagents == nil {
		return nil, ErrNotFound
	}
	sess.lifecycle.RLock()
	defer sess.lifecycle.RUnlock()
	if sess.closing.Load() {
		return nil, ErrNotFound
	}
	if err := core.ValidateModelSpec(modelSpec); err != nil {
		return nil, ErrInvalidModel
	}
	model, daybreakSpec, ok := core.ResolveModelDaybreak(modelSpec)
	if !ok {
		return nil, ErrInvalidModel
	}
	// Same policy as launching a child: it keeps Daybreak (or gains it from a
	// Daybreak spec) only on an OpenAI model the known catalog doesn't rule
	// out; otherwise it continues on the requested model in standard.
	availability := sess.daybreakAvailability()
	daybreak := (daybreakSpec || sess.subagents.Daybreak(jobID)) && model.Provider == "openai" && !availability.Rejects(model)
	if thinking == "" {
		for _, info := range sess.subagents.Snapshot() {
			if info.JobID == jobID {
				// The child's level is its current model's effort, not a position.
				thinking = info.Thinking
				if current, ok := core.ResolveModel(info.Model); ok {
					thinking = core.ThinkingPosition(current, thinking)
				}
				break
			}
		}
	}
	level, err := core.EffectiveThinkingLevel(model, normalizeThinkingLevel(thinking))
	if err != nil {
		return nil, ErrInvalidThinking
	}
	provider, err := m.providerFactory(model)
	if err != nil {
		return nil, err
	}
	application, err := sess.subagents.Reconfigure(jobID, provider, model, level, daybreak)
	if errors.Is(err, subagent.ErrUnknownJob) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	supported := availability.Sendable(model)
	sess.runtime.Bus.Publish(bus.SubagentEvent{SessionID: sess.ID, JobID: jobID, Inner: bus.ConfigChanged{SessionID: jobID, Model: model.ID, Provider: model.Provider, Thinking: level, Daybreak: &daybreak, DaybreakSupported: &supported}})
	return map[string]string{"model": model.ID, "thinking": level, "application": application}, nil
}

// CancelBashJob cancels a session-scoped background bash job.
func (m *Manager) CancelBashJob(sessionID, jobID string) error {
	sess, ok := m.Get(sessionID)
	if !ok || sess.bashJobs == nil || !sess.bashJobs.Cancel(jobID) {
		return ErrNotFound
	}
	return nil
}

// PromoteSubagent flips a running sync subagent job to async, unblocking its
// parent's blocking tool call while the child keeps running in the
// background. Returns ErrNotFound if the session/job doesn't exist, and
// propagates subagent.ErrNotSync / subagent.ErrNotRunning otherwise so
// callers can map them to specific responses.
func (m *Manager) PromoteSubagent(sessionID, jobID string) error {
	sess, ok := m.Get(sessionID)
	if !ok {
		return ErrNotFound
	}
	if sess.subagents == nil {
		return ErrNotFound
	}
	if err := sess.subagents.Promote(jobID); err != nil {
		if errors.Is(err, subagent.ErrUnknownJob) {
			return ErrNotFound
		}
		return err
	}
	return nil
}

// SteerSubagent queues a message for inter-step delivery to the running child
// agent of a subagent job. Returns ErrNotFound if the session or job doesn't
// exist. The bool reports whether the message was actually queued (false if the
// job has no live child agent yet or has already finished).
func (m *Manager) SteerSubagent(sessionID, jobID, text string, redirect bool) (bool, error) {
	sess, ok := m.Get(sessionID)
	if !ok {
		return false, ErrNotFound
	}
	if sess.subagents == nil {
		return false, ErrNotFound
	}
	if !sess.subagents.Has(jobID) {
		return false, ErrNotFound
	}
	return sess.subagents.Steer(jobID, text, redirect), nil
}

// RedirectSubagentQueue marks the whole queue of a subagent's child Redirect
// and returns the IDs marked.
func (m *Manager) RedirectSubagentQueue(sessionID, jobID string) ([]string, error) {
	sess, ok := m.Get(sessionID)
	if !ok || sess.subagents == nil {
		return nil, ErrNotFound
	}
	ids, err := sess.subagents.RedirectQueue(jobID)
	if errors.Is(err, subagent.ErrUnknownJob) {
		return nil, ErrNotFound
	}
	return ids, err
}

// RecallSubagentQueue withdraws and returns the queue of a subagent's child.
func (m *Manager) RecallSubagentQueue(sessionID, jobID, recallID string) ([]core.SteerItem, error) {
	sess, ok := m.Get(sessionID)
	if !ok || sess.subagents == nil {
		return nil, ErrNotFound
	}
	items, err := sess.subagents.RecallQueue(jobID, recallID)
	if errors.Is(err, subagent.ErrUnknownJob) {
		return nil, ErrNotFound
	}
	return items, err
}

// subagentStoreFor returns the persisted-transcript store for an active
// session, or nil if the session isn't active / persistence is unavailable.
func (m *Manager) subagentStoreFor(sessionID string) *session.SubagentStore {
	sess, ok := m.Get(sessionID)
	if !ok || sess.persister == nil {
		return nil
	}
	return sess.persister.subagentStore(sessionID)
}
