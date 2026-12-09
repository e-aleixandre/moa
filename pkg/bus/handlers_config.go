// handlers_config.go contains bus handlers for the corresponding session concerns.

package bus

import (
	"fmt"
	"strings"

	"github.com/e-aleixandre/moa/pkg/core"
)

func registerConfigPromptHandlers(sctx *SessionContext) {
	b := sctx.Bus
	b.OnCommand(func(cmd ReloadPromptSources) error {
		// Nil outside serve (CLI, tests), where nothing owns a prompt builder.
		// Treated as done rather than as a failure: the barrier would otherwise
		// be retried forever against a session that can never satisfy it.
		if sctx.ReloadPrompt == nil {
			return nil
		}
		if sctx.State != nil {
			if !sctx.State.DoIfIdle(func() { sctx.ReloadPrompt() }) {
				return ErrSessionBusy
			}
		} else {
			sctx.ReloadPrompt()
		}
		return nil
	})
}

func registerConfigHandlers(sctx *SessionContext) {
	b := sctx.Bus
	b.OnCommand(func(cmd SwitchModel) error {
		if sctx.ProviderFactory == nil {
			return fmt.Errorf("model switching unavailable: provider factory not configured")
		}
		// "daybreak" (or the retired alias) is GPT-6 Sol with the program on.
		newModel, daybreakSpec, ok := core.ResolveModelDaybreak(cmd.ModelSpec)
		if !ok {
			if err := core.ValidateModelSpec(cmd.ModelSpec); err != nil {
				return err
			}
		}
		// With Daybreak on, a model the catalog rules out is refused rather
		// than switching Daybreak off behind the user's back.
		daybreak := daybreakSpec || sctx.Agent.Daybreak()
		availability := DaybreakAvailability(sctx)
		if daybreak && availability.Rejects(newModel) {
			return fmt.Errorf("%s doesn't support Daybreak. Turn off Daybreak or choose GPT-6 Sol", modelLabel(newModel))
		}
		// Switching to or from an ACP agent changes the execution backend (an
		// agent process vs moa's loop); allow it when idle (including sessions
		// with history), and refuse only while a turn or approval is in flight.
		if oldProvider := sctx.Agent.Model().Provider; newModel.Provider != oldProvider && sctx.State != nil {
			agent := ""
			if core.IsAgentProvider(newModel.Provider) {
				agent = newModel.Provider
			} else if core.IsAgentProvider(oldProvider) {
				agent = oldProvider
			}
			if st := sctx.State.Current(); agent != "" && st != StateIdle && st != StateError {
				return fmt.Errorf("cannot switch between %s and another model while the session is busy (%s)", core.AgentProviderLabel(agent), st)
			}
		}
		newProvider, err := sctx.ProviderFactory(newModel)
		if err != nil {
			return fmt.Errorf("provider error: %w", err)
		}
		thinking := cmd.Thinking
		if thinking == "" {
			// The running level is the current model's effort, not a position.
			thinking = core.ThinkingPosition(sctx.Agent.Model(), sctx.Agent.ThinkingLevel())
		}
		thinking, err = core.EffectiveThinkingLevel(newModel, thinking)
		if err != nil {
			return err
		}
		compactAt := sctx.Agent.CompactAt()
		rescaled, rescale := rescaleCompactAt(compactAt, sctx.Agent.CompactAtFloor(), sctx.Agent.Model().MaxInput, newModel.MaxInput)
		if rescale {
			compactAt = rescaled
		}
		// One change, not three: a running agent picks it up at its next
		// request, which must not see the new model with the old model's
		// thinking level or threshold.
		var application string
		if a, ok := sctx.Agent.(interface {
			ReconfigureWithApplication(core.Provider, core.Model, string, int) (string, error)
		}); ok {
			application, err = a.ReconfigureWithApplication(newProvider, newModel, thinking, compactAt)
		} else {
			err = sctx.Agent.Reconfigure(newProvider, newModel, thinking, compactAt)
		}
		if err != nil {
			return err
		}
		if cmd.Application != nil {
			*cmd.Application = application
		}
		if daybreakSpec && !sctx.Agent.Daybreak() {
			sctx.Agent.SetDaybreak(true)
		}
		modelName := modelLabel(newModel)
		// A model that can't serve fast mode silently drops the flag, so a
		// session left marked fast would claim a speed it isn't getting.
		// Turning it off here also means coming back to a capable model
		// doesn't quietly resume paying the premium.
		if sctx.Agent.Fast() && !core.SupportsFast(newModel.ID) {
			sctx.Agent.SetFast(false)
		}
		fast := sctx.Agent.Fast()
		fastSupported := core.SupportsFast(newModel.ID)
		fastNote := core.FastNote(newModel.ID)
		daybreakOn := sctx.Agent.Daybreak()
		daybreakSupported := availability.Sendable(newModel)
		changed := ConfigChanged{
			Daybreak:          &daybreakOn,
			DaybreakSupported: &daybreakSupported,
			SessionID:         sctx.SessionID,
			Model:             modelName,
			Provider:          newModel.Provider,
			Thinking:          thinking,
			ContextWindow:     newModel.MaxInput,
			Fast:              &fast,
			FastSupported:     &fastSupported,
			FastNote:          &fastNote,
		}
		if rescale {
			changed.CompactAt = &rescaled
		}
		sctx.Bus.Publish(changed)
		return nil
	})

	b.OnCommand(func(cmd SetThinking) error {
		effective, err := core.EffectiveThinkingLevel(sctx.Agent.Model(), cmd.Level)
		if err != nil {
			return err
		}
		var application string
		if a, ok := sctx.Agent.(interface{ SetThinkingWithApplication(string) (string, error) }); ok {
			application, err = a.SetThinkingWithApplication(effective)
		} else {
			err = sctx.Agent.SetThinkingLevel(effective)
		}
		if err != nil {
			return err
		}
		if cmd.Application != nil {
			*cmd.Application = application
		}
		sctx.Bus.Publish(ConfigChanged{
			SessionID: sctx.SessionID,
			Thinking:  effective,
		})
		return nil
	})

	b.OnCommand(func(cmd SetCompactAt) error {
		if cmd.Tokens < 0 {
			return fmt.Errorf("compaction threshold cannot be negative")
		}
		if err := sctx.Agent.SetCompactAt(cmd.Tokens); err != nil {
			return err
		}
		tokens := cmd.Tokens
		sctx.Bus.Publish(ConfigChanged{
			SessionID: sctx.SessionID,
			CompactAt: &tokens,
		})
		return nil
	})

	b.OnCommand(func(cmd SetDefaultCompactAt) error {
		if cmd.Tokens < 0 {
			return fmt.Errorf("compaction threshold cannot be negative")
		}
		// Deliberately not gated on "agent is running": a global threshold must
		// reach long runs, which are the ones that overflow.
		sctx.Agent.SetDefaultCompactAt(cmd.Tokens)
		return nil
	})
}

func registerPathPolicyHandlers(sctx *SessionContext) {
	b := sctx.Bus
	b.OnCommand(func(cmd SetPathScope) error {
		if sctx.PathPolicy == nil {
			return fmt.Errorf("path policy not available")
		}
		scope := strings.ToLower(cmd.Scope)
		// Normalize ws+N → workspace (extra paths come via AddAllowedPath).
		if strings.HasPrefix(scope, "ws") {
			scope = "workspace"
		}
		switch scope {
		case "workspace":
			sctx.PathPolicy.SetUnrestricted(false)
		case "unrestricted":
			sctx.PathPolicy.SetUnrestricted(true)
		default:
			return fmt.Errorf("invalid scope %q (options: workspace, unrestricted)", cmd.Scope)
		}
		sctx.Bus.Publish(ConfigChanged{
			SessionID: sctx.SessionID,
			PathScope: sctx.PathPolicy.Scope(),
		})
		return nil
	})

	b.OnCommand(func(cmd AddAllowedPath) error {
		if sctx.PathPolicy == nil {
			return fmt.Errorf("path policy not available")
		}
		if err := sctx.PathPolicy.AddPath(cmd.Path); err != nil {
			return err
		}
		sctx.Bus.Publish(ConfigChanged{
			SessionID: sctx.SessionID,
			PathScope: sctx.PathPolicy.Scope(),
		})
		return nil
	})

	b.OnCommand(func(cmd RemoveAllowedPath) error {
		if sctx.PathPolicy == nil {
			return fmt.Errorf("path policy not available")
		}
		if !sctx.PathPolicy.RemovePath(cmd.Path) {
			return fmt.Errorf("%s not in allowed paths", cmd.Path)
		}
		sctx.Bus.Publish(ConfigChanged{
			SessionID: sctx.SessionID,
			PathScope: sctx.PathPolicy.Scope(),
		})
		return nil
	})
}

// rescaleCompactAt keeps a session's threshold at the same fraction of the
// context window across a model switch. Reports false when it stays as is.
func rescaleCompactAt(current, floor, oldWindow, newWindow int) (int, bool) {
	if current <= 0 || oldWindow <= 0 || newWindow <= 0 || newWindow == oldWindow {
		return 0, false
	}
	rescaled := int(float64(current) / float64(oldWindow) * float64(newWindow))
	if rescaled < floor {
		rescaled = floor
	}
	if rescaled >= newWindow {
		rescaled = 0
	}
	if rescaled == current {
		return 0, false
	}
	return rescaled, true
}

// DaybreakAvailability is the session's view of the account catalog; a
// session without one behaves as if the catalog was never loaded.
func DaybreakAvailability(sctx *SessionContext) core.DaybreakAvailability {
	if sctx == nil || sctx.DaybreakCatalog == nil {
		return core.DaybreakAvailability{}
	}
	return sctx.DaybreakCatalog()
}

func modelLabel(m core.Model) string {
	if m.Name != "" {
		return m.Name
	}
	return m.ID
}
