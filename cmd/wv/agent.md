# weave, for agents

Paste this into your agent's instructions file (`CLAUDE.md`, `AGENTS.md`, …),
or load it as a skill.
`wv help agent` prints it, so it ships with the binary.

`wv` keeps **items**: things that need doing, each owned by one agent or
person at a time. An item can **wait on facts** and can **make facts**. A fact
is a plain string that is either true or not yet. One store for everyone on
this machine, no daemon, no server.

Its job is to make sure nothing you put off is forgotten, and that nobody
polls: when the fact you were waiting for lands, the item comes back to you.

## The one rule

**When you defer something, or discover something that needs doing, register
it.** Deferring "until the user approves", "until that PR merges" or "until
Friday" without an item is how work is lost when your session ends.

```
wv register "push the release branch" --wait user:alex:approve-push="ok to push release-2?"
wv register "announce the release" --wait pr:acme/api#212:merged
wv register "revisit the cache size" --wait time:2026-06-01
wv register "what is this flaky test about?" --triage
wv register "write the migration" --make migration:written --take
```

`--wait fact=question` attaches the question to the wait, so whoever can answer
sees what you are asking. `--triage` is for things you found but cannot place:
it waits on the operator saying what it is. `--take` starts you on it now.
`--for <agent>` registers it for someone else: a full actor, or the start of
a session id the log already knows.

To queue work for another agent, register it `--unowned`, waiting on what that
agent will make:

```
wv register "deploy once the build is in" --wait thing:built --unowned
```

An item you own wakes back to you when its waits land, so queuing it as yours
hands the follow-up to yourself. An unowned item goes to ready instead, and the
agent that takes it (`wv next` or `wv take`) becomes its owner. Until then
`wv mine` lists it as queued by you, its waits are yours to drop, and
`wv adopt` carries it to your next session.

## Fact names

| Shape | Example | Who makes it true |
|---|---|---|
| `user:<handle>:<what>` | `user:alex:approve-push` | that person, with `wv answer` |
| `time:<date or timestamp>` | `time:2026-06-01` | the clock; nobody asserts it |
| `<ref>:<predicate>` on a GitHub ref | `pr:acme/api#212:merged` | `wv`, by looking at GitHub |
| anything else | `migration:written` | the item that `--make`s it, when it is done |

GitHub predicates are `merged`, `closed`, `approved` and `ci-green`, on
`gh:owner/repo#N` or `pr:owner/repo#N`. `pr:acme/api#212@a1b2c3:ci-green` pins
the fact to a head commit: push again and that fact is dead, and you want a new
one for the new head. `approved` needs a review *on GitHub*; a review done
anywhere else never makes it true.

Spell a fact exactly as its maker does. `wv orphans` lists the facts someone
waits on that nobody can make true, which is what a typo looks like.

## Start of a session

```
wv mine                      # what you are doing, what is ready for you, what you wait on
wv next                      # take the next ready item in your repo and workstream
wv next --peek               # look without taking
wv adopt <old-session-id>    # take over what an earlier session of yours owned
```

`wv mine` is where you see that something woke: an item you were waiting on
moves to *doing* or *ready* when its last fact lands. `wv next` only offers
items in your own repo and workstream. With nothing to take it prints nothing
and exits 0.

## Working an item

```
wv take <id>                 # start doing a ready item
wv take <id> --ttl 2h        # for a long job
wv wait <id> user:alex:pick-a-name --ask "foo or bar?"   # now it waits; your lease ends
wv release <id>              # stop without finishing; it goes back to ready
wv done <id>                 # finished: asserts every fact the item makes
wv cancel <id>               # not doing it after all; asserts nothing
```

Doing an item is a **lease**, and the default is short: 30 minutes. Every
`wv` command you run renews it for its own length again, so an agent that
keeps calling `wv` keeps its items; one that dies, or goes half an hour
without a `wv` call, loses them to *ready*, where someone else can pick them
up. For a long job with no reason to call `wv` along the way, take it for
longer: `wv take <id> --ttl 2h`. Nothing locks.

**A `time:` wait runs nothing.** When the time comes the item becomes ready,
or comes back to you if you are live, and that is all. Nothing executes at
that time; someone still has to see the item and do it.

To stop waiting on something, or wait on something else instead:

```
wv unwait <id> user:alex:pick-a-name                     # withdraw the question
wv wait <id> time:2026-06-01                             # and wait on a date instead
```

`wv unwait` drops one wait; if it was the last thing holding the item, the
item wakes. Only the item's owner or a person may drop its waits.

`wv done` is how you assert your own work: the facts the item makes become
true and everything waiting on them wakes. Use `wv assert <fact>` only for a
fact no item makes.

**Subagents never take leases.** A subagent shares its parent's session id, so
`wv` cannot tell the two apart. The parent takes, releases and finishes items.

## Answers: yes, yes with words, and no

A fact you wait on is a question, and it can come back three ways. `wv mine`
and `wv show <id>` print the answer under the item.

```
wv answer user:alex:pick-a-name "bar, and rename the flag too"   # yes, with what was said
wv answer user:alex:approve-push --no "not until the audit is done"   # no, with why
wv assert user:alex:approve-push                                 # a bare yes
```

- **Yes** makes the fact true, and your item wakes. If words came with it,
  read them: they are part of the answer.
- **No** (`--no`) is a **decline**. The fact is **not** true and your item
  wakes anyway, marked `!! declined`, with the reason. **A woken item with a
  declined wait was not approved. Do not do the thing you asked about.** Read
  the reason and decide: `wv cancel <id>`, ask again with
  `wv wait <id> <fact> --ask "..."`, or `wv unwait` it and wait on something
  else.

## Facts that belong to a person

A `user:<handle>:` fact is that person's to answer. You may not answer one to
unblock yourself.

```
wv assert user:alex:approve-push --for-user
```

**Use `--for-user` only when the user, in this conversation, told you to assert
that fact. Never use it to unblock your own work.** It is recorded as your
relay, not as their approval, and it is shown that way everywhere the fact
appears. Without the flag, the assertion is refused. The same holds for
`wv answer`, yes or no.

## Seeing the whole picture

```
wv ls                        # open items and their state
wv ls --all --state done     # closed ones too
wv ls --ns acme/api          # one repo
wv show <id>                 # one item: its waits, asks and what it makes
wv who pr:acme/api#212:merged    # who can make this true, and who is waiting
wv waiting                   # for a person: what is waiting on you, most-releasing first
wv waiting --on alex
wv orphans                   # waited-on facts nobody can make true
wv observe                   # check GitHub now instead of within five minutes
wv board                     # write the board as one static page; prints its path
wv board --json              # the same snapshot as data
wv env                       # which store, actor, handle and repo you are, and why
```

States are derived, never stored: **done** / **cancelled** if marked, else
**waiting** if any wait is unmet, else **doing** if someone holds a live lease,
else **ready**.

Every read takes `--json`. Flags may follow positionals. An id may be any
unambiguous prefix.

## Coordinating other agents

A coordinator does little of the work itself: it keeps the user informed and
hands work to other agents. Everything above serves it as well.

- **Read the state** with `wv board --json`, one snapshot of every item with
  its derived state and waits (its shape is in `docs/WEAVE.md` §5), or with
  any read's `--json`. A served board (`wv board --serve`) answers
  `GET /board.json`, and with the last `ETag` as `If-None-Match` it answers
  304 until something moves, so polling it is cheap.
- **Hand out work** with `--unowned`: whoever takes it becomes its owner.
  `wv next` offers an item only to agents in the same repo and workstream,
  so give both: `--ns <repo> --workstream <name>`, since a coordinator
  running in another checkout would otherwise file it under its own repo,
  where no worker looks. `--for <agent>` names one agent instead, but
  a session id changes every launch, so prefer a workstream for standing
  workers. Order steps by facts: a later item waits on what an earlier one
  `--make`s.
- **Ask the user** by waiting on `user:<handle>:<what>="question?"`. It
  reaches them wherever they answer, and the answer comes back on the item:
  yes, yes with words, or no.
- **Follow changes** with `wv watch --json`: one line per item that
  changes, with its state before and after, the facts that just landed or
  were declined, and the item itself. It also catches what changes with no
  write, a lease running out or a `time:` fact coming due, which watching the
  log would miss. `wv watch --json --count 1 --timeout 10m` waits for the
  next change, or ten minutes, and returns. Run it again with
  `--since <at>`, the `at` of the last line you got, or a change that lands
  in between is never reported. Watching renews your own leases.

A coordinator never takes a lease for another agent: a lease belongs to
whoever runs `wv take`, and dies with that session.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | success, including "nothing to do" |
| 1 | usage error |
| 2 | no such item |
| 4 | the id prefix is ambiguous |
| 5 | rejected: the state does not allow it (taking a waiting item, asserting someone else's fact) |
| 6 | the store could not be read or written |
| 7 | GitHub could not be asked (`wv observe` only) |

A nonzero exit wrote nothing, except 7, which may have recorded the pull
requests it did reach. Repeating a wait, a mark or an assertion is exit 0 and
writes nothing, so a script can be re-run.

## Who you are

`wv env` prints it. An agent's actor is `<harness>:<session id>`, a person's
`user:<handle>`. `wv` recognizes some harnesses by their environment (inside
Claude Code you are `claude:<session id>`); in any other, set
`WEAVE_ACTOR=<harness>:<session id>` once. Text output shortens an agent to
the start of its id and its harness (`3a9e35ae · claude`), and that short id
is what `wv adopt` and `--for` accept. Set `WEAVE_ACTOR`, `WEAVE_HANDLE`, `WEAVE_NS` or
`WEAVE_WORKSTREAM` to override; `--ns` and `--workstream` do the same for one
command. The store is `$WEAVE_HOME`, by default `~/.weave`. It is not weft's
store, and `wv` never writes there.
