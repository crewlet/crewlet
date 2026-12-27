# ADR-0201: Every node reads its clock against the data nodes' and knows how far it can trust it

- **Status:** accepted
- **Authority:** `docs/guides/deployment.md`
- **Enforced-by:**
  - `internal/engine.TestANodeWithoutDataIsMeasuredAgainstTheDataNodes`
  - `internal/engine.TestAStoreClockJumpWidensTheBoundByTheJump`
  - `internal/engine.TestARowOutsideThisNodesHistoryIsNotCounted`
  - `internal/engine.TestAnEmptyHistoryReportsUnmeasured`
  - `internal/engine.TestAClockBeatThatCannotReachTheRegisterIsAMiss`
  - `internal/statelog.TestEveryLocalRuleFiresFromTheNodesOwnMeasuresAlone`
- **Tag-status:** unreleased

## The decision

**Every node's clock is measured, whatever its roles.** A data node is
measured off the positions row its heartbeat writes, as before. A node
without `data` writes a **clock row** (`coord.NodeClock`, class `clock`) to
the same positions register every `statelog.PositionHeartbeat`, so the one
stream leader that stamps the data nodes' rows stamps it too; a bucket of its
own would elect its own leader, and an offset taken against another member's
clock is off by the two members' disagreement. Its row never joins the
fleet's median, which stays the data nodes' alone, so no number of such nodes
outvotes the nodes holding the estate. It raises `clock_skew` about its own
clock as a local alarm and leaves the broker member's half to the data nodes.

**Fleet time carries the most it can err by, or says it is unknown.** Each
node keeps its offset from the fleet's clock (`fleetClock.Offset`, `Now`) with
a bound `within`: the largest stamp-to-ack of the rows counted (each row is
stamped just before its put, and carries its writer's previous stamp-to-ack,
`AckWithin`), plus the largest drift of the store's clock against this node's
monotonic clock across its own rows in the freshness window, plus its own
largest stamp-to-ack there. A data row stored before the oldest of those own
rows, or carrying no stamp-to-ack, is not counted. With fewer than two own
rows read back, or no counted row, the offset is **unmeasured** (`ok` false),
never a smaller number; a caller then falls back to its own clock with twice
`objstore.AssumedClockSkew`.

**The premise.** A store-clock change undone entirely between two of this
node's own rows (leader L to M and back inside one beat) leaves no drift
reading, and a data row M stored meanwhile is off by the two members'
disagreement, unseen. Elections take seconds, so two inside one ten-second
beat are rare, and this is accepted. What reports members that disagree is
`clock_skew`'s broker half, past the hour.

**A clock row has no age and is never removed**, as a positions row or a
capture stamp record is not: one stored outside the freshness window counts
for nothing in the measure, and still says when an engine last ran there
([ADR-0065](0065-a-local-box-is-driven-by-the-node-that-launched-it.md)). Their number is bounded by the node ids a fleet has ever run,
which is why a node id is stable per process (a StatefulSet pod's name,
never a Deployment's).

## Why not

- **Measure a node without `data` against the member alone**: the member's
  drift reads as the node's own, which is what the median exists to prevent.
- **Let every node join the median**: a fleet of many seat nodes on one
  drifting host image would move the fleet's clock off the nodes whose clocks
  the deletion rules rest on.
- **Report a small `within` when the history is short**: a caller would trust
  a bound nothing measured.
