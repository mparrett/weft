// Package weave folds a weave log into items and facts (docs/WEAVE.md).
//
// It shares weft's event envelope and store protocol and nothing else: the log
// is weave's own, and no weft event kind is read here.
package weave

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mparrett/weft/internal/event"
)

// Event kinds (docs/WEAVE.md §3).
const (
	KindItemAdd    = "item.add"
	KindItemWait   = "item.wait"
	KindItemDone   = "item.done"
	KindItemCancel = "item.cancel"
	KindFactAssert = "fact.assert"
	// KindFactObserve records what an adapter saw of a fact (D11).
	KindFactObserve = "fact.observe"
)

// Item states. None is stored: each is derived from the log and the clock at
// the moment of the read, because a `time:` fact turns true with no write
// (docs/WEAVE.md D1).
const (
	StateDone      = "done"
	StateCancelled = "cancelled"
	StateWaiting   = "waiting"
	StateReady     = "ready"
)

// Wait is one fact an item waits on, with the question to put to whoever can
// make it true.
type Wait struct {
	Fact string
	Ask  string
	At   time.Time
	By   string
}

// Item is a unit of work with at most one owner at a time.
type Item struct {
	ID         string
	NS         string
	Title      string
	Workstream string
	// Owner is the last owner: whoever the item was registered for, until
	// someone takes it. It outlives the lease, which is how an expired or
	// waiting item remembers who had its context (D2).
	Owner  string
	By     string
	Source string
	At     time.Time
	Waits  []Wait
	Makes  []string

	// Mark is StateDone or StateCancelled once the item is closed, else "".
	Mark   string
	MarkAt time.Time
	MarkBy string

	// TTL is the lease length the registrant was configured with, carried in
	// the item.add. A woken lease (D6) has no event of its own, so this is
	// where its length and its liveness window come from: from the log, and
	// so the same for every reader. Zero means DefaultTTL.
	TTL time.Duration

	// lease is the last lease an event recorded, live or not; LeaseOf decides.
	// leaseEventAt is when a take or release last touched the item, and a wake
	// (D6) only counts if it came after.
	lease        *Lease
	leaseEventAt time.Time
	// ended is how the last lease ended when an event ended it (a release,
	// or a wait added while it was held); a new lease clears it. An expiry
	// has no event, so LeaseEnd works that one out at read time.
	ended *LeaseEnd
}

// Fact is a settled fact: who made it true, when, and how they knew.
type Fact struct {
	Name   string
	At     time.Time
	By     string
	Source string
	// ForUser is the handle whose `user:` fact this is when someone other than
	// that user asserted it (D4 amendment). Every rendering of the fact has to
	// carry it: an approval relayed by an agent is not an approval typed by the
	// user, and the two read identically without the marker.
	ForUser string
	// Item is the item whose completion asserted the fact, "" for `wv assert`.
	Item string
	// Adapter is the adapter that observed the fact true, "" if a person or an
	// item settled it. By is then whoever happened to be reading.
	Adapter string
}

// Observation is the last thing an adapter saw of a fact: a dated cache of
// what upstream said, never authority over anything but the fact it names.
type Observation struct {
	Fact    string
	Adapter string
	Met     bool
	// Dead means the fact can no longer come true as named: the pull request
	// closed unmerged, or its head moved past the pinned version. Its waiters
	// are waiting on nothing, which is what `wv orphans` is for.
	Dead   bool
	Detail string
	At     time.Time
	By     string
}

// State is the fold of a weave log.
type State struct {
	Items map[string]*Item
	Facts map[string]*Fact
	// Adapter names the adapter that watches a fact, "" for none. Set by the
	// caller; nil means no adapters, and then a world fact with no maker is an
	// orphan.
	Adapter func(FactName) string
	// Observed is the latest observation of each fact an adapter has checked.
	Observed map[string]*Observation

	order    []string
	seen     map[string][]time.Time
	renewals map[string][]renewal
	owned    map[string][]string
}

// New returns an empty state.
func New() *State {
	return &State{
		Items: map[string]*Item{}, Facts: map[string]*Fact{}, Observed: map[string]*Observation{},
		seen: map[string][]time.Time{}, renewals: map[string][]renewal{}, owned: map[string][]string{},
	}
}

// Apply folds one event. Unknown kinds and events naming unknown items are
// ignored rather than rejected: the log outlives the reader's version.
func (s *State) Apply(e event.Event) error {
	at, _ := time.Parse(time.RFC3339, e.Str("at"))
	s.noteSeen(e.Str("by"), at)
	switch e.Kind() {
	case KindItemAdd:
		it := &Item{
			ID: e.ID(), NS: e.Str("ns"), Title: e.Str("title"),
			Workstream: e.Str("workstream"),
			By:         e.Str("by"), Source: e.Str("source"), At: at,
		}
		if secs, ok := e.Int("ttl"); ok && secs > 0 {
			it.TTL = time.Duration(secs) * time.Second
		}
		s.Items[it.ID] = it
		s.setOwner(it, e.Str("owner"))
		// register --take: the lease rides in the item.add, so there is no
		// moment at which the item exists and is up for grabs.
		if expires, err := time.Parse(time.RFC3339, e.Str("lease_expires")); err == nil {
			it.lease = &Lease{Holder: it.Owner, At: at, Expires: expires}
			it.leaseEventAt = at
			it.ended = nil
		}
		if ws, ok := e["waits"].([]any); ok {
			for _, w := range ws {
				m, ok := w.(map[string]any)
				if !ok {
					continue
				}
				fact, _ := m["fact"].(string)
				ask, _ := m["ask"].(string)
				it.addWait(Wait{Fact: fact, Ask: ask, At: at, By: it.By})
			}
		}
		if ms, ok := e["makes"].([]any); ok {
			for _, m := range ms {
				if f, ok := m.(string); ok && f != "" {
					it.Makes = append(it.Makes, f)
				}
			}
		}
		s.order = append(s.order, it.ID)
	case KindItemWait:
		it := s.Items[e.Str("item")]
		if it == nil || it.Mark != "" {
			return nil
		}
		// A new wait ends the lease and keeps the owner (D2): the holder is
		// saying it cannot go on, and the item should come back to it. A wait
		// on a fact that is already true holds nothing up, and it would never
		// wake the item either, so ending the lease for it would drop work in
		// progress into ready with its holder none the wiser.
		fact := e.Str("fact")
		if !it.hasWait(fact) && !s.Met(fact, at) {
			s.noteEnd(it, at, EndedWaiting, e.Str("by"))
		}
		if it.addWait(Wait{Fact: fact, Ask: e.Str("ask"), At: at, By: e.Str("by")}) && !s.Met(fact, at) {
			it.lease = nil
		}
	case KindItemDone, KindItemCancel:
		it := s.Items[e.Str("item")]
		// The first mark stands. A later one is a writer that raced or a retry
		// under a new timestamp, and letting it win would let a cancel retract
		// facts a done already asserted.
		if it == nil || it.Mark != "" {
			return nil
		}
		it.MarkAt, it.MarkBy = at, e.Str("by")
		if e.Kind() == KindItemCancel {
			it.Mark = StateCancelled
			return nil
		}
		it.Mark = StateDone
		for _, f := range it.Makes {
			s.settle(&Fact{Name: f, At: at, By: it.MarkBy, Source: e.Str("source"), Item: it.ID})
		}
	case KindFactAssert:
		s.settle(&Fact{
			Name: e.Str("fact"), At: at, By: e.Str("by"),
			Source: e.Str("source"), ForUser: e.Str("for_user"),
		})
	case KindFactObserve:
		o := &Observation{
			Fact: e.Str("fact"), Adapter: e.Str("adapter"), Detail: e.Str("detail"),
			At: at, By: e.Str("by"),
		}
		o.Met, _ = e["met"].(bool)
		o.Dead, _ = e["dead"].(bool)
		if o.Fact == "" {
			return nil
		}
		// The last observation wins as the cache; the fact itself is sticky,
		// so a later "not met" never takes back an earlier "met".
		s.Observed[o.Fact] = o
		if o.Met {
			s.settle(&Fact{Name: o.Fact, At: at, By: o.By, Source: e.Str("source"), Adapter: o.Adapter})
		}
	default:
		s.applyLease(e, at)
	}
	return nil
}

// addWait reports whether the wait was new.
// hasWait reports whether the item already waits on a fact (an empty fact
// counts as present, since addWait refuses it).
func (it *Item) hasWait(fact string) bool {
	if fact == "" {
		return true
	}
	for _, have := range it.Waits {
		if have.Fact == fact {
			return true
		}
	}
	return false
}

func (it *Item) addWait(w Wait) bool {
	if w.Fact == "" {
		return false
	}
	for _, have := range it.Waits {
		if have.Fact == w.Fact {
			return false
		}
	}
	it.Waits = append(it.Waits, w)
	return true
}

// settle records a fact as true. Facts are true or not yet, never false again,
// so the first assertion keeps its provenance and later ones change nothing.
func (s *State) settle(f *Fact) {
	if f.Name == "" || s.Facts[f.Name] != nil {
		return
	}
	s.Facts[f.Name] = f
}

// Ordered returns every item in file order, which is the canonical order.
func (s *State) Ordered() []*Item {
	out := make([]*Item, 0, len(s.order))
	for _, id := range s.order {
		out = append(out, s.Items[id])
	}
	return out
}

// IDs returns every item id in file order.
func (s *State) IDs() []string { return append([]string(nil), s.order...) }

// Met reports whether a fact is true at now. `time:` facts are true by the
// clock and never by assertion.
func (s *State) Met(fact string, now time.Time) bool {
	if n := ParseFact(fact); n.Kind == KindTime {
		return !n.When.IsZero() && !now.Before(n.When)
	}
	return s.Facts[fact] != nil
}

// Unmet returns the waits of an item that are not yet true, in the order they
// were added.
func (s *State) Unmet(it *Item, now time.Time) []Wait {
	var out []Wait
	for _, w := range it.Waits {
		if !s.Met(w.Fact, now) {
			out = append(out, w)
		}
	}
	return out
}

// StateOf derives an item's state (D1): marked, else waiting if any wait is
// unmet, else doing if it has a live lease, else ready.
func (s *State) StateOf(it *Item, now time.Time) string {
	if it.Mark != "" {
		return it.Mark
	}
	if len(s.Unmet(it, now)) > 0 {
		return StateWaiting
	}
	if s.LeaseOf(it, now) != nil {
		return StateDoing
	}
	return StateReady
}

// Makers returns the open items that make a fact, in file order.
func (s *State) Makers(fact string) []*Item {
	var out []*Item
	for _, it := range s.Ordered() {
		if it.Mark != "" {
			continue
		}
		for _, f := range it.Makes {
			if f == fact {
				out = append(out, it)
				break
			}
		}
	}
	return out
}

// ErrAmbiguous reports an id prefix matching more than one item.
type ErrAmbiguous struct {
	Prefix     string
	Candidates []string
}

func (e *ErrAmbiguous) Error() string {
	return fmt.Sprintf("%q matches %d items", e.Prefix, len(e.Candidates))
}

// ErrNotFound reports an id prefix matching no item.
type ErrNotFound struct{ Prefix string }

func (e *ErrNotFound) Error() string { return fmt.Sprintf("no item matches %q", e.Prefix) }

// Resolve finds the item an id prefix names.
func (s *State) Resolve(prefix string) (*Item, error) {
	prefix = strings.ToLower(strings.TrimSpace(prefix))
	if prefix == "" {
		return nil, &ErrNotFound{Prefix: prefix}
	}
	if it := s.Items[prefix]; it != nil {
		return it, nil
	}
	var hits []string
	for _, id := range s.order {
		if strings.HasPrefix(id, prefix) {
			hits = append(hits, id)
		}
	}
	switch len(hits) {
	case 0:
		return nil, &ErrNotFound{Prefix: prefix}
	case 1:
		return s.Items[hits[0]], nil
	}
	sort.Strings(hits)
	return nil, &ErrAmbiguous{Prefix: prefix, Candidates: hits}
}

// Wait as an event payload entry. ask is null rather than "" when absent, so
// "no question recorded" and "an empty question" stay different in the log.
func waitPayload(w Wait) map[string]any {
	m := map[string]any{"fact": w.Fact, "ask": nil}
	if w.Ask != "" {
		m["ask"] = w.Ask
	}
	return m
}

// ItemAdd builds an unsealed item.add. The caller seals it, directly or via
// event.InTx, and the sealed id is the item's id.
//
// A non-zero leaseExpires registers the item already taken by its owner.
func ItemAdd(ns, title, owner, workstream string, waits []Wait, makes []string, actor string, at, leaseExpires time.Time) event.Event {
	e := event.New(KindItemAdd, actor, event.SourceAsserted, at)
	e["ns"] = ns
	e["title"] = title
	e["owner"] = owner
	e["workstream"] = nil
	if workstream != "" {
		e["workstream"] = workstream
	}
	ws := make([]any, 0, len(waits))
	for _, w := range waits {
		ws = append(ws, waitPayload(w))
	}
	e["waits"] = ws
	ms := make([]any, 0, len(makes))
	for _, m := range makes {
		ms = append(ms, m)
	}
	e["makes"] = ms
	if !leaseExpires.IsZero() {
		e["lease_expires"] = leaseExpires.Format(time.RFC3339Nano)
	}
	return e
}

// SetTTL records the registrant's lease length on an unsealed item.add, in
// whole seconds.
func SetTTL(e event.Event, ttl time.Duration) {
	if secs := int(ttl / time.Second); secs > 0 {
		e["ttl"] = json.Number(strconv.Itoa(secs))
	}
}

// ItemWait builds an unsealed item.wait.
func ItemWait(item string, w Wait, actor string, at time.Time) event.Event {
	e := event.New(KindItemWait, actor, event.SourceAsserted, at)
	e["item"] = item
	for k, v := range waitPayload(w) {
		e[k] = v
	}
	return e
}

// ItemMark builds an unsealed item.done or item.cancel.
func ItemMark(kind, item, actor string, at time.Time) event.Event {
	e := event.New(kind, actor, event.SourceAsserted, at)
	e["item"] = item
	return e
}

// FactObserve builds an unsealed fact.observe: what an adapter saw, and when.
// Only a met observation settles the fact; the rest is a dated note.
func FactObserve(fact, adapter string, met, dead bool, detail, actor string, at time.Time) event.Event {
	e := event.New(KindFactObserve, actor, event.SourceObserved, at)
	e["fact"] = fact
	e["adapter"] = adapter
	e["met"] = met
	e["dead"] = dead
	e["detail"] = detail
	return e
}

// FactAssert builds an unsealed fact.assert. A non-empty forUser marks a
// `user:` fact asserted on that user's behalf, and is recorded as inferred:
// the asserting actor did not decide it, it is relaying someone who did.
func FactAssert(fact, forUser, actor string, at time.Time) event.Event {
	source := event.SourceAsserted
	if forUser != "" {
		source = event.SourceInferred
	}
	e := event.New(KindFactAssert, actor, source, at)
	e["fact"] = fact
	if forUser != "" {
		e["for_user"] = forUser
	}
	return e
}
