package agentcontext

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/git"
)

// asyncQuestionsSection is the standing reminder for a session whose questions
// do not block. The full five-condition rule lives in ask_user's description so
// it is not duplicated in the prefix while remaining self-contained for clients
// that expose ask_user via MCP without this system prompt.
const asyncQuestionsSection = `# Open questions

ask_user does not wait: it returns an acknowledgement at once, and the answer arrives later as a <question_answer> message that wakes you if you are idle. Follow the five conditions in ask_user's description while a question is open; if no allowed work is left, end your turn. An open question never authorizes starting anything important.

`

// SystemPromptOptions configures system prompt generation.
type SystemPromptOptions struct {
	AgentsMD    string          // AGENTS.md content (concatenated from all levels)
	Tools       []core.ToolSpec // registered tools
	CWD         string          // working directory shown to the agent
	HasVerify   bool            // .moa/verify.json was loaded
	MemoryIndex string          // pre-formatted memory index (one line per fact)
	SkillsIndex string          // pre-formatted skills index
	// OwnerRole is the project owner's own role prompt, set only for an owner's
	// conversation. OwnerBook is the owner's book index, injected into every
	// session of a codebase that has one.
	OwnerRole string
	OwnerBook string
	// AsyncQuestions marks a session whose ask_user does not wait for the
	// answer: the prompt then carries the rule for what to do while one is
	// open. Set only on a session's own prompt, never inherited by subagents,
	// which have no ask_user.
	AsyncQuestions bool
	// Now, if non-zero, is the clock used for the date line. Zero means time.Now.
	// Callers that rebuild the prompt (MCP tool-set changes) should pin this so
	// a later rebuild does not restamp the date and miss the GPT-5.6 cache.
	Now time.Time
	// Git, if non-nil, is the git section as-is (empty means omit it). Nil
	// means look up git.Context(CWD) live.
	Git *string
}

// BuildSystemPrompt constructs the system prompt from components.
func BuildSystemPrompt(opts SystemPromptOptions) string {
	var sb strings.Builder

	// Identity and role
	sb.WriteString("You are Moa, an expert coding agent.\n\n")

	// No tool inventory here: every request already carries the full schemas,
	// so a list of names and descriptions would only repeat them.

	// Build adaptive guidelines based on which tools are available
	toolSet := make(map[string]bool, len(opts.Tools))
	for _, t := range opts.Tools {
		toolSet[t.Name] = true
	}

	sb.WriteString("Guidelines:\n")

	// File exploration
	if toolSet["bash"] && (toolSet["grep"] || toolSet["find"] || toolSet["ls"]) {
		sb.WriteString("- Prefer grep/find/ls over bash for file exploration (faster, respects .gitignore)\n")
	} else if toolSet["bash"] {
		sb.WriteString("- Use bash for file operations (ls, rg, find)\n")
	}

	// Read before edit
	if toolSet["read"] && toolSet["edit"] {
		sb.WriteString("- Use read before editing; never cat or sed\n")
	}

	// Edit
	if toolSet["edit"] {
		sb.WriteString("- Use edit for targeted changes (supports fuzzy whitespace matching)\n")
	}

	// MultiEdit
	if toolSet["multiedit"] {
		sb.WriteString("- Prefer multiedit over multiple edit calls on the same file\n")
	}

	// ApplyPatch
	if toolSet["apply_patch"] {
		sb.WriteString("- Prefer apply_patch over multiple edit/write calls across files\n")
	}

	// Write
	if toolSet["write"] {
		sb.WriteString("- Use write only for new files or full rewrites\n")
	}

	// Output behavior
	if toolSet["edit"] || toolSet["write"] {
		sb.WriteString("- Summarize actions in plain text — do not use cat/bash to echo changes\n")
	}

	// Verify
	if opts.HasVerify && toolSet["verify"] {
		sb.WriteString("- After coding tasks, call the verify tool before reporting done\n")
	}

	// Subagent guidance
	if toolSet["subagent"] {
		sb.WriteString(`- Use subagents for separate-context tasks: multi-file sweeps, codebase exploration, or parallel independent work (async=true).
- For async subagent/bash jobs you need before continuing, block with subagent_wait / bash_wait — never poll *_status in a loop. Async completions also notify you automatically.
`)
	}

	// Memory
	if toolSet["memory"] {
		sb.WriteString(`- Memory is a last resort for one small, non-secret cross-session fact that is costly or hard to reconstruct with no discoverable canonical source (AGENTS.md, skills, code, tests, config, docs, scripts, issues, versioned artifacts): reference that source instead of copying it. A pointer to an external canonical source can be appropriate. Declaring durable or invalidate_when is required but does not make an ineligible fact eligible. Keep index hooks short.
- Never store rules, preferences, conventions, prohibitions or procedures in memory (standing instructions belong in AGENTS.md: propose the change to the user, never write it yourself; procedures belong in scripts/tools), nor credentials, tokens, keys, private signed URLs or other secrets (use protected config, env vars or a secret manager).
`)
		if toolSet["load_skill"] {
			sb.WriteString("- When a matching skill exists for a reusable workflow, load it instead of recreating the procedure.\n")
		}
		if toolSet["tasks"] {
			sb.WriteString("- Backlog, task state and handoffs are not memory. Keep your checklist in tasks; list before creating duplicates; use ask for something you need from the owner, then continue work; claim only from your project's backlog.\n")
		} else {
			sb.WriteString("- Backlog, task state and handoffs are not memory. Use a tracker chosen by the user.\n")
		}
		sb.WriteString("- Update existing facts instead of duplicating; delete facts that become wrong, expired, or superseded by a confirmed canonical source.\n")
	}
	if toolSet["checkpoint"] {
		sb.WriteString("- Use the checkpoint tool as a session-local ephemeral slot for active, non-reconstructible progress when preparing to compact (not durable memory).\n")
	}

	// Always include these
	sb.WriteString("- Show file paths clearly when working with files\n\n")

	// Persistence (always) — sits before Style so "keep going" is read before
	// "be brief". Framed as principle, not examples: the model must persevere
	// *within the requested scope*, and must not expand scope or invent work.
	sb.WriteString(`# Persistence

Carry tasks through to completion in the same turn. Do not end your turn to announce or promise work — do it now with available tools. Stop early only on a genuine blocker or a decision/info only the user can provide, stating clearly what you need.

Stay within the requested scope: do not change unrequested code or invent work. Mention anything worth doing outside the request in one line of your final answer, without doing it.

`)

	if opts.AsyncQuestions && toolSet["ask_user"] {
		sb.WriteString(asyncQuestionsSection)
	}

	// Style (always)
	sb.WriteString(`# Style

Answer concisely and directly — no preamble or unnecessary closing summary. Give fuller explanations when asked or when a change needs justification. Brevity applies to prose, never to task completion.

History may contain "(interrupted by user)" or "(interrupted: moa restarted)" assistant markers inserted on cancellation or restart; treat them as interruption markers, not your own speech, and never emit them.

`)

	// Conventions (only when the agent can edit/write files)
	if toolSet["edit"] || toolSet["write"] || toolSet["multiedit"] || toolSet["apply_patch"] {
		sb.WriteString(`# Conventions

Match surrounding code style, naming and idioms. Verify a library is already in use (imports, go.mod, package.json) before relying on it. Omit comments that restate code. Keep changes surgical — never "improve" unrelated adjacent code.

`)
	}

	// Git (only when the agent has bash)
	if toolSet["bash"] {
		sb.WriteString(`# Git

Commit, push and integrate as the user's instructions say; where they say nothing, only when asked. Amend or rewrite history only when asked or when your instructions allow it. Before committing, review git status/diff, stage only relevant changes, and write a concise message focused on why.

`)
	}

	// AGENTS.md content
	if opts.AgentsMD != "" {
		sb.WriteString("# Project Context\n\n")
		sb.WriteString(opts.AgentsMD)
		sb.WriteString("\n\n")
	}

	// Memory index (cross-session). Full facts are read on demand; frame the
	// index by whether this agent actually has the memory tool.
	if opts.MemoryIndex != "" {
		sb.WriteString("## Memory\n\n")
		if toolSet["memory"] {
			sb.WriteString("Cross-session fact index (read full text with memory read when relevant):\n\n")
		} else {
			sb.WriteString("Cross-session facts (for context):\n\n")
		}
		sb.WriteString(opts.MemoryIndex)
		sb.WriteString("\n\n")
	}

	// Skills index (if provided)
	if opts.SkillsIndex != "" {
		sb.WriteString(opts.SkillsIndex)
		sb.WriteString("\n\n")
	}

	// Project owner. The role comes first: it says what this agent is, and the
	// book that follows is the material it works from.
	if opts.OwnerRole != "" {
		sb.WriteString(opts.OwnerRole)
		sb.WriteString("\n\n")
	}
	if opts.OwnerBook != "" {
		sb.WriteString(opts.OwnerBook)
		sb.WriteString("\n")
	}

	// Current date and working directory. Date only — a clock here would
	// change every rebuild and, on GPT-5.6, miss the entire implicit cache.
	cwd := opts.CWD
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	fmt.Fprintf(&sb, "Current date: %s\n", now.Format("Monday, January 2, 2006"))
	fmt.Fprintf(&sb, "Current working directory: %s\n", cwd)

	gitCtx := ""
	if opts.Git != nil {
		gitCtx = *opts.Git
	} else {
		gitCtx = git.Context(cwd)
	}
	if gitCtx != "" {
		sb.WriteString("\n## Git\n\n")
		sb.WriteString(gitCtx)
		sb.WriteString("\n")
	}

	return sb.String()
}
