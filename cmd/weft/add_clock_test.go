package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// addAt runs `weft add` with the clock pinned to at, so two calls can share
// one reading the way two writers on a coarse or stepped-back clock can.
func addAt(t *testing.T, at time.Time, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	e := &env{stdout: &stdout, stderr: &stderr, now: func() time.Time { return at }}
	code := cmdAdd(e, args)
	return code, stdout.String(), stderr.String()
}

var oneTick = time.Date(2026, 12, 9, 12, 0, 0, 123456789, time.UTC)

// weft#21: identical adds in one clock reading made byte-identical node.add
// records, and the fold dropped the second as a crash-retry: exit 0, an id
// printed, and one node.
func TestAddTwiceInOneClockTick(t *testing.T) {
	dir := scratch(t)
	var ids []string
	for _, args := range [][]string{
		{"same title"},
		{"same title"},
		{"same title", "--ref", "gh:acme/api#1"},
		{"same title", "--ref", "gh:acme/api#1"},
	} {
		code, stdout, stderr := addAt(t, oneTick, args...)
		if code != exitOK {
			t.Fatalf("add %v: exit %d, %s", args, code, stderr)
		}
		ids = append(ids, strings.Fields(stdout)[0])
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			t.Fatalf("two adds in one tick share an id: %v", ids)
		}
		seen[id] = true
	}
	if got := strings.Count(logText(t, dir), `"ev":"node.add"`); got != 4 {
		t.Errorf("log holds %d node.add records, want 4", got)
	}
	_, ls, _ := session(t, "ls")
	if got := strings.Count(ls, "same title"); got != 4 {
		t.Errorf("ls shows %d nodes, want 4:\n%s", got, ls)
	}
	// Each node's ref.add was stamped after the nudge, so it names its own
	// node rather than colliding with the other's.
	for _, id := range ids[2:] {
		_, shown, _ := session(t, "show", id)
		if !strings.Contains(shown, "gh:acme/api#1") {
			t.Errorf("show %s lost its ref:\n%s", id, shown)
		}
	}
}

// The collision check must not reintroduce a fold into plain add: on a
// corrupt log the write still lands, distinct, with exit 0.
func TestAddInOneClockTickOnACorruptLog(t *testing.T) {
	dir := scratch(t)
	if code, _, stderr := addAt(t, oneTick, "same title"); code != exitOK {
		t.Fatalf("first add: exit %d, %s", code, stderr)
	}
	corruptLog(t, dir)
	if code, _, stderr := addAt(t, oneTick, "same title"); code != exitOK {
		t.Fatalf("add on a corrupt log: exit %d, want %d: %s", code, exitOK, stderr)
	}
	repairLog(t, dir)
	_, ls, _ := session(t, "ls")
	if got := strings.Count(ls, "same title"); got != 2 {
		t.Errorf("ls shows %d nodes, want 2:\n%s", got, ls)
	}
}
