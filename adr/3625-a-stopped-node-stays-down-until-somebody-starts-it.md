# ADR-3625: A stopped node stays down until somebody starts it

- **Status:** accepted
- **Authority:** `internal/engine`
- **Enforced-by:**
  - `internal/engine.TestANodeTakesAnOrderByWhatItIsDoing`
  - `internal/engine.TestTheCompanyGoesOnWithoutANodeWhereOthersDoItsWork`
  - `internal/engine.TestANodeThatStaysDownLeavesNothingInTooFewCopies`
  - `internal/engine.TestABrokerOfTwoMembersSparesNeitherForAStop`
  - `internal/engine.TestWhatIsInItsBoxesHoldsANodeThatStops`
  - `internal/engine.TestOnlyANodeThatIsNotToWaitLeavesItsBoxesUnread`
  - `internal/engine.TestWhoKeepsTheSeatsOfItsAgents`
  - `internal/engine.TestARunKeepsItsToolsWhileItsNodeGoesDown`
  - `internal/engine.TestANodeThatStopsServesABoxUntilItsRunsResultIsKept`
  - `internal/engine.TestWhatIsLeftOfANodeThatSomebodyStopped`
  - `internal/engine.TestAStoppedNodeSaysSoForAsLongAsSomethingAnswersForIt`
  - `internal/engine.TestAStoppedNodeIsStartedByWhoeverAsks`
  - `internal/engine.TestAStoppedNodeWhoseMachineStopsToo`
  - `internal/engine.TestWhoShouldRunAndDoesNot`
  - `internal/coord.TestAStoppedNodeHoldsNobodyUp`
  - `internal/coord.TestTheRecordHasARoomForThoseThatGoAndOneForTheStopped`
  - `internal/engineparent.TestANodeThatWasStoppedStaysDownUntilSomebodyHasItStarted`
  - `internal/engineparent.TestAStoppedNodeAlwaysHasACaretaker`
  - `internal/sandbox.TestAJobItsNodesStopCutIsCarriedOn`
  - `internal/sandbox.TestAFinishedJobOutlivesTheNodeItRanOn`
  - `internal/sandbox.TestAFinishedJobNobodyCameForOutlivesItsNode`
  - `internal/sandbox.TestWhatAJobCameToHoldsItsNodeUntilItIsKept`
  - `internal/api.TestWhoStoppedANodeIsToldToItsOwnAdminsAlone`
  - `cmd/crewlet.TestAStoppedNodeStaysDownUntilItIsStarted`
  - `internal/engine.TestAStoppedNodeTriesItsChangesOnceItIsStarted`
  - `internal/engine.TestWhoeverStartsTheLastCopiesIsToldOnceMore`
- **Measured:** three servers of a release build on linux/amd64, with twelve agents. Each of nine stops was done 2.1 s after the order, and each start after 4.1 s. An agent that changed hands at a stop was without a server for 0.7 s at the median and 4.8 s at most. After twelve minutes what stands in for a stopped engine held 21 MiB of anonymous memory, where the engine had held 168.
- **Tag-status:** unreleased

## The decision

A person stops any node through any other, and starts it again the same way. It goes as
one that restarts does, once the fleet can spare it
([ADR-3395](3395-a-node-restarts-when-the-fleet-can-spare-it.md)). Its engine then stays
ended, and its parent runs on: the small process that answers for a node whose engine
failed ([ADR-3451](3451-a-node-whose-engine-cannot-run-says-so-and-tries-again.md)) answers
for this one, at its own address and on the fleet's record, and takes the order to start.

So only a node with such a parent is stopped. Where something else always starts the engine
again, the order is refused whatever else holds, and says where to stop that node.

**A node that isn't back in seconds leaves nothing that only it can do.** A restart needs
none of this, since it leaves its agents' jobs at work for the engine that follows.

- It doesn't go while the company needs a role of its that no other node at work has, or
  while the broker keeps something in one copy or two, of which it holds one. ADR-3395 lets a
  restart stop that for its seconds. A person may force either.
- It waits for the jobs in its boxes, which it alone drives
  ([ADR-0065](0065-a-local-box-is-driven-by-the-node-that-launched-it.md)), and until the
  result of each is kept on its run's record, by whoever holds the agent's seat now, or by the
  node itself while that agent may start no turn. Where no other node may take that seat, a job
  that is over is read once the node is started, and nobody writes it off meanwhile. Told not
  to wait, the node cuts its jobs: each cut is on the run's row before the job is ended, so its
  round is carried on elsewhere once.
- Until then it keeps the seat of an agent whose job works there and which no other node
  would start, since a job's tools are served by the holder of its agent's seat. A drained
  node does too, for as long as it stays up.

**A stop goes where a restart would cost the last whole copy** of a stream that the node's
broker no longer writes ([ADR-3395](3395-a-node-restarts-when-the-fleet-can-spare-it.md)):
nothing starts that copy again before somebody starts the node, and its store can be copied
first. What the start can cost is on the node's entry, in the answer to whoever stops it, and
once more in the answer to whoever starts it. They have decided, so the start isn't refused.

**A stopped node is gone for whatever the company decides, but for the alarms.** It holds no
other node up, and can be evicted, or removed from the broker, at once. Nobody is told that
it is missing, because somebody meant it. What answers for it renews its entry, which the
record keeps for 30 days past the last word: after that it is a node that should run and
doesn't ([ADR-3582](3582-a-node-that-should-run-is-judged-by-what-the-stores-keep-of-it.md)).
The record has a room of its own for the stopped, so a fleet that is mostly off for the
night can still restart the rest.

A stop lasts as long as the parent does. Whoever starts the node's service, or its machine,
starts the node. A change of its settings doesn't: that is made at once, and its next start
tries it ([ADR-3714](3714-a-node-keeps-changed-settings-only-once-it-is-at-work-with-them.md)).

## Why the obvious alternatives are wrong

**Ending the parent too** is what the machine's own stop does. Nothing is left there to take
the order to start, so the way back is an account on the machine.

**Telling what runs the node to stop it** needs such an account too, and another way to say
it for each of systemd, a container runtime and a cloud.

**Keeping the stop on the node's disk**, for the next start to read, has a node that somebody
starts at its machine not run, and nothing there say why.

**Leaving the jobs at work**, as a restart does, is right only for a node that is back in
seconds. Nobody would drive them, and once the host grace is over each would be done again
beside the one still working.

**Cutting them at once** throws away what an hour's wait saves. Whoever can't wait says so.

**Waiting for the jobs and no more** loses what a job did in its last minutes: nobody can
read a box whose node is down.

**Giving the seats back as every drain did** leaves a job without its tools wherever no other
node takes the seat, which on a company's only node is all of them.

## What this does not decide

How what an agent left uncommitted in a box there reaches another node. It stays on the
machine. A node that is drained first hands the box over once its conversation goes on
elsewhere ([ADR-0204](0204-a-conversations-box-outlives-its-turn.md)).
