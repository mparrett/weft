package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mparrett/weft/internal/event"
)

var update = flag.Bool("update", false, "rewrite golden files")

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// scratch points wv at a fresh store and pins everything resolution would
// otherwise read from the machine: the session id of whoever runs the suite,
// their $USER, and the checkout's git remote.
func scratch(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("WEAVE_HOME", filepath.Join(dir, "weave"))
	t.Setenv("WEFT_HOME", filepath.Join(dir, "weft"))
	t.Setenv("WEAVE_ACTOR", "claude:s1")
	t.Setenv("WEAVE_HANDLE", "alex")
	t.Setenv("WEAVE_NS", "acme/api")
	t.Setenv("WEAVE_WORKSTREAM", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	// No test reaches GitHub by accident: the adapter tests turn looking back
	// on with a stubbed gh.
	t.Setenv("WEAVE_OBSERVE_EVERY", "off")
	// `wv board` writes under the cache dir by default.
	t.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	return dir
}

// clock returns a deterministic clock that advances a second per reading, so
// every event in a test gets its own timestamp and ids are reproducible.
func clock() func() time.Time {
	var mu sync.Mutex
	n := 0
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		n++
		return t0.Add(time.Duration(n) * time.Second)
	}
}

type runner struct {
	t   *testing.T
	now func() time.Time
}

func newRunner(t *testing.T) *runner { return &runner{t: t, now: clock()} }

func (r *runner) run(args ...string) (int, string, string) {
	r.t.Helper()
	var stdout, stderr bytes.Buffer
	code := runAt(r.now, args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// ok runs a command that must succeed and returns its stdout.
func (r *runner) ok(args ...string) string {
	r.t.Helper()
	code, stdout, stderr := r.run(args...)
	if code != exitOK {
		r.t.Fatalf("wv %s: exit %d\nstderr: %s", strings.Join(args, " "), code, stderr)
	}
	return stdout
}

// id registers an item and returns its id as printed.
func (r *runner) id(args ...string) string {
	r.t.Helper()
	return strings.Fields(r.ok(append([]string{"register"}, args...)...))[0]
}

func (r *runner) state(id string) string {
	r.t.Helper()
	var it itemJSON
	if err := json.Unmarshal([]byte(r.ok("show", id, "--json")), &it); err != nil {
		r.t.Fatal(err)
	}
	return it.State
}

func logBytes(t *testing.T, dir string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "weave", "log.jsonl"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return b
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s differs\n--- got\n%s--- want\n%s", name, got, want)
	}
}

// The spec's opening example, end to end: did A; on approval B; B makes a fact
// a third item waits on.
func TestRegisterWaitAssertDone(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	push := r.id("push the retry fix", "--wait", "user:alex:approve-push=ok to push?", "--make", "pr:acme/api#212:fixes-pushed")
	docs := r.id("update the docs", "--wait", "pr:acme/api#212:fixes-pushed")
	if got := r.state(push); got != "waiting" {
		t.Fatalf("push is %s, want waiting", got)
	}

	t.Setenv("WEAVE_ACTOR", "user:alex")
	out := r.ok("assert", "user:alex:approve-push")
	if !strings.Contains(out, "woke") || !strings.Contains(out, "push the retry fix") {
		t.Errorf("assert did not report the item it woke:\n%s", out)
	}
	t.Setenv("WEAVE_ACTOR", "claude:s1")
	// claude:s1 registered it seconds ago, so it is live and the item goes
	// straight back to it (D6).
	if got := r.state(push); got != "doing" {
		t.Fatalf("push is %s after approval, want doing", got)
	}
	if got := r.state(docs); got != "waiting" {
		t.Fatalf("docs is %s before push is done, want waiting", got)
	}

	out = r.ok("done", push)
	for _, want := range []string{"asserted  pr:acme/api#212:fixes-pushed", "woke", "update the docs"} {
		if !strings.Contains(out, want) {
			t.Errorf("done output missing %q:\n%s", want, out)
		}
	}
	if got := r.state(docs); got != "doing" {
		t.Errorf("docs is %s after its fact was made, want doing", got)
	}
}

func TestCancelAssertsNothing(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	a := r.id("build it", "--make", "thing:built")
	w := r.id("use it", "--wait", "thing:built")
	out := r.ok("cancel", a)
	if strings.Contains(out, "asserted") || strings.Contains(out, "woke") {
		t.Errorf("cancel reported effects:\n%s", out)
	}
	if got := r.state(w); got != "waiting" {
		t.Errorf("waiter is %s after its maker was cancelled, want waiting", got)
	}
	if code, _, _ := r.run("done", a); code != exitRejected {
		t.Errorf("done on a cancelled item: exit %d, want %d", code, exitRejected)
	}
}

// D4 amendment: a session may assert a user's fact only with --for-user, and
// then the fact carries who relayed it everywhere it is shown.
func TestUserFactNeedsTheUserOrTheFlag(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	item := r.id("ship", "--wait", "user:alex:go")

	before := logBytes(t, dir)
	code, _, stderr := r.run("assert", "user:alex:go")
	if code != exitRejected {
		t.Fatalf("session asserted a user fact without the flag: exit %d", code)
	}
	if !strings.Contains(stderr, "--for-user") {
		t.Errorf("refusal does not name the flag:\n%s", stderr)
	}
	if !bytes.Equal(before, logBytes(t, dir)) {
		t.Fatal("a refused assert wrote to the log")
	}

	out := r.ok("assert", "user:alex:go", "--for-user")
	if !strings.Contains(out, "FOR user alex by s1 · claude") {
		t.Errorf("assert output does not mark the relay:\n%s", out)
	}
	if show := r.ok("show", item); !strings.Contains(show, "FOR user alex by s1 · claude") {
		t.Errorf("show does not mark the relayed fact:\n%s", show)
	}
	last := lastEvent(t, dir)
	if last.Str("by") != "claude:s1" || last.Str("source") != event.SourceInferred || last.Str("for_user") != "alex" {
		t.Errorf("relayed assert recorded as %v", last)
	}
}

func TestUserAssertsOwnFactUnmarked(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	item := r.id("ship", "--wait", "user:alex:go")
	t.Setenv("WEAVE_ACTOR", "user:alex")
	r.ok("assert", "user:alex:go")
	last := lastEvent(t, dir)
	if last.Str("source") != event.SourceAsserted || last.Str("for_user") != "" {
		t.Errorf("the user's own assert was marked: %v", last)
	}
	if show := r.ok("show", item); strings.Contains(show, "FOR user") {
		t.Errorf("show marks a fact its own user asserted:\n%s", show)
	}
	// Another user is not this user.
	t.Setenv("WEAVE_ACTOR", "user:blake")
	if code, _, _ := r.run("assert", "user:alex:other"); code != exitRejected {
		t.Errorf("user:blake asserted user:alex's fact unflagged: exit %d", code)
	}
}

func TestAssertRules(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	if code, _, _ := r.run("assert", "ci:green", "--for-user"); code != exitUsage {
		t.Errorf("--for-user on a non-user fact: exit %d, want %d", code, exitUsage)
	}
	if code, _, _ := r.run("assert", "time:2026-01-01"); code != exitRejected {
		t.Errorf("asserting a time: fact: exit %d, want %d", code, exitRejected)
	}
	if code, _, _ := r.run("register", "x", "--make", "user:alex:go"); code != exitRejected {
		t.Errorf("an item that makes a user: fact: exit %d, want %d", code, exitRejected)
	}
	r.ok("assert", "ci:green")
	before := logBytes(t, dir)
	r.ok("assert", "ci:green")
	if !bytes.Equal(before, logBytes(t, dir)) {
		t.Error("asserting a fact that is already true grew the log")
	}
}

func TestTimeWaitIsMetByTheClock(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	id := r.id("pick this up later", "--wait", "time:2026-03-02T00:00:00Z")
	if got := r.state(id); got != "waiting" {
		t.Fatalf("deferred item is %s, want waiting", got)
	}
	r.now = func() time.Time { return t0.Add(48 * time.Hour) }
	if got := r.state(id); got != "ready" {
		t.Errorf("deferred item is %s after its date, want ready", got)
	}
}

// --triage: the item waits on its operator, and both events commit together.
func TestTriageWaitsOnTheOperator(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	id := r.id("what even is this", "--triage")
	var it itemJSON
	if err := json.Unmarshal([]byte(r.ok("show", id, "--json")), &it); err != nil {
		t.Fatal(err)
	}
	want := "user:alex:triage-" + it.ID[:8]
	if it.State != "waiting" || len(it.Waits) != 1 || it.Waits[0].Fact != want || it.Waits[0].Ask == "" {
		t.Fatalf("triage item: state %s, waits %+v, want one wait on %s", it.State, it.Waits, want)
	}

	// A write torn after the item.add must not leave an item in ready: without
	// the commit marker the whole batch is uncommitted.
	lines := bytes.SplitAfter(logBytes(t, dir), []byte("\n"))
	if err := os.WriteFile(filepath.Join(dir, "weave", "log.jsonl"), lines[0], 0o644); err != nil {
		t.Fatal(err)
	}
	if out := r.ok("ls"); out != "" {
		t.Errorf("a torn triage batch left an item visible:\n%s", out)
	}
}

func TestWaitOnAnExistingItem(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	id := r.id("deploy")
	out := r.ok("wait", id, "ci:green", "--ask", "is main green?")
	if !strings.Contains(out, "waiting") || !strings.Contains(out, "<- ci:green") {
		t.Errorf("wait did not report the new state:\n%s", out)
	}
	if show := r.ok("show", id); !strings.Contains(show, "ask: is main green?") {
		t.Errorf("show does not carry the ask:\n%s", show)
	}
	before := logBytes(t, dir)
	r.ok("wait", id, "ci:green")
	if !bytes.Equal(before, logBytes(t, dir)) {
		t.Error("repeating a wait grew the log")
	}
	r.ok("done", id)
	if code, _, _ := r.run("wait", id, "other:fact"); code != exitRejected {
		t.Errorf("wait on a done item: exit %d, want %d", code, exitRejected)
	}
}

// Go's flag package stops at the first positional; every command has to parse
// through cli.Permute or a trailing flag is silently ignored.
func TestFlagsMayFollowPositionals(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	id := r.id("title first", "--wait", "ci:green", "--for", "claude:other", "--ns", "acme/web")
	var it itemJSON
	if err := json.Unmarshal([]byte(r.ok("show", id, "--json")), &it); err != nil {
		t.Fatal(err)
	}
	if it.Owner != "claude:other" || it.NS != "acme/web" || len(it.Waits) != 1 {
		t.Errorf("trailing flags were ignored: %+v", it)
	}
}

func TestExitCodes(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.id("one")
	for _, c := range []struct {
		args []string
		want int
	}{
		{[]string{"show", "ffffffff"}, exitNotFound},
		{[]string{"done", "ffffffff"}, exitNotFound},
		{[]string{"register"}, exitUsage},
		{[]string{"register", "x", "--wait", "has space"}, exitRejected},
		{[]string{"ls", "--state", "bogus"}, exitUsage},
		{[]string{"nope"}, exitUsage},
		{[]string{"ls", "-h"}, exitOK},
	} {
		if code, _, _ := r.run(c.args...); code != c.want {
			t.Errorf("wv %s: exit %d, want %d", strings.Join(c.args, " "), code, c.want)
		}
	}
}

// N writers x M registers of the same title must give N*M items. One shared
// timestamp would hash them to one id and the fold would drop the rest as
// crash-retries.
func TestConcurrentRegister(t *testing.T) {
	scratch(t)
	const writers, each = 8, 25
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < each; i++ {
				var out, errb bytes.Buffer
				if code := run([]string{"register", "same title"}, &out, &errb); code != exitOK {
					t.Errorf("register: exit %d: %s", code, errb.String())
					return
				}
			}
		}()
	}
	wg.Wait()
	var out, errb bytes.Buffer
	if code := run([]string{"ls", "--json"}, &out, &errb); code != exitOK {
		t.Fatalf("ls: exit %d: %s", code, errb.String())
	}
	var items []itemJSON
	if err := json.Unmarshal(out.Bytes(), &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != writers*each {
		t.Errorf("got %d items, want %d", len(items), writers*each)
	}
}

// The same race without the luck: a clock that does not move between two
// registers of one title. The ids would hash alike and the fold would drop the
// second, so register has to notice under the lock.
func TestRegisterTwiceInOneClockTick(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.now = func() time.Time { return t0 }
	a := r.id("same title")
	b := r.id("same title")
	c := r.id("same title", "--triage")
	d := r.id("same title", "--triage")
	if a == b || c == d {
		t.Fatalf("two registers in one tick share an id: %s %s / %s %s", a, b, c, d)
	}
	if out := r.ok("ls"); strings.Count(out, "\n") != 4 {
		t.Errorf("want 4 items:\n%s", out)
	}
}

// D9: shared code, separate data. A full wv session leaves weft's store alone,
// including when WEFT_HOME is the only store variable set to something real.
func TestWeftStoreIsUntouched(t *testing.T) {
	dir := scratch(t)
	weftLog := filepath.Join(dir, "weft", "log.jsonl")
	if err := os.MkdirAll(filepath.Dir(weftLog), 0o755); err != nil {
		t.Fatal(err)
	}
	seed := []byte("not even valid jsonl\n")
	if err := os.WriteFile(weftLog, seed, 0o644); err != nil {
		t.Fatal(err)
	}
	r := newRunner(t)
	id := r.id("a", "--wait", "ci:green", "--make", "a:done")
	r.ok("assert", "ci:green")
	r.ok("done", id)
	r.ok("ls", "--all")
	got, err := os.ReadFile(weftLog)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, seed) {
		t.Error("wv wrote to weft's log")
	}
	if len(logBytes(t, dir)) == 0 {
		t.Error("wv wrote nothing to its own log")
	}
}

// script is one fixed session, used by the goldens.
func script(t *testing.T) (dir string, r *runner, ids []string) {
	dir = scratch(t)
	r = newRunner(t)
	push := r.id("push the retry fix", "--wait", "user:alex:approve-push=ok to push?", "--make", "pr:acme/api#212:fixes-pushed", "--workstream", "auth")
	docs := r.id("update the docs", "--wait", "pr:acme/api#212:fixes-pushed", "--wait", "time:2026-03-02T00:00:00Z")
	misc := r.id("untitled scrap", "--triage")
	gone := r.id("abandoned idea", "--ns", "acme/web")
	r.ok("cancel", gone)
	r.id("in flight", "--take")
	r.ok("assert", "user:alex:approve-push", "--for-user")
	r.ok("done", push)
	return dir, r, []string{push, docs, misc, gone}
}

// Canonical printing: the same session writes the same log, and the same log
// prints the same bytes.
func TestGoldenOutput(t *testing.T) {
	_, r, ids := script(t)
	golden(t, "ls.golden", r.ok("ls", "--all"))
	golden(t, "show-done.golden", r.ok("show", ids[0]))
	golden(t, "show-waiting.golden", r.ok("show", ids[1]))
	golden(t, "ls.json.golden", r.ok("ls", "--json"))
}

func TestSameLogPrintsIdentically(t *testing.T) {
	dir, r, _ := script(t)
	first := r.ok("ls", "--all") + r.ok("ls", "--all", "--json")
	log := logBytes(t, dir)

	other := scratch(t)
	if err := os.MkdirAll(filepath.Join(other, "weave"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "weave", "log.jsonl"), log, 0o644); err != nil {
		t.Fatal(err)
	}
	if second := r.ok("ls", "--all") + r.ok("ls", "--all", "--json"); second != first {
		t.Errorf("the same log printed differently:\n%s\n---\n%s", first, second)
	}
}

// Every line wv writes has to hash to the id it carries, or the log is not the
// contract weft's format promises.
func TestLogLinesVerify(t *testing.T) {
	dir, _, _ := script(t)
	for i, line := range bytes.Split(bytes.TrimSuffix(logBytes(t, dir), []byte("\n")), []byte("\n")) {
		e, err := event.Parse(line)
		if err != nil {
			t.Fatalf("line %d: %v", i+1, err)
		}
		if err := e.Verify(); err != nil {
			t.Errorf("line %d: %v", i+1, err)
		}
	}
}

func TestActorResolution(t *testing.T) {
	dir := scratch(t)
	home := filepath.Join(dir, "weave")
	t.Setenv("WEAVE_ACTOR", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "abc123")
	if got, _ := resolveActor(home); got != "claude:abc123" {
		t.Errorf("session actor: %s", got)
	}
	// A configured actor must not relabel a session as the operator.
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config"), []byte("actor = user:alex\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := resolveActor(home); got != "claude:abc123" {
		t.Errorf("config actor overrode the session: %s", got)
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	if got, _ := resolveActor(home); got != "user:alex" {
		t.Errorf("config actor: %s", got)
	}
	if err := os.Remove(filepath.Join(home, "config")); err != nil {
		t.Fatal(err)
	}
	if got, _ := resolveActor(home); got != "user:alex" {
		t.Errorf("handle actor: %s", got)
	}
}

// A closed item was not released: done or cancel on an item with an unmet wait
// must not list that item among the ones it woke.
func TestMarkingAWaitingItemDoesNotWakeIt(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	for _, verb := range []string{"cancel", "done"} {
		id := r.id("ship "+verb, "--wait", "user:alex:go")
		if out := r.ok(verb, id); strings.Contains(out, "woke") {
			t.Errorf("%s reported the item it closed as woken:\n%s", verb, out)
		}
	}
}

// The register confirmation has to agree with show: a wait on a fact that is
// already true is met.
func TestRegisterConfirmationSeesSettledFacts(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.ok("assert", "ci:green")
	var it itemJSON
	if err := json.Unmarshal([]byte(r.ok("register", "deploy", "--wait", "ci:green", "--json")), &it); err != nil {
		t.Fatal(err)
	}
	if it.State != "ready" || !it.Waits[0].Met {
		t.Errorf("register reported state %s, wait met %v; want ready, true", it.State, it.Waits[0].Met)
	}
}

func TestTriageRefusesAHandleThatCannotNameAFact(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	for _, h := range []string{"Alex Smith", "corp:alex"} {
		t.Setenv("WEAVE_HANDLE", h)
		if code, _, _ := r.run("register", "x", "--triage"); code != exitRejected {
			t.Errorf("handle %q: exit %d, want %d", h, code, exitRejected)
		}
	}
	if len(logBytes(t, dir)) != 0 {
		t.Error("a refused triage register wrote to the log")
	}
}

func lastEvent(t *testing.T, dir string) event.Event {
	t.Helper()
	lines := bytes.Split(bytes.TrimSuffix(logBytes(t, dir), []byte("\n")), []byte("\n"))
	e, err := event.Parse(lines[len(lines)-1])
	if err != nil {
		t.Fatal(err)
	}
	return e
}
