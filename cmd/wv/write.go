package main

import (
	"cmp"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/mparrett/weft/internal/event"
	"github.com/mparrett/weft/internal/store"
	"github.com/mparrett/weft/internal/weave"
)

// parseWaits reads --wait values of the form <fact> or <fact>=<ask>. The ask
// is the question put to whoever can make the fact true.
func parseWaits(raw []string) ([]weave.Wait, error) {
	var out []weave.Wait
	seen := map[string]bool{}
	for _, r := range raw {
		fact, ask, _ := strings.Cut(r, "=")
		fact = strings.TrimSpace(fact)
		if err := weave.ValidateFact(fact); err != nil {
			return nil, err
		}
		if seen[fact] {
			continue
		}
		seen[fact] = true
		out = append(out, weave.Wait{Fact: fact, Ask: strings.TrimSpace(ask)})
	}
	return out, nil
}

// checkMakes refuses facts an item cannot make. A `user:` fact belongs to its
// user, and letting an item make one would turn `wv done` into a way to assert
// it with no marker; a `time:` fact is true by the clock.
func checkMakes(makes []string) error {
	for _, m := range makes {
		if err := weave.ValidateFact(m); err != nil {
			return err
		}
		switch weave.ParseFact(m).Kind {
		case weave.KindUser:
			return fmt.Errorf("an item cannot make %q: a user: fact is asserted by its user (wv assert)", m)
		case weave.KindTime:
			return fmt.Errorf("an item cannot make %q: a time: fact is true by the clock", m)
		}
	}
	return nil
}

func cmdRegister(e *env, args []string) int {
	fs := flag.NewFlagSet("register", flag.ContinueOnError)
	var waitFlags, makes multi
	fs.Var(&waitFlags, "wait", "a fact this item waits on, as `fact[=ask]`; repeatable")
	fs.Var(&makes, "make", "a `fact` this item makes true when it is done; repeatable")
	forWho := fs.String("for", "", "register the item for another `agent` (default: you)")
	triage := fs.Bool("triage", false, "wait on the operator's triage of this item")
	nsFlag := fs.String("ns", "", "the `repo` this item belongs to (default: resolved from the directory)")
	workstream := fs.String("workstream", "", "the `workstream` this item belongs to (default: $WEAVE_WORKSTREAM)")
	take := fs.Bool("take", false, "start doing the item now")
	unowned := fs.Bool("unowned", false, "register the item with no owner: when its waits land it goes to ready, for whoever takes it")
	asJSON := fs.Bool("json", false, "machine-readable output")
	if code, ok := parseFlags(e, fs, args); !ok {
		return code
	}
	if *take && (len(waitFlags) > 0 || *triage || strings.TrimSpace(*forWho) != "") {
		// An item never has an unmet wait and a live lease at once (D2), and a
		// lease is taken by its holder, never handed to someone else.
		fmt.Fprintln(e.stderr, "wv register: --take cannot be combined with --wait, --triage or --for")
		return exitUsage
	}
	if *unowned && (*take || strings.TrimSpace(*forWho) != "") {
		// An unowned item is for whoever takes it later: taking it now, or
		// naming its owner, contradicts that.
		fmt.Fprintln(e.stderr, "wv register: --unowned cannot be combined with --take or --for")
		return exitUsage
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		fmt.Fprintln(e.stderr, `usage: wv register "<title>" [--wait fact[=ask]]... [--make fact]... [--for agent | --unowned] [--triage]`)
		return exitUsage
	}
	title := strings.TrimSpace(fs.Arg(0))
	waits, err := parseWaits(waitFlags)
	if err != nil {
		return fail(e, exitRejected, *asJSON, err)
	}
	if err := checkMakes(makes); err != nil {
		return fail(e, exitRejected, *asJSON, err)
	}

	s, dir, err := openStore()
	if err != nil {
		return fail(e, exitStore, *asJSON, err)
	}
	by, _ := resolveActor(dir)
	forArg := strings.TrimSpace(*forWho)
	var owner string // resolved under the lock, against the log it lands on
	space := strings.TrimSpace(*nsFlag)
	if space == "" {
		space, _ = resolveNS(dir)
	}
	ws := resolveWorkstream(*workstream)

	// build makes the item's events for one timestamp. It is a function because
	// the timestamp may have to move: see the collision check below.
	build := func(at time.Time) (event.Event, []event.Event, error) {
		var leaseExpires time.Time
		if *take {
			leaseExpires = at.Add(e.ttl)
		}
		add := weave.ItemAdd(space, title, owner, ws, waits, []string(makes), by, at, leaseExpires)
		weave.SetTTL(add, e.ttl)
		if *triage {
			// The triage fact carries the item's id, and the id is the hash of
			// the item.add, so the wait cannot ride inside that event. The two
			// go in as one batch instead: a torn write that kept only the
			// item.add would leave an untriaged item sitting in ready, where an
			// agent may take it.
			events, err := triageBatch(add, dir, by, at)
			return add, events, err
		}
		return add, []event.Event{add}, add.Seal()
	}

	at := e.now()
	var st *weave.State
	var add event.Event
	err = s.Mutate(func(fold func(func(event.Event) error) error) ([]event.Event, error) {
		var err error
		if st, err = e.foldState(fold); err != nil {
			return nil, err
		}
		if *unowned {
			owner = ""
		} else if owner, err = resolveOwner(st, forArg, by); err != nil {
			return nil, err
		}
		// An item's id is the hash of its item.add, and nothing in that event
		// is unique to the item but its timestamp. Two registers of the same
		// title by the same actor in one clock tick — the clock ticks in
		// microseconds on some platforms — would hash alike, and the fold
		// would drop the second as a crash-retry: a registered item, exit 0,
		// and nothing there. So the id is checked under the lock and the
		// timestamp nudged until it is free.
		var events []event.Event
		for {
			if add, events, err = build(at); err != nil {
				return nil, err
			}
			if st.Items[add.ID()] == nil {
				break
			}
			at = at.Add(time.Nanosecond)
		}
		for _, ev := range events {
			_ = st.Apply(ev)
		}
		return events, nil
	})
	if err != nil {
		return fail(e, codeFor(err), *asJSON, err)
	}

	// Committed. From here nothing may change the exit code (BUILD.md §5): a
	// caller that reads a failure retries, and a retried register is a second
	// item.
	it := st.Items[add.ID()]
	printItem(e, st, it, idWidth(st), *asJSON)
	e.notifyUser(dir, st, it, it.Waits)
	return exitOK
}

// triageBatch seals add inside a batch with the wait on
// user:<handle>:triage-<id> (D1: there is no inbox state, an untriaged item
// waits on its operator).
func triageBatch(add event.Event, dir, by string, at time.Time) ([]event.Event, error) {
	// The batch key is the hash of the untagged item.add: unique per item
	// because the event carries its own timestamp, and reproducible, so the
	// same session writes the same log.
	key, err := add.Hash()
	if err != nil {
		return nil, err
	}
	tx := "triage-" + key[:16]
	if err := event.InTx(add, tx, 0); err != nil {
		return nil, err
	}
	handle, src := resolveHandle(dir)
	fact := fmt.Sprintf("user:%s:triage-%s", handle, add.ID()[:8])
	// The handle comes from the environment, not from a flag, so nothing has
	// validated it yet. A handle with a space makes a fact `wv assert` refuses
	// to name, and one with a colon parses as someone else's: either way the
	// item would wait on a fact its operator cannot assert.
	if err := weave.ValidateFact(fact); err != nil || strings.Contains(handle, ":") {
		return nil, reject("handle %q (from %s) cannot name a user: fact: it must have no whitespace and no colon", handle, src)
	}
	wait := weave.ItemWait(add.ID(), weave.Wait{Fact: fact, Ask: "what is this?"}, by, at)
	if err := event.InTx(wait, tx, 1); err != nil {
		return nil, err
	}
	commit, err := event.TxCommit(tx, 2, by, at)
	if err != nil {
		return nil, err
	}
	return []event.Event{add, wait, commit}, nil
}

func cmdWait(e *env, args []string) int {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	ask := fs.String("ask", "", "the `question` for whoever can make the fact true")
	asJSON := fs.Bool("json", false, "machine-readable output")
	if code, ok := parseFlags(e, fs, args); !ok {
		return code
	}
	if fs.NArg() != 2 {
		fmt.Fprintln(e.stderr, `usage: wv wait <item> <fact> [--ask "<question>"]`)
		return exitUsage
	}
	fact := strings.TrimSpace(fs.Arg(1))
	if err := weave.ValidateFact(fact); err != nil {
		return fail(e, exitRejected, *asJSON, err)
	}
	s, dir, err := openStore()
	if err != nil {
		return fail(e, exitStore, *asJSON, err)
	}
	by, _ := resolveActor(dir)
	now := e.now()

	var st *weave.State
	var it *weave.Item
	already := false
	err = s.Mutate(func(fold func(func(event.Event) error) error) ([]event.Event, error) {
		// Resolved inside the transaction, so the item cannot be marked done
		// between the check and the append.
		var err error
		if st, err = e.foldState(fold); err != nil {
			return nil, err
		}
		if it, err = st.Resolve(fs.Arg(0)); err != nil {
			return nil, err
		}
		if it.Mark != "" {
			return nil, reject("item %s is %s; a closed item cannot wait", it.ID[:8], it.Mark)
		}
		for _, w := range it.Waits {
			// Waiting again on a fact that was declined asks it again; any
			// other repeat changes nothing.
			if w.Fact == fact && (w.Declined == nil || st.Met(fact, now)) {
				already = true
				return nil, nil
			}
		}
		ev := weave.ItemWait(it.ID, weave.Wait{Fact: fact, Ask: strings.TrimSpace(*ask)}, by, now)
		if err := ev.Seal(); err != nil {
			return nil, err
		}
		_ = st.Apply(ev)
		return []event.Event{ev}, nil
	})
	if err != nil {
		return fail(e, codeFor(err), *asJSON, err)
	}
	if already && !*asJSON {
		fmt.Fprintf(e.stderr, "wv: already waiting on %s; nothing written\n", fact)
	}
	printItem(e, st, it, idWidth(st), *asJSON)
	if !already {
		e.notifyUser(dir, st, it, []weave.Wait{{Fact: fact, Ask: strings.TrimSpace(*ask)}})
	}
	return exitOK
}

// cmdMark is done and cancel. Done asserts the facts the item makes (D4):
// finishing the work is how an agent says the work's facts are true. Cancel
// asserts nothing, and whatever waited on those facts shows up in `wv orphans`.
func cmdMark(kind string) func(*env, []string) int {
	name, mark := "done", weave.StateDone
	if kind == weave.KindItemCancel {
		name, mark = "cancel", weave.StateCancelled
	}
	return func(e *env, args []string) int {
		fs := flag.NewFlagSet(name, flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "machine-readable output")
		if code, ok := parseFlags(e, fs, args); !ok {
			return code
		}
		if fs.NArg() != 1 {
			fmt.Fprintf(e.stderr, "usage: wv %s <item>\n", name)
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
		var before map[string]string
		var asserted []string
		already := false
		err = s.Mutate(func(fold func(func(event.Event) error) error) ([]event.Event, error) {
			var err error
			if st, err = e.foldState(fold); err != nil {
				return nil, err
			}
			if it, err = st.Resolve(fs.Arg(0)); err != nil {
				return nil, err
			}
			if it.Mark == mark {
				already = true
				return nil, nil
			}
			if it.Mark != "" {
				return nil, reject("item %s is already %s", it.ID[:8], it.Mark)
			}
			before = states(st, now)
			if kind == weave.KindItemDone {
				for _, f := range it.Makes {
					if st.Facts[f] == nil {
						asserted = append(asserted, f)
					}
				}
			}
			ev := weave.ItemMark(kind, it.ID, by, now)
			if err := ev.Seal(); err != nil {
				return nil, err
			}
			_ = st.Apply(ev)
			return []event.Event{ev}, nil
		})
		if err != nil {
			return fail(e, codeFor(err), *asJSON, err)
		}
		if already && !*asJSON {
			fmt.Fprintf(e.stderr, "wv: already %s; nothing written\n", mark)
		}
		width := idWidth(st)
		if *asJSON {
			printJSON(e, struct {
				Item     itemJSON   `json:"item"`
				Asserted []string   `json:"asserted"`
				Woken    []itemJSON `json:"woken"`
			}{toJSON(st, it, now), orEmpty(asserted), wokenJSON(st, before, now)})
			return exitOK
		}
		fmt.Fprintln(e.stdout, itemLine(st, it, width, now))
		printEffects(e, st, before, asserted, width, now)
		return exitOK
	}
}

// cmdAnswer is `assert` and `answer`. Both make a fact true; `answer` can
// carry what was said along with the yes, and with --no it says no instead.
//
// A no is not an assertion of anything. The fact stays not true, so nothing
// that checks the fact can take a decline for approval; the items that were
// waiting on it stop waiting and go back to their owners, who decide whether
// to cancel, ask again or wait on something else.
func cmdAnswer(name string) func(*env, []string) int {
	return func(e *env, args []string) int {
		fs := flag.NewFlagSet(name, flag.ContinueOnError)
		forUser := fs.Bool("for-user", false, "answer a user: fact on that user's behalf; only when they told you to, in this conversation")
		asJSON := fs.Bool("json", false, "machine-readable output")
		no := false
		usage := "usage: wv assert <fact> [--for-user]"
		if name == "answer" {
			fs.BoolVar(&no, "no", false, "decline: the fact stays not true, and its waiters go back to their owners")
			usage = `usage: wv answer <fact> ["<text>"] [--no] [--for-user]`
		}
		if code, ok := parseFlags(e, fs, args); !ok {
			return code
		}
		maxArgs := 1
		if name == "answer" {
			maxArgs = 2
		}
		if fs.NArg() < 1 || fs.NArg() > maxArgs {
			fmt.Fprintln(e.stderr, usage)
			return exitUsage
		}
		fact, text := strings.TrimSpace(fs.Arg(0)), strings.TrimSpace(fs.Arg(1))
		if no && text == "" {
			fmt.Fprintln(e.stderr, `wv answer --no needs the reason: wv answer <fact> --no "<text>". Whoever asked has only that to go on`)
			return exitUsage
		}
		if err := weave.ValidateFact(fact); err != nil {
			return fail(e, exitRejected, *asJSON, err)
		}
		s, dir, err := openStore()
		if err != nil {
			return fail(e, exitStore, *asJSON, err)
		}
		by, _ := resolveActor(dir)

		parsed := weave.ParseFact(fact)
		proxyFor := ""
		switch {
		case parsed.Kind == weave.KindTime:
			return fail(e, exitRejected, *asJSON, reject("%s is true by the clock and cannot be asserted", fact))
		case parsed.Kind != weave.KindUser:
			if *forUser {
				fmt.Fprintf(e.stderr, "wv %s: --for-user applies only to user:<handle>:<predicate> facts, and %s is not one\n", name, fact)
				return exitUsage
			}
		case by == "user:"+parsed.Handle:
			// The user answering their own fact: no flag needed, no marker
			// written, even if the flag was passed.
		case !*forUser:
			return fail(e, exitRejected, *asJSON, reject(
				"%s is %s's to assert, and you are %s. If %s told you to assert it, in this conversation, pass --for-user; it is recorded as asserted on their behalf",
				fact, parsed.Handle, by, parsed.Handle))
		default:
			proxyFor = parsed.Handle
		}

		now := e.now()
		st, before, already, err := recordAnswer(e, s, fact, text, no, proxyFor, by, now)
		if err != nil {
			return fail(e, codeFor(err), *asJSON, err)
		}
		f := st.Facts[fact]
		if *asJSON {
			// Only a decline this call wrote: an earlier one, reported here,
			// would read as this caller's reason having landed.
			var declined *declineJSON
			if no && !already {
				declined = declineToJSON(st.Declined[fact])
			}
			printJSON(e, struct {
				Fact     factJSON     `json:"fact"`
				Asserted bool         `json:"asserted"`
				Declined *declineJSON `json:"declined,omitempty"`
				Woken    []itemJSON   `json:"woken"`
			}{factToJSON(fact, f), !no && !already, declined, wokenJSON(st, before, now)})
			return exitOK
		}
		width := idWidth(st)
		switch {
		case no && already:
			fmt.Fprintf(e.stderr, "wv: nothing is waiting on %s; nothing written\n", fact)
			return exitOK
		case no:
			fmt.Fprintf(e.stdout, "%s  %s\n", cFact(fact), declineText(st.Declined[fact]))
		case already:
			fmt.Fprintf(e.stderr, "wv: already true; nothing written\n")
			fmt.Fprintf(e.stdout, "%s  %s\n", cFact(fact), factProvenance(st, f, width))
			return exitOK
		default:
			fmt.Fprintf(e.stdout, "%s  %s\n", cFact(fact), factProvenance(st, f, width))
			// `wv assert` is for facts no item makes (D4). An open maker is
			// not an error, but the asserter should know someone's work was
			// about to say this.
			for _, m := range st.Makers(fact) {
				fmt.Fprintf(e.stderr, "wv: note: item %s makes this fact; finishing it would have asserted it\n", short(m.ID, width))
			}
		}
		printEffects(e, st, before, nil, width, now)
		return exitOK
	}
}

// recordAnswer writes one yes or no to fact, under the store's lock: the
// shared core of `wv answer` and the live board's answer button. Who may
// answer is the caller's check; this one only refuses what the log forbids.
// already reports that nothing was written: the fact was true already, or a
// no found no open wait to answer.
func recordAnswer(e *env, s *store.Store, fact, text string, no bool, proxyFor, by string, now time.Time) (st *weave.State, before map[string]string, already bool, err error) {
	err = s.Mutate(func(fold func(func(event.Event) error) error) ([]event.Event, error) {
		var err error
		if st, err = e.foldState(fold); err != nil {
			return nil, err
		}
		before = states(st, now)
		var ev event.Event
		switch {
		case no && st.Facts[fact] != nil:
			return nil, reject("%s is already true (%s); a fact is never taken back", fact, unpainted(factProvenance(st, st.Facts[fact], idWidth(st))))
		case no:
			// A no answers the waits that are open now. With none, there
			// is no question on the table and nothing to record.
			if len(st.PendingFact(fact, now).Waiters) == 0 {
				already = true
				return nil, nil
			}
			ev = weave.FactDecline(fact, proxyFor, text, by, now)
		case st.Facts[fact] != nil:
			already = true
			return nil, nil
		default:
			ev = weave.FactAssert(fact, proxyFor, text, by, now)
		}
		if err := ev.Seal(); err != nil {
			return nil, err
		}
		_ = st.Apply(ev)
		return []event.Event{ev}, nil
	})
	return st, before, already, err
}

// cmdUnwait drops one wait from an item. It is how a question is withdrawn:
// swapping one wait for another is unwait, then wait.
func cmdUnwait(e *env, args []string) int {
	fs := flag.NewFlagSet("unwait", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "machine-readable output")
	if code, ok := parseFlags(e, fs, args); !ok {
		return code
	}
	if fs.NArg() != 2 {
		fmt.Fprintln(e.stderr, "usage: wv unwait <item> <fact>")
		return exitUsage
	}
	fact := strings.TrimSpace(fs.Arg(1))
	s, dir, err := openStore()
	if err != nil {
		return fail(e, exitStore, *asJSON, err)
	}
	by, _ := resolveActor(dir)
	now := e.now()

	var st *weave.State
	var it *weave.Item
	absent := false
	err = s.Mutate(func(fold func(func(event.Event) error) error) ([]event.Event, error) {
		var err error
		if st, err = e.foldState(fold); err != nil {
			return nil, err
		}
		if it, err = st.Resolve(fs.Arg(0)); err != nil {
			return nil, err
		}
		if it.Mark != "" {
			return nil, reject("item %s is %s; its waits are history", it.ID[:8], it.Mark)
		}
		// The owner decides what its item waits on; a person may, as the
		// operator. Anyone else dropping a wait would be unblocking work
		// that is not theirs. An unowned item's waits are its registrant's.
		if decider := cmp.Or(it.Owner, st.Queuer(it)); by != decider && !weave.IsUser(by) {
			if it.Owner == "" {
				return nil, reject("item %s has no owner and was queued by %s; only they or a person may drop one of its waits, and you are %s", it.ID[:8], decider, by)
			}
			return nil, reject("item %s is %s's; only its owner or a person may drop one of its waits, and you are %s", it.ID[:8], decider, by)
		}
		absent = true
		for _, w := range it.Waits {
			absent = absent && w.Fact != fact
		}
		if absent {
			return nil, nil
		}
		ev := weave.ItemUnwait(it.ID, fact, by, now)
		if err := ev.Seal(); err != nil {
			return nil, err
		}
		_ = st.Apply(ev)
		return []event.Event{ev}, nil
	})
	if err != nil {
		return fail(e, codeFor(err), *asJSON, err)
	}
	if absent && !*asJSON {
		fmt.Fprintf(e.stderr, "wv: item %s does not wait on %s; nothing written\n", short(it.ID, idWidth(st)), fact)
	}
	printItem(e, st, it, idWidth(st), *asJSON)
	return exitOK
}
