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

func (r *runner) board(args ...string) boardJSON {
	r.t.Helper()
	return decode[boardJSON](r.t, r.ok(append([]string{"board", "--json"}, args...)...))
}

func facts(cols []boardColumn) []string {
	var out []string
	for _, c := range cols {
		out = append(out, c.Fact)
	}
	return out
}

func titles(items []itemJSON) string {
	var out []string
	for _, it := range items {
		out = append(out, it.Title)
	}
	return strings.Join(out, ",")
}

// D13's ordering rules live in the data, so the page only draws: columns in
// first-seen order, lanes busiest first with ties in first-seen order, and a
// lane's waits in column order whatever order the item listed them in.
func TestBoardOrdering(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.id("solo", "--wait", "f:one")
	r.id("pair-a", "--wait", "f:two", "--wait", "f:one")
	r.id("crowd-a", "--wait", "f:three")
	r.id("pair-b", "--wait", "f:one", "--wait", "f:two")
	r.id("crowd-b", "--wait", "f:three")
	r.id("crowd-c", "--wait", "f:three")
	r.id("late-solo", "--wait", "f:two")

	b := r.board()
	if got := strings.Join(facts(b.Columns), " "); got != "f:one f:two f:three" {
		t.Errorf("columns %q, want first-seen order", got)
	}
	var lanes []string
	for _, l := range b.Lanes {
		lanes = append(lanes, l.Key+"="+titles(l.Items))
		if l.Key != strings.Join(l.Waits, " ") {
			t.Errorf("lane key %q is not its waits joined: %v", l.Key, l.Waits)
		}
	}
	want := []string{
		"f:three=crowd-a,crowd-b,crowd-c", // busiest
		"f:one f:two=pair-a,pair-b",       // one lane for one wait set, waits in column order
		"f:one=solo",                      // ties: first seen first
		"f:two=late-solo",
	}
	if strings.Join(lanes, "|") != strings.Join(want, "|") {
		t.Errorf("lanes\n got %v\nwant %v", lanes, want)
	}
	for _, c := range b.Columns {
		if c.Fact == "f:one" && (c.Waiters != 3 || c.Releases != 1) {
			t.Errorf("f:one: %d waiters, %d releases; want 3, 1", c.Waiters, c.Releases)
		}
		if !c.Orphan {
			t.Errorf("%s has no producer and is not marked an orphan", c.Fact)
		}
	}
}

// An assertion lifts its whole column, and a car whose first barrier lifted
// moves to the lane of what it still waits on.
func TestBoardAssertionLiftsAColumn(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.id("one wait", "--wait", "f:one")
	r.id("two waits", "--wait", "f:one", "--wait", "f:two")
	r.as("user:alex")
	r.ok("assert", "f:one")

	b := r.board()
	if got := strings.Join(facts(b.Columns), " "); got != "f:two" {
		t.Errorf("columns after the assertion: %q", got)
	}
	if len(b.Lanes) != 1 || b.Lanes[0].Key != "f:two" || titles(b.Lanes[0].Items) != "two waits" {
		t.Errorf("lanes after the assertion: %+v", b.Lanes)
	}
	// Progress is on the item: the met wait is still listed, with how it was met.
	waits := b.Lanes[0].Items[0].Waits
	if len(waits) != 2 || !waits[0].Met || waits[0].Settled == nil || waits[0].Settled.By != "user:alex" || waits[1].Met {
		t.Errorf("item waits: %+v", waits)
	}
	// The other item left waiting altogether; claude:s1 was live, so it is in
	// that agent's bay.
	if len(b.Doing) != 1 || b.Doing[0].Agent != "claude:s1" || titles(b.Doing[0].Items) != "one wait" || !b.Doing[0].Items[0].Lease.Woken {
		t.Errorf("doing: %+v", b.Doing)
	}
	if len(b.Settled) != 1 || b.Settled[0].Fact != "f:one" || b.Settled[0].By != "user:alex" {
		t.Errorf("settled: %+v", b.Settled)
	}
}

// Every settled[].by names an agents[] entry, whatever settled the fact: a
// person, a relay, an item's completion, the adapter, or the clock.
func TestBoardSettledByIsAlwaysAnAgent(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	maker := r.id("build", "--make", "thing:built", "--take")
	r.id("everything", "--wait", "user:alex:go", "--wait", "user:blake:ok", "--wait", "thing:built",
		"--wait", "pr:acme/api#212:merged", "--wait", "time:2026-03-01T12:30:00Z", "--wait", "user:casey:later")
	withGH(t, map[string]string{"api repos/acme/api/issues/212": prMerged})
	r.ok("assert", "user:alex:go", "--for-user")
	r.ok("done", maker)
	r.as("user:blake")
	r.ok("assert", "user:blake:ok")
	r.at(time.Hour)

	b := r.board()
	ids := map[string]boardAgent{}
	for _, a := range b.Agents {
		ids[a.ID] = a
	}
	by := map[string]boardSettled{}
	for _, s := range b.Settled {
		by[s.Fact] = s
		if _, ok := ids[s.By]; !ok {
			t.Errorf("settled %s is by %q, which is not in agents", s.Fact, s.By)
		}
	}
	// The relay marker, on the board as everywhere else.
	if s := by["user:alex:go"]; s.By != "claude:s1" || s.ForUser != "alex" || s.Source != "inferred" {
		t.Errorf("relayed fact: %+v", s)
	}
	if s := by["user:blake:ok"]; s.By != "user:blake" || s.ForUser != "" {
		t.Errorf("the user's own fact: %+v", s)
	}
	if s := by["thing:built"]; s.Item == "" || s.By != "claude:s1" {
		t.Errorf("made fact: %+v", s)
	}
	if s := by["pr:acme/api#212:merged"]; s.By != "adapter:gh" || s.SeenBy == "" {
		t.Errorf("observed fact: %+v", s)
	}
	if s := by["time:2026-03-01T12:30:00Z"]; s.By != "clock" {
		t.Errorf("clock fact: %+v", s)
	}
	for id, kind := range map[string]string{
		"claude:s1": "agent", "user:blake": "user", "adapter:gh": "adapter", "clock": "clock",
		"user:alex":  "user", // a fact was relayed for them
		"user:casey": "user", // they own an unmet, waited-on fact
	} {
		if a, ok := ids[id]; !ok || a.Kind != kind {
			t.Errorf("agents: %s should be present as %s, got %+v", id, kind, a)
		}
	}
	if a := ids["adapter:gh"]; a.Live != nil || a.LastSeen != "" {
		t.Errorf("the adapter is not an actor: %+v", a)
	}
	if a := ids["user:blake"]; a.Live == nil || a.LastSeen == "" {
		t.Errorf("a person who wrote has liveness: %+v", a)
	}
	// Newest first.
	for i := 1; i < len(b.Settled); i++ {
		if b.Settled[i-1].At < b.Settled[i].At {
			t.Errorf("settled is not newest first: %s before %s", b.Settled[i-1].At, b.Settled[i].At)
		}
	}
	// The met waits on the item carry the same provenance, so the page never
	// has to join.
	for _, w := range b.Lanes[0].Items[0].Waits {
		if w.Met && (w.Settled == nil || w.Settled.By != by[w.Fact].By || w.Settled.ForUser != by[w.Fact].ForUser) {
			t.Errorf("wait %s: settled %+v does not match %+v", w.Fact, w.Settled, by[w.Fact])
		}
	}
}

// A dead fact stays a column while something waits on it, with the reason.
func TestBoardDeadColumn(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.id("on an old commit", "--wait", "gh:acme/api#212@a1a1:ci-green")
	withGH(t, map[string]string{"pr view 212 --repo acme/api": prGreen})
	b := r.board()
	if len(b.Columns) != 1 {
		t.Fatalf("columns: %+v", b.Columns)
	}
	c := b.Columns[0]
	if !c.Dead || !c.Orphan || !strings.HasPrefix(c.Detail, "superseded") {
		t.Errorf("dead column: %+v", c)
	}
	if len(c.Producers) != 1 || c.Producers[0].Who != "adapter:gh" {
		t.Errorf("producers: %+v", c.Producers)
	}
}

// Times the page compares are fixed-width, so comparing them as strings is
// comparing them as times, whole seconds included.
func TestBoardTimesSortAsStrings(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.id("a", "--wait", "time:2026-03-01T12:00:30Z", "--wait", "f:one")
	r.now = func() time.Time { return t0.Add(30*time.Second + 400*time.Millisecond) }
	r.as("user:alex")
	r.ok("assert", "f:one")
	r.now = func() time.Time { return t0.Add(time.Minute) }
	b := r.board()
	if len(b.Settled) != 2 || b.Settled[0].Fact != "f:one" || b.Settled[1].By != "clock" {
		t.Fatalf("settled, newest first: %+v", b.Settled)
	}
	for _, at := range []string{b.At, b.Since, b.Settled[0].At, b.Settled[1].At} {
		if len(at) != len("2026-03-01T12:00:30.000000000Z") {
			t.Errorf("%q is not fixed-width", at)
		}
	}
}

// An agent holding a live lease is live, however long ago it last wrote.
func TestBoardLeaseHolderIsLive(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	id := r.id("long job")
	r.ok("take", id, "--ttl", "4h")
	r.as("user:alex")
	r.at(2 * time.Hour)
	b := r.board()
	if len(b.Doing) != 1 || len(b.Agents) != 1 {
		t.Fatalf("doing %+v, agents %+v", b.Doing, b.Agents)
	}
	if a := b.Agents[0]; a.ID != "claude:s1" || a.Live == nil || !*a.Live || a.Doing != 1 {
		t.Errorf("the holder of a live lease is shown as not live: %+v", a)
	}
}

// The window bounds done and settled; everything open is always there.
func TestBoardSinceWindow(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	old := r.id("finished long ago", "--make", "old:fact")
	r.ok("done", old)
	r.id("still open")
	r.at(30 * time.Hour)
	recent := r.id("finished just now")
	r.ok("done", recent)
	r.ok("cancel", r.id("dropped just now"))

	b := r.board()
	if got := titles(b.Done); got != "dropped just now,finished just now" {
		t.Errorf("done in the last 24h, newest first: %q", got)
	}
	if len(b.Settled) != 0 {
		t.Errorf("a fact settled 30h ago is in a 24h window: %+v", b.Settled)
	}
	if titles(b.Ready) != "still open" {
		t.Errorf("ready: %q", titles(b.Ready))
	}
	b = r.board("--since", "48h")
	if len(b.Done) != 3 || len(b.Settled) != 1 {
		t.Errorf("--since 48h: %d done, %d settled", len(b.Done), len(b.Settled))
	}
	if code, _, _ := r.run("board", "--since", "0s"); code != exitUsage {
		t.Errorf("--since 0s: exit %d", code)
	}
}

// The snapshot is a function of the log and the instant: the reader's TTL does
// not enter it, a second read at the same instant is byte-identical, and a
// person reading it writes nothing.
func TestBoardIsDeterministicAndReadOnly(t *testing.T) {
	dir, r, _ := script(t)
	r.as("user:alex")
	frozen := t0.Add(10 * time.Minute)
	r.now = func() time.Time { return frozen }
	before := logBytes(t, dir)

	first := r.ok("board", "--json")
	t.Setenv("WEAVE_TTL", "7h")
	if second := r.ok("board", "--json"); second != first {
		t.Error("the snapshot changed with the reader's TTL")
	}
	if !bytes.Equal(before, logBytes(t, dir)) {
		t.Error("reading the board wrote to the log")
	}
	b := decode[boardJSON](t, first)
	if b.Version != boardVersion || b.At != "2026-03-01T12:10:00.000000000Z" {
		t.Errorf("version %d, at %s", b.Version, b.At)
	}
	golden(t, "board.json.golden", first)
}

// `wv board` writes one page with the snapshot at the marker, and nothing in
// the snapshot can break out of the script element it lands in.
func TestBoardPage(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	hostile := `</script><script>alert(1)</script>`
	r.id(hostile, "--wait", "user:alex:go=<img src=x onerror=alert(2)>")

	out := strings.TrimSpace(r.ok("board"))
	if want := filepath.Join(dir, "cache", "weave", "board.html"); out != want {
		t.Errorf("default path %q, want %q", out, want)
	}
	page, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(page, []byte(boardMarker)) {
		t.Error("the marker was not replaced")
	}
	if bytes.Contains(page, []byte(hostile)) || bytes.Contains(page, []byte("<img src=x")) {
		t.Error("a title or ask reached the page unescaped")
	}
	if n := bytes.Count(page, []byte("</script>")); n != 1 {
		t.Errorf("the page has %d closing script tags, want 1", n)
	}
	// The embedded snapshot is the same document --json prints.
	const open = "const DATA = "
	i := bytes.Index(page, []byte(open))
	j := bytes.Index(page[i:], []byte(";\n"))
	if i < 0 || j < 0 {
		t.Fatal("no embedded snapshot found")
	}
	var b boardJSON
	if err := json.Unmarshal(page[i+len(open):i+j], &b); err != nil {
		t.Fatalf("the embedded snapshot does not parse: %v", err)
	}
	if len(b.Lanes) != 1 || b.Lanes[0].Items[0].Title != hostile {
		t.Errorf("the embedded snapshot lost the item: %+v", b.Lanes)
	}

	custom := filepath.Join(dir, "elsewhere", "b.html")
	if got := strings.TrimSpace(r.ok("board", "-o", custom)); got != custom {
		t.Errorf("-o path: %q", got)
	}
	if _, err := os.Stat(custom); err != nil {
		t.Error(err)
	}
	if stdout := r.ok("board", "-o", "-"); !strings.HasPrefix(stdout, "<!DOCTYPE html>") {
		t.Errorf("-o - did not print the page")
	}
}

// Each template carries the marker exactly once; a second copy would leave
// one unreplaced and the page would silently show no data. Each page loads
// nothing and can send nothing.
func TestBoardTemplates(t *testing.T) {
	for name, tmpl := range map[string]string{"board.html": boardTemplate, "lanes.html": lanesTemplate} {
		if n := strings.Count(tmpl, boardMarker); n != 1 {
			t.Errorf("%s has %d markers, want 1", name, n)
		}
		// The inline favicon's SVG namespace is a name, not an address: nothing loads it.
		scan := strings.ReplaceAll(tmpl, "xmlns='http://www.w3.org/2000/svg'", "")
		for _, banned := range []string{"http://", "https://", "fetch(", "XMLHttpRequest", "WebSocket", "<form", "src=", "innerHTML", "insertAdjacentHTML", "document.write"} {
			if strings.Contains(scan, banned) {
				t.Errorf("%s contains %q; the page must be self-contained, read-only, and put snapshot text in as text", name, banned)
			}
		}
	}
}

// `wv board --lanes` writes the lanes page beside the plain page, with the
// same snapshot inside, and leaves the plain page alone.
func TestBoardLanesPage(t *testing.T) {
	dir := scratch(t)
	r := newRunner(t)
	hostile := `</script><script>alert(1)</script>`
	r.id(hostile)

	plain := strings.TrimSpace(r.ok("board"))
	out := strings.TrimSpace(r.ok("board", "--lanes"))
	if want := filepath.Join(dir, "cache", "weave", "lanes.html"); out != want {
		t.Errorf("default path %q, want %q", out, want)
	}
	page, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(page, []byte("<title>weave lanes</title>")) {
		t.Error("--lanes did not write the lanes page")
	}
	if bytes.Contains(page, []byte(boardMarker)) || bytes.Contains(page, []byte(hostile)) {
		t.Error("the marker was not replaced, or a title reached the page unescaped")
	}
	if n := bytes.Count(page, []byte("</script>")); n != 1 {
		t.Errorf("the page has %d closing script tags, want 1", n)
	}
	if p, _ := os.ReadFile(plain); !bytes.Contains(p, []byte("<title>weave board</title>")) {
		t.Error("the plain page was overwritten")
	}
	if code, _, _ := r.run("board", "--json", "--lanes"); code != exitUsage {
		t.Errorf("--json with --lanes exited %d, want %d", code, exitUsage)
	}
}
