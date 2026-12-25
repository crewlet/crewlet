# ADR-3582: A node that should run is judged by what the stores keep of it

- **Status:** accepted
- **Authority:** `internal/engine`
- **Enforced-by:**
  - `internal/engine.TestWhoShouldRunAndDoesNot`
  - `internal/engine.TestNobodyIsJudgedByAPart`
  - `internal/engine.TestForHowLongAnybodyWasHeard`
  - `internal/engine.TestAReportJudgesTheOtherNodes`
  - `internal/engine.TestANodeIsGoneWhenItsReturnIsOverdue`
  - `internal/engine.TestEachStartCountsTheOneKilledBeforeIt`
  - `internal/engine.TestAFirstStartCountsNone`
  - `internal/engine.TestANodeThatStartedIsOneThatHasRun`
  - `internal/engine.TestWhatStandsInCountsOnFromTheRecord`
  - `internal/engine.TestAnEngineIsTheProcessItIsTold`
  - `internal/coord.TestAFailureFollowsTheLastOfItsRow`
  - `internal/statelog.TestANodeThatShouldRunIsUnderOneAlarm`
  - `internal/statelog.TestNodesNobodyReadAreUnjudged`
  - `internal/statelog.TestNobodyIsGoneWhoCouldNotBeHeard`
  - `internal/engineparent.TestTheAlarmOverAFailingEngineCountsToTheLongestWait`
  - `internal/advisor.TestAServerThatIsGoneIsBroughtBackOrRemoved`
- **Measured:** three servers of a release build on linux/amd64. One killed at its work was said to be gone 10 minutes after the last that came from it, by a peer that had started 5 minutes after it went as by the other.
- **Tag-status:** unreleased

## The decision

A node that is down can't raise an alarm. So every other data node judges it, from what
the company's stores keep of it and never from what the judge itself has seen: `node_gone`
where nothing comes from a node that should run, `node_failing` where its engine goes on
failing to start.

A node should run while a state log still counts it, or while the record of the nodes away
([ADR-3395](3395-a-node-restarts-when-the-fleet-can-spare-it.md)) says that it owes its
return. One that somebody is adding, one that is drained or stopped and one that every log
has let go of owe nothing.

How long a node has been silent is measured on the stores' own clocks. In the register of
the logs' positions that is from its row to the newest row of all, so a register that takes
no writes makes nobody silent. A later word on the record counts as well.

A silence counts only beside somebody else's voice. After the whole company was down, or its
broker, every row is as old as that lasted, and the first node back would call each of the
others gone. So each row says since when its node has kept it up, by the store's stamps of
the rows before it, and a node is gone only once another was heard for all the time that
takes.

How its starts went is what each start leaves on the record, and every one that fails counts
once. A process that finds the entry of one killed as it started counts that one, since the
killed one couldn't. What stands in for an engine that can't run
([ADR-3487](3487-a-node-whose-engine-cannot-run-tells-the-fleet-itself.md)) counts its own,
and one killed before it too, since an engine may fail before it has said anything: so an
engine that fails says which process it was. The time spent starting adds up over all of
them. An engine that gets to work takes both back.

Each alarm is a pure function of those facts. So every data node comes to the same answer,
one that started a second ago too, and a rolling restart of the fleet neither clears an
alarm nor raises it again. Where one of the facts can't be read, nobody is judged, and what
stood stands.

Every threshold is one that was there before
([ADR-0015](0015-an-alarm-borrows-its-threshold.md)): the ten minutes a restart is given,
the sixth failure in a row, at which the waits between two starts have grown to their
longest, and the operator's own `rejoin_window` for how long a start may take.

## Why the obvious alternatives are wrong

**Each node remembering when it last saw the others**, or since when it has been listening
itself, begins again whenever the one that watches is restarted, and two that watch say two
different times.

**The presence lease alone** takes a drained node, or one that was taken away for good, for
one that is down.

**A count that each process keeps of its own restarts** dies with the process. A file beside
the store would outlive it, and nobody else reads that.

**One alarm for both** sends somebody to the machine of a node that already says what is
wrong, or to the log of one that is switched off.

## What this does not decide

A node that gets to work and dies, again and again. One that runs and never holds its
presence. What is done about a node that is gone: the Advisor's finding proposes, and a
person approves.
