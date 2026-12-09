# weave (`wv`)

A companion binary to weft. weft records claims about work; weave records what
that work is **waiting on**, so that "what is waiting on me" and "who do I talk
to about X" have mechanical answers.

**Why.** Dozens of agents each hold a pending plan — "did A; on approval B; if
Q, C instead; all waiting on an answer from last week" — and the operator ends
up carrying every plan in their head. weave makes those plans explicit. It is
the second line of defence; the first is running fewer things at once.

This document is the spec (§1), what is built (§2), the event kinds weave
writes (§3), and the CLI (§4). `docs/EVENTS.md` stays normative for the byte
format and the write protocol, which weave shares; the kinds in §3 are weave's
own and appear in no weft log.

## 1. Decisions

- **D1 Model.** *Items* (one owner at a time; wait on facts; may *make* facts)
  and *facts* (plain strings, true or not yet). No item→item edges, ever. An
  item's state is derived from the log, never stored: **done** / **cancelled**
  if marked; else **waiting** if any wait is unmet; else **doing** if it has a
  live lease; else **ready**. There is no inbox or parked state: an untriaged
  item waits on `user:<handle>:triage-<id>` (with the ask "what is this?"), a
  deferred one on `time:<date>`. Why derived: lease expiry and wakes change
  state with no write, so a stored state would go stale; weft derives its state
  the same way.
- **D2 Leases.** Doing an item = a claim with a TTL; any `wv` call by the
  holder renews it; expiry is computed on read (no daemon). An expired item
  becomes ready, remembering its last owner. Adding a wait to an item ends its
  lease and keeps the last owner. An item never has an unmet wait and a live
  lease at once.
- **D3 Register.** Agent rule: *when you defer or discover something that needs
  doing, register it.* Anyone may register for anyone. Ships as
  `wv help agent`, a snippet for an agent's instructions, like
  `weft help agent`.
- **D4 Done asserts.** Marking an item done asserts the facts it makes; that is
  how agents assert their work. `wv assert` is for facts no item makes. A
  `user:` fact is its user's to assert. An agent session may assert one only
  with `--for-user`, and only when the user told it to in that conversation;
  the assertion is recorded as `by` the session, `source: inferred`, with the
  user it was made for, and every view that shows the fact shows that it was
  relayed. Without the flag the session is refused. Why advisory rather than a
  hard refusal: the user is usually talking to a session, not a terminal, and a
  rule that sends them elsewhere to type one line is a rule that gets worked
  around with no record at all.
- **D5 People's facts.** `user:<handle>:<predicate>`. "Waiting on me" = waiting
  items whose unmet facts sit under my prefix, ranked by how many they would
  release, then age.
- **D6 Affinity.** When an item's last wait lands, it goes straight to doing
  for its last owner if that session is live, else to ready.
- **D7 Identity.** Session id = agent. A session that clears its context is a
  new agent (its context is gone too); `wv adopt <old-id>` hands over leases
  and asks. Subagents never hold leases.
- **D8 Names.** World facts are `<weft-style ref>[@version]:<predicate>`, e.g.
  `gh:o/r#212@b2:ci-green`; pinning to the head commit is what turns review
  loops into fresh facts instead of cycles. Fact names never require weft to be
  read.
- **D9 Home.** Go, a second binary `cmd/wv` in the weft repo, reusing weft's
  event, store, actor and importer packages but writing **its own log**: shared
  code, separate data, so weave can be peeled out later.
- **D10 Who can make it true.** Derived, never stored: owners (or last owners)
  of open items that make the fact, the user named by a `user:` prefix, and
  adapter patterns. Nothing records a will-assert list. Views: `wv mine`;
  `wv who <fact>` (those producers, plus the agents holding waiters' context,
  plus their asks); `wv orphans` (waited-on facts with none of the three).
- **D11 GitHub adapter.** Turns weft-style observations (approved, merged, CI)
  into facts, checked lazily on read. Creates facts only, never items.
- **D12 Who takes from ready.** Both. Agents pull with `wv next`, limited to
  their own repo and workstream; anything else waits for the operator to route
  it. Why: cross-repo pulling is how one agent ends up on six unrelated things;
  routing everything by hand puts the operator back in the routing seat.
- **D13 Board.** `wv board` writes one static HTML page, the *roadway*: items
  are cars driving left to right; each unmet fact is a column; cars that wait
  on the same set of facts share a lane, with a barrier in each column of that
  set; then a ready lot, then each agent's bay (doing), then done. An assertion
  lifts its whole column. Read-only: the page shows the log, it never writes to
  it.

**Deferred.** Grants (time-boxed "you may assert `user:alex:*` for me"),
capacity facts, either-or auto-cancel, an item driving toward someone else's
fact, push delivery to a live agent, a weft adapter, a condition language (waits
are an AND of facts), a live board.

**Risk.** weave puts waiting in facts *between* items; weft `SPEC.md` §8
sketches a VM that parks *inside* a node. If that ships, weave's waits should
become its parked effects rather than drift beside them. Fact-name drift is the
expected failure in use; `wv orphans` is the guard.

## 2. What is built

| Decision | State |
|---|---|
| D1 model and derived state (without *doing*) | built |
| D4 done asserts; `wv assert`; `--for-user` | built |
| D8 name grammar (parsed; nothing checks upstream yet) | built |
| D9 own log, shared packages | built |
| D3 `wv register` (the agent snippet is not written yet) | partly |
| D2, D6, D7, D12 leases, affinity, identity handover, `wv next` | not yet |
| D5, D10 `mine`, `waiting`, `who`, `orphans` | not yet |
| D11 GitHub adapter | not yet |
| D13 board | not yet |

Until leases land, an item with no unmet wait is **ready**, and `owner` is
whoever it was registered for.

## 3. Storage and events

The log is `$WEAVE_HOME/log.jsonl`, else `$XDG_DATA_HOME/weave/log.jsonl`, else
`~/.weave/log.jsonl`. `WEFT_HOME` is never consulted. The envelope (`v`, `ev`,
`id`, `at`, `by`, `source`), canonical serialization, id hashing, sub-second
`at`, and the lock–fold–append protocol are `docs/EVENTS.md`'s, unchanged.

| `ev` | Fields | Fold |
|---|---|---|
| `item.add` | `ns`, `title`, `owner`, `workstream` (or null), `waits` (list of `{fact, ask}`), `makes` (list of fact names) | Creates the item. Its id is this event's id. |
| `item.wait` | `item`, `fact`, `ask` (or null) | Adds a wait. Ignored on a closed or unknown item, or if the item already waits on that fact. |
| `item.done` | `item` | Marks the item done and settles every fact in its `makes`. |
| `item.cancel` | `item` | Marks the item cancelled. Settles nothing. |
| `fact.assert` | `fact`, optional `for_user` | Settles the fact. With `for_user`, `source` is `inferred` and the fact is shown as relayed. |

Rules the fold keeps:

- **The first mark stands.** A `done` or `cancel` on an item that already has
  one is ignored, so a late cancel cannot disown facts a done asserted.
- **A fact is true or not yet.** The first event that settles it keeps its
  provenance; later ones change nothing. No event makes a fact false.
- **`time:` facts are true by the clock**, at the reader's now, and never by
  assertion. A calendar day starts at the reader's local midnight; an RFC 3339
  instant is exact.
- **Unknown kinds are ignored**, as in weft.

`wv register --triage` writes its `item.add` and the triage `item.wait` as one
batch under `docs/EVENTS.md` §5.5 framing: the triage fact carries the item's
id, which is the hash of the `item.add`, so the wait cannot ride inside it, and
a write torn between the two would leave an untriaged item ready to be taken.

## 4. CLI

Flags may follow positionals. Reads take `--json`. Exit codes are weft's
(`docs/BUILD.md` §5): `1` usage, `2` not found, `4` ambiguous id prefix, `5`
rejected, `6` store error. A nonzero exit wrote nothing.

```
wv register "<title>" [--wait fact[=ask]]... [--make fact]... [--for agent]
                      [--triage] [--ns repo] [--workstream name]
wv wait <item> <fact> [--ask "<question>"]
wv done <item>
wv cancel <item>
wv assert <fact> [--for-user]
wv ls [--all] [--state s] [--ns repo]
wv show <item>
wv env
```

- `register` takes no lease. The owner defaults to the registrant, so work
  deferred "until approval" comes back to whoever deferred it; `--for` names
  someone else. A bare item with no waits is ready.
- `done` and `assert` print what they asserted and which items they woke.
- An item cannot `--make` a `user:` or `time:` fact.
- Asserting a fact that is already true, repeating a wait, and repeating a mark
  all exit `0` and append nothing.

Identity: the actor is `$WEAVE_ACTOR`, else `claude:<$CLAUDE_CODE_SESSION_ID>`,
else `actor=` in `<store>/config`, else `user:<handle>`. The handle is
`$WEAVE_HANDLE`, else `handle=` in the config, else `$USER`. The session comes
before the configured actor so that an operator's config does not relabel every
session on the machine as the operator. The repo is `--ns`, else `$WEAVE_NS`,
else weft's namespace resolution for the directory. `wv env` prints all of it
and the rule that chose each.
