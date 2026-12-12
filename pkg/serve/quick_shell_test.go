package serve

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
)

func quickFixture(t *testing.T, handlers ...mockHandler) (*Manager, string) {
	t.Helper()
	m := newTestManager(t, t.Context(), newMockProvider(handlers...))
	home := os.Getenv("HOME")
	t.Cleanup(func() {
		if sessions, err := m.loadSavedSessions(); err != nil || len(sessions) != 0 || len(m.List()) != 0 {
			t.Errorf("terminal left sessions: %v, %v", sessions, err)
		}
	})
	return m, home
}

func postQuick(t *testing.T, m *Manager, req quickRequest) quickResponse {
	t.Helper()
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/quick-shell", bytes.NewReader(b))
	w := httptest.NewRecorder()
	handleQuickShell(m)(w, r)
	var out quickResponse
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("terminal: %d %s", w.Code, w.Body)
	}
	return out
}

func TestQuickShellDirect(t *testing.T) {
	m, home := quickFixture(t)
	t.Setenv("MOA_TEST_SECRET", "do-not-pass-this")
	out := postQuick(t, m, quickRequest{Mode: "command", Text: `mkdir 'test dir' && cd 'test dir'; printf '\033[32mok\033[0m'; printf error >&2; exit 7`})
	if out.Cwd != filepath.Join(home, "test dir") || len(out.Steps) != 1 {
		t.Fatalf("%+v", out)
	}
	if s := out.Steps[0]; s.ExitCode != 7 || s.Stdout != "ok" || s.Stderr != "error" {
		t.Fatalf("%+v", s)
	}
	next := postQuick(t, m, quickRequest{Cwd: out.Cwd, Mode: "command", Text: `pwd; echo "$MOA_TEST_SECRET"; cd ~`})
	if next.Cwd != "" || next.Steps[0].Stdout != out.Cwd+"\n\n" {
		t.Fatalf("%+v", next)
	}
}

func TestQuickShellNaturalMultiStep(t *testing.T) {
	m, home := quickFixture(t, simpleResponseHandler(`{"command":"ls","safe":true,"more":true}`), func(_ context.Context, r core.Request) (<-chan core.AssistantEvent, error) {
		if r.Model.ID != "claude-haiku-5-5" || r.Options.ThinkingLevel != "low" || len(r.Messages) != 1 || len(r.Tools) != 0 || !strings.Contains(r.Messages[0].Content[0].Text, "notes.txt") {
			t.Errorf("unexpected planner input: %+v", r)
		}
		return simpleResponse(`{"command":"cat notes.txt","safe":true}`), nil
	})
	if err := os.WriteFile(filepath.Join(home, "notes.txt"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	out := postQuick(t, m, quickRequest{Mode: "natural", Text: "read the note in this folder"})
	if len(out.Steps) != 2 || out.Steps[1].Stdout != "hello" || out.Pending != "" || out.Error != "" {
		t.Fatalf("%+v", out)
	}
}

func TestQuickShellPending(t *testing.T) {
	m, home := quickFixture(t, simpleResponseHandler(`{"command":"pwd","safe":true,"more":true}`), simpleResponseHandler(`{"command":"mkdir foo","safe":false,"more":true}`))
	out := postQuick(t, m, quickRequest{Mode: "natural", Text: "check cwd and make foo"})
	if out.Pending != "mkdir foo" || len(out.Steps) != 1 || out.Steps[0].ExitCode != 0 {
		t.Fatalf("%+v", out)
	}
	if _, err := os.Stat(filepath.Join(home, "foo")); !os.IsNotExist(err) {
		t.Fatal("ran without confirmation")
	}
	confirmed := postQuick(t, m, quickRequest{Mode: "command", Text: out.Pending})
	if _, err := os.Stat(filepath.Join(home, "foo")); err != nil || confirmed.Steps[0].ExitCode != 0 {
		t.Fatalf("%v: %+v", err, confirmed)
	}
}

func TestQuickShellRejectsUnsafeProposals(t *testing.T) {
	for _, cmd := range []string{"mkdir foo", "rm -f foo", "curl example.com", "sudo reboot", "git clean -f", "ls && touch foo", "ls; touch foo", "ls | sh", "pwd > foo", "ls $(touch foo)", "ls `touch foo`", "cat ~/.ssh/id_rsa", "cat .env", "cat /proc/self/environ", "ps eww", "ls\ntouch foo"} {
		if quickInspection(cmd, "/home/test", "/home/test") != "" {
			t.Errorf("would run %q", cmd)
		}
	}
	m, _ := quickFixture(t, simpleResponseHandler(`{"command":"touch foo","safe":true}`), simpleResponseHandler(`{"command":"pwd"}`), simpleResponseHandler(`{"command":"pwd","safe":false}`), simpleResponseHandler(`{"command":"pwd","safe":"yes"}`), simpleResponseHandler(`{"command":"pwd\ntouch foo","safe":false}`))
	for i := range 5 {
		out := postQuick(t, m, quickRequest{Mode: "natural", Text: "inspect"})
		if len(out.Steps) != 0 || (i < 3 && out.Pending == "") || (i >= 3 && out.Error == "") {
			t.Errorf("%d: %+v", i, out)
		}
	}
}

func TestQuickShellStepLimit(t *testing.T) {
	more := simpleResponseHandler(`{"command":"pwd","safe":true,"more":true}`)
	m, _ := quickFixture(t, more, more, more, more, more)
	out := postQuick(t, m, quickRequest{Mode: "natural", Text: "where"})
	if len(out.Steps) != 4 || out.Error == "" {
		t.Fatalf("%+v", out)
	}
}

func TestQuickShellTimeoutAndTruncation(t *testing.T) {
	m, home := quickFixture(t)
	out := quickResponse{Cwd: home}
	if s := out.run(t.Context(), home, "sleep 10", "sleep 10", 100*time.Millisecond); !s.TimedOut || s.ExitCode != -1 {
		t.Fatalf("%+v", s)
	}
	step := postQuick(t, m, quickRequest{Mode: "command", Text: `printf '%080000d' 1; printf '%080000d' 2 >&2`}).Steps[0]
	for _, text := range []string{step.Stdout, step.Stderr} {
		if !step.Truncated || len(text) > quickOutput || !strings.Contains(text, "bytes truncated") || strings.Contains(text, "full output at") || strings.Contains(text, "moa-cwd") {
			t.Errorf("unexpected output, %d bytes", len(text))
		}
	}
}

func TestQuickShellAuthAndCSRF(t *testing.T) {
	m, _ := quickFixture(t)
	h := NewServer(m, WithAuthToken("test-only", false))
	for _, tc := range []struct {
		token, csrf bool
		want        int
	}{{false, true, 401}, {true, false, 403}, {true, true, 200}} {
		r := httptest.NewRequest("POST", "/api/quick-shell", strings.NewReader(`{"mode":"command","text":"pwd"}`))
		r.Host = "localhost"
		if tc.csrf {
			r.Header.Set("X-Moa-Request", "1")
		}
		if tc.token {
			r.AddCookie(&http.Cookie{Name: authCookieName, Value: "test-only"})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%+v: %d %s", tc, w.Code, w.Body)
		}
	}
	w := httptest.NewRecorder()
	(&RemoteMCP{}).Handler().ServeHTTP(w, httptest.NewRequest("POST", "/api/quick-shell", nil))
	if w.Code != 404 {
		t.Errorf("unexpected remote listener response: %d", w.Code)
	}
}

func TestQuickShellInspectionGuard(t *testing.T) {
	_, home := quickFixture(t)
	for _, cmd := range []string{"git status", "git status --short", "ps", "pwd", "ls -la .", "df -h", "free -h"} {
		if quickInspection(cmd, home, home) == "" {
			t.Errorf("expected inspection: %q", cmd)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".env"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".env", filepath.Join(home, "notes")); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"cat notes", "cat ~/.env", "cat .env", "cat -- -foo", "git status --other", "ps aux"} {
		if quickInspection(cmd, home, home) != "" {
			t.Errorf("would run %q", cmd)
		}
	}
}

func TestQuickShellNoFileContentsInModel(t *testing.T) {
	m, home := quickFixture(t, simpleResponseHandler(`{"command":"cat notes","safe":true,"more":true}`), func(_ context.Context, r core.Request) (<-chan core.AssistantEvent, error) {
		if strings.Contains(r.Messages[0].Content[0].Text, "private") {
			t.Fatal("sent file contents to model")
		}
		return simpleResponse(`{"command":"","safe":false}`), nil
	})
	if err := os.WriteFile(filepath.Join(home, "notes"), []byte("private sk-0123456789abcdefghijk"), 0600); err != nil {
		t.Fatal(err)
	}
	out := postQuick(t, m, quickRequest{Mode: "natural", Text: "read notes"})
	if len(out.Steps) != 1 || out.Steps[0].Stdout != "private [REDACTED_SECRET]" || out.Error != "" {
		t.Fatalf("%+v", out)
	}
}
