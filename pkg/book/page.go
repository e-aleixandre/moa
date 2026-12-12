package book

import (
	"fmt"
	"strings"
)

// ReadPage applies the book tool's paging arguments to an already guarded
// file, so the session and remote MCP tools use the same source coordinates.
func ReadPage(rel, text string, params map[string]any) (string, error) {
	offset := toInt(params["offset"])
	isOutline := params["action"] == "outline"
	if isOutline {
		text = outline(text)
	} else if params["start_line"] != nil || params["end_line"] != nil {
		if offset != 0 {
			return "", fmt.Errorf("offset cannot be combined with start_line or end_line")
		}
		return readLines(text, params)
	}
	if offset < 0 || offset > len(text) {
		return "", fmt.Errorf("offset %d is outside %s (%d bytes)", offset, rel, len(text))
	}
	// An offset inside a multi-byte rune moves on to the next boundary rather
	// than starting a page with a broken character.
	for offset < len(text) && text[offset]&0xC0 == 0x80 {
		offset++
	}
	if isOutline {
		return boundedPage(text, offset, len(text)), nil
	}
	rest := text[offset:]
	if len(rest) > maxFileBytes {
		page := truncateUTF8(rest, maxFileBytes)
		return page + fmt.Sprintf("\n\n[truncated at %dKB; %s continues at offset %d]",
			maxFileBytes/1024, rel, offset+len(page)), nil
	}
	return rest, nil
}

func readLines(text string, params map[string]any) (string, error) {
	start, end := 1, 0 // zero means EOF only when end_line was omitted
	if v := params["start_line"]; v != nil {
		start = toInt(v)
		if start < 1 || (v != start && v != float64(start)) {
			return "", fmt.Errorf("start_line must be an integer >= 1")
		}
	}
	if v := params["end_line"]; v != nil {
		end = toInt(v)
		if end < start || (v != end && v != float64(end)) {
			return "", fmt.Errorf("end_line must be an integer >= start_line (%d)", start)
		}
	}
	// Lines includes the original terminators, without a phantom line at EOF.
	var n, lo, hi int
	for line := range strings.Lines(text) {
		n++
		hi += len(line)
		if n < start {
			lo = hi
		}
		if n == end {
			break
		}
	}
	if n < start {
		return "", fmt.Errorf("start_line %d is outside the file (%d lines)", start, n)
	}
	return boundedPage(text, lo, hi), nil
}

// Keep complete lines (including outline entries) whenever one fits. The
// continuation is relative to the file for reads, the index for outlines.
func boundedPage(text string, lo, hi int) string {
	selected := text[lo:hi]
	if len(selected) <= maxFileBytes {
		return selected
	}
	const notice = "\n\n[truncated; continues at offset %d]"
	page := truncateUTF8(selected, maxFileBytes-len(fmt.Sprintf(notice, hi)))
	if i := strings.LastIndexByte(page, '\n'); i >= 0 {
		page = page[:i+1]
	}
	return page + fmt.Sprintf(notice, lo+len(page))
}
