package serve

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/bus"
	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/permission"
	"github.com/e-aleixandre/moa/pkg/tasks"
)

var casePNG, _ = base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")

const casePage = "<h1>45 a month</h1>"

var caseMessageID = regexp.MustCompile(`<question_message id="(q_[0-9a-f]+)"`)

// caseArgs is a whole case over the two files writeCaseFiles leaves.
func caseArgs(tap bool) map[string]any {
	var args map[string]any
	_ = json.Unmarshal([]byte(`{"questions":[{"question":"Which maps?","context":"The bill triples.","options":["Move","Stay"],"case":{
		"facts":[{"text":"640 a month","source":"bill.csv"}],"consequences":["45 a month","480 a month"],
		"recommended":"Move","why":"Cheaper","if_no_answer":"It renews",
		"material":[{"kind":"images","title":"Screens","images":[{"path":"shot.png","caption":"New"}]},{"kind":"page","title":"Costs","path":"costs.html"}]}}]}`), &args)
	args["requires_tap"] = tap
	return args
}

func writeCaseFiles(t *testing.T, root string) {
	t.Helper()
	for name, data := range map[string][]byte{"shot.png": casePNG, "costs.html": []byte(casePage)} {
		if err := os.WriteFile(filepath.Join(root, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// caseScript asks with a case on F1-TRIGGER and replies in the thread to
// every message about it.
func caseScript(tap bool) func(core.Request) <-chan core.AssistantEvent {
	n := 0
	var mu sync.Mutex
	return func(req core.Request) <-chan core.AssistantEvent {
		if last := req.Messages[len(req.Messages)-1]; last.Role == "tool_result" {
			return f1Text("F1-DONE")
		}
		last := f1LastUser(req)
		mu.Lock()
		n++
		call := fmt.Sprintf("tc-%d", n)
		mu.Unlock()
		switch m := caseMessageID.FindStringSubmatch(last); {
		case strings.Contains(last, "<question_answer"):
			return f1Text("F1-GOT-ANSWER")
		case m != nil:
			ch, _ := toolCallHandlerFor(call, "ask_user", map[string]any{"action": "reply", "question_id": m[1], "text": "About 5 minutes."})(context.Background(), req)
			return ch
		case strings.Contains(last, "F1-TRIGGER"):
			ch, _ := toolCallHandlerFor(call, "ask_user", caseArgs(tap))(context.Background(), req)
			return ch
		}
		return f1Text("F1-IDLE")
	}
}

func openCase(t *testing.T, tap bool) (*f1Env, *ManagedSession, string) {
	t.Helper()
	return openCaseWith(t, tap, func(*f1Env) {})
}

// openCaseWith sets the server up before any session of it runs.
func openCaseWith(t *testing.T, tap bool, setup func(e *f1Env)) (*f1Env, *ManagedSession, string) {
	t.Helper()
	f1Isolate(t)
	e := f1NewEnv(t, t.TempDir(), t.TempDir(), &f1Provider{script: caseScript(tap)})
	setup(e)
	writeCaseFiles(t, e.root)
	sess := e.session(f1KindHuman)
	e.send(sess, "F1-TRIGGER please ask")
	qid := waitPendingAsk(t, sess).ID
	f1Settle(t, sess)
	return e, sess, qid
}

func askAbout(t *testing.T, e *f1Env, sessionID, qid, clientID, text string) int {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"text": text, "client_id": clientID})
	resp := automationReq(t, e.srv, "/api/sessions/"+sessionID+"/questions/"+qid+"/messages", "", string(body), true)
	defer resp.Body.Close() //nolint:errcheck
	return resp.StatusCode
}

func getJSON(t *testing.T, e *f1Env, path string, out any) int {
	t.Helper()
	resp, err := http.Get(e.srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if out != nil && resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode
}

func forYouQuestion(t *testing.T, e *f1Env) *ForYouItem {
	t.Helper()
	var body struct {
		Items []ForYouItem `json:"items"`
	}
	if code := getJSON(t, e, "/api/for-you", &body); code != http.StatusOK {
		t.Fatalf("for-you = %d", code)
	}
	for i := range body.Items {
		if body.Items[i].Kind == "question" {
			return &body.Items[i]
		}
	}
	return nil
}

func threadMessages(msgs []core.AgentMessage) (out []core.AgentMessage) {
	for _, m := range msgs {
		if m.Custom["kind"] == "question_message" {
			out = append(out, m)
		}
	}
	return out
}

func runAsk(t *testing.T, sess *ManagedSession, args map[string]any) core.Result {
	t.Helper()
	ask, ok := sess.infra.toolReg.Get("ask_user")
	if !ok {
		t.Fatal("no ask_user")
	}
	res, err := ask.Execute(context.Background(), args, nil)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// The material is what the agent had when it asked: rewriting or deleting the
// files, unloading the session and restarting change nothing. It is served as
// a download no browser runs, and goes with the session.
func TestCaseMaterialIsACopy(t *testing.T) {
	e, sess, _ := openCase(t, false)
	base := e.mgr.sessionBaseDir
	if err := os.Remove(filepath.Join(e.root, "shot.png")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.root, "costs.html"), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.halt()
	e = f1NewEnv(t, base, e.root, e.prov)
	item := forYouQuestion(t, e)
	if item == nil || item.Questions[0].Case == nil || item.Questions[0].Case.Recommended != "Move" {
		t.Fatalf("case after a restart = %+v", item)
	}
	material := item.Questions[0].Case.Material
	for url, want := range map[string]string{material[0].Images[0].URL: string(casePNG), material[1].URL: casePage} {
		resp, err := http.Get(e.srv.URL + url)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(got) != want {
			t.Fatalf("%s = %d %q", url, resp.StatusCode, got)
		}
		if resp.Header.Get("Content-Security-Policy") != "sandbox" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s headers = %v", url, resp.Header)
		}
		if want == casePage && !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
			t.Fatal("a page is served inline")
		}
	}
	if err := e.mgr.Delete(sess.ID); err != nil {
		t.Fatal(err)
	}
	if code := getJSON(t, e, material[1].URL, nil); code != http.StatusNotFound {
		t.Fatalf("material of a deleted session = %d", code)
	}
}

// Only files the session could read, of the kinds a case shows. A refused
// post leaves neither a question nor a copy.
func TestCaseMaterialRefusals(t *testing.T) {
	f1Isolate(t)
	e := f1NewEnv(t, t.TempDir(), t.TempDir(), &f1Provider{script: f1Script(false)})
	writeCaseFiles(t, e.root)
	sess := e.session(f1KindHuman)
	sess.pathPolicy.SetUnrestricted(false)
	sess.runtime.Context().SetGate(permission.New(permission.ModeAsk, permission.Config{Deny: []string{"read(*private*)"}}))
	outside := filepath.Join(t.TempDir(), "secret.png")
	for path, data := range map[string][]byte{
		outside:                                 casePNG,
		filepath.Join(e.root, "private.png"):    casePNG,
		filepath.Join(e.root, "fake.png"):       []byte("<script>alert(1)</script>"),
		filepath.Join(e.root, "huge.html"):      []byte(strings.Repeat("x", maxCasePageBytes+1)),
		filepath.Join(e.root, "notes.txt"):      []byte("hi"),
		filepath.Join(e.root, "sub", "dir.png"): casePNG,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(e.root, "link.png")); err != nil {
		t.Fatal(err)
	}
	image := func(p string) map[string]any {
		return map[string]any{"kind": "images", "title": "t", "images": []any{map[string]any{"path": "shot.png"}, map[string]any{"path": p}}}
	}
	page := func(p string) map[string]any { return map[string]any{"kind": "page", "title": "t", "path": p} }
	for name, material := range map[string]map[string]any{
		"outside": image(outside), "traversal": image("../" + filepath.Base(filepath.Dir(outside)) + "/secret.png"), "symlink": image("link.png"),
		"denied": image("private.png"), "not an image": image("fake.png"), "a directory": image("sub"), "missing": image("nope.png"),
		"too large": page("huge.html"), "not a page": page("notes.txt"),
	} {
		res := runAsk(t, sess, map[string]any{"questions": []any{map[string]any{"question": "?", "case": map[string]any{"material": []any{material}}}}})
		if !res.IsError {
			t.Errorf("%s was accepted: %s", name, resultText(res))
		}
	}
	if open, err := e.mgr.questions.Open(context.Background(), sess.ID); err != nil || len(open) != 0 {
		t.Fatalf("open = %+v, %v", open, err)
	}
	blobs := filepath.Join(filepath.Dir(e.mgr.sessionBaseDir), "attachments", "v1", "blobs")
	_ = filepath.WalkDir(blobs, func(p string, d os.DirEntry, _ error) error {
		if d != nil && d.Type().IsRegular() {
			t.Errorf("a refused post left a copy: %s", p)
		}
		return nil
	})
}

// The user asks, the agent replies beside the question, and neither answers
// it: a tap question still takes the user's own answer, which arrives in the
// usual form.
func TestCaseThreadAsksWithoutAnswering(t *testing.T) {
	e, sess, qid := openCase(t, true)
	for range 2 { // the second is a retry of the same send
		if code := askAbout(t, e, sess.ID, qid, "c1", "Yes, do it. How long to undo?"); code != http.StatusNoContent {
			t.Fatalf("ask = %d", code)
		}
	}
	pollUntil(t, f1Guard, "a reply in the thread", func() bool {
		it := forYouQuestion(t, e)
		return it != nil && len(it.Thread) == 2 && it.Thread[1].Role == "agent" && !it.ThreadWaiting
	})
	if thread := forYouQuestion(t, e).Thread; thread[0].ClientID != "c1" || thread[1].ClientID != "" {
		t.Fatalf("the user's client cannot tell its message: %+v", thread)
	}
	f1Settle(t, sess)
	msgs := threadMessages(sess.History())
	if len(msgs) != 1 || msgs[0].Custom["question_id"] != qid || msgs[0].Custom["message"] != "Yes, do it. How long to undo?" ||
		!strings.Contains(f1MsgText(msgs[0]), "authorizes nothing") {
		t.Fatalf("messages in the conversation = %+v", msgs)
	}
	q := f1QuestionState(t, e, qid)
	if q.State != tasks.QuestionOpen || !q.RequiresTap || len(f1Answers(sess.History())) != 0 {
		t.Fatalf("the thread answered the question: %+v", q)
	}
	if ask := f1Pending(sess); ask == nil || ask.ID != qid {
		t.Fatal("the question is no longer pending")
	}
	if code, body := f1PostAsk(t, e, sess.ID, qid, "Move"); code != http.StatusNoContent {
		t.Fatalf("answer = %d %s", code, body)
	}
	pollUntil(t, f1Guard, "the answer", func() bool { return len(f1Answers(sess.History())) == 1 })
	var out questionOutcome
	getJSON(t, e, "/api/sessions/"+sess.ID+"/questions/"+qid, &out)
	if out.State != tasks.QuestionAnswered || out.By != "user" || len(out.Answers) != 1 || out.Answers[0] != "Move" {
		t.Fatalf("outcome = %+v", out)
	}
	// The conversation still links to it, with what was said.
	if it := out.Item; it == nil || it.ID != qid || len(it.Questions) == 0 || len(it.Thread) != 2 || it.ThreadWaiting {
		t.Fatalf("the closed question is not readable: %+v", out.Item)
	}
	if code := askAbout(t, e, sess.ID, qid, "c2", "one more?"); code != http.StatusConflict {
		t.Fatalf("asking about an answered question = %d", code)
	}
}

// For you carries the newest part of a long thread; the question itself, all.
func TestALongThreadIsWholeWhereTheQuestionIsRead(t *testing.T) {
	e, sess, qid := openCase(t, false)
	long := strings.Repeat("x", maxThreadReplyBytes)
	const replies = 12 // past maxThreadShownBytes
	for i := range replies {
		if _, err := e.mgr.tasks.ReplyAboutQuestion(context.Background(), sess.ID, qid, fmt.Sprint("a", i), long); err != nil {
			t.Fatal(err)
		}
	}
	it := forYouQuestion(t, e)
	if it.ThreadOmitted == 0 || len(it.Thread)+it.ThreadOmitted != replies {
		t.Fatalf("for you: %d shown, %d omitted", len(it.Thread), it.ThreadOmitted)
	}
	var out questionOutcome
	getJSON(t, e, "/api/sessions/"+sess.ID+"/questions/"+qid, &out)
	if out.Item == nil || len(out.Item.Thread) != replies || out.Item.ThreadOmitted != 0 {
		t.Fatalf("the question: %d messages, %d omitted", len(out.Item.Thread), out.Item.ThreadOmitted)
	}
}

// Messages sent to a session that is not loaded, and across restarts on both
// sides of the delivery, are in the conversation exactly once.
func TestCaseThreadDeliversOnceAcrossRestarts(t *testing.T) {
	e, sess, qid := openCase(t, false)
	base := e.mgr.sessionBaseDir
	f1Unload(t, e, sess.ID)
	if code := askAbout(t, e, sess.ID, qid, "c1", "first"); code != http.StatusNoContent {
		t.Fatalf("ask = %d", code)
	}
	pollUntil(t, f1Guard, "a reply from the woken session", func() bool { it := forYouQuestion(t, e); return it != nil && len(it.Thread) == 2 })
	e.halt()
	// Written while no process is running: the row is the only record.
	repo := tasks.New(e.mgr.tasks.Path())
	if err := repo.AskAboutQuestion(context.Background(), sess.ID, qid, "user:c2", "second", renderQuestionMessage); err != nil {
		t.Fatal(err)
	}
	_ = repo.Close()
	for range 2 {
		e = f1NewEnv(t, base, e.root, e.prov)
		pollUntil(t, 2*f1Guard, "both replies", func() bool { it := forYouQuestion(t, e); return it != nil && len(it.Thread) == 4 })
		pollUntil(t, f1Guard, "the session loaded", func() bool {
			_, err := e.mgr.ResumeSession(sess.ID)
			_, live := e.mgr.Get(sess.ID)
			return err == nil || live
		})
		s, _ := e.mgr.Get(sess.ID)
		f1Settle(t, s)
		if n := len(threadMessages(s.History())); n != 2 {
			t.Fatalf("messages in the conversation = %d, want 2", n)
		}
		e.halt()
	}
}

// Stop keeps the question and the message, starts nothing, and the thread
// stops promising a reply.
func TestCaseThreadStop(t *testing.T) {
	e, sess, qid := openCase(t, false)
	e.send(sess, "F1-HOLD innocuous work until Stop")
	pollUntil(t, f1Guard, "a run", func() bool { return sess.runtime.Context().Agent.IsRunning() })
	if code := askAbout(t, e, sess.ID, qid, "c1", "why?"); code != http.StatusNoContent {
		t.Fatalf("ask = %d", code)
	}
	if it := forYouQuestion(t, e); it == nil || !it.ThreadWaiting {
		t.Fatalf("thread before Stop = %+v", it)
	}
	pollUntil(t, f1Guard, "the message queued", func() bool {
		steers, _ := bus.QueryTyped[bus.GetPendingSteers, []core.SteerItem](sess.runtime.Bus, bus.GetPendingSteers{})
		return len(steers) == 1
	})
	before := e.prov.count()
	if err := e.mgr.Cancel(sess.ID); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, f1Guard, "the message kept without a run", func() bool {
		it := forYouQuestion(t, e)
		return it != nil && it.ID == qid && len(it.Thread) == 1 && !it.ThreadWaiting && len(threadMessages(sess.History())) == 1
	})
	if !f1Stable(300*time.Millisecond, func() bool { return e.prov.count() == before }) {
		t.Fatal("the stopped message started a run")
	}
}

// Dismiss and a message at once: whichever is first, nothing about the
// dismissed question is left to deliver.
func TestCaseThreadRacesDismiss(t *testing.T) {
	e, sess, qid := openCase(t, false)
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code := askAbout(t, e, sess.ID, qid, fmt.Sprint("c", i), "why?"); code != http.StatusNoContent && code != http.StatusConflict {
				t.Errorf("ask = %d", code)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := e.mgr.questions.Dismiss(context.Background(), sess.ID, qid); err != nil {
			t.Errorf("dismiss: %v", err)
		}
	}()
	wg.Wait()
	pollUntil(t, f1Guard, "an empty outbox", func() bool {
		f1Settle(t, sess)
		open, err := e.mgr.tasks.OpenNotices(context.Background())
		return err == nil && len(open) == 0
	})
	if q := f1QuestionState(t, e, qid); q.State != tasks.QuestionDismissed {
		t.Fatalf("question = %+v", q)
	}
	if it := forYouQuestion(t, e); it != nil {
		t.Fatalf("still listed: %+v", it)
	}
}

// A new version of a question is another question: answering the one that was
// on screen is refused, and the thread and the way to the new one are there.
func TestCaseReplaced(t *testing.T) {
	e, sess, qid := openCase(t, false)
	if code := askAbout(t, e, sess.ID, qid, "c1", "why?"); code != http.StatusNoContent {
		t.Fatalf("ask = %d", code)
	}
	pollUntil(t, f1Guard, "a reply", func() bool { it := forYouQuestion(t, e); return len(it.Thread) == 2 })
	f1Settle(t, sess)
	args := caseArgs(false)
	args["questions"].([]any)[0].(map[string]any)["case"].(map[string]any)["consequences"] = []any{"90 a month", "480 a month"}
	if res := runAsk(t, sess, args); !res.IsError || !strings.Contains(resultText(res), "replaces") {
		t.Fatalf("a second question without replaces = %s", resultText(res))
	}
	args["replaces"] = qid
	if res := runAsk(t, sess, args); res.IsError {
		t.Fatal(resultText(res))
	}
	if code, _ := f1PostAsk(t, e, sess.ID, qid, "Move"); code != http.StatusConflict {
		t.Fatalf("answering the old version = %d", code)
	}
	it := forYouQuestion(t, e)
	if it == nil || it.ID == qid || len(it.Replaces) != 1 || it.Replaces[0] != qid || len(it.Thread) != 2 {
		t.Fatalf("new version = %+v", it)
	}
	if ask := f1Pending(sess); ask == nil || ask.ID != it.ID {
		t.Fatal("the conversation still shows the old version")
	}
	var out questionOutcome
	getJSON(t, e, "/api/sessions/"+sess.ID+"/questions/"+qid, &out)
	if out.ID != it.ID || out.State != tasks.QuestionOpen {
		t.Fatalf("outcome of the old version = %+v", out)
	}
	if res := runAsk(t, sess, map[string]any{"action": "reply", "question_id": qid, "text": "x"}); !strings.Contains(resultText(res), it.ID) {
		t.Fatalf("replying to the old version = %s", resultText(res))
	}
	if res := runAsk(t, sess, map[string]any{"action": "list"}); !strings.Contains(resultText(res), "The user asked: why?") {
		t.Fatalf("list = %s", resultText(res))
	}
}

// Rewinding past the question takes the thread's way in with it.
func TestCaseThreadRewind(t *testing.T) {
	e, sess, qid := openCase(t, false)
	entry := ""
	for _, en := range sess.runtime.Context().Tree.Path() {
		if en.Message.Role == "user" && strings.Contains(f1MsgText(en.Message), "F1-TRIGGER") {
			entry = en.ID
		}
	}
	body, _ := json.Marshal(map[string]any{"entry_id": entry, "before": true})
	resp := automationReq(t, e.srv, "/api/sessions/"+sess.ID+"/branch", "", string(body), true)
	_ = resp.Body.Close()
	if !f1Is2xx(resp.StatusCode) {
		t.Fatalf("rewind = %d", resp.StatusCode)
	}
	if code := askAbout(t, e, sess.ID, qid, "c1", "why?"); code != http.StatusConflict {
		t.Fatalf("asking about a rewound question = %d", code)
	}
	var out questionOutcome
	getJSON(t, e, "/api/sessions/"+sess.ID+"/questions/"+qid, &out)
	if out.State != tasks.QuestionInvalidated || out.Reason != tasks.ReasonRewound {
		t.Fatalf("outcome = %+v", out)
	}
}

// The schema stays within what every provider takes.
func TestAskSchemaIsPlain(t *testing.T) {
	allowed := map[string]bool{"type": true, "properties": true, "items": true, "required": true, "description": true, "enum": true}
	var walk func(path string, v map[string]any)
	walk = func(path string, v map[string]any) {
		if _, ok := v["type"].(string); !ok {
			t.Errorf("%s has no single type", path)
		}
		for k, sub := range v {
			if !allowed[k] {
				t.Errorf("%s uses %q", path, k)
			}
			switch k {
			case "properties":
				for name, p := range sub.(map[string]any) {
					walk(path+"."+name, p.(map[string]any))
				}
			case "items":
				walk(path+"[]", sub.(map[string]any))
			}
		}
	}
	var schema map[string]any
	if err := json.Unmarshal([]byte(asyncAskSchema), &schema); err != nil {
		t.Fatal(err)
	}
	walk("ask_user", schema)
}
