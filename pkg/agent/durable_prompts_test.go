package agent

import (
	"context"
	"errors"
	"testing"
)

// With durable prompts the user's prompt is saved before the request that
// carries it, once, and a failed save means no request. A For you snapshot
// alone still waits for nothing.
func TestDurablePromptsSaveBeforeInference(t *testing.T) {
	scene := &snapScene{text: "Q1"}
	ag, _ := newSnapAgent(t, scene, AgentConfig{}, simpleTextResponse("hi"), simpleTextResponse("again"))
	ag.SetDurablePrompts(true)
	if _, err := ag.Run(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	if len(scene.saves) != 1 || scene.saves[0] != 0 {
		t.Fatalf("acknowledged saves at provider calls %v, want [0]", scene.saves)
	}
	scene.set("Q2")
	if _, err := ag.Send(context.Background(), "next"); err != nil {
		t.Fatal(err)
	}
	if len(scene.saves) != 2 || scene.saves[1] != 1 {
		t.Fatalf("acknowledged saves at provider calls %v, want [0 1]", scene.saves)
	}

	scene = &snapScene{text: "Q1"}
	ag, _ = newSnapAgent(t, scene, AgentConfig{}, simpleTextResponse("hi"))
	ag.SetDurablePrompts(true)
	ag.SetProviderWaitSave(func(context.Context) error { return errors.New("disk full") })
	if _, err := ag.Run(context.Background(), "go"); !errors.Is(err, ErrAdmissionNotSaved) {
		t.Fatalf("err = %v, want ErrAdmissionNotSaved", err)
	}
	if scene.calls != 0 {
		t.Fatalf("%d provider calls with an unsaved prompt", scene.calls)
	}
}

// Without durable prompts (the CLI, subagents) or without a save installed,
// a prompt does not wait: nothing changes for them.
func TestPromptsWithoutDurabilityDoNotWait(t *testing.T) {
	scene := &snapScene{text: ""}
	ag, _ := newSnapAgent(t, scene, AgentConfig{}, simpleTextResponse("hi"))
	if _, err := ag.Run(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	if len(scene.saves) != 0 {
		t.Fatalf("acknowledged saves %v without durable prompts", scene.saves)
	}

	scene = &snapScene{text: ""}
	ag, _ = newSnapAgent(t, scene, AgentConfig{}, simpleTextResponse("hi"))
	ag.SetDurablePrompts(true)
	ag.SetProviderWaitSave(nil)
	if _, err := ag.Run(context.Background(), "go"); err != nil {
		t.Fatalf("durable prompts with nothing to save to: %v", err)
	}
}
