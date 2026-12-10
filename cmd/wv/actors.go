package main

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/mparrett/weft/internal/weave"
)

// An actor is `user:<handle>` for a person or `<harness>:<id>` for an agent
// session (D7). The harness name is only a prefix: nothing in wv may branch on
// a particular one, so a harness weave has never heard of takes part on equal
// terms by setting WEAVE_ACTOR=<harness>:<session>.

// harnesses detects the agent harness running wv: the first row whose variable
// is set names the session, and its prefix names the harness.
var harnesses = []struct{ env, prefix string }{
	{"CLAUDE_CODE_SESSION_ID", "claude"},
	// A row belongs here only for a variable the harness is known to set to a
	// per-session id. A guessed one would merge every session of that harness
	// into one actor, or silently fail to match, and WEAVE_ACTOR already
	// covers any harness without a row.
}

// harnessActor returns the actor of the detected harness session and the
// variable that named it, or "" when no row matched.
func harnessActor() (name, source string) {
	for _, h := range harnesses {
		if id := strings.TrimSpace(os.Getenv(h.env)); id != "" {
			return h.prefix + ":" + id, h.env
		}
	}
	return "", ""
}

// shortIDLen is how much of an agent's id the text views print. A session id
// is usually a UUID, and its full length is noise on every line.
const shortIDLen = 8

// actorName is an actor as the text views print it: an agent as the start of
// its id tagged with its harness (`3a9e35ae · claude`), anyone else whole.
// The short form is also what `adopt` and `register --for` accept back.
// JSON always carries the full actor.
func actorName(a string) string {
	if agentKind(a) != "agent" {
		return a
	}
	prefix, id, ok := strings.Cut(a, ":")
	if !ok || prefix == "" || id == "" {
		return a
	}
	if len(id) > shortIDLen {
		id = id[:shortIDLen]
	}
	return id + " · " + prefix
}

type errNoAgent struct{ arg string }

func (e *errNoAgent) Error() string { return fmt.Sprintf("no agent in the log matches %q", e.arg) }

type errAmbiguousAgent struct {
	arg  string
	hits []string
}

func (e *errAmbiguousAgent) Error() string {
	return fmt.Sprintf("%q matches more than one agent: %s", e.arg, strings.Join(e.hits, ", "))
}

// resolveAgent finds the agent actor an argument names, among the agents the
// log knows: the full actor, a prefix of it (`codex:3a9e`), or a prefix of the
// id alone (`3a9e`), whatever the harness. Like an item id, an unknown name
// is errNoAgent (exit 2) and an ambiguous one errAmbiguousAgent (exit 4).
func resolveAgent(st *weave.State, arg string) (string, error) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return "", &errNoAgent{arg}
	}
	var hits []string
	for _, a := range st.Actors() {
		if agentKind(a) != "agent" {
			continue
		}
		if a == arg {
			return a, nil
		}
		subject := a
		if !strings.Contains(arg, ":") {
			// Without a colon the argument is an id, so it must not match on
			// the harness name: "c" is not every claude and codex session.
			if _, id, ok := strings.Cut(a, ":"); ok {
				subject = id
			}
		}
		if strings.HasPrefix(subject, arg) {
			hits = append(hits, a)
		}
	}
	switch len(hits) {
	case 0:
		return "", &errNoAgent{arg}
	case 1:
		return hits[0], nil
	}
	sort.Strings(hits)
	return "", &errAmbiguousAgent{arg: arg, hits: hits}
}

// resolveOwner is who `register --for` names: the caller when empty, a person
// as given, else an agent the log knows. A full actor the log has never seen
// is taken as given, since anyone may register for an agent before its first
// command (D3); only a bare id has to resolve.
func resolveOwner(st *weave.State, arg, caller string) (string, error) {
	switch {
	case arg == "":
		return caller, nil
	case weave.IsUser(arg):
		return arg, nil
	}
	a, err := resolveAgent(st, arg)
	var none *errNoAgent
	if errors.As(err, &none) && strings.Contains(arg, ":") {
		return arg, nil
	}
	return a, err
}
