package weave

import (
	"sort"
	"strings"
	"time"

	"github.com/mparrett/weft/internal/event"
)

// Lease and identity event kinds (docs/WEAVE.md §3).
const (
	KindLeaseTake    = "lease.take"
	KindLeaseRelease = "lease.release"
	KindAgentSeen    = "agent.seen"
	KindAgentAdopt   = "agent.adopt"
)

// StateDoing is an open item with no unmet wait and a live lease.
const StateDoing = "doing"

// DefaultTTL is how long a lease lasts without a renewal, and how recently an
// agent must have written to count as live. Short on purpose: an agent that
// dies mid-task should hand its item back within the hour, not the week.
const DefaultTTL = 30 * time.Minute

// Lease is who is doing an item, and until when.
type Lease struct {
	Holder  string
	At      time.Time
	Expires time.Time
	// Length is the lease as taken (or woken), before any renewal: the
	// measure of how much of it is left, since a renewal puts Expires about
	// one length out again.
	Length time.Duration
	// Woken marks a lease no event recorded: the item's last wait landed while
	// its last owner was live, so it went straight back to them (D6).
	Woken bool
}

type renewal struct{ at, expires time.Time }

// LeaseTTL is the lease length recorded when the item was registered: the
// length of a woken lease on it, and the window its owner must have written in
// to count as live.
func (it *Item) LeaseTTL() time.Duration { return it.ttl() }

func (it *Item) ttl() time.Duration {
	if it.TTL > 0 {
		return it.TTL
	}
	return DefaultTTL
}

// noteSeen records that an actor wrote at a moment. Kept sorted: `at` is a
// wall clock and file order does not promise it ascends.
func (s *State) noteSeen(actor string, at time.Time) {
	if actor == "" {
		return
	}
	ts := s.seen[actor]
	if n := len(ts); n == 0 || !at.Before(ts[n-1]) {
		s.seen[actor] = append(ts, at)
		return
	}
	i := sort.Search(len(ts), func(i int) bool { return ts[i].After(at) })
	ts = append(ts, time.Time{})
	copy(ts[i+1:], ts[i:])
	ts[i] = at
	s.seen[actor] = ts
}

func (s *State) noteRenewal(actor string, r renewal) {
	rs := s.renewals[actor]
	if n := len(rs); n == 0 || !r.at.Before(rs[n-1].at) {
		s.renewals[actor] = append(rs, r)
		return
	}
	i := sort.Search(len(rs), func(i int) bool { return rs[i].at.After(r.at) })
	rs = append(rs, renewal{})
	copy(rs[i+1:], rs[i:])
	rs[i] = r
	s.renewals[actor] = rs
}

// LastSeen returns the latest write by an actor at or before t.
func (s *State) LastSeen(actor string, t time.Time) (time.Time, bool) {
	ts := s.seen[actor]
	i := sort.Search(len(ts), func(i int) bool { return ts[i].After(t) })
	if i == 0 {
		return time.Time{}, false
	}
	return ts[i-1], true
}

// LiveAt reports whether an agent was live at t: it wrote within the window
// before it. There is no daemon and no process table to ask, so the log is
// the only evidence of life there is (D6).
func (s *State) LiveAt(actor string, t time.Time, window time.Duration) bool {
	last, ok := s.LastSeen(actor, t)
	return ok && t.Sub(last) < window
}

// IsUser reports whether an actor is a person rather than an agent session.
func IsUser(actor string) bool { return strings.HasPrefix(actor, "user:") }

// wakeTime is when an item's last wait landed: the latest moment a fact it was
// already waiting on became true. ok is false when a wait is unmet, or when
// nothing landed — the item has no waits, or every wait was added on a fact
// that was true already. Such an item was never held up, so it has nobody to
// go back to and is simply ready.
func (s *State) wakeTime(it *Item, now time.Time) (t time.Time, ok bool) {
	// A wait dropped while it was holding the item landed when it was dropped.
	if !it.released.IsZero() {
		t, ok = it.released, true
	}
	for i := range it.Waits {
		met, landed := s.landed(&it.Waits[i], now)
		if !landed {
			return time.Time{}, false
		}
		if !met.IsZero() && (!ok || met.After(t)) {
			t, ok = met, true
		}
	}
	return t, ok
}

// landed reports whether a wait has stopped holding its item by now, and
// when. The time is zero for a wait whose fact was already true when it was
// added: it never held the item, so it woke nothing.
func (s *State) landed(w *Wait, now time.Time) (time.Time, bool) {
	var met time.Time
	if w.Declined != nil {
		// A decline is a landing too: the wait stopped holding the item
		// then, whether or not the fact came true later.
		met = w.Declined.At
	} else if n := ParseFact(w.Fact); n.Kind == KindTime {
		if n.When.IsZero() || now.Before(n.When) {
			return time.Time{}, false
		}
		met = n.When
	} else if f := s.Facts[w.Fact]; f != nil {
		met = f.At
	} else {
		return time.Time{}, false
	}
	if met.Before(w.At) {
		return time.Time{}, true
	}
	return met, true
}

// LeaseOf returns the live lease on an item at now, or nil. Expiry is computed
// here, on read: nothing sweeps, and an expired lease is simply not returned
// (D2). An item with an unmet wait never has one.
func (s *State) LeaseOf(it *Item, now time.Time) *Lease {
	if l := s.lastLease(it, now); l != nil && l.Expires.After(now) {
		return l
	}
	return nil
}

// How a lease ended.
const (
	EndedExpired  = "expired"  // its time ran out with no renewal
	EndedReleased = "released" // the holder put it down, or a person freed it
	EndedWaiting  = "waiting"  // a wait was added while it was held (D2)
)

// LeaseEnd is how an item's last lease ended.
type LeaseEnd struct {
	Holder string
	How    string
	At     time.Time
	// By is who ended it, for a release or a wait; empty for an expiry.
	By string
}

// LeaseEnd returns how the item's last lease ended, or nil when it holds a
// live lease, was never held, or is closed. An event-ended lease (release,
// wait) was recorded by the fold; an expiry has no event, so it is the most
// recent lease, taken or woken, with its renewals, having run out by now.
func (s *State) LeaseEnd(it *Item, now time.Time) *LeaseEnd {
	if it.Mark != "" {
		return nil
	}
	if l := s.lastLease(it, now); l != nil {
		if l.Expires.After(now) {
			return nil
		}
		return &LeaseEnd{Holder: l.Holder, How: EndedExpired, At: l.Expires}
	}
	if it.ended != nil {
		e := *it.ended
		return &e
	}
	return nil
}

// noteEnd records how the item's lease ended as an event clears it: by that
// event if the lease was live, else by having run out earlier, which would
// be lost once the event clears the lease it is worked out from.
func (s *State) noteEnd(it *Item, at time.Time, how, by string) {
	l := s.lastLease(it, at)
	switch {
	case l == nil:
	case l.Expires.After(at):
		it.ended = &LeaseEnd{Holder: l.Holder, How: how, At: at, By: by}
	default:
		it.ended = &LeaseEnd{Holder: l.Holder, How: EndedExpired, At: l.Expires}
	}
}

// lastLease is the item's most recent lease as of now, taken or woken, with
// its renewals applied, whether or not it has run out.
func (s *State) lastLease(it *Item, now time.Time) *Lease {
	if it.Mark != "" || len(s.Unmet(it, now)) > 0 {
		return nil
	}
	l := it.lease
	if l == nil {
		// D6: the last wait landed, nobody has taken or released the item
		// since, and its last owner was live at that moment.
		t, ok := s.wakeTime(it, now)
		if !ok || !t.After(it.leaseEventAt) || it.Owner == "" || IsUser(it.Owner) || !s.LiveAt(it.Owner, t, it.ttl()) {
			return nil
		}
		l = &Lease{Holder: it.Owner, At: t, Expires: t.Add(it.ttl()), Woken: true}
	}
	out := *l
	// An adopted lease carries the length it was first taken with; its own
	// At and Expires only span what was left at the adoption.
	if out.Length == 0 {
		out.Length = l.Expires.Sub(l.At)
	}
	// Every renewal the holder wrote while the lease was live extends it, by
	// the lease's own length from the renewal. The expiry the renewal itself
	// recorded is the renewing caller's default TTL, which would turn a lease
	// taken with --ttl 2m into a 30-minute one on the holder's next call, and
	// make a lease's length depend on who happened to be configured how.
	rs := s.renewals[out.Holder]
	i := sort.Search(len(rs), func(i int) bool { return !rs[i].at.Before(out.At) })
	for ; i < len(rs) && !rs[i].at.After(out.Expires); i++ {
		if exp := rs[i].at.Add(out.Length); exp.After(out.Expires) {
			out.Expires = exp
		}
	}
	return &out
}

func (s *State) setOwner(it *Item, owner string) {
	if it.Owner == owner {
		return
	}
	it.Owner = owner
	if owner != "" { // an unowned item is nobody's to list
		s.owned[owner] = append(s.owned[owner], it.ID)
	}
}

// Actors returns every actor the log names as a writer or an owner, sorted.
// An owner counts though it may never have written: `register --for` names an
// agent before that agent's first command.
func (s *State) Actors() []string {
	set := map[string]bool{}
	for a := range s.seen {
		set[a] = true
	}
	for a := range s.owned {
		set[a] = true
	}
	out := make([]string, 0, len(set))
	for a := range set {
		if a != "" {
			out = append(out, a)
		}
	}
	sort.Strings(out)
	return out
}

// Queuer is whose an unowned item's waits are: its registrant, or the session
// that adopted it since (D7). It is empty for an item with an owner, whose
// waits are the owner's.
func (s *State) Queuer(it *Item) string {
	if it.Owner != "" {
		return ""
	}
	return it.queuer
}

// QueuedBy returns the open unowned items the actor queued (Queuer).
func (s *State) QueuedBy(actor string) []*Item {
	var out []*Item
	seen := map[string]bool{}
	// The index keeps ids an adoption or a take has since moved on; the
	// checks drop those, as OwnedBy's do.
	for _, id := range s.queued[actor] {
		if it := s.Items[id]; it != nil && it.Mark == "" && it.Owner == "" && it.queuer == actor && !seen[id] {
			seen[id] = true
			out = append(out, it)
		}
	}
	return out
}

// OwnedBy returns the open items whose last owner is the actor, in file order.
func (s *State) OwnedBy(actor string) []*Item {
	var out []*Item
	seen := map[string]bool{}
	for _, id := range s.owned[actor] {
		if it := s.Items[id]; it != nil && it.Owner == actor && it.Mark == "" && !seen[id] {
			seen[id] = true
			out = append(out, it)
		}
	}
	return out
}

func (s *State) applyLease(e event.Event, at time.Time) {
	switch e.Kind() {
	case KindLeaseTake:
		it := s.Items[e.Str("item")]
		if it == nil || it.Mark != "" {
			return
		}
		expires, err := time.Parse(time.RFC3339, e.Str("expires"))
		if err != nil {
			return
		}
		holder := e.Str("holder")
		it.lease = &Lease{Holder: holder, At: at, Expires: expires}
		it.leaseEventAt = at
		it.ended = nil
		s.setOwner(it, holder)
	case KindLeaseRelease:
		it := s.Items[e.Str("item")]
		if it == nil || it.Mark != "" {
			return
		}
		s.noteEnd(it, at, EndedReleased, e.Str("by"))
		it.lease = nil
		it.leaseEventAt = at
	case KindAgentSeen:
		if expires, err := time.Parse(time.RFC3339, e.Str("expires")); err == nil {
			s.noteRenewal(e.Str("by"), renewal{at: at, expires: expires})
		}
	case KindAgentAdopt:
		from, to := e.Str("from"), e.Str("to")
		if from == "" || to == "" || from == to {
			return
		}
		// A session that cleared its context is a new agent (D7). Adoption
		// hands it what the old one owned: live leases carry over with the
		// time they had left, and waiting items will wake to the new owner.
		// It also hands over what the old one queued unowned and nobody has
		// taken: like ownership, only items that exist at this point in the
		// log, so an adopted session that keeps registering keeps its own.
		// Walks the index, not every item: the fold must stay linear.
		for _, it := range s.QueuedBy(from) {
			it.queuer = to
			s.queued[to] = append(s.queued[to], it.ID)
		}
		for _, it := range s.OwnedBy(from) {
			if l := s.LeaseOf(it, at); l != nil {
				it.lease = &Lease{Holder: to, At: at, Expires: l.Expires, Length: l.Length}
				it.leaseEventAt = at
			}
			s.setOwner(it, to)
		}
	}
}

// LeaseTake builds an unsealed lease.take. expires is absolute, so staleness is
// a property of the record and not of the reader's configuration.
func LeaseTake(item, holder string, at, expires time.Time) event.Event {
	e := event.New(KindLeaseTake, holder, event.SourceAsserted, at)
	e["item"] = item
	e["holder"] = holder
	e["expires"] = expires.Format(time.RFC3339Nano)
	return e
}

// LeaseRelease builds an unsealed lease.release.
func LeaseRelease(item, actor string, at time.Time) event.Event {
	e := event.New(KindLeaseRelease, actor, event.SourceAsserted, at)
	e["item"] = item
	return e
}

// AgentSeen builds an unsealed agent.seen: the actor was here, and whatever
// leases it holds run until expires.
func AgentSeen(actor string, at, expires time.Time) event.Event {
	e := event.New(KindAgentSeen, actor, event.SourceAsserted, at)
	e["expires"] = expires.Format(time.RFC3339Nano)
	return e
}

// AgentAdopt builds an unsealed agent.adopt, asserted by the adopting agent.
func AgentAdopt(from, to string, at time.Time) event.Event {
	e := event.New(KindAgentAdopt, to, event.SourceAsserted, at)
	e["from"] = from
	e["to"] = to
	return e
}
