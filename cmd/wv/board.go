package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mparrett/weft/internal/weave"
)

// boardVersion is the schema version of `wv board --json` (docs/WEAVE.md §5).
// The pages that draw the board (board.html, lanes.html) read only this
// document, as may pages built elsewhere, so a field removed or changed in
// meaning bumps it. A field lanes.html reads is not checked by any test:
// change one, and replay a few `wv board --lanes` pages in a browser.
const boardVersion = 1

// boardMarker is the single injection point in the page template.
const boardMarker = "/*BOARD_DATA*/null"

//go:embed board.html
var boardTemplate string

// lanesTemplate draws the same snapshot as D13's lanes, animating from the
// last snapshot it drew in that browser. board.html stays the plain view:
// tables that work anywhere and show every field.
//
//go:embed lanes.html
var lanesTemplate string

const defaultBoardSince = 24 * time.Hour

type boardJSON struct {
	Version int    `json:"version"`
	At      string `json:"at"`
	// Since is the start of the window done and settled are drawn from.
	Since   string         `json:"since"`
	Columns []boardColumn  `json:"columns"`
	Lanes   []boardLane    `json:"lanes"`
	Ready   []itemJSON     `json:"ready"`
	Doing   []boardBay     `json:"doing"`
	Done    []itemJSON     `json:"done"`
	Settled []boardSettled `json:"settled"`
	Agents  []boardAgent   `json:"agents"`
}

// boardColumn is one unmet fact that some open item waits on.
type boardColumn struct {
	Fact      string         `json:"fact"`
	Since     string         `json:"since"`
	Waiters   int            `json:"waiters"`
	Releases  int            `json:"releases"`
	Orphan    bool           `json:"orphan"`
	Dead      bool           `json:"dead"`
	Detail    string         `json:"detail,omitempty"`
	Producers []producerJSON `json:"producers"`
}

// boardLane is the waiting items that share one exact set of unmet waits.
type boardLane struct {
	Key   string     `json:"key"`
	Waits []string   `json:"waits"`
	Items []itemJSON `json:"items"`
}

type boardBay struct {
	Agent string     `json:"agent"`
	Items []itemJSON `json:"items"`
}

type boardSettled struct {
	Fact    string `json:"fact"`
	At      string `json:"at"`
	By      string `json:"by"`
	Source  string `json:"source"`
	ForUser string `json:"for_user,omitempty"`
	Item    string `json:"item,omitempty"`
	SeenBy  string `json:"seen_by,omitempty"`
	Answer  string `json:"answer,omitempty"`
}

type boardAgent struct {
	ID   string `json:"id"`
	Kind string `json:"kind"` // agent | user | adapter | clock
	// LastSeen and Live are absent for the adapter and the clock, which are
	// not actors and write nothing.
	LastSeen string `json:"last_seen,omitempty"`
	Live     *bool  `json:"live,omitempty"`
	Doing    int    `json:"doing"`
	Ready    int    `json:"ready"`
	Waiting  int    `json:"waiting"`
}

// precise renders a time the page orders by. Second precision is not enough:
// the page replays settled facts newer than the previous snapshot's `at`, and
// two things in one second would compare equal.
//
// The fraction is fixed-width. RFC3339Nano trims trailing zeros, and then the
// strings stop sorting chronologically ("…:21Z" above "…:21.5Z"), which is
// exactly the comparison a page makes.
func precise(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }

func agentKind(id string) string {
	switch {
	case id == clockID:
		return "clock"
	case strings.HasPrefix(id, adapterPrefix):
		return "adapter"
	case weave.IsUser(id):
		return "user"
	}
	return "agent"
}

// boardProducers is producersJSON with ids the agents list also carries.
func boardProducers(st *weave.State, fact string, now time.Time) []producerJSON {
	out := producersJSON(st, fact, now)
	for i := range out {
		switch out[i].Kind {
		case weave.ProducerAdapter:
			out[i].Who = adapterPrefix + out[i].Who
		case weave.ProducerClock:
			out[i].Who = clockID
		}
	}
	return out
}

// buildBoard derives the whole snapshot from one fold at one instant. Every
// ordering rule the page relies on is applied here, so the page only draws:
// columns in first-seen order, lanes busiest first, done and settled newest
// first.
func buildBoard(st *weave.State, now time.Time, since time.Duration) boardJSON {
	from := now.Add(-since)
	b := boardJSON{
		Version: boardVersion, At: precise(now), Since: precise(from),
		Columns: []boardColumn{}, Lanes: []boardLane{}, Ready: []itemJSON{},
		Doing: []boardBay{}, Done: []itemJSON{}, Settled: []boardSettled{}, Agents: []boardAgent{},
	}
	agents := map[string]*boardAgent{}
	agent := func(id string) *boardAgent {
		if id == "" {
			return nil
		}
		a := agents[id]
		if a == nil {
			a = &boardAgent{ID: id, Kind: agentKind(id)}
			agents[id] = a
		}
		return a
	}

	// Columns, and each fact's position for ordering a lane's waits.
	column := map[string]int{}
	orphan := map[string]bool{}
	for _, p := range st.Orphans(now) {
		orphan[p.Fact] = true
	}
	for i, p := range st.PendingFacts(now) {
		column[p.Fact] = i
		c := boardColumn{
			Fact: p.Fact, Since: precise(p.Since), Waiters: len(p.Waiters), Releases: p.Releases,
			Orphan: orphan[p.Fact], Producers: boardProducers(st, p.Fact, now),
		}
		if o := p.Observed; o != nil {
			c.Dead, c.Detail = o.Dead, o.Detail
		}
		for _, pr := range c.Producers {
			agent(pr.Who)
		}
		b.Columns = append(b.Columns, c)
	}

	// Items, by state.
	lanes := map[string]*boardLane{}
	var laneOrder []string
	bays := map[string]*boardBay{}
	var bayOrder []string
	longest := map[string]time.Duration{} // per owner, for liveness
	var done []*weave.Item
	leased := map[string]bool{} // holders of a live lease
	for _, it := range st.Ordered() {
		if it.Mark != "" {
			if !it.MarkAt.Before(from) {
				done = append(done, it)
			}
			continue
		}
		holder := st.Holder(it, now)
		a := agent(holder)
		if ttl := it.LeaseTTL(); ttl > longest[holder] {
			longest[holder] = ttl
		}
		switch st.StateOf(it, now) {
		case weave.StateWaiting:
			var waits []string
			for _, w := range st.Unmet(it, now) {
				waits = append(waits, w.Fact)
			}
			sort.SliceStable(waits, func(i, j int) bool { return column[waits[i]] < column[waits[j]] })
			// Fact names hold no whitespace, so a space cannot appear inside one
			// and the joined key is unambiguous.
			key := strings.Join(waits, " ")
			l := lanes[key]
			if l == nil {
				l = &boardLane{Key: key, Waits: waits}
				lanes[key] = l
				laneOrder = append(laneOrder, key)
			}
			l.Items = append(l.Items, toJSON(st, it, now))
			if a != nil {
				a.Waiting++
			}
		case weave.StateDoing:
			bay := bays[holder]
			if bay == nil {
				bay = &boardBay{Agent: holder}
				bays[holder] = bay
				bayOrder = append(bayOrder, holder)
			}
			bay.Items = append(bay.Items, toJSON(st, it, now))
			leased[holder] = true
			if a != nil {
				a.Doing++
			}
		default:
			b.Ready = append(b.Ready, toJSON(st, it, now))
			if a != nil {
				a.Ready++
			}
		}
	}
	for _, key := range laneOrder {
		b.Lanes = append(b.Lanes, *lanes[key])
	}
	// Busiest first; a stable sort keeps first-seen order among equals.
	sort.SliceStable(b.Lanes, func(i, j int) bool { return len(b.Lanes[i].Items) > len(b.Lanes[j].Items) })
	for _, holder := range bayOrder {
		b.Doing = append(b.Doing, *bays[holder])
	}
	// Newest first, on the event's own time: the rendered stamp has second
	// precision and two items closed in one second would tie.
	sort.SliceStable(done, func(i, j int) bool { return done[i].MarkAt.After(done[j].MarkAt) })
	for _, it := range done {
		b.Done = append(b.Done, toJSON(st, it, now))
	}

	// Facts settled inside the window: the ones in the log, and the time:
	// facts the clock made true, which have no event.
	seenTime := map[string]bool{}
	for _, it := range st.Ordered() {
		for _, w := range it.Waits {
			n := weave.ParseFact(w.Fact)
			if n.Kind != weave.KindTime || seenTime[w.Fact] || n.When.IsZero() || n.When.After(now) || n.When.Before(from) {
				continue
			}
			seenTime[w.Fact] = true
			b.Settled = append(b.Settled, boardSettled{Fact: w.Fact, At: precise(n.When), By: clockID, Source: "observed"})
		}
	}
	for name, f := range st.Facts {
		if f.At.Before(from) {
			continue
		}
		s := boardSettled{Fact: name, At: precise(f.At), By: f.By, Source: f.Source, ForUser: f.ForUser, Item: f.Item, Answer: f.Answer}
		if f.Adapter != "" {
			s.By, s.SeenBy = adapterPrefix+f.Adapter, f.By
		}
		b.Settled = append(b.Settled, s)
	}
	// Newest first, the fact name breaking ties so the order never depends on
	// map iteration.
	sort.Slice(b.Settled, func(i, j int) bool {
		if b.Settled[i].At != b.Settled[j].At {
			return b.Settled[i].At > b.Settled[j].At
		}
		return b.Settled[i].Fact < b.Settled[j].Fact
	})
	for _, s := range b.Settled {
		agent(s.By)
		// The person a fact was relayed for is on the board too, so the page
		// can draw whose fact it was.
		if s.ForUser != "" {
			agent("user:" + s.ForUser)
		}
	}

	// Agents: everyone the rest of the document names. Liveness is from the
	// log alone, against the longest TTL among the actor's own open items —
	// what the wake rule would use for it — and the default if it has none.
	for id, a := range agents {
		if a.Kind == "adapter" || a.Kind == "clock" {
			continue
		}
		window := longest[id]
		if window == 0 {
			window = weave.DefaultTTL
		}
		// A live lease is liveness too. A long --ttl lease is renewed only near
		// its end, so its holder can be silent for longer than the window while
		// LeaseOf still says it is doing the work; the board must not show an
		// occupied bay under a dead agent.
		live := leased[id] || st.LiveAt(id, now, window)
		a.Live = &live
		if last, ok := st.LastSeen(id, now); ok {
			a.LastSeen = precise(last)
		}
	}
	for _, a := range agents {
		b.Agents = append(b.Agents, *a)
	}
	rank := map[string]int{"agent": 0, "user": 1, "adapter": 2, "clock": 3}
	sort.Slice(b.Agents, func(i, j int) bool {
		if rank[b.Agents[i].Kind] != rank[b.Agents[j].Kind] {
			return rank[b.Agents[i].Kind] < rank[b.Agents[j].Kind]
		}
		return b.Agents[i].ID < b.Agents[j].ID
	})
	return b
}

// boardPath is where `wv board` writes by default.
func boardPath(name string) (string, error) {
	base := os.Getenv("XDG_CACHE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".cache")
	}
	return filepath.Join(base, "weave", name), nil
}

// renderBoard injects the snapshot into the page template. json.Marshal
// escapes <, > and & (and U+2028/9), so no title or fact name can close the
// script element it lands in.
func renderBoard(tmpl string, b boardJSON) ([]byte, error) {
	if strings.Count(tmpl, boardMarker) != 1 {
		return nil, fmt.Errorf("the board template must contain %q exactly once", boardMarker)
	}
	data, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	return bytes.Replace([]byte(tmpl), []byte(boardMarker), data, 1), nil
}

// cmdBoard writes the board (D13): a snapshot of everything the board
// draws, as JSON, or as one static page with that JSON inside it. The page is
// read-only by construction: it is a file, and it holds no way to write.
func cmdBoard(e *env, args []string) int {
	fs := flag.NewFlagSet("board", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the snapshot as JSON instead of writing the page")
	out := fs.String("o", "", "output `file`, or - for stdout (default: $XDG_CACHE_HOME/weave/board.html)")
	since := fs.Duration("since", defaultBoardSince, "how far back done items and settled facts go")
	lanes := fs.Bool("lanes", false, "write the lanes page instead of the plain one (default file: lanes.html)")
	serve := fs.Bool("serve", false, "serve the lanes page live instead of writing a file; Ctrl-C stops")
	answer := fs.Bool("answer", false, "with --serve, let the page answer your own user: facts, as you (loopback only, unless --whois)")
	addr := fs.String("addr", "127.0.0.1:0", "with --serve, the `host:port` to listen on (port 0 picks a free one)")
	var whoisPairs []string
	fs.Func("whois", "with --answer on a tailnet `LOGIN=HANDLE`: a request from that tailnet login (as `tailscale whois` names it) answers as user:HANDLE; repeat for each person", func(v string) error {
		whoisPairs = append(whoisPairs, v)
		return nil
	})
	if code, ok := parseFlags(e, fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 || *since <= 0 || (*asJSON && *lanes) || (*serve && (*asJSON || *lanes || *out != "")) || (*answer && !*serve) || (len(whoisPairs) > 0 && !*answer) {
		fmt.Fprintln(e.stderr, "usage: wv board [--json | --lanes] [-o file] [--since duration]\n       wv board --serve [--addr host:port] [--since duration] [--answer [--whois LOGIN=HANDLE]...]")
		return exitUsage
	}
	addrSet := false
	fs.Visit(func(f *flag.Flag) { addrSet = addrSet || f.Name == "addr" })
	if addrSet && !*serve {
		fmt.Fprintln(e.stderr, "wv board: --addr is for --serve")
		return exitUsage
	}
	if *serve {
		var whois map[string]string
		if len(whoisPairs) > 0 {
			var err error
			if whois, err = parseWhois(whoisPairs); err != nil {
				fmt.Fprintf(e.stderr, "wv board: %v\n", err)
				return exitUsage
			}
		}
		return runServe(e, *addr, *since, *answer, whois)
	}
	st, _, code := e.readState(*asJSON)
	if st == nil {
		return code
	}
	// One instant for the whole snapshot: a page diffing two snapshots needs
	// every derived state in one of them to be from the same moment.
	b := buildBoard(st, e.now(), *since)
	if *asJSON {
		printJSON(e, b)
		return exitOK
	}
	tmpl, name := boardTemplate, "board.html"
	if *lanes {
		tmpl, name = lanesTemplate, "lanes.html"
	}
	page, err := renderBoard(tmpl, b)
	if err != nil {
		return fail(e, exitStore, false, err)
	}
	if *out == "-" {
		_, _ = e.stdout.Write(page)
		return exitOK
	}
	path := *out
	if path == "" {
		if path, err = boardPath(name); err != nil {
			return fail(e, exitStore, false, err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fail(e, exitStore, false, err)
	}
	if err := os.WriteFile(path, page, 0o644); err != nil {
		return fail(e, exitStore, false, err)
	}
	fmt.Fprintln(e.stdout, path)
	return exitOK
}
