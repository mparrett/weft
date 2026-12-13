package weave

import (
	"sort"
	"time"
)

// Producer kinds: the three ways a fact can come true (D10).
const (
	ProducerItem    = "item"    // an open item makes it; its owner finishes it
	ProducerUser    = "user"    // it is a user's fact; that user asserts it
	ProducerAdapter = "adapter" // an adapter observes it
	ProducerClock   = "clock"   // a time: fact; nobody has to do anything
)

// Producer is someone, or something, that can make a fact true. Never stored:
// nothing in the log records a promise to assert (D10).
type Producer struct {
	Kind string
	// Who is the agent or user to talk to, or the adapter's name.
	Who string
	// Item is the open item that makes the fact, for ProducerItem.
	Item *Item
}

// Holder is who has an item's context right now: whoever is doing it, else its
// last owner, else, for an unowned item, whoever queued it.
func (s *State) Holder(it *Item, now time.Time) string {
	if l := s.LeaseOf(it, now); l != nil {
		return l.Holder
	}
	if it.Owner == "" {
		return it.queuer
	}
	return it.Owner
}

// Producers derives who can make a fact true, in a fixed order: open items
// that make it (file order), then its user, then an adapter, then the clock.
func (s *State) Producers(fact string, now time.Time) []Producer {
	var out []Producer
	for _, it := range s.Makers(fact) {
		who := s.Holder(it, now)
		if it.Owner == "" {
			// Whoever takes it finishes it, not whoever queued it.
			who = ""
		}
		out = append(out, Producer{Kind: ProducerItem, Who: who, Item: it})
	}
	switch n := ParseFact(fact); n.Kind {
	case KindUser:
		out = append(out, Producer{Kind: ProducerUser, Who: "user:" + n.Handle})
	case KindTime:
		out = append(out, Producer{Kind: ProducerClock, Who: "the clock"})
	default:
		if s.Adapter != nil {
			if name := s.Adapter(n); name != "" {
				out = append(out, Producer{Kind: ProducerAdapter, Who: name})
			}
		}
	}
	return out
}

// Pending is an unmet fact with the items waiting on it.
type Pending struct {
	Fact string
	// Waiters are the open items with an unmet wait on the fact, in file order.
	Waiters []*Item
	// Releases counts the waiters for which this is the only unmet wait:
	// making the fact true releases exactly these.
	Releases int
	// Since is when the oldest of those waits was added.
	Since time.Time
	// Observed is the last thing an adapter saw of the fact, nil if none looked.
	Observed *Observation
}

// Ask returns the question an item recorded for a fact, "" if none.
func (it *Item) Ask(fact string) string {
	for _, w := range it.Waits {
		if w.Fact == fact {
			return w.Ask
		}
	}
	return ""
}

// PendingFacts returns every unmet fact some open item waits on, in the order
// the facts were first waited on. One pass over the items.
func (s *State) PendingFacts(now time.Time) []*Pending {
	byFact := map[string]*Pending{}
	var out []*Pending
	for _, it := range s.Ordered() {
		if it.Mark != "" {
			continue
		}
		unmet := s.Unmet(it, now)
		for _, w := range unmet {
			p := byFact[w.Fact]
			if p == nil {
				p = &Pending{Fact: w.Fact, Since: w.At, Observed: s.Observed[w.Fact]}
				byFact[w.Fact] = p
				out = append(out, p)
			}
			p.Waiters = append(p.Waiters, it)
			if len(unmet) == 1 {
				p.Releases++
			}
			if w.At.Before(p.Since) {
				p.Since = w.At
			}
		}
	}
	return out
}

// PendingFact returns one fact's waiters, or an empty Pending.
func (s *State) PendingFact(fact string, now time.Time) *Pending {
	for _, p := range s.PendingFacts(now) {
		if p.Fact == fact {
			return p
		}
	}
	return &Pending{Fact: fact, Observed: s.Observed[fact]}
}

// WaitingOn returns the pending facts that are a user's to assert, ranked by
// how many items each would release, then by age, oldest first (D5). The rank
// is by releases rather than by waiters because that is what answering buys:
// an item with two other open questions does not move.
func (s *State) WaitingOn(handle string, now time.Time) []*Pending {
	var out []*Pending
	for _, p := range s.PendingFacts(now) {
		if n := ParseFact(p.Fact); n.Kind == KindUser && n.Handle == handle {
			out = append(out, p)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Releases != out[j].Releases {
			return out[i].Releases > out[j].Releases
		}
		return out[i].Since.Before(out[j].Since)
	})
	return out
}

// Orphans returns the pending facts nobody can make true: no open item makes
// them, they are no user's, no adapter watches them, and they are not the
// clock's. This is the guard against fact-name drift — a waiter that spelled
// its fact one way and a maker that spelled it another both look fine alone.
//
// A fact an adapter has seen go dead is an orphan too, unless an open item
// still makes it: the adapter is watching, but for something that cannot
// happen.
func (s *State) Orphans(now time.Time) []*Pending {
	var out []*Pending
	for _, p := range s.PendingFacts(now) {
		if len(s.Producers(p.Fact, now)) == 0 || (p.Observed != nil && p.Observed.Dead && len(s.Makers(p.Fact)) == 0) {
			out = append(out, p)
		}
	}
	return out
}
