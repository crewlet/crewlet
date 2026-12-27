# ADR-3451: A node whose engine can't run says so and tries again

- **Status:** accepted
- **Authority:** `internal/engineparent`
- **Enforced-by:**
  - `internal/engineparent.TestAnEngineThatFailedIsFollowedByAnother`
  - `internal/engineparent.TestEachFailureInARowIsWaitedForLonger`
  - `internal/engineparent.TestANewNodeWhoseEngineFailsEnds`
  - `internal/engineparent.TestAStopEndsANodeThatWaits`
  - `internal/nodestart.TestOneProcessKeepsANode`
  - `internal/api.TestWhyAnEngineFailedIsToldToTheNodesOwnAdminsAlone`
  - `cmd/crewlet.TestANodeWhoseEngineFailsAnswers`
  - `cmd/crewlet.TestANodeThatLosesItsBrokerForGoodSaysWhyAndComesBack`
  - `cmd/crewlet.TestWhatStandsInForAnEngineNeedsNoDisk`
  - `internal/engineparent.TestANodeToldToRestartWhileItWaitsDoesAtOnce`
  - `internal/api.TestAFailedNodesPageIsForItsOwnAdmins`
  - `internal/api.TestAPersonPutsAFailedNodeRightOnItsOwnPage`
- **Measured:** a release build on linux/amd64. An engine that couldn't start was answered for 116 ms after its node was started. The caretaker of a node on its own holds 9.3 MiB of anonymous memory.
- **Tag-status:** unreleased

## The decision

An engine that ends with an error tells its parent
([ADR-3385](3385-a-nodes-engine-runs-below-a-small-parent-process.md)) why. On
a node that has run before, the parent starts another after 10 seconds, then
twice as long each time up to 5 minutes, for as long as it is left running. It
starts one at once when somebody says so
([ADR-3487](3487-a-node-whose-engine-cannot-run-tells-the-fleet-itself.md)).

Until the next one, a caretaker answers at the node's addresses: a second small
process of the program the parent itself runs, which opens no store and no
broker of the node's. It tells anybody that the engine can't run, how often it
failed and when it is tried again. Why it failed it tells only a token of the
node's own that holds `admin`, since no engine runs to say who anybody else is.
It tells the rest of the fleet as well, over the fleet's broker
([ADR-3487](3487-a-node-whose-engine-cannot-run-tells-the-fleet-itself.md)).

A browser gets a page there, and the page takes such a token too: its holder reads
why, and has the next engine started. So a node with no other beside it is put right
without a shell. The page alone holds the token, for as long as it is open. A session
would be a row of the estate, which nothing here can open, and another process answers
after every try.

A node that has never run ends at its first error, where somebody is watching.
An engine that dies without a word ends its node, as ADR-3385 has it.

One process at a time keeps a node, engine or caretaker, by a lock beside the
store. So a second copy started by mistake ends, and never stands in for a node
that runs. A caretaker does without the lock, and without the log file, where the
disk gives it neither: that may be what the engine fails at.

It costs a node a second small process while its engine is down. And whatever
runs the node sees it running all the while: only its `/health` and the rest of
its fleet say that it isn't.

## Why the obvious alternatives are wrong

**Leaving it to systemd or a container runtime** works for who set it up with
that in mind. Nothing answers for the node meanwhile, though, so a person finds
a closed port and has to go to the machine to learn why. Some give up after a few
tries, and a node started by hand has nobody.

**The parent answering by itself** would save a process. It would then read the
node's configuration, hold its keys and parse what strangers send, in the one
process that nothing starts again.

**An engine that starts with less**, without its broker or its company, would
have more to offer than a page. What keeps an engine from starting is most often
the store or the broker, though, which all of it stands on, and each part of the
engine would need a second way to run that nobody tries until the day it matters.

**Telling everybody why it failed** is what a person at the browser wants. An
error names files and addresses, and what somebody's document holds, on a
listener anybody can reach.

**Trying again at once** would have a node that can't start use up a processor
and fill its log. **Giving up after some tries** leaves a node down long after
what it waited for is back.

## What this does not decide

How a person has such a node stay down ([ADR-3625](3625-a-stopped-node-stays-down-until-somebody-starts-it.md)).
What follows an engine that fails, or dies, with settings that were just changed
([ADR-3714](3714-a-node-keeps-changed-settings-only-once-it-is-at-work-with-them.md)).
