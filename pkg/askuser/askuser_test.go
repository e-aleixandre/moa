package askuser

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestAskUser_SingleQuestion(t *testing.T) {
	bridge := NewBridge()
	tool := NewTool(bridge)

	go func() {
		p := <-bridge.Prompts()
		if len(p.Questions) != 1 {
			t.Errorf("expected 1 question, got %d", len(p.Questions))
		}
		if p.Questions[0].Text != "What color?" {
			t.Errorf("question: got %q", p.Questions[0].Text)
		}
		p.Response <- Reply{Answers: []string{"blue"}}
	}()

	result, err := tool.Execute(context.Background(), map[string]any{
		"questions": []any{
			map[string]any{"question": "What color?"},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("unexpected error: %v", result.Content)
	}
	if result.Content[0].Text != "blue" {
		t.Errorf("answer: got %q, want %q", result.Content[0].Text, "blue")
	}
}

func TestAskUser_MultipleQuestions(t *testing.T) {
	bridge := NewBridge()
	tool := NewTool(bridge)

	go func() {
		p := <-bridge.Prompts()
		if len(p.Questions) != 2 {
			t.Errorf("expected 2 questions, got %d", len(p.Questions))
		}
		p.Response <- Reply{Answers: []string{"PostgreSQL", "5432"}}
	}()

	result, err := tool.Execute(context.Background(), map[string]any{
		"questions": []any{
			map[string]any{
				"question": "What database?",
				"options":  []any{"PostgreSQL", "MySQL", "SQLite"},
			},
			map[string]any{
				"question": "What port?",
			},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("unexpected error: %v", result.Content)
	}
	text := result.Content[0].Text
	if !strings.Contains(text, "PostgreSQL") || !strings.Contains(text, "5432") {
		t.Errorf("expected both answers in result, got: %s", text)
	}
}

func TestAskUser_WithOptions(t *testing.T) {
	bridge := NewBridge()
	tool := NewTool(bridge)

	go func() {
		p := <-bridge.Prompts()
		q := p.Questions[0]
		if len(q.Options) != 3 {
			t.Errorf("expected 3 options, got %d", len(q.Options))
		}
		p.Response <- Reply{Answers: []string{"MySQL"}}
	}()

	result, err := tool.Execute(context.Background(), map[string]any{
		"questions": []any{
			map[string]any{
				"question": "Database?",
				"options":  []any{"PostgreSQL", "MySQL", "SQLite"},
			},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Content[0].Text != "MySQL" {
		t.Errorf("got %q, want %q", result.Content[0].Text, "MySQL")
	}
}

func TestAskUser_EmptyQuestions(t *testing.T) {
	bridge := NewBridge()
	tool := NewTool(bridge)

	result, err := tool.Execute(context.Background(), map[string]any{
		"questions": []any{},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatal("expected error for empty questions array")
	}
}

func TestAskUser_MissingQuestions(t *testing.T) {
	bridge := NewBridge()
	tool := NewTool(bridge)

	result, err := tool.Execute(context.Background(), map[string]any{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatal("expected error for missing questions")
	}
}

func TestAskUser_EmptyQuestionText(t *testing.T) {
	bridge := NewBridge()
	tool := NewTool(bridge)

	result, err := tool.Execute(context.Background(), map[string]any{
		"questions": []any{
			map[string]any{"question": ""},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatal("expected error for empty question text")
	}
}

// A batch bigger than MaxQuestions is rejected where the prompt is created, so
// it can never reach a UI (or the Automation API's 32-answer cap) unanswerable.
func TestAskUser_TooManyQuestions(t *testing.T) {
	bridge := NewBridge()
	tool := NewTool(bridge)

	questions := make([]any, MaxQuestions+1)
	for i := range questions {
		questions[i] = map[string]any{"question": "q"}
	}
	result, err := tool.Execute(context.Background(), map[string]any{"questions": questions}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatal("expected error for too many questions")
	}
	if !strings.Contains(result.Content[0].Text, "too many questions") {
		t.Fatalf("error = %q, want it to mention the cap", result.Content[0].Text)
	}
}

// Exactly MaxQuestions still works: the cap is inclusive.
func TestAskUser_MaxQuestionsAccepted(t *testing.T) {
	bridge := NewBridge()
	tool := NewTool(bridge)

	questions := make([]any, MaxQuestions)
	answers := make([]string, MaxQuestions)
	for i := range questions {
		questions[i] = map[string]any{"question": "q"}
		answers[i] = "a"
	}
	go func() {
		p := <-bridge.Prompts()
		p.Response <- Reply{Answers: answers}
	}()
	result, err := tool.Execute(context.Background(), map[string]any{"questions": questions}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("unexpected error: %v", result.Content)
	}
}

func TestAskUser_OversizedTextRejected(t *testing.T) {
	bridge := NewBridge()
	tool := NewTool(bridge)

	tests := []struct {
		name   string
		params map[string]any
	}{
		{"question text", map[string]any{"questions": []any{
			map[string]any{"question": strings.Repeat("x", MaxQuestionBytes+1)},
		}}},
		{"option text", map[string]any{"questions": []any{
			map[string]any{"question": "q", "options": []any{strings.Repeat("x", MaxOptionBytes+1)}},
		}}},
		{"too many options", map[string]any{"questions": []any{
			map[string]any{"question": "q", "options": make([]any, MaxOptions+1)},
		}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := tool.Execute(context.Background(), tt.params, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !result.IsError {
				t.Fatal("expected an error result")
			}
		})
	}
}

func TestAskUser_CancelledBeforeSend(t *testing.T) {
	bridge := NewBridge()
	tool := NewTool(bridge)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result, err := tool.Execute(ctx, map[string]any{
		"questions": []any{map[string]any{"question": "hello?"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatal("expected error for cancelled context")
	}
	if result.Custom["rejected"] == true || result.Content[0].Text != "Error: cancelled" {
		t.Errorf("Stop before send must not become a denial: %+v", result)
	}
}

func TestAskUser_CancelledWhileWaiting(t *testing.T) {
	bridge := NewBridge()
	tool := NewTool(bridge)

	ctx, cancel := context.WithCancel(context.Background())

	go func() {
		<-bridge.Prompts()
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()

	result, err := tool.Execute(ctx, map[string]any{
		"questions": []any{map[string]any{"question": "hello?"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatal("expected error for cancelled context")
	}
	if result.Custom["rejected"] == true || !strings.Contains(result.Content[0].Text, "the user stopped this run") {
		t.Errorf("Stop while waiting must retain its distinct result: %+v", result)
	}
}

func TestAskUser_NegativeAndSkipAnswersAreNotDenials(t *testing.T) {
	for _, answer := range []string{"No", "(skipped)", "The user denied the request"} {
		t.Run(answer, func(t *testing.T) {
			bridge := NewBridge()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			go func() {
				select {
				case prompt := <-bridge.Prompts():
					prompt.Response <- Reply{Answers: []string{answer}, Responder: Responder{Kind: ResponderUser}}
				case <-ctx.Done():
				}
			}()
			res, err := NewTool(bridge).Execute(ctx, map[string]any{"questions": []any{map[string]any{"question": "Proceed?"}}}, nil)
			if err != nil || res.IsError || res.Custom["rejected"] == true || res.Content[0].Text != answer {
				t.Errorf("ordinary answer must not be parsed as denial: result=%+v error=%v", res, err)
			}
		})
	}
}

func TestFormatAnswers_Single(t *testing.T) {
	questions := []Question{{Text: "Color?"}}
	result := formatAnswers(questions, Reply{Answers: []string{"blue"}})
	if result.Content[0].Text != "blue" {
		t.Errorf("got %q", result.Content[0].Text)
	}
}

func TestFormatAnswers_Multiple(t *testing.T) {
	questions := []Question{
		{Text: "DB?"},
		{Text: "Port?"},
	}
	result := formatAnswers(questions, Reply{Answers: []string{"pg", "5432"}})
	text := result.Content[0].Text
	if !strings.Contains(text, "Q: DB?") || !strings.Contains(text, "A: pg") {
		t.Errorf("unexpected format: %s", text)
	}
	if !strings.Contains(text, "Q: Port?") || !strings.Contains(text, "A: 5432") {
		t.Errorf("unexpected format: %s", text)
	}
}

func TestFormatAnswers_ShortSlice(t *testing.T) {
	// An aborted prompt can resolve with fewer answers than questions (or none).
	// formatAnswers must render blanks instead of panicking on an out-of-range index.
	questions := []Question{{Text: "DB?"}, {Text: "Port?"}}
	result := formatAnswers(questions, Reply{Answers: nil})
	text := result.Content[0].Text
	if !strings.Contains(text, "Q: DB?\nA: ") || !strings.Contains(text, "Q: Port?\nA: ") {
		t.Errorf("expected blank answers, got %q", text)
	}
	// Single-question path with no answers must not panic either.
	if got := formatAnswers([]Question{{Text: "x"}}, Reply{Answers: nil}).Content[0].Text; got != "" {
		t.Errorf("single-question empty answers = %q, want \"\"", got)
	}
}

func TestAskUser_MultipleFlagReachesPromptAndAnswerPassesThrough(t *testing.T) {
	bridge := NewBridge()
	tool := NewTool(bridge)

	go func() {
		p := <-bridge.Prompts()
		if !p.Questions[0].Multiple || p.Questions[1].Multiple || p.Questions[2].Multiple {
			t.Errorf("Multiple flags = %v %v %v, want true false false",
				p.Questions[0].Multiple, p.Questions[1].Multiple, p.Questions[2].Multiple)
		}
		p.Response <- Reply{Answers: []string{"A; C; because", "x", "y"}}
	}()

	result, err := tool.Execute(context.Background(), map[string]any{
		"questions": []any{
			map[string]any{"question": "Which?", "options": []any{"A", "B", "C", "D"}, "multiple": true},
			map[string]any{"question": "One?", "options": []any{"x", "y"}},
			// multiple without options is meaningless: ignored, not an error.
			map[string]any{"question": "Free?", "multiple": true},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Content[0].Text; !strings.Contains(got, "A: A; C; because") {
		t.Errorf("result = %q", got)
	}
}

func askOnce(t *testing.T, questions []any, reply Reply) (text string, custom map[string]any) {
	t.Helper()
	bridge := NewBridge()
	tool := NewTool(bridge)
	go func() {
		p := <-bridge.Prompts()
		p.Response <- reply
	}()
	result, err := tool.Execute(context.Background(), map[string]any{"questions": questions}, nil)
	if err != nil || result.IsError {
		t.Fatalf("execute: %v %v", err, result.Content)
	}
	return result.Content[0].Text, result.Custom
}

// The user's own answers reach the model byte for byte as before; only the
// recorded result learns who answered.
func TestAskUser_UserAnswerUnchangedButRecorded(t *testing.T) {
	text, custom := askOnce(t, []any{map[string]any{"question": "Color?"}},
		Reply{Answers: []string{"blue"}, Responder: Responder{Kind: ResponderUser, Via: "device:abc"}})
	if text != "blue" {
		t.Fatalf("text = %q, want the bare answer", text)
	}
	got, _ := custom[CustomKey].(Responder)
	if got.Kind != ResponderUser || got.Via != "device:abc" {
		t.Fatalf("custom[%s] = %#v", CustomKey, custom[CustomKey])
	}
}

// An answer the user did not give says so in the text the model reads, so it
// never reports the owner's decision as the user's.
func TestAskUser_OwnerAnswerIsAttributedInTheResult(t *testing.T) {
	text, custom := askOnce(t, []any{map[string]any{"question": "Deploy?"}},
		Reply{Answers: []string{"no"}, Responder: Responder{Kind: ResponderOwner, ID: "o1", Name: `Se"re]na`}})
	want := "[Answered by the owner agent \"Serena\" on the user's behalf, not by the user]\nno"
	if text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
	if got, _ := custom[CustomKey].(Responder); got.Kind != ResponderOwner || got.ID != "o1" {
		t.Fatalf("custom = %#v", custom)
	}
}

func TestAskUser_AutomationAnswerIsAttributed(t *testing.T) {
	text, _ := askOnce(t, []any{map[string]any{"question": "A?"}, map[string]any{"question": "B?"}},
		Reply{Answers: []string{"1", "2"}, Responder: Responder{Kind: ResponderAutomation}})
	if !strings.HasPrefix(text, "[Answered by an automation on the user's behalf, not by the user]\nQ: A?\nA: 1") {
		t.Fatalf("text = %q", text)
	}
}

// A resolver that does not say who it is leaves no record: unknown, as in
// sessions saved before the field existed.
func TestAskUser_UnknownResponderLeavesNoRecord(t *testing.T) {
	text, custom := askOnce(t, []any{map[string]any{"question": "A?"}}, Reply{Answers: []string{"x"}})
	if text != "x" || custom != nil {
		t.Fatalf("text=%q custom=%#v", text, custom)
	}
}

// A relayed answer names the question that was answered and who did, and never
// reads as the user answering this one.
func TestRelayedLabel(t *testing.T) {
	for by, who := range map[string]string{ResponderUser: "the user answered another one", ResponderVoice: "a voice relay (not a tap", "": "an unidentified responder"} {
		got := Responder{Kind: ResponderRelayed, ID: "q_raised", By: by}.RelayedLabel()
		if !strings.HasPrefix(got, "nobody answered this question itself") || !strings.Contains(got, who) || !strings.Contains(got, "q_raised") {
			t.Errorf("by %q = %q", by, got)
		}
	}
}
