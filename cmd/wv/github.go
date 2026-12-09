package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mparrett/weft/internal/event"
	"github.com/mparrett/weft/internal/importer"
	"github.com/mparrett/weft/internal/weave"
)

// The GitHub adapter (D11): it turns what GitHub says about an issue or pull
// request into facts. It creates facts only, never items, and it only ever
// looks at facts some open item is waiting on.

const adapterGitHub = "gh"

// ghRun is the shell-out to gh, a variable so tests never reach the network.
var ghRun importer.Runner = importer.Exec

// ghPredicates are the fact predicates the adapter can decide. Anything else
// under a gh: or pr: ref is a plain fact that someone asserts.
var ghPredicates = map[string]bool{"merged": true, "closed": true, "approved": true, "ci-green": true}

// githubAdapter names the adapter for a fact it watches, "" otherwise.
func githubAdapter(n weave.FactName) string {
	if n.Kind != weave.KindWorld || !ghPredicates[n.Predicate] {
		return ""
	}
	if _, _, ok := ghTarget(n.Ref); !ok {
		return ""
	}
	return adapterGitHub
}

// ghTarget splits a weft-style ref into repo and number. Both schemes are
// accepted for a pull request: weft writes pr:, and people write gh:.
func ghTarget(ref string) (repo string, number int, ok bool) {
	scheme, rest, found := strings.Cut(ref, ":")
	if !found || (scheme != "gh" && scheme != "pr") {
		return "", 0, false
	}
	repo, number, err := importer.ParseTarget(rest)
	return repo, number, err == nil && number > 0
}

// ghView is what one look at an issue or pull request reported.
type ghView struct {
	State          string `json:"state"` // open | closed | merged, lowercased
	ReviewDecision string `json:"reviewDecision"`
	Head           string `json:"headRefOid"`
	Checks         []struct {
		Status     string `json:"status"`     // check runs
		Conclusion string `json:"conclusion"` // check runs
		State      string `json:"state"`      // commit statuses
	} `json:"statusCheckRollup"`
	// full is false when only the state was fetched (the issues endpoint).
	full bool
}

// ghFetch looks at one issue or pull request. needPR asks for review, head and
// checks, which only `gh pr view` has; without it the issues endpoint answers
// for issues and pull requests alike, through the same call weft import makes.
func ghFetch(run importer.Runner, repo string, number int, needPR bool) (ghView, error) {
	if !needPR {
		it, err := importer.One(run, repo, number)
		return ghView{State: it.State}, err
	}
	raw, err := run("pr", "view", strconv.Itoa(number), "--repo", repo,
		"--json", "state,reviewDecision,headRefOid,statusCheckRollup")
	if err != nil {
		return ghView{}, err
	}
	var v ghView
	if err := json.Unmarshal(raw, &v); err != nil {
		return ghView{}, &importer.ErrUnavailable{Err: err, Detail: "gh pr view returned unreadable JSON for " + repo}
	}
	v.State = strings.ToLower(strings.TrimSpace(v.State))
	v.full = true
	return v, nil
}

// ghNeedsPR reports whether deciding a fact takes more than the state.
func ghNeedsPR(n weave.FactName) bool {
	return n.Version != "" || n.Predicate == "approved" || n.Predicate == "ci-green"
}

// ghJudge decides one fact from one look. dead means the fact can no longer
// come true as named.
func ghJudge(n weave.FactName, v ghView) (met, dead bool, detail string) {
	// A version pins the fact to a head commit (D8). Once the head has moved,
	// the pinned fact is about a commit that is no longer the pull request:
	// whoever waits on it wants a new fact for the new head, not this one.
	if n.Version != "" && v.Head != "" && !strings.HasPrefix(v.Head, n.Version) {
		head := v.Head
		if len(head) > 7 {
			head = head[:7]
		}
		return false, true, fmt.Sprintf("superseded: the head is now %s, not %s", head, n.Version)
	}
	closedUnmerged := v.State == "closed"
	switch n.Predicate {
	case "merged":
		switch {
		case v.State == "merged":
			return true, false, "merged"
		case closedUnmerged:
			return false, true, "closed without merging"
		}
		return false, false, "open"
	case "closed":
		if v.State == "closed" || v.State == "merged" {
			return true, false, v.State
		}
		return false, false, "open"
	case "approved":
		if v.ReviewDecision == "APPROVED" {
			return true, false, "approved"
		}
		if closedUnmerged {
			return false, true, "closed without merging"
		}
		if v.ReviewDecision == "" {
			return false, false, "no review decision"
		}
		return false, false, "review: " + strings.ToLower(strings.ReplaceAll(v.ReviewDecision, "_", " "))
	case "ci-green":
		var pending, failing int
		for _, c := range v.Checks {
			switch {
			case c.State != "": // a commit status
				switch c.State {
				case "SUCCESS":
				case "PENDING", "EXPECTED":
					pending++
				default:
					failing++
				}
			case c.Status != "COMPLETED":
				pending++
			default:
				switch c.Conclusion {
				case "SUCCESS", "NEUTRAL", "SKIPPED":
				default:
					failing++
				}
			}
		}
		switch {
		case failing > 0:
			return false, false, fmt.Sprintf("%d of %d checks failing", failing, len(v.Checks))
		case pending > 0:
			return false, false, fmt.Sprintf("%d of %d checks pending", pending, len(v.Checks))
		case len(v.Checks) == 0:
			// No checks is not green: a repo whose CI has not started yet
			// reports none, and calling that green releases work too early.
			if closedUnmerged {
				return false, true, "closed without merging"
			}
			return false, false, "no checks reported"
		}
		return true, false, fmt.Sprintf("%d checks green", len(v.Checks))
	}
	return false, false, ""
}

// defaultObserveEvery is how stale a look may be before a read looks again.
const defaultObserveEvery = 5 * time.Minute

// resolveObserveEvery returns the freshness window, 0 for "never look on a
// read": $WEAVE_OBSERVE_EVERY is a duration, or "off".
func resolveObserveEvery() time.Duration {
	v := strings.TrimSpace(os.Getenv("WEAVE_OBSERVE_EVERY"))
	if v == "off" {
		return 0
	}
	if d, err := time.ParseDuration(v); err == nil && d > 0 {
		return d
	}
	return defaultObserveEvery
}

// The look cache records when each fact was last checked. It is not in the log
// because "looked again, nothing changed" is not a fact worth a record — the
// log only grows when what upstream says changes — and it is a cache in the
// strict sense: deleting it costs one extra look per fact and nothing else.
func lookCachePath(dir string) string { return filepath.Join(dir, "observe-cache.json") }

func loadLooks(dir string) map[string]time.Time {
	out := map[string]time.Time{}
	raw, err := os.ReadFile(lookCachePath(dir))
	if err != nil {
		return out
	}
	// A cache that does not parse is an empty cache.
	_ = json.Unmarshal(raw, &out)
	return out
}

func saveLooks(dir string, looks map[string]time.Time) {
	raw, err := json.Marshal(looks)
	if err != nil {
		return
	}
	tmp := lookCachePath(dir) + ".tmp"
	if os.WriteFile(tmp, raw, 0o644) == nil {
		_ = os.Rename(tmp, lookCachePath(dir))
	}
}

// looked is the outcome of checking one fact.
type looked struct {
	Fact   string `json:"fact"`
	Met    bool   `json:"met"`
	Dead   bool   `json:"dead,omitempty"`
	Detail string `json:"detail,omitempty"`
	// Error is set when gh could not be asked; the fact was not judged.
	Error string `json:"error,omitempty"`
	// Changed is true when the look said something new and was written.
	Changed bool `json:"changed"`
}

// observe checks the pending facts the adapter watches that are due a look
// (all of them under force), and records what changed.
//
// It never fails the command it runs ahead of: gh being missing or logged out
// leaves the facts "not yet", which is true, and says so once on stderr.
// Unchanged upstream appends nothing (EVENTS.md §3.9's rule, here too).
func (e *env) observe(force bool) []looked {
	every := resolveObserveEvery()
	if !force && every == 0 {
		return nil
	}
	s, dir, err := openStore()
	if err != nil {
		return nil
	}
	st, err := e.foldState(s.Fold)
	if err != nil {
		return nil
	}
	now := e.now()
	looks := loadLooks(dir)

	type target struct {
		repo   string
		number int
	}
	groups := map[target][]string{}
	var order []target
	for _, p := range st.PendingFacts(now) {
		n := weave.ParseFact(p.Fact)
		if githubAdapter(n) == "" {
			continue
		}
		if last, ok := looks[p.Fact]; !force && ok && now.Sub(last) < every {
			continue
		}
		repo, number, _ := ghTarget(n.Ref)
		t := target{repo, number}
		if _, seen := groups[t]; !seen {
			order = append(order, t)
		}
		groups[t] = append(groups[t], p.Fact)
	}
	if len(order) == 0 {
		return nil
	}

	var out []looked
	var events []event.Event
	by, _ := resolveActor(dir)
	warned := false
	for _, t := range order {
		facts := groups[t]
		needPR := false
		for _, f := range facts {
			needPR = needPR || ghNeedsPR(weave.ParseFact(f))
		}
		// One gh call per issue or pull request, however many of its facts are
		// waited on: process spawn is the cost here.
		view, err := ghFetch(ghRun, t.repo, t.number, needPR)
		for _, f := range facts {
			// A failed look still counts as a look. Otherwise a machine with
			// no gh pays a failing spawn on every read.
			looks[f] = now
			if err != nil {
				out = append(out, looked{Fact: f, Error: err.Error()})
				continue
			}
			met, dead, detail := ghJudge(weave.ParseFact(f), view)
			l := looked{Fact: f, Met: met, Dead: dead, Detail: detail}
			if prev := st.Observed[f]; prev == nil || prev.Met != met || prev.Dead != dead || prev.Detail != detail {
				ev := weave.FactObserve(f, adapterGitHub, met, dead, detail, by, now)
				if ev.Seal() == nil {
					events = append(events, ev)
					l.Changed = true
				}
			}
			out = append(out, l)
		}
		if err != nil && !warned {
			warned = true
			fmt.Fprintf(e.stderr, "wv: GitHub facts not checked: %v\n", err)
		}
	}
	saveLooks(dir, looks)
	if len(events) == 0 {
		return out
	}
	_ = s.Mutate(func(fold func(func(event.Event) error) error) ([]event.Event, error) {
		// Diffed again under the lock: another process may have recorded the
		// same look between our read and now, and writing it twice is the
		// redundant event the idempotence rule forbids.
		cur, err := e.foldState(fold)
		if err != nil {
			return nil, err
		}
		var keep []event.Event
		for _, ev := range events {
			prev := cur.Observed[ev.Str("fact")]
			met, _ := ev["met"].(bool)
			dead, _ := ev["dead"].(bool)
			if prev != nil && prev.Met == met && prev.Dead == dead && prev.Detail == ev.Str("detail") {
				continue
			}
			keep = append(keep, ev)
		}
		return keep, nil
	})
	return out
}

// cmdObserve looks now, whatever the freshness window says, and prints what
// each watched fact came back as.
func cmdObserve(e *env, args []string) int {
	fs := flag.NewFlagSet("observe", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "machine-readable output")
	if code, ok := parseFlags(e, fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(e.stderr, "wv observe: unexpected argument %q\n", fs.Arg(0))
		return exitUsage
	}
	out := e.observe(true)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Fact < out[j].Fact })
	if *asJSON {
		if out == nil {
			out = []looked{}
		}
		printJSON(e, out)
	} else {
		for _, l := range out {
			state := "not yet"
			switch {
			case l.Error != "":
				state = "not checked"
			case l.Met:
				state = "true"
			case l.Dead:
				state = "dead"
			}
			fmt.Fprintf(e.stdout, "%s  %s  %s\n", l.Fact, state, l.Detail)
		}
	}
	for _, l := range out {
		if l.Error != "" {
			// gh could not be asked: an external failure, not a store one.
			return exitExternal
		}
	}
	return exitOK
}
