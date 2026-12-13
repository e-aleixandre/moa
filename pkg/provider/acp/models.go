package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

// The models an agent advertises in session/new (configOptions, category
// "model") become moa models "<prefix><value>", so the selector and an
// owner's `model:` can name them. Each model offers its own thought levels
// (the agent returns them when the model is set), learned once per model.
// Both are cached in moa's config directory, never in the agent's, so they
// are known before the first session of a new process.

var modelsMu sync.Mutex

type cachedModels struct {
	Models []core.Model `json:"models"`
	// Levels holds each model's thought level names, by moa model id; an
	// empty list is a model with none.
	Levels map[string][]string `json:"levels,omitempty"`
}

func (a *Agent) loadModelsCache() cachedModels {
	var c cachedModels
	if b, err := os.ReadFile(a.statePath("models")); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	return c
}

// defaultModel is the model that leaves the choice to the agent. A built-in
// one (the agent's) wins over it.
func (a *Agent) defaultModel() core.Model {
	return core.Model{ID: a.Name, Provider: a.Name, Name: a.Label + " (default)", Pricing: &core.Pricing{}}
}

// loadCachedModels registers the models learned in an earlier run.
func (a *Agent) loadCachedModels() {
	modelsMu.Lock()
	defer modelsMu.Unlock()
	c := a.loadModelsCache()
	core.RegisterProviderModels(a.Name, append([]core.Model{a.defaultModel()}, c.Models...), c.Levels)
}

// learnModels registers the models the agent offers and the thought levels
// of each. A model whose levels are not known yet is set once to read them,
// and the agent's current model is restored afterwards: setting options is
// local to the agent and calls no model.
func (s *agentSession) learnModels(ctx context.Context) {
	a := s.agent
	model := findOption(s.options, "model")
	if model == nil {
		return
	}
	modelsMu.Lock()
	defer modelsMu.Unlock()
	levels := a.loadModelsCache().Levels
	if levels == nil {
		levels = map[string][]string{}
	}
	current := model.CurrentValue
	// Never probe by switching away from a model we can't restore (e.g.
	// session/load returned an empty or retired key). Stream will select
	// the requested model directly from the advertised choices.
	canRestore := current != "" && model.offers(current)
	if canRestore {
		levels[a.ModelPrefix+current] = levelNames(s.options)
		levels[a.Name] = levelNames(s.options)
	}
	probed := false
	var models []core.Model
	for _, c := range model.Options {
		id := a.ModelPrefix + c.Value
		models = append(models, core.Model{ID: id, Provider: a.Name, Name: displayName(c.Name, c.Value) + " (" + a.Label + ")", Pricing: &core.Pricing{}})
		if _, known := levels[id]; known || !canRestore {
			continue
		}
		if opts, err := s.setConfigOption(ctx, model.ID, c.Value); err == nil {
			levels[id] = levelNames(opts)
			probed = true
		}
	}
	if probed {
		if opts, err := s.setConfigOption(ctx, model.ID, current); err == nil {
			s.options = opts
		}
	}
	core.RegisterProviderModels(a.Name, append([]core.Model{a.defaultModel()}, models...), levels)
	b, _ := json.MarshalIndent(cachedModels{Models: models, Levels: levels}, "", "  ")
	path := a.statePath("models")
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	tmp := path + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, path)
	}
}

// discover learns the agent's models from a conversation opened only for
// that, in an empty directory, then closes the process. Nothing is prompted.
func (p *Provider) discover(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp("", "moa-acp-discover-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	s, err := p.start(dir, false, false)
	if err != nil {
		return err
	}
	defer s.close()
	if _, err := p.initialize(ctx, s); err != nil {
		return err
	}
	var res struct {
		SessionID     string         `json:"sessionId"`
		ConfigOptions []configOption `json:"configOptions"`
	}
	if err := s.conn.call(ctx, "session/new", map[string]any{"cwd": dir, "mcpServers": []any{}}, &res); err != nil {
		return fmt.Errorf("session/new: %w", err)
	}
	s.id, s.options = res.SessionID, res.ConfigOptions
	s.learnModels(ctx)
	return nil
}

func logDiscover(name string, err error) {
	slog.Warn("acp: could not learn the agent's models", "agent", name, "error", err)
}

// start runs a new agent process in cwd, connected but not initialized.
func (p *Provider) start(cwd string, fullAccess, withMCP bool) (*agentSession, error) {
	path, args := p.agent.Command(fullAccess, withMCP)
	cmd := exec.Command(path, args...)
	cmd.Dir = cwd
	if len(p.agent.Env) > 0 {
		cmd.Env = append(os.Environ(), p.agent.Env...)
	}
	setProcessGroup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		err = fmt.Errorf("start %s: %w", p.agent.Label, err)
		if p.agent.StartHint != "" {
			err = fmt.Errorf("%w (%s)", err, p.agent.StartHint)
		}
		return nil, err
	}
	s := &agentSession{
		agent:    &p.agent,
		cwd:      cwd,
		cmd:      cmd,
		argv:     append([]string{path}, args...),
		signal:   make(chan struct{}, 1),
		tools:    map[string]*toolState{},
		commands: map[string]bool{},
		lastUsed: time.Now(),
	}
	s.conn = newRPCConn(stdout, stdin, s.onMessage)
	return s, nil
}

// levelNames are the names of the thought levels options offer, empty when
// they offer none.
func levelNames(options []configOption) []string {
	names := []string{}
	if o := findOption(options, "thought_level"); o != nil {
		for _, c := range o.Options {
			names = append(names, displayName(c.Name, c.Value))
		}
	}
	return names
}

func findOption(options []configOption, category string) *configOption {
	for i := range options {
		if options[i].Category == category {
			return &options[i]
		}
	}
	return nil
}

func displayName(name, value string) string {
	if name != "" {
		return name
	}
	return value
}

// LoadCachedModels registers the models agent advertised in an earlier run,
// before any model spec is validated.
func LoadCachedModels(agent *Agent) { agent.loadCachedModels() }
