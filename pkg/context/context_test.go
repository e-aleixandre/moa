package agentcontext

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

func TestBuildSystemPrompt_MemoryAndCheckpointGuidanceWithoutIndex(t *testing.T) {
	prompt := BuildSystemPrompt(SystemPromptOptions{Tools: []core.ToolSpec{{Name: "memory"}, {Name: "checkpoint"}, {Name: "load_skill"}, {Name: "tasks"}}, CWD: "/test"})
	for _, want := range []string{
		"Memory is a last resort",
		"a pointer to an external one can be appropriate",
		"Standing instructions belong in AGENTS.md",
		"never write it yourself",
		"secrets in protected config",
		"canonical source",
		"matching skill exists",
		"Keep your checklist in tasks; list before creating duplicates; use ask for something you need from the owner, then continue work; claim only from your project's backlog",
		"checkpoint tool as a session-local ephemeral slot",
		"when preparing to compact",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q", want)
		}
	}
	// Eligibility, lifecycle and update/delete live in the memory tool's
	// description; repeating them here paid for them twice on every request.
	for _, dup := range []string{"costly or hard to reconstruct", "durable or invalidate_when", "Update existing facts"} {
		if strings.Contains(prompt, dup) {
			t.Fatalf("prompt repeats the memory tool's description: %q", dup)
		}
	}
}

func TestLoadAgentsMD_Global(t *testing.T) {
	globalDir := t.TempDir()
	cwd := t.TempDir()

	_ = os.WriteFile(filepath.Join(globalDir, "AGENTS.md"), []byte("# Global rules"), 0o644)

	content, err := LoadAgentsMD(cwd, globalDir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(content, "Global rules") {
		t.Fatalf("expected global content: %q", content)
	}
}

func TestLoadAgentsMD_ProjectLocal(t *testing.T) {
	cwd := t.TempDir()
	_ = os.WriteFile(filepath.Join(cwd, "AGENTS.md"), []byte("# Project rules"), 0o644)

	// Isolate agentHome: an empty one falls back to the real user config dir,
	// so a developer's own global AGENTS.md would leak into the result.
	content, err := LoadAgentsMD(cwd, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(content, "Project rules") {
		t.Fatalf("expected project content: %q", content)
	}
}

func TestLoadAgentsMD_Priority(t *testing.T) {
	// Create: /tmp/root/AGENTS.md and /tmp/root/sub/AGENTS.md
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	_ = os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("ROOT"), 0o644)
	_ = os.WriteFile(filepath.Join(sub, "AGENTS.md"), []byte("SUB"), 0o644)

	content, err := LoadAgentsMD(sub, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// ROOT should come before SUB (ancestor first, CWD last)
	rootIdx := strings.Index(content, "ROOT")
	subIdx := strings.Index(content, "SUB")
	if rootIdx < 0 || subIdx < 0 {
		t.Fatalf("expected both sections: %q", content)
	}
	if rootIdx >= subIdx {
		t.Fatal("expected ROOT before SUB (ancestors first)")
	}
}

func TestLoadAgentsMD_Dedup(t *testing.T) {
	cwd := t.TempDir()
	_ = os.WriteFile(filepath.Join(cwd, "AGENTS.md"), []byte("ONCE"), 0o644)

	// Even with cwd == agentHome, should only appear once
	content, err := LoadAgentsMD(cwd, cwd)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(content, "ONCE") != 1 {
		t.Fatalf("expected content exactly once: %q", content)
	}
}

func TestLoadAgentsMD_NoFiles(t *testing.T) {
	cwd := t.TempDir()
	// Both roots must be isolated. With an empty agentHome this fell back to
	// the real user config dir, so the test failed on any machine whose owner
	// had a global AGENTS.md — which is every machine running the agent.
	content, err := LoadAgentsMD(cwd, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if content != "" {
		t.Fatalf("expected empty: %q", content)
	}
}

func TestBuildSystemPrompt(t *testing.T) {
	tools := []core.ToolSpec{
		{Name: "bash", Description: "Execute commands"},
		{Name: "read", Description: "Read files"},
	}

	prompt := BuildSystemPrompt(SystemPromptOptions{
		AgentsMD: "# Project: test",
		Tools:    tools,
		CWD:      "/test/cwd",
	})

	if !strings.Contains(prompt, "coding agent") {
		t.Error("expected role description")
	}
	if !strings.Contains(prompt, "Project: test") {
		t.Error("expected AGENTS.md content")
	}
	if !strings.Contains(prompt, "Current date") {
		t.Error("expected date")
	}
	if strings.Contains(prompt, "Current date and time") {
		t.Error("clock in the prompt restamps every rebuild and busts GPT-5.6 cache")
	}
	if !strings.Contains(prompt, "/test/cwd") {
		t.Error("expected CWD in prompt")
	}
}

func TestBuildSystemPrompt_PinnedTailIsStable(t *testing.T) {
	now := time.Date(2026, 8, 30, 21, 0, 0, 0, time.UTC)
	git := "Branch: main\nLast commit: abc def"
	opts := SystemPromptOptions{CWD: "/test", Now: now, Git: &git}
	a := BuildSystemPrompt(opts)
	b := BuildSystemPrompt(opts)
	if a != b {
		t.Fatal("pinned date/git must produce identical prompts")
	}
	if !strings.Contains(a, "Current date: Sunday, August 30, 2026") {
		t.Fatalf("date line: %q", a[strings.LastIndex(a, "Current date:"):])
	}
	if strings.Contains(a, "PM") || strings.Contains(a, "21:00") {
		t.Fatal("time of day leaked into the date line")
	}
	if !strings.Contains(a, git) {
		t.Fatal("expected pinned git section")
	}
}

func TestBuildSystemPrompt_WithVerify(t *testing.T) {
	tools := []core.ToolSpec{
		{Name: "bash", Description: "Execute commands"},
		{Name: "verify", Description: "Run verification checks"},
	}
	prompt := BuildSystemPrompt(SystemPromptOptions{Tools: tools, CWD: "/test", HasVerify: true})
	if !strings.Contains(prompt, "call the verify tool") {
		t.Error("expected verify guideline when hasVerify=true and verify tool present")
	}
}

func TestBuildSystemPrompt_VerifyFalseNoGuideline(t *testing.T) {
	tools := []core.ToolSpec{
		{Name: "bash", Description: "Execute commands"},
		{Name: "verify", Description: "Run verification checks"},
	}
	prompt := BuildSystemPrompt(SystemPromptOptions{Tools: tools, CWD: "/test"})
	if strings.Contains(prompt, "call the verify tool") {
		t.Error("expected no verify guideline when hasVerify=false")
	}
}

func TestBuildSystemPrompt_Empty(t *testing.T) {
	prompt := BuildSystemPrompt(SystemPromptOptions{})
	if !strings.Contains(prompt, "coding agent") {
		t.Error("expected role even with no AGENTS.md")
	}
	if !strings.Contains(prompt, "# Persistence") {
		t.Error("expected # Persistence section even with empty options (always emitted)")
	}
}

func TestBuildSystemPrompt_WithSkills(t *testing.T) {
	tools := []core.ToolSpec{
		{Name: "load_skill", Description: "Load a skill pack"},
	}
	skillsIndex := "Available skills (use the load_skill tool to load when relevant):\n- go-testing: Go Testing — Best practices for Go tests\n"
	prompt := BuildSystemPrompt(SystemPromptOptions{Tools: tools, CWD: "/test", SkillsIndex: skillsIndex})
	if !strings.Contains(prompt, "go-testing: Go Testing") {
		t.Error("expected skills index in prompt")
	}
	if !strings.Contains(prompt, "load_skill") {
		t.Error("expected load_skill tool in prompt")
	}
}

func TestBuildSystemPrompt_EmptySkills(t *testing.T) {
	prompt := BuildSystemPrompt(SystemPromptOptions{CWD: "/test"})
	if strings.Contains(prompt, "Available skills") {
		t.Error("empty skills index should not appear")
	}
}

func TestBuildSystemPrompt_WithMemory(t *testing.T) {
	prompt := BuildSystemPrompt(SystemPromptOptions{
		AgentsMD:    "# Project",
		CWD:         "/test",
		MemoryIndex: "- project/uses-docker — always use Docker",
		SkillsIndex: "Some skills here",
	})
	if !strings.Contains(prompt, "## Memory") {
		t.Error("expected Memory section")
	}
	if !strings.Contains(prompt, "uses-docker") {
		t.Error("expected memory index")
	}
	// Memory should be between AGENTS.md and skills
	agentsIdx := strings.Index(prompt, "# Project")
	memoryIdx := strings.Index(prompt, "## Memory")
	skillsIdx := strings.Index(prompt, "Some skills here")
	if agentsIdx >= memoryIdx {
		t.Error("memory should come after AGENTS.md")
	}
	if memoryIdx >= skillsIdx {
		t.Error("memory should come before skills")
	}
}

func TestBuildSystemPrompt_EmptyMemory(t *testing.T) {
	prompt := BuildSystemPrompt(SystemPromptOptions{CWD: "/test"})
	if strings.Contains(prompt, "## Memory") {
		t.Error("empty memory should not appear in prompt")
	}
}

func TestBuildSystemPrompt_Sections_FullToolSet(t *testing.T) {
	tools := []core.ToolSpec{
		{Name: "bash", Description: "Execute commands"},
		{Name: "read", Description: "Read files"},
		{Name: "edit", Description: "Edit files"},
		{Name: "write", Description: "Write files"},
	}
	prompt := BuildSystemPrompt(SystemPromptOptions{Tools: tools, CWD: "/test"})

	for _, want := range []string{"# Persistence", "# Style", "# Conventions", "# Git", "(interrupted by user)"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("expected prompt to contain %q", want)
		}
	}
	if idx, sidx := strings.Index(prompt, "# Persistence"), strings.Index(prompt, "# Style"); idx == -1 || sidx == -1 || idx > sidx {
		t.Errorf("expected # Persistence before # Style (persistence=%d style=%d)", idx, sidx)
	}
	if strings.Contains(prompt, "Be concise in your responses") {
		t.Error("expected the old 'Be concise' guideline to be removed")
	}
	// Git defers to the user's instructions and keeps the ask-first default;
	// out-of-scope ideas are proposed, not done (decision of 19/11).
	for _, want := range []string{
		"Commit, push and integrate as the user's instructions say",
		"where they say nothing, only when asked",
		"Amend or rewrite history only when asked or when your instructions allow it",
		"Mention anything worth doing outside the request in one line of your final answer, without doing it",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("expected prompt to contain %q", want)
		}
	}
	for _, stale := range []string{"do that, or amend or rewrite history", "Propose anything worth doing outside the request at the end"} {
		if strings.Contains(prompt, stale) {
			t.Errorf("expected prompt to no longer contain %q", stale)
		}
	}
}

func TestBuildSystemPrompt_Sections_ReadOnlyToolSet(t *testing.T) {
	tools := []core.ToolSpec{
		{Name: "read", Description: "Read files"},
		{Name: "grep", Description: "Search files"},
	}
	prompt := BuildSystemPrompt(SystemPromptOptions{Tools: tools, CWD: "/test"})

	if !strings.Contains(prompt, "# Style") {
		t.Error("expected Style section always")
	}
	if strings.Contains(prompt, "# Conventions") {
		t.Error("expected no Conventions section without edit/write tools")
	}
	if strings.Contains(prompt, "# Git") {
		t.Error("expected no Git section without bash")
	}
}

func TestBuildSystemPrompt_SectionsBeforeProjectContext(t *testing.T) {
	tools := []core.ToolSpec{
		{Name: "bash", Description: "Execute commands"},
		{Name: "edit", Description: "Edit files"},
	}
	prompt := BuildSystemPrompt(SystemPromptOptions{Tools: tools, CWD: "/test", AgentsMD: "# Project: test"})

	projectIdx := strings.Index(prompt, "# Project Context")
	if projectIdx < 0 {
		t.Fatal("expected Project Context section")
	}
	for _, sec := range []string{"# Style", "# Conventions", "# Git"} {
		if idx := strings.Index(prompt, sec); idx < 0 || idx >= projectIdx {
			t.Errorf("expected %q to appear before Project Context", sec)
		}
	}
}

func TestBuildSystemPrompt_MemoryGuideline(t *testing.T) {
	tools := []core.ToolSpec{
		{Name: "memory", Description: "Memory tool"},
	}
	prompt := BuildSystemPrompt(SystemPromptOptions{Tools: tools, CWD: "/test"})
	if !strings.Contains(prompt, "Memory is a last resort") {
		t.Error("expected memory eligibility guideline when memory tool is available")
	}
	// Task tracking guidance must stay generic: the tracker location is a user
	// convention, not something the product names.
	if strings.Contains(prompt, "tmp/") {
		t.Error("prompt must not prescribe a concrete journal directory")
	}
	if strings.Contains(prompt, "matching skill exists") || strings.Contains(prompt, "Keep your checklist in tasks; list before creating duplicates; use ask for something you need from the owner, then continue work; claim only from your project's backlog") {
		t.Error("prompt must not recommend unavailable tools")
	}
	if !strings.Contains(prompt, "Use a tracker chosen by the user") {
		t.Error("prompt should provide a task-state fallback when tasks is unavailable")
	}
}
