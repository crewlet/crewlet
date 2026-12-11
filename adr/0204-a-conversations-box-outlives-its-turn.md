# ADR-0204: A conversation's box outlives its turn

- **Status:** accepted
- **Authority:** `docs/concepts/code-sandbox.md`
- **Enforced-by:**
  - `internal/sandbox.TestAConversationsNextTurnContinuesInTheBoxItsLastTurnLeft`
  - `internal/sandbox.TestABoxIsKeptOnlyForANextTurnThatCanContinueInIt`
  - `internal/sandbox.TestAKeptBoxHoldsNoCredentialItWasHanded`
  - `internal/sandbox.TestNoSweepReclaimsAKeptBox`
  - `internal/sandbox.TestTheWatchReleasesAKeptBoxNoNextTurnCanTake`
  - `internal/sandbox.TestKeptBoxesStayWithinTheNodesBudgetLongestIdleFirst`
  - `internal/sandbox/homecache.TestAScrubRemovesEveryPathHoldingAValue`
  - `internal/engine.TestOneNextTurnTakesAKeptBox`
  - `internal/config.TestTheKeptBoxBudgetIsHeldToItsRange`
  - `internal/agent/prompts.TestARunInTheKeptBoxIsToldItsWorkIsThere`
  - `internal/agent/runner.TestANextTurnIsBriefedForEveryBoxItMayGet`
  - `internal/sandbox.TestANextTurnOnAnotherNodeIsToldItsBoxIsThere`
  - `internal/executordomain.TestARowSaysWhichNodeKeptItsTurnsBox`
  - `internal/sandbox.TestANextTurnWhoseSetupChangedStartsInANewBox`
  - `internal/sandbox.TestAKeptBoxIsTakenFromTheStateItIsIn`
  - `internal/sandbox.TestANextTurnIsToldWhatTheTakeFoundOfItsBox`
  - `internal/sandbox.TestAnEndNamesItsKeepingNodeOnlyOnceEveryReaderReadsIt`
  - `internal/engine.TestAnEndNamesItsKeepingNodeOnlyOnceEveryLogReaderReadsIt`
  - `internal/agent/runner.TestTheOpeningFrameStatesTheBriefForTheBoxTheLaunchGave`
- **Measured:** boxes at their turn's end sealed to delta archives of 184 MB with a checkout only, 293 MB for a Node project and 1,253 MB for a Go build, whose box held 4.08 GB on disk
- **Cost-when-tried:** a fresh box for every turn (#2213) left the continued session remembering tools, builds and uncommitted work its box no longer held
- **Tag-status:** unreleased

## The decision

**A box outlives its turn for its conversation's next turn**, in two tiers,
each the fallback for the one before:

1. **Kept where it ran.** At a settled ending a `container` or `direct` box
   that served a conversation whose session was kept is stopped, not
   reclaimed, and recorded in the node's own database (`kept_boxes`). Only
   the **head turn's** box is kept: never a box whose turn a later-reading
   turn of the conversation already ended after (a sibling). The
   conversation's next turn on that node takes it by a compare-and-swap on
   the record, so one next turn continues in it and every other starts in a
   new box, told so. The turn's end on the executor log names the node that
   kept its box (`executorkeep.Ending.KeptOn`), so a next turn launched on
   another node starts in a new box, told where its box is; written only once
   every node applying the executor log reads it, so during a rolling upgrade
   such a turn is told only that its box is new (`unknown_host`). A `kubernetes`
   box is kept only once its home is a
   PersistentVolumeClaim, opted into with a StorageClass.
2. **Archived only when it has to move**: sealed to the object store when the
   next turn lands on another node or the node needs the room, never at a
   drain, which every rolling upgrade runs.

**No credential is kept.** Every file the engine wrote from a credential is
removed at the stop, and the box's home is scanned for every value the run was
handed by the home cache's own scan (`homecache.Scrub`); a path holding one is
removed and named to the next turn. The take writes the launch's own
credentials again. **The session is always restored from its kept copy**, into
a kept box too, over the box's own copy, so a turn continued in place and one
restored elsewhere start from the same scrubbed, possibly trimmed, session.

**The take reads the box's state, never what its keep left.** A reboot or a
daemon restart between turns leaves the box stopped, and a runtime may lose or
refuse its container, so the take asks the runtime and the node's disk: a
running container goes on as found, a stopped one is started where the
runtime kept it, and one the runtime no longer lists, or whose start it
refuses, is made again from the recorded image (`recreated`). That is sound
because a local cell's home is a host directory under `local.state_dir`,
bind-mounted into the container, and holds the checkout: the container's
writable layer holds only what the turn wrote outside its home, which is what
a container made again loses, and the lead says so. A box whose home is gone
from the disk is gone (`gone`), its record kept as that tombstone, and the
launch starts in a new box, told so. Nothing a turn left running survives a
keep, which always stops the box, and every lead says so.

**Bounded:** a node's kept boxes, with the boxes of its runs parked on a
person's question, hold at most `providers.sandbox.local.kept_boxes_max_bytes`
together (32 GiB by default, about eight Go-build boxes or 38 checkout boxes;
0 keeps none, otherwise at least 5 GiB, one Go-build box), the longest idle
kept box evicted first, and kept boxes are evicted while the box disk has less
free space than one new box needs. A parked box is live, on the same disk, so
it counts, measured at its park and again after a restart, until its run
resumes or its pause ends; it is never evicted, and a park is never refused:
parked boxes past the budget alone leave no box kept. A kept box is
gone at the earliest of its seven-day age, the release of its session's row, a
change of its seat's image or setup, its home leaving the disk, and an
eviction.

## Why the obvious alternative is wrong

**A fresh box for every turn** discards the environment the continued session
relies on: the run spends time and tokens redoing it, and its uncommitted work
is lost. **Archiving every box at its turn's end** uploads one box per turn,
mostly for conversations that never resume; **archiving at drain** uploads
every kept box on every rolling upgrade, mostly of boxes whose node comes
back. **Keeping the box paused** holds memory for a conversation that may
never have another turn; a stopped box holds disk alone.

## What this does not decide

The archive's format, its sealing and its ask (internal/objstore and the
executor log's rows), and the kubernetes claim's verbs, admission and quota,
which `crewlet-operator` renders: the later pieces of #2508 amend this record
with them. A kept box is plaintext on its node's disk, as a running box is;
the volume under `local.state_dir` is the operator's to encrypt.
