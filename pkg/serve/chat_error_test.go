package serve

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

const chatErrorBody = `{"build_id":"012345abcdef","kind":"bash","name":"TypeError","session_id":"0123456789abcdef01234567","trace":[[12,345],[1,98765]]}`

func chatErrorServer(t *testing.T) (http.Handler, *syncBuffer) {
	t.Helper()
	mgr := newTestManager(t, t.Context(), newMockProvider(simpleResponseHandler("ok")))
	h := NewServer(mgr, WithAuthToken("owner", false))
	logs := new(syncBuffer)
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return h, logs
}

func chatErrorRequest(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "http://localhost/api/chat-error", strings.NewReader(body))
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: "owner"})
	r.Header.Set("X-Moa-Request", "1")
	r.Header.Set("Content-Type", "application/json")
	return r
}

func TestChatErrorProtectedPost(t *testing.T) {
	h, logs := chatErrorServer(t)
	for _, tc := range []struct {
		omit string
		want int
	}{
		{"Cookie", http.StatusUnauthorized},
		{"X-Moa-Request", http.StatusForbidden},
		{"Content-Type", http.StatusBadRequest},
	} {
		r := chatErrorRequest(chatErrorBody)
		r.Header.Del(tc.omit)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("without %s: got %d, want %d", tc.omit, w.Code, tc.want)
		}
	}
	if got := logs.String(); got != "" {
		t.Fatalf("logged rejected reports: %s", got)
	}

	// The client may still be on a previous build or a closed session.
	r := chatErrorRequest(chatErrorBody)
	r.Header.Set("Referer", "https://private.example/")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Fatalf("got %d %q, want empty 204", w.Code, w.Body)
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal([]byte(logs.String()), &record); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"time", "level", "msg"} {
		delete(record, key)
	}
	got, err := json.Marshal(record)
	if err != nil || string(got) != chatErrorBody {
		t.Errorf("logged fields = %s (%v), want %s", got, err, chatErrorBody)
	}
}

func TestChatErrorStrictValidation(t *testing.T) {
	h, logs := chatErrorServer(t)
	replace := func(old, next string) string { return strings.Replace(chatErrorBody, old, next, 1) }
	trace := func(value string) string { return replace(`[[12,345],[1,98765]]`, value) }
	for name, body := range map[string]string{
		"malformed":     `{`,
		"too large":     chatErrorBody + strings.Repeat(" ", 1024),
		"second object": chatErrorBody + `{"secret":"private"}`,
		"extra field":   replace(`{`, `{"message":"private",`),
		"duplicate":     replace(`{`, `{"name":"private",`),
		"wrong case":    replace(`"name"`, `"Name"`),
		"missing kind":  replace(`"kind":"bash",`, ``),
		"error text":    replace(`TypeError`, `TypeError: private`),
		"custom error":  replace(`TypeError`, `PrivateError`),
		"raw mcp":       replace(`bash`, `mcp__private__tool`),
		"unknown tool":  replace(`bash`, `private`),
		"build":         replace(`012345abcdef`, `abc123`),
		"session":       replace(`0123456789abcdef01234567`, `private`),
		"short session": replace(`0123456789abcdef01234567`, `01234567`),
		"no trace":      replace(`,"trace":[[12,345],[1,98765]]`, ``),
		"null":          trace(`null`),
		"url":           trace(`["https://private/app.js:1:2"]`),
		"partial":       trace(`[[1]]`),
		"extra number":  trace(`[[1,2,3]]`),
		"string":        trace(`[[1,"2"]]`),
		"fraction":      trace(`[[1.5,2]]`),
		"zero":          trace(`[[1,0]]`),
		"negative":      trace(`[[-1,2]]`),
		"oversized":     trace(`[[1,10000000]]`),
		"too many":      trace(`[[1,2],[1,2],[1,2],[1,2],[1,2],[1,2]]`),
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, chatErrorRequest(body))
		if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "private") {
			t.Errorf("%s: got %d %q, want generic 400", name, w.Code, w.Body)
		}
	}
	if got := logs.String(); got != "" {
		t.Fatalf("logged rejected reports: %s", got)
	}
	for _, kind := range []string{
		"user", "assistant", "ledger", "delegation", "event", "file", "skill", "document", "streaming", "conversation",
		"antigravity", "antigravity_approval", "acp", "acp_approval", "apply_patch", "mcp", "unknown",
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, chatErrorRequest(strings.Replace(trace(`[]`), "bash", kind, 1)))
		if w.Code != http.StatusNoContent {
			t.Errorf("%s without stack: got %d, want 204", kind, w.Code)
		}
	}
}

func TestChatErrorOnceAcrossBrowsers(t *testing.T) {
	h, logs := chatErrorServer(t)
	send := func(body string) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, chatErrorRequest(body))
		if w.Code != http.StatusNoContent {
			t.Fatalf("got %d, want 204", w.Code)
		}
	}
	send(chatErrorBody)
	send(strings.Replace(chatErrorBody, "0123456789abcdef01234567", "1123456789abcdef01234567", 1))
	send(strings.Replace(chatErrorBody, "012345abcdef", "112345abcdef", 1))
	if n := strings.Count(logs.String(), "chat render error"); n != 2 {
		t.Fatalf("logged %d times, want one per build", n)
	}
	for i := 1; i <= 120; i++ {
		send(strings.Replace(chatErrorBody, "98765", strconv.Itoa(i), 1))
	}
	if n := strings.Count(logs.String(), "chat render error"); n != 100 {
		t.Fatalf("logged %d times, want cap of 100", n)
	}
}
