package main

import (
	"html"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The weave getting-started page is the first thing a person runs, so an
// example that no longer works is the worst first impression and exactly the
// rot nothing else catches. This is cmd/weft's gettingstarted_test.go for wv:
// every `$ … wv …` line in the page runs in order against a scratch store,
// with the page's ids replaced by the ones this run produced.
func TestWeaveGettingStartedCommandsAllRun(t *testing.T) {
	page, err := os.ReadFile("../../docs/weave-getting-started.html")
	if err != nil {
		t.Fatal(err)
	}
	scratch(t)
	t.Setenv("WEAVE_NS", "acme/app")
	t.Setenv("WEAVE_HANDLE", "you")
	r := newRunner(t)

	// The page registers these, by title, and later names them by id.
	pageIDs := map[string]string{
		"db62f16": "Pricing page", "625d69a": "Pricing FAQ", "920789d": "Merge #212",
		"94e4912": "Update auth docs", "21372cf": "Merge schema v2",
	}
	ids := map[string]string{} // page id -> this run's id

	line := regexp.MustCompile(`<span class="cmd">\$ ((?:[A-Z_]+=\S+ )*)wv ([^<]+)</span>`)
	ran := 0
	for _, m := range line.FindAllStringSubmatch(string(page), -1) {
		raw := html.UnescapeString(strings.TrimSpace(m[2]))
		// The live board runs until interrupted; its server has its own tests.
		if strings.Contains(raw, "--serve") {
			continue
		}
		for _, kv := range strings.Fields(m[1]) {
			k, v, _ := strings.Cut(kv, "=")
			t.Setenv(k, v)
		}
		args := fields(raw)
		for i, a := range args {
			if _, isPageID := pageIDs[a]; isPageID {
				sub, ok := ids[a]
				if !ok {
					t.Fatalf("`wv %s` names %s (%q), which no earlier step registered", raw, a, pageIDs[a])
				}
				args[i] = sub
			}
		}
		ran++
		code, stdout, stderr := r.run(args...)
		if code != exitOK {
			t.Fatalf("the page shows `wv %s`, which exits %d:\n%s", raw, code, stderr)
		}
		if args[0] == "register" {
			for pid, title := range pageIDs {
				if len(args) > 1 && args[1] == title {
					ids[pid] = strings.Fields(stdout)[0]
				}
			}
		}
	}
	// A parser that matched nothing would pass while checking nothing.
	if ran < 15 {
		t.Errorf("only %d commands ran; the parser probably missed a block", ran)
	}

	// The story's payoffs, as the page tells them.
	t.Setenv("WEAVE_ACTOR", "user:you")
	if out := r.ok("orphans"); strings.TrimSpace(out) != "" {
		t.Errorf("the page ends with no orphans, but:\n%s", out)
	}
	if it := r.item(ids["625d69a"]); it.State != "doing" || it.Lease == nil || it.Lease.Holder != "claude:docs" {
		t.Errorf("Pricing FAQ should have woken back to claude:docs: %+v", it)
	}
	merge := r.item(ids["920789d"])
	var unmet []string
	for _, w := range merge.Waits {
		if !w.Met {
			unmet = append(unmet, w.Fact)
		}
	}
	if len(unmet) != 1 || unmet[0] != "pr:acme/app#212:merged" {
		t.Errorf("Merge #212 should wait only on the PR once the schema item is done: %v", unmet)
	}
}

// fields splits a command line, honouring the double quotes the page uses.
func fields(s string) []string {
	var out []string
	var cur strings.Builder
	inQuote, has := false, false
	flush := func() {
		if has {
			out = append(out, cur.String())
			cur.Reset()
			has = false
		}
	}
	for _, c := range s {
		switch {
		case c == '"':
			inQuote = !inQuote
			has = true
		case c == ' ' && !inQuote:
			flush()
		default:
			cur.WriteRune(c)
			has = true
		}
	}
	flush()
	return out
}
