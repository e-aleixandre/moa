package permission

import (
	"path"
	"regexp"
	"strings"
)

// dangerousPatterns matches shell commands that download and immediately
// execute remote code — the classic `curl … | sh` shape an injected prompt
// can smuggle into a tool call. This is a heuristic mitigation against prompt
// injection, NOT a sandbox: it only forces an explicit user confirmation, and
// a false positive costs one extra prompt while a false negative would let
// downloaded code run unattended. Patterns are deliberately broad on that
// tradeoff.
var dangerousPatterns = []*regexp.Regexp{
	// (a) curl/wget output piped into a shell interpreter, allowing a
	//     sudo/env/command wrapper between the pipe and the shell, a wrapper or
	//     interpreter named by path (/usr/bin/env, /bin/sh), and newlines
	//     before the pipe.
	regexp.MustCompile(`(?:curl|wget)\b[\s\S]*\|\s*(?:(?:\S*/)?(?:sudo|env|command)\s+[^|]*?)?(?:\S*/)?(?:bash|dash|zsh|ash|sh)\b`),
	// (b) process substitution of a download fed to a shell: bash <(curl …).
	regexp.MustCompile(`(?:bash|dash|zsh|ash|sh)\b[^<]*<\(\s*(?:curl|wget)\b`),
	// (c) command substitution of a download passed to sh -c / bash -c.
	regexp.MustCompile(`(?:bash|dash|zsh|ash|sh)\b[^;&|]*?-c\b[^;&|]*(?:\$\(|` + "`" + `)\s*(?:curl|wget)\b`),
}

// moaRestartPatterns matches commands that stop or restart the moa service.
// moa serves the sessions of whoever runs it, so a restart cuts every
// conversation in flight; that is a call only a person present can make, in
// yolo and auto modes as well. Same heuristic caveat as dangerousPatterns.
// moa-update itself is matched by runsMoaUpdate.
var moaRestartPatterns = []*regexp.Regexp{
	// (a) systemctl stopping, restarting or disabling the moa unit (moa,
	//     moa.service, moa@x), system or --user. Other units whose name
	//     starts with moa (moa-companion) do not match.
	regexp.MustCompile(`\bsystemctl\b[^;&|\n]*\b(?:restart|stop|reload|kill|try-restart|reload-or-restart|try-reload-or-restart|disable|mask)\b[^;&|\n]*?(?:\s|['"])moa(?:@[\w.-]*)?(?:\.service)?(?:$|[\s;&|'"])`),
	// (b) the SysV wrapper: service moa restart.
	regexp.MustCompile(`\bservice\s+moa\s+(?:restart|stop|reload|force-reload)\b`),
}

// moaUpdateWord is moa-update as a word of its own (also by path or quoted),
// not part of another name such as .moa-update.lock or moa-update-notes.
// Include punctuation in aliases and sed programs, and attached Git options
// such as -O<command> and -S<string>, even in short-option clusters.
// A trailing colon or slash usually marks a title prefix or a directory.
var moaUpdateWord = regexp.MustCompile(`(?:^|[^\w.-]|-[a-zA-Z]*[OS])moa-update(?:$|[^\w.:/-])`)

// In sed or Perl substitutions either character can delimit executable text.
// Check the whole input: the program can arrive via stdin or span segments.
var substitutionTool = regexp.MustCompile(`\b(?:g?sed|perl)\b`)
var moaUpdateDelimited = regexp.MustCompile(`moa-update[:/]`)

// moaUpdateSubstitution matches a command substitution naming moa-update. Its
// output may become a command ("$(which moa-update)"), so even a reader inside
// one needs a tap.
var moaUpdateSubstitution = regexp.MustCompile("(?:\\$\\(|`)[^)`]*moa-update")

// shellSegmentSep splits a command line into simple commands: lists, pipes,
// subshells, groups and command substitutions.
var shellSegmentSep = regexp.MustCompile("[;&|\n(){}`]|\\$\\(")

// readOnlyCommands only read or locate what they are given, so naming
// moa-update to them does not run it.
var readOnlyCommands = map[string]bool{
	"grep": true, "egrep": true, "fgrep": true, "rg": true, "cat": true,
	"less": true, "more": true, "head": true, "tail": true, "which": true,
	"type": true, "whereis": true, "ls": true, "stat": true, "file": true,
	"wc": true, "readlink": true, "realpath": true, "sha256sum": true,
}

// runsMoaUpdate reports whether any simple command in cmd may run moa-update.
// It is inverted on purpose: rather than listing every way to launch a
// program (timeout, nice, setsid, xargs, systemd-run, VAR=x, if … then …),
// any command that names moa-update counts unless it is a known reader
// (grep, cat, which, command -v, bash -n …). A false positive costs a prompt.
func runsMoaUpdate(cmd string) bool {
	if moaUpdateSubstitution.MatchString(cmd) {
		return true
	}
	if moaUpdateDelimited.MatchString(cmd) && substitutionTool.MatchString(cmd) {
		return true
	}
	for _, seg := range shellSegmentSep.Split(cmd, -1) {
		if !moaUpdateWord.MatchString(seg) {
			continue
		}
		if !onlyReads(strings.Fields(seg)) {
			return true
		}
	}
	return false
}

// shellPrefixWords may precede the command name of a simple command.
var shellPrefixWords = map[string]bool{
	"!": true, "if": true, "then": true, "do": true, "else": true,
	"elif": true, "while": true, "until": true,
}

// assignment matches a leading VAR=value word.
var assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// onlyReads reports whether the simple command made of words only reads.
func onlyReads(words []string) bool {
	i := 0
	for i < len(words) && (shellPrefixWords[words[i]] || assignment.MatchString(words[i])) {
		i++
	}
	if i == len(words) {
		// Only assignments: X=moa-update stores a string, it runs nothing.
		return true
	}
	name := path.Base(words[i])
	if readOnlyCommands[name] {
		return true
	}
	if i+1 < len(words) {
		switch name {
		case "command":
			return words[i+1] == "-v" || words[i+1] == "-V"
		case "bash", "sh", "zsh", "dash":
			return words[i+1] == "-n"
		}
	}
	return false
}

// Match the entire input, never a segment from shellSegmentSep: a reader's
// output could feed a shell, or the apparent command could be quoted inside
// another one. Only simple operands (no leading dash, substitutions, escapes
// or quote concatenation) and explicit options qualify. In particular Git can
// launch helpers, and sed can execute or write even with -n.
const (
	bareArg         = `(?:~/)?[a-zA-Z0-9_./:][a-zA-Z0-9_./:~@+-]*`
	quotedArg       = `[a-zA-Z0-9_./:~][a-zA-Z0-9_./:~@+ |*-]*`
	literalArg      = `(?:` + bareArg + `|'` + quotedArg + `'|"` + quotedArg + `")`
	gitPrefix       = `^git[ \t]+(?:--no-pager[ \t]+)?(?:-C[ \t]+` + literalArg + `[ \t]+)?`
	gitHistoryFlags = `--oneline|--all|--stat|--name-only|--no-patch|-p|-n|-[0-9]+|--`

	linePrint   = `(?:[0-9]+(?:,[0-9]+)?)?p`
	quotedPrint = `(?:` + linePrint + `|/[a-zA-Z0-9_.: +*-]+/p)`
	sedPrint    = `(?:` + linePrint + `|'` + quotedPrint + `'|"` + quotedPrint + `")`
)

var literalMoaReads = []*regexp.Regexp{
	regexp.MustCompile(gitPrefix + `grep(?:[ \t]+(?:-[inEFwIl]+|-e|--|` + literalArg + `))+$`),
	regexp.MustCompile(gitPrefix + `show(?:[ \t]+(?:` + gitHistoryFlags + `|` + literalArg + `))+$`),
	regexp.MustCompile(gitPrefix + `log(?:[ \t]+(?:` + gitHistoryFlags + `|(?:-S[ \t]*)?` + literalArg + `))+$`),
	regexp.MustCompile(`^sed[ \t]+-n[ \t]+` + sedPrint + `(?:[ \t]+` + literalArg + `)*$`),
}

// IsDangerousCommand reports whether cmd downloads and executes remote code
// or redeploys or restarts the moa service. See dangerousPatterns,
// moaRestartPatterns and runsMoaUpdate for the exact shapes and the
// heuristic-not-sandbox caveat.
func IsDangerousCommand(cmd string) bool {
	for _, re := range dangerousPatterns {
		if re.MatchString(cmd) {
			return true
		}
	}
	trimmed := strings.Trim(cmd, " \t\n")
	for _, re := range literalMoaReads {
		if re.MatchString(trimmed) {
			return false
		}
	}
	for _, re := range moaRestartPatterns {
		if re.MatchString(cmd) {
			return true
		}
	}
	return runsMoaUpdate(cmd)
}

// isShellTool reports whether name is a shell tool whose primary argument is
// model-controlled command text (the prompt-injection vector). Only "bash"
// qualifies: script tools run config-defined commands, so their model-supplied
// input is arguments, not the command itself.
func isShellTool(name string) bool {
	return strings.EqualFold(name, "bash")
}
