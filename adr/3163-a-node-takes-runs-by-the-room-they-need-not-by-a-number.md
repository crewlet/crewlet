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
  - `internal/engine.TestAMessageWithNoRoomWaitsOnItsInboxAndStartsOnceThereIs`
  - `internal/sandbox.TestTheLineIsTheFewestRunsThenTheLongestWait`
  - `internal/sandbox.TestAnAgentWithARunLeavesAnIdleOneRoomToStart`
  - `internal/sandbox.TestWhatElseUsesTheMachineCountsAgainstANewTurn`
  - `internal/engine.TestAMeetsStartWaitsForItsNodesTurnHoldingNoRoom`
  - `internal/sandbox.TestAMessageWaitsUntilTheQuotaHasRoomForItsBox`
  - `internal/sandbox.TestATurnsBoxCountsOnceAgainstItsNamespace`
  - `internal/engine.TestAMessageWaitsForRoomInTheCompanysQuota`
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
- **A message waits, not a turn.** The room is taken before the turn starts, so work
  that does not fit waits on its agent's inbox, where newer messages join it, and
  holds none of what a waiting launch would: its agent's place, the node's turn. A
  launch that needs more than its turn was given gives that back and waits for the
  whole, ahead of every message.
- **One of the node's turns first, then the room.** A launch waits for room inside its
  node's turn, so nothing may wait for a turn holding room: neither would ever go on.
  A meet's start, whose call took its room, gives it back before it waits and asks again
  once it has its turn.
- **The agent with the fewest runs starts first**, then the one waiting longest, and
  nobody passes one whose run does not fit yet. An agent with a run going leaves room
  for an idle one here to start, so one busy agent never takes the whole machine.
- **What else uses the machine counts too**, off its last reading: memory against
  every run, processors against an agent's further run alone. A run starts small and
  grows once it builds, so the reading alone lets too many in; the count alone gives
  away what another program has taken.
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

Holding every run back while the processors are busy looks fairer than holding back
only an agent's further ones. On a small machine one build takes every core, so it
would leave one agent at work and the rest answering nobody until the build ends,
where all of them going at once only makes each slower.

## What this does not decide

How many runs one agent may have at once (ADR-0169), and what a box on Kubernetes asks
the cluster for (ADR-0194).

## Amendment: a box on Kubernetes waits for its namespace's quota

A box that is a pod takes nothing of its node's machine. What bounds it is the quota of
its namespace, which counts processors and memory already and holds the whole company's
boxes. So a message whose run goes in one waits for room there in the same way: before
its turn starts, on its agent's inbox, the agent with the fewest runs first.

- **The quota is read, never kept.** What frees it is mostly another node's box, so it is
  read again each time the line is judged, and every 15 seconds while a message waits.
- **A box is judged at the size its create will ask for** (ADR-0194), beside those of the
  turns this node gave room to and whose pods the quota has not counted.
- **Each node judges its own agents alone.** Two may give out the same last room at once:
  the cluster then refuses one box, its turn is tried again, and its message keeps its
  place. And an agent on one node may start a further run before an idle one on another
  starts its first. One line for the fleet would order those too, at the price of every
  waiting message in the coordination store, written each time it asks.
- **A quota that cannot be read makes nobody start to wait**, since the cluster still
  refuses what does not fit. Those in line stay there until it can be read, and newer mail
  of theirs joins them: called at once, each would ask the same cluster for a box.

A dry-run create, by which a code check asks for its box (ADR-0195), says only whether one
more box fits now. It cannot count those given room and not made yet, nor say what is left
for whoever stands behind.
