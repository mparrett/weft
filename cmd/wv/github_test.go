package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mparrett/weft/internal/importer"
	"github.com/mparrett/weft/internal/weave"
)

// ghStub stands in for gh. Replies are keyed by the leading arguments, and
// every call is recorded, because how often gh is spawned is part of the
// contract.
type ghStub struct {
	replies map[string]string
	err     error
	calls   []string
}

func (g *ghStub) run(args ...string) ([]byte, error) {
	call := strings.Join(args, " ")
	g.calls = append(g.calls, call)
	if g.err != nil {
		return nil, g.err
	}
	for prefix, reply := range g.replies {
		if strings.HasPrefix(call, prefix) {
			return []byte(reply), nil
		}
	}
	return nil, &importer.ErrUnavailable{Err: errors.New("no stubbed reply"), Detail: call}
}

// withGH turns looking on, against a stub.
func withGH(t *testing.T, replies map[string]string) *ghStub {
	t.Helper()
	g := &ghStub{replies: replies}
	prev := ghRun
	ghRun = g.run
	t.Cleanup(func() { ghRun = prev })
	t.Setenv("WEAVE_OBSERVE_EVERY", "5m")
	return g
}

const (
	prOpen    = `{"state":"OPEN","reviewDecision":"REVIEW_REQUIRED","headRefOid":"b2c3d4e5f6","statusCheckRollup":[{"status":"IN_PROGRESS","conclusion":""},{"status":"COMPLETED","conclusion":"SUCCESS"}]}`
	prGreen   = `{"state":"OPEN","reviewDecision":"APPROVED","headRefOid":"b2c3d4e5f6","statusCheckRollup":[{"status":"COMPLETED","conclusion":"SUCCESS"},{"state":"SUCCESS"}]}`
	prMoved   = `{"state":"OPEN","reviewDecision":"","headRefOid":"ffff000011","statusCheckRollup":[{"status":"COMPLETED","conclusion":"SUCCESS"}]}`
	issueOpen = `{"number":7,"title":"t","state":"open","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-02T00:00:00Z"}`
	prMerged  = `{"number":212,"title":"t","state":"closed","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-02T00:00:00Z","pull_request":{"merged_at":"2026-01-02T00:00:00Z"}}`
	prStillUp = `{"number":212,"title":"t","state":"open","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-02T00:00:00Z","pull_request":{"merged_at":null}}`
)

// D11: an observation becomes a fact, wakes what waited on it, and creates no
// item.
func TestObservationBecomesAFactNeverAnItem(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	id := r.id("announce the release", "--wait", "pr:acme/api#212:merged")
	g := withGH(t, map[string]string{"api repos/acme/api/issues/212": prStillUp})

	if it := r.item(id); it.State != "waiting" {
		t.Fatalf("before the merge: %s", it.State)
	}
	g.replies["api repos/acme/api/issues/212"] = prMerged
	r.at(10 * time.Minute)
	if it := r.item(id); it.State == "waiting" {
		t.Fatalf("after the merge the item is still waiting")
	}
	show := r.ok("show", id)
	if !strings.Contains(show, "observed by the gh adapter") {
		t.Errorf("show does not say the fact was observed:\n%s", show)
	}
	if out := r.ok("ls", "--all"); strings.Count(out, "\n") != 1 {
		t.Errorf("the adapter created an item:\n%s", out)
	}
	last := lastEvent(t, dir)
	if last.Kind() != weave.KindFactObserve || last.Str("source") != "observed" || last.Str("adapter") != "gh" {
		t.Errorf("observation recorded as %v", last)
	}

	// Sticky, and no longer anyone's wait: nothing asks GitHub about it again.
	calls := len(g.calls)
	g.replies["api repos/acme/api/issues/212"] = prStillUp
	r.at(time.Hour)
	if it := r.item(id); it.State == "waiting" {
		t.Error("a settled fact went back to not yet")
	}
	if len(g.calls) != calls {
		t.Errorf("a settled fact was checked again: %v", g.calls[calls:])
	}
}

// Re-checking unchanged upstream appends nothing: byte-identical log.
func TestUnchangedUpstreamAppendsNothing(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	r.id("ship", "--wait", "pr:acme/api#212@b2c3:ci-green")
	g := withGH(t, map[string]string{"pr view 212 --repo acme/api": prOpen})

	// Read as the operator: an agent that owns a waiting item also writes
	// heartbeats as it polls, and this is about the adapter's writes alone.
	r.as("user:alex")
	r.ok("ls")
	first := logBytes(t, dir)
	if last := lastEvent(t, dir); last.Kind() != weave.KindFactObserve || last.Str("detail") != "1 of 2 checks pending" {
		t.Fatalf("the first look was not recorded: %v", last)
	}
	for d := 6 * time.Minute; d <= time.Hour; d += 6 * time.Minute {
		r.at(d)
		r.ok("ls")
	}
	if !bytes.Equal(first, logBytes(t, dir)) {
		t.Error("looking again at unchanged upstream grew the log")
	}
	if len(g.calls) != 11 {
		t.Errorf("gh was called %d times over 11 windows, want 11", len(g.calls))
	}
	// When upstream does change, exactly one event says so.
	g.replies["pr view 212 --repo acme/api"] = prGreen
	r.at(2 * time.Hour)
	r.ok("ls")
	if n := bytes.Count(logBytes(t, dir), []byte("\n")) - bytes.Count(first, []byte("\n")); n != 1 {
		t.Errorf("a change upstream appended %d events, want 1", n)
	}
}

// The freshness window bounds gh calls, and one call serves every fact of one
// pull request.
func TestFreshnessWindowBoundsCalls(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.id("a", "--wait", "pr:acme/api#212:approved")
	r.id("b", "--wait", "pr:acme/api#212:ci-green", "--wait", "gh:acme/api#212:merged")
	g := withGH(t, map[string]string{"pr view 212 --repo acme/api": prOpen})

	for i := 0; i < 20; i++ {
		r.ok("ls")
		r.ok("mine")
	}
	if len(g.calls) != 1 {
		t.Fatalf("40 reads inside one window spawned gh %d times, want 1: %v", len(g.calls), g.calls)
	}
	r.ok("observe")
	if len(g.calls) != 2 {
		t.Errorf("wv observe did not force a look: %d calls", len(g.calls))
	}
	t.Setenv("WEAVE_OBSERVE_EVERY", "off")
	r.at(time.Hour)
	r.ok("ls")
	if len(g.calls) != 2 {
		t.Errorf("a read looked with observing off: %d calls", len(g.calls))
	}
}

// D8: a pinned fact lands only on that head. Once the head moves it is dead,
// and wv orphans reports it.
func TestVersionPin(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	pinned := r.id("on this commit", "--wait", "gh:acme/api#212@b2c3:ci-green")
	stale := r.id("on an old commit", "--wait", "gh:acme/api#212@a1a1:ci-green")
	withGH(t, map[string]string{"pr view 212 --repo acme/api": prGreen})

	if it := r.item(pinned); it.State == "waiting" {
		t.Errorf("a green pinned head did not land")
	}
	if it := r.item(stale); it.State != "waiting" {
		t.Errorf("a fact pinned to another head landed: %s", it.State)
	}
	orphans := r.ok("orphans")
	if !strings.Contains(orphans, "gh:acme/api#212@a1a1:ci-green") || !strings.Contains(orphans, "superseded: the head is now b2c3d4e, not a1a1") {
		t.Errorf("orphans does not report the superseded fact:\n%s", orphans)
	}
	if strings.Contains(orphans, "@b2c3") {
		t.Errorf("orphans lists a fact that landed:\n%s", orphans)
	}
}

// gh missing or logged out leaves facts "not yet" and never fails a read.
func TestGHUnavailableNeverFailsARead(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	id := r.id("ship", "--wait", "pr:acme/api#212:merged")
	g := withGH(t, nil)
	g.err = &importer.ErrUnavailable{Err: errors.New("exit status 4"), Detail: "gh auth login"}
	before := logBytes(t, dir)

	code, stdout, stderr := r.run("ls")
	if code != exitOK || !strings.Contains(stdout, "waiting") || !strings.Contains(stderr, "GitHub facts not checked") {
		t.Errorf("ls with gh down: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if !bytes.Equal(before, logBytes(t, dir)) {
		t.Error("a failed look wrote to the log")
	}
	// The failure is remembered for the window: no failing spawn per read.
	r.ok("ls")
	r.ok("show", id)
	if len(g.calls) != 1 {
		t.Errorf("gh was retried %d times inside the window", len(g.calls))
	}
	// Asking explicitly is where the failure is an exit code.
	if code, _, _ := r.run("observe"); code != exitExternal {
		t.Errorf("wv observe with gh down: exit %d, want %d", code, exitExternal)
	}
}

// The adapter is a producer (D10) for the predicates it can decide, and only
// those.
func TestAdapterIsAProducer(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.id("a", "--wait", "gh:acme/api#7:closed", "--wait", "gh:acme/api#7:deployed")
	g := withGH(t, map[string]string{"api repos/acme/api/issues/7": issueOpen})

	who := r.ok("who", "gh:acme/api#7:closed")
	for _, want := range []string{"the gh adapter, by observing it", "gh adapter last saw: open"} {
		if !strings.Contains(who, want) {
			t.Errorf("who missing %q:\n%s", want, who)
		}
	}
	// State alone goes through the issues endpoint, which answers for issues
	// and pull requests alike.
	if len(g.calls) == 0 || !strings.HasPrefix(g.calls[0], "api repos/acme/api/issues/7") {
		t.Errorf("calls: %v", g.calls)
	}
	orphans := r.ok("orphans")
	if !strings.Contains(orphans, "gh:acme/api#7:deployed") || strings.Contains(orphans, "gh:acme/api#7:closed") {
		t.Errorf("orphans should list only the predicate nobody decides:\n%s", orphans)
	}
}

func reviews(states ...string) []struct {
	State string `json:"state"`
} {
	out := make([]struct {
		State string `json:"state"`
	}, len(states))
	for i, s := range states {
		out[i].State = s
	}
	return out
}

// wv observe reports a store it could not write as a store error, and says
// "changed" only for what was committed.
func TestObserveReportsAStoreFailure(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	r.id("ship", "--wait", "pr:acme/api#212:merged")
	withGH(t, map[string]string{"api repos/acme/api/issues/212": prStillUp})

	got := decode[[]looked](t, r.ok("observe", "--json"))
	if len(got) != 1 || !got[0].Changed {
		t.Fatalf("first look: %+v", got)
	}
	got = decode[[]looked](t, r.ok("observe", "--json"))
	if len(got) != 1 || got[0].Changed {
		t.Errorf("a repeat look claimed a change: %+v", got)
	}

	log := filepath.Join(dir, "weave", "log.jsonl")
	if err := os.WriteFile(log, append(logBytes(t, dir), []byte("{not json}\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := r.run("observe"); code != exitStore {
		t.Errorf("wv observe on a corrupt log: exit %d, want %d", code, exitStore)
	}
}

// Ahead of a command, the first gh failure ends the pass: every other pull
// request would fail the same way, one timeout each.
func TestALazyPassStopsAtTheFirstFailure(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	for _, n := range []string{"1", "2", "3", "4"} {
		r.id("pr "+n, "--wait", "pr:acme/api#"+n+":merged")
	}
	g := withGH(t, nil)
	g.err = &importer.ErrUnavailable{Err: errors.New("timeout")}
	r.ok("ls")
	if len(g.calls) != 1 {
		t.Errorf("a failing gh was spawned %d times in one pass, want 1", len(g.calls))
	}
	r.ok("ls")
	if len(g.calls) != 1 {
		t.Errorf("the skipped facts were retried inside the window: %d calls", len(g.calls))
	}
	// Asked explicitly, every one is tried and reported.
	if code, stdout, _ := r.run("observe"); code != exitExternal || strings.Count(stdout, "not checked") != 4 {
		t.Errorf("wv observe: exit %d\n%s", code, stdout)
	}
}

func TestJudge(t *testing.T) {
	type check = struct {
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		State      string `json:"state"`
	}
	green := []check{{Status: "COMPLETED", Conclusion: "SUCCESS"}, {Status: "COMPLETED", Conclusion: "SKIPPED"}}
	for _, c := range []struct {
		fact      string
		view      ghView
		met, dead bool
		detail    string
	}{
		{"pr:o/r#1:merged", ghView{State: "merged"}, true, false, "merged"},
		{"pr:o/r#1:merged", ghView{State: "open"}, false, false, "open"},
		{"pr:o/r#1:merged", ghView{State: "closed"}, false, true, "closed without merging"},
		{"gh:o/r#1:closed", ghView{State: "closed"}, true, false, "closed"},
		{"gh:o/r#1:closed", ghView{State: "merged"}, true, false, "merged"},
		{"pr:o/r#1:approved", ghView{State: "open", ReviewDecision: "APPROVED"}, true, false, "approved"},
		{"pr:o/r#1:approved", ghView{State: "open", ReviewDecision: "CHANGES_REQUESTED"}, false, false, "review: changes requested"},
		{"pr:o/r#1:approved", ghView{State: "open"}, false, false, "no review decision"},
		{"pr:o/r#1:approved", ghView{State: "open", LatestReviews: reviews("COMMENTED", "APPROVED")}, true, false, "approved"},
		{"pr:o/r#1:approved", ghView{State: "open", LatestReviews: reviews("APPROVED", "CHANGES_REQUESTED")}, false, false, "review: changes requested"},
		{"pr:o/r#1:approved", ghView{State: "open", ReviewDecision: "REVIEW_REQUIRED", LatestReviews: reviews("APPROVED")}, false, false, "review: review required"},
		{"pr:o/r#1:ci-green", ghView{State: "open", Checks: green}, true, false, "2 checks green"},
		{"pr:o/r#1:ci-green", ghView{State: "open"}, false, false, "no checks reported"},
		{"pr:o/r#1:ci-green", ghView{State: "open", Checks: []check{{Status: "COMPLETED", Conclusion: "FAILURE"}, {Status: "QUEUED"}}}, false, false, "1 of 2 checks failing"},
		{"pr:o/r#1:ci-green", ghView{State: "open", Checks: []check{{State: "PENDING"}}}, false, false, "1 of 1 checks pending"},
		{"pr:o/r#1:ci-green", ghView{State: "open", Checks: []check{{State: "FAILURE"}}}, false, false, "1 of 1 checks failing"},
		{"pr:o/r#1@abc:ci-green", ghView{State: "open", Head: "abcdef0123", Checks: green}, true, false, "2 checks green"},
		{"pr:o/r#1@abc:ci-green", ghView{State: "open", Head: "9999999999", Checks: green}, false, true, "superseded: the head is now 9999999, not abc"},
		{"pr:o/r#1@abc:merged", ghView{State: "merged", Head: "abcdef0123"}, true, false, "merged"},
	} {
		met, dead, detail := ghJudge(weave.ParseFact(c.fact), c.view)
		if met != c.met || dead != c.dead || detail != c.detail {
			t.Errorf("%s %+v: got (%v, %v, %q), want (%v, %v, %q)", c.fact, c.view, met, dead, detail, c.met, c.dead, c.detail)
		}
	}
}

func TestAdapterMatchesOnlyWhatItDecides(t *testing.T) {
	for fact, want := range map[string]string{
		"pr:o/r#1:merged":         "gh",
		"gh:o/r#1@abc:ci-green":   "gh",
		"gh:o/r#1:deployed":       "",
		"gh:o/r:merged":           "",
		"file:docs/a.md#1:merged": "",
		"user:alex:merged":        "",
		"merged":                  "",
	} {
		if got := githubAdapter(weave.ParseFact(fact)); got != want {
			t.Errorf("%s: adapter %q, want %q", fact, got, want)
		}
	}
}
