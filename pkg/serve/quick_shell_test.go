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
	m, home := quickFixture(t, simpleResponseHandler(`{"command":"ls","safe":true}`), func(_ context.Context, r core.Request) (<-chan core.AssistantEvent, error) {
		if r.Model.ID != "claude-haiku-5-5" || r.Options.ThinkingLevel != "low" || len(r.Messages) != 1 || len(r.Tools) != 0 || !strings.Contains(r.Messages[0].Content[0].Text, "notes.txt") {
			t.Errorf("unexpected planner input: %+v", r)
		}
		return simpleResponse(`{"command":"cat notes.txt","safe":true}`), nil
	}, simpleResponseHandler(`{"command":""}`))
	if err := os.WriteFile(filepath.Join(home, "notes.txt"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	out := postQuick(t, m, quickRequest{Mode: "natural", Text: "read the note in this folder"})
	if len(out.Steps) != 2 || out.Steps[1].Stdout != "hello" || out.Pending != "" || out.Error != "" {
		t.Fatalf("%+v", out)
	}
}

func TestQuickShellPending(t *testing.T) {
	m, home := quickFixture(t, simpleResponseHandler(`{"command":"pwd","safe":true}`), simpleResponseHandler(`{"command":"mkdir foo","safe":false,"more":true}`))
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
	m, home := quickFixture(t, simpleResponseHandler(`{"command":"touch foo","safe":false}`), simpleResponseHandler(`{"command":"pwd"}`), simpleResponseHandler(`{"command":"pwd","safe":"yes"}`), simpleResponseHandler(`{"command":"pwd\ntouch foo","safe":true}`), simpleResponseHandler(`{"command":"ls > foo","safe":false}`))
	for i := range 5 {
		out := postQuick(t, m, quickRequest{Mode: "natural", Text: "inspect"})
		if len(out.Steps) != 0 || (i <= 1 || i == 4) != (out.Pending != "") || (i >= 2 && i <= 3 && out.Error == "") {
			t.Errorf("%d: %+v", i, out)
		}
	}
	for _, name := range []string{"foo"} {
		if _, err := os.Stat(filepath.Join(home, name)); !os.IsNotExist(err) {
			t.Errorf("%s created without confirmation", name)
		}
	}
}

func TestQuickShellSafePipelineRunsAutomatically(t *testing.T) {
	m, home := quickFixture(t, simpleResponseHandler(`{"command":"find ~ -mindepth 1 -maxdepth 1 -type d | wc -l","safe":true}`), simpleResponseHandler(`{"command":"","safe":false}`))
	for _, d := range []string{"a", "b", "c"} {
		if err := os.Mkdir(filepath.Join(home, d), 0700); err != nil {
			t.Fatal(err)
		}
	}
	out := postQuick(t, m, quickRequest{Mode: "natural", Text: "how many folders"})
	if len(out.Steps) != 1 || out.Pending != "" || out.Error != "" || strings.TrimSpace(out.Steps[0].Stdout) != "3" {
		t.Fatalf("%+v", out)
	}
}

func TestQuickShellUnsafeNeverRuns(t *testing.T) {
	m, home := quickFixture(t, simpleResponseHandler(`{"command":"mkdir made && rm -rf notes","safe":false}`))
	if err := os.WriteFile(filepath.Join(home, "notes"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	out := postQuick(t, m, quickRequest{Mode: "natural", Text: "tidy"})
	if len(out.Steps) != 0 || out.Pending != "mkdir made && rm -rf notes" {
		t.Fatalf("%+v", out)
	}
	if _, err := os.Stat(filepath.Join(home, "made")); !os.IsNotExist(err) {
		t.Fatal("ran without confirmation")
	}
	if _, err := os.Stat(filepath.Join(home, "notes")); err != nil {
		t.Fatal("deleted without confirmation")
	}
}

func TestQuickShellModelStdoutSharing(t *testing.T) {
	for cmd, want := range map[string]bool{
		"ls -la ~/dev/moa": true, "git branch": true, "find ~/dev -maxdepth 1 | wc -l": true, "rg -l foo": true,
		"cat notes": false, "head notes": false, "ls ~/.ssh": false,
		"ls .env": false, "find / -name '*.pem'": false, "ls /etc/": false, "cat ~/.config/moa/auth.json": false,
		"ls tokens": false, "": false,
	} {
		if got := quickShareStdout(cmd); got != want {
			t.Errorf("%q: got %v want %v", cmd, got, want)
		}
	}
}

func TestQuickShellStepLimit(t *testing.T) {
	more := simpleResponseHandler(`{"command":"pwd","safe":true}`)
	for _, req := range []quickRequest{
		{Mode: "natural", Text: "where"},
		{Mode: "command", Text: "false", OriginalRequest: "try"},
	} {
		m, _ := quickFixture(t, more, more, more, more, more, more, more)
		out := postQuick(t, m, req)
		if len(out.Steps) != 6 || !strings.Contains(out.Error, "six-step") {
			t.Fatalf("%+v", out)
		}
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

func TestQuickShellSafeFailureReplans(t *testing.T) {
	m, _ := quickFixture(t,
		simpleResponseHandler(`{"command":"wc -z","safe":true,"more":false}`),
		func(_ context.Context, r core.Request) (<-chan core.AssistantEvent, error) {
			var input struct{ Results []quickStep }
			if json.Unmarshal([]byte(r.Messages[0].Content[0].Text), &input) != nil || len(input.Results) != 1 || input.Results[0].ExitCode != 1 || input.Results[0].Stderr == "" {
				t.Fatalf("missing failure: %+v", input)
			}
			return simpleResponse(`{"command":"ls","safe":true,"more":true}`), nil
		},
		simpleResponseHandler(`{"command":"wc -l","safe":true,"more":false}`), simpleResponseHandler(`{"command":""}`))
	out := postQuick(t, m, quickRequest{Mode: "natural", Text: "count lines"})
	if len(out.Steps) != 3 || out.Steps[1].Command != "ls" || out.Steps[2].Command != "wc -l" || out.Steps[2].ExitCode != 0 || out.Error != "" {
		t.Fatalf("%+v", out)
	}
}

func TestQuickShellConfirmedFailureReplans(t *testing.T) {
	const request = "create Ano in Dev"
	m, home := quickFixture(t,
		simpleResponseHandler(`{"command":"mkdir ~/Dev/Ano","safe":false}`),
		func(_ context.Context, r core.Request) (<-chan core.AssistantEvent, error) {
			var input struct {
				Request string
				Results []quickStep
			}
			if json.Unmarshal([]byte(r.Messages[0].Content[0].Text), &input) != nil || input.Request != request ||
				len(input.Results) != 1 || input.Results[0].Command != "mkdir ~/Dev/Ano" || input.Results[0].ExitCode != 1 || input.Results[0].Stderr == "" {
				t.Fatalf("missing confirmed failure: %+v", input)
			}
			return simpleResponse(`{"command":"ls -la","safe":true,"more":true}`), nil
		},
		func(_ context.Context, r core.Request) (<-chan core.AssistantEvent, error) {
			var input struct{ Results []quickStep }
			if json.Unmarshal([]byte(r.Messages[0].Content[0].Text), &input) != nil || len(input.Results) != 2 || input.Results[0].ExitCode != 1 || !strings.Contains(input.Results[1].Stdout, "dev") {
				t.Fatalf("missing inspection: %+v", input)
			}
			// A correction that changes state needs a fresh confirmation.
			return simpleResponse(`{"command":"mkdir ~/dev/Ano","safe":false}`), nil
		})
	if err := os.Mkdir(filepath.Join(home, "dev"), 0700); err != nil {
		t.Fatal(err)
	}
	proposal := postQuick(t, m, quickRequest{Mode: "natural", Text: request})
	if proposal.Pending != "mkdir ~/Dev/Ano" {
		t.Fatalf("%+v", proposal)
	}
	out := postQuick(t, m, quickRequest{Mode: "command", Text: proposal.Pending, OriginalRequest: request})
	if len(out.Steps) != 2 || out.Steps[0].ExitCode != 1 || out.Steps[1].Command != "ls -la" || out.Pending != "mkdir ~/dev/Ano" || out.Error != "" {
		t.Fatalf("%+v", out)
	}
	if _, err := os.Stat(filepath.Join(home, "dev", "Ano")); !os.IsNotExist(err) {
		t.Fatal("correction executed without review")
	}
}

func TestQuickShellInformativeFailure(t *testing.T) {
	const secret = "sk-0123456789abcdefghijk"
	m, _ := quickFixture(t, func(_ context.Context, r core.Request) (<-chan core.AssistantEvent, error) {
		data := r.Messages[0].Content[0].Text
		var input struct{ Results []quickStep }
		if json.Unmarshal([]byte(data), &input) != nil || strings.Contains(data, secret) || len(input.Results) != 1 ||
			!strings.HasPrefix(input.Results[0].Stderr, "failed [REDACTED_SECRET]") || len(input.Results[0].Stderr) != 1024 {
			t.Fatalf("bad diagnostics: %s", data)
		}
		return simpleResponse(`{"command":"","safe":false,"more":false}`), nil
	})
	out := postQuick(t, m, quickRequest{Mode: "command", OriginalRequest: "test", Text: `printf 'failed ` + secret + ` %02000d' 1 >&2; exit 1`})
	if len(out.Steps) != 1 || len(out.Steps[0].Stderr) <= 1024 || out.Pending != "" || out.Error != "" {
		t.Fatalf("%+v", out)
	}
}

func TestQuickShellLiteralFailureAndSuccessfulConfirmationSkipModel(t *testing.T) {
	m, _ := quickFixture(t, func(_ context.Context, _ core.Request) (<-chan core.AssistantEvent, error) {
		t.Fatal("unexpected planner call")
		return nil, nil
	})
	for _, req := range []quickRequest{
		{Mode: "command", Text: "exit 1", History: []quickHistoryEntry{{Request: "prior request"}}},
		{Mode: "command", Text: "true", OriginalRequest: "run it"},
	} {
		out := postQuick(t, m, req)
		if len(out.Steps) != 1 || out.Error != "" || out.Pending != "" {
			t.Fatalf("%+v", out)
		}
	}
}

func TestQuickShellHistoryIsRedactedBoundedAndRequestLocal(t *testing.T) {
	const secret = "sk-0123456789abcdefghijk"
	m, _ := quickFixture(t, func(_ context.Context, r core.Request) (<-chan core.AssistantEvent, error) {
		data := r.Messages[0].Content[0].Text
		var input struct{ History []quickHistoryEntry }
		if json.Unmarshal([]byte(data), &input) != nil || len(input.History) != 6 || strings.Contains(data, secret) || strings.Contains(data, "private") {
			t.Fatalf("bad history: %s", data)
		}
		entry := input.History[5]
		if entry.Request != "inspect [REDACTED_SECRET]" || len(entry.Steps) != 2 || entry.Steps[0].Command != "cat [REDACTED_SECRET]" || entry.Steps[0].Stdout != "" {
			t.Fatalf("bad entry: %+v", entry)
		}
		if step := entry.Steps[1]; step.ExitCode != 1 || step.Command != "ls" || !strings.HasPrefix(step.Stdout, "[REDACTED_SECRET]") || len(step.Stdout) > 512 || step.Stderr != "failed [REDACTED_SECRET]" {
			t.Fatalf("bad step: %+v", step)
		}
		return simpleResponse(`{"command":"pwd","safe":true}`), nil
	}, simpleResponseHandler(`{"command":""}`), func(_ context.Context, r core.Request) (<-chan core.AssistantEvent, error) {
		if strings.Contains(r.Messages[0].Content[0].Text, "history") {
			t.Fatal("history leaked into next request")
		}
		return simpleResponse(`{"command":"pwd","safe":true}`), nil
	}, simpleResponseHandler(`{"command":""}`))
	history := make([]quickHistoryEntry, 7)
	history[0].Request = "private"
	history[1].Steps = []quickStep{{Command: "ls; cat notes", Stdout: "private"}, {Command: "ls ~/.ssh", Stdout: "private"}}
	history[6] = quickHistoryEntry{Request: "inspect " + secret, Steps: []quickStep{
		{Command: "private"}, {Command: "cat " + secret, Stdout: "private"},
		{Command: "ls", Stdout: secret + " " + strings.Repeat("é", 3000), Stderr: "failed " + secret, ExitCode: 1},
	}}
	for _, h := range [][]quickHistoryEntry{history, nil} {
		out := postQuick(t, m, quickRequest{Mode: "natural", Text: "what happened?", History: h})
		if len(out.Steps) != 1 || out.Error != "" {
			t.Fatalf("%+v", out)
		}
	}
}

func TestQuickShellOmitsTruncatedStreamsFromModel(t *testing.T) {
	// The missing URL delimiter makes this fragment invisible to the redactor.
	step := quickStep{Command: "ls", ExitCode: 1, Truncated: true,
		Stdout: "https://user:partial-output", Stderr: "https://user:partial-diagnostic"}
	m, home := quickFixture(t, func(_ context.Context, r core.Request) (<-chan core.AssistantEvent, error) {
		data := r.Messages[0].Content[0].Text
		var input struct {
			Results []quickStep
			History []quickHistoryEntry
		}
		if json.Unmarshal([]byte(data), &input) != nil || len(input.Results) != 1 || len(input.History) != 1 || len(input.History[0].Steps) != 1 {
			t.Fatalf("missing step: %s", data)
		}
		for _, got := range []quickStep{input.Results[0], input.History[0].Steps[0]} {
			if !got.Truncated || got.ExitCode != 1 || got.Command != step.Command || got.Stdout != "" || got.Stderr != "" {
				t.Fatalf("unsafe model step: %+v", got)
			}
		}
		return simpleResponse(`{"command":"","safe":false,"more":false}`), nil
	})
	out := quickResponse{Cwd: home, Steps: []quickStep{step}}
	m.planQuickShell(t.Context(), home, "inspect", []quickHistoryEntry{{Steps: []quickStep{step}}}, &out)
	if out.Error != "" || out.Steps[0] != step {
		t.Fatalf("changed terminal output: %+v", out)
	}
}

func TestQuickShellContinuesAfterInspectionWithoutMore(t *testing.T) {
	for _, first := range []string{`{"command":"ls -la ~","safe":true}`, `{"command":"ls -la ~","safe":true,"more":false}`} {
		m, home := quickFixture(t, simpleResponseHandler(first), func(_ context.Context, r core.Request) (<-chan core.AssistantEvent, error) {
			var input struct{ Results []quickStep }
			if json.Unmarshal([]byte(r.Messages[0].Content[0].Text), &input) != nil || len(input.Results) != 1 || input.Results[0].Command != "ls -la ~" {
				t.Errorf("model did not see the listing: %s", r.Messages[0].Content[0].Text)
			}
			return simpleResponse(`{"command":"mkdir -p ~/dev/x && git init --bare ~/dev/x/.bare","safe":false}`), nil
		})
		out := postQuick(t, m, quickRequest{Mode: "natural", Text: "create x with a bare repo"})
		if len(out.Steps) != 1 || out.Pending != "mkdir -p ~/dev/x && git init --bare ~/dev/x/.bare" || out.Error != "" {
			t.Fatalf("%+v", out)
		}
		if _, err := os.Stat(filepath.Join(home, "dev", "x")); !os.IsNotExist(err) {
			t.Fatal("ran without confirmation")
		}
	}
}

func TestQuickShellInspectionOnlyFinishesWithEmptyCommand(t *testing.T) {
	m, home := quickFixture(t, simpleResponseHandler(`{"command":"ls","safe":true}`), func(_ context.Context, r core.Request) (<-chan core.AssistantEvent, error) {
		if !strings.Contains(r.Messages[0].Content[0].Text, "visible.txt") {
			t.Errorf("model did not see the output: %s", r.Messages[0].Content[0].Text)
		}
		return simpleResponse(`{"command":"","safe":false}`), nil
	})
	if err := os.WriteFile(filepath.Join(home, "visible.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	out := postQuick(t, m, quickRequest{Mode: "natural", Text: "list files"})
	if len(out.Steps) != 1 || !strings.Contains(out.Steps[0].Stdout, "visible.txt") || out.Pending != "" || out.Error != "" {
		t.Fatalf("%+v", out)
	}
}

func TestQuickShellInvalidFollowUpAfterSuccessKeepsOutput(t *testing.T) {
	m, home := quickFixture(t, simpleResponseHandler(`{"command":"cat notes.txt","safe":true}`), simpleResponseHandler(`Done, shown above.`))
	if err := os.WriteFile(filepath.Join(home, "notes.txt"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	out := postQuick(t, m, quickRequest{Mode: "natural", Text: "read notes.txt"})
	if len(out.Steps) != 1 || out.Steps[0].Stdout != "hello" || out.Error != "" || out.Pending != "" {
		t.Fatalf("%+v", out)
	}
}

func TestQuickShellStreamsStepsLive(t *testing.T) {
	release := make(chan struct{})
	m, home := quickFixture(t,
		simpleResponseHandler(`{"command":"mkdir -p made","safe":true}`),
		func(ctx context.Context, _ core.Request) (<-chan core.AssistantEvent, error) {
			// The second step can only be decided after the client has read step 1.
			select {
			case <-release:
			case <-ctx.Done():
			}
			return simpleResponse(`{"command":"ls made","safe":true}`), nil
		},
		simpleResponseHandler(`{"command":"rm -rf made","safe":false}`))
	srv := httptest.NewServer(handleQuickShell(m))
	defer srv.Close()
	b, _ := json.Marshal(quickRequest{Mode: "natural", Text: "make a folder"})
	req, _ := http.NewRequest(http.MethodPost, srv.URL, bytes.NewReader(b))
	req.Header.Set("Accept", "application/x-ndjson, application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if ct := resp.Header.Get("Content-Type"); ct != "application/x-ndjson" || resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("headers: %v", resp.Header)
	}
	dec := json.NewDecoder(resp.Body)
	next := func() quickEvent {
		var ev quickEvent
		if err := dec.Decode(&ev); err != nil {
			t.Fatal(err)
		}
		return ev
	}
	if ev := next(); ev.Type != "step_start" || ev.Command != "mkdir -p made" || ev.Cwd != "" {
		t.Fatalf("%+v", ev)
	}
	if ev := next(); ev.Type != "step_end" || ev.Step == nil || ev.Step.ExitCode != 0 {
		t.Fatalf("%+v", ev)
	}
	// Step 1 arrived while the server is still blocked on the model.
	if _, err := os.Stat(filepath.Join(home, "made")); err != nil {
		t.Fatal(err)
	}
	close(release)
	if ev := next(); ev.Type != "step_start" || ev.Command != "ls made" {
		t.Fatalf("%+v", ev)
	}
	if ev := next(); ev.Type != "step_end" || ev.Step == nil || ev.Step.Command != "ls made" {
		t.Fatalf("%+v", ev)
	}
	if ev := next(); ev.Type != "done" || ev.Pending != "rm -rf made" || ev.Error != "" {
		t.Fatalf("%+v", ev)
	}
	var extra quickEvent
	if dec.Decode(&extra) == nil {
		t.Fatalf("event after done: %+v", extra)
	}
	if _, err := os.Stat(filepath.Join(home, "made")); err != nil {
		t.Fatal("unsafe step must not run")
	}
}

func TestQuickShellStreamsDirectCommand(t *testing.T) {
	m, _ := quickFixture(t)
	b, _ := json.Marshal(quickRequest{Mode: "command", Text: "echo hi"})
	r := httptest.NewRequest(http.MethodPost, "/api/quick-shell", bytes.NewReader(b))
	r.Header.Set("Accept", "application/x-ndjson")
	w := httptest.NewRecorder()
	handleQuickShell(m)(w, r)
	var types []string
	for _, line := range strings.Split(strings.TrimSpace(w.Body.String()), "\n") {
		var ev quickEvent
		if json.Unmarshal([]byte(line), &ev) != nil {
			t.Fatalf("bad line %q", line)
		}
		types = append(types, ev.Type)
	}
	if strings.Join(types, ",") != "step_start,step_end,done" || !w.Flushed {
		t.Fatalf("%v flushed=%v", types, w.Flushed)
	}
}

func TestQuickShellPlainJSONWithoutNDJSONAccept(t *testing.T) {
	m, _ := quickFixture(t)
	b, _ := json.Marshal(quickRequest{Mode: "command", Text: "echo hi"})
	r := httptest.NewRequest(http.MethodPost, "/api/quick-shell", bytes.NewReader(b))
	r.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	handleQuickShell(m)(w, r)
	var out quickResponse
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Steps) != 1 || out.Steps[0].Stdout != "hi\n" {
		t.Fatalf("%s %s", w.Header(), w.Body)
	}
}

func TestQuickPromptSafeRule(t *testing.T) {
	for _, want := range []string{"easy to undo", "explicitly asked", "destructive or hard to undo", "external systems", "elevated privileges", "credentials", "ambiguous", "without running it"} {
		if !strings.Contains(quickPrompt, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	for _, cmd := range []string{"mkdir", "git init", "rm ", "sudo", "git push", "git reset"} {
		if strings.Contains(quickPrompt, cmd) {
			t.Errorf("prompt hardcodes command %q", cmd)
		}
	}
}

func TestQuickShellReversibleLocalChangeRunsAutomatically(t *testing.T) {
	m, home := quickFixture(t, simpleResponseHandler(`{"command":"mkdir autodir","safe":true}`), simpleResponseHandler(`{"command":"","safe":false}`))
	out := postQuick(t, m, quickRequest{Mode: "natural", Text: "create folder autodir"})
	if len(out.Steps) != 1 || out.Pending != "" {
		t.Fatalf("%+v", out)
	}
	if _, err := os.Stat(filepath.Join(home, "autodir")); err != nil {
		t.Fatal(err)
	}
}
