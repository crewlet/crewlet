# ADR-3487: A node whose engine can't run tells the fleet itself

- **Status:** accepted
- **Authority:** `internal/engine`
- **Enforced-by:**
  - `internal/engine.TestANodeWhoseEngineCannotRunIsAway`
  - `internal/engine.TestTheLastWordOfANodeWhoseEngineFailed`
  - `internal/engine.TestANodeThatRunsElsewhereIsNotSaidToHaveFailed`
  - `internal/engine.TestAFailedNodeGoesByTheFleetsClock`
  - `internal/queue/jetstream.TestAGuestIsNoPeer`
  - `internal/queue/jetstream/jetstreamtest.TestGuestsLowerNoQuorum`
  - `internal/queue/jetstream/jetstreamtest.TestANodeWhoseEngineIsDownReachesTheFleetAsAGuest`
  - `cmd/crewlet.TestTheFleetHearsFromWhatStandsInForAnEngine`
  - `internal/e2e.TestAFleetOfThree`
- **Measured:** three servers of a release build on linux/amd64. One whose start fails was said to be failing by another 0.2 s after it was started. What stands in for its engine holds 13 to 14 MiB of anonymous memory, and 12 over a leaf's link.
- **Tag-status:** unreleased

## The decision

While a node's engine can't run, the process that stands in for it
([ADR-3451](3451-a-node-whose-engine-cannot-run-says-so-and-tries-again.md)) keeps
the node on the fleet's record of the nodes away
([ADR-3395](3395-a-node-restarts-when-the-fleet-can-spare-it.md)): that its engine
failed, why, how often, and when it is tried again. So every other node can say it,
and none is restarted meanwhile. An engine with nothing beside it says it once, as
it ends.

It reaches the record as a guest of the fleet's broker, with the node's own keys and
over the way that the node's own file gives. For a member of the cluster that is a
server in it that runs no JetStream. The guest has a JetStream domain of its own: a
member that starts counts every server of its own domain, and with guests among them
a minority would take itself for a majority. No node counts it as a peer, and it
takes nothing that the engine's next start needs, the node's name included.

It says nothing of a node that another process answers for, by a presence or by an
entry of its own that stands: a node moved to another machine runs there.

It goes by the clock of the record's own store. The node's own may be what the engine
fails at, and the data nodes' median
([ADR-0201](0201-every-node-reads-its-clock-against-the-data-nodes-and-knows-how-far-it-can-trust-it.md))
takes a history that a process here for some minutes doesn't have.

## Why the obvious alternatives are wrong

**The other nodes asking at its address** takes a way to it that nodes don't have
otherwise: they share a broker, and no network on which each reaches every other's
API. And that address tells why to the node's own tokens alone.

**A presence of the process that stands in** would have the fleet take the node for a
live one, place seats on it and wait for its duties.

**A connection to a member's broker** would do with less than a server. No member
takes one from another machine, though, and a port opened for the day an engine fails
is open on every other day.

**The node's own member, without the rest of the engine**, would recover gigabytes to
write one line, and hold the store and the ports that the next start needs. And it is
often what can't start.

**Its absence** says that something is wrong, and not whether the machine is gone or
somebody left a line of a file half edited.

## What this does not decide

How a person has such a node tried at once, or stops it. Who is told of it without
asking.
