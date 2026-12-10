package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

var ansi = regexp.MustCompile("\x1b\\[[0-9;]*m")

// withColour turns painting on or off for a test. main decides it for a real
// run; a test says what it wants.
func withColour(t *testing.T, on bool) {
	t.Helper()
	prev := painting
	painting = on
	t.Cleanup(func() { painting = prev })
}

// textViews is every command that prints text about the scripted store.
func textViews(ids []string) [][]string {
	return [][]string{
		{"ls"}, {"ls", "--all"}, {"mine"}, {"waiting"}, {"orphans"}, {"next", "--peek"},
		{"show", ids[0]}, {"show", ids[1]}, {"show", ids[2]},
		{"who", "user:alex:approve-push"}, {"who", "pr:acme/api#212:fixes-pushed"},
		{"who", "time:2026-03-02T00:00:00Z"}, {"who", "nobody:mentioned-this"},
	}
}

// Colour adds escape sequences and nothing else. Stripped of them, a painted
// view is byte-identical to the plain one, so alignment and wording cannot
// drift between what a person sees and what an agent parses. And none of it
// reaches stderr, which may be going somewhere stdout is not.
func TestColourOnlyAddsEscapes(t *testing.T) {
	_, r, ids := script(t)
	frozen := t0.Add(10 * time.Minute)
	r.now = func() time.Time { return frozen }
	var painted int
	for _, actor := range []string{"user:alex", "claude:s1"} {
		r.as(actor)
		for _, args := range textViews(ids) {
			withColour(t, false)
			_, plain, plainErr := r.run(args...)
			withColour(t, true)
			_, colour, colourErr := r.run(args...)
			if ansi.MatchString(plain) {
				t.Errorf("wv %v: plain output contains escapes", args)
			}
			if got := ansi.ReplaceAllString(colour, ""); got != plain {
				t.Errorf("wv %v: painted output differs from plain beyond escapes\npainted: %q\nplain:   %q", args, got, plain)
			}
			if colourErr != plainErr || ansi.MatchString(colourErr) {
				t.Errorf("wv %v as %s: stderr changed with colour: %q", args, actor, colourErr)
			}
			if colour != plain {
				painted++
			}
			// Every sequence opened is closed, or the colour leaks into the prompt.
			if opens, resets := len(ansi.FindAllString(colour, -1)), strings.Count(colour, "\x1b[0m"); opens != 2*resets {
				t.Errorf("wv %v: %d escapes, %d resets", args, opens, resets)
			}
		}
	}
	if painted < 20 {
		t.Errorf("only %d of the views were painted at all", painted)
	}
}

// `wv next`, run by an agent already doing something, says so on stderr with
// a line the shared renderer builds. It must arrive plain.
func TestStderrIsNeverPainted(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.id("in hand", "--take")
	r.id("up next")
	withColour(t, true)
	_, stdout, stderr := r.run("next", "--peek")
	if !strings.Contains(stderr, "already doing") {
		t.Fatalf("expected the already-doing note on stderr, got %q", stderr)
	}
	if ansi.MatchString(stderr) {
		t.Errorf("stderr was painted: %q", stderr)
	}
	if !ansi.MatchString(stdout) {
		t.Errorf("stdout was not painted: %q", stdout)
	}
}

// A run never decides colour for itself: only main does, for the real stdout.
// So a developer with WEAVE_COLOR=always exported still gets plain buffers
// and clean goldens.
func TestRunDoesNotReadTheColourSetting(t *testing.T) {
	_, r, _ := script(t)
	t.Setenv("WEAVE_COLOR", "always")
	if out := r.ok("ls"); ansi.MatchString(out) {
		t.Errorf("a run painted because of the environment: %q", out)
	}
}

// JSON is for programs. It is never painted, even with colour on.
func TestJSONIsNeverPainted(t *testing.T) {
	_, r, ids := script(t)
	withColour(t, true)
	for _, args := range [][]string{
		{"ls", "--json"}, {"mine", "--json"}, {"waiting", "--on", "alex", "--json"}, {"orphans", "--json"},
		{"show", ids[0], "--json"}, {"who", "user:alex:approve-push", "--json"}, {"board", "--json"}, {"env", "--json"},
	} {
		if out := r.ok(args...); ansi.MatchString(out) {
			t.Errorf("wv %v printed escapes in JSON", args)
		}
	}
}

func TestWantColour(t *testing.T) {
	// A pipe is not a terminal. /dev/null is a character device, which is the
	// property the check reads, so it stands in for one.
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	defer pw.Close()
	tty, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer tty.Close()

	for _, c := range []struct {
		name            string
		weave, no, term string
		terminal        bool
		want            bool
	}{
		{"a terminal", "", "", "xterm-256color", true, true},
		{"a pipe", "", "", "xterm-256color", false, false},
		{"NO_COLOR at a terminal", "", "1", "xterm-256color", true, false},
		{"a dumb terminal", "", "", "dumb", true, false},
		{"forced through a pipe", "always", "", "xterm-256color", false, true},
		{"forced past NO_COLOR", "always", "1", "xterm-256color", true, true},
		{"refused at a terminal", "never", "", "xterm-256color", true, false},
		{"an unknown value is ignored", "sometimes", "", "xterm-256color", false, false},
	} {
		t.Setenv("WEAVE_COLOR", c.weave)
		t.Setenv("NO_COLOR", c.no)
		t.Setenv("TERM", c.term)
		out := pw
		if c.terminal {
			out = tty
		}
		if got := wantColour(out); got != c.want {
			t.Errorf("%s: colour %v, want %v", c.name, got, c.want)
		}
	}
	// Anything that is not a file at all, which is every test's buffer.
	t.Setenv("WEAVE_COLOR", "")
	t.Setenv("NO_COLOR", "")
	if wantColour(&strings.Builder{}) {
		t.Error("a buffer was taken for a terminal")
	}
}
