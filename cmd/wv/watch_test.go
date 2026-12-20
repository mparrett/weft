package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// look folds the store at now and diffs it with the last look.
func look(t *testing.T, prev map[string]itemJSON, now time.Time) []watchEventJSON {
	t.Helper()
	e := &env{stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}, now: func() time.Time { return now }}
	items, _, err := watchItems(e, "", now)
	if err != nil {
		t.Fatal(err)
	}
	return watchDiff(prev, items, stamp(now))
}

func one(t *testing.T, evs []watchEventJSON, title string) watchEventJSON {
	t.Helper()
	if len(evs) != 1 || evs[0].Item.Title != title {
		t.Fatalf("want one change, to %q; got %+v", title, evs)
	}
	return evs[0]
}

func TestWatchReportsWhatMoved(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	due := t0.Add(time.Hour).UTC().Format(time.RFC3339)
	r.ok("register", "ship it", "--wait", "user:alex:ok=OK to ship?")
	r.ok("register", "later", "--wait", "time:"+due)
	r.ok("register", "risky", "--wait", "user:alex:risky")

	prev := map[string]itemJSON{}
	now := t0.Add(time.Minute)
	if evs := look(t, prev, now); len(evs) != 3 || evs[0].Changes[0] != "new" || evs[0].From != "" {
		t.Fatalf("the first look should see three new items: %+v", evs)
	}
	if evs := look(t, prev, now); len(evs) != 0 {
		t.Fatalf("nothing moved, but the watch said %+v", evs)
	}

	// Answered as alex, the fact's owner; the items stay claude:s1's.
	t.Setenv("WEAVE_ACTOR", "user:alex")
	r.ok("answer", "user:alex:ok", "yes, go")
	ev := one(t, look(t, prev, now), "ship it")
	if ev.From != "waiting" || ev.To != "doing" || strings.Join(ev.Met, " ") != "user:alex:ok" {
		t.Errorf("an answer should wake the item to its live owner, with the fact met: %+v", ev)
	}

	r.ok("answer", "user:alex:risky", "--no", "not now")
	ev = one(t, look(t, prev, now), "risky")
	if strings.Join(ev.Declined, " ") != "user:alex:risky" || len(ev.Met) != 0 {
		t.Errorf("a decline should be reported as declined, never met: %+v", ev)
	}

	// A renewal rewrites the lease's expiry; that is not news.
	t.Setenv("WEAVE_ACTOR", "claude:s1")
	r.ok("ls")
	if evs := look(t, prev, now); len(evs) != 0 {
		t.Errorf("a lease renewal was reported: %+v", evs)
	}

	// The clock moves things with nothing written to the log: a time: fact
	// comes due, and the two woken items' leases run out, back to ready.
	byTitle := map[string]watchEventJSON{}
	for _, ev := range look(t, prev, t0.Add(2*time.Hour)) {
		byTitle[ev.Item.Title] = ev
	}
	if ev := byTitle["later"]; strings.Join(ev.Met, " ") != "time:"+due {
		t.Errorf("a time: fact coming due should be reported met: %+v", ev)
	}
	for _, title := range []string{"ship it", "risky"} {
		if ev := byTitle[title]; ev.From != "doing" || ev.To != "ready" {
			t.Errorf("%s: an expired lease should be reported doing → ready: %+v", title, ev)
		}
	}
	if len(byTitle) != 3 {
		t.Errorf("want three changes two hours on, got %d", len(byTitle))
	}
}

func TestWatchStopsOnCountAndTimeout(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	// Nothing changes: --timeout ends it, empty and successful.
	if code, out, stderr := r.run("watch", "--every", "10ms", "--timeout", "60ms"); code != exitOK || out != "" {
		t.Fatalf("an idle watch: exit %d, %q, %s", code, out, stderr)
	}
	r.ok("register", "one", "--wait", "user:alex:a")
	r.ok("register", "two", "--wait", "user:alex:b")
	code, out, stderr := r.run("watch", "--json", "--initial", "--count", "1", "--every", "10ms", "--timeout", "5s")
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 1 {
		t.Fatalf("--count 1 printed %d lines:\n%s", len(lines), out)
	}
	var ev watchEventJSON
	if err := json.Unmarshal([]byte(lines[0]), &ev); err != nil || ev.Item.Title != "one" || ev.Changes[0] != "new" {
		t.Errorf("--initial should print the open items as new, in log order: %s (%v)", lines[0], err)
	}
}

func TestWatchRejectsBadFlags(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	for _, args := range [][]string{{"--every", "0s"}, {"--count", "-1"}, {"extra"}} {
		if code, _, _ := r.run(append([]string{"watch"}, args...)...); code != exitUsage {
			t.Errorf("watch %v: exit %d, want usage", args, code)
		}
	}
}

// One watch at a time, as a coordinator runs it: a change that lands between
// two of them is reported by the second, given the first's last at.
func TestWatchSinceMissesNothingBetweenWatches(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.ok("register", "ship it", "--wait", "user:alex:ok")
	r.ok("register", "other", "--wait", "user:alex:b")
	out := r.ok("watch", "--json", "--initial", "--count", "1", "--every", "10ms")
	var last watchEventJSON
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &last); err != nil {
		t.Fatal(err)
	}
	// Lands while no watch is running.
	t.Setenv("WEAVE_ACTOR", "user:alex")
	r.ok("answer", "user:alex:ok")
	t.Setenv("WEAVE_ACTOR", "claude:s1")

	// Without --since the change is the new baseline, and nothing is said.
	if code, out, _ := r.run("watch", "--json", "--count", "1", "--every", "10ms", "--timeout", "100ms"); code != exitOK || out != "" {
		t.Fatalf("a watch with no --since should start from now: %q", out)
	}
	out = r.ok("watch", "--json", "--since", last.At, "--count", "1", "--every", "10ms", "--timeout", "5s")
	var ev watchEventJSON
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &ev); err != nil {
		t.Fatalf("%v: %q", err, out)
	}
	if ev.Item.Title != "ship it" || ev.To != "doing" {
		t.Errorf("--since should report the answer that landed between watches: %+v", ev)
	}
	if code, _, _ := r.run("watch", "--since", "yesterday"); code != exitUsage {
		t.Errorf("a bad --since should be a usage error, got %d", code)
	}
	if code, _, _ := r.run("watch", "--since", last.At, "--initial"); code != exitUsage {
		t.Errorf("--since with --initial should be a usage error, got %d", code)
	}
}
