package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestActorName(t *testing.T) {
	for in, want := range map[string]string{
		"claude:3a9e35ae-1111-2222-3333-444455556666": "3a9e35ae · claude",
		"codex:0f1e2d3c4b5a":                          "0f1e2d3c · codex",
		"aider:s1":                                    "s1 · aider",
		"user:alex":                                   "user:alex",
		"adapter:gh":                                  "adapter:gh",
		"clock":                                       "clock",
		"solo":                                        "solo",
	} {
		if got := actorName(in); got != want {
			t.Errorf("actorName(%q) = %q, want %q", in, got, want)
		}
	}
}

// A harness weave has no row for takes part through WEAVE_ACTOR, and every
// agent-typed argument resolves against the log whatever the prefix.
func TestAnyHarnessIsAnAgent(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.as("codex:0f1e2d3c4b5a")
	held := r.id("long job", "--take")
	r.as("aider:0f1e9999")
	r.id("aider's own")

	// Short ids in text output, full actors in JSON.
	if out := r.ok("ls"); !strings.Contains(out, "@ 0f1e2d3c · codex until") {
		t.Errorf("ls does not shorten a codex actor:\n%s", out)
	}
	if it := r.item(held); it.Lease == nil || it.Lease.Holder != "codex:0f1e2d3c4b5a" {
		t.Errorf("JSON lost the full actor: %+v", it.Lease)
	}

	// "0f1e" is both agents: ambiguous. Unknown: not found. Neither writes.
	if code, _, _ := r.run("adopt", "0f1e"); code != exitAmbiguous {
		t.Errorf("ambiguous adopt: exit %d, want %d", code, exitAmbiguous)
	}
	if code, _, _ := r.run("adopt", "deadbeef"); code != exitNotFound {
		t.Errorf("unknown adopt: exit %d, want %d", code, exitNotFound)
	}
	// "c" is a prefix of the harness, not of any id: an id prefix never
	// matches on the harness name.
	if code, _, _ := r.run("adopt", "c"); code != exitNotFound {
		t.Errorf("adopt matched a harness name as an id: exit %d", code)
	}
	// The short form output prints is what adopt takes back.
	r.as("claude:next")
	if out := r.ok("adopt", "0f1e2d3c"); !strings.Contains(out, "long job") {
		t.Errorf("adopt by short id adopted nothing:\n%s", out)
	}
	if it := r.item(held); it.Owner != "claude:next" {
		t.Errorf("owner after adopt: %s", it.Owner)
	}
	// A full actor is never a prefix: aider:0f1e9 is a session of its own
	// that has not written yet, not aider:0f1e9999.
	other := r.id("for aider", "--for", "aider:0f1e9")
	if it := r.item(other); it.Owner != "aider:0f1e9" {
		t.Errorf("--for a full actor matched as a prefix: owner %s", it.Owner)
	}
}

// The short name the views print always resolves back, even when it is the
// whole of an id that prefixes another.
func TestWholeIDBeatsLongerOne(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.as("codex:s10")
	r.id("s10's")
	r.as("codex:s1")
	mine := r.id("s1's")
	if out := r.ok("show", mine); !strings.Contains(out, "s1 · codex") {
		t.Fatalf("show does not print the short name:\n%s", out)
	}
	r.as("claude:new")
	if out := r.ok("adopt", "s1"); !strings.Contains(out, "s1's") || strings.Contains(out, "s10's") {
		t.Errorf("adopt s1 took the wrong session:\n%s", out)
	}
	// The same whole id under two harnesses is a real ambiguity.
	r.as("aider:s10")
	r.id("aider's")
	r.as("claude:new")
	if code, _, _ := r.run("adopt", "s10"); code != exitAmbiguous {
		t.Errorf("s10 under two harnesses: exit %d, want %d", code, exitAmbiguous)
	}
}

func TestRegisterForResolves(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.as("codex:abc123")
	r.id("codex's own")
	r.as("claude:s1")
	if it := r.item(r.id("by short id", "--for", "abc")); it.Owner != "codex:abc123" {
		t.Errorf("--for abc: owner %s", it.Owner)
	}
	// A full actor nobody has seen yet is taken as given: anyone may register
	// for an agent before its first command.
	if it := r.item(r.id("for a newcomer", "--for", "gemini:new1")); it.Owner != "gemini:new1" {
		t.Errorf("--for a new full actor: owner %s", it.Owner)
	}
	if it := r.item(r.id("for a person", "--for", "user:bea")); it.Owner != "user:bea" {
		t.Errorf("--for a person: owner %s", it.Owner)
	}
	// A bare id has to resolve: it cannot say which harness it is.
	if code, _, _ := r.run("register", "for nobody", "--for", "zzz"); code != exitNotFound {
		t.Errorf("--for an unknown bare id: exit %d, want %d", code, exitNotFound)
	}
	// So does a colon-less actor (actor=solo) that has not written yet: it
	// reads exactly like a mistyped short id.
	if code, _, _ := r.run("register", "for solo", "--for", "solo"); code != exitNotFound {
		t.Errorf("--for an unseen colon-less actor: exit %d, want %d", code, exitNotFound)
	}
	r.as("solo")
	r.id("solo's own")
	r.as("claude:s1")
	if it := r.item(r.id("for solo", "--for", "solo")); it.Owner != "solo" {
		t.Errorf("--for a known colon-less actor: owner %s", it.Owner)
	}
}

func TestHarnessTableDetects(t *testing.T) {
	scratch(t)
	t.Setenv("WEAVE_ACTOR", "")
	for _, h := range harnesses {
		t.Setenv(h.env, "")
	}
	for _, h := range harnesses {
		t.Setenv(h.env, "sess-1")
		if got, src := resolveActor(t.TempDir()); got != h.prefix+":sess-1" || src != h.env {
			t.Errorf("%s: actor %q from %q", h.env, got, src)
		}
		t.Setenv(h.env, "")
	}
}

// No code path may treat one harness specially (docs/WEAVE.md D7): the
// harness table is the one place a harness is named.
func TestNoCodeNamesAHarness(t *testing.T) {
	files, err := filepath.Glob("*")
	if err != nil {
		t.Fatal(err)
	}
	named := regexp.MustCompile(`(?i)"claude|claude:|CLAUDE_CODE`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "actors.go" || f == "agent.md" ||
			!(strings.HasSuffix(f, ".go") || strings.HasSuffix(f, ".html") || strings.HasSuffix(f, ".js")) {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if named.MatchString(line) && !strings.HasPrefix(strings.TrimSpace(line), "//") {
				t.Errorf("%s:%d names a harness: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}
