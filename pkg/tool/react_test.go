package tool

import (
	"context"
	"github.com/e-aleixandre/moa/pkg/core"
	"testing"
)

func TestReactResolvesTarget(t *testing.T) {
	tool := NewReact(func(id string) string {
		switch id {
		case "":
			return "latest"
		case "first":
			return id
		}
		return ""
	})
	for _, tc := range []struct{ id, emoji, want string }{{"", "❤️", "latest"}, {"first", "👍", "first"}, {"unknown", "👍", ""}, {"first", "", ""}} {
		args := map[string]any{"emoji": tc.emoji}
		if tc.id != "" {
			args["message_id"] = tc.id
		}
		result, err := tool.Execute(context.Background(), args, nil)
		if err != nil || result.IsError != (tc.want == "") {
			t.Fatalf("%+v: %v %v", tc, result, err)
		}
		if tc.want != "" {
			r := core.ReactionFromCustom(result.Custom)
			if r == nil || r.Target != tc.want || r.From != "assistant" || r.Emoji != tc.emoji {
				t.Fatalf("%+v: %+v", tc, r)
			}
		}
	}
}
