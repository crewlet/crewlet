# ADR-0104: A seat is told its access on every turn, and what changed in it once

- **Status:** accepted
- **Authority:** `internal/capability`
- **Enforced-by:**
  - `internal/capability.TestYourAccessIsInEverySystemPrompt`
  - `internal/capability.TestYourAccessIsByteStableWhileAccessIs`
  - `internal/capability.TestASnapshotHoldsNoCredential`
  - `internal/capability.TestARevertIsToldAsAChangeBack`
  - `internal/capability.TestARotationIsNoChange`
  - `internal/engine.TestABaselineTurnCarriesNoBlock`
  - `internal/engine.TestASeatIsToldAChangeOnce`
  - `internal/engine.TestManyRevisionsAreToldAsOne`
  - `internal/engine.TestATurnThatNeverLaunchedToldNothing`
  - `internal/agent/runner.TestARelaunchCarriesTheSameBlock`
  - `internal/agent/runner.TestAContinuedConversationIsToldTheChange`
  - `internal/agent/prefetch.TestANoteToldBeforeAChangeNamingItIsMarked`
  - `internal/capability.TestADefaultToolLevelChangeIsTold`
  - `internal/capability.TestTheLargestSnapshotFitsItsRecord`
  - `internal/capability.TestAShortenedSnapshotIsComparedAtItsOwnLevel`
  - `internal/engine.TestATurnsLaunchWritesItsToldRecordOnce`
  - `internal/engine.TestAnIncompleteBaselineTellsOnlyTheAccess`
  - `internal/engine.TestASnapshotPastItsBoundIsKeptAsItsDigest`
  - `internal/capability.TestEachTurnStatesTheBoxItsRunsUse`
  - `internal/capability.TestABoxChangeIsToldAsWhatMoved`
  - `internal/capability.TestABaselineFromBeforeBoxesTellsNoBoxChange`
  - `internal/engine.TestASeatIsToldItsBoxAsARunLastFoundIt`
  - `internal/sandbox.TestAFreshBoxIsReadOnceAndTheLaunchSaysWhatItFound`
  - `internal/sandbox.TestABoxIsReadIntoClosedValuesOnly`
  - `internal/learning.TestANoteIsHeldBackOnlyWhereItMayHaveBecomeFalse`
  - `internal/agent/prefetch.TestANoteThatMayHaveBecomeFalseIsHeldBack`
  - `internal/learning.TestTheHeldPredicateIsHeldBack`
  - `internal/learning.TestAHeldNoteIsRetiredAfterItsLife`
  - `internal/engine.TestASeatsAccessChangeDoesNotAgeOut`
  - `internal/agent/builtin.TestANoteCarriesWhereItsTurnWasToldThrough`
  - `internal/agent/turnctx.TestTwoFirstNotesWriteOneToldRecord`
  - `internal/capability.TestASnapshotReadsWhatTheSeatReaches`
  - `internal/capability.TestAPermissionOnlyTheAppHoldsIsTheGrantsToAdd`
  - `internal/capability.TestAnOlderBaselineIsNoChangeFromWhatTheAppHolds`
  - `internal/seataccess.TestEveryLanesGrantIsPlacedOnItsIntegrationsCard`
- **Cost-when-tried:** a seat whose access to production was granted kept answering from an earlier turn of its continued session that agents cannot touch production, and a seat asked about a failing commit status had no way to know which GitHub permissions it held. The policy and the grant were both current in the system prompt; nothing said they had changed.
- **Tag-status:** unreleased

## The decision

**Every turn's system prompt states the seat's access, and the first turn after
a change is told the difference, measured against what the seat was last
told.** A turn's dispatch takes a pure snapshot of the seat's access (the
integrations it holds and at what level, GitHub permissions, scope, waiting
raises, tool states, its tool servers' levels, the company's policies, the
seat's setup steps and the boxes its runs use; never a credential or a value),
renders "## Your access"
from it, reads the seat's last told record off the access log at
`linearizable`, and renders "## What changed since your last turn" where the
two differ by a change on the closed list. Both are frozen on the turn. The
turn's first launch to reach a run writes the told record, once per turn, and
that record is the next turn's baseline. A note carries where on the access
log its turn was told through (the turn's own told record, written on the
turn's first need of it, else what its dispatch read through), so it is
ordered against a change by the log and never by two nodes' clocks. Notes told
through a place before a told change and naming it are marked as such for 90
days, never edited or deleted. A note also
says what it is about, a closed class its writer names (`company`,
`preference`, `capability` or `platform`), and which engine build wrote it. A
`capability` note told through a place before the seat was last told its access (its newest
told record however old, or the turn itself where it tells a change), and a
`platform` note another build wrote, are held back by the memory reads
themselves, with a line saying how many, until a turn keeps the fact again. A
note held for thirty days is retired by the retention sweep. A snapshot
is bounded by design for any company: every name and word to its own bound,
every list to its cap with the rest counted and digested, and shortened in two
fixed steps past 48 KiB, so a told record is never refused for its size; two
snapshots shortened differently are compared at the coarser level.

**The boxes a seat's runs use are part of its access.** Each cell its executor
chain places a run in is told with the memory the box is held to and whether
its image has a browser and a container runtime. A fresh box is read once
after its setup, into closed values only, and the reading is kept per seat and
cell in the coordination store under a fingerprint of what made the box (its
cell, image, run arguments and setup steps), so a reading is told
only while the document still makes the box that way and a box nobody has read
yet is told as such. A box change is told only between two facts both sides
know, and a baseline written before boxes were told (snapshot version 1) is no
box change: "Your access" states the box.

**The section says where the access is decided.** Crewlet narrows every
credential a seat holds to the grant an administrator sets for it in Crewlet,
so the section opens by saying so, each integration's line names the screen an
administrator changes it on, and every change line names the grant as what
moved. A GitHub permission the grant leaves out is said to be the grant's to
add, noting where the seat's app is already registered with it (snapshot
version 3), and is kept apart from a permission in the grant that waits on an
organization owner at GitHub. What the app holds is not the seat's access, so
it is never a change, and a baseline below version 3 is no change from it.

## Why the obvious alternative is wrong

Telling a seat at apply time (a notice, a chat message, a wake) happens per node
and per revision: several revisions before a seat's next turn would each be
told, a revert would be told as two changes, a credential rotation as one, and a
wake costs a turn nobody asked for. Diffing against the previous revision has
the same faults on a smaller scale. And a statement in the system prompt alone
does not displace a contradicting statement the continued session already
holds; a dated correction, placed last, that says it replaces what came before,
does.
