package serve

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/e-aleixandre/moa/pkg/core"
)

// What the backend learned in an exchange that is about to be evicted from
// its bounded conversation, kept in the ledger with its source. The selection
// is mechanical (no model): a sentence is kept when it carries a figure or
// states a constraint or a correction, and only from two places that can be
// trusted to be the call's own: what the owner said, and what the backend
// concluded after its reads.
const (
	voiceFactChars       = 240  // one retained sentence
	voiceFactsPerSource  = 3    // sentences kept per source and evicted exchange
	voiceFactsLedgerSize = 3072 // bytes of retained facts the ledger holds
	voiceFactSources     = 4    // reads named as a fact's source
)

// voiceFactMarker finds the sentences worth keeping: a figure, or a word of
// constraint, rule or correction (English and Spanish, the languages of the
// calls).
var voiceFactMarker = regexp.MustCompile(`(?i)\d|\b(must|never|always|only|cannot|can't|not allowed|decided|decision|constraint|limit|correct|actually|instead|wrong|rule[sd]?|no debe|nunca|siempre|solo|sólo|solamente|no se puede|no hay|restricci|límite|en realidad|corrig|descart|prohib|obligatori|decidid|regla)`)

var voiceSentenceBreak = regexp.MustCompile(`(?:[.!?]+\s+|\n+)`)

// voiceRetainFacts picks, from the exchanges evicted, the sentences the call
// must not lose: the owner's constraints, figures and corrections, and the
// backend's findings, each tagged with where it came from. Order is that of
// the call; it has no duplicates within itself.
func voiceRetainFacts(evicted []core.Message) []string {
	var facts []string
	seen := map[string]bool{}
	add := func(source string, sentences []string) {
		kept := 0
		for _, s := range sentences {
			if kept == voiceFactsPerSource {
				break
			}
			s = strings.TrimSpace(s)
			if len([]rune(s)) < 12 || !voiceFactMarker.MatchString(s) {
				continue
			}
			fact := fmt.Sprintf("[%s] %s", source, voiceHead(s, voiceFactChars, ""))
			if !seen[fact] {
				seen[fact] = true
				facts = append(facts, fact)
				kept++
			}
		}
	}
	var reads []string
	var answer []string
	for _, msg := range evicted {
		switch msg.Role {
		case "user":
			for _, part := range msg.Content {
				if part.Type == "text" {
					add("owner, said in the call", voiceOwnerSentences(part.Text))
				}
			}
		case "assistant":
			for _, part := range msg.Content {
				switch part.Type {
				case "text":
					answer = append(answer, voiceSentenceBreak.Split(part.Text, -1)...)
				case "tool_call":
					if src := voiceReadSource(part); src != "" && len(reads) < voiceFactSources && !voiceContains(reads, src) {
						reads = append(reads, src)
					}
				}
			}
		}
	}
	source := "backend finding"
	if len(reads) > 0 {
		source += " after reading " + strings.Join(reads, ", ")
	}
	add(source, answer)
	return facts
}

// voiceOwnerSentences are the sentences of the owner's lines ("User: ...") in
// a handoff's transcript block.
func voiceOwnerSentences(input string) []string {
	var out []string
	for line := range strings.SplitSeq(input, "\n") {
		if said, ok := strings.CutPrefix(line, "User: "); ok {
			out = append(out, voiceSentenceBreak.Split(said, -1)...)
		}
	}
	return out
}

// voiceReadSource names what a backend tool call read.
func voiceReadSource(call core.Content) string {
	switch call.ToolName {
	case "book_read", "book_search", "read_session", "read_attachment", "ask_session", "recall", "list_sessions":
	default:
		return ""
	}
	for _, key := range []string{"path", "attachment_id", "message_id", "session_id", "query", "question"} {
		if v, _ := call.Arguments[key].(string); v != "" {
			return call.ToolName + " " + voiceHead(v, 60, "")
		}
	}
	return call.ToolName
}

func voiceContains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
