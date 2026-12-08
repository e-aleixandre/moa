package friction

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestToolIsDeferrable(t *testing.T) {
	if tl := NewTool(""); !tl.Deferrable || tl.Name != "report_friction" {
		t.Fatalf("tool = %+v, want deferrable report_friction", tl.Name)
	}
}

func TestConcurrentAppendsAreWholeLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "friction.jsonl")
	tl := NewTool(path)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := tl.Execute(context.Background(), map[string]any{
				"category": "broken_env", "summary": "s", "detail": strings.Repeat("x", 1400),
			}, nil)
			if err != nil || res.IsError {
				t.Errorf("execute: %v %+v", err, res)
			}
		}()
	}
	wg.Wait()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	n := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		n++
		if !strings.HasPrefix(sc.Text(), "{") || !strings.HasSuffix(sc.Text(), "}") {
			t.Fatalf("torn line: %q", sc.Text())
		}
	}
	if n != 50 {
		t.Fatalf("lines = %d, want 50", n)
	}
}

func TestRedactsAndCaps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f.jsonl")
	secret := "sk-ant-api03-" + strings.Repeat("A", 40)
	if err := Append(path, "auth_error", "key "+secret+"\nnext", strings.Repeat("é", 5000)+secret); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), secret) {
		t.Fatalf("secret written: %s", b)
	}
	if len(b) > maxLineBytes+1 || strings.Count(string(b), "\n") != 1 {
		t.Fatalf("line size %d / newlines %d", len(b), strings.Count(string(b), "\n"))
	}
}

func TestValidationAndFileCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f.jsonl")
	if Append(path, "bogus", "s", "") == nil {
		t.Fatal("bad category accepted")
	}
	if Append(path, "other", "  ", "") == nil {
		t.Fatal("empty summary accepted")
	}
	if err := os.WriteFile(path, make([]byte, MaxFileBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	if Append(path, "other", "s", "") == nil {
		t.Fatal("append past file cap")
	}
}
