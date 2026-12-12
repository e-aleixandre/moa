package book

import (
	"fmt"
	"strings"
)

// A closing fence must use the opening character, be at least as long,
// and have no info string. Keep the whole marker to check both at once.
type fence string

// heading consumes one source line, returning level zero for non-headings.
func (f *fence) heading(line string) (int, string) {
	line = strings.TrimRight(line, " \t\r\n")
	s := strings.TrimLeft(line, " ")
	if len(line)-len(s) > 3 || s == "" {
		return 0, ""
	}
	if *f != "" {
		if strings.HasPrefix(s, string(*f)) && strings.Trim(s, s[:1]) == "" {
			*f = ""
		}
		return 0, ""
	}
	if s[0] == '`' || s[0] == '~' {
		rest := strings.TrimLeft(s, s[:1])
		n := len(s) - len(rest)
		if n >= 3 && (s[0] == '~' || !strings.Contains(rest, "`")) {
			*f = fence(s[:n])
		}
		return 0, ""
	}
	title := strings.TrimLeft(s, "#")
	level := len(s) - len(title)
	if level == 0 || level > 6 || (title != "" && title[0] != ' ' && title[0] != '\t') {
		return 0, ""
	}
	// Closing hashes are optional and must be separated by whitespace.
	if trimmed := strings.TrimRight(title, "#"); strings.HasSuffix(trimmed, " ") || strings.HasSuffix(trimmed, "\t") {
		title = trimmed
	}
	return level, strings.TrimSpace(title)
}

// Outline returns inclusive section ranges in source order. A parent stays
// open across all its children; at most six sections can be open at once.
func Outline(text string) string {
	type section struct {
		level, start, end int
		title             string
	}
	var sections []section
	var open []int
	var f fence
	lines := 0
	for line := range strings.Lines(text) {
		lines++
		level, title := f.heading(line)
		if level == 0 {
			continue
		}
		for len(open) > 0 {
			prev := &sections[open[len(open)-1]]
			if prev.level < level {
				break
			}
			prev.end = lines - 1
			open = open[:len(open)-1]
		}
		open = append(open, len(sections))
		sections = append(sections, section{level: level, start: lines, title: title})
	}
	for _, i := range open {
		sections[i].end = lines
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%d lines, %d bytes\n", lines, len(text))
	if len(sections) == 0 {
		out.WriteString("No headings.\n")
	}
	for _, h := range sections {
		fmt.Fprintf(&out, "L%d-L%d %s %s\n", h.start, h.end, strings.Repeat("#", h.level), h.title)
		if out.Len() > maxFileBytes {
			const notice = "\n[outline truncated]"
			return truncateUTF8(out.String(), maxFileBytes-len(notice)) + notice
		}
	}
	return out.String()
}
