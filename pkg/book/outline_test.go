package book

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestOutlineSections(t *testing.T) {
	dir := t.TempDir()
	text := "# Guía\nintro\n## One\n### Child\n" +
		"````sh\n# comment\n```\n# still code\n~~~~\n```` suffix\n## still code\n`````\n" +
		"## Two ##\n  ~~~go\n# not a heading\n  ~~~\n" +
		"   #### Four\n##### Five\n######\tSix\n####### seven\n    # indented\n#tag\n# End"
	writeSheet(t, dir, "sheet.md", text)
	res := run(t, NewTool(dir, false), map[string]any{"action": "outline", "path": "sheet.md"})
	want := fmt.Sprintf(`23 lines, %d bytes
L1-L22 # Guía
L3-L12 ## One
L4-L12 ### Child
L13-L22 ## Two
L17-L22 #### Four
L18-L22 ##### Five
L19-L22 ###### Six
L23-L23 # End
`, len(text))
	if got := resultText(res); res.IsError || got != want {
		t.Fatalf("outline:\n%s\nwant:\n%s", got, want)
	}
}

func TestOutlineNoHeadings(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"", "0 lines, 0 bytes"},
		{"plain\r\n\r\n", "2 lines, 9 bytes"},
		{"~~~~\n~~~\n# code\n", "3 lines, 16 bytes"},
	} {
		if got := outline(tc.text); got != tc.want+"\nNo headings.\n" {
			t.Errorf("outline(%q) = %q", tc.text, got)
		}
	}
}

func TestOutlinePathGuards(t *testing.T) {
	dir := newBook(t)
	writeSheet(t, dir, OwnerFile, "# Private\n")
	child, _ := ReadOnlyVariant(NewTool(dir, true))
	for _, path := range []string{"", "..", "../people.md", "decisions/../PROJECT.md", "./OWNER.md"} {
		if res := run(t, child, map[string]any{"action": "outline", "path": path}); !res.IsError {
			t.Errorf("outline accepted %q: %s", path, resultText(res))
		}
	}
}

func TestReadLineRange(t *testing.T) {
	dir := t.TempDir()
	const text = "uno\r\n\r\n雷\nfin"
	writeSheet(t, dir, "sheet.md", text)
	tool := NewTool(dir, false)
	for _, tc := range []struct {
		name      string
		args      map[string]any
		want, err string
	}{
		{"unchanged", map[string]any{}, text, ""},
		{"bytes", map[string]any{"offset": 8}, "\nfin", ""},
		{"omitted bounds", map[string]any{"start_line": nil, "end_line": nil, "offset": 7}, "雷\nfin", ""},
		{"both", map[string]any{"start_line": 2.0, "end_line": 3.0}, "\r\n雷\n", ""},
		{"start", map[string]any{"start_line": 3}, "雷\nfin", ""},
		{"end", map[string]any{"end_line": 1}, "uno\r\n", ""},
		{"past EOF", map[string]any{"offset": 0, "start_line": 4, "end_line": 100}, "fin", ""},
		{"zero", map[string]any{"start_line": 0}, "", "start_line"},
		{"negative", map[string]any{"start_line": -2}, "", "start_line"},
		{"fraction", map[string]any{"end_line": 2.5}, "", "end_line"},
		{"zero end", map[string]any{"end_line": 0}, "", "end_line"},
		{"reversed", map[string]any{"start_line": 3, "end_line": 2}, "", "end_line"},
		{"outside", map[string]any{"start_line": 5}, "", "4 lines"},
		{"offset start", map[string]any{"offset": 1, "start_line": 1}, "", "offset"},
		{"offset end", map[string]any{"offset": 1, "end_line": 2}, "", "offset"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.args["action"], tc.args["path"] = "read", "sheet.md"
			res := run(t, tool, tc.args)
			got := resultText(res)
			if tc.err != "" {
				if !res.IsError || !strings.Contains(got, tc.err) {
					t.Fatalf("got %q, want error mentioning %s", got, tc.err)
				}
			} else if res.IsError || got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBookSectionsBeyondFirstPage(t *testing.T) {
	dir := t.TempDir()
	text := "# Start\n" + strings.Repeat("雷", maxFileBytes/3+10) + "\n# Tail\n"
	writeSheet(t, dir, "big.md", text)
	tool := NewTool(dir, false)
	if got := resultText(run(t, tool, map[string]any{"action": "outline", "path": "big.md"})); !strings.Contains(got, "L3-L3 # Tail") {
		t.Fatalf("missing last heading: %s", got)
	}
	if got := resultText(run(t, tool, map[string]any{"action": "read", "path": "big.md", "start_line": 3})); got != "# Tail\n" {
		t.Fatalf("tail: %q", got)
	}
	if res := run(t, tool, map[string]any{"action": "read", "path": "big.md", "start_line": 4}); !res.IsError {
		t.Fatal("final newline counted as an extra line")
	}
	got := resultText(run(t, tool, map[string]any{"action": "read", "path": "big.md", "start_line": 2}))
	page, notice, ok := strings.Cut(got, "\n\n[truncated; continues at offset ")
	if !ok || len(got) > maxFileBytes || !utf8.ValidString(got) || notice != fmt.Sprintf("%d]", len("# Start\n")+len(page)) {
		t.Fatalf("invalid range page (%d bytes), continuation %q", len(got), notice)
	}
}

func TestOutlineContinuation(t *testing.T) {
	dir := t.TempDir()
	writeSheet(t, dir, "dense.md", strings.Repeat("# A\n", 7000))
	tool := NewTool(dir, false)
	offset, next := 0, 1
	for {
		res := run(t, tool, map[string]any{"action": "outline", "path": "dense.md", "offset": offset})
		got := resultText(res)
		if res.IsError || len(got) > maxFileBytes {
			t.Fatalf("bad page at offset %d (%d bytes)", offset, len(got))
		}
		page, notice, more := strings.Cut(got, "\n\n[truncated; continues at offset ")
		offset += len(page)
		if next == 1 {
			page = strings.TrimPrefix(page, "7000 lines, 28000 bytes\n")
		}
		for line := range strings.Lines(page) {
			if line != fmt.Sprintf("L%d-L%d # A\n", next, next) {
				t.Fatalf("entry %d: %q", next, line)
			}
			next++
		}
		if !more {
			break
		}
		if page == "" || notice != fmt.Sprintf("%d]", offset) {
			t.Fatalf("bad continuation at %d: %s", offset, notice)
		}
	}
	if next != 7001 {
		t.Fatalf("got %d headings", next-1)
	}
}
