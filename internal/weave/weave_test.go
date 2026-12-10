package weave

import (
	"testing"
	"time"

	"github.com/mparrett/weft/internal/event"
)

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func sealed(t *testing.T, e event.Event) event.Event {
	t.Helper()
	if err := e.Seal(); err != nil {
		t.Fatal(err)
	}
	return e
}

func apply(t *testing.T, s *State, e event.Event) event.Event {
	t.Helper()
	if e.ID() == "" {
		sealed(t, e)
	}
	if err := s.Apply(e); err != nil {
		t.Fatal(err)
	}
	return e
}

// D1: state is derived, in a fixed precedence — a mark beats everything, an
// unmet wait beats ready.
func TestStateIsDerivedInPrecedenceOrder(t *testing.T) {
	s := New()
	add := func(title string, waits ...string) *Item {
		var ws []Wait
		for _, w := range waits {
			ws = append(ws, Wait{Fact: w})
		}
		e := apply(t, s, ItemAdd("acme/api", title, "agent:a", "", ws, nil, "agent:a", t0, time.Time{}))
		return s.Items[e.ID()]
	}
	ready := add("no waits")
	waiting := add("one unmet", "ci:green")
	met := add("one met", "ci:done")
	doneWhileWaiting := add("done with an unmet wait", "ci:green")
	cancelled := add("cancelled", "ci:green")
	apply(t, s, FactAssert("ci:done", "", "", "agent:a", t0))
	apply(t, s, ItemMark(KindItemDone, doneWhileWaiting.ID, "agent:a", t0))
	apply(t, s, ItemMark(KindItemCancel, cancelled.ID, "agent:a", t0))

	for _, c := range []struct {
		it   *Item
		want string
	}{
		{ready, StateReady},
		{waiting, StateWaiting},
		// Its wait landed while its owner was live, so it went straight back
		// to them (D6).
		{met, StateDoing},
		{doneWhileWaiting, StateDone},
		{cancelled, StateCancelled},
	} {
		if got := s.StateOf(c.it, t0); got != c.want {
			t.Errorf("%q: state %s, want %s", c.it.Title, got, c.want)
		}
	}
}

// D4: done asserts the item's makes; cancel asserts nothing; and the first
// mark stands, so a late cancel cannot disown facts a done already asserted.
func TestDoneAssertsMakesAndCancelDoesNot(t *testing.T) {
	s := New()
	a := apply(t, s, ItemAdd("n", "a", "x", "", nil, []string{"a:built"}, "x", t0, time.Time{}))
	b := apply(t, s, ItemAdd("n", "b", "x", "", nil, []string{"b:built"}, "x", t0, time.Time{}))
	w := apply(t, s, ItemAdd("n", "waiter", "x", "", []Wait{{Fact: "a:built"}}, nil, "x", t0, time.Time{}))

	apply(t, s, ItemMark(KindItemCancel, b.ID(), "x", t0))
	if s.Facts["b:built"] != nil {
		t.Error("cancel asserted the item's fact")
	}
	if got := s.StateOf(s.Items[w.ID()], t0); got != StateWaiting {
		t.Fatalf("waiter is %s before its fact lands", got)
	}
	apply(t, s, ItemMark(KindItemDone, a.ID(), "agent:finisher", t0.Add(time.Minute)))
	f := s.Facts["a:built"]
	if f == nil || f.Item != a.ID() || f.By != "agent:finisher" {
		t.Fatalf("done did not assert a:built with its provenance: %+v", f)
	}
	if got := s.StateOf(s.Items[w.ID()], t0.Add(time.Minute)); got != StateDoing {
		t.Errorf("waiter is %s after its fact landed, want doing for its live owner", got)
	}
	apply(t, s, ItemMark(KindItemCancel, a.ID(), "x", t0.Add(2*time.Minute)))
	if s.Items[a.ID()].Mark != StateDone || s.Facts["a:built"] == nil {
		t.Error("a later cancel overrode the done")
	}
}

// A time: fact turns true with no event, which is the reason state cannot be
// stored.
func TestTimeFactIsMetByTheClockAlone(t *testing.T) {
	s := New()
	e := apply(t, s, ItemAdd("n", "deferred", "x", "", []Wait{{Fact: "time:2026-03-02T00:00:00Z"}}, nil, "x", t0, time.Time{}))
	it := s.Items[e.ID()]
	if got := s.StateOf(it, t0); got != StateWaiting {
		t.Errorf("before the date: %s", got)
	}
	if got := s.StateOf(it, t0.Add(24*time.Hour)); got != StateReady {
		t.Errorf("after the date: %s", got)
	}
	// Asserting it changes nothing: the clock decides.
	apply(t, s, FactAssert("time:2026-03-02T00:00:00Z", "", "", "x", t0))
	if got := s.StateOf(it, t0); got != StateWaiting {
		t.Errorf("an assertion made a time: fact true early: %s", got)
	}
}

func TestFirstAssertionKeepsItsProvenance(t *testing.T) {
	s := New()
	apply(t, s, FactAssert("user:alex:ok", "alex", "", "claude:s1", t0))
	apply(t, s, FactAssert("user:alex:ok", "", "", "user:alex", t0.Add(time.Hour)))
	f := s.Facts["user:alex:ok"]
	if f.ForUser != "alex" || f.By != "claude:s1" || f.Source != event.SourceInferred {
		t.Errorf("first assertion's provenance was replaced: %+v", f)
	}
}

func TestParseFact(t *testing.T) {
	for _, c := range []struct {
		name string
		want FactName
	}{
		{"user:alex:approve-push", FactName{Kind: KindUser, Handle: "alex", Predicate: "approve-push"}},
		{"gh:o/r#212@b2:ci-green", FactName{Kind: KindWorld, Ref: "gh:o/r#212", Version: "b2", Predicate: "ci-green"}},
		{"pr:o/r#7:merged", FactName{Kind: KindWorld, Ref: "pr:o/r#7", Predicate: "merged"}},
		{"schema:v2-merged", FactName{Kind: KindPlain, Predicate: "schema:v2-merged"}},
		{"plain", FactName{Kind: KindPlain, Predicate: "plain"}},
	} {
		if got := ParseFact(c.name); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
	if n := ParseFact("time:2026-03-02"); n.Kind != KindTime || n.When.IsZero() {
		t.Errorf("time:2026-03-02 did not parse: %+v", n)
	}
}

func TestValidateFact(t *testing.T) {
	for _, bad := range []string{"", "has space", "tab\there", "user:alex", "user::x", "user:alex:", "time:tomorrow"} {
		if ValidateFact(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, ok := range []string{"ci:green", "user:alex:ok", "time:2026-03-02", "gh:o/r#1@abc:ci-green"} {
		if err := ValidateFact(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
}

func TestResolveByPrefix(t *testing.T) {
	s := New()
	a := apply(t, s, ItemAdd("n", "a", "x", "", nil, nil, "x", t0, time.Time{}))
	if it, err := s.Resolve(a.ID()[:9]); err != nil || it.ID != a.ID() {
		t.Fatalf("prefix did not resolve: %v", err)
	}
	if _, err := s.Resolve("zzzz"); err == nil {
		t.Error("unknown prefix resolved")
	}
}

// A decline is not an assertion. The fact stays not true, the waits that
// existed stop holding their items, and a later yes stands on its own.
func TestDecline(t *testing.T) {
	s := New()
	add := ItemAdd("n", "gated", "claude:a", "", []Wait{{Fact: "user:alex:ok"}, {Fact: "f:other"}}, nil, "claude:a", t0, time.Time{})
	apply(t, s, add)
	it := s.Items[add.ID()]

	apply(t, s, FactDecline("user:alex:ok", "", "not like this", "user:alex", t0.Add(time.Minute)))
	now := t0.Add(2 * time.Minute)
	if s.Met("user:alex:ok", now) || s.Facts["user:alex:ok"] != nil {
		t.Fatal("a decline made the fact true")
	}
	if d := s.Declined["user:alex:ok"]; d == nil || d.Text != "not like this" {
		t.Fatalf("decline not recorded: %+v", d)
	}
	if u := s.Unmet(it, now); len(u) != 1 || u[0].Fact != "f:other" {
		t.Fatalf("a declined wait still holds the item: %+v", u)
	}
	if d := s.Declines(it, now); len(d) != 1 || d[0].Declined.By != "user:alex" {
		t.Fatalf("declines: %+v", d)
	}
	if got := s.StateOf(it, now); got != StateWaiting {
		t.Fatalf("state %s with another wait unmet", got)
	}
	// The other wait lands: the item is no longer waiting, though one of its
	// facts is still not true.
	apply(t, s, FactAssert("f:other", "", "", "claude:b", t0.Add(3*time.Minute)))
	if got := s.StateOf(it, t0.Add(4*time.Minute)); got == StateWaiting {
		t.Fatal("still waiting after the decline and the other fact")
	}
	// A decline of a true fact changes nothing.
	apply(t, s, FactDecline("f:other", "", "too late", "claude:b", t0.Add(5*time.Minute)))
	if !s.Met("f:other", t0.Add(6*time.Minute)) || s.Declined["f:other"] != nil {
		t.Fatal("a decline took a true fact back")
	}
	// A yes after the no.
	apply(t, s, FactAssert("user:alex:ok", "", "fine", "user:alex", t0.Add(7*time.Minute)))
	now = t0.Add(8 * time.Minute)
	if !s.Met("user:alex:ok", now) || s.Declined["user:alex:ok"] != nil || len(s.Declines(it, now)) != 0 {
		t.Fatal("a yes after a no did not stand")
	}
	if s.Facts["user:alex:ok"].Answer != "fine" {
		t.Fatalf("answer text lost: %+v", s.Facts["user:alex:ok"])
	}
}
