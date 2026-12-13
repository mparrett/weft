package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/mparrett/weft/internal/actor"
	"github.com/mparrett/weft/internal/weave"
)

type producerJSON struct {
	Kind string `json:"kind"`
	Who  string `json:"who"`
	Item string `json:"item,omitempty"`
}

type waiterJSON struct {
	Item   itemJSON `json:"item"`
	Holder string   `json:"holder"`
	Ask    string   `json:"ask,omitempty"`
	// Sole is true when this fact is the item's only unmet wait: making the
	// fact true releases the item.
	Sole bool `json:"sole"`
}

type pendingJSON struct {
	Fact      string         `json:"fact"`
	Releases  int            `json:"releases"`
	Since     string         `json:"since,omitempty"`
	Producers []producerJSON `json:"producers"`
	Waiters   []waiterJSON   `json:"waiters"`
	Observed  *observedJSON  `json:"observed,omitempty"`
}

// observedJSON is the last look an adapter took at an unmet fact.
type observedJSON struct {
	Adapter string `json:"adapter"`
	At      string `json:"at"`
	Detail  string `json:"detail"`
	Dead    bool   `json:"dead,omitempty"`
}

// observedNote renders the last look with its age: stale upstream data shown
// as current is worse than none.
func observedNote(o *weave.Observation) string {
	if o == nil {
		return ""
	}
	note := fmt.Sprintf("%s adapter last saw: %s, at %s", o.Adapter, o.Detail, stamp(o.At))
	if o.Dead {
		return cBad(note + " — this can no longer come true as named")
	}
	return cDim(note)
}

func producersJSON(st *weave.State, fact string, now time.Time) []producerJSON {
	out := []producerJSON{}
	for _, p := range st.Producers(fact, now) {
		j := producerJSON{Kind: p.Kind, Who: p.Who}
		if p.Item != nil {
			j.Item = p.Item.ID
		}
		out = append(out, j)
	}
	return out
}

func pendingToJSON(st *weave.State, p *weave.Pending, now time.Time) pendingJSON {
	out := pendingJSON{Fact: p.Fact, Releases: p.Releases, Producers: producersJSON(st, p.Fact, now), Waiters: []waiterJSON{}}
	if !p.Since.IsZero() {
		out.Since = stamp(p.Since)
	}
	if o := p.Observed; o != nil {
		out.Observed = &observedJSON{Adapter: o.Adapter, At: stamp(o.At), Detail: o.Detail, Dead: o.Dead}
	}
	for _, it := range p.Waiters {
		out.Waiters = append(out.Waiters, waiterJSON{
			Item: toJSON(st, it, now), Holder: st.Holder(it, now),
			Ask: it.Ask(p.Fact), Sole: len(st.Unmet(it, now)) == 1,
		})
	}
	return out
}

// printWaiters lists the items waiting on a fact: who holds each one's
// context, and what they asked.
func printWaiters(e *env, st *weave.State, p *weave.Pending, width int, now time.Time) {
	if note := observedNote(p.Observed); note != "" {
		fmt.Fprintf(e.stdout, "    %s\n", note)
	}
	for _, it := range p.Waiters {
		also := ""
		if n := len(st.Unmet(it, now)); n > 1 {
			also = fmt.Sprintf("  (+%d other waits)", n-1)
		}
		fmt.Fprintf(e.stdout, "    %s  %s  %s  held by %s%s\n", cID(short(it.ID, width)), it.Title, cDim("["+it.NS+"]"), cWho(actorName(st.Holder(it, now))), cDim(also))
		if ask := it.Ask(p.Fact); ask != "" {
			fmt.Fprintf(e.stdout, "        %s\n", cAsk("ask: "+ask))
		}
	}
}

func pendingHeader(p *weave.Pending) string {
	// What answering it frees is the reason the list is in this order, so a
	// fact that frees something stands out from one that frees nothing yet.
	releases := fmt.Sprintf("releases %d of %d waiting", p.Releases, len(p.Waiters))
	if p.Releases > 0 {
		releases = cGood(releases)
	}
	return fmt.Sprintf("%s  %s%s", cFact(p.Fact), releases, cDim(", since "+stamp(p.Since)))
}

// readState is the preamble every view shares.
func (e *env) readState(asJSON bool) (*weave.State, string, int) {
	s, dir, err := openStore()
	if err != nil {
		return nil, "", fail(e, exitStore, asJSON, err)
	}
	st, err := e.foldState(s.Fold)
	if err != nil {
		return nil, "", fail(e, exitStore, asJSON, err)
	}
	return st, dir, exitOK
}

// cmdMine is the caller's own picture: what it is doing, what is ready and was
// last its own, and what it is waiting for. It is where an agent sees a wake.
func cmdMine(e *env, args []string) int {
	fs := flag.NewFlagSet("mine", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "machine-readable output")
	if code, ok := parseFlags(e, fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(e.stderr, "wv mine: unexpected argument %q\n", fs.Arg(0))
		return exitUsage
	}
	st, dir, code := e.readState(*asJSON)
	if st == nil {
		return code
	}
	by, _ := resolveActor(dir)
	now := e.now()
	width := idWidth(st)

	groups := map[string][]*weave.Item{}
	for _, it := range st.OwnedBy(by) {
		state := st.StateOf(it, now)
		// Someone else took an item this actor last owned only if they hold a
		// live lease, and a take changes the owner, so an owned item in doing
		// is always the caller's.
		groups[state] = append(groups[state], it)
	}
	// Items queued for whoever takes them are nobody's yet, but their waits
	// are the caller's to drop, so they are listed apart.
	queued := st.QueuedBy(by)
	if *asJSON {
		out := map[string][]itemJSON{}
		for _, state := range []string{weave.StateDoing, weave.StateReady, weave.StateWaiting} {
			out[state] = []itemJSON{}
			for _, it := range groups[state] {
				out[state] = append(out[state], toJSON(st, it, now))
			}
		}
		out["queued"] = []itemJSON{}
		for _, it := range queued {
			out["queued"] = append(out["queued"], toJSON(st, it, now))
		}
		printJSON(e, out)
		return exitOK
	}
	// detail prints an item with its answers and, while it waits, who can
	// land each unmet wait.
	detail := func(it *weave.Item) {
		fmt.Fprintln(e.stdout, itemLine(st, it, width, now))
		printAnswers(e, st, it, now)
		if st.StateOf(it, now) == weave.StateWaiting {
			for _, w := range st.Unmet(it, now) {
				who := cBad("nobody (orphan: see wv orphans)")
				if ps := st.Producers(w.Fact, now); len(ps) > 0 {
					names := make([]string, 0, len(ps))
					for _, p := range ps {
						names = append(names, cWho(actorName(p.Who)))
					}
					who = strings.Join(names, ", ")
				}
				fmt.Fprintf(e.stdout, "    %s  can be made true by %s\n", cFact(w.Fact), who)
			}
		}
	}
	for _, state := range []string{weave.StateDoing, weave.StateReady, weave.StateWaiting} {
		for _, it := range groups[state] {
			detail(it)
		}
	}
	if len(queued) > 0 {
		fmt.Fprintln(e.stdout, "queued by you, for whoever takes them:")
		for _, it := range queued {
			detail(it)
		}
	}
	return exitOK
}

// cmdWaiting answers "what is waiting on me" (D5): the user's unmet facts,
// the ones that release the most items first.
func cmdWaiting(e *env, args []string) int {
	fs := flag.NewFlagSet("waiting", flag.ContinueOnError)
	on := fs.String("on", "", "the user `handle` to answer for (default: yours)")
	asJSON := fs.Bool("json", false, "machine-readable output")
	if code, ok := parseFlags(e, fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(e.stderr, "wv waiting: unexpected argument %q\n", fs.Arg(0))
		return exitUsage
	}
	st, dir, code := e.readState(*asJSON)
	if st == nil {
		return code
	}
	handle := strings.TrimSpace(*on)
	if handle == "" {
		handle, _ = resolveHandle(dir)
	}
	now := e.now()
	pending := st.WaitingOn(handle, now)
	if *asJSON {
		out := []pendingJSON{}
		for _, p := range pending {
			out = append(out, pendingToJSON(st, p, now))
		}
		printJSON(e, out)
		return exitOK
	}
	width := idWidth(st)
	for _, p := range pending {
		fmt.Fprintln(e.stdout, pendingHeader(p))
		printWaiters(e, st, p, width, now)
	}
	return exitOK
}

// cmdWho answers "who do I talk to about X" (D10): who can make the fact
// true, and who is waiting on it with what question.
func cmdWho(e *env, args []string) int {
	fs := flag.NewFlagSet("who", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "machine-readable output")
	if code, ok := parseFlags(e, fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(e.stderr, "usage: wv who <fact>")
		return exitUsage
	}
	fact := strings.TrimSpace(fs.Arg(0))
	if err := weave.ValidateFact(fact); err != nil {
		return fail(e, exitRejected, *asJSON, err)
	}
	st, _, code := e.readState(*asJSON)
	if st == nil {
		return code
	}
	now := e.now()
	p := st.PendingFact(fact, now)
	if *asJSON {
		printJSON(e, struct {
			pendingJSON
			State factJSON `json:"state"`
		}{pendingToJSON(st, p, now), factToJSON(fact, st.Facts[fact])})
		return exitOK
	}
	width := idWidth(st)
	// A fact nobody has mentioned is not an error: asking about a name before
	// waiting on it is how a misspelling gets caught early.
	if st.Met(fact, now) {
		how := "true by the clock"
		if f := st.Facts[fact]; f != nil {
			how = factProvenance(st, f, width)
		}
		fmt.Fprintf(e.stdout, "%s  %s\n", cFact(fact), how)
		return exitOK
	}
	fmt.Fprintf(e.stdout, "%s  %s\n", cFact(fact), cState("not yet", 0))
	if d := st.Declined[fact]; d != nil {
		fmt.Fprintf(e.stdout, "  last answer: %s\n", declineText(d))
	}
	fmt.Fprintln(e.stdout, "  can be made true by")
	producers := st.Producers(fact, now)
	for _, pr := range producers {
		switch pr.Kind {
		case weave.ProducerItem:
			fmt.Fprintf(e.stdout, "    %s, by finishing %s\n", cWho(actorName(pr.Who)), itemLine(st, pr.Item, width, now))
		case weave.ProducerUser:
			fmt.Fprintf(e.stdout, "    %s, by asserting it\n", cWho(actorName(pr.Who)))
		case weave.ProducerAdapter:
			fmt.Fprintf(e.stdout, "    the %s adapter, by observing it\n", pr.Who)
		default:
			fmt.Fprintf(e.stdout, "    %s\n", pr.Who)
		}
	}
	if len(producers) == 0 {
		fmt.Fprintln(e.stdout, "    "+cBad("nobody: no open item makes it, it is no user's, and no adapter watches it"))
	}
	if len(p.Waiters) == 0 {
		if note := observedNote(p.Observed); note != "" {
			fmt.Fprintf(e.stdout, "  %s\n", note)
		}
		fmt.Fprintln(e.stdout, "  nothing is waiting on it")
		return exitOK
	}
	fmt.Fprintln(e.stdout, "  waiting on it")
	printWaiters(e, st, p, width, now)
	return exitOK
}

// cmdOrphans lists waited-on facts nobody can make true.
func cmdOrphans(e *env, args []string) int {
	fs := flag.NewFlagSet("orphans", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "machine-readable output")
	if code, ok := parseFlags(e, fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(e.stderr, "wv orphans: unexpected argument %q\n", fs.Arg(0))
		return exitUsage
	}
	st, _, code := e.readState(*asJSON)
	if st == nil {
		return code
	}
	now := e.now()
	orphans := st.Orphans(now)
	if *asJSON {
		out := []pendingJSON{}
		for _, p := range orphans {
			out = append(out, pendingToJSON(st, p, now))
		}
		printJSON(e, out)
		return exitOK
	}
	width := idWidth(st)
	for _, p := range orphans {
		fmt.Fprintln(e.stdout, pendingHeader(p))
		printWaiters(e, st, p, width, now)
	}
	return exitOK
}

// notifyTimeout bounds the notify command. It runs after the write has
// committed, in the foreground so its failure can be reported, and a hung
// notifier must not hang every register.
const notifyTimeout = 5 * time.Second

// notifyUser runs the store's notify= command for each new wait on a user's
// fact that is not yet true: the moment something starts waiting on a person.
//
// It runs after the commit and never changes the exit code (BUILD.md §5); a
// failing notifier is reported on stderr and nothing else. The command comes
// from the store's own config and is run by sh; the fact, ask and title reach
// it only as environment variables, never spliced into the command line, so a
// title cannot inject shell.
func (e *env) notifyUser(dir string, st *weave.State, it *weave.Item, waits []weave.Wait) {
	command := actor.ConfigValue(dir, "notify")
	if command == "" || it == nil {
		return
	}
	now := e.now()
	for _, w := range waits {
		n := weave.ParseFact(w.Fact)
		if n.Kind != weave.KindUser || st.Met(w.Fact, now) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
		cmd := exec.CommandContext(ctx, "sh", "-c", command)
		cmd.Env = append(os.Environ(),
			"WEAVE_NOTIFY_HANDLE="+n.Handle,
			"WEAVE_NOTIFY_FACT="+w.Fact,
			"WEAVE_NOTIFY_ASK="+w.Ask,
			"WEAVE_NOTIFY_ITEM="+it.ID,
			"WEAVE_NOTIFY_TITLE="+it.Title,
			"WEAVE_NOTIFY_HOLDER="+st.Holder(it, now),
		)
		cmd.Stdout, cmd.Stderr = e.stderr, e.stderr
		// The timeout has to end the whole command, not just the shell.
		// Killing only sh orphans whatever it started, and that child keeps
		// our stderr open: a caller reading wv through a pipe then blocks for
		// as long as the notifier lives. So it gets its own process group,
		// and the group is what is killed.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.WaitDelay = time.Second
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(e.stderr, "wv: notify command failed (the wait was recorded): %v\n", err)
		}
		cancel()
	}
}
