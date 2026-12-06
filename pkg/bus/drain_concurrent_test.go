package bus

import (
	"sync"
	"testing"
	"time"
)

func TestLocalBus_ConcurrentDrain(t *testing.T) {
	b := NewLocalBus()
	defer b.Close()

	started := make(chan struct{})
	release := make(chan struct{})
	b.Subscribe(func(e ToolExecStarted) {
		close(started)
		<-release
	})

	b.Publish(ToolExecStarted{ToolCallID: "c1", ToolName: "bash"})
	<-started

	const callers = 4
	done := make(chan time.Duration, callers)
	var wg sync.WaitGroup
	wg.Add(callers)
	for range callers {
		go func() {
			defer wg.Done()
			start := time.Now()
			b.Drain(2 * time.Second)
			done <- time.Since(start)
		}()
	}

	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	close(done)

	for elapsed := range done {
		if elapsed >= time.Second {
			t.Fatalf("concurrent Drain stalled waiting for timeout: %v", elapsed)
		}
	}
}
