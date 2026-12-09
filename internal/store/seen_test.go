package store

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mparrett/weft/internal/event"
)

// seenIn runs one MutateSeen that writes nothing and reports seen for each id.
func seenIn(t *testing.T, s *Store, ids ...string) []bool {
	t.Helper()
	var out []bool
	err := s.MutateSeen(func(_ func(func(event.Event) error) error, seen func(string) bool) ([]event.Event, error) {
		for _, id := range ids {
			out = append(out, seen(id))
		}
		return nil, nil
	})
	if err != nil {
		t.Fatalf("MutateSeen: %v", err)
	}
	return out
}

// seen is exact only because the transaction holds the whole log. An id at
// the head of a log longer than committedTail's first 64 KiB chunk is the one
// a tail-only read would miss, which a clock stepped backwards can collide with.
func TestSeenCoversTheWholeLog(t *testing.T) {
	s := testStore(t)
	first := mustNode(t, "the oldest node", "user:matt")
	if err := s.Append(first); err != nil {
		t.Fatal(err)
	}
	var filler []event.Event
	for i := range 1000 {
		filler = append(filler, mustNode(t, fmt.Sprintf("filler %d", i), "user:matt"))
	}
	if err := s.Append(filler...); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(s.Path()); err != nil || info.Size() < 128<<10 {
		t.Fatalf("log too short to prove anything: %v, %v", info, err)
	}
	fresh := strings.Repeat("ab", 32)
	if got := seenIn(t, s, first.ID(), fresh); !got[0] || got[1] {
		t.Errorf("seen(oldest)=%v seen(fresh)=%v, want true, false", got[0], got[1])
	}
}

// A match in any field counts: a ref.add carries its node's id in "node",
// and an id named there is taken whether or not its node.add is in the log.
func TestSeenMatchesAnyField(t *testing.T) {
	s := testStore(t)
	named := strings.Repeat("cd", 32)
	r := event.New(event.KindRefAdd, "user:matt", event.SourceAsserted, time.Now())
	r["node"] = named
	r["ref"] = "gh:acme/api#1"
	if err := r.Seal(); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(r); err != nil {
		t.Fatal(err)
	}
	if got := seenIn(t, s, named); !got[0] {
		t.Error("an id named only in a ref.add's node field was not seen")
	}
}

// seen reads bytes, not events, so a corrupt line cannot fail it.
func TestSeenOnACorruptLog(t *testing.T) {
	s := testStore(t)
	n := mustNode(t, "before corruption", "user:matt")
	if err := s.Append(n); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(s.Path())
	if err := os.WriteFile(s.Path(), append([]byte("garbage\n"), data...), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := seenIn(t, s, n.ID()); !got[0] {
		t.Error("seen missed an id on a log with a corrupt line")
	}
}
