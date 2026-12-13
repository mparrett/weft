package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/mparrett/weft/internal/render"
	"github.com/mparrett/weft/internal/weave"
)

func idWidth(st *weave.State) int { return render.Width(st.IDs()) }

func short(id string, width int) string { return render.Short(id, width) }

// states snapshots every item's derived state, so a write can report what it
// woke by comparing against the state after it.
func states(st *weave.State, now time.Time) map[string]string {
	out := make(map[string]string, len(st.Items))
	for _, it := range st.Ordered() {
		out[it.ID] = st.StateOf(it, now)
	}
	return out
}

// woken returns the items a write released: waiting before, ready or doing
// after (doing when the item went straight back to a live owner, D6). An item
// that left waiting by being marked was closed, not released, and a caller
// picking up work from this list must never be handed it.
func woken(st *weave.State, before map[string]string, now time.Time) []*weave.Item {
	var out []*weave.Item
	for _, it := range st.Ordered() {
		if before[it.ID] == weave.StateWaiting && it.Mark == "" && st.StateOf(it, now) != weave.StateWaiting {
			out = append(out, it)
		}
	}
	return out
}

// leaseEndText says how an item's last lease ended, for `wv show`.
func leaseEndText(end *weave.LeaseEnd) string {
	switch end.How {
	case weave.EndedExpired:
		return fmt.Sprintf("%s's ran out at %s", actorName(end.Holder), stamp(end.At))
	case weave.EndedReleased:
		if end.By == end.Holder {
			return fmt.Sprintf("%s released it at %s", actorName(end.Holder), stamp(end.At))
		}
		return fmt.Sprintf("%s's released by %s at %s", actorName(end.Holder), actorName(end.By), stamp(end.At))
	default:
		return fmt.Sprintf("%s's ended at %s: %s added a wait", actorName(end.Holder), stamp(end.At), actorName(end.By))
	}
}

// itemLine is the one-line form of an item, shared by ls and every write's
// confirmation. A waiting item names what it waits on, because "waiting" alone
// sends the reader to a second command.
func itemLine(st *weave.State, it *weave.Item, width int, now time.Time) string {
	state := st.StateOf(it, now)
	line := fmt.Sprintf("%s  %s  %s  %s", cID(short(it.ID, width)), cState(state, 9), it.Title, cDim("["+it.NS+"]"))
	if unmet := st.Unmet(it, now); state == weave.StateWaiting {
		names := make([]string, 0, len(unmet))
		for _, w := range unmet {
			names = append(names, cFact(w.Fact))
		}
		line += "  <- " + strings.Join(names, ", ")
	}
	if l := st.LeaseOf(it, now); l != nil {
		line += fmt.Sprintf("  @ %s %s", cWho(actorName(l.Holder)), cDim("until "+stamp(l.Expires)))
	}
	// A declined wait rides on the one-line form of an open item, because an
	// item that woke on a "no" looks exactly like one that woke on a "yes"
	// everywhere else on this line.
	if it.Mark == "" {
		for _, w := range st.Declines(it, now) {
			line += "  " + cBad("!! declined: "+w.Fact)
		}
	}
	return line
}

// factProvenance says who made a fact true and how. A fact asserted on a
// user's behalf is marked here and nowhere else, so every view that prints a
// settled fact goes through this.
func factProvenance(st *weave.State, f *weave.Fact, width int) string {
	switch {
	case f == nil:
		return cDim("not yet")
	case f.Item != "":
		return fmt.Sprintf("made by item %s, done by %s at %s", short(f.Item, width), actorName(f.By), stamp(f.At))
	case f.Adapter != "":
		return fmt.Sprintf("observed by the %s adapter at %s", f.Adapter, stamp(f.At))
	case f.ForUser != "":
		// A relay is the one provenance a reader must not skim past.
		return cAsk(fmt.Sprintf("asserted FOR user %s by %s (relayed, not asserted by %s) at %s", f.ForUser, actorName(f.By), f.ForUser, stamp(f.At)) + answerText(f))
	}
	return fmt.Sprintf("asserted by %s at %s", actorName(f.By), stamp(f.At)) + answerText(f)
}

// answerText is what the asserter said along with the yes, "" if nothing.
func answerText(f *weave.Fact) string {
	if f.Answer == "" {
		return ""
	}
	return fmt.Sprintf(": %q", f.Answer)
}

// printAnswers lists, under an open item, what its waits were told: each
// "no" with its reason, and each "yes" that came with words. It is how the
// owner of a woken item reads the answer without a second command.
func printAnswers(e *env, st *weave.State, it *weave.Item, now time.Time) {
	for _, w := range it.Waits {
		switch f := st.Facts[w.Fact]; {
		case f != nil && f.Answer != "":
			fmt.Fprintf(e.stdout, "    %s  %s\n", cFact(w.Fact), factProvenance(st, f, idWidth(st)))
		case f == nil && w.Declined != nil && !st.Met(w.Fact, now):
			fmt.Fprintf(e.stdout, "    %s  %s\n", cFact(w.Fact), declineText(w.Declined))
		}
	}
}

func printEffects(e *env, st *weave.State, before map[string]string, asserted []string, width int, now time.Time) {
	for _, f := range asserted {
		fmt.Fprintf(e.stdout, "  asserted  %s\n", cFact(f))
	}
	for _, it := range woken(st, before, now) {
		fmt.Fprintf(e.stdout, "  woke      %s\n", itemLine(st, it, width, now))
	}
}

type waitJSON struct {
	Fact string `json:"fact"`
	Ask  string `json:"ask,omitempty"`
	Met  bool   `json:"met"`
	// Settled is how a met wait became true, carried on the wait itself so a
	// consumer never has to look the fact up elsewhere — and so a relayed
	// user: fact is marked here too.
	Settled *factJSON `json:"settled,omitempty"`
	// Declined is set when the wait was answered "no". Met is then false and
	// stays false: the item is no longer waiting on this, and it was not
	// approved.
	Declined *declineJSON `json:"declined,omitempty"`
}

type declineJSON struct {
	By      string `json:"by"`
	At      string `json:"at"`
	Source  string `json:"source"`
	ForUser string `json:"for_user,omitempty"`
	Text    string `json:"text"`
}

func declineToJSON(d *weave.Decline) *declineJSON {
	if d == nil {
		return nil
	}
	return &declineJSON{By: d.By, At: stamp(d.At), Source: d.Source, ForUser: d.ForUser, Text: d.Text}
}

// declineText is a decline in words. Like factProvenance, it is the one
// place a relayed "no" is marked as a relay.
func declineText(d *weave.Decline) string {
	who := "by " + actorName(d.By)
	if d.ForUser != "" {
		who = fmt.Sprintf("FOR user %s by %s (relayed, not said by %s)", d.ForUser, actorName(d.By), d.ForUser)
	}
	return cBad(fmt.Sprintf("DECLINED %s at %s: %q", who, stamp(d.At), d.Text))
}

type factJSON struct {
	Fact    string `json:"fact"`
	True    bool   `json:"true"`
	By      string `json:"by,omitempty"`
	At      string `json:"at,omitempty"`
	Source  string `json:"source,omitempty"`
	ForUser string `json:"for_user,omitempty"`
	Item    string `json:"item,omitempty"`
	Adapter string `json:"adapter,omitempty"`
	// SeenBy is who was reading when an adapter observed the fact. By is then
	// the adapter, because the reader did not decide anything.
	SeenBy string `json:"seen_by,omitempty"`
	// Answer is what was said along with the yes.
	Answer string `json:"answer,omitempty"`
}

// Ids for the two things that settle facts without being an actor.
const (
	clockID       = "clock"
	adapterPrefix = "adapter:"
)

type itemJSON struct {
	ID         string     `json:"id"`
	Title      string     `json:"title"`
	NS         string     `json:"ns"`
	Workstream string     `json:"workstream,omitempty"`
	State      string     `json:"state"`
	Owner      string     `json:"owner"`
	By         string     `json:"by"`
	At         string     `json:"at"`
	Waits      []waitJSON `json:"waits"`
	Makes      []factJSON `json:"makes"`
	Lease      *leaseJSON `json:"lease,omitempty"`
	// LeaseEnded is how the last lease ended, on an open item that holds
	// none: why a doing item went back to ready (or to waiting).
	LeaseEnded *leaseEndJSON `json:"lease_ended,omitempty"`
	MarkedBy   string        `json:"marked_by,omitempty"`
	MarkedAt   string        `json:"marked_at,omitempty"`
}

type leaseEndJSON struct {
	Holder string `json:"holder"`
	// How is "expired", "released" or "waiting" (a wait added while held).
	How string `json:"how"`
	At  string `json:"at"`
	By  string `json:"by,omitempty"`
}

type leaseJSON struct {
	Holder  string `json:"holder"`
	Expires string `json:"expires"`
	// TTLSeconds is the lease's length as taken, the measure of how much of
	// it is left: a renewal puts expires about one length out again, so time
	// left over it is "how close to lapsing", however long the item has been
	// held, and a short --ttl take starts full like any other.
	TTLSeconds int64 `json:"ttl_seconds"`
	// Woken is true for a lease no event recorded: the item's last wait landed
	// and it went back to its live last owner.
	Woken bool `json:"woken,omitempty"`
}

func factToJSON(name string, f *weave.Fact) factJSON {
	if f == nil {
		return factJSON{Fact: name}
	}
	return factJSON{Fact: name, True: true, By: f.By, At: stamp(f.At), Source: f.Source, ForUser: f.ForUser, Item: f.Item, Adapter: f.Adapter, Answer: f.Answer}
}

// settledJSON is factToJSON for any met fact, including one the clock made
// true, which has no record in the log. nil when the fact is not yet true.
func settledJSON(st *weave.State, name string, now time.Time) *factJSON {
	if !st.Met(name, now) {
		return nil
	}
	if f := st.Facts[name]; f != nil {
		out := factToJSON(name, f)
		// Only here and on the board is an observed fact "by" its adapter.
		// factToJSON keeps the recording actor, which is what who/assert/makes
		// have always printed and what their consumers read as an actor id.
		if f.Adapter != "" {
			out.By, out.SeenBy = adapterPrefix+f.Adapter, f.By
		}
		return &out
	}
	n := weave.ParseFact(name)
	return &factJSON{Fact: name, True: true, By: clockID, At: stamp(n.When), Source: "observed"}
}

func toJSON(st *weave.State, it *weave.Item, now time.Time) itemJSON {
	out := itemJSON{
		ID: it.ID, Title: it.Title, NS: it.NS, Workstream: it.Workstream,
		State: st.StateOf(it, now), Owner: it.Owner, By: it.By, At: stamp(it.At),
		Waits: []waitJSON{}, Makes: []factJSON{},
	}
	for _, w := range it.Waits {
		wj := waitJSON{Fact: w.Fact, Ask: w.Ask, Met: st.Met(w.Fact, now), Settled: settledJSON(st, w.Fact, now)}
		if !wj.Met {
			wj.Declined = declineToJSON(w.Declined)
		}
		out.Waits = append(out.Waits, wj)
	}
	for _, m := range it.Makes {
		out.Makes = append(out.Makes, factToJSON(m, st.Facts[m]))
	}
	if it.Mark != "" {
		out.MarkedBy, out.MarkedAt = it.MarkBy, stamp(it.MarkAt)
	}
	if end := st.LeaseEnd(it, now); end != nil {
		out.LeaseEnded = &leaseEndJSON{Holder: end.Holder, How: end.How, At: stamp(end.At), By: end.By}
	}
	if l := st.LeaseOf(it, now); l != nil {
		out.Lease = &leaseJSON{Holder: l.Holder, Expires: stamp(l.Expires), TTLSeconds: int64(l.Length / time.Second), Woken: l.Woken}
	}
	return out
}

func wokenJSON(st *weave.State, before map[string]string, now time.Time) []itemJSON {
	out := []itemJSON{}
	for _, it := range woken(st, before, now) {
		out = append(out, toJSON(st, it, now))
	}
	return out
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func printJSON(e *env, v any) {
	enc := json.NewEncoder(e.stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func printItem(e *env, st *weave.State, it *weave.Item, width int, asJSON bool) {
	if asJSON {
		printJSON(e, toJSON(st, it, e.now()))
		return
	}
	fmt.Fprintln(e.stdout, itemLine(st, it, width, e.now()))
}

func cmdLs(e *env, args []string) int {
	fs := flag.NewFlagSet("ls", flag.ContinueOnError)
	all := fs.Bool("all", false, "include done and cancelled items")
	state := fs.String("state", "", "only items in this `state`: waiting, ready, doing, done or cancelled")
	nsFlag := fs.String("ns", "", "only items in this `repo`")
	asJSON := fs.Bool("json", false, "machine-readable output")
	if code, ok := parseFlags(e, fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(e.stderr, "wv ls: unexpected argument %q\n", fs.Arg(0))
		return exitUsage
	}
	switch *state {
	case "", weave.StateWaiting, weave.StateReady, weave.StateDoing, weave.StateDone, weave.StateCancelled:
	default:
		fmt.Fprintf(e.stderr, "wv ls: unknown state %q (want waiting, ready, doing, done or cancelled)\n", *state)
		return exitUsage
	}
	s, _, err := openStore()
	if err != nil {
		return fail(e, exitStore, *asJSON, err)
	}
	st, err := e.foldState(s.Fold)
	if err != nil {
		return fail(e, exitStore, *asJSON, err)
	}
	now := e.now()
	width := idWidth(st)
	out := []itemJSON{}
	for _, it := range st.Ordered() {
		is := st.StateOf(it, now)
		if *state != "" && is != *state {
			continue
		}
		if *state == "" && !*all && it.Mark != "" {
			continue
		}
		if *nsFlag != "" && it.NS != *nsFlag {
			continue
		}
		if *asJSON {
			out = append(out, toJSON(st, it, now))
			continue
		}
		fmt.Fprintln(e.stdout, itemLine(st, it, width, now))
	}
	if *asJSON {
		printJSON(e, out)
	}
	return exitOK
}

func cmdShow(e *env, args []string) int {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "machine-readable output")
	if code, ok := parseFlags(e, fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(e.stderr, "usage: wv show <item>")
		return exitUsage
	}
	s, _, err := openStore()
	if err != nil {
		return fail(e, exitStore, *asJSON, err)
	}
	st, err := e.foldState(s.Fold)
	if err != nil {
		return fail(e, exitStore, *asJSON, err)
	}
	it, err := st.Resolve(fs.Arg(0))
	if err != nil {
		return fail(e, codeFor(err), *asJSON, err)
	}
	now := e.now()
	if *asJSON {
		printJSON(e, toJSON(st, it, now))
		return exitOK
	}
	width := idWidth(st)
	row := func(k, v string) { fmt.Fprintf(e.stdout, "  %-11s %s\n", k, v) }
	fmt.Fprintf(e.stdout, "%s  %s\n", cID(short(it.ID, width)), cWho(it.Title))
	row("state", cState(st.StateOf(it, now), 0))
	row("ns", it.NS)
	if it.Workstream != "" {
		row("workstream", it.Workstream)
	}
	if l := st.LeaseOf(it, now); l != nil {
		how := ""
		if l.Woken {
			how = " (woken: its last wait landed while they were live)"
		}
		row("doing", fmt.Sprintf("%s until %s%s", actorName(l.Holder), stamp(l.Expires), how))
	} else {
		if it.Owner == "" && it.Mark != "" {
			row("owner", "none")
		} else if it.Owner == "" {
			row("owner", "none: whoever takes it")
		} else {
			row("owner", actorName(it.Owner)+" (last)")
		}
		if end := st.LeaseEnd(it, now); end != nil {
			row("lease", leaseEndText(end))
		}
	}
	row("registered", fmt.Sprintf("%s by %s", stamp(it.At), actorName(it.By)))
	if it.Mark != "" {
		row(it.Mark, fmt.Sprintf("%s by %s", stamp(it.MarkAt), actorName(it.MarkBy)))
	}
	if len(it.Waits) > 0 {
		fmt.Fprintln(e.stdout, "  waits")
		for _, w := range it.Waits {
			box, detail := "[ ]", ""
			if st.Met(w.Fact, now) {
				box = cGood("[x]")
				if f := st.Facts[w.Fact]; f != nil {
					detail = "  " + factProvenance(st, f, width)
				}
			} else if w.Declined != nil {
				box, detail = cBad("[-]"), "  "+declineText(w.Declined)
			} else if w.Ask != "" {
				detail = "  " + cAsk("ask: "+w.Ask)
			}
			fmt.Fprintf(e.stdout, "    %s %s%s\n", box, cFact(w.Fact), detail)
		}
	}
	if len(it.Makes) > 0 {
		fmt.Fprintln(e.stdout, "  makes")
		for _, m := range it.Makes {
			fmt.Fprintf(e.stdout, "    %s  %s\n", cFact(m), factProvenance(st, st.Facts[m], width))
		}
	}
	return exitOK
}
