package serve

import (
	"fmt"
	"sync"
)

// voiceTurns mirrors the owner's turn signals for the goroutines that deliver
// answers late. The controller sees them as events (speech started and
// stopped, the user's turn ending, what the provider transcribed) and owns
// them; an answer that arrives while the owner has already spoken again must
// not be delivered as if the thread were where the question left it, so the
// delivering goroutine asks here, under its own lock, what happened since.
// There are no classifiers: only that the owner spoke, and their latest words.
type voiceTurns struct {
	mu       sync.Mutex
	started  int    // speech starts seen in the call
	speaking bool   // a speech start without its end yet
	last     string // the owner's latest transcribed words
}

// voiceNoteWordsChars bounds the owner's words quoted in a note.
const voiceNoteWordsChars = 300

func (t *voiceTurns) speechStarted() {
	t.mu.Lock()
	t.started++
	t.speaking = true
	t.mu.Unlock()
}

func (t *voiceTurns) speechEnded() {
	t.mu.Lock()
	t.speaking = false
	t.mu.Unlock()
}

// said records the owner's latest transcribed words, as the controller's
// record holds them.
func (t *voiceTurns) said(text string) {
	t.mu.Lock()
	t.last = text
	t.mu.Unlock()
}

// mark is the point an answer is later reconciled against.
func (t *voiceTurns) mark() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.started
}

// since is the note an answer carries when the owner spoke after mark: what
// they said last, and that the answer may no longer be what they are after.
// Empty when they did not speak again.
func (t *voiceTurns) since(mark int) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.started == mark {
		return ""
	}
	note := "[moa note, data: the owner spoke again after this was asked"
	if t.speaking {
		note += " and is speaking now"
	}
	if t.last != "" {
		note += fmt.Sprintf("; their latest words were %q", voiceHead(t.last, voiceNoteWordsChars, ""))
	}
	return note + ". If the conversation moved on, give this only if it still matters to them, saying which question it answers.]"
}
