package weave

import (
	"fmt"
	"math/rand"
	"testing"
	"time"

	"github.com/mparrett/weft/internal/event"
)

// D2: an item never has an unmet wait and a live lease at once, and a closed
// item has no lease. Checked over random event sequences — including ones no
// CLI would write, such as a take on a waiting item — and at several reading
// times, because the fold has to hold the invariant for any log it is handed.
func TestNoLeaseWithAnUnmetWait(t *testing.T) {
	actors := []string{"claude:a", "claude:b", "user:alex"}
	facts := []string{"f:1", "f:2", "user:alex:ok", "time:2026-03-01T13:00:00Z"}
	for seed := int64(0); seed < 200; seed++ {
		rng := rand.New(rand.NewSource(seed))
		s := New()
		var ids []string
		at := t0
		pick := func(xs []string) string { return xs[rng.Intn(len(xs))] }
		for step := 0; step < 60; step++ {
			at = at.Add(time.Duration(rng.Intn(600)) * time.Second)
			by := pick(actors)
			var e event.Event
			switch op := rng.Intn(11); {
			case op == 0 || len(ids) == 0:
				var waits []Wait
				for i := rng.Intn(3); i > 0; i-- {
					waits = append(waits, Wait{Fact: pick(facts)})
				}
				var lease time.Time
				if rng.Intn(4) == 0 {
					lease = at.Add(DefaultTTL)
				}
				e = ItemAdd("n", fmt.Sprint("item ", step), by, "", waits, []string{"f:1"}, by, at, lease)
			case op == 1:
				e = ItemWait(pick(ids), Wait{Fact: pick(facts)}, by, at)
			case op == 2:
				e = FactAssert(pick(facts), "", "", by, at)
			case op == 3:
				e = LeaseTake(pick(ids), by, at, at.Add(DefaultTTL))
			case op == 4:
				e = LeaseRelease(pick(ids), by, at)
			case op == 5:
				e = AgentSeen(by, at, at.Add(DefaultTTL))
			case op == 6:
				e = AgentAdopt(pick(actors), by, at)
			case op == 7:
				e = ItemMark(KindItemDone, pick(ids), by, at)
			case op == 9:
				e = FactDecline(pick(facts), "", "no", by, at)
			case op == 10:
				e = ItemUnwait(pick(ids), pick(facts), by, at)
			default:
				e = ItemMark(KindItemCancel, pick(ids), by, at)
			}
			if err := e.Seal(); err != nil {
				t.Fatal(err)
			}
			if err := s.Apply(e); err != nil {
				t.Fatal(err)
			}
			if e.Kind() == KindItemAdd {
				ids = append(ids, e.ID())
			}
			for _, now := range []time.Time{at, at.Add(10 * time.Minute), at.Add(3 * time.Hour)} {
				for _, it := range s.Ordered() {
					l := s.LeaseOf(it, now)
					state := s.StateOf(it, now)
					if l != nil && (len(s.Unmet(it, now)) > 0 || it.Mark != "") {
						t.Fatalf("seed %d step %d: %q has a live lease while %s", seed, step, it.Title, state)
					}
					if (state == StateDoing) != (l != nil) {
						t.Fatalf("seed %d step %d: %q is %s with lease %v", seed, step, it.Title, state, l)
					}
					// A decline never makes anything true, and a declined wait
					// is never also one that holds the item.
					for _, w := range s.Declines(it, now) {
						if s.Met(w.Fact, now) {
							t.Fatalf("seed %d step %d: %q has a declined wait on a true fact", seed, step, it.Title)
						}
						for _, u := range s.Unmet(it, now) {
							if u.Fact == w.Fact {
								t.Fatalf("seed %d step %d: %q both waits on and was declined %s", seed, step, it.Title, w.Fact)
							}
						}
					}
					if l != nil && !l.Expires.After(now) {
						t.Fatalf("seed %d step %d: %q returned an expired lease", seed, step, it.Title)
					}
				}
			}
		}
	}
}

// Renewals extend only a lease that was live when they were written: a holder
// that comes back after its lease lapsed does not get the item back for free.
func TestALateRenewalDoesNotReviveALease(t *testing.T) {
	s := New()
	add := apply(t, s, ItemAdd("n", "x", "claude:a", "", nil, nil, "claude:a", t0, time.Time{}))
	it := s.Items[add.ID()]
	apply(t, s, LeaseTake(it.ID, "claude:a", t0, t0.Add(30*time.Minute)))
	apply(t, s, AgentSeen("claude:a", t0.Add(45*time.Minute), t0.Add(75*time.Minute)))
	if l := s.LeaseOf(it, t0.Add(50*time.Minute)); l != nil {
		t.Errorf("a renewal written after expiry revived the lease: %+v", l)
	}
	// One written in time chains: 0→30, renewed at 20 to 50, renewed at 45 to 75.
	apply(t, s, AgentSeen("claude:a", t0.Add(20*time.Minute), t0.Add(50*time.Minute)))
	if l := s.LeaseOf(it, t0.Add(60*time.Minute)); l == nil || !l.Expires.Equal(t0.Add(75*time.Minute)) {
		t.Errorf("renewals did not chain: %+v", l)
	}
}

// Liveness reads the wall clock on each event, and file order does not promise
// those ascend.
func TestLivenessToleratesOutOfOrderClocks(t *testing.T) {
	s := New()
	apply(t, s, FactAssert("f:late", "", "", "claude:a", t0.Add(time.Hour)))
	apply(t, s, FactAssert("f:early", "", "", "claude:a", t0))
	if !s.LiveAt("claude:a", t0.Add(10*time.Minute), DefaultTTL) {
		t.Error("an earlier write that came later in the file was not found")
	}
	if s.LiveAt("claude:a", t0.Add(45*time.Minute), DefaultTTL) {
		t.Error("live 45m after its only write before then")
	}
}
