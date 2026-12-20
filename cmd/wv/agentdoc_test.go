package main

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/mparrett/weft/internal/weave"
)

// The snippet has to stay in step with the binary by construction. Every drift
// is silent: it keeps looking authoritative while teaching an agent a command
// that no longer works. The shape follows cmd/weft/agentdoc_test.go.

func TestHelpAgentPrintsTheSnippet(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	out := r.ok("help", "agent")
	if !strings.HasPrefix(out, "# weave, for agents") {
		t.Errorf("help agent did not print the snippet:\n%.120s", out)
	}
	if out != agentDoc {
		t.Error("help agent printed something other than the embedded snippet")
	}
	if !strings.Contains(r.ok("help"), "wv help agent") {
		t.Error("usage does not point at `wv help agent`")
	}
}

// Every command must appear, or an agent given only the snippet cannot reach it.
func TestSnippetCoversEveryCommand(t *testing.T) {
	for name := range commands {
		if !strings.Contains(agentDoc, "wv "+name) {
			t.Errorf("command %q is not in the agent snippet", name)
		}
	}
}

func TestSnippetCoversEveryExitCode(t *testing.T) {
	i := strings.Index(agentDoc, "| Code |")
	if i < 0 {
		t.Fatal("the snippet has no exit code table")
	}
	for label, code := range map[string]int{
		"success": exitOK, "usage": exitUsage, "not found": exitNotFound, "ambiguous": exitAmbiguous,
		"rejected": exitRejected, "store": exitStore, "external": exitExternal,
	} {
		if !strings.Contains(agentDoc[i:], "| "+strconv.Itoa(code)+" |") {
			t.Errorf("exit code %d (%s) is missing from the snippet's table", code, label)
		}
	}
}

// The vocabulary an agent can only learn here: the states, and the predicates
// the adapter decides.
func TestSnippetCoversStatesAndPredicates(t *testing.T) {
	for _, s := range []string{weave.StateWaiting, weave.StateReady, weave.StateDoing, weave.StateDone, weave.StateCancelled} {
		if !strings.Contains(agentDoc, "**"+s+"**") {
			t.Errorf("state %q is not in the snippet", s)
		}
	}
	for p := range ghPredicates {
		if !strings.Contains(agentDoc, "`"+p+"`") {
			t.Errorf("GitHub predicate %q is not in the snippet", p)
		}
	}
}

// Every flag the snippet names must exist on the command it is named for.
func TestSnippetFlagsAllExist(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	flagRE := regexp.MustCompile("[ `](--[a-z][a-z0-9-]*)")
	known := map[string]string{
		"--wait": "register", "--make": "register", "--triage": "register", "--take": "register", "--for": "register", "--unowned": "register",
		"--ask": "wait", "--ttl": "take", "--peek": "next", "--for-user": "assert,answer", "--on": "waiting", "--no": "answer",
		"--all": "ls", "--state": "ls", "--ns": "ls,register,next", "--workstream": "register,next",
		"--json": "ls,show,mine,waiting,who,orphans,observe,board,env,next,watch", "--serve": "board",
		"--count": "watch", "--timeout": "watch", "--since": "watch,board",
	}
	seen := map[string]bool{}
	for _, m := range flagRE.FindAllStringSubmatch(agentDoc, -1) {
		f := m[1]
		cmds, ok := known[f]
		if !ok {
			t.Errorf("snippet advertises %s, which this test does not know how to check", f)
			continue
		}
		if seen[f] {
			continue
		}
		seen[f] = true
		for _, name := range strings.Split(cmds, ",") {
			// -h lists the FlagSet's flags; an unknown flag ahead of it is
			// reported as not defined.
			if _, _, stderr := r.run(name, f, "-h"); strings.Contains(stderr, "not defined") {
				t.Errorf("snippet advertises %s for `wv %s`, but it does not exist:\n%s", f, name, stderr)
			}
		}
	}
	for f := range known {
		if !seen[f] {
			t.Errorf("%s is checked here but no longer in the snippet; drop it from this test", f)
		}
	}
}

// Every command line the snippet shows is run. A placeholder id resolves to
// nothing, which is exit 2; a refusal for state is exit 5. What is ruled out
// is exit 1, the snippet teaching a grammar the binary rejects.
func TestEverySnippetCommandRuns(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	// The snippet waits on a GitHub fact and runs `wv observe`, which looks
	// whatever the freshness setting says. Stubbed, or this test asks the real
	// GitHub about a repo that is only an example.
	g := withGH(t, map[string]string{"api repos/acme/api/issues/212": prStillUp})
	fence := regexp.MustCompile("(?s)```\n(.*?)```")
	var ran int
	for _, block := range fence.FindAllStringSubmatch(agentDoc, -1) {
		for _, line := range strings.Split(block[1], "\n") {
			// Trailing commentary starts at " #"; a ref's own # has no space
			// before it.
			if i := strings.Index(line, " #"); i >= 0 {
				line = line[:i]
			}
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "wv ") {
				continue
			}
			args := snippetArgs(t, strings.TrimPrefix(line, "wv "))
			ran++
			if code, _, stderr := r.run(args...); code == exitUsage || code == exitStore || code == exitExternal {
				t.Errorf("snippet line %q: exit %d\n%s", line, code, stderr)
			}
		}
	}
	if len(g.calls) == 0 {
		t.Error("the snippet's GitHub example never reached the stub, so the stub proves nothing")
	}
	if ran < 25 {
		t.Errorf("only %d snippet commands were run; the parser probably missed a block", ran)
	}
}

// snippetArgs splits a documented line the way a shell would, for the two
// forms the snippet uses: bare words and double-quoted strings, which may
// follow a = inside a word.
func snippetArgs(t *testing.T, line string) []string {
	t.Helper()
	var out []string
	var cur strings.Builder
	quoted, any := false, false
	for _, c := range line {
		switch {
		case c == '"':
			quoted, any = !quoted, true
		case c == ' ' && !quoted:
			if any {
				out = append(out, cur.String())
			}
			cur.Reset()
			any = false
		default:
			cur.WriteRune(c)
			any = true
		}
	}
	if quoted {
		t.Fatalf("unbalanced quote in snippet line %q", line)
	}
	if any {
		out = append(out, cur.String())
	}
	for i, a := range out {
		// A placeholder is an id nothing has.
		if strings.HasPrefix(a, "<") && strings.HasSuffix(a, ">") {
			out[i] = "ffffffffff"
		}
	}
	return out
}

// Two rules exist only as prose, and both are about what an agent must not do.
// A rewrite that drops either leaves a tool that permits the thing and a
// snippet that no longer forbids it.
func TestSnippetCarriesTheTwoRules(t *testing.T) {
	flat := strings.Join(strings.Fields(agentDoc), " ")
	for _, want := range []string{
		"Use `--for-user` only when the user, in this conversation, told you to assert that fact.",
		"Never use it to unblock your own work.",
		"Subagents never take leases.",
		// A decline wakes the item like an approval does. This sentence is
		// the only thing standing between an agent and doing what it was
		// told not to.
		"A woken item with a declined wait was not approved. Do not do the thing you asked about.",
		"A `time:` wait runs nothing.",
		"When you defer something, or discover something that needs doing, register it.",
	} {
		if !strings.Contains(flat, want) {
			t.Errorf("the snippet no longer says: %s", want)
		}
	}
}

// What the snippet shows of the relay rule is what the binary does.
func TestSnippetRelayExampleBehavesAsDescribed(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	if code, _, stderr := r.run("assert", "user:alex:approve-push"); code != exitRejected || !strings.Contains(stderr, "--for-user") {
		t.Errorf("an unmarked relay: exit %d, stderr %q", code, stderr)
	}
	r.ok("assert", "user:alex:approve-push", "--for-user")
}
