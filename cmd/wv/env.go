package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mparrett/weft/internal/actor"
	"github.com/mparrett/weft/internal/ns"
	"github.com/mparrett/weft/internal/weave"
)

// resolveHome returns weave's store directory and the rule that chose it.
func resolveHome() (dir, source string, err error) {
	if d := os.Getenv("WEAVE_HOME"); d != "" {
		return d, "WEAVE_HOME", nil
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "weave"), "XDG_DATA_HOME", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", fmt.Errorf("resolving home directory: %w", err)
	}
	return filepath.Join(home, ".weave"), "default", nil
}

// resolveHandle returns the operator's handle: the <handle> of the `user:`
// facts that are theirs to assert. It is the same whether a person or one of
// their agent sessions is calling, which is why it is resolved apart from the
// actor.
func resolveHandle(dir string) (handle, source string) {
	if h := strings.TrimSpace(os.Getenv("WEAVE_HANDLE")); h != "" {
		return h, "WEAVE_HANDLE"
	}
	if h := actor.ConfigValue(dir, "handle"); h != "" {
		return h, "config"
	}
	if u := os.Getenv("USER"); u != "" {
		return u, "$USER"
	}
	return "unknown", "fallback"
}

// resolveActor returns who the log records as asserting, first match wins:
//
//  1. $WEAVE_ACTOR
//  2. claude:<$CLAUDE_CODE_SESSION_ID> — a session is an agent (D7)
//  3. actor= in the store config
//  4. user:<handle>
//
// The session comes before the config so that an operator's configured actor
// does not relabel every agent session on the machine as the operator: that
// would let any session assert the operator's `user:` facts unmarked.
func resolveActor(dir string) (name, source string) {
	if a := strings.TrimSpace(os.Getenv("WEAVE_ACTOR")); a != "" {
		return a, "WEAVE_ACTOR"
	}
	if sid := strings.TrimSpace(os.Getenv("CLAUDE_CODE_SESSION_ID")); sid != "" {
		return "claude:" + sid, "CLAUDE_CODE_SESSION_ID"
	}
	if a := actor.ConfigValue(dir, "actor"); a != "" {
		return a, "config"
	}
	h, src := resolveHandle(dir)
	return "user:" + h, "handle (" + src + ")"
}

// resolveTTL returns the lease length: $WEAVE_TTL, else ttl= in the config,
// else the default. An unparseable or non-positive value is ignored rather
// than fatal; `wv env` shows what was used.
func resolveTTL(dir string) time.Duration {
	for _, v := range []string{os.Getenv("WEAVE_TTL"), actor.ConfigValue(dir, "ttl")} {
		if d, err := time.ParseDuration(strings.TrimSpace(v)); err == nil && d > 0 {
			return d
		}
	}
	return weave.DefaultTTL
}

// resolveWorkstream returns the caller's workstream, "" for none.
func resolveWorkstream(flag string) string {
	if w := strings.TrimSpace(flag); w != "" {
		return w
	}
	return strings.TrimSpace(os.Getenv("WEAVE_WORKSTREAM"))
}

// resolveNS returns the repo an item is registered under: $WEAVE_NS, else
// weft's own resolution (config mapping, then the git remote).
func resolveNS(dir string) (name, source string) {
	if v := strings.TrimSpace(os.Getenv("WEAVE_NS")); v != "" {
		return v, "WEAVE_NS"
	}
	cwd, err := os.Getwd()
	if err != nil {
		return ns.Default, string(ns.SourceDefault)
	}
	n, src, _ := ns.ResolveFrom(cwd, dir)
	return n, string(src)
}

// cmdEnv answers "where am I operating, and as whom" without writing anything.
func cmdEnv(e *env, args []string) int {
	fs := flag.NewFlagSet("env", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "machine-readable output")
	if code, ok := parseFlags(e, fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(e.stderr, "wv env: unexpected argument %q\n", fs.Arg(0))
		return exitUsage
	}
	dir, dirSrc, err := resolveHome()
	if err != nil {
		return fail(e, exitStore, *asJSON, err)
	}
	who, whoSrc := resolveActor(dir)
	handle, handleSrc := resolveHandle(dir)
	space, spaceSrc := resolveNS(dir)
	logPath := filepath.Join(dir, "log.jsonl")

	if *asJSON {
		enc := json.NewEncoder(e.stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]string{
			"version": version, "store": dir, "store_from": dirSrc, "log": logPath,
			"actor": who, "actor_from": whoSrc,
			"handle": handle, "handle_from": handleSrc,
			"ns": space, "ns_from": spaceSrc,
			"workstream": resolveWorkstream(""), "ttl": resolveTTL(dir).String(),
		})
		return exitOK
	}
	row := func(k, v, why string) {
		if why == "" {
			fmt.Fprintf(e.stdout, "%-9s%s\n", k, v)
			return
		}
		fmt.Fprintf(e.stdout, "%-9s%s\t(%s)\n", k, v, why)
	}
	row("version", version, "")
	row("store", dir, dirSrc)
	row("log", logPath, "")
	row("actor", who, whoSrc)
	row("handle", handle, handleSrc)
	row("ns", space, spaceSrc)
	if w := resolveWorkstream(""); w != "" {
		row("workstream", w, "WEAVE_WORKSTREAM")
	}
	row("ttl", resolveTTL(dir).String(), "")
	return exitOK
}
