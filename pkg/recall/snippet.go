package recall

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// makeSnippet cuts about snippetBytes of body around the first occurrence of
// any term, matching the way the index does: case- and accent-insensitive.
// A match that is only in the scent (a path a call touched) shows the scent.
func makeSnippet(body, scent string, terms []string) string {
	folded := make([]string, 0, len(terms))
	for _, t := range terms {
		if f := fold(t); f != "" {
			folded = append(folded, f)
		}
	}
	for _, text := range []string{body, scent} {
		if text == "" {
			continue
		}
		if at := firstMatch(text, folded); at >= 0 {
			return cutAround(text, at)
		}
	}
	if body != "" {
		return cutAround(body, 0)
	}
	return cutAround(scent, 0)
}

func firstMatch(s string, terms []string) int {
	if len(terms) == 0 {
		return -1
	}
	f := fold(s)
	best := -1
	for _, t := range terms {
		if i := strings.Index(f, t); i >= 0 && (best < 0 || i < best) {
			best = i
		}
	}
	if best < 0 {
		return -1
	}
	return originalOffset(s, best)
}

func cutAround(s string, at int) string {
	start := runeStart(s, max(0, at-snippetBytes/4))
	end := runeStart(s, min(len(s), start+snippetBytes))
	out := collapse(s[start:end])
	if start > 0 {
		out = "…" + out
	}
	if end < len(s) {
		out += "…"
	}
	return out
}

// fold lowercases and drops accents rune by rune, so a folded offset maps
// back to the original (originalOffset).
func fold(s string) string { return string(foldInto(nil, s)) }

func foldInto(dst []byte, s string) []byte {
	for i := 0; i < len(s); {
		if c := s[i]; c < utf8.RuneSelf {
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
			dst = append(dst, c)
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if dec := norm.NFD.PropertiesString(s[i : i+size]).Decomposition(); dec != nil {
			for _, d := range string(dec) {
				dst = appendFolded(dst, d)
			}
		} else {
			dst = appendFolded(dst, r)
		}
		i += size
	}
	return dst
}

func appendFolded(dst []byte, r rune) []byte {
	if unicode.Is(unicode.Mn, r) {
		return dst
	}
	return utf8.AppendRune(dst, unicode.ToLower(r))
}

func originalOffset(s string, foldedAt int) int {
	var tmp [32]byte
	folded := 0
	for i := 0; i < len(s); {
		if s[i] < utf8.RuneSelf {
			if folded++; folded > foldedAt {
				return i
			}
			i++
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		folded += len(foldInto(tmp[:0], s[i:i+size]))
		if folded > foldedAt {
			return i
		}
		i += size
	}
	return len(s)
}
