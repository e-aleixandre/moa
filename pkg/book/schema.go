package book

import (
	"path/filepath"
	"strings"
)

// The book has a shape, and the shape is what makes it findable. A sheet the
// owner can search but not recognize is a sheet nobody trusts, so the schema
// below is documented here (and in docs/owners.md) rather than living only in
// the owner's prompt:
//
//	PROJECT.md              the index every session of the project is given (8 KiB)
//	OWNER.md                the user's instructions for the owner; the owner never writes it
//	areas/README.md         the shape of an area and of a sheet
//	areas/<area>/README.md  the area's cover: what is inspected, what is missing
//	areas/<area>/<sheet>.md one feature: frontmatter + the six sections
//	work/<feature>.md       work in progress on a branch, until it is merged
//	decisions/<date>-<x>.md one decision, dated
//	people.md, glossary.md  who asks for what, and what the words mean here
//
// Everything outside .md, hidden files and .git is invisible to the tool: the
// book is prose, and a walk that returned a stray binary would spend the
// owner's context proving it is not one.

// ReservedFiles are book paths the owner's tool must never write. OWNER.md is
// the user's half of the contract — the instructions the owner is given — and an
// agent that can rewrite its own instructions has none.
var ReservedFiles = map[string]bool{
	"OWNER.md": true,
}

// OwnerFile is the user's instructions file, read into the owner's prompt.
const OwnerFile = "OWNER.md"

// Template is the initial book: one file per part of the schema, each
// explaining in two lines what belongs in it. It is a shape to fill, not
// content invented on the project's behalf — an owner that inherits invented
// facts cannot tell them from verified ones.
//
// There is deliberately no example area: a seeded areas/example/ is a sheet
// about nothing that the owner has to recognise as fake on every listing and
// every search. The shape of an area and of a sheet is explained inside
// areas/README.md instead.
//
// Paths are book-relative and slash-separated.
func Template() map[string]string {
	return map[string]string{
		"PROJECT.md":          projectTemplate,
		OwnerFile:             ownerTemplate,
		"areas/README.md":     areasTemplate,
		"work/README.md":      workTemplate,
		"decisions/README.md": decisionsTemplate,
		"people.md":           peopleTemplate,
		"glossary.md":         glossaryTemplate,
	}
}

const projectTemplate = `# Project

What this project is, in two or three lines. This file is the index: every
main session of this codebase starts with it (subagents do not), capped at
8 KiB, so it points at the book instead of holding it.

## Current state

What is being worked on right now.

## Decisions that bind

Decisions nobody reopens without the user, one line each, linking the file in
decisions/.

## Areas

One line per areas/<area>/: what it covers.

## Work in progress

One line per active work/<feature>.md: branch, what it does, what it waits for.
`

const ownerTemplate = `# The user's instructions for this project

Edit this file yourself. The owner cannot write it; it rereads it when its
session starts, reloads or compacts, not on every turn.
It governs how the owner works here — what it decides and what it asks, how
to brief sessions, what to escalate, tone, conventions — over its built-in role.
`

const areasTemplate = `# Areas

One directory per area of the project (a module, a product surface, a
subsystem). Each area has a README.md (its cover) and one sheet per feature.

The area is the path: there is no index file to keep in sync.

## The area's cover — areas/<area>/README.md

Frontmatter with ` + "`title`" + `, ` + "`inspected`" + ` (directories and files actually read),
` + "`gaps`" + ` (what is still undocumented here) and ` + "`coverage`" + `; then a few lines on
what the area is and how its sheets are organised. ` + "`inspected`" + ` and ` + "`gaps`" + ` are
what make "the book is complete" observable: coverage stays ` + "`partial`" + ` until the
gaps are empty or the user accepts them, then ` + "`reviewed`" + `.

## A sheet — areas/<area>/<sheet>.md

One sheet is one feature. Frontmatter with ` + "`title`" + `, ` + "`aliases`" + ` (what people
call it, including the other language), ` + "`verified_at`" + ` and ` + "`verified_commit`" + `.
Then six sections:

- **Producto** — why it exists, who asked for it, what was decided and why.
- **Uso** — how it is used in the interface, step by step, with screens or routes.
- **Implementación** — entities, tables, services, jobs, flows.
- **Ficheros clave** — one path per bullet.
- **Decisiones que atan** — one line each, linking decisions/.
- **Deuda** — what is known to be wrong or missing.

A feature is not understood until the three first views hold. ` + "`unknown`" + ` is a
valid value; a guess is not.
`

const workTemplate = `# Work in progress

One file per branch worth remembering: work/<feature>.md. Truth in areas/ is
the default branch, so what a branch changes lives here until it is merged —
for weeks if that is how long it takes.

Each file: frontmatter with title, branch and status (active | blocked |
merged), then Qué se hace / Decisiones tomadas / Qué falta / Al integrar.
"Al integrar" lists the sheets in areas/ this will change when it lands.
`

const decisionsTemplate = `# Decisions

One file per decision: decisions/<yyyy-mm-dd>-<slug>.md. What was decided, by
whom, why, and what it rules out. A decision is written when it is taken, not
summarised later.
`

const peopleTemplate = `# People

Who asks for what, how they ask for it, and what they care about. One section
per person.
`

const glossaryTemplate = `# Glossary

The words this project uses for its own things, and what they mean here. One
line each.
`

// frontmatter is the head of a sheet: the fields search ranks by and a reader
// recognises a sheet with. Unknown keys are kept out on purpose — a schema
// that absorbs anything stops being one.
type frontmatter struct {
	Title          string
	Aliases        []string
	Coverage       string
	Verified       string
	VerifiedCommit string
	KeyFiles       []string
}

// parseFrontmatter reads a leading "---" block. A file without one is not an
// error: books written before the schema existed still read, and fall back to
// their first H1 heading for ranking and listing.
func parseFrontmatter(text string) (frontmatter, string) {
	var fm frontmatter
	rest := text
	if !strings.HasPrefix(text, "---") {
		return fm, rest
	}
	after := text[3:]
	if i := strings.IndexByte(after, '\n'); i >= 0 {
		after = after[i+1:]
	} else {
		return fm, rest
	}
	end := strings.Index(after, "\n---")
	if end < 0 {
		return fm, rest
	}
	head := after[:end]
	body := after[end+4:]
	if i := strings.IndexByte(body, '\n'); i >= 0 {
		body = body[i+1:]
	} else {
		body = ""
	}
	var lastKey string
	for _, line := range strings.Split(head, "\n") {
		trimmed := strings.TrimSpace(line)
		// YAML list items ("- value") belong to the preceding key even if the
		// item text contains a colon.
		if strings.HasPrefix(trimmed, "- ") || trimmed == "-" {
			switch lastKey {
			case "aliases":
				fm.Aliases = append(fm.Aliases, splitAliases(trimmed)...)
			case "key_files":
				fm.KeyFiles = append(fm.KeyFiles, splitKeyFiles(trimmed)...)
			}
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			// A continuation line of the previous value (aliases or key_files wrapped).
			switch lastKey {
			case "aliases":
				fm.Aliases = append(fm.Aliases, splitAliases(line)...)
			case "key_files":
				fm.KeyFiles = append(fm.KeyFiles, splitKeyFiles(line)...)
			}
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		value = strings.TrimSpace(value)
		lastKey = key
		switch key {
		case "title":
			fm.Title = trimQuotes(value)
		case "aliases":
			fm.Aliases = splitAliases(value)
		case "coverage":
			fm.Coverage = trimQuotes(value)
		case "verified_at":
			fm.Verified = trimQuotes(value)
		case "verified_commit":
			fm.VerifiedCommit = trimQuotes(value)
		case "key_files":
			fm.KeyFiles = splitKeyFiles(value)
		}
	}
	return fm, body
}

func trimQuotes(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

func splitAliases(value string) []string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") {
		value = value[1 : len(value)-1]
	}
	var out []string
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(part), "-"))
		part = trimQuotes(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func splitKeyFiles(value string) []string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") {
		value = value[1 : len(value)-1]
	}
	var out []string
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(part), "-"))
		part = strings.Trim(trimQuotes(part), "`")
		if cleaned := cleanRepoPath(part); cleaned != "" {
			out = append(out, cleaned)
		}
	}
	return out
}

// resolveTitle returns the frontmatter title when present, falling back to the
// first Markdown H1 heading in the body so sheets without frontmatter still
// get title weight in search and titles in listings.
func resolveTitle(fm frontmatter, body string) string {
	if fm.Title != "" {
		return fm.Title
	}
	return firstH1(body)
}

// firstH1 extracts the text of the first ATX level-1 heading ("# Title") in
// body, skipping fenced code blocks so shell/python comments are never
// mistaken for headings.
func firstH1(body string) string {
	inFence := false
	fenceChar := byte(0)
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			ch := trimmed[0]
			if !inFence {
				inFence = true
				fenceChar = ch
			} else if ch == fenceChar {
				inFence = false
			}
			continue
		}
		if inFence {
			continue
		}
		if strings.HasPrefix(trimmed, "# ") || strings.HasPrefix(trimmed, "#\t") {
			title := strings.TrimSpace(trimmed[1:])
			// Strip optional closing ATX hashes ("# Title #").
			if i := strings.LastIndexByte(title, ' '); i >= 0 && strings.Trim(title[i+1:], "#") == "" {
				title = strings.TrimSpace(title[:i])
			}
			if title != "" {
				return title
			}
		}
	}
	return ""
}

// extractKeyFiles returns the repository-relative paths tracked by a sheet:
// frontmatter key_files first, falling back to bullet paths listed under a
// "Ficheros clave" or "Key files" section in the body.
func extractKeyFiles(fm frontmatter, body string) []string {
	if len(fm.KeyFiles) > 0 {
		return dedupeStrings(fm.KeyFiles)
	}
	var out []string
	inSection := false
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			heading := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			if isKeyFilesHeading(heading) {
				inSection = true
				continue
			}
			if inSection {
				break
			}
			continue
		}
		if !inSection {
			continue
		}
		if !strings.HasPrefix(trimmed, "- ") && !strings.HasPrefix(trimmed, "* ") {
			continue
		}
		item := strings.TrimSpace(trimmed[2:])
		if p := extractPathFromBullet(item); p != "" {
			out = append(out, p)
		}
	}
	return dedupeStrings(out)
}

func isKeyFilesHeading(heading string) bool {
	tokens := strings.Join(tokenize(heading), " ")
	return tokens == "ficheros clave" || tokens == "key files" || tokens == "archivos clave"
}

func extractPathFromBullet(item string) string {
	// Prefer backticked path (`pkg/book/search.go`).
	if start := strings.IndexByte(item, '`'); start >= 0 {
		if end := strings.IndexByte(item[start+1:], '`'); end > 0 {
			if p := cleanRepoPath(item[start+1 : start+1+end]); p != "" {
				return p
			}
		}
	}
	// Markdown link: [label](path)
	if lb := strings.Index(item, "]("); lb >= 0 {
		rest := item[lb+2:]
		if rb := strings.IndexByte(rest, ')'); rb > 0 {
			target := rest[:rb]
			if hash := strings.IndexByte(target, '#'); hash >= 0 {
				target = target[:hash]
			}
			if p := cleanRepoPath(target); p != "" {
				return p
			}
		}
	}
	// Bare leading token.
	fields := strings.Fields(item)
	if len(fields) == 0 {
		return ""
	}
	tok := strings.TrimRight(fields[0], ":;,.)")
	tok = strings.TrimLeft(tok, "(")
	return cleanRepoPath(tok)
}

// cleanRepoPath normalizes a repository-relative path and rejects anything
// that could be interpreted as a flag, URL, absolute path, or parent traversal.
func cleanRepoPath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "://") || strings.HasPrefix(raw, "file:") || strings.HasPrefix(raw, ":") {
		return ""
	}
	// Strip line-range suffix like pkg/book/book.go:10-20.
	if colon := strings.IndexByte(raw, ':'); colon > 0 {
		raw = raw[:colon]
	}
	raw = filepath.ToSlash(raw)
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "-") || strings.HasPrefix(raw, ":") {
		return ""
	}
	clean := filepath.ToSlash(filepath.Clean(raw))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "-") {
		return ""
	}
	// Require at least a path separator or file extension so plain prose words
	// in a bullet are not mistaken for paths.
	if !strings.ContainsAny(clean, "/.") {
		return ""
	}
	return clean
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
