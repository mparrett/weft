package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/mparrett/weft/internal/event"
	"github.com/mparrett/weft/internal/weave"
)

func waitOn(it itemJSON, fact string) waitJSON {
	for _, w := range it.Waits {
		if w.Fact == fact {
			return w
		}
	}
	return waitJSON{}
}

// A yes can carry words, and they reach whoever wakes: mine, show, the item's
// JSON and the board.
func TestAnswerYesCarriesItsText(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	id := r.id("name the flag", "--wait", "user:alex:pick-a-name=foo or bar?")

	r.as("user:alex")
	out := r.ok("answer", "user:alex:pick-a-name", "bar, and rename the flag too")
	if !strings.Contains(out, `"bar, and rename the flag too"`) || !strings.Contains(out, "woke") {
		t.Errorf("answer output:\n%s", out)
	}
	if ev := lastEvent(t, dir); ev.Kind() != weave.KindFactAssert || ev.Str("answer") != "bar, and rename the flag too" {
		t.Errorf("recorded as %v", ev)
	}

	r.as("claude:s1")
	it := r.item(id)
	if w := waitOn(it, "user:alex:pick-a-name"); it.State != "doing" || !w.Met || w.Settled == nil || w.Settled.Answer != "bar, and rename the flag too" || w.Declined != nil {
		t.Errorf("woken item: state %s, wait %+v", it.State, w)
	}
	for _, view := range [][]string{{"mine"}, {"show", id}} {
		if out := r.ok(view...); !strings.Contains(out, `"bar, and rename the flag too"`) {
			t.Errorf("wv %v does not show the answer:\n%s", view, out)
		}
	}
	b := r.board()
	if len(b.Settled) != 1 || b.Settled[0].Answer != "bar, and rename the flag too" {
		t.Errorf("board settled: %+v", b.Settled)
	}
	// A bare assert still works and records no answer.
	r.id("other", "--wait", "user:alex:go")
	r.as("user:alex")
	r.ok("assert", "user:alex:go")
	if ev := lastEvent(t, dir); ev.Str("answer") != "" {
		t.Errorf("a bare assert recorded an answer: %v", ev)
	}
}

// A no leaves the fact not true, wakes the waiters back to their owners with
// the reason, and takes the question off the asker's list.
func TestDeclineWakesWithoutMakingTheFactTrue(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	live := r.id("push the release", "--wait", "user:alex:approve-push=ok to push?")

	r.as("user:alex")
	r.at(5 * time.Minute)
	out := r.ok("answer", "user:alex:approve-push", "--no", "not until the audit is done")
	for _, want := range []string{"DECLINED by user:alex", `"not until the audit is done"`, "woke", "doing", "!! declined: user:alex:approve-push"} {
		if !strings.Contains(out, want) {
			t.Errorf("decline output lacks %q:\n%s", want, out)
		}
	}
	if ev := lastEvent(t, dir); ev.Kind() != weave.KindFactDecline || ev.Str("text") != "not until the audit is done" || ev.Str("source") != event.SourceAsserted {
		t.Errorf("recorded as %v", ev)
	}

	// The fact is not true, anywhere a program could look.
	who := r.ok("who", "user:alex:approve-push")
	if !strings.Contains(who, "not yet") || !strings.Contains(who, "last answer: DECLINED") {
		t.Errorf("who after a decline:\n%s", who)
	}
	whoJSON := decode[struct {
		State factJSON `json:"state"`
	}](t, r.ok("who", "user:alex:approve-push", "--json"))
	if whoJSON.State.True {
		t.Error("a declined fact reads as true")
	}

	// The item woke to its live owner, and says why on every view of it.
	it := r.item(live)
	w := waitOn(it, "user:alex:approve-push")
	if it.State != "doing" || it.Lease == nil || !it.Lease.Woken || it.Lease.Holder != "claude:s1" {
		t.Errorf("declined item: state %s, lease %+v", it.State, it.Lease)
	}
	if w.Met || w.Settled != nil || w.Declined == nil || w.Declined.Text != "not until the audit is done" || w.Declined.By != "user:alex" {
		t.Errorf("declined wait: %+v", w)
	}
	r.as("claude:s1")
	for _, view := range [][]string{{"mine"}, {"show", live}, {"ls"}} {
		out := r.ok(view...)
		if !strings.Contains(out, "declined") && !strings.Contains(out, "DECLINED") {
			t.Errorf("wv %v does not mark the decline:\n%s", view, out)
		}
	}
	if out := r.ok("mine"); !strings.Contains(out, `"not until the audit is done"`) {
		t.Errorf("mine does not carry the reason:\n%s", out)
	}
	// It is off the asker's list and off the board's columns.
	if out := r.ok("waiting", "--on", "alex"); strings.TrimSpace(out) != "" {
		t.Errorf("a declined question is still listed as waiting:\n%s", out)
	}
	if b := r.board(); len(b.Columns) != 0 || len(b.Lanes) != 0 || len(b.Settled) != 0 {
		t.Errorf("board after a decline: %d columns, %d lanes, %d settled", len(b.Columns), len(b.Lanes), len(b.Settled))
	}
}

// With a dead owner, a declined item is ready, like any wake.
func TestDeclineForADeadOwnerIsReady(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	id := r.id("push", "--wait", "user:alex:go")
	r.as("user:alex")
	r.at(3 * time.Hour)
	r.ok("answer", "user:alex:go", "--no", "no")
	if it := r.item(id); it.State != "ready" || it.Owner != "claude:s1" {
		t.Errorf("state %s, owner %s", it.State, it.Owner)
	}
}

// A no answers the waits that exist. A wait added afterwards is a new question.
func TestDeclineAnswersOnlyTheWaitsThatExist(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	first := r.id("first", "--wait", "user:alex:go", "--wait", "thing:built")
	r.as("user:alex")
	r.ok("answer", "user:alex:go", "--no", "not this way")
	r.as("claude:s1")

	// Still held by its other wait; the decline shows, and it has not woken.
	if it := r.item(first); it.State != "waiting" || waitOn(it, "user:alex:go").Declined == nil {
		t.Errorf("first: %s %+v", it.State, it.Waits)
	}
	second := r.id("second", "--wait", "user:alex:go=again, differently?")
	if it := r.item(second); it.State != "waiting" || waitOn(it, "user:alex:go").Declined != nil {
		t.Errorf("a wait added after the decline was born declined: %+v", it.Waits)
	}
	if out := r.ok("waiting", "--on", "alex"); !strings.Contains(out, "second") || strings.Contains(out, "first") {
		t.Errorf("waiting should list only the new question:\n%s", out)
	}

	// Re-asking: waiting again on the declined fact reopens it with the new ask.
	out := r.ok("wait", first, "user:alex:go", "--ask", "what if we do it the other way?")
	if strings.Contains(out, "declined") {
		t.Errorf("a re-asked wait still shows as declined:\n%s", out)
	}
	it := r.item(first)
	if w := waitOn(it, "user:alex:go"); w.Declined != nil || w.Ask != "what if we do it the other way?" || len(it.Waits) != 2 {
		t.Errorf("re-asked wait: %+v", it.Waits)
	}

	// A yes after the no works normally, for both.
	r.as("user:alex")
	r.ok("answer", "user:alex:go", "fine, the other way")
	if it := r.item(second); it.State == "waiting" || !waitOn(it, "user:alex:go").Met {
		t.Errorf("a yes after a no did not land: %s %+v", it.State, it.Waits)
	}
	if it := r.item(first); waitOn(it, "user:alex:go").Declined != nil || !waitOn(it, "user:alex:go").Met {
		t.Errorf("first after the yes: %+v", it.Waits)
	}
	if out := r.ok("who", "user:alex:go"); strings.Contains(out, "DECLINED") {
		t.Errorf("who still reports the old decline once the fact is true:\n%s", out)
	}
}

// An item woken by a decline, then answered yes, keeps a met wait and no
// declined marker: the yes is what stands.
func TestYesAfterDeclineClearsTheMarker(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	id := r.id("push", "--wait", "user:alex:go")
	r.as("user:alex")
	r.ok("answer", "user:alex:go", "--no", "not yet")
	r.ok("answer", "user:alex:go", "ok now")
	it := r.item(id)
	if w := waitOn(it, "user:alex:go"); !w.Met || w.Declined != nil || w.Settled.Answer != "ok now" {
		t.Errorf("%+v", w)
	}
	if out := r.ok("ls"); strings.Contains(out, "declined") {
		t.Errorf("ls still marks it declined:\n%s", out)
	}
}

func TestDeclineRules(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	r.id("push", "--wait", "user:alex:go", "--wait", "user:alex:other")

	// An agent may not say no for a person any more than yes.
	if code, _, stderr := r.run("answer", "user:alex:go", "--no", "nope"); code != exitRejected || !strings.Contains(stderr, "--for-user") {
		t.Errorf("an agent declined a user fact: exit %d, %q", code, stderr)
	}
	// A reason is required.
	if code, _, _ := r.run("answer", "user:alex:go", "--no"); code != exitUsage {
		t.Errorf("--no without text: exit %d", code)
	}
	// assert has no --no and takes no text.
	if code, _, _ := r.run("assert", "user:alex:go", "--no", "x"); code != exitUsage {
		t.Errorf("assert --no: exit %d", code)
	}
	if code, _, _ := r.run("assert", "user:alex:go", "words"); code != exitUsage {
		t.Errorf("assert with text: exit %d", code)
	}
	// Relayed, it is marked as a relay.
	out := r.ok("answer", "user:alex:go", "--no", "alex said no", "--for-user")
	if !strings.Contains(out, "FOR user alex by s1 · claude (relayed") {
		t.Errorf("a relayed decline is not marked:\n%s", out)
	}
	if ev := lastEvent(t, dir); ev.Str("for_user") != "alex" || ev.Str("source") != event.SourceInferred {
		t.Errorf("relayed decline recorded as %v", ev)
	}

	// Nothing waiting: nothing to answer, nothing written.
	r.as("user:alex")
	before := logBytes(t, dir)
	if code, _, stderr := r.run("answer", "user:alex:nobody-asked", "--no", "no"); code != exitOK || !strings.Contains(stderr, "nothing is waiting") {
		t.Errorf("declining an unasked fact: exit %d, %q", code, stderr)
	}
	// The wait already declined: the same.
	r.ok("answer", "user:alex:go", "--no", "again")
	if !bytes.Equal(before, logBytes(t, dir)) {
		t.Error("a decline with no open question wrote to the log")
	}
	// A fact that is true is never taken back.
	r.ok("answer", "user:alex:other")
	if code, _, stderr := r.run("answer", "user:alex:other", "--no", "changed my mind"); code != exitRejected || !strings.Contains(stderr, "never taken back") {
		t.Errorf("declining a true fact: exit %d, %q", code, stderr)
	}
	// time: facts are the clock's.
	if code, _, _ := r.run("answer", "time:2026-06-01", "--no", "no"); code != exitRejected {
		t.Errorf("declining a time fact: exit %d", code)
	}
}

func TestUnwait(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	id := r.id("do it tonight", "--wait", "user:alex:go=now?", "--wait", "thing:built")

	// One of two: still waiting, on the other.
	out := r.ok("unwait", id, "user:alex:go")
	if !strings.Contains(out, "waiting") || strings.Contains(out, "user:alex:go") {
		t.Errorf("unwait output:\n%s", out)
	}
	if ev := lastEvent(t, dir); ev.Kind() != weave.KindItemUnwait || ev.Str("fact") != "user:alex:go" {
		t.Errorf("recorded as %v", ev)
	}
	if it := r.item(id); len(it.Waits) != 1 || it.Waits[0].Fact != "thing:built" || it.State != "waiting" {
		t.Errorf("after unwait: %s %+v", it.State, it.Waits)
	}
	if out := r.ok("waiting", "--on", "alex"); strings.TrimSpace(out) != "" {
		t.Errorf("the withdrawn question is still listed:\n%s", out)
	}
	// Again: nothing there, nothing written.
	before := logBytes(t, dir)
	if code, _, stderr := r.run("unwait", id, "user:alex:go"); code != exitOK || !strings.Contains(stderr, "does not wait on") {
		t.Errorf("repeat unwait: exit %d, %q", code, stderr)
	}
	if !bytes.Equal(before, logBytes(t, dir)) {
		t.Error("a repeat unwait wrote to the log")
	}

	// Another agent may not unblock someone else's item.
	r.as("claude:other")
	if code, _, stderr := r.run("unwait", id, "thing:built"); code != exitRejected || !strings.Contains(stderr, "only its owner or a person") {
		t.Errorf("another agent dropped a wait: exit %d, %q", code, stderr)
	}
	// The last wait, dropped by the owner: it wakes to them.
	r.as("claude:s1")
	r.ok("unwait", id, "thing:built")
	if it := r.item(id); it.State != "doing" || it.Lease == nil || !it.Lease.Woken || len(it.Waits) != 0 {
		t.Errorf("after the last unwait: %s, lease %+v, waits %+v", it.State, it.Lease, it.Waits)
	}

	// Swapping is unwait then wait.
	swap := r.id("re-date me", "--wait", "user:alex:when")
	r.ok("unwait", swap, "user:alex:when")
	r.ok("wait", swap, "time:2026-03-05")
	if it := r.item(swap); it.State != "waiting" || len(it.Waits) != 1 || it.Waits[0].Fact != "time:2026-03-05" {
		t.Errorf("swapped: %s %+v", it.State, it.Waits)
	}

	// A closed item's waits are history.
	r.ok("cancel", swap)
	if code, _, _ := r.run("unwait", swap, "time:2026-03-05"); code != exitRejected {
		t.Errorf("unwait on a closed item: exit %d", code)
	}
	if code, _, _ := r.run("unwait", "ffffffffff", "x:y"); code != exitNotFound {
		t.Errorf("unwait on no item: exit %d", code)
	}
}

// A person may drop a wait on anyone's item; with the owner gone quiet, the
// item is ready rather than doing.
func TestAPersonMayUnwait(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	id := r.id("stuck", "--wait", "typo:fcat")
	r.as("user:alex")
	r.at(3 * time.Hour)
	r.ok("unwait", id, "typo:fcat")
	if it := r.item(id); it.State != "ready" || it.Owner != "claude:s1" {
		t.Errorf("state %s, owner %s", it.State, it.Owner)
	}
}

// Dropping a wait that was already met wakes nothing: it was not holding the
// item, so nothing landed.
func TestUnwaitingAMetWaitDoesNotWake(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	id := r.id("two", "--wait", "user:alex:a")
	r.as("user:alex")
	r.ok("assert", "user:alex:a")
	r.at(3 * time.Hour) // the woken lease has lapsed; the item is ready
	r.as("claude:s1")
	if got := r.state(id); got != "ready" {
		t.Fatalf("before: %s", got)
	}
	r.ok("unwait", id, "user:alex:a")
	if it := r.item(id); it.State != "ready" || it.Lease != nil {
		t.Errorf("dropping a met wait woke the item: %s %+v", it.State, it.Lease)
	}
}

// A renewal puts the lease one of its own lengths out again: a long lease
// stays long, and a short one stays short.
func TestRenewalKeepsTheLeasesOwnLength(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	long := r.id("long job")
	r.ok("take", long, "--ttl", "2h")
	r.at(110 * time.Minute)
	r.ok("mine") // inside the last sixth: renews
	it := r.item(long)
	if got, _ := time.Parse(time.RFC3339, it.Lease.Expires); got.Sub(t0) < 3*time.Hour+45*time.Minute {
		t.Errorf("a renewed 2h lease runs until %s, want about 3h50m after the start", it.Lease.Expires)
	}
	if it.Lease.TTLSeconds != 7200 {
		t.Errorf("lease length %ds, want 7200", it.Lease.TTLSeconds)
	}
	r.ok("release", long)

	short := r.id("short job")
	r.at(4 * time.Hour)
	r.ok("take", short, "--ttl", "2m")
	r.at(4*time.Hour + 110*time.Second)
	r.ok("mine")
	it = r.item(short)
	got, _ := time.Parse(time.RFC3339, it.Lease.Expires)
	if d := got.Sub(t0.Add(4 * time.Hour)); d < 3*time.Minute || d > 4*time.Minute {
		t.Errorf("a renewed 2m lease runs %s past its start, want about 3m50s (not 30m)", d)
	}
	// And it does lapse on its own schedule.
	r.at(4*time.Hour + 10*time.Minute)
	r.as("user:alex")
	if got := r.state(short); got != "ready" {
		t.Errorf("a 2m lease was still held 10 minutes on: %s", got)
	}
}

// A short lease is not renewed on every call: the throttle is a sixth of the
// lease's own length.
func TestAShortLeaseDoesNotRenewOnEveryCall(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	id := r.id("short job")
	r.ok("take", id, "--ttl", "10m")
	before := logBytes(t, dir)
	for i := 0; i < 20; i++ {
		r.ok("mine")
	}
	if !bytes.Equal(before, logBytes(t, dir)) {
		t.Error("calls in the first sixth of a 10m lease wrote renewals")
	}
}

// Dropping a wait that already landed must not take the wake with it: the
// owner who was handed the item keeps it.
func TestUnwaitingALandedWaitKeepsTheWokenLease(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	no := r.id("declined", "--wait", "user:alex:go")
	yes := r.id("approved", "--wait", "user:alex:fine")
	r.as("user:alex")
	r.at(5 * time.Minute)
	r.ok("answer", "user:alex:go", "--no", "no")
	r.ok("assert", "user:alex:fine")
	r.as("claude:s1")
	for id, fact := range map[string]string{no: "user:alex:go", yes: "user:alex:fine"} {
		r.ok("unwait", id, fact)
		if it := r.item(id); it.State != "doing" || it.Lease == nil || it.Lease.Holder != "claude:s1" || len(it.Waits) != 0 {
			t.Errorf("after unwaiting %s: %s, lease %+v", fact, it.State, it.Lease)
		}
	}
}

// An adopted lease keeps the length it was taken with, so the new session's
// renewals put it a full length out, not just what was left.
func TestAdoptedLeaseKeepsItsLength(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	id := r.id("job", "--take")
	r.as("claude:s2")
	r.at(24 * time.Minute)
	r.ok("adopt", "claude:s1")
	if it := r.item(id); it.Lease == nil || it.Lease.Holder != "claude:s2" || it.Lease.TTLSeconds != 1800 {
		t.Fatalf("adopted lease: %+v", it.Lease)
	}
	r.at(29 * time.Minute)
	r.ok("mine")
	r.at(50 * time.Minute)
	if got := r.state(id); got != "doing" {
		t.Errorf("an adopted lease renewed at 29m was gone by 50m: %s", got)
	}
}

// A decline that wrote nothing must not report an earlier one as its own.
func TestDeclineJSONReportsOnlyItsOwnDecline(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.id("push", "--wait", "user:alex:go")
	r.as("user:alex")
	type out struct {
		Declined *declineJSON `json:"declined"`
	}
	if o := decode[out](t, r.ok("answer", "user:alex:go", "--no", "not yet", "--json")); o.Declined == nil || o.Declined.Text != "not yet" {
		t.Errorf("first decline: %+v", o.Declined)
	}
	if o := decode[out](t, r.ok("answer", "user:alex:go", "--no", "use the other branch", "--json")); o.Declined != nil {
		t.Errorf("a decline that wrote nothing reported %+v", o.Declined)
	}
}
