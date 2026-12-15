# ADR-0014: A compacted changelog is the fourth answer to "who has to agree on it?"

- **Status:** accepted
- **Authority:** `internal/usage`
- **Enforced-by:**
  - `internal/usage.TestAReplayOfTheCompactedLogHoldsWhatItsFollowerHolds`, which holds the one order a replay relies on: each subject's newest message replaces what the subject held, wherever a republish left it, so a node replaying the compacted log lands what a node that followed it holds
  - `internal/statelog.TestACompactedDomainStepsOverHolesAndSupersedesItsDeferrals`, which holds the framework's half: a compacted replay steps over the holes a republish leaves, and keys what it defers on the subject
- **Cost-when-tried:** the three-answer rule was applied to a seat's memory and returned the wrong answer. Its stated test — "would a peer reading this change any answer?" — was answered *no*, because a seat's memory is read by the node running that seat. The node running that seat CHANGES: placement converges in both directions, so a seat moves on a node joining, leaving, draining or upgrading, and its rows do not move with it. The seat kept working, silently having forgotten everything it learned somewhere else, and on a node that died, forgotten it permanently.
- **Tag-status:** unreleased

## The decision

ADR-0003 asks every piece of state "who has to agree on it?" and names three
answers: *this node alone* is the node's own database; *every node, identically,
derived from an ordered log* is the replicated estate; *the whole company, now*
is the coordination store.

There is a fourth, and this record names it so nobody has to rediscover it by
picking one of the three wrongly. **"One writer's current value, replayed where
it is read"** is a COMPACTED CHANGELOG: one subject per object, one writer per
subject, on a stream retaining exactly one message per subject, replayed into
the database of every node that reads it. Each data node's day (`usage`, its
one writer the node the day belongs to; ADR-0020) and the vectors search ranks
pages and work items by (`search`, its one writer the fleet's embedding duty)
are this answer.

It is a distinct answer, not a variant of the ordered-log one, and the
difference is what a reader has to know:

| | ordered log (ADR-0002) | compacted changelog |
|---|---|---|
| The stream holds | every record, in order | the current value of each subject |
| A new node | replays every record from a checkpoint | replays each subject's newest message |
| Ordering | strict, and an applier depends on it | none among subjects that a republish leaves standing, and nothing may depend on one |

The ordering row says what compaction takes away, not that the stream keeps no
order at all. A subject published again moves past every subject published
after it, so no order among subjects survives, and nothing may rely on one. The
stream still numbers each message as it acknowledges it, and that is the one
order a replay relies on: a subject's newer message lies past its older one, so
an apply REPLACES the subject's rows and refuses a message older than the one
they came from. A node that replayed the compacted stream then holds exactly
what a node that followed it holds.

## Why the obvious alternative is wrong

Each of the three existing answers was considered and each is worse for this
state.

**The node's own database alone** is the bug above: whatever reads the value
on another node, or on the next node to hold the work, never sees it.

**A strict ordered log** would keep every superseded value of every object, so
a joining node could not serve until it had applied every value ever written,
and the log would grow for ever with values that only ever matter in their
latest form. The whole content of this state is "the current value", which is
precisely what compaction is.

**Coordination** is sized for what the whole company must agree on NOW, and
retention there is a bucket's age. This state is read long after it is written,
and its retention is the value's own.

## What this does not decide

It does not make the compacted changelog a general-purpose fourth estate.
Everything on it shares two properties — one writer per subject, and the
current value is the whole value, so losing an intermediate one costs nothing —
and state without both belongs in one of ADR-0003's three.

It does not change ADR-0002. A compacted domain is still the state-log
framework's: the framework applies it into the replicated estate, declaring
`ReplayCompacted` so its loop steps over holes rather than stalling on them.
