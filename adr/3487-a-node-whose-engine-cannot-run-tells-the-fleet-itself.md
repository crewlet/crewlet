# ADR-3487: A node whose engine can't run tells the fleet itself

- **Status:** accepted
- **Authority:** `internal/engine`
- **Enforced-by:**
  - `internal/engine.TestANodeWhoseEngineCannotRunIsAway`
  - `internal/engine.TestTheLastWordOfANodeWhoseEngineFailed`
  - `internal/engine.TestANodeThatRunsElsewhereIsNotSaidToHaveFailed`
  - `internal/engine.TestWhatTheProcessBeforeItLeftIsNobodys`
  - `internal/engine.TestAFailedNodeGoesByTheFleetsClock`
  - `internal/queue/jetstream.TestAGuestIsNoPeer`
  - `internal/queue/jetstream/jetstreamtest.TestGuestsLowerNoQuorum`
  - `internal/queue/jetstream/jetstreamtest.TestANodeWhoseEngineIsDownReachesTheFleetAsAGuest`
  - `cmd/crewlet.TestTheFleetHearsFromWhatStandsInForAnEngine`
  - `internal/e2e.TestAFleetOfThree`
  - `internal/engine.TestAFailedNodeIsStartedByWhoeverAsks`
  - `internal/engine.TestAFailedNodeTakesOrdersForAsLongAsItAnswersForItself`
  - `internal/api.TestNobodyElseHasAFailedNodeStarted`
  - `internal/engine.TestANodeTakesAnOrderByWhatItIsDoing`
  - `internal/engine.TestAFailedNodeIsStartedWithTheChangeAtOnce`
  - `internal/engine.TestWhatHoldsUpAChangeOfADownNode`
  - `cmd/crewlet.TestANodeThatIsDownIsChangedAtTheTerminal`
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

It takes one order meanwhile, to start: whoever has put right what the engine
failed at has the next one started at once. Another node passes it on as it does
to one that runs, or an administrator of the node's own gives it at the node's
address. Nothing is judged first. The node is down already, so nobody has to spare
it, and the start itself says what is still wrong. It comes back in the mode it was
last asked for unless the order names another, and once the order is taken the
record says that the node restarts, and no longer what its last engine failed at.

An engine that runs, or is starting already, does nothing for that order, and says
so. Whoever gives it has read that the node is down, on a screen or in a terminal
that may be minutes old, and the engine is tried again by itself all the while. A
failed node takes a restart too, since what it asks for ends in the same start, and a
stop, after which it is tried no more ([ADR-3625](3625-a-stopped-node-stays-down-until-somebody-starts-it.md)).

It takes a change of the node's settings file too, since a setting is often what the engine
fails at, and has the next one started with that at once. This it judges, as an engine does,
because the file is written before anything is tried: by the rules, and by a check of the start
itself. What only an engine knows is left out: every role counts as one that the company needs,
and what the broker has reserved on the node's disk is for the start to say.

It reaches the record as a guest of the fleet's broker, with the node's own keys and
over the way that the node's own file gives. For a member of the cluster that is a
server in it that runs no JetStream. The guest has a JetStream domain of its own: a
member that starts counts every server of its own domain, and with guests among them
a minority would take itself for a majority. No node counts it as a peer, and it
takes nothing that the engine's next start needs, the node's name included.

It says nothing of a node that another process answers for, by a presence or by an
entry of its own that stands: a node moved to another machine runs there. What the
process it follows left is nobody's, since the parent of both saw that one end.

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

**A restart, and no order of its own**, would do with one verb less. Given a moment
after the engine came back by itself, though, it takes down a node that works, for
somebody who only wanted it to run.

**Trying again as soon as the node's file changes** would start an engine on a file
somebody has half written, and never where a disk or a key was what was wrong.

## What this does not decide

How a person stops such a node. When it raises an alarm:
[ADR-3582](3582-a-node-that-should-run-is-judged-by-what-the-stores-keep-of-it.md).
