# ADR-3714: A node keeps changed settings only once it is at work with them

- **Status:** accepted
- **Authority:** `internal/settingsfile`
- **Enforced-by:**
  - `internal/settingsfile.TestAChangeStaysOnceTheNodeIsAtWorkWithIt`
  - `internal/settingsfile.TestAChangeTheNodeDidNotGetToWorkWithIsTakenBack`
  - `internal/settingsfile.TestAnEditIsNeverWrittenOver`
  - `internal/settingsfile.TestAProcessMayBeKilledAnywhere`
  - `internal/settingsfile.TestAChangeThatWasNotTriedCanBeChangedAgain`
  - `internal/settingsfile.TestAChangeThatCannotBeSettledIsNotGoneBy`
  - `internal/engine.TestANodeIsAtWorkOnceTheOthersCountOnIt`
  - `internal/engineparent.TestAnEngineTakesBackThatItIsStartedAgain`
  - `cmd/crewlet.TestChangedSettingsStayOnceTheNodeIsAtWork`
  - `cmd/crewlet.TestAnEngineThatFailsWithChangedSettingsIsFollowedByOneWithTheOld`
  - `cmd/crewlet.TestANodeThatIsNotAtWorkInTimeGoesBack`
  - `cmd/crewlet.TestAStartThatHangsOnTrialIsEnded`
  - `cmd/crewlet.TestWhatStandsInForAnEngineGoesByProvenSettings`
  - `cmd/crewlet.TestANodeKeepsOnlyTheSettingsItGetsToWorkWith`
- **Tag-status:** unreleased

## The decision

A change of a node's settings file can pass every rule and still keep the node down: the
port is taken, the folder isn't its to write to, the broker isn't there. Whoever made it from
another machine may have no account on this one to put it right.

So a node tries a change that it made in its file. It keeps the change once it is at work with
it, and has the ten minutes for that which the fleet gives any node to come back
([ADR-3395](3395-a-node-restarts-when-the-fleet-can-spare-it.md)). Otherwise the file holds
again what it held before, and what kept the node from getting to work stays on record beside
it.

At work is what the other nodes go by: the node's start is over, and it holds its presence.

Until an engine is started with it, a change can be changed again and stays one change: what
comes back is what the node was at work with last.

**The next process of the node puts the old file back, and nothing else does.** An engine may
be killed by what it tries, and nothing it meant to do at its end is done then. So how far a
change has got follows from what lies beside the file, and whichever process comes next reads
that before it reads the file: another engine, or what answers for the node while none runs.
An engine that tries a change has its parent start another however it ends, and takes that
back once the node is at work. With no parent beside it, what runs the node starts the next.

**Nothing is put back over an edit.** Where the file holds neither the change nor what it
held before, somebody wrote it by hand, and it stays as they left it.

Where the file can neither be marked as tried nor put back, because its folder has been closed
to the node since, the node goes by what the file held before and leaves it as it is.

## Why the obvious alternatives are wrong

**The parent watching the clock and putting the file back** is what it seems to be there for.
But it reads no configuration and opens no file, so that nothing of the node's can keep it from
its work ([ADR-3385](3385-a-nodes-engine-runs-below-a-small-parent-process.md)). And a pod has
no parent.

**The engine that failed putting the file back** works for every end but the ones it doesn't
see: a kill for want of memory, a crash, a power cut.

**A person confirming the change in time**, as many routers ask for, is for a machine that can't
tell whether it still does its work. A node can, and nobody has to wait for it.

**Checking harder before the change** isn't enough. The next start is checked already, by the
program that will make it, and what is left is what only a start finds: a port, a disk, a broker.

**Trying it in a second process beside the first** needs two of what a node has once: its
store, its ports, its presence.

**Leaving a node that fails to try again**, as it does for any other reason
([ADR-3451](3451-a-node-whose-engine-cannot-run-says-so-and-tries-again.md)), waits for
somebody to come. Here what is wrong is known, and so is what worked.

## What this does not decide

Who may change what, and how the change reaches the node. Whether a person can still sign in at
an address that the change moved: the node is at work either way, and
[ADR-3733](3733-a-change-that-may-shut-everybody-out-stays-once-somebody-who-got-in-keeps-it.md)
has it wait for one who does.
