# ADR-3385: A node's engine runs below a small parent process

- **Status:** accepted
- **Authority:** `internal/engineparent`
- **Enforced-by:**
  - `internal/engineparent.TestANodeEndsAsItsEngineDid`
  - `internal/engineparent.TestAStopReachesTheEngineOnceAndIsWaitedFor`
  - `internal/engineparent.TestAnEngineWhoseParentDiesStops`
  - `internal/engineparent.TestAnEngineThatAskedIsStartedAgain`
  - `internal/engineparent.TestAnEngineSaysWhatTheNextIsStartedWith`
  - `cmd/crewlet.TestARunDrainsTheEngineBelowIt`
- **Measured:** a release build on linux/amd64. The parent holds 8.4 to 8.7 MiB of anonymous memory over three runs. An engine whose parent was killed had drained and ended 598 ms later.
- **Tag-status:** unreleased

## The decision

`crewlet run` is two processes: a small parent, and the engine it starts and
stays beside. The parent is there for what an engine can't do for itself, which
is anything that has to happen while no engine runs.

Two pipes tie them. The engine runs for as long as its parent holds the first,
and says on the second what it needs of its parent. A node ends as its engine
ended.

An engine that is to be started again says what with. It alone knows which of
its flags were meant for one start: `-import-company` given again by a restart
would put an old file back over the company.

Where something else already starts the engine again whenever it ends, the
engine runs alone, as `crewlet engine`. On Kubernetes that is the kubelet.

It costs each node one more process of the program it already has, whose memory
is a line of the node's budget.

## Why the obvious alternatives are wrong

**The engine replacing itself in place** (`exec`) needs no second process. Once
the new program has taken the old one's place, though, nothing is left that
could say why it doesn't start or put the old one back.

**Leaving a restart to what runs the node** is right on Kubernetes, and is what
a node does there. Elsewhere it restarts more than the engine, the runs in
`direct` boxes with it. It also takes a setting only the operator can make: a
unit with `Restart=on-failure` doesn't start an engine again that ended well,
and a node started by hand has nobody.

**Passing signals on** is how most parents stop their child. systemd signals
every process of a unit, though, and a terminal every process in front of it, so
the engine would hear one stop twice, and a second one ends it at once.

**Starting a crashed engine again** is what most supervisors are for. Whoever
runs the node does that already, with limits of its own, and what a crash leaves
behind goes only with the container or the unit.

**A supervisor of its own**, a second binary, is one more thing to install and
update, and which release of it runs which engine is one more thing to get
wrong.

**Working out from its surroundings whether a node needs a parent** would guess
wrong for a pod nobody restarts, or a unit that does, and tell nobody. It is a
command.

## What this does not decide

What asks for a restart, and who may. What a node does while its engine can't
start ([ADR-3451](3451-a-node-whose-engine-cannot-run-says-so-and-tries-again.md)).
How a release is replaced.
