package serve

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/e-aleixandre/moa/pkg/tasks"
)

// list gives the agent back all the user sees, so it can still talk about the
// question once its own call was compacted away; and neither it nor For you
// grows with a long conversation, whose end they say.
func TestCaseListIsWholeAndBounded(t *testing.T) {
	e, sess, qid := openCase(t, false)
	text := resultText(runAsk(t, sess, map[string]any{"action": "list"}))
	for _, want := range []string{"Which maps?", "The bill triples.", "Option: Move", "640 a month", "bill.csv", "480 a month", "Cheaper", "It renews", "Costs"} {
		if !strings.Contains(text, want) {
			t.Errorf("list lacks %q:\n%s", want, text)
		}
	}
	e.mgr.notices.mu.Lock() // deliveries are not what is tested
	defer e.mgr.notices.mu.Unlock()
	for i := range tasks.MaxQuestionUserMessages {
		if it := forYouQuestion(t, e); it.ThreadFull {
			t.Fatalf("full after %d messages", i)
		}
		if code := askAbout(t, e, sess.ID, qid, fmt.Sprint("c", i), fmt.Sprintf("n%d. %s", i, strings.Repeat("why? ", 1500))); code != http.StatusNoContent {
			t.Fatalf("message %d = %d", i, code)
		}
	}
	if code := askAbout(t, e, sess.ID, qid, "more", "one more"); code != http.StatusConflict {
		t.Fatalf("one past the limit = %d", code)
	}
	it := forYouQuestion(t, e)
	size := 0
	for _, m := range it.Thread {
		size += len(m.Text)
	}
	if !it.ThreadFull || it.ThreadOmitted == 0 || it.ThreadOmitted+len(it.Thread) != tasks.MaxQuestionUserMessages || size > maxThreadShownBytes ||
		!strings.HasPrefix(it.Thread[len(it.Thread)-1].Text, "n19.") {
		t.Fatalf("For you: full=%v omitted=%d shown=%d (%d bytes)", it.ThreadFull, it.ThreadOmitted, len(it.Thread), size)
	}
	text = resultText(runAsk(t, sess, map[string]any{"action": "list"}))
	if len(text) > maxListedQuestionBytes+maxThreadListedBytes || !strings.Contains(text, "earlier messages about it") || !strings.Contains(text, "n19.") {
		t.Fatalf("list is %d bytes", len(text))
	}
}
