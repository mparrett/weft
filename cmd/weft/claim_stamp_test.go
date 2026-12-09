package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mparrett/weft/internal/event"
	"github.com/mparrett/weft/internal/store"
)

// stampAfterLock runs a weft command while the test holds the store lock, and
// returns the `at` of the event it wrote and the moment the lock was let go.
// A command that stamps before taking the lock writes an `at` earlier than
// that moment, and so can share a clock reading with a writer that committed
// while it waited.
func stampAfterLock(t *testing.T, dir, kind string, args ...string) (at, unlocked time.Time) {
	t.Helper()
	s, err := store.Open()
	if err != nil {
		t.Fatal(err)
	}
	locked, release, done := make(chan struct{}), make(chan struct{}), make(chan int)
	go func() {
		_ = s.Mutate(func(func(func(event.Event) error) error) ([]event.Event, error) {
			close(locked)
			<-release
			return nil, nil
		})
	}()
	<-locked
	go func() {
		var stdout, stderr bytes.Buffer
		done <- run(args, &stdout, &stderr)
	}()
	// Long enough for the command to reach the lock. Too short only lets the
	// unfixed code pass; it cannot fail the fixed code.
	time.Sleep(100 * time.Millisecond)
	unlocked = time.Now()
	close(release)
	if code := <-done; code != exitOK {
		t.Fatalf("%v: exit %d", args, code)
	}

	lines := strings.Split(strings.TrimSpace(logText(t, dir)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		var rec struct{ Ev, At string }
		if err := json.Unmarshal([]byte(lines[i]), &rec); err != nil {
			t.Fatal(err)
		}
		if rec.Ev == kind {
			if at, err = time.Parse(time.RFC3339Nano, rec.At); err != nil {
				t.Fatal(err)
			}
			return at, unlocked
		}
	}
	t.Fatalf("no %s in the log", kind)
	return
}

func TestClaimAndReleaseStampUnderTheLock(t *testing.T) {
	dir := scratch(t)
	id := addNode(t, "claimed work", "task")

	if at, unlocked := stampAfterLock(t, dir, event.KindClaimAdd, "claim", id); at.Before(unlocked) {
		t.Errorf("claim stamped %v, before the lock was free at %v", at, unlocked)
	}
	if at, unlocked := stampAfterLock(t, dir, event.KindClaimRelease, "release", id); at.Before(unlocked) {
		t.Errorf("release stamped %v, before the lock was free at %v", at, unlocked)
	}
}
