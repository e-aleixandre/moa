package permission

import (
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

// moaRestartPatterns matches commands that redeploy or restart the moa
// service. moa serves the sessions of whoever runs it, so a restart cuts every
// conversation in flight; that is a call only a person present can make, in
// yolo and auto modes as well. Same heuristic caveat as dangerousPatterns.
var moaRestartPatterns = []*regexp.Regexp{
	// (a) moa-update run as a command, by path, or through a wrapper (sudo,
	//     env, nohup, bash -c "...", ssh host ...), but not merely mentioned
	//     as an argument (grep moa-update notes.md).
	regexp.MustCompile(`(?:^|[;&|(\x60\n]|\$\()\s*(?:(?:\S*/)?(?:sudo|env|command|exec|nohup|time|bash|sh|zsh|dash)(?:\s+-\S+(?:\s+[^-\s]\S*)?)*\s+(?:\w+=\S*\s+)*['"]?|ssh(?:\s+-\S+(?:\s+[^-\s]\S*)?)*\s+\S+\s+['"]?)*(?:\S*/)?moa-update(?:$|[\s;&|)'"\x60])`),
	// (b) systemctl stopping or restarting the moa unit (moa, moa.service,
	//     moa@x), system or --user. Other units whose name starts with moa
	//     (moa-companion) do not match.
	regexp.MustCompile(`\bsystemctl\b[^;&|\n]*\b(?:restart|stop|reload|kill|try-restart|reload-or-restart|try-reload-or-restart)\b[^;&|\n]*?(?:\s|['"])moa(?:@[\w.-]*)?(?:\.service)?(?:$|[\s;&|'"])`),
	// (c) the SysV wrapper: service moa restart.
	regexp.MustCompile(`\bservice\s+moa\s+(?:restart|stop|reload|force-reload)\b`),
}

// IsDangerousCommand reports whether cmd downloads and executes remote code
// or restarts the moa service. See dangerousPatterns and moaRestartPatterns
// for the exact shapes and the heuristic-not-sandbox caveat.
func IsDangerousCommand(cmd string) bool {
	for _, re := range dangerousPatterns {
		if re.MatchString(cmd) {
			return true
		}
	}
	for _, re := range moaRestartPatterns {
		if re.MatchString(cmd) {
			return true
		}
	}
	return false
}

// isShellTool reports whether name is a shell tool whose primary argument is
// model-controlled command text (the prompt-injection vector). Only "bash"
// qualifies: script tools run config-defined commands, so their model-supplied
// input is arguments, not the command itself.
func isShellTool(name string) bool {
	return strings.EqualFold(name, "bash")
}
