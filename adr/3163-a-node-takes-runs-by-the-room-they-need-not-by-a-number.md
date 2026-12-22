# ADR-3163: A node takes runs by the room they need, not by a number

- **Status:** accepted
- **Authority:** `internal/sandbox`
- **Enforced-by:**
  - `internal/sandbox.TestARunWaitsForWhicheverRoomIsShort`
  - `internal/sandbox.TestARunIsHeldToTheWholeRoom`
  - `internal/sandbox.TestAJobsMemoryGoesToAWaitingLaunchOnceItsNodeKnowsItIsOver`
  - `internal/engine.TestARunIsGivenWhatItsAgentsLastRunsUsed`
  - `internal/engine.TestTheRoomForBoxesIsWhatTheMachineLeavesWithinItsLimits`
  - `internal/nodebudget/nodeshape.TestALimitOnItsBoxesMovesNoLineOfANode`
- **Tag-status:** unreleased

## The decision

A run in a box on a node's own machine starts where the node has room for it, in
memory and in processors, beside the runs at work there. No setting says how many
runs a node takes.

- **A run is counted by what its agent's last runs used**, with everything they
  started: the most memory any of them held, and the processors they used on
  average. An agent nothing is known of is counted at its harness's measured memory
  and half a core.
- **Memory at its most, processors at their average**, because the two fail
  differently. A machine out of memory kills a run; one short of processors only
  slows them all down.
- **A run holds its room only while its job is at work.** A run waiting for room keeps
  others from being collected and from starting their next round, so it may wait for
  none of them. What a finished run leaves holds no room, a box paused for a person's
  answer included.
- **An operator limits the room, not the runs.** `node.boxes` is the most memory and
  cores the boxes are given, for a machine that runs something else too. It is a
  maximum, never a reservation: nothing of the engine's grows into what it leaves.

**What it gives up is the run nobody could expect**: one that needs more than any of
its agent's last ten did is let in at what they used. Where the machine runs out, the
kernel ends a box and not the engine, and the agent's next run is counted at what
this one was seen to hold.

## Why the obvious alternative is wrong

The obvious shape is a number of runs, and no number is right. A run that answers a
question holds a few hundred MiB and one that builds a large repository several GiB:
a number safe for the second leaves the machine idle under the first, and one sized
to the first runs out of memory under the second. Somebody also has to keep it right
as agents, harnesses and machines change.

The other shape counts each run at its container's own limit. That is safe, but a
limit is set for the worst run, so most of the machine would stand idle, and a
`direct` box has none.

## What this does not decide

How many runs one agent may have at once (ADR-0169), which waiting run starts first,
and boxes on Kubernetes, which ask the cluster for what they need (ADR-0194).
