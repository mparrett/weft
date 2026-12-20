package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/mparrett/weft/internal/event"
	"github.com/mparrett/weft/internal/weave"
)

// watch prints items as they change, for an agent that coordinates others: it
// can block on the next change instead of polling the board or folding the log
// itself. Each look folds the whole log, as the served board does every two
// seconds; the log is small and the fold is the one place state is derived, so
// a change here can never disagree with what `wv ls` would say.

// watchKey is what makes a change worth a line. A lease's expiry is left out:
// every wv call by its holder renews it, and that is not news.
type watchKey struct {
	state, owner, holder, mark string
	waits, met, declined       string
}

func keyOf(it itemJSON) watchKey {
	k := watchKey{state: it.State, owner: it.Owner, mark: it.MarkedBy}
	if it.Lease != nil {
		k.holder = it.Lease.Holder
	}
	var waits, met, declined []string
	for _, w := range it.Waits {
		waits = append(waits, w.Fact)
		if w.Met {
			met = append(met, w.Fact)
		}
		if w.Declined != nil {
			declined = append(declined, w.Fact+"\x00"+w.Declined.Text)
		}
	}
	k.waits, k.met, k.declined = strings.Join(waits, " "), strings.Join(met, " "), strings.Join(declined, " ")
	return k
}

type watchEventJSON struct {
	At string `json:"at"`
	// From is the state before, empty for an item seen for the first time.
	From string `json:"from"`
	To   string `json:"to"`
	// Changes names what moved: new, state, owner, holder, waits, met,
	// declined.
	Changes []string `json:"changes"`
	// Met and Declined are the waits that became met or were answered no in
	// this change, so a consumer need not compare the item with its last copy.
	Met      []string `json:"met,omitempty"`
	Declined []string `json:"declined,omitempty"`
	Item     itemJSON `json:"item"`
}

// watchDiff compares a fold with the last one. prev is keyed by item id and
// updated in place; an item it has not seen is new.
func watchDiff(prev map[string]itemJSON, items []itemJSON, at string) []watchEventJSON {
	var out []watchEventJSON
	for _, it := range items {
		old, seen := prev[it.ID]
		prev[it.ID] = it
		if !seen {
			out = append(out, watchEventJSON{At: at, To: it.State, Changes: []string{"new"}, Item: it})
			continue
		}
		a, b := keyOf(old), keyOf(it)
		if a == b {
			continue
		}
		ev := watchEventJSON{At: at, From: old.State, To: it.State, Item: it}
		for _, c := range []struct {
			name string
			x, y string
		}{{"state", a.state, b.state}, {"owner", a.owner, b.owner}, {"holder", a.holder, b.holder}, {"waits", a.waits, b.waits}} {
			if c.x != c.y {
				ev.Changes = append(ev.Changes, c.name)
			}
		}
		ev.Met = newlyIn(old.Waits, it.Waits, func(w waitJSON) bool { return w.Met })
		ev.Declined = newlyIn(old.Waits, it.Waits, func(w waitJSON) bool { return w.Declined != nil })
		if len(ev.Met) > 0 {
			ev.Changes = append(ev.Changes, "met")
		}
		if len(ev.Declined) > 0 {
			ev.Changes = append(ev.Changes, "declined")
		}
		if a.mark != b.mark && a.state == b.state {
			ev.Changes = append(ev.Changes, "state")
		}
		// A wait dropped while met changes the key with nothing above to show for it.
		if len(ev.Changes) == 0 {
			ev.Changes = []string{"waits"}
		}
		out = append(out, ev)
	}
	return out
}

// newlyIn is the facts whose waits pass test now and did not before.
func newlyIn(before, after []waitJSON, test func(waitJSON) bool) []string {
	was := map[string]bool{}
	for _, w := range before {
		if test(w) {
			was[w.Fact] = true
		}
	}
	var out []string
	for _, w := range after {
		if test(w) && !was[w.Fact] {
			out = append(out, w.Fact)
		}
	}
	sort.Strings(out)
	return out
}

func cmdWatch(e *env, args []string) int {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	every := fs.Duration("every", 2*time.Second, "how often to look")
	nsFlag := fs.String("ns", "", "only items in this `repo`")
	initial := fs.Bool("initial", false, "first print every open item once, as new")
	count := fs.Int("count", 0, "stop after this many changes (0: never)")
	sinceAt := fs.String("since", "", "report what changed after this `at` (a line's at), not only from now")
	timeout := fs.Duration("timeout", 0, "stop after this long, changes or not (0: never)")
	asJSON := fs.Bool("json", false, "one JSON object per line")
	if code, ok := parseFlags(e, fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(e.stderr, "wv watch: unexpected argument %q\n", fs.Arg(0))
		return exitUsage
	}
	if *every <= 0 || *count < 0 || *timeout < 0 {
		fmt.Fprintln(e.stderr, "wv watch: --every must be positive, --count and --timeout not negative")
		return exitUsage
	}
	var since *time.Time
	if *sinceAt != "" {
		if *initial {
			fmt.Fprintln(e.stderr, "wv watch: --since and --initial are two different starting points; give one")
			return exitUsage
		}
		t, err := time.Parse(time.RFC3339Nano, *sinceAt)
		if err != nil {
			fmt.Fprintf(e.stderr, "wv watch: --since wants a time like a line's at (%s): %v\n", stampNano(e.now()), err)
			return exitUsage
		}
		since = &t
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)
	var deadline <-chan time.Time
	if *timeout > 0 {
		t := time.NewTimer(*timeout)
		defer t.Stop()
		deadline = t.C
	}
	return watchLoop(e, watchOpts{every: *every, ns: *nsFlag, initial: *initial, since: since, count: *count, json: *asJSON}, stop, deadline)
}

type watchOpts struct {
	every   time.Duration
	ns      string
	initial bool
	since   *time.Time
	count   int
	json    bool
}

func watchLoop(e *env, o watchOpts, stop <-chan os.Signal, deadline <-chan time.Time) int {
	prev := map[string]itemJSON{}
	first, printed := true, 0
	if o.since != nil {
		// The state as it was then, folded from the events up to it, is the
		// baseline, so what changed between two watches is not lost. It is
		// taken a little early: an event stamped just before a look can be
		// written just after it. A change may then be reported twice, never
		// missed.
		items, _, err := watchItems(e, o.ns, o.since.Add(-sinceSlack))
		if err != nil {
			return fail(e, exitStore, o.json, err)
		}
		watchDiff(prev, items, "")
		first = false
	}
	tick := time.NewTicker(o.every)
	defer tick.Stop()
	for {
		// GitHub is asked at most once per freshness window, as before any
		// read; without it a pr: fact would only land when someone else looked.
		_, _ = e.observe(false)
		// Watching is being present: renew our own leases as any wv call
		// does. It writes only once a lease is partly used up.
		e.touch()
		// The time is read before the log, so a line never claims to have
		// seen more than this look did.
		now := e.now()
		items, st, err := watchItems(e, o.ns, now)
		if err != nil {
			return fail(e, exitStore, o.json, err)
		}
		at := stampNano(now)
		evs := watchDiff(prev, items, at)
		if first {
			first = false
			if !o.initial {
				evs = nil
			} else {
				// An item closed before the watch began is history, not news.
				kept := evs[:0]
				for _, ev := range evs {
					if ev.Item.State != weave.StateDone && ev.Item.State != weave.StateCancelled {
						kept = append(kept, ev)
					}
				}
				evs = kept
			}
		}
		width := idWidth(st)
		for _, ev := range evs {
			if err := printWatch(e, o.json, ev, width); err != nil {
				// stdout failed. A closed pipe never gets here: Go dies of SIGPIPE on
				// stdout, as any command would, at the first line after the close.
				return exitOK
			}
			printed++
			if o.count > 0 && printed >= o.count {
				return exitOK
			}
		}
		select {
		case <-stop:
			return exitOK
		case <-deadline:
			return exitOK
		case <-tick.C:
		}
	}
}

// sinceSlack is how far before --since the baseline is taken.
const sinceSlack = 2 * time.Second

// stampNano is the snapshot's time format: UTC, nine-digit fraction, so a
// line's at keeps its precision and can be handed back as --since.
func stampNano(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }

// watchItems is every item as of now, folded from the events stamped up to
// now: for the present that is the whole log, for a --since baseline the log
// as it stood then.
func watchItems(e *env, ns string, now time.Time) ([]itemJSON, *weave.State, error) {
	sto, _, err := openStore()
	if err != nil {
		return nil, nil, err
	}
	st, err := e.foldState(func(apply func(event.Event) error) error {
		return sto.Fold(func(ev event.Event) error {
			if at, ok := ev["at"].(string); ok {
				if t, err := time.Parse(time.RFC3339Nano, at); err == nil && t.After(now) {
					return nil
				}
			}
			return apply(ev)
		})
	})
	if err != nil {
		return nil, nil, err
	}
	var out []itemJSON
	for _, it := range st.Ordered() {
		if ns != "" && it.NS != ns {
			continue
		}
		out = append(out, toJSON(st, it, now))
	}
	return out, st, nil
}

func printWatch(e *env, asJSON bool, ev watchEventJSON, width int) error {
	if asJSON {
		b, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(e.stdout, "%s\n", b)
		return err
	}
	from := ev.From
	if from == "" {
		from = "new"
	}
	line := fmt.Sprintf("%s  %-7s → %-9s %s  %s  [%s]", ev.At, from, ev.To, cID(short(ev.Item.ID, width)), ev.Item.Title, ev.Item.NS)
	for _, f := range ev.Met {
		line += "  met " + f
	}
	for _, f := range ev.Declined {
		line += "  DECLINED " + f
	}
	_, err := fmt.Fprintln(e.stdout, line)
	return err
}
