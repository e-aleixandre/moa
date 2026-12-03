//go:build linux

package serve

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
)

// Review of #190 (RED). A save whose rename succeeded but whose directory
// sync failed returns an error, so the persister keeps the previous file's
// facts while the disk holds the new one. A header-only save that follows
// must not write fewer entries than the disk already holds.
//
// Injection: a directory with mode 0300 lets CreateTemp and Rename succeed but
// makes os.Open(dir) (for the directory fsync) fail with EACCES.
func TestReview190HeaderOnlySaveAfterAPublishedButFailedSave(t *testing.T) {
	for _, before := range []int{0, 1} {
		t.Run(fmt.Sprintf("turns-before=%d", before), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			mgr := newTestManager(t, ctx, newMockProvider(pricedResponse("an answer")))
			sess, err := mgr.CreateSession(CreateOpts{Title: "published", Model: "haiku"})
			if err != nil {
				t.Fatal(err)
			}
			id := sess.ID
			dir := sess.persister.store.Dir()
			sendTurns(t, mgr, sess, before)
			prev, _ := savedMessageCount(t, dir, id)

			if err := os.Chmod(dir, 0o300); err != nil {
				t.Fatal(err)
			}
			if _, _, _, err := mgr.Send(id, "turn after", nil, "", ""); err != nil {
				_ = os.Chmod(dir, 0o700)
				t.Fatal(err)
			}
			settleSaves(t, sess)
			if err := os.Chmod(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			onDisk, _ := savedMessageCount(t, dir, id)
			if onDisk <= prev {
				t.Skipf("injection did not publish the turn (%d → %d entries)", prev, onDisk)
			}

			if _, err := mgr.SetTitle(id, "renamed"); err != nil {
				t.Fatal(err)
			}
			if got, _ := savedMessageCount(t, dir, id); got < onDisk {
				t.Errorf("a rename dropped entries the file already held: %d → %d (a crash now loses the turn)", onDisk, got)
			}
			if err := mgr.CloseSession(id); err != nil {
				t.Fatal(err)
			}
			if got, title := savedMessageCount(t, dir, id); got != onDisk || title != "renamed" {
				t.Errorf("after close: %d entries titled %q, want %d titled renamed", got, title, onDisk)
			}
		})
	}
}

// Header-only saves racing with turns never shrink the file: every read of
// the disk sees at least as many entries as the previous read.
func TestReview190HeaderOnlySavesRacingTurnsNeverShrinkTheFile(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr := newTestManager(t, ctx, newMockProvider(pricedResponse("an answer")))
	sess, err := mgr.CreateSession(CreateOpts{Title: "race", Model: "haiku"})
	if err != nil {
		t.Fatal(err)
	}
	id := sess.ID
	dir := sess.persister.store.Dir()
	sendTurns(t, mgr, sess, 1)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			_, _ = mgr.SetTitle(id, fmt.Sprintf("title-%d", i))
			_ = sess.persister.recordOwnerDetached(i%2 == 0)
			_ = sess.persister.recordIdempotencyKey(fmt.Sprintf("k-%d", i))
		}
	}()
	shrunk := make(chan string, 1)
	go func() {
		defer wg.Done()
		max := 0
		for {
			select {
			case <-stop:
				return
			default:
			}
			got := sess.persister.store
			s, err := got.LoadReadOnly(id)
			if err != nil {
				continue
			}
			if n := len(s.Entries); n < max {
				select {
				case shrunk <- fmt.Sprintf("%d → %d", max, n):
				default:
				}
			} else {
				max = n
			}
		}
	}()
	for i := 0; i < 15; i++ {
		if _, _, _, err := mgr.Send(id, "turn", nil, "", ""); err != nil {
			t.Fatal(err)
		}
		settleSaves(t, sess)
	}
	close(stop)
	wg.Wait()
	select {
	case s := <-shrunk:
		t.Fatalf("the file lost entries while header-only saves raced turns: %s", s)
	default:
	}
	if err := mgr.CloseSession(id); err != nil {
		t.Fatal(err)
	}
	if got, _ := savedMessageCount(t, dir, id); got != 2+15*2 {
		t.Errorf("after close: %d entries, want %d", got, 2+15*2)
	}
}
