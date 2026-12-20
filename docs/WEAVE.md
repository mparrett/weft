# weave (`wv`)

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="weave-logo-dark.png">
    <img src="weave-logo.png" alt="weave" width="220">
  </picture>
</p>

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

- **D1 Model.** *Items* (at most one owner at a time; wait on facts; may *make* facts)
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
  for its last owner if that session is live, else to ready. An item
  registered `--unowned` has no owner to go to, so it goes to ready, and
  whoever takes it becomes its owner. Why: queuing a follow-up for another
  agent used to hand it to whoever queued it, and naming the other agent with
  `--for` needs a session id that changes every time that agent is launched.
- **D7 Identity.** Session id = agent. A session that clears its context is a
  new agent (its context is gone too); `wv adopt <old-id>` hands over leases
  and asks, and the items the old session queued unowned. Subagents never hold leases. An actor is `user:<handle>` (a
  person) or `<harness>:<id>` (an agent session). The harness name is only a
  prefix: no code path interprets it or checks for a particular one, so an
  unrecognized harness takes part on equal terms through `WEAVE_ACTOR`. Why:
  weave is for every agent on the machine, and a rule keyed to one vendor
  quietly demotes the rest.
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
- **D13 Board.** `wv board --lanes` writes one static HTML page of lanes
  (plain `wv board` writes the same snapshot as tables): items
  are cars driving left to right; each unmet fact is a column; cars that wait
  on the same set of facts share a lane, with a barrier in each column of that
  set; then a ready lot, then each agent's bay (doing), then done. An assertion
  lifts its whole column. One person's facts (`user:<handle>`), one
  repository's pull requests (`pr:<owner/repo>`) and all `time:` facts fold
  into one column per group once a group has two or more; a click opens it.
  Filters (repo, agent, workstream, what an item waits on) pick items, and the
  columns follow from what is left; a click on an item opens its details. The
  controls are one row of fixed height, in three groups: what to show (a menu
  per filter kind, which is the search limited to that kind, then the search,
  then the filters that are on, as pills), how to fold it (`facts`:
  folded / open; `bands`: off / open / folded, and what bands group by), and
  the lane order, then the density (`rows`, `cols`: normal / compact; compact
  rows are one-line cards and thinner lanes, compact columns narrower cards,
  columns and actors). A fold control lights the state only when the whole board
  is in it; a mix lights neither.
  Bands group lanes by repo or by agent. A lane is first split by the
  band's value, so each lane is in exactly one band (a wait set shared by
  two repos is drawn once in each); bands run busiest first, the lane order
  applies inside each, and a rule and a label mark where each starts. A
  folded band is one row with no cards and a bar under every column any of
  its lanes waits on, so a board of folded bands shows which repos (or
  agents) wait on what; a click on a band's label folds or opens it. Ready
  and doing are not banded. Lane order: busiest (the default, the server's order), oldest
  waiting, unblocks most (the items whose whole wait set this lane's facts
  cover), by agent (each lane's set of agents, in the order of the actors column) or by fact
  (each lane's columns, left to right, so lanes sharing a fact sit
  together); any of them reversed. Cards take the colour of their agent:
  ten hues, then a partner shade of each (paler on a dark page, deeper on a
  light one), so twenty agents before a colour repeats; a person's colour
  and "nobody"'s grey are not among them.
  The actors column lists people first, then agents; an agent's colour comes
  from its place among the agents, so the people above it do not change it.
  A click on an actor focuses it: the board dims every card that is not its,
  and the panel lists its items (an agent's own; for a person, the ones that
  wait on them), each with its open questions. Served with `--answer`, each
  of the viewer's own questions has an answer box in the list, and answering
  one moves to the next. A second click, or Esc, ends the focus.
  Column labels slant above the zone names; a pull request's name breaks
  before its number onto a second line, and a group's count goes under its
  name, except with compact columns, which have room for one line. The space
  above is sized to the longest label, and while the board is live it only
  grows, so nothing jumps; a reload fits it again.
  Open groups, filters, bands, the focused actor, density, the lane order and
  the selected item live in
  the URL fragment. Keys: `/` searches the filter values (each word typed must
  appear in a value or its kind; Enter toggles and keeps the search open),
  `f` / `o` fold or open every fact group and band, `b` steps bands
  through off, open and folded, `d` / `D` toggle compact rows / columns, `c` clears filters, `s` / `S` step
  through the lane orders / reverse, `n` / `p` (or `→` / `←`) open the
  next / previous card in the board's own order, as filtered and sorted
  (waiting lanes top to bottom, then ready, then doing), `r` replays the
  last change (kept across reloads of the tab
  while the board has not moved since), `Esc` (or `x`)
  closes the search, the key card, then the panel, and `?` shows the keys.
  Keys are ignored while typing in a field.
  Read-only, except that a board served with `--answer` lets the person it
  runs as answer their own questions from the panel (§4).

**Deferred.** Grants (time-boxed "you may assert `user:alex:*` for me"),
capacity facts, either-or auto-cancel, an item driving toward someone else's
fact, push delivery to a live agent, a weft adapter, a condition language (waits
are an AND of facts).

**Risk.** weave puts waiting in facts *between* items; weft `SPEC.md` §8
sketches a VM that parks *inside* a node. If that ships, weave's waits should
become its parked effects rather than drift beside them. Fact-name drift is the
expected failure in use; `wv orphans` is the guard.

## 2. What is built

| Decision | State |
|---|---|
| D1 model and derived state | built |
| D4 done asserts; `wv assert`; `--for-user` | built |
| D8 name grammar, version pins | built |
| D9 own log, shared packages | built |
| D2 leases: take, release, renewal on any call, expiry on read | built |
| D6 affinity: a woken item goes to its live last owner | built |
| D7 `wv adopt` (the session-start hook that suggests it is not part of this repo) | built |
| D12 `wv next`, scoped to repo and workstream | built |
| D3 `wv register`; `wv help agent` prints the agent snippet (`docs/WEAVE-AGENT.md`) | built |
| D5 `wv waiting`: a user's unmet facts, ranked | built |
| D10 `mine`, `who`, `orphans`; producers derived | built |
| D11 GitHub adapter: `merged`, `closed`, `approved`, `ci-green` | built |
| D13 board: the snapshot (`wv board --json`, §5), a plain page of tables, and the lanes page (`--lanes`), served live with `--serve` | built |
| `wv watch`: items as they change, for a coordinating agent (§4) | built |

## 3. Storage and events

The log is `$WEAVE_HOME/log.jsonl`, else `$XDG_DATA_HOME/weave/log.jsonl`, else
`~/.weave/log.jsonl`. `WEFT_HOME` is never consulted. The envelope (`v`, `ev`,
`id`, `at`, `by`, `source`), canonical serialization, id hashing, sub-second
`at`, and the lock–fold–append protocol are `docs/EVENTS.md`'s, unchanged.

| `ev` | Fields | Fold |
|---|---|---|
| `item.add` | `ns`, `title`, `owner` (empty for an unowned item), `workstream` (or null), `waits` (list of `{fact, ask}`), `makes` (list of fact names) | Creates the item. Its id is this event's id. |
| `item.wait` | `item`, `fact`, `ask` (or null) | Adds a wait. Ignored on a closed or unknown item, or if the item already waits on that fact, unless that wait was declined: then it reopens as a new question, with the new `ask` if one is given. |
| `item.unwait` | `item`, `fact` | Drops the item's wait on the fact. If that wait was holding the item, dropping it counts as a landing at `at`, for the wake rule (§3.1). Ignored on a closed or unknown item, or if there is no such wait. |
| `item.done` | `item` | Marks the item done and settles every fact in its `makes`. |
| `item.cancel` | `item` | Marks the item cancelled. Settles nothing. |
| `fact.assert` | `fact`, optional `for_user`, optional `answer` | Settles the fact. With `for_user`, `source` is `inferred` and the fact is shown as relayed. `answer` is what was said along with the yes. |
| `fact.decline` | `fact`, `text`, optional `for_user` | A "no". Settles nothing: the fact stays not true. Every open item's wait on the fact, as of this event, is marked declined and stops holding its item; a wait added later is not. Ignored if the fact is already true. `for_user` as on `fact.assert`. |
| `fact.observe` | `fact`, `adapter`, `met`, `dead`, `detail` | Records what an adapter last saw. `met: true` settles the fact; anything else is a dated note. |
| `lease.take` | `item`, `holder`, `expires` | Records a lease and makes the holder the item's owner. |
| `lease.release` | `item` | Ends the lease. The owner stays. |
| `agent.seen` | `expires` | The actor was here: every lease of theirs that was live at `at` now runs to `expires`. |
| `agent.adopt` | `from`, `to` | Open items owned by `from` are owned by `to`; live leases move with the expiry they had. Open unowned items that `from` queued (registered, or took over by an earlier adoption) are now `to`'s: their waits are `to`'s to drop. Items `from` queues afterwards stay its own. |

`item.add` also carries `ttl`, the registrant's lease length in whole seconds
(§3.1), and may carry `lease_expires` (`wv register --take`), which registers
the item already taken by its owner.

Rules the fold keeps:

- **The first mark stands.** A `done` or `cancel` on an item that already has
  one is ignored, so a late cancel cannot disown facts a done asserted.
- **A fact is true or not yet.** The first event that settles it keeps its
  provenance; later ones change nothing. No event makes a fact false.
- **`time:` facts are true by the clock**, at the reader's now, and never by
  assertion. A calendar day starts at the reader's local midnight; an RFC 3339
  instant is exact.
- **Unknown kinds are ignored**, as in weft.
- **A new wait ends the lease** and keeps the owner. A repeated wait does not,
  and neither does a wait on a fact that is already true.
- **An item with an unmet wait has no lease**, whatever the log says: a
  `lease.take` on a waiting item is recorded and has no effect while it waits.

### 3.1 Leases, liveness and wakes

None of this is stored; each read derives it at its own now.

- **TTL.** `$WEAVE_TTL`, else `ttl=` in the config, else 30m. It is the
  writer's: it sets the expiry a `lease.take` or `agent.seen` records, and the
  `ttl` an `item.add` records. No read uses the reader's TTL, so two readers
  of one log derive the same state.
- **Expiry.** A lease is live until its `expires`, extended by each
  `agent.seen` its holder wrote while it was still live: to the renewal's
  `at` plus the lease's own length (its `expires` minus its `at`, as taken or
  woken). The `expires` an `agent.seen` records is not used for this, so a
  lease taken with `--ttl 2m` stays a two-minute lease and one taken with
  `--ttl 2h` stays a two-hour one, whoever is configured how. A renewal
  written after expiry revives nothing. An expired lease leaves the item
  ready, owned by whoever held it.
- **Renewal.** Every `wv` command except `env` first checks whether the caller
  is due an `agent.seen`: a lease of theirs has less than five sixths of its
  own length left, or they are an agent that owns a waiting item and has
  written nothing for a sixth of that item's TTL (the shortest, if it owns
  several). Inside that window calls append nothing,
  however many. So a holder keeps its lease as long as it never goes more than
  five sixths of the lease's length between calls.
- **Live.** An agent is live at a moment if it wrote any event within one TTL
  before it, the TTL being the one on the item in question. The log is the
  only evidence; nothing asks the process table.
- **Wake (D6).** An item's wake time is the latest moment one of its waits
  stopped holding it: a fact it was already waiting on became true, a wait
  was declined, or a wait that was holding it was dropped with `wv unwait`. If nobody has taken or released the item
  since, and its owner is an agent that was live at the wake time, the item is
  *doing* for that owner, on a lease that runs one TTL (the item's) from the
  wake time and is renewed like any other. Otherwise it is ready. No event records a wake.
  A wait added on a fact that was already true never held the item up, so it
  does not wake anything. A person is never woken into a lease.

A woken lease has no event to carry an expiry, which is why `item.add`
records the registrant's `ttl` (whole seconds): the woken lease's length and
its liveness window both come from there. An `item.add` without one uses 30m.

`wv register --triage` writes its `item.add` and the triage `item.wait` as one
batch under `docs/EVENTS.md` §5.5 framing: the triage fact carries the item's
id, which is the hash of the `item.add`, so the wait cannot ride inside it, and
a write torn between the two would leave an untriaged item ready to be taken.

### 3.2 The GitHub adapter

A fact named `<ref>[@version]:<predicate>` is the adapter's when the ref is
`gh:owner/repo#N` or `pr:owner/repo#N` (either scheme, for an issue or a pull
request) and the predicate is one of:

| Predicate | True when | Dead when |
|---|---|---|
| `merged` | the pull request is merged | it closed without merging |
| `closed` | the issue or pull request is closed or merged | — |
| `approved` | the review decision is approved; where the repo requires no reviews and GitHub reports no decision, someone's latest review approves and nobody's requests changes | it closed without merging |
| `ci-green` | every reported check has finished and passed, and there is at least one | it closed without merging, with no checks |

Any other predicate under such a ref is a plain fact that someone asserts.

- **Version.** `@version` is a prefix of the pull request's head commit. If the
  head no longer starts with it, the fact is *dead*: it is about a commit that
  is no longer the pull request, and whoever waits on it wants a new fact for
  the new head. This is what turns a review loop into fresh facts instead of a
  cycle (D8).
- **Lazy.** Before any command except `env`, `wv` looks at the adapter's facts
  that some open item is waiting on and that were last looked at more than
  five minutes ago (`$WEAVE_OBSERVE_EVERY`: a duration, or `off`). A settled
  fact is nobody's wait and is never looked at again. `wv observe` looks now.
- **One call per issue or pull request**, however many of its facts are waited
  on. `merged` and `closed` alone use the issues endpoint; a version,
  `approved` or `ci-green` uses `gh pr view`.
- **The log grows only when upstream changes.** A look that says what the last
  one said appends nothing. When each fact was last looked at is kept in
  `<store>/observe-cache.json`, which is a cache: deleting it costs one look
  per fact.
- **Sticky.** A fact observed true stays true; an approval later dismissed does
  not take it back. A later look is never taken, so there is nothing to record.
- **Never an error on a read.** If `gh` is missing, logged out or refused, the
  facts stay "not yet", one line on stderr says they were not checked, and the
  failure counts as a look so the next read does not spawn `gh` again. Each
  `gh` call has eight seconds, and ahead of a command the first failure ends
  the pass. Only `wv observe` tries every one and reports a failure as an exit
  code (`7`); observations of the pull requests it did reach are still
  written, so `7` is the one nonzero exit that may have written something.
- **`approved` needs a review on GitHub.** A pull request reviewed only
  somewhere else, such as by an agent's local review, has no GitHub review and
  is never `approved`. Wait on a plain fact that reviewer asserts instead.
- **Facts only.** The adapter writes `fact.observe` and nothing else. It never
  creates, takes or closes an item.

A dead fact is listed by `wv orphans` unless an open item still makes it, with
what the adapter saw.

## 4. CLI

Flags may follow positionals. Reads take `--json`. Text output is coloured
only when stdout is a terminal: states, fact names, asks and ids. Piped or
captured output is the same bytes as before, and `--json` is never coloured.
`NO_COLOR` or `TERM=dumb` turns colour off; `WEAVE_COLOR=always` or `never`
overrides everything, which is how to keep colour through `| less -R`. Exit codes are weft's
(`docs/BUILD.md` §5): `1` usage, `2` not found, `4` ambiguous id prefix, `5`
rejected, `6` store error, `7` `gh` could not be asked (`wv observe` only;
§3.2). A nonzero exit wrote nothing.

```
wv register "<title>" [--wait fact[=ask]]... [--make fact]... [--for agent | --unowned]
                      [--triage] [--take] [--ns repo] [--workstream name]
wv wait <item> <fact> [--ask "<question>"]
wv done <item>
wv cancel <item>
wv assert <fact> [--for-user]
wv answer <fact> ["<text>"] [--no] [--for-user]
wv unwait <item> <fact>
wv take <item> [--ttl duration]
wv release <item>
wv next [--peek] [--ns repo] [--workstream name]
wv adopt <old-session-id>
wv mine
wv waiting [--on handle]
wv who <fact>
wv orphans
wv observe
wv board [--json | --lanes] [-o file] [--since duration]
wv board --serve [--addr host:port] [--since duration] [--answer [--whois LOGIN=HANDLE]...]
wv ls [--all] [--state s] [--ns repo]
wv show <item>
wv watch [--json] [--ns repo] [--initial | --since at] [--count n] [--timeout duration] [--every duration]
wv env
wv help agent
```

`wv watch` prints one line per item that changes, until stopped: a new item,
a change of state, owner or lease holder, a wait added or dropped, met, or
answered no. Each look folds the log again (every `--every`, two seconds by
default), so it also sees what changes with no write: a lease running out and a
`time:` fact coming due. A lease renewed is not a change. GitHub is looked at
as before any read, at most once per freshness window. `--json` prints an
object per line: `at`, `from` (empty for an item first seen), `to`,
`changes` (`new`, `state`, `owner`, `holder`, `waits`, `met`, `declined`), the
facts newly `met` and `declined`, and the `item` as `wv ls --json` prints it.
By default the first look is a baseline and prints nothing; `--initial` prints
every open item then, as new. `--since <at>` takes the baseline from the log as
it stood at that time instead (a little before it, so a change may repeat but
is never lost), which is how a run picks up where the last one's last line
left off. `--count n` stops after n lines and `--timeout` after a time, so
`wv watch --json --count 1 --timeout 10m --since <at>` waits for the next
change and no longer. A line's `at` is UTC with a nine-digit fraction, taken
before the look read the log. Watching counts as a call: it renews the
watcher's own leases, as any `wv` call does. A reader that stops reading should use `--count`: a
closed pipe is only noticed at the next line written, as with any command.

- `register` takes no lease unless `--take`, which cannot be combined with
  `--wait`, `--triage` or `--for`. The owner defaults to the registrant, so
  work deferred "until approval" comes back to whoever deferred it; `--for`
  names someone else. A bare item with no waits is ready.
- `answer` is `assert` that can say more. With text and no `--no` it asserts
  the fact and records the text as the answer. With `--no "<text>"` it
  **declines**: the fact stays not true, so nothing that checks the fact can
  take the decline for approval, and each item waiting on it stops waiting on
  it and wakes the usual way (§3.1) once nothing else holds it. The wait
  stays on the item, marked declined with the text; `wv ls` flags the item
  `!! declined`, and `wv mine` and `wv show` print the reason. The owner
  decides what happens next: cancel, ask again (`wv wait` on a declined fact
  reopens the question), or `unwait` it. A decline answers the waits open at
  that moment, so with none it writes nothing; declining a fact that is
  already true is refused (`5`); a later yes works normally. Who may answer a
  `user:` fact, and `--for-user`, are as for `assert` (D4).
- `unwait` drops one wait. Only the item's owner (for an unowned item, whoever
  registered it, or the session that adopted them) or a person may. If the wait
  was the last one holding the item, the item wakes the usual way. Dropping a
  wait the item does not have writes nothing. Swapping a wait is `unwait`
  then `wait`.
- `take` is refused (`5`) on a closed item, a waiting item, or one another
  actor is doing. Taking an item you already hold replaces the lease.
- `release` is for the holder; a person may release anyone's lease, which is
  how the operator routes work. Releasing an item nobody is doing writes
  nothing.
- `next` takes the first ready item whose repo and workstream both equal the
  caller's (an item with no workstream matches a caller with none). Items the
  caller last owned come first, then log order. With nothing to take it exits
  `0` with empty stdout (`null` under `--json`). `--peek` takes nothing.
- `adopt` takes an agent the log knows: its full actor exactly, or its id or
  a prefix of the id, whatever the harness. A whole id beats a longer id it
  prefixes, so the short name the views print always resolves; a full actor
  is never matched as a prefix. Like an item id, an unknown agent exits `2`
  and an ambiguous one `4`. It prints the adopted items with their open asks.
  Adopting an agent that owns nothing writes nothing. `register --for`
  resolves the same way, except that a person, or a full actor (with a colon)
  the log has not seen yet, is taken as given. A colon-less name the log has
  not seen exits `2`: it reads exactly like a mistyped short id.
- Text views print an agent as the first 8 characters of its id tagged with
  its harness (`3a9e35ae · claude`), whatever the harness; persons and
  adapters print whole. JSON always carries the full actor.
- `mine` lists the caller's open items: doing, then ready, then waiting, each
  waiting item with who can make each of its unmet facts true. It is where an
  agent sees that something woke.
- `waiting` lists the unmet `user:<handle>:` facts for the caller's handle
  (`--on` for another), with their waiters and asks. The order is by
  *releases* — the number of waiters for which the fact is the only unmet
  wait — then by the age of the oldest wait. A fact with many waiters that
  each wait on something else as well ranks below one that frees a single
  item, because answering it moves nothing yet.
- `who <fact>` prints who can make the fact true and who is waiting on it. The
  producers are derived at read time, in this order: the holder of each open
  item that makes the fact (whoever is doing it, else its last owner); the
  user, for a `user:` fact; the adapter, for a fact it watches (§3.2), with
  what it last saw and when; the clock, for a `time:` fact. For a
  fact that is already true it prints how it became true. A fact nothing has
  mentioned is not an error.
- `orphans` lists the unmet, waited-on facts with no producer at all. It is
  the guard against a waiter and a maker spelling one fact two ways.
- `board` writes the page to `$XDG_CACHE_HOME/weave/board.html` (`~/.cache`
  if unset) and prints the path; `-o` names another file, `-o -` prints the
  page. `--json` prints the snapshot instead (§5). `--lanes` writes the
  lanes page, to `lanes.html` beside it by default. `--serve` serves the
  lanes page live instead, until interrupted: `/` is the lanes page, `/plain`
  the tables, `/board.json` the snapshot. It listens on `--addr` (default
  `127.0.0.1:0`, a free port, printed), and on a loopback address answers
  only requests whose Host names this machine (`localhost`, `*.localhost`, a
  loopback IP). No request writes the log unless `--answer` is given. The snapshot is rebuilt on every
  request, since lease expiry and `time:` facts change state with nothing
  written; its ETag hashes everything but `at` and `since`, so a poll that
  finds nothing new gets `304`. The GitHub adapter looks on the server's own
  30-second tick (still at most once per freshness window per fact), never
  on a request, and records what changed as it does ahead of any command. The page is one file that
  loads nothing and can send nothing.
- `--answer` lets the served page answer: under each open wait on one of
  your own `user:` facts the panel offers a text box with yes and no, which
  are `wv answer <fact> "<text>"` and `wv answer <fact> --no "<text>"`. "You"
  is the server's actor, which must be a person (`user:<handle>`); it answers
  only `user:<handle>:…` facts, never on someone's behalf and never another
  kind of fact. It is refused on a non-loopback address, since anyone who
  could reach the port could answer as you, unless `--whois` says who each
  caller is (below). The Host check stops DNS
  rebinding but not a cross-site form post, so each run makes a random token
  that only the served page carries, and `POST /answer` takes it in a header,
  which a cross-site form cannot set, and also refuses a foreign `Origin`.
  The answering code is in the script only the server links in, so a board
  written to a file still sends nothing.
- `--whois LOGIN=HANDLE` (with `--answer`, repeatable) answers off loopback,
  on a Tailscale tailnet: `--addr` is the machine's tailnet IP. Each request
  is identified by asking tailscaled who is at its remote address
  (`tailscale whois --json`, cached a minute), so nothing the client sends
  names it; a request from `LOGIN` answers as `user:HANDLE`, only that
  person's own facts. Identity is per device: a device answers as its
  owner, so one that routes for others (a subnet router, an exit node) is
  refused, as are a tagged device, a login not given, and a failed lookup;
  they get a read-only page. The Host check here accepts only the listener's
  IP and this machine's full MagicDNS name (`tailscale status`), not a bare
  machine name, which a network's search domain could resolve elsewhere:
  open the board at `http://<machine>.<tailnet>.ts.net:<port>/` to answer. `tailscale serve` is not used:
  on macOS it can only proxy to localhost, and its identity headers would be
  trusted from anything else that reached the port.
- Subagents share their parent's session id, so `wv` cannot tell them apart;
  that they never take leases is a rule for the agent, not a check.
- `done` and `assert` print what they asserted and which items they woke.
- An item cannot `--make` a `user:` or `time:` fact.
- Asserting a fact that is already true, repeating a wait, and repeating a mark
  all exit `0` and append nothing.

Identity: the actor is `$WEAVE_ACTOR`, else `<harness>:<session id>` from the
first row of the detection table (`cmd/wv/actors.go`) whose variable is set —
one row today, `CLAUDE_CODE_SESSION_ID` → `claude` — else `actor=` in
`<store>/config`, else `user:<handle>`. A harness with no row sets
`WEAVE_ACTOR=<harness>:<session>`; a row is added only for a variable the
harness is known to set per session. `wv env` names the variable that matched. The handle is
`$WEAVE_HANDLE`, else `handle=` in the config, else `$USER`. The session comes
before the configured actor so that an operator's config does not relabel every
session on the machine as the operator. The repo is `--ns`, else `$WEAVE_NS`,
else weft's namespace resolution for the directory. `wv env` prints all of it
and the rule that chose each.

`notify=<command>` in `<store>/config` is run by `sh` once for each new wait on
a `user:` fact that is not yet true, after the write has committed. It gets
`WEAVE_NOTIFY_HANDLE`, `_FACT`, `_ASK`, `_ITEM`, `_TITLE` and `_HOLDER` in its
environment; nothing from the log is spliced into the command line. It has five
seconds, after which everything it started is killed; its output goes to stderr, and its failure is reported there without
changing the exit code. Unset by default. The caller's workstream is `--workstream`, else
`$WEAVE_WORKSTREAM`; `wv` never asks another tool for it.

## 5. The board snapshot

`wv board --json` prints one document: everything the board (D13) draws, at
one instant. `wv board` writes one HTML file with the same document inside it,
by replacing the single marker `/*BOARD_DATA*/null` in the embedded template
(`cmd/wv/board.html`, or `cmd/wv/lanes.html` under `--lanes`). The plain
page prints the snapshot as tables. The lanes page draws it as D13 describes, and
keeps the last snapshot it drew in the browser's `localStorage`: when the page
is written again and reloaded, it animates from that snapshot to the new one,
and replays settled facts newer than the old snapshot's `at`. Neither page
reads anything but the embedded document. Served by `--serve`, the lanes page
also links `live.js` (`cmd/wv/live.js`), which polls `board.json` every two
seconds and animates to each new snapshot; the templates themselves never
contain a request.

`version` is `1`. A field removed, renamed or changed in meaning bumps it; a
field added does not.

```
{ "version": 1,
  "at":    "<the reader's clock, read once for the whole snapshot>",
  "since": "<start of the window done and settled are drawn from>",
  "columns": [ { "fact", "since", "waiters": n, "releases": n,
                 "orphan": bool, "dead": bool, "detail"?: "<the adapter's last look>",
                 "producers": [ { "kind": "item|user|adapter|clock", "who", "item"? } ] } ],
  "lanes":   [ { "key", "waits": [fact], "items": [item] } ],
  "ready":   [ item ],
  "doing":   [ { "agent", "items": [item] } ],
  "done":    [ item ],
  "settled": [ { "fact", "at", "by", "source", "for_user"?, "item"?, "seen_by"?, "answer"? } ],
  "agents":  [ { "id", "kind": "agent|user|adapter|clock",
                 "last_seen"?, "live"?: bool, "doing": n, "ready": n, "waiting": n } ] }
```

An `item` is the object `wv ls --json` prints. Each of its `waits` carries
`met`, and a met wait carries `settled`: how the fact became true, with the
same `by`, `source`, `for_user`, `seen_by` and `answer` as below. A wait that
was answered "no" has `met: false` and `declined`: `by`, `at`, `source`,
`text`, and `for_user` if relayed. A declined wait is not holding the item,
so it is in no column and no lane's `key`; an open item that carries one was
**not** approved, and a page should say so. (An item's `makes`,
like `wv who --json`, keeps the recording actor in `by` and names the adapter
in `adapter`.) A page never has to
look a fact up in `settled[]` to draw a car's progress. An item being done
carries `lease`: `holder`, `expires`, `ttl_seconds` (the lease's length
as taken, the yardstick for how much is left) and `woken` when no event
recorded it. An open item with no live lease carries `lease_ended` if it was
ever held: `holder`, `how` (`expired`, `released`, or `waiting` when a wait
was added while it was held), `at`, and `by` for a release or a wait. A
release and a wait are events; an expiry is worked out at read time, the
same way for a taken lease and a woken one. A new lease clears it. `wv show`
prints it as a `lease` line.

- **`columns`** are the unmet facts some open item waits on, in the order they
  were first waited on. A met fact is not a column. `releases` is the number
  of waiters for which it is the only unmet wait. `orphan` is `wv orphans`'
  answer. `dead` means the adapter saw that the fact can no longer come true
  as named (§3.2), and `detail` is what it saw; a dead fact stays a column
  while something waits on it.
- **`lanes`** group the waiting items by their exact set of *unmet* waits, so
  an item moves lane as its facts land. `waits` is that set in column order,
  and `key` is those names joined by one space (a fact name holds no
  whitespace), stable for as long as the set is. Lanes with the most items
  come first; equal lanes keep the order their first item was registered in.
- **`ready`** is in log order. **`doing`** has one entry per holder, in the
  order of each holder's first item.
- **`done`** is the items marked done or cancelled inside the window, newest
  first. **`settled`** is the facts that became true inside it, newest first,
  including `time:` facts the clock passed. The window is the last 24 hours by
  the reader's clock; `--since <duration>` changes it.
- **Times.** `at`, `since`, `settled[].at`, `columns[].since` and
  `agents[].last_seen` are UTC with a nine-digit fraction, always. They keep
  the log's precision and compare correctly as strings, so a page can replay
  what settled after the previous snapshot's `at` without parsing a date. The
  times inside an `item` are the second-precision ones `wv ls --json` prints.
- **`settled[].by`** is who made the fact true, and always equals some
  `agents[].id`. For an observed fact it is `adapter:<name>` (`adapter:gh`),
  and `seen_by` is the actor that happened to be reading. For a `time:` fact
  it is `clock`. `for_user` marks a `user:` fact an agent relayed with
  `--for-user`: `by` is then the agent, never the user.
- **`agents`** is everyone the document names: each holder of an open item,
  each producer of a column, everyone in `settled[].by`, and each user a fact
  was relayed for. `kind` says which are sessions (`agent`), people (`user`),
  an adapter, or the clock; they sort in that order, then by id. `live` is
  whether the actor wrote within the longest `ttl` among its open items (30
  minutes if it has none) or holds a live lease, and is absent, with
  `last_seen`, for the adapter
  and the clock. The counts are of the open items it holds, by state.
- Item ids, fact names and agent ids are stable across snapshots. Two
  snapshots of one log at one instant are byte-identical, whoever reads them:
  nothing in the document depends on the reader's configuration.
