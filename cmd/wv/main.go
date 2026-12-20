// Command wv is the CLI for weave: items that wait on facts (docs/WEAVE.md).
//
// It is a second binary in the weft repo. It reuses weft's event, store and
// actor packages and writes its own log, so it can be peeled out later.
package main

import (
	"bytes"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"time"

	"github.com/mparrett/weft/internal/cli"
	"github.com/mparrett/weft/internal/event"
	"github.com/mparrett/weft/internal/render"
	"github.com/mparrett/weft/internal/store"
	"github.com/mparrett/weft/internal/weave"
)

// Exit codes are weft's table (BUILD.md §5), so an agent that branches on one
// tool's codes can branch on the other's.
const (
	exitOK        = 0
	exitUsage     = 1
	exitNotFound  = 2
	exitAmbiguous = 4
	exitRejected  = 5
	exitStore     = 6
	// exitExternal is gh failing, not wv: missing, logged out, or refused.
	exitExternal = 7
)

// version is overridden at build time via -ldflags.
var version = "0.0.0-dev"

type command struct {
	summary string
	run     func(*env, []string) int
}

// env carries everything a command needs, so commands touch no globals and
// tests can drive them without a subprocess. The clock is here because item
// state depends on it: a `time:` wait is met by the clock, with no write.
type env struct {
	stdout io.Writer
	stderr io.Writer
	now    func() time.Time
	// ttl is the caller's lease length. It only ever reaches the log — as a
	// taken lease's expiry, a renewal's, or an item's recorded ttl — and never
	// a read: two readers of one log must derive the same state.
	ttl time.Duration
}

var commands map[string]command

// agentDoc lives beside the code because go:embed cannot reach out of the
// package directory and refuses symlinks; docs/WEAVE-AGENT.md links here.
//
//go:embed agent.md
var agentDoc string

func init() {
	commands = map[string]command{
		"register": {"record an item: something that needs doing", cmdRegister},
		"wait":     {"make an item wait on a fact", cmdWait},
		"done":     {"mark an item done, asserting the facts it makes", cmdMark(weave.KindItemDone)},
		"cancel":   {"mark an item cancelled; asserts nothing", cmdMark(weave.KindItemCancel)},
		"assert":   {"assert a fact no item makes", cmdAnswer("assert")},
		"answer":   {"answer a fact: yes with what you said, or --no with why not", cmdAnswer("answer")},
		"unwait":   {"drop one wait from an item", cmdUnwait},
		"take":     {"start doing a ready item: a lease that expires unless renewed", cmdTake},
		"release":  {"stop doing an item; it goes back to ready and remembers you", cmdRelease},
		"next":     {"take the next ready item in your repo and workstream", cmdNext},
		"adopt":    {"take over what an earlier session of yours owned", cmdAdopt},
		"mine":     {"what you are doing, what is ready for you, what you wait on", cmdMine},
		"waiting":  {"what is waiting on you: your unmet facts, most-releasing first", cmdWaiting},
		"watch":    {"print items as they change, until stopped", cmdWatch},
		"who":      {"who can make a fact true, and who is waiting on it", cmdWho},
		"orphans":  {"waited-on facts that nobody can make true", cmdOrphans},
		"observe":  {"check GitHub now for the facts items are waiting on", cmdObserve},
		"board":    {"write the board: a snapshot as JSON, or as one static page", cmdBoard},
		"ls":       {"list items with their derived state", cmdLs},
		"show":     {"print one item: its waits, asks and the facts it makes", cmdShow},
		"env":      {"print the store, actor, handle and namespace in use, and why", cmdEnv},
	}
}

func main() {
	// Decided here, once, for the process's real stdout. run and runAt never
	// touch it: they are called concurrently in tests, and a test that leaves
	// WEAVE_COLOR exported must not paint its own buffers.
	painting = wantColour(os.Stdout)
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	return runAt(time.Now, args, stdout, stderr)
}

func runAt(now func() time.Time, args []string, stdout, stderr io.Writer) int {
	e := &env{stdout: stdout, stderr: stderr, now: now}
	if len(args) == 0 {
		usage(stderr)
		return exitUsage
	}
	switch args[0] {
	case "-h", "--help", "help":
		// `wv help agent` prints the onboarding snippet (docs/WEAVE-AGENT.md),
		// which is embedded so it cannot drift from the binary that prints it.
		if len(args) > 1 && args[1] == "agent" {
			fmt.Fprint(stdout, agentDoc)
			return exitOK
		}
		usage(stdout)
		return exitOK
	case "--version":
		fmt.Fprintln(stdout, version)
		return exitOK
	}
	cmd, ok := commands[args[0]]
	if !ok {
		fmt.Fprintf(stderr, "wv: unknown command %q\n\n", args[0])
		usage(stderr)
		return exitUsage
	}
	if dir, _, err := resolveHome(); err == nil {
		e.ttl = resolveTTL(dir)
	}
	// Any wv call by a lease holder renews its leases (D2). env is exempt: it
	// is the command for finding out where you are before writing anything.
	if args[0] != "env" {
		e.touch()
	}
	// GitHub facts are checked lazily, ahead of any command that might read
	// them (D11), at most once per freshness window. observe does its own.
	if args[0] != "env" && args[0] != "observe" {
		// Its error is dropped: a look that could not be recorded must not
		// fail the command, which reports a broken store itself.
		_, _ = e.observe(false)
	}
	return cmd.run(e, args[1:])
}

func usage(w io.Writer) {
	fmt.Fprintf(w, "wv %s — items that wait on facts\n\nusage: wv <command> [args]\n\ncommands:\n", version)
	names := make([]string, 0, len(commands))
	for name := range commands {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Fprintf(w, "  %-9s %s\n", name, commands[name].summary)
	}
	fmt.Fprintf(w, "\nwv help agent   orientation for an agent, ready to paste into your agent's instructions file (CLAUDE.md, AGENTS.md, …)\n")
	fmt.Fprintf(w, "docs: docs/WEAVE.md\n")
}

// parseFlags is weft's flag dance: flags may follow positionals, a help flag
// is a success on stdout, and a mistake is exit 1 on stderr.
func parseFlags(e *env, fs *flag.FlagSet, args []string) (code int, ok bool) {
	var out bytes.Buffer
	fs.SetOutput(&out)
	err := fs.Parse(cli.Permute(fs, args))
	switch {
	case errors.Is(err, flag.ErrHelp):
		io.Copy(e.stdout, &out)
		return exitOK, false
	case err != nil:
		io.Copy(e.stderr, &out)
		return exitUsage, false
	}
	return exitOK, true
}

// fail writes the diagnostic every nonzero exit owes: JSON on stdout under
// --json, otherwise a line on stderr.
func fail(e *env, code int, asJSON bool, err error) int {
	var candidates []string
	var amb *weave.ErrAmbiguous
	if errors.As(err, &amb) {
		candidates = amb.Candidates
	}
	if asJSON {
		_ = render.Error(e.stdout, code, err.Error(), candidates)
		return code
	}
	fmt.Fprintf(e.stderr, "wv: %v\n", err)
	for _, c := range candidates {
		fmt.Fprintf(e.stderr, "  %s\n", c)
	}
	return code
}

// rejected is a request the current state refuses (exit 5).
type rejected struct{ msg string }

func (r *rejected) Error() string { return r.msg }

func reject(format string, a ...any) error { return &rejected{fmt.Sprintf(format, a...)} }

// codeFor maps an error from inside a transaction to its exit code.
func codeFor(err error) int {
	var nf *weave.ErrNotFound
	var amb *weave.ErrAmbiguous
	var rej *rejected
	var noAgent *errNoAgent
	var ambAgent *errAmbiguousAgent
	switch {
	case errors.As(err, &nf), errors.As(err, &noAgent):
		return exitNotFound
	case errors.As(err, &amb), errors.As(err, &ambAgent):
		return exitAmbiguous
	case errors.As(err, &rej):
		return exitRejected
	}
	return exitStore
}

// openStore opens weave's own log. It never goes through store.Open, which
// resolves WEFT_HOME: shared code, separate data (D9).
func openStore() (*store.Store, string, error) {
	dir, _, err := resolveHome()
	if err != nil {
		return nil, "", err
	}
	s, err := store.OpenAt(dir)
	return s, dir, err
}

// foldState reads the whole log into a State.
func (e *env) foldState(fold func(func(event.Event) error) error) (*weave.State, error) {
	st := weave.New()
	st.Adapter = githubAdapter
	return st, fold(st.Apply)
}

// multi is a repeatable string flag.
type multi []string

func (m *multi) String() string     { return fmt.Sprint(*m) }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// stamp renders a time for output: UTC to the second, so the same log prints
// the same bytes on every machine.
func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }
