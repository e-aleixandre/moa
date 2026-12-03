package recall

import (
	"regexp"
	"strings"
	"unicode"
)

// redactorVersion identifies the rules below. A shard written under another
// version is deleted and rebuilt whole, never patched row by row: rows deleted
// in place leave their old text in free pages of the file.
const redactorVersion = 2

const redactedMark = "[REDACTED_SECRET]"

// secretRule is one credential shape. With group > 0 only that submatch is
// the secret (the value of "PASSWORD=value"), so the key stays searchable.
type secretRule struct {
	// hints are lowercase literals one of which every match contains; a text
	// without any skips the expression, which is most of the cost.
	hints []string
	re    *regexp.Regexp
	group int
	// accept, when set, vets a candidate value: it keeps prose such as
	// "token: expired" from being treated as a credential.
	accept func(string) bool
}

var secretRules = []secretRule{
	{hints: []string{"private key-----"}, re: regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)},
	{hints: []string{"sk-"}, re: regexp.MustCompile(`\bsk-(?:ant-|proj-|svcacct-|admin-)?[A-Za-z0-9_\-]{16,}`)},
	{hints: []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_"}, re: regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}`)},
	{hints: []string{"github_pat_"}, re: regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`)},
	{hints: []string{"glpat-"}, re: regexp.MustCompile(`\bglpat-[A-Za-z0-9_\-]{20,}`)},
	{hints: []string{"akia", "asia"}, re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{hints: []string{"xox"}, re: regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9\-]{10,}`)},
	{hints: []string{"hooks.slack.com"}, re: regexp.MustCompile(`https://hooks\.slack\.com/services/[A-Za-z0-9/_\-]+`)},
	{hints: []string{"_live_", "_test_"}, re: regexp.MustCompile(`\b(?:sk|rk)_(?:live|test)_[A-Za-z0-9]{16,}`)},
	{hints: []string{"aiza"}, re: regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{30,}`)},
	{hints: []string{"npm_"}, re: regexp.MustCompile(`\bnpm_[A-Za-z0-9]{30,}`)},
	{hints: []string{"ops_"}, re: regexp.MustCompile(`\bops_[A-Za-z0-9_\-]{20,}`)},
	{hints: []string{"eyj"}, re: regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{5,}\.eyJ[A-Za-z0-9_\-]{5,}\.[A-Za-z0-9_\-]{10,}`)},
	{hints: []string{"authorization"}, re: regexp.MustCompile(`(?i)authorization["']?\s*[:=]\s*["']?(?:bearer|basic|token|bot)?\s*([A-Za-z0-9._~+/=\-]{8,})`), group: 1},
	{hints: []string{"bearer"}, re: regexp.MustCompile(`(?i)bearer\s+([A-Za-z0-9._~+/=\-]{16,})`), group: 1},
	{hints: []string{"://"}, re: regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.\-]*://[^\s:/@]+:([^\s@/]+)@`), group: 1},
	{
		hints:  []string{"pass", "secret", "token", "key", "credential"},
		re:     regexp.MustCompile(`(?i)(?:password|passwd|passphrase|secret|token|api[_-]?key|apikey|access[_-]?key|private[_-]?key|credential)[A-Za-z0-9_.\-]*\\?["']?\s*[:=]\s*\\?["']?([^\s"'` + "`" + `,;\\]+)`),
		group:  1,
		accept: credentialLike,
	},
}

// credentialLike tells a credential value from a word of prose: long enough,
// and either long or mixing letters with digits or symbols.
func credentialLike(v string) bool {
	if len(v) < 8 {
		return false
	}
	if len(v) >= 20 {
		return true
	}
	var letter, other bool
	for _, r := range v {
		if unicode.IsLetter(r) {
			letter = true
		} else {
			other = true
		}
	}
	return letter && other
}

// redactValue returns a decoded JSON value with every string redacted, so a
// value serialized afterwards cannot hide a secret behind escaped quotes.
func redactValue(v any) any {
	switch x := v.(type) {
	case string:
		return RedactArchiveText(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = redactValue(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = redactValue(e)
		}
		return out
	}
	return v
}

// RedactArchiveText replaces every credential shape recall knows with
// [REDACTED_SECRET]. It runs on everything before it is indexed and again on
// everything recall returns. The transcripts themselves are never changed.
func RedactArchiveText(s string) string {
	if s == "" {
		return s
	}
	lower := strings.ToLower(s)
	for _, rule := range secretRules {
		if !hinted(lower, rule.hints) {
			continue
		}
		if out := redactRule(s, rule); out != s {
			s = out
			lower = strings.ToLower(s)
		}
	}
	return s
}

func redactRule(s string, rule secretRule) string {
	matches := rule.re.FindAllStringSubmatchIndex(s, -1)
	if matches == nil {
		return s
	}
	var sb strings.Builder
	last := 0
	for _, m := range matches {
		start, end := m[0], m[1]
		if rule.group > 0 {
			start, end = m[2*rule.group], m[2*rule.group+1]
			if start < 0 {
				continue
			}
		}
		if rule.accept != nil && !rule.accept(s[start:end]) {
			continue
		}
		if s[start:end] == redactedMark || start < last {
			continue
		}
		sb.WriteString(s[last:start])
		sb.WriteString(redactedMark)
		last = end
	}
	if last == 0 {
		return s
	}
	sb.WriteString(s[last:])
	return sb.String()
}

func hinted(lower string, hints []string) bool {
	for _, h := range hints {
		if strings.Contains(lower, h) {
			return true
		}
	}
	return false
}
