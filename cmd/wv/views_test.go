package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func decode[T any](t *testing.T, raw string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("%v\n%s", err, raw)
	}
	return v
}

// D5: "waiting on me" ranks a user's facts by how many items each would
// release, then by age. A fact with more waiters but fewer releases ranks
// lower: answering it moves less.
func TestWaitingRanksByReleasesThenAge(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	// old: one waiter it releases, and it is the oldest.
	r.id("old ask", "--wait", "user:alex:old=still want this?")
	// crowded: three waiters, but each also waits on something else.
	for _, title := range []string{"c1", "c2", "c3"} {
		r.id(title, "--wait", "user:alex:crowded", "--wait", "ci:green")
	}
	// big: two waiters, both released by it.
	r.id("b1", "--wait", "user:alex:big=which design?")
	r.id("b2", "--wait", "user:alex:big")
	// someone else's fact never shows.
	r.id("not mine", "--wait", "user:blake:theirs")

	got := decode[[]pendingJSON](t, r.ok("waiting", "--json"))
	var order []string
	for _, p := range got {
		order = append(order, p.Fact)
	}
	want := []string{"user:alex:big", "user:alex:old", "user:alex:crowded"}
	if strings.Join(order, " ") != strings.Join(want, " ") {
		t.Fatalf("order %v, want %v", order, want)
	}
	if got[0].Releases != 2 || got[2].Releases != 0 || len(got[2].Waiters) != 3 {
		t.Errorf("release counts: big %d, crowded %d of %d", got[0].Releases, got[2].Releases, len(got[2].Waiters))
	}

	text := r.ok("waiting")
	for _, want := range []string{"user:alex:big  releases 2 of 2 waiting", "ask: which design?", "held by s1 · claude", "(+1 other waits)"} {
		if !strings.Contains(text, want) {
			t.Errorf("waiting output missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "blake") {
		t.Errorf("another user's fact is listed:\n%s", text)
	}
	if out := r.ok("waiting", "--on", "blake"); !strings.Contains(out, "user:blake:theirs") {
		t.Errorf("--on blake:\n%s", out)
	}
	// Answering removes the fact from the list.
	r.as("user:alex")
	r.ok("assert", "user:alex:big")
	if out := r.ok("waiting"); strings.Contains(out, "user:alex:big") {
		t.Errorf("an answered fact is still waiting:\n%s", out)
	}
}

// D10: producers are derived three ways and stored nowhere.
func TestWhoDerivesProducers(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	maker := r.id("build the thing", "--make", "thing:built", "--take")
	r.as("claude:s2")
	r.id("use the thing", "--wait", "thing:built=when will it land?", "--wait", "user:alex:go")

	who := decode[pendingJSON](t, r.ok("who", "thing:built", "--json"))
	if len(who.Producers) != 1 || who.Producers[0].Kind != "item" || who.Producers[0].Who != "claude:s1" || who.Producers[0].Item == "" {
		t.Errorf("item producer: %+v", who.Producers)
	}
	if len(who.Waiters) != 1 || who.Waiters[0].Holder != "claude:s2" || who.Waiters[0].Ask != "when will it land?" || who.Waiters[0].Sole {
		t.Errorf("waiters: %+v", who.Waiters)
	}
	text := r.ok("who", "thing:built")
	for _, want := range []string{"not yet", "s1 · claude, by finishing", "build the thing", "held by s2 · claude", "ask: when will it land?"} {
		if !strings.Contains(text, want) {
			t.Errorf("who output missing %q:\n%s", want, text)
		}
	}

	user := decode[pendingJSON](t, r.ok("who", "user:alex:go", "--json"))
	if len(user.Producers) != 1 || user.Producers[0].Kind != "user" || user.Producers[0].Who != "user:alex" {
		t.Errorf("user producer: %+v", user.Producers)
	}
	clock := decode[pendingJSON](t, r.ok("who", "time:2030-01-01", "--json"))
	if len(clock.Producers) != 1 || clock.Producers[0].Kind != "clock" {
		t.Errorf("clock producer: %+v", clock.Producers)
	}

	// Nothing recorded a producer: the log holds no kind that could.
	for _, line := range bytes.Split(logBytes(t, dir), []byte("\n")) {
		if bytes.Contains(line, []byte(`"producer`)) || bytes.Contains(line, []byte("will-assert")) {
			t.Errorf("the log stores a producer: %s", line)
		}
	}

	// The producer follows the lease: after s1's lapses and s3 takes the item,
	// s3 is who to talk to.
	r.as("claude:s3")
	r.at(time.Hour)
	r.ok("take", maker)
	who = decode[pendingJSON](t, r.ok("who", "thing:built", "--json"))
	if who.Producers[0].Who != "claude:s3" {
		t.Errorf("producer did not follow the lease: %+v", who.Producers)
	}
	// Once made, who reports how.
	r.ok("done", maker)
	if out := r.ok("who", "thing:built"); !strings.Contains(out, "made by item") {
		t.Errorf("who on a settled fact:\n%s", out)
	}
}

// who marks a relayed user fact like every other view.
func TestWhoMarksARelayedFact(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.ok("assert", "user:alex:go", "--for-user")
	if out := r.ok("who", "user:alex:go"); !strings.Contains(out, "FOR user alex by s1 · claude") {
		t.Errorf("who does not mark the relay:\n%s", out)
	}
	got := decode[struct {
		State factJSON `json:"state"`
	}](t, r.ok("who", "user:alex:go", "--json"))
	if got.State.ForUser != "alex" {
		t.Errorf("who --json does not carry for_user: %+v", got.State)
	}
}

// orphans is the guard against fact-name drift: a waiter and a maker that
// spell the fact differently.
func TestOrphans(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.id("waiter", "--wait", "schema:v2-merged", "--wait", "user:alex:ok", "--wait", "time:2030-01-01")
	maker := r.id("maker, misspelled", "--make", "schema:v2_merged")

	got := decode[[]pendingJSON](t, r.ok("orphans", "--json"))
	if len(got) != 1 || got[0].Fact != "schema:v2-merged" || len(got[0].Producers) != 0 {
		t.Fatalf("orphans: %+v", got)
	}
	if out := r.ok("orphans"); !strings.Contains(out, "schema:v2-merged") || !strings.Contains(out, "waiter") {
		t.Errorf("orphans output:\n%s", out)
	}
	if out := r.ok("who", "schema:v2-merged"); !strings.Contains(out, "nobody") {
		t.Errorf("who on an orphan:\n%s", out)
	}
	if out := r.ok("mine"); !strings.Contains(out, "schema:v2-merged  can be made true by nobody") {
		t.Errorf("mine does not flag the orphan:\n%s", out)
	}

	// An item that makes it appears: no longer an orphan.
	fixed := r.id("maker, spelled right", "--make", "schema:v2-merged")
	if out := r.ok("orphans"); out != "" {
		t.Errorf("still an orphan with a maker registered:\n%s", out)
	}
	// Cancel the maker and it is orphaned again: a cancelled item makes nothing.
	r.ok("cancel", fixed)
	r.ok("cancel", maker)
	if out := r.ok("orphans"); !strings.Contains(out, "schema:v2-merged") {
		t.Errorf("cancelling the only maker did not orphan the fact:\n%s", out)
	}
}

func TestMine(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.id("in hand", "--take")
	r.id("idle")
	r.id("parked", "--wait", "user:alex:go")
	r.as("claude:s2")
	r.id("someone else's", "--take")
	r.as("claude:s1")

	got := decode[map[string][]itemJSON](t, r.ok("mine", "--json"))
	if len(got["doing"]) != 1 || len(got["ready"]) != 1 || len(got["waiting"]) != 1 {
		t.Fatalf("mine: %d doing, %d ready, %d waiting", len(got["doing"]), len(got["ready"]), len(got["waiting"]))
	}
	text := r.ok("mine")
	if strings.Contains(text, "someone else's") {
		t.Errorf("mine lists another agent's item:\n%s", text)
	}
	if !strings.Contains(text, "user:alex:go  can be made true by user:alex") {
		t.Errorf("mine does not say who can release the waiting item:\n%s", text)
	}
	if i, j := strings.Index(text, "in hand"), strings.Index(text, "parked"); i < 0 || j < i {
		t.Errorf("mine does not list doing before waiting:\n%s", text)
	}
}

func TestViewGoldens(t *testing.T) {
	_, r, _ := script(t)
	r.id("ship v2", "--wait", "user:alex:approve-v2=ok to ship?", "--wait", "schema:v2-merged")
	golden(t, "waiting.golden", r.ok("waiting"))
	golden(t, "who.golden", r.ok("who", "user:alex:approve-v2"))
	golden(t, "orphans.golden", r.ok("orphans"))
	golden(t, "mine.golden", r.ok("mine"))
}

// Rule from review of the lease work: a woken lease's length comes from the
// log, so two readers with different TTLs derive the same state.
func TestReadersWithDifferentTTLsAgree(t *testing.T) {
	scratch(t)
	t.Setenv("WEAVE_TTL", "10m")
	r := newRunner(t)
	id := r.id("on approval", "--wait", "user:alex:go")
	r.as("user:alex")
	r.at(time.Minute)
	r.ok("assert", "user:alex:go")

	var outs []string
	for _, ttl := range []string{"10m", "3h", ""} {
		t.Setenv("WEAVE_TTL", ttl)
		r.at(5 * time.Minute)
		outs = append(outs, r.ok("ls", "--json"))
		r.at(15 * time.Minute)
		outs = append(outs, r.ok("ls", "--json"))
	}
	if outs[0] != outs[2] || outs[0] != outs[4] || outs[1] != outs[3] || outs[1] != outs[5] {
		t.Fatalf("readers with different TTLs disagree:\n%s", strings.Join(outs, "\n---\n"))
	}
	// And the registrant's 10m is what applied: doing at 5m, lapsed by 15m.
	r.at(5 * time.Minute)
	if it := r.item(id); it.State != "doing" {
		t.Errorf("at 5m: %s", it.State)
	}
	r.at(15 * time.Minute)
	if it := r.item(id); it.State != "ready" {
		t.Errorf("at 15m, past the item's 10m ttl: %s", it.State)
	}
}

// The heartbeat has to keep pace with the item's liveness window, not the
// caller's TTL: an owner configured for 3h polling an item registered at 10m
// must still be live when its fact lands.
func TestPollingOwnerStaysLiveForAShortTTLItem(t *testing.T) {
	scratch(t)
	t.Setenv("WEAVE_TTL", "10m")
	r := newRunner(t)
	id := r.id("on approval", "--wait", "user:alex:go")
	t.Setenv("WEAVE_TTL", "3h")
	for d := time.Minute; d <= 50*time.Minute; d += time.Minute {
		r.at(d)
		r.ok("ls")
	}
	r.as("user:alex")
	r.at(50*time.Minute + 30*time.Second)
	r.ok("assert", "user:alex:go")
	if it := r.item(id); it.State != "doing" {
		t.Errorf("a polling owner's item went to %s, want doing", it.State)
	}
}

// The notify timeout has to end everything the command started. A child that
// outlives the shell holds wv's stderr open, and a caller reading wv through a
// pipe waits on it.
func TestNotifyTimeoutKillsTheWholeCommand(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out the notify timeout")
	}
	dir := scratch(t)
	home := filepath.Join(dir, "weave")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "survived")
	config := "notify = sleep 8; touch " + marker + "\n"
	if err := os.WriteFile(filepath.Join(home, "config"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	r := newRunner(t)
	start := time.Now()
	code, _, stderr := r.run("register", "y", "--wait", "user:alex:go")
	if code != exitOK || !strings.Contains(stderr, "notify command failed") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if took := time.Since(start); took > notifyTimeout+2*time.Second {
		t.Errorf("register took %v with a hung notifier", took)
	}
	// Had only the shell been killed, the sleep would finish and touch would
	// never run either — so wait past the sleep and check nothing of the
	// command is still alive to run its next step.
	time.Sleep(4 * time.Second)
	if _, err := os.Stat(marker); err == nil {
		t.Error("the notifier kept running after its timeout")
	}
}

// notify= runs once per new wait on a user's unmet fact, after the commit,
// and can never fail the write.
func TestNotify(t *testing.T) {
	dir := scratch(t)
	home := filepath.Join(dir, "weave")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "notified")
	config := `notify = printf '%s|%s|%s\n' "$WEAVE_NOTIFY_HANDLE" "$WEAVE_NOTIFY_FACT" "$WEAVE_NOTIFY_ASK" >> ` + out + "\n"
	if err := os.WriteFile(filepath.Join(home, "config"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	r := newRunner(t)
	// The title and ask are hostile on purpose: they reach the command only
	// as environment variables.
	id := r.id("x; touch "+filepath.Join(dir, "pwned"), "--wait", "user:alex:go=ok? $(touch "+filepath.Join(dir, "pwned")+")", "--wait", "ci:green")
	r.ok("wait", id, "user:alex:again")
	r.ok("wait", id, "user:alex:again") // a repeat notifies nobody
	r.ok("assert", "user:alex:done", "--for-user")
	r.ok("wait", id, "user:alex:done") // already true: nothing to ask

	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(got)), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "alex|user:alex:go|ok? $(touch") || lines[1] != "alex|user:alex:again|" {
		t.Errorf("notifications:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
		t.Error("a title or ask was executed by the notify command")
	}

	// A failing notifier is reported and the write still succeeds.
	if err := os.WriteFile(filepath.Join(home, "config"), []byte("notify = exit 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := r.run("register", "y", "--wait", "user:alex:other")
	if code != exitOK || !strings.Contains(stdout, "waiting") || !strings.Contains(stderr, "notify command failed") {
		t.Errorf("failing notifier: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}
