package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// at moves the runner's clock to t0+d. Readings still advance, by a
// millisecond each, so two events in one test never share a timestamp.
func (r *runner) at(d time.Duration) {
	n := 0
	r.now = func() time.Time {
		n++
		return t0.Add(d + time.Duration(n)*time.Millisecond)
	}
}

func (r *runner) as(actor string) { r.t.Setenv("WEAVE_ACTOR", actor) }

func (r *runner) item(id string) itemJSON {
	r.t.Helper()
	var it itemJSON
	if err := json.Unmarshal([]byte(r.ok("show", id, "--json")), &it); err != nil {
		r.t.Fatal(err)
	}
	return it
}

// D2: expiry is computed on read. Nothing is written when a lease lapses, and
// the item remembers who had it.
func TestLeaseExpiresOnReadWithNoWrite(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	id := r.id("fix the flake")
	r.ok("take", id)
	if it := r.item(id); it.State != "doing" || it.Lease == nil || it.Lease.Holder != "claude:s1" {
		t.Fatalf("after take: %+v", it)
	}
	before := logBytes(t, dir)

	r.at(31 * time.Minute)
	it := r.item(id)
	if it.State != "ready" || it.Lease != nil {
		t.Errorf("31m later: state %s, lease %+v; want ready with no lease", it.State, it.Lease)
	}
	if it.Owner != "claude:s1" {
		t.Errorf("expired item forgot its last owner: %q", it.Owner)
	}
	r.ok("ls")
	if !bytes.Equal(before, logBytes(t, dir)) {
		t.Error("reading an expired lease wrote to the log")
	}
}

// D2: any wv call by the holder renews, but at most once per sixth of a TTL,
// so calls inside that window append nothing.
func TestHolderCallsRenewThrottled(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	id := r.id("fix the flake")
	r.ok("take", id)
	before := logBytes(t, dir)

	for _, d := range []time.Duration{time.Second, time.Minute, 4 * time.Minute} {
		r.at(d)
		r.ok("ls")
	}
	if !bytes.Equal(before, logBytes(t, dir)) {
		t.Fatal("reads inside the throttle grew the log")
	}

	r.at(20 * time.Minute)
	r.ok("ls")
	after := logBytes(t, dir)
	if n := bytes.Count(after, []byte("\n")) - bytes.Count(before, []byte("\n")); n != 1 {
		t.Fatalf("a read past the throttle appended %d events, want 1", n)
	}
	if last := lastEvent(t, dir); last.Kind() != "agent.seen" {
		t.Errorf("renewal was written as %s", last.Kind())
	}
	r.ok("ls")
	if !bytes.Equal(after, logBytes(t, dir)) {
		t.Error("a second read right after a renewal grew the log")
	}

	// 40m after the take the original lease is long gone; the renewal at 20m
	// carries it to 50m.
	r.as("user:alex")
	r.at(40 * time.Minute)
	if it := r.item(id); it.State != "doing" {
		t.Errorf("renewed lease did not hold: %s", it.State)
	}
	r.at(51 * time.Minute)
	if it := r.item(id); it.State != "ready" {
		t.Errorf("renewed lease never expired: %s", it.State)
	}
}

// A holder that calls a little more often than twice per TTL must keep its
// lease: each call has to count, not only the ones near the end.
func TestSparseCallsKeepTheLease(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	id := r.id("slow and steady")
	r.ok("take", id)
	for d := 14 * time.Minute; d <= 3*time.Hour; d += 16 * time.Minute {
		r.at(d)
		if it := r.item(id); it.State != "doing" {
			t.Fatalf("lease lost at %v with a call every 16m: %s", d, it.State)
		}
	}
}

// A wait on a fact that is already true holds nothing up, so it must not end
// a lease: nothing would ever hand the item back.
func TestAnAlreadyMetWaitKeepsTheLease(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.ok("assert", "ci:green")
	id := r.id("fix flake", "--take")
	r.as("claude:s2")
	r.ok("wait", id, "ci:green")
	if it := r.item(id); it.State != "doing" || it.Lease.Holder != "claude:s1" {
		t.Errorf("an already-met wait ended the lease: %+v", it)
	}
	if _, out, _ := r.run("next"); strings.Contains(out, "fix flake") {
		t.Errorf("another agent was handed an item in progress:\n%s", out)
	}
}

// Someone else's calls renew nothing.
func TestOnlyTheHolderRenews(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	id := r.id("fix the flake")
	r.ok("take", id)
	r.as("claude:s2")
	r.at(20 * time.Minute)
	r.ok("ls")
	r.at(31 * time.Minute)
	if it := r.item(id); it.State != "ready" {
		t.Errorf("another agent's read kept the lease alive: %s", it.State)
	}
}

// D2: a new wait ends the lease and keeps the owner.
func TestAddingAWaitEndsTheLease(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	id := r.id("ship it", "--take")
	if it := r.item(id); it.State != "doing" {
		t.Fatalf("register --take: %s", it.State)
	}
	r.ok("wait", id, "user:alex:go", "--ask", "ok to ship?")
	it := r.item(id)
	if it.State != "waiting" || it.Lease != nil || it.Owner != "claude:s1" {
		t.Errorf("after wait: state %s, lease %+v, owner %s", it.State, it.Lease, it.Owner)
	}
}

// D6: when the last wait lands the item goes straight to its last owner if
// that agent is live, and to ready if it is not.
func TestWakeGoesToALiveOwnerElseReady(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	soon := r.id("soon", "--wait", "user:alex:a")
	late := r.id("late", "--wait", "user:alex:b")

	r.as("user:alex")
	r.at(5 * time.Minute)
	out := r.ok("assert", "user:alex:a")
	if !strings.Contains(out, "woke") || !strings.Contains(out, "doing") {
		t.Errorf("assert did not report the wake as doing:\n%s", out)
	}
	it := r.item(soon)
	if it.State != "doing" || it.Lease == nil || it.Lease.Holder != "claude:s1" || !it.Lease.Woken {
		t.Errorf("woken item: %+v, lease %+v", it.State, it.Lease)
	}

	// Two hours on, claude:s1 has written nothing: it is not live.
	r.at(2 * time.Hour)
	r.ok("assert", "user:alex:b")
	if it := r.item(late); it.State != "ready" || it.Owner != "claude:s1" {
		t.Errorf("item woken for a dead owner: state %s, owner %s", it.State, it.Owner)
	}
	// And the woken lease on the first lapsed, since its holder never came back.
	if it := r.item(soon); it.State != "ready" {
		t.Errorf("woken lease never expired: %s", it.State)
	}
}

// An agent that only polls stays live, so its item comes back to it.
func TestPollingKeepsAWaitingOwnerLive(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	id := r.id("later", "--wait", "user:alex:go")
	for d := 10 * time.Minute; d <= 2*time.Hour; d += 10 * time.Minute {
		r.at(d)
		r.ok("ls")
	}
	r.as("user:alex")
	r.at(2*time.Hour + time.Minute)
	r.ok("assert", "user:alex:go")
	if it := r.item(id); it.State != "doing" {
		t.Errorf("a polling owner's item went to %s, want doing", it.State)
	}
}

// A wait on a fact that was already true never held the item up, so nothing
// lands and it is simply ready.
func TestAWaitThatWasAlreadyTrueDoesNotWake(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.ok("assert", "ci:green")
	id := r.id("deploy", "--wait", "ci:green")
	if it := r.item(id); it.State != "ready" {
		t.Errorf("state %s, want ready", it.State)
	}
}

func TestTakeRules(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	free := r.id("free")
	blocked := r.id("blocked", "--wait", "ci:green")
	r.ok("take", free)

	if code, _, stderr := r.run("take", blocked); code != exitRejected || !strings.Contains(stderr, "ci:green") {
		t.Errorf("take on a waiting item: exit %d, stderr %s", code, stderr)
	}
	r.as("claude:s2")
	if code, _, stderr := r.run("take", free); code != exitRejected || !strings.Contains(stderr, "claude:s1") {
		t.Errorf("take on another agent's item: exit %d, stderr %s", code, stderr)
	}
	// Once the lease lapses anyone may take it, and it remembers the new owner.
	r.at(31 * time.Minute)
	r.ok("take", free, "--ttl", "2h")
	r.at(2 * time.Hour)
	if it := r.item(free); it.State != "doing" || it.Owner != "claude:s2" {
		t.Errorf("after retake: state %s, owner %s", it.State, it.Owner)
	}
	r.ok("done", free)
	if code, _, _ := r.run("take", free); code != exitRejected {
		t.Errorf("take on a done item: exit %d", code)
	}
}

func TestRelease(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	id := r.id("try this", "--wait", "ci:green")
	r.ok("assert", "ci:green") // wakes to claude:s1

	r.as("claude:s2")
	if code, _, _ := r.run("release", id); code != exitRejected {
		t.Errorf("an agent released another agent's lease: exit %d", code)
	}
	r.as("claude:s1")
	r.ok("release", id)
	// A released item stays released: the wake that put it in doing is behind
	// it and must not put it back.
	if it := r.item(id); it.State != "ready" || it.Owner != "claude:s1" {
		t.Errorf("after release: state %s, owner %s", it.State, it.Owner)
	}
	before := logBytes(t, dir)
	r.ok("release", id)
	if !bytes.Equal(before, logBytes(t, dir)) {
		t.Error("releasing an idle item grew the log")
	}
	// The operator may release anyone's lease.
	r.ok("take", id)
	r.as("user:alex")
	r.ok("release", id)
	if it := r.item(id); it.State != "ready" {
		t.Errorf("operator release: %s", it.State)
	}
}

// D12: next never crosses a repo or a workstream.
func TestNextStaysInItsRepoAndWorkstream(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	r.id("other repo", "--ns", "acme/web")
	r.id("other workstream", "--workstream", "billing")
	r.as("claude:s2")
	theirs := r.id("registered by someone else")
	r.as("claude:s1")
	mine := r.id("mine, registered later")

	before := logBytes(t, dir)
	if out := r.ok("next", "--peek"); !strings.Contains(out, "mine, registered later") {
		t.Errorf("peek did not prefer the caller's own item:\n%s", out)
	}
	if !bytes.Equal(before, logBytes(t, dir)) {
		t.Error("next --peek wrote to the log")
	}

	var got []string
	for i := 0; i < 2; i++ {
		got = append(got, strings.Fields(r.ok("next"))[0])
	}
	if got[0] != mine || got[1] != theirs {
		t.Errorf("next returned %v, want [%s %s]", got, mine, theirs)
	}
	if it := r.item(mine); it.State != "doing" {
		t.Errorf("next did not take the item: %s", it.State)
	}

	code, stdout, stderr := r.run("next")
	if code != exitOK || stdout != "" || !strings.Contains(stderr, "nothing ready in acme/api") {
		t.Errorf("empty next: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if out := r.ok("next", "--json"); strings.TrimSpace(out) != "null" {
		t.Errorf("empty next --json: %q", out)
	}
	// The two out-of-scope items are still ready, for the operator to route.
	if out := r.ok("ls", "--state", "ready"); strings.Count(out, "\n") != 2 {
		t.Errorf("out-of-scope items were touched:\n%s", out)
	}
	t.Setenv("WEAVE_WORKSTREAM", "billing")
	if out := r.ok("next", "--peek"); !strings.Contains(out, "other workstream") {
		t.Errorf("next in the billing workstream:\n%s", out)
	}
}

// D7: a new session adopts an old one's leases, items and asks.
func TestAdopt(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	held := r.id("half done", "--take")
	parked := r.id("on approval", "--wait", "user:alex:go=ok to push?")

	r.as("claude:s2")
	r.at(10 * time.Minute)
	out := r.ok("adopt", "s1")
	for _, want := range []string{"half done", "on approval", "ask: ok to push?"} {
		if !strings.Contains(out, want) {
			t.Errorf("adopt output missing %q:\n%s", want, out)
		}
	}
	// Read as the operator from here: the new holder's own calls would renew
	// the lease, and this is about what adoption alone does.
	r.as("user:alex")
	if it := r.item(held); it.State != "doing" || it.Lease.Holder != "claude:s2" {
		t.Errorf("lease did not move: %+v", it)
	}
	if it := r.item(parked); it.Owner != "claude:s2" {
		t.Errorf("waiting item did not move: owner %s", it.Owner)
	}
	// The lease keeps the time it had, it does not restart.
	r.at(31 * time.Minute)
	if it := r.item(held); it.State != "ready" {
		t.Errorf("an adopted lease outlived its expiry: %s", it.State)
	}
	// The adopted item wakes to the new session.
	r.as("claude:s2")
	r.at(35 * time.Minute)
	r.ok("ls")
	r.as("user:alex")
	r.ok("assert", "user:alex:go")
	if it := r.item(parked); it.State != "doing" || it.Lease.Holder != "claude:s2" {
		t.Errorf("adopted item woke to %+v", it.Lease)
	}

	before := logBytes(t, dir)
	r.as("claude:s3")
	r.ok("adopt", "claude:s1")
	if !bytes.Equal(before, logBytes(t, dir)) {
		t.Error("adopting an agent that owns nothing grew the log")
	}
	if code, _, _ := r.run("adopt", "claude:s3"); code != exitRejected {
		t.Errorf("adopting yourself: exit %d", code)
	}
	if code, _, _ := r.run("adopt", "user:alex"); code != exitRejected {
		t.Errorf("adopting a person: exit %d", code)
	}
}

func TestRegisterTakeExcludesWaits(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	for _, extra := range [][]string{{"--wait", "ci:green"}, {"--triage"}, {"--for", "claude:s2"}} {
		args := append([]string{"register", "x", "--take"}, extra...)
		if code, _, _ := r.run(args...); code != exitUsage {
			t.Errorf("wv %s: exit %d, want %d", strings.Join(args, " "), code, exitUsage)
		}
	}
}

// A lease reports its length as taken, so a page can tell how much is left:
// a short --ttl take starts full, and a renewal does not change the measure.
func TestLeaseReportsItsTakenLength(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	id := r.id("Update docs")
	r.ok("take", id, "--ttl", "5m")
	if l := r.item(id).Lease; l == nil || l.TTLSeconds != 300 {
		t.Fatalf("lease after a 5m take: %+v, want ttl_seconds 300", l)
	}
	r.at(3 * time.Minute)
	r.ok("mine") // the holder's call renews its lease
	l := r.item(id).Lease
	if l == nil || l.TTLSeconds != 300 || l.Expires <= "2026-03-01T12:05:00Z" {
		t.Errorf("lease after a renewal: %+v, want ttl_seconds 300 and a later expiry", l)
	}
}

// An open item with no live lease says how its last one ended: run out,
// released (by the holder or by a person routing it), or ended by a wait.
func TestLeaseEnded(t *testing.T) {
	scratch(t)
	r := newRunner(t)

	lapsed := r.id("Update docs")
	r.ok("take", lapsed, "--ttl", "5m")
	released := r.id("Rotate keys")
	r.ok("take", released)
	r.ok("release", released)
	routed := r.id("Draft plan")
	r.ok("take", routed)
	blocked := r.id("Merge #12")
	r.ok("take", blocked)
	r.ok("wait", blocked, "ci:acme/api#12:green")
	never := r.id("Untouched")

	r.as("user:alex")
	r.ok("release", routed)
	r.as("claude:s1")
	// Past any renewal: every command claude:s1 ran above renewed its leases.
	r.at(2 * time.Hour)

	for id, want := range map[string]string{lapsed: "expired", released: "released", routed: "released", blocked: "waiting"} {
		end := r.item(id).LeaseEnded
		if end == nil || end.How != want || end.Holder != "claude:s1" {
			t.Errorf("%s: lease_ended %+v, want %s by claude:s1's lease", r.item(id).Title, end, want)
		}
	}
	if by := r.item(routed).LeaseEnded.By; by != "user:alex" {
		t.Errorf("routed: by %q, want the person who released it", by)
	}
	if end := r.item(lapsed).LeaseEnded; end == nil || end.At >= "2026-03-01T14:00:00Z" {
		t.Errorf("expired %+v, want the lease's own expiry, not the reading time", end)
	}
	if end := r.item(never).LeaseEnded; end != nil {
		t.Errorf("never held: %+v", end)
	}

	// Taking it again clears the story; the live lease is the news now.
	r.ok("take", lapsed)
	if it := r.item(lapsed); it.LeaseEnded != nil || it.Lease == nil {
		t.Errorf("after a new take: ended %+v, lease %+v", it.LeaseEnded, it.Lease)
	}
}

// A woken lease has no event of its own, so its running out is worked out
// the same way as a taken one's.
func TestLeaseEndedWoken(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	id := r.id("Ship it", "--wait", "user:alex:go")
	r.as("user:alex")
	r.ok("assert", "user:alex:go")
	if l := r.item(id).Lease; l == nil || !l.Woken {
		t.Fatalf("want a woken lease to claude:s1, got %+v", l)
	}
	r.at(2 * time.Hour)
	end := r.item(id).LeaseEnded
	if end == nil || end.How != "expired" || end.Holder != "claude:s1" {
		t.Errorf("woken lease ran out: %+v", end)
	}
}

// A lease that ran out keeps saying so after a later event clears the item's
// lease record, here a wait added by someone else.
func TestLeaseEndedSurvivesALaterWait(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	id := r.id("Update docs")
	r.ok("take", id, "--ttl", "5m")
	r.at(2 * time.Hour)
	r.as("user:alex")
	r.ok("wait", id, "user:alex:review")
	end := r.item(id).LeaseEnded
	if end == nil || end.How != "expired" || end.Holder != "claude:s1" || end.At >= "2026-03-01T14:00:00Z" {
		t.Errorf("after a wait on a lapsed lease: %+v, want it still expired at the lease's own time", end)
	}
}

// Queuing work for another agent: an unowned item wakes to ready, not to
// whoever registered it, and the agent that takes it becomes its owner.
func TestUnownedItemWakesToReadyForWhoeverTakesIt(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.as("claude:builder")
	build := r.id("Build the thing", "--make", "thing:built", "--take")
	r.as("claude:operator")
	follow := r.id("Follow up", "--wait", "thing:built", "--unowned")
	if it := r.item(follow); it.Owner != "" || it.State != "waiting" {
		t.Fatalf("registered: owner %q, state %s; want no owner, waiting", it.Owner, it.State)
	}
	if out := r.ok("show", follow); !strings.Contains(out, "none: whoever takes it") {
		t.Fatalf("show should say nobody owns it:\n%s", out)
	}
	r.as("claude:builder")
	r.ok("done", build)
	// The operator was live when the fact landed; an owned item would have
	// woken into a lease for it (D6). An unowned one has nobody to wake to.
	if s := r.state(follow); s != "ready" {
		t.Fatalf("after the build: %s, want ready", s)
	}
	r.as("claude:operator")
	// Its registrant sees it, but as queued, not as its own work.
	if out := r.ok("mine"); !strings.Contains(out, "queued by you") || strings.Index(out, follow) < strings.Index(out, "queued by you") {
		t.Fatalf("mine should list the item only under queued:\n%s", out)
	}
	r.as("claude:builder")
	r.ok("next")
	if it := r.item(follow); it.Owner != "claude:builder" || it.State != "doing" {
		t.Fatalf("after next: owner %q, state %s; want the builder, doing", it.Owner, it.State)
	}
}

func TestUnownedRefusesTakeAndFor(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	for _, args := range [][]string{{"x", "--unowned", "--take"}, {"x", "--unowned", "--for", "claude:s2"}} {
		if code, _, stderr := r.run(append([]string{"register"}, args...)...); code != exitUsage || !strings.Contains(stderr, "--unowned") {
			t.Errorf("register %v: exit %d, stderr %q; want a usage error", args, code, stderr)
		}
	}
}

// An unowned item's waits are its registrant's to drop, as an owned item's
// are its owner's.
func TestUnownedItemWaitsAreTheRegistrants(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.as("claude:operator")
	id := r.id("Follow up", "--wait", "thing:built", "--unowned")
	r.as("claude:other")
	if code, _, _ := r.run("unwait", id, "thing:built"); code != exitRejected {
		t.Fatalf("another agent dropped the wait: exit %d", code)
	}
	r.as("claude:operator")
	r.ok("unwait", id, "thing:built")
}

// A session that clears its context and adopts its old self keeps the waits
// of what it queued unowned, and sees them in mine.
func TestAdoptCarriesQueuedUnownedItems(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.as("claude:old")
	id := r.id("Follow up", "--wait", "thing:built", "--unowned")
	r.as("claude:new")
	if out := r.ok("adopt", "claude:old"); !strings.Contains(out, id) {
		t.Fatalf("adopt did not list the queued item:\n%s", out)
	}
	if out := r.ok("mine"); !strings.Contains(out, "queued by you") || !strings.Contains(out, id) {
		t.Fatalf("mine does not list the queued item:\n%s", out)
	}
	r.as("claude:old")
	if code, _, _ := r.run("unwait", id, "thing:built"); code != exitRejected {
		t.Fatalf("the adopted session still dropped the wait: exit %d", code)
	}
	// Adopted back: the original session speaks for it again.
	r.ok("adopt", "claude:new")
	r.as("claude:new")
	if code, _, _ := r.run("unwait", id, "thing:built"); code != exitRejected {
		t.Fatalf("a session adopted back still dropped the wait: exit %d", code)
	}
	r.as("claude:old")
	r.ok("unwait", id, "thing:built")
}

func TestShowClosedUnownedItemSaysNone(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	id := r.id("x", "--wait", "thing:built", "--unowned")
	r.ok("cancel", id)
	if out := r.ok("show", id); strings.Contains(out, "whoever takes it") {
		t.Fatalf("a cancelled item still offers itself to be taken:\n%s", out)
	}
}

// An adoption moves what the old session had queued then, like what it owned
// then; a session that keeps registering after being adopted keeps its own.
func TestAdoptMovesOnlyItemsQueuedBeforeIt(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.as("claude:a")
	before := r.id("before", "--wait", "x:y", "--unowned")
	r.as("claude:b")
	r.ok("adopt", "claude:a")
	r.as("claude:a")
	after := r.id("after", "--wait", "x:y", "--unowned")
	out := r.ok("mine")
	if strings.Contains(out, before) || !strings.Contains(out, after) {
		t.Fatalf("a's mine should list only the item queued after the adoption:\n%s", out)
	}
	r.ok("unwait", after, "x:y")
	if code, _, stderr := r.run("unwait", before, "x:y"); code != exitRejected || !strings.Contains(stderr, "queued by") {
		t.Fatalf("a dropped a wait on an item b adopted: exit %d, %s", code, stderr)
	}
}

// Until someone takes it, an unowned item's context is its queuer's: views
// name them as its holder, and mine shows its answers and who can land its
// waits, as for an owned item.
func TestQueuedItemIsHeldByItsQueuer(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.as("claude:operator")
	r.id("Deploy", "--wait", "user:alex:env=which env?", "--unowned")
	if out := r.ok("who", "user:alex:env"); !strings.Contains(out, "held by operator") {
		t.Fatalf("who should name the queuer as holder:\n%s", out)
	}
	if out := r.ok("mine"); !strings.Contains(out, "user:alex:env  can be made true by") {
		t.Fatalf("mine should say who can land a queued item's wait:\n%s", out)
	}
}
