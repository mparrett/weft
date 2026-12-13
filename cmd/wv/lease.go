package main

import (
	"flag"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mparrett/weft/internal/event"
	"github.com/mparrett/weft/internal/weave"
)

// renewEvery is the throttle on agent.seen, as a fraction of the TTL: a caller
// that renewed within the last sixth of a TTL writes nothing. It also sets the
// gap a holder can leave between calls and keep its lease, which is the rest:
// five sixths. A larger fraction means fewer events and a shorter safe gap;
// at one half, a holder calling every 16 minutes on a 30-minute lease lost it.
const renewEvery = 6

// needsSeen reports whether the actor is due an agent.seen: a lease of theirs
// was last extended more than a sixth of a TTL ago, or they own a waiting item
// and have not written for that long. The second case is what keeps an agent
// that only polls live, so that the item it is waiting for comes back to it
// (D6) instead of landing in ready.
//
// The two cases throttle against different TTLs on purpose. A renewal extends
// leases by the caller's TTL, so that is its clock. Liveness is judged against
// the TTL each waiting item recorded, which can be shorter than the caller's:
// heartbeating at a sixth of the caller's 3h while an item's window is 10m
// leaves a polling owner looking dead for most of every half hour.
func needsSeen(st *weave.State, by string, now time.Time) bool {
	var window time.Duration
	waiting := false
	for _, it := range st.OwnedBy(by) {
		// A renewal puts the lease one of its own lengths out again, so its
		// length is the clock: with the caller's TTL here, a short --ttl
		// lease would be renewed on every call.
		if l := st.LeaseOf(it, now); l != nil && l.Holder == by && l.Expires.Sub(now) < l.Length-l.Length/renewEvery {
			return true
		}
		if st.StateOf(it, now) == weave.StateWaiting {
			if w := it.LeaseTTL(); !waiting || w < window {
				window = w
			}
			waiting = true
		}
	}
	if !waiting || weave.IsUser(by) {
		return false
	}
	last, ok := st.LastSeen(by, now)
	return !ok || now.Sub(last) >= window/renewEvery
}

// touch renews the caller's leases (D2: any wv call by the holder renews).
//
// It runs before the command and never changes its outcome: every error is
// dropped, because a renewal that fails must not turn a read into a failure,
// and the command reports a broken store itself. The first check is a
// lock-free fold, so a call with nothing to renew never takes the write lock.
func (e *env) touch() {
	s, dir, err := openStore()
	if err != nil {
		return
	}
	by, _ := resolveActor(dir)
	now := e.now()
	st, err := e.foldState(s.Fold)
	if err != nil || !needsSeen(st, by, now) {
		return
	}
	_ = s.Mutate(func(fold func(func(event.Event) error) error) ([]event.Event, error) {
		st, err := e.foldState(fold)
		if err != nil || !needsSeen(st, by, now) {
			return nil, err
		}
		ev := weave.AgentSeen(by, now, now.Add(e.ttl))
		if err := ev.Seal(); err != nil {
			return nil, err
		}
		return []event.Event{ev}, nil
	})
}

// takeable refuses an item that cannot be taken by this actor right now.
func takeable(st *weave.State, it *weave.Item, by string, now time.Time) error {
	if it.Mark != "" {
		return reject("item %s is %s", it.ID[:8], it.Mark)
	}
	if unmet := st.Unmet(it, now); len(unmet) > 0 {
		names := make([]string, 0, len(unmet))
		for _, w := range unmet {
			names = append(names, w.Fact)
		}
		return reject("item %s is waiting on %s; it cannot be taken until they are true", it.ID[:8], strings.Join(names, ", "))
	}
	if l := st.LeaseOf(it, now); l != nil && l.Holder != by {
		return reject("item %s is being done by %s until %s", it.ID[:8], l.Holder, stamp(l.Expires))
	}
	return nil
}

func cmdTake(e *env, args []string) int {
	fs := flag.NewFlagSet("take", flag.ContinueOnError)
	ttl := fs.Duration("ttl", 0, "lease `duration` (default: the configured ttl)")
	asJSON := fs.Bool("json", false, "machine-readable output")
	if code, ok := parseFlags(e, fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 || *ttl < 0 {
		fmt.Fprintln(e.stderr, "usage: wv take <item> [--ttl duration]")
		return exitUsage
	}
	if *ttl == 0 {
		*ttl = e.ttl
	}
	s, dir, err := openStore()
	if err != nil {
		return fail(e, exitStore, *asJSON, err)
	}
	by, _ := resolveActor(dir)
	now := e.now()

	var st *weave.State
	var it *weave.Item
	err = s.Mutate(func(fold func(func(event.Event) error) error) ([]event.Event, error) {
		// Checked inside the transaction: two agents taking the same ready item
		// must not both be told they have it.
		var err error
		if st, err = e.foldState(fold); err != nil {
			return nil, err
		}
		if it, err = st.Resolve(fs.Arg(0)); err != nil {
			return nil, err
		}
		if err := takeable(st, it, by, now); err != nil {
			return nil, err
		}
		ev := weave.LeaseTake(it.ID, by, now, now.Add(*ttl))
		if err := ev.Seal(); err != nil {
			return nil, err
		}
		_ = st.Apply(ev)
		return []event.Event{ev}, nil
	})
	if err != nil {
		return fail(e, codeFor(err), *asJSON, err)
	}
	printItem(e, st, it, idWidth(st), *asJSON)
	return exitOK
}

func cmdRelease(e *env, args []string) int {
	fs := flag.NewFlagSet("release", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "machine-readable output")
	if code, ok := parseFlags(e, fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(e.stderr, "usage: wv release <item>")
		return exitUsage
	}
	s, dir, err := openStore()
	if err != nil {
		return fail(e, exitStore, *asJSON, err)
	}
	by, _ := resolveActor(dir)
	now := e.now()

	var st *weave.State
	var it *weave.Item
	idle := false
	err = s.Mutate(func(fold func(func(event.Event) error) error) ([]event.Event, error) {
		var err error
		if st, err = e.foldState(fold); err != nil {
			return nil, err
		}
		if it, err = st.Resolve(fs.Arg(0)); err != nil {
			return nil, err
		}
		l := st.LeaseOf(it, now)
		if l == nil {
			idle = true
			return nil, nil
		}
		// A person may release anyone's lease: that is the operator routing
		// work. An agent may only let go of its own.
		if l.Holder != by && !weave.IsUser(by) {
			return nil, reject("item %s is being done by %s, not you", it.ID[:8], l.Holder)
		}
		ev := weave.LeaseRelease(it.ID, by, now)
		if err := ev.Seal(); err != nil {
			return nil, err
		}
		_ = st.Apply(ev)
		return []event.Event{ev}, nil
	})
	if err != nil {
		return fail(e, codeFor(err), *asJSON, err)
	}
	if idle && !*asJSON {
		fmt.Fprintln(e.stderr, "wv: nobody is doing this item; nothing written")
	}
	printItem(e, st, it, idWidth(st), *asJSON)
	return exitOK
}

// cmdNext is how an agent pulls work (D12). It is limited to the caller's own
// repo and workstream, by equality on both: cross-repo pulling is how one
// agent ends up on six unrelated things. Anything else in ready waits for the
// operator, who routes it by telling an agent to `wv take` it.
func cmdNext(e *env, args []string) int {
	fs := flag.NewFlagSet("next", flag.ContinueOnError)
	peek := fs.Bool("peek", false, "print the item without taking it")
	nsFlag := fs.String("ns", "", "your `repo` (default: resolved from the directory)")
	workstream := fs.String("workstream", "", "your `workstream` (default: $WEAVE_WORKSTREAM)")
	asJSON := fs.Bool("json", false, "machine-readable output")
	if code, ok := parseFlags(e, fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(e.stderr, "wv next: unexpected argument %q\n", fs.Arg(0))
		return exitUsage
	}
	s, dir, err := openStore()
	if err != nil {
		return fail(e, exitStore, *asJSON, err)
	}
	by, _ := resolveActor(dir)
	space := strings.TrimSpace(*nsFlag)
	if space == "" {
		space, _ = resolveNS(dir)
	}
	ws := resolveWorkstream(*workstream)
	now := e.now()

	var st *weave.State
	var it *weave.Item
	err = s.Mutate(func(fold func(func(event.Event) error) error) ([]event.Event, error) {
		var err error
		if st, err = e.foldState(fold); err != nil {
			return nil, err
		}
		var ready []*weave.Item
		for _, c := range st.Ordered() {
			if c.NS == space && c.Workstream == ws && st.StateOf(c, now) == weave.StateReady {
				ready = append(ready, c)
			}
		}
		if len(ready) == 0 {
			return nil, nil
		}
		// Items the caller last owned come first: it already has their context.
		// Within each group the order is the log's, oldest first.
		sort.SliceStable(ready, func(i, j int) bool {
			return ready[i].Owner == by && ready[j].Owner != by
		})
		it = ready[0]
		if *peek {
			return nil, nil
		}
		ev := weave.LeaseTake(it.ID, by, now, now.Add(e.ttl))
		if err := ev.Seal(); err != nil {
			return nil, err
		}
		_ = st.Apply(ev)
		return []event.Event{ev}, nil
	})
	if err != nil {
		return fail(e, codeFor(err), *asJSON, err)
	}
	width := idWidth(st)
	if !*asJSON {
		// What the caller is already doing, so "next" is never the way an agent
		// forgets an item it holds.
		for _, mine := range st.OwnedBy(by) {
			if l := st.LeaseOf(mine, now); l != nil && l.Holder == by && mine != it {
				fmt.Fprintf(e.stderr, "wv: you are already doing %s\n", unpainted(itemLine(st, mine, width, now)))
			}
		}
	}
	if it == nil {
		// Nothing to take is an answer, not an error: exit 0, empty stdout.
		if *asJSON {
			fmt.Fprintln(e.stdout, "null")
			return exitOK
		}
		scope := space
		if ws != "" {
			scope += ", workstream " + ws
		}
		fmt.Fprintf(e.stderr, "wv: nothing ready in %s\n", scope)
		return exitOK
	}
	printItem(e, st, it, width, *asJSON)
	return exitOK
}

// cmdAdopt hands a new session what an earlier one owned (D7). A session that
// cleared its context is a new agent under a new id; without this its leases
// expire and its waiting items wake to an owner that will never read them.
func cmdAdopt(e *env, args []string) int {
	fs := flag.NewFlagSet("adopt", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "machine-readable output")
	if code, ok := parseFlags(e, fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		fmt.Fprintln(e.stderr, "usage: wv adopt <old-session>")
		return exitUsage
	}
	arg := strings.TrimSpace(fs.Arg(0))
	if weave.IsUser(arg) {
		return fail(e, exitRejected, *asJSON, reject("%s is a person, not a session; a person's items are not adopted", arg))
	}
	s, dir, err := openStore()
	if err != nil {
		return fail(e, exitStore, *asJSON, err)
	}
	by, _ := resolveActor(dir)
	if arg == by {
		// Checked before resolving: a caller that has not written yet is not
		// in the log, and "no such agent" would be the wrong answer.
		return fail(e, exitRejected, *asJSON, reject("%s is you", actorName(by)))
	}
	now := e.now()

	var st *weave.State
	var adopted []*weave.Item
	var from string
	err = s.Mutate(func(fold func(func(event.Event) error) error) ([]event.Event, error) {
		var err error
		if st, err = e.foldState(fold); err != nil {
			return nil, err
		}
		// Resolved against the log, never by assuming a harness: the old
		// session may have run under any of them.
		if from, err = resolveAgent(st, arg); err != nil {
			return nil, err
		}
		if from == by {
			return nil, reject("%s is you", actorName(from))
		}
		if adopted = append(st.OwnedBy(from), st.QueuedBy(from)...); len(adopted) == 0 {
			return nil, nil
		}
		ev := weave.AgentAdopt(from, by, now)
		if err := ev.Seal(); err != nil {
			return nil, err
		}
		_ = st.Apply(ev)
		return []event.Event{ev}, nil
	})
	if err != nil {
		return fail(e, codeFor(err), *asJSON, err)
	}
	if *asJSON {
		out := []itemJSON{}
		for _, it := range adopted {
			out = append(out, toJSON(st, it, now))
		}
		printJSON(e, out)
		return exitOK
	}
	if len(adopted) == 0 {
		fmt.Fprintf(e.stderr, "wv: %s owns or queued no open items; nothing written\n", actorName(from))
		return exitOK
	}
	width := idWidth(st)
	for _, it := range adopted {
		fmt.Fprintln(e.stdout, itemLine(st, it, width, now))
		// The asks go with the items: they are what the old session was
		// waiting to hear, and the new one has no other way to know.
		for _, w := range st.Unmet(it, now) {
			if w.Ask != "" {
				fmt.Fprintf(e.stdout, "    %s  %s\n", cFact(w.Fact), cAsk("ask: "+w.Ask))
			}
		}
	}
	return exitOK
}
