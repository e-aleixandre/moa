package serve

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/e-aleixandre/moa/pkg/agent"
	"github.com/e-aleixandre/moa/pkg/attachment"
	"github.com/e-aleixandre/moa/pkg/bootstrap"
	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/checkpoint"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/mcp"
	"github.com/e-aleixandre/moa/pkg/permission"
	"github.com/e-aleixandre/moa/pkg/provider/acp"
	"github.com/e-aleixandre/moa/pkg/recall"
	"github.com/e-aleixandre/moa/pkg/secretaction"
	"github.com/e-aleixandre/moa/pkg/session"
	"github.com/e-aleixandre/moa/pkg/subagent"
	"github.com/e-aleixandre/moa/pkg/tasks"
	"github.com/e-aleixandre/moa/pkg/tool"
)

// CreateOpts configures a new session.
type CreateOpts struct {
	Model          string `json:"model"`
	Thinking       string `json:"thinking"`
	PermissionMode string `json:"permission_mode"`
	Title          string `json:"title"`
	CWD            string `json:"cwd"`
	// Origin records who created the session ("user" when empty). Free-form so
	// automation callers can label their integration, e.g. "linear-webhook".
	Origin string `json:"origin"`
	// TZ is the IANA timezone of the creating device (optional). It is kept
	// with the session and is the zone the agent schedules tasks in.
	TZ string `json:"tz,omitempty"`
	// extraMeta carries additional creation-time metadata (automation
	// bookkeeping such as the idempotency key and callback target). Not part of
	// the public JSON body — automation handlers set it.
	extraMeta map[string]any
	// extraMCPServers are session-scoped MCP servers to start alongside the
	// configured ones (the Automation API's per-run servers). Like extraMeta,
	// not part of the public JSON body: they are implicitly trusted, so only
	// internal callers that already carry operator authority may set them.
	extraMCPServers map[string]core.MCPServer
	// sessionID is the ID the session is created with, chosen and recorded
	// by the caller before (the scheduler's reservation). Not part of the
	// public JSON body. The first save never replaces a file already there.
	sessionID string
}

const firstTurnMCPWaitTimeout = 16 * time.Second

// CreateSession creates a new agent session.
func (m *Manager) CreateSession(opts CreateOpts) (*ManagedSession, error) {
	cwd := opts.CWD
	if cwd == "" {
		cwd = m.workspaceRoot
	}

	// Validate the model spec up front for explicit, user-driven creation.
	// An unknown bare name, or a "provider/model" spec whose model portion
	// matches a *known* model registered under a different provider (e.g.
	// "openai/sonnet"), is rejected here instead of silently falling back to
	// the default model or surfacing an opaque provider-factory error later.
	// A "provider/model" spec that simply isn't in the registry is still
	// accepted as a genuine custom model (reduced context/pricing metadata,
	// but usable).
	if opts.Model != "" {
		if err := core.ValidateModelSpec(opts.Model); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidModel, err)
		}
	}
	if opts.Thinking != "" && !core.IsValidThinkingLevel(opts.Thinking) {
		return nil, fmt.Errorf("%w: %q (choose: %s)", ErrInvalidThinking, opts.Thinking, core.ThinkingLevelOptions())
	}
	if opts.TZ != "" {
		if _, err := tasks.LoadZone(opts.TZ); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidTimezone, err)
		}
	}
	if opts.PermissionMode != "" {
		switch permission.Mode(opts.PermissionMode) {
		case permission.ModeYolo, permission.ModeAsk, permission.ModeAuto:
		default:
			return nil, fmt.Errorf("%w: %q", ErrInvalidPermissionMode, opts.PermissionMode)
		}
	}

	// A title chosen explicitly at creation is treated as manual, so auto-titling
	// won't overwrite it. (The web never sets one — titles come from the first
	// message — so this only affects programmatic callers.)
	titleSource := ""
	if opts.Title != "" {
		titleSource = session.TitleSourceManual
	}

	// A chosen ID is held in m.resuming until the session is exposed, so no
	// Resume or Delete acts on its file in between.
	exposed := false
	if opts.sessionID != "" {
		if err := session.ValidateID(opts.sessionID); err != nil {
			return nil, err
		}
		m.mu.Lock()
		_, live := m.sessions[opts.sessionID]
		_, resuming := m.resuming[opts.sessionID]
		if live || resuming {
			m.mu.Unlock()
			return nil, ErrBusy
		}
		m.resuming[opts.sessionID] = struct{}{}
		m.mu.Unlock()
		defer func() {
			if !exposed {
				m.mu.Lock()
				delete(m.resuming, opts.sessionID)
				m.mu.Unlock()
			}
		}()
	}

	// Resolve ID + persistence first.
	store, err := session.NewFileStore(m.sessionBaseDir, cwd)
	if err != nil {
		return nil, fmt.Errorf("create session store: %w", err)
	}
	persisted := store.Create()
	if opts.sessionID != "" {
		persisted.ID = opts.sessionID
	}
	persisted.Title = opts.Title
	persisted.TitleSource = titleSource
	persisted.SetOrigin(opts.Origin)
	if opts.TZ != "" {
		if persisted.Metadata == nil {
			persisted.Metadata = make(map[string]any)
		}
		persisted.Metadata[session.MetaCreatorTZ] = opts.TZ
	}
	for k, v := range opts.extraMeta {
		if persisted.Metadata == nil {
			persisted.Metadata = make(map[string]any)
		}
		persisted.Metadata[k] = v
	}
	// The project is fixed at creation: the worktree a session runs in is
	// usually deleted once its branch lands, and the session still belongs
	// to the project it worked on. Only a repository's key is recorded; a
	// path hash (no repository, or git timing out) would pin a guess forever.
	codebaseKey, inRepo := repoCodebaseKeyOf(cwd)
	if inRepo {
		if persisted.Metadata == nil {
			persisted.Metadata = make(map[string]any)
		}
		persisted.Metadata[session.MetaCodebaseKey] = codebaseKey
	}
	id := persisted.ID

	var bopts *buildOpts
	if titleSource != "" || opts.Thinking != "" || opts.PermissionMode != "" || len(opts.extraMCPServers) > 0 {
		bopts = &buildOpts{titleSource: titleSource, initialThinking: opts.Thinking, initialPermissionMode: opts.PermissionMode, extraMCPServers: opts.extraMCPServers}
	} else {
		bopts = &buildOpts{}
	}
	bopts.artifactStore = session.NewArtifactStore(store.Dir(), id)
	bopts.ownerSession = persisted.Kind() == session.KindOwner
	bopts.creatorTZ = opts.TZ
	bopts.codebaseKey = codebaseKey
	sess, err := m.buildManagedSession(id, opts.Title, opts.Model, cwd, bopts)
	if err != nil {
		return nil, err
	}
	sess.Origin = persisted.Origin()
	sess.Kind = persisted.Kind()
	sess.automationCreated = automationCreatedMeta(opts.extraMeta)
	// Wire the outbound completion callback before the session is reachable, so
	// the very first run cannot end before the subscription exists. A no-op
	// unless the caller supplied a callback_url.
	m.subscribeAutomationCallback(sess, opts.extraMeta)

	// Persist before exposing the session. A successful create must not turn
	// into an invisible ephemeral conversation on the next restart.
	model, _ := bus.QueryTyped[bus.GetModel, core.Model](sess.runtime.Bus, bus.GetModel{})
	thinking, _ := bus.QueryTyped[bus.GetThinkingLevel, string](sess.runtime.Bus, bus.GetThinkingLevel{})
	permMode, _ := bus.QueryTyped[bus.GetPermissionMode, string](sess.runtime.Bus, bus.GetPermissionMode{})
	persisted.SetRuntimeMetadata(bootstrap.FullModelSpec(model), sess.CWD, permMode, thinking)
	// A Daybreak spec resolves to GPT-6 Sol plus the program, so the model
	// alone would resume standard.
	persisted.Metadata[session.MetaDaybreak] = sess.runtime.Context().Agent.Daybreak()
	save := store.Save
	if opts.sessionID != "" {
		save = store.SaveNew
	}
	if err := save(persisted); err != nil {
		if sess.infra.mcpMgr != nil {
			sess.closeMCP()
		} else if sess.infra.sessionCancel != nil {
			sess.infra.sessionCancel()
		}
		sess.runtime.Close()
		return nil, fmt.Errorf("create session persistence: %w", err)
	}

	sp := newServePersister(persisted, store, sess.titleState)
	sp.promptContext = sess.promptContextSnapshot
	sp.onSaved = func() { m.notices.transcriptSaved(sess.ID) }
	sp.mcpTools = sess.mcpToolsSnapshot
	sp.trustLoadedTree(sess.runtime.Context().Tree)
	sess.persister = sp
	sess.runtime.AttachPersister(sp)

	if beforeSessionPublish != nil {
		beforeSessionPublish(sess)
	}
	m.seedReadCursor(sess)

	m.mu.Lock()
	m.initializeAttentionRuntimeLocked(sess)
	m.sessions[sess.ID] = sess
	delete(m.resuming, opts.sessionID)
	exposed = true
	m.mu.Unlock()
	m.rosterChanged()
	return sess, nil
}

func (m *Manager) rosterChanged() { m.rosterHub.broadcast(struct{}{}) }

// Watch every loaded runtime, not just ones with a conversation socket.
// Never invalidate on streaming deltas, tool progress, reads or presence.
func (m *Manager) subscribeRosterChanges(sess *ManagedSession) {
	sess.pushUnsubs = append(sess.pushUnsubs, sess.runtime.Bus.SubscribeAll(func(event any) {
		switch event.(type) {
		case bus.StateChanged, bus.RunEnded,
			bus.SubagentCountChanged, bus.BashJobStarted, bus.BashJobEnded,
			bus.AskUserRequested, bus.AskUserResolved, bus.PermissionRequested, bus.PermissionResolved,
			bus.SecretRequested, bus.SecretResolved:
			m.rosterChanged()
		}
	}))
}

// buildOpts provides optional initial state for session construction.
type buildOpts struct {
	initialMessages        []core.AgentMessage
	initialCompactionEpoch int
	initialThinking        string // applied via SetThinking after construction
	initialPermissionMode  string // applied via SetPermissionMode after construction
	initialFast            bool   // applied during construction, before any request can run
	initialDaybreak        bool   // likewise; also set by a Daybreak model spec
	titleSource            string // how the resumed title was set (session.TitleSource*)

	// codebaseKey is the repository a new session was created in ("" outside
	// one); a restored session reads it from initialMetadata.
	codebaseKey string

	// V2 session tree
	initialEntries  []session.Entry
	initialLeafID   string
	initialMetadata map[string]any
	// frozenPrompt is the resumed session's own frozen prompt. Only a resume
	// passes it: a session built from another one's history is a new session
	// and starts with today's context.
	frozenPrompt *session.PromptContext

	// artifactStore is the durable artifact catalog of this session, built by
	// the caller from the FileStore that owns it. Passed in rather than derived
	// from CWD so create and resume always publish into the same directory as
	// the session's own JSON.
	artifactStore *session.ArtifactStore

	// extraMCPServers are session-scoped MCP servers merged on top of the
	// configured ones (see CreateOpts.extraMCPServers). On resume they are
	// rebuilt from the persisted metadata.
	extraMCPServers map[string]core.MCPServer

	// ownerSession builds this session as a project owner's own conversation
	// (its role prompt, and later its write access to the book). Derived from
	// the persisted kind, so a resume rebuilds the same agent the create did.
	ownerSession bool

	// creatorTZ is the creating device's IANA zone, "" when unknown. A resume
	// takes it from the persisted metadata.
	creatorTZ string
}

// buildManagedSession creates an in-memory managed session with full runtime.
// Does NOT touch persistence.
func (m *Manager) buildManagedSession(id, title, modelSpec, cwd string, opts *buildOpts) (*ManagedSession, error) {
	// Resolve + canonicalize CWD.
	canonical, err := core.CanonicalizePath(cwd)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidCWD, err)
	}
	if info, statErr := os.Stat(canonical); statErr != nil || !info.IsDir() {
		return nil, fmt.Errorf("%w: %s is not a directory", ErrInvalidCWD, canonical)
	}
	cwd = canonical

	// Resolve model.
	// "daybreak" (and the retired alias a session may have been saved under)
	// is GPT-6 Sol with the program on.
	model, daybreak := m.defaultModel, m.defaultDaybreak
	if modelSpec != "" {
		model, daybreak, _ = core.ResolveModelDaybreak(modelSpec)
	}
	daybreak = daybreak || (opts != nil && opts.initialDaybreak)
	initialFast := opts != nil && opts.initialFast && core.SupportsFast(model.ID)

	// Create provider.
	prov, err := m.providerFactory(model)
	if err != nil {
		return nil, fmt.Errorf("provider: %w", err)
	}

	// The session's runs are cancelled with why: unloading or deleting it is
	// not a user's Stop, nor a restart (which ends m.runsCtx first).
	sessionCtx, cancelSession := context.WithCancelCause(m.runsCtx)
	sessionCancel := func() { cancelSession(bus.ErrStopClosed) }
	moaCfg := m.loadConfig(cwd)
	// Decided once, when the session is built: a session does not change
	// contract under a config edit, and the switch needs the question store.
	askAsync := m.questions != nil && core.IsAskUserAsync(moaCfg, askUserAsyncDefault.Load())
	autoTitleModel, autoTitleEnabled := m.resolveAuxiliaryModel(moaCfg.AutoTitleModel, id, "auto title")
	briefModel, briefEnabled := m.resolveAuxiliaryModel(moaCfg.SessionBriefModel, id, "session brief")
	var mcpSources *core.MCPDisableSources
	if m.mcpSourcesLoader != nil {
		mcpSources = m.mcpSourcesLoader(cwd)
	}

	cpStore := checkpoint.New(20)
	subagentTexts := &sync.Map{}
	// The scope bundles BOTH halves of the attachment capability (producing
	// references and resolving them) into one value, so bootstrap cannot wire
	// the materializer and forget the producer, or vice versa.
	//
	// An ID the store refuses to own is not fatal: attachments could not have
	// been stored under it before either, so the session loads without the
	// capability (inline, as before) instead of becoming unopenable.
	var attachScope *attachment.Scope
	if m.attachStore != nil {
		var err error
		attachScope, err = attachment.NewScope(m.attachStore, id)
		if err != nil {
			slog.Warn("attachment scope unavailable for session", "session", id, "error", err)
		}
	}

	// Forward-declare for closures.
	var sess *ManagedSession
	// Every runtime records its own work for the tasks it executes, owner or
	// not: an executor's start never depends on who observes its reports.
	work := &sessionWork{m: m, sessionID: id}
	var onWork func(agent.WorkEntry) error
	if m.tasks != nil {
		onWork = work.enter
	}
	// notifyOn is decided once the build knows whether the codebase has an
	// owner, before the session's first request.
	var notifyOn bool

	var extraMCPServers map[string]core.MCPServer
	var mcpToolSeed map[string][]mcp.ToolDef
	var creatorTZ string
	var frozenPrompt *session.PromptContext
	if opts != nil {
		frozenPrompt = opts.frozenPrompt
		extraMCPServers = opts.extraMCPServers
		creatorTZ = opts.creatorTZ
		mcpToolSeed = mcpToolSeedFromMeta(opts.initialMetadata)
	}

	bs, err := bootstrap.BuildSession(bootstrap.SessionConfig{
		CodebaseKey:         recordedCodebaseKey(opts),
		CWD:                 cwd,
		Model:               model,
		Provider:                    prov,
		ProviderFactory:             m.providerFactory,
		ProviderCredentialAvailable: m.providerCredentialAvailable,
		PlanSearchers:               m.planSearchers,
		CompactSummarizer:   m.compactSummarizer,
		MoaCfg:              &moaCfg,
		SessionID:           id,
		Tasks:               m.tasks,
		MCPDisableSources:   mcpSources,
		ExtraMCPServers:     extraMCPServers,
		MCPToolSeed:         mcpToolSeed,
		PromptClock:         m.promptClock,
		FrozenPrompt:        frozenPrompt,
		Ctx:                 sessionCtx,
		EnableAskUser:       true,
		AsyncQuestions:      askAsync,
		ForYouSnapshot:      m.forYouSnapshot(askAsync, id, &notifyOn, func() *ManagedSession { return sess }),
		OnWork:              onWork,
		EnableSecretActions: true,
		SecretMemory:        m.secretMemory,
		OwnerSession:        opts != nil && opts.ownerSession,
		SessionTitle:        m.sessionTitle,
		CreatorTZ:           creatorTZ,
		Fast:                initialFast,
		Daybreak:            daybreak,
		DaybreakCatalog:     m.daybreakCatalog,
		BeforeWrite:         cpStore.Capture,
		AttachmentScope:     attachScope,
		OnAsyncJobChange: func(count int) {
			if s := sess; s != nil {
				s.runtime.Bus.Publish(bus.SubagentCountChanged{SessionID: s.ID, Count: count})
			}
		},
		OnAsyncComplete: func(jobID, task, status, resultTail string, truncated bool) {
			s := sess
			if s == nil {
				return
			}
			agentText := bootstrap.FormatSubagentNotification(jobID, task, status, resultTail, truncated)
			if agentText == "" {
				return
			}
			if discardCancelledNotification(subagentTexts, status, agentText) {
				return
			}
			b := s.runtime.Bus

			// The same metadata whichever rail the notification takes. It is
			// what identifies this user message as a subagent report: the UI
			// renders it as one, and a context trim needs the job ID to leave
			// the model a way back to the full result. The steer rail dropped
			// it, so a notification that arrived mid-run was indistinguishable
			// from something the user typed.
			notificationCustom := map[string]any{
				"source":          "subagent",
				"subagent_job_id": jobID,
				"subagent_task":   task,
				"subagent_status": status,
				"subagent_result": resultTail,
			}

			state := s.runtime.State.Current()
			// StatePermission still belongs to the foreground run; starting a
			// notification run there would race the agent blocked on ask_user.
			if state == bus.StateRunning || state == bus.StatePermission {
				subagentTexts.Store(agentText, struct{}{})
				_ = b.Execute(bus.SteerAgent{ID: core.NewSteerID(), Text: agentText, Custom: notificationCustom, Internal: true})
			} else {
				err := b.Execute(bus.SendPrompt{
					Text:   agentText,
					Custom: notificationCustom,
				})
				if err != nil {
					subagentTexts.Store(agentText, struct{}{})
					_ = b.Execute(bus.SteerAgent{ID: core.NewSteerID(), Text: agentText, Custom: notificationCustom, Internal: true})
				}
			}
		},
		OnSubagentStart: func(jobID, task, model, thinking, originToolCallID string, async bool, startedAt time.Time, accentIndex int) {
			if s := sess; s != nil {
				s.runtime.Bus.Publish(bus.SubagentStarted{
					SessionID: s.ID, JobID: jobID, OriginToolCallID: originToolCallID, Task: task, Model: model, Thinking: thinking, Async: async, StartedAt: startedAt, AccentIndex: accentIndex,
					Daybreak: s.subagents.Daybreak(jobID),
				})
			}
		},
		SubagentTitleModel:   autoTitleModel,
		SubagentTitleEnabled: autoTitleEnabled,
		OnSubagentTitle: func(jobID, title string) {
			if s := sess; s != nil {
				s.persistSubagentTranscript(jobID, "running", "", "", time.Time{}, nil, 0)
				s.runtime.Bus.Publish(bus.SubagentTitleChanged{SessionID: s.ID, JobID: jobID, Title: title})
			}
		},
		OnSubagentRequestFingerprint: func(jobID, resumedFrom string, count uint64, first core.RequestFingerprint, last *core.RequestFingerprint) {
			if s := sess; s != nil && s.persister != nil {
				audit := session.SubagentCacheAudit{JobID: jobID, ResumedFrom: resumedFrom, Count: count, First: first, Last: last}
				if err := s.persister.saveSubagentCacheAudit(s.ID, audit); err != nil {
					slog.Warn("serve: subagent cache audit not recorded", "session", s.ID, "job", jobID)
				}
			}
		},
		OnSubagentEvent: func(jobID string, inner any) {
			if s := sess; s != nil {
				s.runtime.Context().PublishSubagentEvent(bus.SubagentEvent{
					SessionID: s.ID, JobID: jobID, Inner: inner,
				})
			}
		},
		SaveSubagentWait: func(ctx context.Context, jobID string, msgs []core.AgentMessage) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if sess == nil || sess.persister == nil {
				return core.ErrProviderWaitNotSaved
			}
			return sess.saveSubagentWait(jobID, msgs)
		},
		SubagentKeepAlive: func(jobID string) *agent.KeepAliveConfig {
			if s := sess; s != nil {
				return m.keepAliveConfig(s, core.KeepAliveRoleSubagent, jobID)
			}
			return nil
		},
		OnSubagentUsage: func(jobID string, usage *core.Usage, costUSD float64, contextPct int) {
			if s := sess; s != nil {
				s.runtime.Bus.Publish(bus.SubagentUsage{
					SessionID: s.ID, JobID: jobID, Usage: usage, CostUSD: costUSD, ContextPercent: contextPct,
				})
			}
		},
		OnSubagentEnd: func(jobID, task string, async bool, status, result, resultErr string, finishedAt time.Time, usage *core.Usage, costUSD, runCostUSD float64, goalActivation uint64) {
			if s := sess; s != nil {
				// Persist first: a client that reconnects immediately after the
				// terminal WS event must be able to restore this same outcome.
				s.persistSubagentTranscript(jobID, status, result, resultErr, finishedAt, usage, costUSD)
				s.runtime.Context().PublishSubagentEnded(bus.SubagentEnded{
					SessionID: s.ID, JobID: jobID, Task: task, Async: async, Status: status,
					Result: result, Error: resultErr, FinishedAt: finishedAt, Usage: usage, CostUSD: costUSD, RunCostUSD: &runCostUSD, GoalActivation: goalActivation,
				})
			}
		},
		OnBashJobStart: func(job tool.BashJobInfo) {
			if s := sess; s != nil {
				s.runtime.Bus.Publish(bus.BashJobStarted{SessionID: s.ID, JobID: job.JobID, OwnerAgentID: job.OwnerAgentID, Command: job.Command, CWD: job.CWD})
			}
		},
		OnBashJobOutput: func(job tool.BashJobInfo, delta string) {
			if s := sess; s != nil {
				s.runtime.Bus.Publish(bus.BashJobOutput{SessionID: s.ID, JobID: job.JobID, OwnerAgentID: job.OwnerAgentID, Delta: delta})
			}
		},
		OnBashJobEnd: func(job tool.BashJobInfo) {
			s := sess
			if s == nil {
				return
			}
			b := s.runtime.Bus
			// The tray must see completion before its follow-up. Keep this bash
			// active for quiescence until the deferred settled event, after the
			// reinjection has been scheduled.
			b.Publish(bus.BashJobEnded{SessionID: s.ID, JobID: job.JobID, OwnerAgentID: job.OwnerAgentID, Status: job.Status, Output: job.Output})
			defer b.Publish(bus.BashJobSettled{SessionID: s.ID, JobID: job.JobID})
			// A bash_wait already consumed this job's result — don't deliver
			// it twice (single delivery lane).
			if job.Awaited {
				return
			}
			agentText := bootstrap.FormatBashNotification(job.JobID, job.Command, job.Status, job.Output)
			if agentText == "" {
				return
			}
			if discardCancelledNotification(subagentTexts, job.Status, agentText) {
				return
			}
			b.Publish(bus.BashCompleted{SessionID: s.ID, JobID: job.JobID, OwnerAgentID: job.OwnerAgentID, Command: job.Command, Status: job.Status, Text: agentText})
			// An owned job belongs to the child transcript. Its completion is
			// still published for UI routing, but never reinjected into the
			// parent agent/session as a root notification.
			if job.OwnerAgentID != "" {
				return
			}

			// The same metadata whichever rail the notification takes, as with
			// subagent notifications above. The steer rail used to drop it, which
			// left the resulting run with no way to say which job it was
			// delivering — and a run whose provenance is unknown is treated as a
			// new turn, so the owner read one completed turn as two.
			bashNotificationCustom := map[string]any{
				"source":       "bash_job",
				"bash_job_id":  job.JobID,
				"bash_command": job.Command,
				"bash_status":  job.Status,
			}

			state := s.runtime.State.Current()
			// StatePermission still belongs to the foreground run; starting a
			// notification run there would race the agent blocked on ask_user.
			if state == bus.StateRunning || state == bus.StatePermission {
				subagentTexts.Store(agentText, struct{}{})
				_ = b.Execute(bus.SteerAgent{ID: core.NewSteerID(), Text: agentText, Custom: bashNotificationCustom, Internal: true})
			} else {
				err := b.Execute(bus.SendPrompt{
					Text:   agentText,
					Custom: bashNotificationCustom,
				})
				if err != nil {
					subagentTexts.Store(agentText, struct{}{})
					_ = b.Execute(bus.SteerAgent{ID: core.NewSteerID(), Text: agentText, Custom: bashNotificationCustom, Internal: true})
				}
			}
		},
		SubagentTranscriptLoader: func(jobID string) (subagent.ResumedTranscript, error) {
			s := sess
			if s == nil || s.persister == nil {
				return subagent.ResumedTranscript{}, fmt.Errorf("transcript store unavailable")
			}
			store := s.persister.subagentStore(s.ID)
			if store == nil {
				return subagent.ResumedTranscript{}, fmt.Errorf("transcript store unavailable")
			}
			t, err := store.Load(jobID)
			if err != nil {
				return subagent.ResumedTranscript{}, err
			}
			return subagent.ResumedTranscript{Messages: t.Messages, Model: t.Model, Thinking: t.Thinking, Daybreak: t.Daybreak, SystemPrompt: t.SystemPrompt}, nil
		},
		// Scoped to this session's own store: job IDs are random identifiers,
		// not capabilities, so one session must not be able to read another's
		// children by guessing one.
		SubagentOutcomeLoader: func(jobID string) (subagent.PersistedOutcome, error) {
			s := sess
			if s == nil || s.persister == nil {
				return subagent.PersistedOutcome{}, fmt.Errorf("transcript store unavailable")
			}
			store := s.persister.subagentStore(s.ID)
			if store == nil {
				return subagent.PersistedOutcome{}, fmt.Errorf("transcript store unavailable")
			}
			t, err := store.LoadOutcome(jobID)
			if err != nil {
				return subagent.PersistedOutcome{}, err
			}
			return subagent.PersistedOutcome{
				Task: t.Task, Model: t.Model, Status: t.Status, Result: t.Result, Error: t.Error,
			}, nil
		},
		SnapshotTranscript: func() (string, error) {
			return snapshotParentTranscript(sess)
		},
	})
	if err != nil {
		sessionCancel()
		return nil, err
	}
	if m.attachStore != nil {
		viewDir, err := m.attachStore.EnsureSessionViewDir(id)
		if err != nil {
			sessionCancel()
			return nil, fmt.Errorf("prepare attachment views: %w", err)
		}
		if err := bs.PathPolicy.AddPath(viewDir); err != nil {
			sessionCancel()
			return nil, fmt.Errorf("grant attachment view access: %w", err)
		}
	}

	var artifactStore *session.ArtifactStore
	if opts != nil {
		artifactStore = opts.artifactStore
	}
	if askAsync {
		// Same name, different contract: the blocking tool and its bridge stay
		// for the standalone harnesses and request_call's written fallback.
		bs.ToolReg.Unregister("ask_user")
		core.RegisterOrLog(bs.ToolReg, m.newAsyncAskTool(id, func() *ManagedSession { return sess }, opts != nil && opts.ownerSession))
	}
	if notifyOn = notifyAllowed(opts != nil && opts.ownerSession, bs.HasProjectOwner); notifyOn {
		core.RegisterOrLog(bs.ToolReg, m.newNotifyTool(id))
	}
	core.RegisterOrLog(bs.ToolReg, newSendFileTool(tool.ToolConfig{WorkspaceRoot: bs.CWD, PathPolicy: bs.PathPolicy}, id, artifactStore))
	if opts != nil && opts.ownerSession {
		core.RegisterOrLog(bs.ToolReg, m.newConverseTool(id))
	}

	core.RegisterOrLog(bs.ToolReg, tool.NewReact(func(id string) string { return reactionTarget(sess, id) }))

	bs.BindTranscript(func(fn func(*core.AgentMessage)) error {
		s := sess
		if s == nil || s.runtime == nil || s.runtime.Context() == nil {
			return fmt.Errorf("this session's history is not available")
		}
		s.runtime.Context().VisitTranscript(fn)
		return nil
	})

	// The project's past sessions, for the owner and for every normal
	// conversation. The caller is fixed here: the model never chooses whose
	// identity or which project it searches.
	// A session whose project nothing names any more (restored from a
	// removed directory) gets no recall rather than a guessed one.
	if m.recall != nil {
		if key, ok := m.recall.Project(recordedCodebaseKey(opts), bs.CWD); ok {
			core.RegisterOrLog(bs.ToolReg, m.recall.Tool(recall.Caller{
				SessionID:   id,
				Owner:       opts != nil && opts.ownerSession,
				CodebaseKey: key,
			}))
		}
	}

	// The owner's handle on the sessions of its project. It is built here, not
	// in bootstrap, because it needs the live Manager (same reason as
	// send_file needing the session's stores), and only for the owner's own
	// conversation: a child directing its siblings has no owner's view to do
	// it from.
	if opts != nil && opts.ownerSession {
		core.RegisterOrLog(bs.ToolReg, newSessionsTool(m, core.SessionCodebaseKey(recordedCodebaseKey(opts), bs.CWD), askAsync))
		core.RegisterOrLog(bs.ToolReg, m.newRequestCallTool(id, bs.AskBridge, askAsync))
	} else {
		// A normal conversation reads the sessions its user selected with @.
		// The caller is this session, fixed here; sess is assigned below.
		core.RegisterOrLog(bs.ToolReg, newReadSessionTool(m, id, func() *ManagedSession { return sess }))
	}

	// Bootstrap built the prompt before the tools registered above, and the
	// prompt lists the tool set. Build it from the final registry: otherwise it
	// only became complete when an MCP sync rebuilt it, so a restored session,
	// whose MCP tools come back unchanged, would start with a different prompt
	// than it had before the restart and lose its prompt cache.
	//
	// A restored session's frozen prompt already is that prompt: rebuilding
	// it here is exactly the restart rewrite it exists to prevent.
	if bs.BuildBasePrompt != nil && bs.Agent != nil && !bs.PromptRestored {
		if prompt := bs.BuildBasePrompt(bs.ToolReg.Specs()); prompt != bs.Agent.SystemPrompt() {
			if err := bs.Agent.SetSystemPrompt(prompt); err == nil {
				bs.SystemPrompt = prompt
			}
		}
	}

	// Build RuntimeConfig from bootstrap session + serve-specific fields.
	rcfg := bs.RuntimeConfig()
	rcfg.SessionID = id
	rcfg.Ctx = sessionCtx
	rcfg.Checkpoints = cpStore
	rcfg.RepairToolCall = m.questions.repairer(id)
	rcfg.ProviderFactory = m.providerFactory
	// Keep the full base system prompt (identity + tool guidance + Persistence).
	// RuntimeConfig() already set it from the agent's prompt; do NOT wipe it.
	ttft := &ttftTracker{sessionID: id}
	rcfg.Observe = ttft.observe
	rcfg.SteerFilter = func(text string) bool {
		_, was := subagentTexts.LoadAndDelete(text)
		return !was
	}
	initialHistory := opts != nil && (len(opts.initialMessages) > 0 || len(opts.initialEntries) > 0)
	if !initialHistory {
		rcfg.BeforeFirstRun = func(ctx context.Context) error {
			if sess == nil {
				return nil
			}
			return sess.waitForInitialMCP(ctx)
		}
	}
	if opts != nil {
		rcfg.InitialMetadata = opts.initialMetadata
		if len(opts.initialEntries) > 0 {
			rcfg.InitialEntries = opts.initialEntries
			rcfg.InitialLeafID = opts.initialLeafID
		} else {
			rcfg.InitialMessages = opts.initialMessages
			rcfg.InitialCompactionEpoch = opts.initialCompactionEpoch
		}
	}

	rt, err := bus.NewSessionRuntime(rcfg)
	if err != nil {
		sessionCancel()
		if bs.MCPManager != nil {
			bs.MCPManager.Close()
		}
		return nil, err
	}

	// GetSubagents answers the WS init snapshot query (reconnect): live
	// (running/cancelling) subagent jobs plus terminal owners of retained bash
	// jobs, with their transcript. bus itself doesn't know about pkg/subagent,
	// so this handler is registered here, from the frontend that owns the
	// *subagent.Jobs handle.
	rt.Bus.OnQuery(func(q bus.GetSubagents) ([]bus.SubagentSnapshot, error) {
		if bs.Subagents == nil {
			return nil, nil
		}
		var bashInfos []tool.BashJobInfo
		if bs.BashJobs != nil {
			bashInfos = bs.BashJobs.Snapshot()
		}
		return initSubagentSnapshots(bs.Subagents.Snapshot(), bashInfos, bs.Subagents.Messages, bs.Subagents.EndedTools), nil
	})
	rt.Bus.OnQuery(func(q bus.GetBashJobs) ([]bus.BashJobSnapshot, error) {
		if bs.BashJobs == nil {
			return nil, nil
		}
		infos := bs.BashJobs.Snapshot()
		out := make([]bus.BashJobSnapshot, 0, len(infos))
		for _, info := range infos {
			out = append(out, bus.BashJobSnapshot{JobID: info.JobID, OwnerAgentID: info.OwnerAgentID, Command: info.Command, CWD: info.CWD, Status: info.Status, Output: info.Output})
		}
		return out, nil
	})

	// Apply thinking level if restoring.
	if opts != nil && opts.initialThinking != "" {
		if err := rt.Bus.Execute(bus.SetThinking{Level: opts.initialThinking}); err != nil {
			if bs.MCPManager != nil {
				bs.MCPManager.Close()
			}
			sessionCancel()
			rt.Close()
			return nil, err
		}
	}
	if opts != nil && opts.initialPermissionMode != "" {
		if err := rt.Bus.Execute(bus.SetPermissionMode{Mode: opts.initialPermissionMode}); err != nil {
			if bs.MCPManager != nil {
				bs.MCPManager.Close()
			}
			sessionCancel()
			rt.Close()
			return nil, err
		}
	}

	sess = &ManagedSession{
		daybreakCatalog:     m.daybreakCatalog,
		ID:                  id,
		serverInstance:      m.serverInstance,
		Title:               title,
		CWD:                 cwd,
		codebaseKey:         recordedCodebaseKey(opts),
		Created:             time.Now(),
		Updated:             time.Now(),
		modelProvider:       model.Provider,
		cacheTTL:            core.CacheTTLDuration(moaCfg),
		autoTitleModel:      autoTitleModel,
		autoTitleEnabled:    autoTitleEnabled,
		sessionBriefModel:   briefModel,
		sessionBriefEnabled: briefEnabled,
		runtime:             rt,
		ttft:                ttft,
		work:                work,
		subagents:           bs.Subagents,
		bashJobs:            bs.BashJobs,
		pathPolicy:          bs.PathPolicy,
		infra: serveInfra{
			sessionCtx:      sessionCtx,
			sessionCancel:   sessionCancel,
			toolReg:         bs.ToolReg,
			mcpMgr:          bs.MCPManager,
			mcpController:   bs.MCPController,
			mcpPolicy:       bs.MCPPolicy,
			buildBasePrompt: bs.BuildBasePrompt,
			promptSources:   bs.Sources,
			UntrustedMCP:    bs.UntrustedMCP,
		},
		artifactStore:   artifactStore,
		attachmentScope: attachScope,
		askAsync:        askAsync,
	}
	ttft.viewers = &sess.wsConns
	sess.mcpCtrl.Store(bs.MCPController)
	if askAsync {
		m.questions.attach(sess)
	}
	// Wire the MCP controller's prompt refresh now that the runtime exists: when
	// a server is enabled/disabled the tool set changes, so the base system
	// prompt must be rebuilt from the registry (never string-patched) and
	// re-applied to the agent. bs.BuildBasePrompt captures the same inputs used
	// at construction.
	sess.wireMCPRefresh()
	// Let a queued /reload barrier rebuild the prompt at the session's next idle
	// point: the serve layer owns the tool registry and the prompt builder, the
	// bus only knows it has to ask.
	sess.runtime.Context().ReloadPrompt = sess.reloadSession
	sess.runtime.Context().RegeneratePrompt = sess.regenerateSession
	sess.runtime.Context().OnWakeAdmission = sess.onWakeAdmission
	// Manual compaction and Start fresh call RegeneratePrompt themselves; an
	// automatic compaction happens inside a run, so the agent asks for the
	// prompt instead.
	if a, ok := sess.runtime.Context().Agent.(interface {
		SetPromptAfterCompaction(func() (string, bool))
	}); ok {
		a.SetPromptAfterCompaction(sess.promptAfterCompaction)
	}
	if opts != nil {
		sess.TitleSource = opts.titleSource
		// A resumed session that already has history, or that already carries an
		// automatic title, has had its one shot. An untouched empty session
		// remains eligible for its first prompt.
		if initialHistory ||
			opts.titleSource == session.TitleSourceAuto {
			sess.autoTitled.Store(true)
		}
	}

	// Wire background session services before the session can run (no-ops if
	// the respective feature is unavailable).
	m.subscribeAttachmentReleases(sess)
	m.subscribeTaskNotices(sess)
	m.subscribeWithdrawnIncoming(sess)
	m.subscribePush(sess)
	m.subscribeAutoTitle(sess)
	m.subscribeSessionBrief(sess)
	m.subscribeUsageCache(sess)
	m.subscribeSilence(sess)
	m.subscribeUnreadResults(sess)
	m.subscribeRosterChanges(sess)
	// A resumed transcript has no in-memory brief after a server restart. Queue
	// one refresh rather than generating synchronously: briefPending coalesces
	// this with any immediate bus trigger, while briefRunning and the per-session
	// cooldown keep each resumed session to one cheap-model call at a time.
	if opts != nil && len(sess.History()) > 0 && sess.briefUpdated.IsZero() {
		m.scheduleSessionBrief(sess)
	}
	m.subscribeCacheClock(sess)
	m.subscribeKeepAlive(sess, opts != nil && opts.ownerSession)
	m.subscribeAttention(sess)
	m.subscribeRemoteWatches(sess)
	// A resumed automation session carries its callback target in the persisted
	// metadata, so the loop keeps closing across a restart. Freshly created ones
	// are wired by CreateSession, which holds the creation-time metadata.
	if opts != nil {
		m.subscribeAutomationCallback(sess, opts.initialMetadata)
	}
	// Project owners: children report their outcomes here, and the owner's own
	// outcomes are what release a batch that was waiting for it to be free.
	m.subscribeOwnerReports(sess, opts != nil && opts.ownerSession)
	// Leaving an ACP agent closes its idle process instead of leaking it until reap.
	sess.runtime.Bus.Subscribe(func(e bus.ConfigChanged) {
		if e.Provider != "" {
			acp.CloseSession(sess.ID, e.Provider)
		}
	})
	// Invalidate file scanner cache once per session on successful file edits
	// (including autonomous runs without an attached WebSocket client).
	sess.runtime.Bus.Subscribe(func(e bus.ToolExecEnded) {
		if !e.IsError && !e.Rejected {
			switch e.ToolName {
			case "edit", "write", "multiedit", "apply_patch":
				m.InvalidateFileCache(sess.CWD)
			}
		}
	})
	m.subscribeRestartLedger(sess, opts != nil && opts.ownerSession)

	return sess, nil
}

func (m *Manager) subscribeAttachmentReleases(sess *ManagedSession) {
	if m.attachStore == nil {
		return
	}
	sess.runtime.Bus.Subscribe(func(e bus.SteersCanceled) {
		m.releaseAttachmentIDs(e.SessionID, e.AttachmentIDs)
	})
}

// discardCancelledNotification removes text that cannot be consumed after its
// job was cancelled, so the per-session steer filter does not retain it.
func discardCancelledNotification(texts *sync.Map, status, text string) bool {
	if status != "cancelled" {
		return false
	}
	texts.Delete(text)
	return true
}

// initSubagentSnapshots retains a terminal child while a reconnect snapshot
// still contains a bash job it owns. Without its real owner, clients can only
// manufacture a running placeholder and incorrectly surface the owned job as
// root activity.
func initSubagentSnapshots(infos []subagent.JobInfo, bashInfos []tool.BashJobInfo, messages func(string) []core.AgentMessage, endedTools func(string) []bus.LiveToolCall) []bus.SubagentSnapshot {
	owners := make(map[string]struct{})
	for _, bash := range bashInfos {
		if bash.OwnerAgentID != "" {
			owners[bash.OwnerAgentID] = struct{}{}
		}
	}

	var out []bus.SubagentSnapshot
	for _, info := range infos {
		live := info.Status == "running" || info.Status == "cancelling"
		if !live {
			if _, ownsBash := owners[info.JobID]; !ownsBash {
				continue
			}
		}
		out = append(out, bus.SubagentSnapshot{
			ProviderExecution: info.ProviderExecution,
			JobID:             info.JobID,
			OriginToolCallID:  info.OriginToolCallID,
			Task:              info.Task,
			Title:             info.Title,
			Model:             info.Model,
			Thinking:          info.Thinking,
			Status:            info.Status,
			Async:             info.Async,
			Messages:          messages(info.JobID),
			LiveTools:         endedTools(info.JobID),
			StartedAt:         info.StartedAt,
			Usage:             info.Usage,
			CostUSD:           info.CostUSD,
			ContextPercent:    info.ContextPercent,
			AccentIndex:       info.AccentIndex,
			Daybreak:          info.Daybreak,
			PendingSteers:     info.PendingSteers,
		})
	}
	return out
}

var (
	ErrNotFound                = errors.New("session not found")
	ErrBusy                    = errors.New("session is busy")
	ErrInvalidCWD              = errors.New("invalid working directory")
	ErrInvalidModel            = errors.New("invalid model")
	ErrInvalidThinking         = errors.New("invalid thinking level")
	ErrInvalidTimezone         = errors.New("invalid timezone")
	ErrInvalidPermissionMode   = errors.New("invalid permission mode")
	ErrNoMCP                   = errors.New("session has no MCP servers")
	ErrInvalidAttentionCursor  = errors.New("invalid attention cursor")
	ErrStaleAttentionNamespace = errors.New("stale attention namespace")
	// ErrOwnerSession refuses an operation on an owner's conversation through
	// the ordinary session API. An owner is deleted as an owner (which also
	// removes its session), so deleting just the conversation would leave an
	// owner.json pointing at nothing.
	ErrOwnerSession = errors.New("this session belongs to a project owner")
)

// Delete aborts any running agent, closes resources, and removes the session.
//
// It runs under automationMu (the same guard as CreateAutomationRun's
// check-create-send-register sequence) so a delete cannot interleave with a run
// creation and leave an idempotency key pointing at a session that is already
// gone. Lock order is automationMu → m.mu, as in CreateAutomationRun.
func (m *Manager) Delete(id string) error {
	m.automationMu.Lock()
	defer m.automationMu.Unlock()
	if m.isOwnerSession(id) {
		return ErrOwnerSession
	}
	return m.deleteSession(id)
}

// isOwnerSession reports whether a session is an owner conversation, live or
// saved. A session that cannot be read at all answers false: the delete path
// below reports the real error instead of a misleading refusal.
func (m *Manager) isOwnerSession(id string) bool {
	if sess, ok := m.Get(id); ok {
		return sess.Kind == session.KindOwner
	}
	for _, sum := range m.cachedSavedSessions() {
		if sum.ID != id {
			continue
		}
		kind, _ := sum.Metadata[session.MetaKind].(string)
		return kind == session.KindOwner
	}
	return false
}

// deleteSession is Delete's body. Callers must hold automationMu.
func (m *Manager) deleteSession(id string) (err error) {
	m.mu.RLock()
	_, resuming := m.resuming[id]
	m.mu.RUnlock()
	if resuming {
		return ErrBusy
	}
	m.mu.Lock()
	if _, resuming := m.resuming[id]; resuming {
		m.mu.Unlock()
		return ErrBusy
	}
	sess, ok := m.sessions[id]
	// Scheduled work bound to this session is settled in SQLite before its
	// file goes: once unlinked, nothing may recreate or re-deliver to it.
	// It is settled here, after the last busy check and under m.mu, so no
	// Resume can reserve the session between the settlement and the
	// deletion: a refused delete settles nothing. A saved session's file is
	// unlinked between its discard mark and its settlement, so a refused
	// unlink settles nothing either.
	var unlink func() error
	var savedDir string
	if !ok {
		unlink = func() error {
			dir, err := session.UnlinkByID(m.sessionBaseDir, id)
			savedDir = dir
			return err
		}
	}
	if err := m.settleScheduledWork(id, sess, unlink); err != nil {
		m.mu.Unlock()
		if errors.Is(err, session.ErrNotFound) {
			return ErrNotFound
		}
		return err
	}
	if m.automation != nil {
		// A deleted session must not keep answering an idempotency key: the next
		// retry should create a fresh run rather than resolve to a gone session.
		// Only now: a refused delete keeps the session, and its key with it.
		m.automation.forget(id)
	}
	if !ok {
		// Not active — its file went with the settlement, still under m.mu
		// so a Resume cannot load a file the settlement already gave up on.
		m.mu.Unlock()
		m.questions.deletedSaved(id)
		m.readCursorMu.Lock() // see the live path below
		err := session.RemoveSideFiles(savedDir, id)
		m.readCursorMu.Unlock()
		m.invalidateSavedCache()
		m.rosterChanged()
		if err != nil {
			return err
		}
		m.forgetUnseen(id)
		m.forgetSecretBatches(id)
		m.acpMCP.revoke(id)
		acp.CloseSession(id, "")
		_ = removeSessionAttachDir(id)
		if m.attachStore != nil {
			if err := m.attachStore.ReleaseSession(id); err != nil {
				slog.Warn("release session attachments", "session", id, "error", err)
			}
		}
		return nil
	}
	delete(m.sessions, id)
	m.deactivateAttentionRuntime(sess)
	m.mu.Unlock()
	m.notices.slotFreed()
	sess.deleted.Store(true)
	// An explicit delete is the user saying this conversation is gone: its
	// unreported turns go with it, rather than arriving as a report pointing at
	// a session the owner cannot open.
	sess.discardOwnerReports()
	// Delete waits for the runtime's users below; close generic outcome
	// admission here so nothing new is started during that teardown.
	sess.closeOutcomeWorkerAdmission()
	m.forgetUnseen(id)
	m.forgetSecretBatches(id)
	// Mark closing and drain the runtime's users before tearing it down, so a
	// /send or /command already holding this pointer can't start a run into a
	// runtime that is going away. Delete does NOT refuse a busy session (unlike
	// close: the conversation is being destroyed either way), it only waits for
	// the in-flight request to return. Taken outside m.mu, as in CloseSession.
	sess.closing.Store(true)
	// Revoke MCP token before draining lifecycle users so any blocked MCP tool
	// call holding sess.lifecycle.RLock unwinds without cancelling sessionCtx early.
	m.acpMCP.revoke(id)
	sess.drainLifecycleUsers()
	// A post that committed its question before seeing sess.deleted is
	// settled now; one after it refuses to commit (questionService.deleted).
	m.questions.deleted(sess)
	sess.attachmentScope.Revoke()
	// Mark deleted to prevent persistence from resurrecting.
	if sess.persister != nil {
		sess.persister.markDeleted()
	}
	// Tombstone the artifact catalog before tearing the runtime down. Neither
	// the lifecycle barrier nor Abort guarantees an in-flight send_file has
	// returned, so this takes the store's own mutex: an upsert already inside
	// its critical section finishes and is then removed, and one that had not
	// entered fails instead of recreating the sidecar. Only references go —
	// never the files they point at.
	var artifactErr error
	if sess.artifactStore != nil {
		artifactErr = sess.artifactStore.DeleteReferences()
	}

	// Stop Web Push subscribers BEFORE closing the runtime, so events drained
	// during bus shutdown cannot notify for a session that no longer exists.
	// Coordinate with the final brief write: a generator holds sess.mu while it
	// checks deleted and stores the three brief fields.
	sess.mu.Lock()
	sess.deleted.Store(true)
	sess.mu.Unlock()
	for _, unsub := range sess.pushUnsubs {
		unsub()
	}
	if sess.usageUnsub != nil {
		sess.usageUnsub()
	}
	if sess.unreadUnsub != nil {
		sess.unreadUnsub()
	}
	// Delete removed the first snapshot before it waited for in-flight users.
	// Sweep again so a secret request that had already passed that boundary
	// cannot leave a newly registered batch behind.
	m.forgetSecretBatches(id)

	// Serialize with reload so a manager swapped in after closing begins cannot
	// escape teardown and leave its child processes alive.
	sess.mcpLifecycleMu.Lock()
	sess.closeMCP()
	sess.mcpLifecycleMu.Unlock()
	m.acpMCP.revoke(id)
	acp.CloseSession(id, "")

	// Cancel session context — stops bridges, subagent jobs, and in-flight runs.
	// closeMCP already cancelled it; this is idempotent.
	sess.infra.sessionCancel()

	// Close runtime — stops bridges, aborts agent, closes bus.
	sess.runtime.Close()
	// discardOwnerReports and closeOutcomeWorkerAdmission closed admission
	// before teardown. Wait for workers that were already admitted so none can
	// write a report or callback after this deleted session has returned.
	sess.waitOwnerReportWorkers()
	sess.outcomeWorkers.Wait()

	// Delete from disk.
	// Report every failed removal so callers never claim a conversation was
	// deleted while its private data remains on disk.
	var deleteErrs []error
	if artifactErr != nil {
		deleteErrs = append(deleteErrs, artifactErr)
	}
	if sess.persister != nil {
		sess.persister.mu.Lock()
		store := sess.persister.store
		sess.persister.mu.Unlock()
		if store != nil {
			if err := store.Delete(id); err != nil && !os.IsNotExist(err) {
				deleteErrs = append(deleteErrs, err)
			}
			// Remove the side directory of persisted subagent transcripts.
			if err := session.NewSubagentStore(store.Dir(), id).Remove(); err != nil && !os.IsNotExist(err) {
				deleteErrs = append(deleteErrs, err)
			}
			if err := session.RemoveTranscriptSnapshots(store.Dir(), id); err != nil && !os.IsNotExist(err) {
				deleteErrs = append(deleteErrs, err)
			}
			// A deleted session's calls go with it, journals included.
			if err := os.RemoveAll(voiceJournalDir(store.Dir(), id)); err != nil {
				deleteErrs = append(deleteErrs, err)
			}
			// Under the cursor lock, so a move already past its checks
			// cannot write the sidecar back after this.
			m.readCursorMu.Lock()
			err := session.RemoveReadCursor(store.Dir(), id)
			m.readCursorMu.Unlock()
			if err != nil {
				deleteErrs = append(deleteErrs, err)
			}
		}
	}
	m.invalidateSavedCache()
	m.rosterChanged()
	if err := removeSessionAttachDir(id); err != nil && !os.IsNotExist(err) {
		deleteErrs = append(deleteErrs, err)
	}
	if m.attachStore != nil {
		if err := m.attachStore.ReleaseSession(id); err != nil {
			slog.Warn("release session attachments", "session", id, "error", err)
		}
	}
	return errors.Join(deleteErrs...)
}

// drainLifecycleUsers blocks until every in-flight request that may be using
// this session's runtime (a send, a command, a scheduled delivery) has
// returned, and — since `closing` is already set — guarantees no new one
// starts. Callers use it as a barrier before tearing the runtime down.
func (s *ManagedSession) drainLifecycleUsers() {
	s.lifecycle.Lock()
	s.lifecycle.Unlock() //nolint:staticcheck // SA2001: the empty section IS the barrier
}

// CloseSession unloads an active session from memory, leaving it on disk where
// it lists as "saved" and can be reopened with ResumeSession.
//
// This is what "close" means to a user: the conversation stops occupying a live
// runtime (agent, MCP connections, bridges) but stays in the list and loses
// nothing. Closing a session that is already only on disk is a no-op, so the
// action is idempotent from any client.
//
// Refused with ErrBusy unless the session is fully quiescent: not running, not
// awaiting a permission decision, and with no background work (async subagents,
// bash jobs, verifiers) still in flight. StateIdle alone is not enough — closing
// cancels the session context, which would kill that work and lose its output.
//
// Concurrency. The close is admitted under the state lock, which is the same
// lock a run-start takes. Admission closes the runtime's run gate, so a /send
// cannot slip between the check and the teardown: either it starts a run first
// (and the close is refused), or it finds admission closed. The ID stays
// reserved in m.resuming until the teardown finishes, so a concurrent
// ResumeSession cannot build a second runtime from disk while the old one is
// still flushing.
//
// Runs under automationMu like Delete, so a close cannot interleave with the
// automation check-create-send-register sequence. Lock order: automationMu → m.mu.
func (m *Manager) CloseSession(id string) error {
	m.automationMu.Lock()
	defer m.automationMu.Unlock()

	m.mu.Lock()
	if _, resuming := m.resuming[id]; resuming {
		m.mu.Unlock()
		return ErrBusy
	}
	sess, ok := m.sessions[id]
	if !ok || sess == nil {
		m.mu.Unlock()
		// Not loaded. Report whether it exists at all, so a stale client that
		// closes a deleted session gets a 404 instead of a silent success.
		if _, err := session.FindSessionStoreReadOnly(m.sessionBaseDir, id); err != nil {
			if errors.Is(err, session.ErrNotFound) {
				return ErrNotFound
			}
			return err
		}
		return nil
	}
	// Establish close's send boundary while m.mu still identifies this runtime.
	// A sender that was already using it, or which acquires lifecycle after this
	// point but before the writer lock, advances this value before it releases
	// lifecycle and therefore makes this close lose the race.
	sendGeneration := sess.sendGeneration.Load()
	m.mu.Unlock()

	// Drain the users of this runtime before deciding anything. Taking the
	// lifecycle write lock waits for in-flight sends and locks out new ones, so
	// the quiescence check below cannot be invalidated by a run starting right
	// after it. Acquired OUTSIDE m.mu: senders hold it while doing bus work, so
	// holding m.mu across it would stall every unrelated session.
	//
	// A Send that was admitted while this close waited may have a very fast
	// provider and return to idle before we inspect the runtime; its acceptance
	// still wins this race.
	if m.beforeCloseSessionLifecycleLock != nil {
		m.beforeCloseSessionLifecycleLock()
	}
	sess.lifecycle.Lock()
	defer sess.lifecycle.Unlock()
	if sess.sendGeneration.Load() != sendGeneration {
		return ErrBusy
	}

	// A RunEnded fan-out schedules the automatic reactors asynchronously, so a
	// close arriving right after a turn could observe "no background work" just
	// before auto-verify or a goal verifier marks itself active. Drain the
	// accepted publication batch first, the same way WaitQuiescent does, so the
	// quiescence check below sees that work.
	sess.runtime.Bus.Drain(2 * time.Second)

	m.mu.Lock()
	// Re-check under the lock: a concurrent close or delete may have won while
	// this one waited for the lifecycle lock.
	if _, resuming := m.resuming[id]; resuming {
		m.mu.Unlock()
		return ErrBusy
	}
	if cur, still := m.sessions[id]; !still || cur != sess {
		m.mu.Unlock()
		return nil // already closed or deleted by someone else
	}
	// Admit the close atomically against run-start, and hold the ID reserved
	// (m.resuming doubles as the lifecycle barrier) so ResumeSession waits for
	// the teardown instead of racing it.
	admitted := sess.runtime.AdmitCloseIfQuiescent(func() {
		sess.closing.Store(true)
		delete(m.sessions, id)
		m.resuming[id] = struct{}{}
	})
	m.mu.Unlock()
	if !admitted {
		return ErrBusy
	}
	defer func() {
		m.mu.Lock()
		delete(m.resuming, id)
		m.mu.Unlock()
		m.notices.slotFreed()
	}()

	// Flush before tearing anything down: the final turn must be on disk before
	// the runtime that holds it goes away. Subagent transcripts are captured the
	// same way Shutdown does it, before the context cancellation below can kill
	// a still-live child.
	if err := sess.runtime.Flush(); err != nil {
		// Keep the runtime alive: unloading it here would discard the only copy
		// of a conversation whose final snapshot could not be written.
		m.mu.Lock()
		m.sessions[id] = sess
		sess.closing.Store(false)
		sess.runtime.ReopenRunAdmission()
		m.mu.Unlock()
		return fmt.Errorf("close session: flush: %w", err)
	}
	sess.flushLiveSubagentTranscripts()
	// A closing session was admitted only while fully quiescent AND with no
	// terminal event outstanding, so any turn it still owes has settled. Hand
	// it to the owner while the bus is still live and the subscriber is still
	// attached — the barrier inside is what proves the observer saw it.
	sess.flushOwnerReports()
	sess.closeOutcomeWorkerAdmission()

	// An automation idempotency key must not resolve to a session that is no
	// longer loaded: the interaction endpoints refuse to resume saved sessions,
	// so a retry should start a fresh run instead of hitting a dead reference.
	if m.automation != nil {
		m.automation.forget(id)
	}
	m.deactivateAttentionRuntime(sess)

	// Same teardown order as delete — push subscribers first so events drained
	// during shutdown can't notify for a session that is no longer live, then
	// MCP, then the session context, then the runtime.
	for _, unsub := range sess.pushUnsubs {
		unsub()
	}
	if sess.usageUnsub != nil {
		sess.usageUnsub()
	}
	if sess.unreadUnsub != nil {
		sess.unreadUnsub()
	}
	m.forgetSecretBatches(id)
	// Serialize with reload so teardown closes whichever manager won the swap.
	sess.mcpLifecycleMu.Lock()
	sess.closeMCP()
	sess.mcpLifecycleMu.Unlock()
	m.acpMCP.revoke(id)
	acp.CloseSession(id, "")
	sess.infra.sessionCancel()
	// Close drains the bus's async persistence reactor, so no delayed save can
	// still be writing when the deferred unreserve lets a resume rebuild this
	// session from the same files.
	sess.runtime.Close()
	// The observer's admission is already closed by the flush above; wait for
	// the waiters it had admitted so none outlives this close.
	sess.waitOwnerReportWorkers()
	sess.outcomeWorkers.Wait()

	// Attachments are NOT released here: unlike delete, the conversation still
	// exists and must render its images when reopened.
	m.invalidateSavedCache()
	m.rosterChanged()
	return nil
}

// reapStaleAttachments removes session attachment directories older than 24h.
// Best-effort: only directories whose name matches sessionIDPattern are
// touched; the base dir itself and unrelated entries are left alone. If the
// base dir is a symlink it is refused (never followed) to avoid deleting
// through it.
func reapStaleAttachments() {
	reapStaleAttachmentsIn(attachmentsBaseDir())
	// Sweep the pre-per-user default too: after the switch nothing else would
	// ever look at it again, leaving whatever was uploaded there on disk.
	if legacy := legacyAttachmentsBaseDir(); legacy != "" {
		reapStaleAttachmentsIn(legacy)
	}
}

func reapStaleAttachmentsIn(base string) {
	if info, err := os.Lstat(base); err != nil || info.Mode()&os.ModeSymlink != 0 {
		return // missing, unreadable, or a symlink we won't follow
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	const maxAge = 24 * time.Hour
	for _, entry := range entries {
		// entry.IsDir()/Info() use the entry's own type (a symlink reports
		// IsDir()==false), so links are skipped here; the name must also match
		// the strict session-id pattern.
		if !entry.IsDir() || !sessionIDPattern.MatchString(entry.Name()) {
			continue
		}
		info, ierr := entry.Info()
		if ierr != nil {
			continue
		}
		if time.Since(info.ModTime()) > maxAge {
			// Route through the symlink-safe remover (validates id + refuses to
			// follow a symlinked base/session dir) instead of a raw RemoveAll.
			_ = removeSessionAttachDirIn(base, entry.Name())
		}
	}
}

// ResumeSession loads a saved session from disk and creates a full runtime.
func (m *Manager) ResumeSession(id string) (*ManagedSession, error) {
	return m.resumeSession(id, 0)
}

// resumeSession is ResumeSession with an optional cap: when maxLoaded > 0 the
// reservation is refused if the resident set (loaded + resuming) has already
// reached it. The check happens inside the same critical section as the
// reservation so concurrent callers cannot race past the cap.
func (m *Manager) resumeSession(id string, maxLoaded int) (*ManagedSession, error) {
	return m.resumeSessionValidated(id, maxLoaded, nil)
}

// resumeSessionValidated validates the exact persisted record before building
// its runtime. This matters to scoped callers which resolve sessions globally
// by ID: a duplicate or replaced record must not start resources before its
// persisted CWD and kind have been authorized.
func (m *Manager) resumeSessionValidated(id string, maxLoaded int, validate func(*session.Session) error) (*ManagedSession, error) {
	// Reserve the ID without exposing a nil placeholder to readers.
	m.mu.Lock()
	if _, ok := m.sessions[id]; ok {
		m.mu.Unlock()
		return nil, ErrBusy
	}
	if _, ok := m.resuming[id]; ok {
		m.mu.Unlock()
		return nil, ErrBusy
	}
	if maxLoaded > 0 && len(m.sessions)+len(m.resuming) >= maxLoaded {
		m.mu.Unlock()
		return nil, ErrAutomationTooManySessions
	}
	m.resuming[id] = struct{}{}
	m.mu.Unlock()

	cleanup := func() {
		m.mu.Lock()
		delete(m.resuming, id)
		m.mu.Unlock()
	}

	// 1. Load from disk.
	var saved *session.Session
	var store *session.FileStore
	var err error
	if validate == nil {
		saved, store, err = session.FindSession(m.sessionBaseDir, id)
	} else {
		saved, store, err = session.FindSessionValidated(m.sessionBaseDir, id, validate)
	}
	if err != nil {
		cleanup()
		return nil, err
	}

	modelID, cwd, savedPermMode, savedThinking := saved.RuntimeMeta()
	recordCodebaseKeyOnResume(saved, cwd)
	if cwd == "" {
		cwd = m.workspaceRoot
	}
	// The saved level is the model's effort; SetThinking expects a selector
	// position and would raise Sol/Astra a notch on every resume.
	if model, _, ok := core.ResolveModelDaybreak(modelID); ok {
		savedThinking = core.ThinkingPosition(model, savedThinking)
	}

	// 2. Build with initial state.
	sess, err := m.buildManagedSession(saved.ID, saved.Title, modelID, cwd, &buildOpts{
		initialMessages:        saved.Messages,
		initialCompactionEpoch: saved.CompactionEpoch,
		initialThinking:        savedThinking,
		initialFast:            saved.FastMeta(),
		initialDaybreak:        saved.DaybreakMeta(),
		initialEntries:         saved.Entries,
		initialLeafID:          saved.LeafID,
		initialMetadata:        saved.Metadata,
		frozenPrompt:           saved.PromptContext,
		titleSource:            saved.TitleSource,
		artifactStore:          session.NewArtifactStore(store.Dir(), saved.ID),
		ownerSession:           saved.Kind() == session.KindOwner,
		creatorTZ:              creatorTZOf(saved.Metadata),
		// Per-run MCP servers are session-scoped: they only exist in this
		// session's metadata, so a resume has to bring them back or the agent
		// silently loses the tools the automation caller attached. A name the
		// operator has since configured is dropped, not merged on top: the
		// merge order would otherwise let a stale per-run server override
		// operator config, which the API refuses at creation time.
		extraMCPServers: mcpServersFromMeta(saved.Metadata, m.configuredMCPServers(cwd)),
	})
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("resume: %w", err)
	}
	sess.Origin = saved.Origin()
	sess.Kind = saved.Kind()
	sess.ownerDetached.Store(saved.OwnerDetached())
	sess.automationCreated = automationCreatedMeta(saved.Metadata)
	// 3. Restore permission mode and the context limit.
	if savedPermMode != "" {
		if err := sess.runtime.Bus.Execute(bus.SetPermissionMode{Mode: savedPermMode}); err != nil {
			slog.Warn("resume: permission mode", "id", id, "error", err)
		}
	}
	if at := saved.CompactAtMeta(); at > 0 {
		if err := sess.runtime.Bus.Execute(bus.SetCompactAt{Tokens: at}); err != nil {
			slog.Warn("resume: context limit", "id", id, "error", err)
		}
	}

	// 4. Restore path metadata. Tasks are not restored from the session: they
	// live in the shared task database, and a checklist an older version left
	// in the JSON stays inert there.
	// Path policy uses bus commands for consistency.
	if saved.Metadata != nil {
		savedScope, savedPaths := saved.PathMeta()
		if savedScope != "" {
			_ = sess.runtime.Bus.Execute(bus.SetPathScope{Scope: savedScope})
		}
		for _, p := range savedPaths {
			_ = sess.runtime.Bus.Execute(bus.AddAllowedPath{Path: p})
		}
	}

	// 5. Attach persistence.
	sp := newServePersister(saved, store, sess.titleState)
	sp.promptContext = sess.promptContextSnapshot
	sp.onSaved = func() { m.notices.transcriptSaved(sess.ID) }
	sp.mcpTools = sess.mcpToolsSnapshot
	sp.trustLoadedTree(sess.runtime.Context().Tree)
	sess.persister = sp
	sess.runtime.AttachPersister(sp)

	// 6. Finalize.
	sess.Created = saved.Created
	m.seedReadCursor(sess)
	m.mu.Lock()
	delete(m.resuming, id)
	m.initializeAttentionRuntimeLocked(sess)
	m.sessions[id] = sess
	m.mu.Unlock()
	m.rosterChanged()
	// Every way of opening a saved session ends here, so this is where held
	// task notices learn that their session is back.
	m.notices.sessionOpened(id)
	m.questions.continueDue(sess)
	return sess, nil
}

// shutdownDrainBudget bounds how long Shutdown waits, in total across all
// sessions, for active runs to observe the cancelled root context and settle
// before flushing. Best-effort: if it expires we flush anyway.
const shutdownDrainBudget = 5 * time.Second

// Shutdown synchronously flushes every active session to disk. Call it after the
// HTTP server has stopped accepting requests and before the process exits, so a
// turn that finished just before shutdown is persisted even though the async
// RunEnded→TreeSynced→save chain may not have drained.
//
// A SIGTERM cancels the root context, which cancels each in-flight run. Before
// flushing we wait — bounded by shutdownDrainBudget across the whole process —
// for active sessions to leave the running/permission state, so a snapshot
// captures the complete final turn rather than a partial one. If the budget
// expires we flush regardless (best effort beats losing the turn entirely).
func (m *Manager) Shutdown() {
	m.secretMemory.Shutdown()
	// Voice calls first: their minutes are written into sessions that are
	// still alive, and no call keeps a provider open past shutdown.
	m.closeVoiceCalls()
	// Nothing is woken any more, and the sessions woken so far are loaded
	// before the snapshot below; then what the stop cuts is recorded, while
	// the calls in flight and the queues still exist.
	m.stopRestartWake()
	m.captureRestart()
	// Close News admission and wait for reads in flight, including those of
	// runs whose session Delete already removed from the map.
	m.newsGate.Lock()
	m.newsClosed = true
	m.newsGate.Unlock()
	if m.tasksCancel != nil {
		m.tasksCancel()
	}
	// Join the task workers before any runtime is torn down, so no
	// scheduled run is provisioned or delivered into a closing session.
	if m.notices != nil {
		<-m.notices.done
	}
	if m.planner != nil {
		<-m.planner.done
	}
	if m.tasksWatcherDone != nil {
		<-m.tasksWatcherDone
	}
	if m.secretReaperCancel != nil {
		m.secretReaperCancel()
		if m.secretReaperDone != nil {
			<-m.secretReaperDone
		}
	}
	// Stop deliveries before anything else, and wait for the actor to confirm
	// it. From here on no timer and no immediate report can start a run in an
	// owner session that is about to be torn down. The actor stays alive and
	// keeps ACCEPTING: a turn reported below must still reach the outbox.
	m.heartbeat.Close()
	m.dreaming.Close()
	m.reports.BeginShutdown()
	if m.pushPolicy != nil {
		m.pushPolicy.Close() // pending summaries are not persisted; see push.Policy
	}

	m.mu.RLock()
	sessions := make([]*ManagedSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		if s != nil { // skip nil placeholders held during ResumeSession
			sessions = append(sessions, s)
		}
	}
	m.mu.RUnlock()

	// 1. Let every run reach its terminal event. WaitSettled requires the
	// RunEnded of every admitted generation to have been published, not merely
	// an idle state, so a turn that finished microseconds before the signal is
	// seen by its subscribers instead of being torn down underneath them.
	ctx, cancel := context.WithTimeout(context.Background(), shutdownDrainBudget)
	defer cancel()
	for _, s := range sessions {
		if !s.runtime.WaitSettled(ctx) {
			slog.Warn("shutdown drain budget expired; flushing active session", "session", s.ID)
		}
	}
	// A run still going past the budget is cut by moa stopping, and says so
	// (a signal has usually cancelled it already, with the same cause) rather
	// than by its runtime closing below.
	m.endRuns(bus.ErrStopRestart)

	for _, s := range sessions {
		// 2. Persist the conversation itself while the runtime still holds it.
		if err := s.runtime.Flush(); err != nil {
			slog.Warn("shutdown flush failed", "session", s.ID, "error", err)
		}
		s.flushLiveSubagentTranscripts()
		if m.restart.recording() {
			s.syncRestartLedger()
		}
		// 3. While the bus is still live, prove the owner observer has seen
		// every terminal event (its own ordered barrier, not a global drain
		// timeout), then flush the turns it holds in order and close its
		// admission.
		s.flushOwnerReports()
		// 4. Stop admitting generic outcome workers BEFORE the teardown that
		// can run subscriber callbacks: after this nothing new can be started
		// that would outlive Shutdown.
		s.closeOutcomeWorkerAdmission()
		// 5. Cancel the session context and close the runtime. The cancelled
		// context is what makes an automation callback already in flight give
		// up instead of outliving the shutdown.
		s.infra.sessionCancel()
		s.runtime.Close()
		// 6. Wait for the work already admitted, owner first.
		s.waitOwnerReportWorkers()
		s.outcomeWorkers.Wait()
	}

	// What the user said has been relayed by now; nothing more is admitted.
	m.userSaid.close()

	// 5. Everything that was going to be reported has been handed over and
	// acknowledged. Close shuts the admission gate, waits for the senders
	// inside it, drains the mailbox and persists what is still pending.
	m.reports.Close()
	m.restart.markClean()

	if m.attention != nil {
		m.attention.Close()
	}
	acp.CloseAll()
	m.acpMCP.close()
}

// flushOwnerReports hands this session's completed but unreported turns to the
// report coordinator, immediately.
//
// It does NOT wait for quiescence. At shutdown the choice is between reporting
// a finished turn that left work running and reporting nothing at all, and the
// turn is the owner's only record of what its project did.
//
// The barrier first: sync proves the observer's subscriber has consumed every
// event published so far, so what it flushes is everything it should know
// about. Then flush claims the pending turns in order and closes admission,
// and the waiters already in flight find their turn reported and return.
func (s *ManagedSession) flushOwnerReports() {
	s.mu.Lock()
	observer := s.ownerObserver
	s.mu.Unlock()
	if observer == nil {
		return
	}
	observer.sync()
	observer.flush()
}

// waitOwnerReportWorkers drains the observer's waiters. Called after the
// runtime is closed, so nothing can admit another one.
func (s *ManagedSession) waitOwnerReportWorkers() {
	s.mu.Lock()
	observer := s.ownerObserver
	s.mu.Unlock()
	if observer == nil {
		return
	}
	observer.waitWorkers()
}

// admitOutcomeWorker reserves a slot for a generic run-outcome worker (the
// automation callback's). Returns false once admission is closed, which is
// what lets shutdown wait for the workers already running without racing an
// Add from a bus subscriber goroutine.
func (s *ManagedSession) admitOutcomeWorker() bool {
	s.outcomeMu.Lock()
	defer s.outcomeMu.Unlock()
	if s.outcomeClosed {
		return false
	}
	s.outcomeWorkers.Add(1)
	return true
}

func (s *ManagedSession) outcomeWorkerDone() { s.outcomeWorkers.Done() }

// closeOutcomeWorkerAdmission stops new generic outcome workers being
// admitted. Called before the runtime is torn down, so a subscriber callback
// running during teardown cannot start work that would outlive Shutdown.
func (s *ManagedSession) closeOutcomeWorkerAdmission() {
	s.outcomeMu.Lock()
	s.outcomeClosed = true
	s.outcomeMu.Unlock()
}

// discardOwnerReports abandons this session's unreported turns. A deleted
// conversation has nothing left for the owner to look into, so reporting it
// would point at a session that no longer exists.
func (s *ManagedSession) discardOwnerReports() {
	s.mu.Lock()
	observer := s.ownerObserver
	s.mu.Unlock()
	if observer == nil {
		return
	}
	observer.discardPending()
}

// flushLiveSubagentTranscripts persists the transcript of every still-live
// subagent job, so an async agent that was mid-run at shutdown isn't lost.
// Their messages are already accumulated incrementally (see setMessages on
// message_end), so this captures the best-available snapshot.
func (s *ManagedSession) flushLiveSubagentTranscripts() {
	if s.subagents == nil {
		return
	}
	for _, info := range s.subagents.Snapshot() {
		if info.Status != "running" && info.Status != "cancelling" {
			continue // finished ones were already persisted on OnSubagentEnd
		}
		s.persistSubagentTranscript(info.JobID, info.Status, "", "", time.Time{}, nil, 0)
	}
}

// MCPStatus returns the policy-decorated health snapshot of this session's MCP
// servers (empty if none are configured). Each entry carries the applied enabled
// state, desired-enabled, the scopes that veto it, and any pending action.
func (s *ManagedSession) MCPStatus() []mcp.ControllerStatus {
	s.mu.Lock()
	ctrl := s.infra.mcpController
	s.mu.Unlock()
	if ctrl == nil {
		return nil
	}
	return ctrl.Status()
}

// mcpSummary rolls this session's MCP server states into the glanceable counts
// carried in SessionInfo. Returns nil when there are no servers, so the status
// line indicator stays absent rather than showing an empty "0 servers".
//
// A disabled server is a voluntary choice, so it is counted as Disabled (neutral)
// rather than Unhealthy; only an enabled server that failed or exited is an
// alarm. A server waiting for sign-in is counted as AuthRequired, not
// Unhealthy: it needs the user, it is not broken. Pending counts servers whose
// desired policy hasn't been applied yet.
func (s *ManagedSession) mcpSummary() *MCPSummary {
	status := s.MCPStatus()
	if len(status) == 0 {
		return nil
	}
	sum := &MCPSummary{Total: len(status)}
	for _, st := range status {
		switch st.State {
		case mcp.StateDisabled:
			sum.Disabled++
		case mcp.StateReady, mcp.StateIdle:
			sum.Ready++
		case mcp.StateStarting, mcp.StateRestarting, mcp.StateDisabling:
			sum.Pending++
		case mcp.StateFailed, mcp.StateExited:
			sum.Unhealthy++
		case mcp.StateAuthRequired:
			sum.AuthRequired++
		}
		if st.PendingAction != "" {
			switch st.State {
			case mcp.StateStarting, mcp.StateRestarting, mcp.StateDisabling:
				// Already counted as Pending from the transient state.
			default:
				sum.Pending++
			}
		}
	}
	return sum
}

// wireMCPRefresh connects the MCP controller's prompt-refresh hook to this
// session's runtime, and registers a manager OnChange callback that publishes
// MCPChanged so clients recolor the status line live. When a server is
// enabled/disabled/restarted the tool set changes, so the base system prompt is
// rebuilt from the registry (never string-patched) and re-applied to the agent.
// No-op if there is no controller or prompt builder.
func (s *ManagedSession) wireMCPRefresh() {
	ctrl := s.infra.mcpController
	build := s.infra.buildBasePrompt
	reg := s.infra.toolReg
	mgr := s.infra.mcpMgr
	rt := s.runtime
	if ctrl == nil || build == nil || reg == nil || rt == nil {
		return
	}
	ctrl.SetRefreshPrompt(func() {
		// The MCP controller only reconciles at quiescence, so the agent is not
		// running; a refusal here would mean the tool list and the prompt
		// disagree, which the next reconcile corrects.
		_ = rt.RefreshBaseSystemPrompt(build(reg.Specs()))
	})
	if mgr != nil {
		// Fired from a manager goroutine. Tool/prompt sync is deferred to
		// quiescence so a handshake finishing mid-turn cannot mutate the live
		// tool set. The bus publish is cheap and always live.
		mgr.OnChange(func(st mcp.ServerStatus) {
			s.publishMCPChanged()
			switch st.State {
			case mcp.StateReady, mcp.StateIdle, mcp.StateFailed, mcp.StateExited, mcp.StateDisabled, mcp.StateAuthRequired:
				name := st.Name
				go s.scheduleMCPToolSync(name)
			}
		})
		// Start begins handshakes before the session runtime exists. Reconcile
		// terminal servers which completed during that gap because OnChange only
		// observes transitions after it is registered.
		for _, st := range mgr.Status() {
			switch st.State {
			case mcp.StateReady, mcp.StateIdle, mcp.StateFailed, mcp.StateExited, mcp.StateDisabled, mcp.StateAuthRequired:
				go s.scheduleMCPToolSync(st.Name)
			}
		}
	}
}

// waitForInitialMCP gives an empty session's first model request a stable tool
// set. Session construction remains non-blocking; only the first prompt waits,
// and failures or a deadline still let the turn proceed; late tools follow the
// existing deferred sync path. The manager already logs each failed server;
// this method adds the otherwise-invisible timeout/cancellation case.
func (s *ManagedSession) waitForInitialMCP(runCtx context.Context) error {
	s.mu.Lock()
	mgr := s.infra.mcpMgr
	s.mu.Unlock()
	if mgr == nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(runCtx, firstTurnMCPWaitTimeout)
	defer cancel()
	err := mgr.WaitSettled(ctx)
	if runCtx.Err() != nil {
		return runCtx.Err()
	}
	if err != nil {
		states := make([]string, 0)
		for _, st := range mgr.Status() {
			if st.State == mcp.StateStarting || st.State == mcp.StateRestarting || st.State == mcp.StateDisabling {
				states = append(states, st.Name+"="+string(st.State))
			}
		}
		slog.Warn("first turn starting before MCP startup settled",
			"session", s.ID, "error", err, "servers", states)
	}
	// WaitSettled can observe Ready just before OnChange copies the discovered
	// tools into the registry. Synchronize terminal states here, before Agent.Send
	// begins. TryLock keeps the same deadline over both discovery and a concurrent
	// reload/restart. If discovery used the whole budget, take the lock only when
	// immediately available: ready servers still reach this turn, while no slow
	// lifecycle operation can extend the timeout.
	locked := s.mcpLifecycleMu.TryLock()
	if ctx.Err() != nil {
		if !locked {
			slog.Warn("first turn starting before settled MCP tools could be synchronized", "session", s.ID)
			return nil
		}
	} else {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for !locked {
			select {
			case <-runCtx.Done():
				return runCtx.Err()
			case <-ctx.Done():
				locked = s.mcpLifecycleMu.TryLock()
				if !locked {
					slog.Warn("first turn starting before settled MCP tools could be synchronized", "session", s.ID)
					return nil
				}
			case <-ticker.C:
				locked = s.mcpLifecycleMu.TryLock()
			}
		}
	}
	defer s.mcpLifecycleMu.Unlock()
	if runCtx.Err() != nil {
		return runCtx.Err()
	}
	s.mu.Lock()
	mgr = s.infra.mcpMgr
	ctrl := s.infra.mcpController
	s.mu.Unlock()
	if mgr == nil || ctrl == nil {
		return nil
	}
	for _, st := range mgr.Status() {
		if runCtx.Err() != nil {
			return runCtx.Err()
		}
		switch st.State {
		case mcp.StateReady, mcp.StateIdle, mcp.StateFailed, mcp.StateExited, mcp.StateDisabled, mcp.StateAuthRequired:
			ctrl.SyncServer(st.Name)
		}
	}
	return nil
}

// publishMCPChanged emits the current MCP summary on the session bus so open
// clients recolor the status line and an open panel re-fetches detail. No-op
// when the session has no MCP servers.
func (s *ManagedSession) publishMCPChanged() {
	sum := s.mcpSummary()
	if sum == nil {
		return
	}
	s.runtime.Bus.Publish(bus.MCPChanged{
		SessionID:    s.ID,
		Total:        sum.Total,
		Ready:        sum.Ready,
		Disabled:     sum.Disabled,
		Unhealthy:    sum.Unhealthy,
		Pending:      sum.Pending,
		AuthRequired: sum.AuthRequired,
	})
}

// scheduleMCPToolSync registers one server's tools (and refreshes the prompt)
// at quiescence. A handshake that finishes during a turn is queued onto the
// existing deferred-reconcile worker so the live tool set does not change
// mid-request.
//
// A cancelled session context means moa or the session is stopping: the
// handshake it aborts reports the server as failed, and syncing that would
// withdraw its tools from the session about to be saved.
func (s *ManagedSession) scheduleMCPToolSync(name string) {
	if name == "" || s.closing.Load() {
		return
	}
	if ctx := s.infra.sessionCtx; ctx != nil && ctx.Err() != nil {
		return
	}
	s.pendingMCPMu.Lock()
	if s.pendingMCPSync == nil {
		s.pendingMCPSync = map[string]struct{}{}
	}
	s.pendingMCPSync[name] = struct{}{}
	s.pendingMCPMu.Unlock()
	applied, hasCtrl := s.mcpApplyToolSync()
	if !hasCtrl {
		return
	}
	if !applied {
		s.armMCPReconcile()
	}
}

func (s *ManagedSession) mcpApplyToolSync() (applied, hasCtrl bool) {
	s.mcpLifecycleMu.Lock()
	defer s.mcpLifecycleMu.Unlock()
	if s.closing.Load() {
		return false, false
	}
	s.mu.Lock()
	ctrl := s.infra.mcpController
	s.mu.Unlock()
	if ctrl == nil {
		return false, false
	}
	return s.runtime.DoIfQuiescent(func() { s.applyPendingMCPToolSync(ctrl) }), true
}

func (s *ManagedSession) applyPendingMCPToolSync(ctrl *mcp.Controller) {
	s.pendingMCPMu.Lock()
	names := make([]string, 0, len(s.pendingMCPSync))
	for n := range s.pendingMCPSync {
		names = append(names, n)
	}
	s.pendingMCPSync = nil
	s.pendingMCPMu.Unlock()
	for _, n := range names {
		ctrl.SyncServer(n)
	}
}

// closeMCP cancels the session context first so an in-flight handshake
// aborts, then closes the manager. Clearing OnChange prevents a closing
// manager's Exited notification from unregistering tools on a replacement.
func (s *ManagedSession) closeMCP() {
	if s.infra.sessionCancel != nil {
		s.infra.sessionCancel()
	}
	if s.infra.mcpMgr != nil {
		s.infra.mcpMgr.OnChange(nil)
		s.infra.mcpMgr.Close()
	}
}

// RestartMCPServer restarts a single MCP server for this session and re-syncs
// the tool registry with its (possibly changed) tool set. Other servers are
// untouched. Returns ErrNoMCP if the session has no MCP manager,
// mcp.ErrUnknownServer for a name it doesn't manage, mcp.ErrServerDisabled for a
// disabled server (enable it first), or ErrBusy if the session is running or
// awaiting a permission decision.
func (s *ManagedSession) RestartMCPServer(name string) (mcp.ServerStatus, error) {
	// Serialize with reconcile/reload so a restart never runs concurrently with a
	// policy reconcile or a manager swap; the desired-policy check inside
	// Controller.Restart then reflects any disable committed before we acquired
	// the guard (finding: restart must not respawn a now-disabled server).
	s.mcpLifecycleMu.Lock()
	defer s.mcpLifecycleMu.Unlock()

	// A session being closed is having its MCP manager torn down; respawning a
	// server into it would leave a process nobody owns.
	if s.closing.Load() {
		return mcp.ServerStatus{}, ErrNotFound
	}

	s.mu.Lock()
	ctrl := s.infra.mcpController
	ctx := s.infra.sessionCtx
	s.mu.Unlock()
	if ctrl == nil {
		return mcp.ServerStatus{}, ErrNoMCP
	}

	// A restart swaps this server's tool schemas. If a model turn is in flight
	// (or a permission decision is pending), it was handed the pre-restart tools
	// and could then hit an "unknown tool" between response and dispatch. Run the
	// restart inside DoIfQuiescent so it holds the state lock across the tool-set
	// mutation: a SendPrompt can't transition Idle/Error → Running in the gap and
	// receive the old registry. If not quiescent, refuse with ErrBusy.
	var st mcp.ServerStatus
	var restartErr error
	if !s.runtime.DoIfQuiescent(func() { st, restartErr = ctrl.Restart(ctx, name) }) {
		return mcp.ServerStatus{}, ErrBusy
	}
	return st, restartErr
}

// reloadMCP reloads MCP servers for a session.
func (s *ManagedSession) reloadMCP(sessionCfg core.MoaConfig) error {
	// The lifecycle guard held by callers makes this check atomic with teardown:
	// once closing starts, no replacement manager may outlive the session.
	if s.closing.Load() {
		return ErrBusy
	}

	// Phase 1: prepare (no mutation).
	projectServers, err := core.LoadMCPFile(filepath.Join(s.CWD, ".mcp.json"))
	if err != nil {
		return err
	}

	merged := core.MergeMCPServers(sessionCfg.MCPServers, projectServers)

	// Use the LIVE disable policy (session toggles mutate the controller, not the
	// bootstrap snapshot in infra.mcpPolicy), so a reload doesn't revive a server
	// disabled since startup.
	reloadPolicy := s.infra.mcpPolicy
	if s.infra.mcpController != nil {
		reloadPolicy = s.infra.mcpController.Policy()
	}

	var newMgr *mcp.Manager
	var newTools []core.Tool
	if len(merged) > 0 {
		newMgr = mcp.NewManager(nil, s.CWD)
		// Honor the session's disable policy on reload too, so a vetoed server
		// isn't spawned just because the project's .mcp.json became trusted.
		newMgr.Start(s.infra.sessionCtx, merged, reloadPolicy.DisabledSet())
		waitCtx, cancel := context.WithTimeout(s.infra.sessionCtx, 16*time.Second)
		_ = newMgr.WaitSettled(waitCtx)
		cancel()
		newTools = newMgr.Tools()
	}

	if newMgr != nil && len(newTools) == 0 {
		newMgr.Close()
		return fmt.Errorf("MCP servers started but no tools available; keeping existing tools")
	}

	// Phase 2+3: swap the tool set atomically against run-start. DoIfQuiescent
	// holds the state lock across the swap, so a SendPrompt can't transition
	// Idle/Error → Running between a busy check and the registry mutation and be
	// handed a half-swapped tool set. If not quiescent, refuse with ErrBusy.
	swapped := s.runtime.DoIfQuiescent(func() {
		s.mu.Lock()
		oldMgr := s.infra.mcpMgr

		// Deregister old MCP tools.
		for _, spec := range s.infra.toolReg.Specs() {
			if strings.HasPrefix(spec.Name, mcp.ToolPrefix) {
				s.infra.toolReg.Unregister(spec.Name)
			}
		}
		s.infra.mcpMgr = newMgr
		// Rebuild the controller over the new manager (the old one pointed at the
		// now-closed manager) and rewire its prompt refresh. It registers the new
		// manager's tools itself.
		if newMgr != nil {
			reg, broker := s.infra.toolReg, s.runtime.Context().SecretBroker
			s.infra.mcpController = mcp.NewController(mcp.ControllerConfig{
				Manager:   newMgr,
				Registry:  reg,
				Policy:    reloadPolicy,
				AfterSync: func() { secretaction.SyncBrowserFillTool(reg, broker) },
			})
		} else {
			s.infra.mcpController = nil
		}
		s.mcpCtrl.Store(s.infra.mcpController)
		secretaction.SyncBrowserFillTool(s.infra.toolReg, s.runtime.Context().SecretBroker)
		s.infra.UntrustedMCP = false
		s.mu.Unlock()

		s.wireMCPRefresh()

		// Cleanup old manager after the swap (still inside the barrier: closing it
		// can't race a run that was blocked from starting).
		if oldMgr != nil {
			oldMgr.OnChange(nil)
			oldMgr.Close()
		}
	})
	if !swapped {
		if newMgr != nil {
			newMgr.Close()
		}
		return ErrBusy
	}
	return nil
}

func modelDisplayName(m core.Model) string {
	if m.Name != "" {
		return m.Name
	}
	return m.ID
}

// creatorTZOf is the creating device's zone recorded in a session's metadata,
// "" when absent or no longer valid.
func creatorTZOf(meta map[string]any) string {
	tz, _ := meta[session.MetaCreatorTZ].(string)
	if tz == "" {
		return ""
	}
	if _, err := tasks.LoadZone(tz); err != nil {
		return ""
	}
	return tz
}

// afterSessionUnlink is a test seam at Delete's crash boundary: a saved
// session's file is gone and its settlement is not yet committed. Nil in
// production.
var afterSessionUnlink func(sessionID string)

// beforeSessionPublish is a test seam between a built session's persistence
// and its publication in the manager. Nil in production.
var beforeSessionPublish func(*ManagedSession)

// settleScheduledWork settles, before a session is deleted, the scheduled
// runs bound to it, including a run that reserved it and is not yet bound
// (created, crash, before T1). The runs are found in SQLite alone: the
// session's file is never read. Undelivered work becomes Not sent;
// delivered work ends with an unknown outcome. A failure refuses the delete:
// removing the file first could let a restart recreate the session.
//
// unlink, when not nil, removes a saved session's file. SQLite cannot roll
// an unlink back, so a saved delete goes in three steps: a committed discard
// intent (nothing recreates or delivers to the session meanwhile), the
// unlink, and the settlement, which clears the intent. A refused unlink
// withdraws the intent and settles nothing; its error is returned as is. Once the file is
// gone the delete has happened: a settlement that fails then is logged and
// finished at the next start (finishSessionDiscards).
//
// Called with m.mu held: sess is the live session (nil when saved), read
// from m.sessions by the caller, and nothing here takes a Manager lock.
func (m *Manager) settleScheduledWork(id string, sess *ManagedSession, unlink func() error) error {
	saved := unlink != nil
	if !saved {
		unlink = func() error { return nil }
	}
	if m.tasks == nil {
		return unlink()
	}
	if _, err := os.Stat(m.tasks.Path()); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return unlink() // no task database: nothing can be bound to the session
		}
		// An unreadable database is not an empty one.
		return fmt.Errorf("settle scheduled work of session %s: %w", id, err)
	}
	var err error
	if saved {
		err = m.tasks.MarkSessionDiscarding(m.baseCtx, id)
	} else {
		_, err = m.tasks.SettleSessionDeleted(m.baseCtx, id)
	}
	if err != nil {
		if errors.Is(err, tasks.ErrSchemaTooNew) {
			// A newer moa owns this database; this binary cannot write it
			// and must not make sessions undeletable because of it.
			slog.Warn("scheduled work not settled: task database is newer than this binary", "session", id)
			return unlink()
		}
		return fmt.Errorf("settle scheduled work of session %s: %w", id, err)
	}
	if !saved {
		return nil
	}
	if err := unlink(); err != nil {
		if cerr := m.tasks.ClearSessionDiscard(m.baseCtx, id); cerr != nil {
			slog.Warn("session delete refused; its discard mark stays until the next start", "session", id, "error", cerr)
		}
		return err
	}
	if afterSessionUnlink != nil {
		afterSessionUnlink(id)
	}
	if _, err := m.tasks.SettleSessionDeleted(m.baseCtx, id); err != nil {
		slog.Warn("deleted session's scheduled work not settled; the next start settles it", "session", id, "error", err)
	}
	return nil
}

// recordCodebaseKeyOnResume gives a session from before keys were recorded
// the key of the repository it still runs in, as CreateSession does for a
// new one. It is saved with the next snapshot, so the session keeps its
// project once its worktree is removed, also through a full rebuild of the
// index.
func recordCodebaseKeyOnResume(saved *session.Session, cwd string) {
	if cwd == "" || session.CodebaseKeyIn(saved.Metadata) != "" {
		return
	}
	key, ok := repoCodebaseKeyOf(cwd)
	if !ok {
		return
	}
	if saved.Metadata == nil {
		saved.Metadata = make(map[string]any)
	}
	saved.Metadata[session.MetaCodebaseKey] = key
}

// recordedCodebaseKey is the project recorded for a session when it was
// created: read back from its metadata when it is restored, or just resolved
// for a new one. "" for sessions older than that record and directories
// outside any repository.
func recordedCodebaseKey(opts *buildOpts) string {
	if opts == nil {
		return ""
	}
	if key := session.CodebaseKeyIn(opts.initialMetadata); key != "" {
		return key
	}
	return opts.codebaseKey
}
