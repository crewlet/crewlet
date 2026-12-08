# ADR-0195: Gitlet's checks run in kubernetes boxes too

- **Status:** accepted
- **Authority:** `internal/gitlet/checkrun`
- **Enforced-by:**
  - `internal/gitlet/checkrun.TestACheckRunsToItsVerdictInAKubernetesBox`
  - `internal/gitlet/checkrun.TestAFullCellLeavesItsChecksQueuedAndRoomForOneRunsOneAtATime`
  - `internal/gitlet/checkrun.TestACellThatCanRunOutOfRoomMakesOneCheckBoxAtATime`
  - `internal/gitlet/checkrun.TestACheckHeldPastItsHoldBudgetEndsSayingItsCellHadNoRoom`
  - `internal/gitlet/checkrun.TestAHeldAttemptWhoseRowEndsAsksNoMore`
  - `internal/gitlet/checkrun.TestACheckWhoseCompanyNoLongerRunsChecksEndsDefsInvalid`
  - `internal/gitlet/checkrun.TestACheckDeadlineIsHeldToItsPodsLife`
  - `internal/gitlet/checkrun.TestAKubernetesCheckBoxItsAttemptLeftIsReclaimed`
  - `internal/gitlet/checkrun.TestANodeWhoseGitBaseIsLoopbackClaimsNoCheckForAPod`
  - `internal/gitlet/checkrun.TestTheKubernetesCellsPodLifeCountsACheckBoxsGraceAndItsEnding`
  - `internal/config.TestAChecksCellIsKubernetesWhereItsDefaultOrItsCatalogueSaysSo`
  - `internal/config.TestTheChecksBlockIsHeldToItsRules`
  - `internal/config.TestAChecksContainerIsReachedExactlyWhereTheImageIs`
  - `internal/sandbox.TestAQuotaWithNoRoomHoldsTheRun`
  - `internal/sandbox.TestAKubernetesCellIsAskedForRoomWithoutAPodBeingMade`
  - `internal/sandbox.TestAHomeRelativePathIsTheHomesInARemoteBox`
  - `internal/engine.TestALoopbackBindOnLinuxWarnsAContainerCompany`
  - `internal/httpx.TestALoopbackURLIsOneNoOtherMachineCanDial`
- **Tag-status:** unreleased

## The decision

**A company's checks run in one cell, chosen from the blocks it already
sets.** On a company hosting code (`code.backend: gitlet`), a check's box is
in the `kubernetes` cell where `providers.sandbox.default_run_in` names it,
otherwise in `container`, made from `providers.sandbox.local.image`, otherwise
in `kubernetes`, a pod of `providers.sandbox.kubernetes`
(`config.Company.ChecksCell`). A company that sets neither runs no check, and
each ends `errored defs_invalid` saying so. The cell is read from the epoch at
every walk and again when the box is made, and the engine builds that cell's
backend wherever the company's checks reach it, as it builds a seat's. An image
beside a `kubernetes` default is then a field no box reads, and is refused as
one; a `kubernetes:` block beside checks that run in containers, with no seat
in it, is refused the same way.

**A check's pod is a kubernetes box like any other** (ADR-0192): made by the
Gitlet node that claimed the check, through the same backend, namespace, image
and ceiling as a seat's, at `default_size` since it belongs to no seat
([ADR-0194](0194-a-kubernetes-box-asks-for-what-its-seats-last-boxes-used.md)),
labelled as a check's and recording its attempt.
Its environment rides the pod's Secret, never its spec, and its check's token
file is written over the pod's exec, never on a command line. The engine's
rights in the namespace do not change.

**A pod reaches Gitlet where a run's box does.** A check's bases are the node's
`CREWLET_BOX_GIT_URL` and its `/box/gitlet` sibling, written as a pod dials
them, since a pod has no name for the engine host: the same address a run's
kubernetes box is given, never a second one. A node whose address names its
loopback, or whose catalogue lacks the checks' cell, claims no check and says
so once (`code_checks_cell_unconfigured`), leaving them to nodes that can, as
a run's launch is refused where such an address cannot reach its box.

**A full cell leaves its checks queued.** Before each claim in the
`kubernetes` cell a node asks the API server for room with a dry-run create of
a box pod (`sandbox.Manager.Room`), which quota admission answers as it would
the create, with the engine's existing right to create pods. While the
namespace's quota is full, or closed at a reached ceiling
(`sandbox.ErrNoRoom`), the node claims nothing and says so once
(`code_checks_cell_full`). The checks wait queued, claimed by nobody and
spending no attempt however long the cell stays full, and
`code_checks_backlog` raises the wait once it outlasts their timeouts.

**A node makes one check box at a time in that cell.** It claims its next
check only once its last box is made or refused, so the room one dry run saw
is never claimed twice by checks whose pods do not exist yet. A burst of
checks then starts one box after another on each node: the price of never
spending an attempt on room it had already promised.

**A check that loses a race for the room is held.** Another node or a seat can
take the room between the ask and the create. The attempt's box is then asked
for again every poll for five minutes after its claim (`checkrun.HoldBudget`,
half of `gitlet.CheckBoxGrace`), so a box made at the end still has five
minutes to start and clone in, and the node claims nothing meanwhile. A held
attempt whose row ends (a push superseded it, a person stopped it) asks no
more. Past the five minutes it ends `errored box_failed`, saying the cell had
no room, and the home queues it again as any infrastructure ending below
`gitlet.AutoRequeueAttempts`. A cluster that cannot answer a dry run (an
admission webhook not declared free of side effects refuses one) leaves the
node unable to ask: it says so once (`code_checks_room_unknown`) and claims as
before, letting each create answer.

**`gitlet.max_checks` bounds checks in either cell.** A pod runs off the
node's machine, but the node still polls and reads each one, and the
namespace's quota bounds the cluster's side.

**A pod lives as long as its check may.** A company whose checks run in the
`kubernetes` cell is refused a `max_run_seconds` below
`code.checks.max_timeout_seconds` plus the ten minutes of `CheckBoxGrace` plus
two minutes for its runner to see the timeout at its next poll and read the
ending (`config.CheckEndSlackSeconds`). A check's deadline is also never later
than `CheckBoxGrace` and its timeout past its claim, before which its pod was
made. So a check's own timeout always ends it before its pod's deadline, and a
timeout reads as the commit's, never as a lost box.

**A box an attempt left is reclaimed as a container is.** The node's runner
lists its check pods, judges each by its attempt's row and deletes those whose
attempt is over, the Secret going with the pod. A pod whose node never returns
is ended by the box meter's sweep
([ADR-0192](0192-an-engine-on-kubernetes-starts-its-boxes-as-pods-itself-and-drives-them-over-exec.md))
and its deadline.

**A home-relative path is the box's home in every cell.** A setup step's
file, the check's and a run's Gitlet credential among them, is written relative
to the home, which a local or kubernetes box reads as the home's; the remote
client maps it onto the protocol's home before it is sent, and a path out of
the home is still refused by the box.

## Why the obvious alternative is wrong

A switch of its own (`code.checks.run_in`) would repeat the cell blocks or
contradict them: a check needs the cell's block either way, and the default is
already where a company says its boxes run.

Claiming first and holding the claimed attempt until the cell has room spends
an attempt on every hold that outlasts its budget: a cell full for half an
hour errors its checks for good, and a node claims a backlog up to
`gitlet.max_checks` at a time into holds. Holding without bound would outlive
the check's token, which allows its timeout and `CheckBoxGrace` alone, and the
home's sweep, which counts the same grace. Counting a no-room ending apart
from `gitlet.AutoRequeueAttempts` would need a new ending older data nodes
refuse during a rolling upgrade, and would still spend boxes on asking. A wait
for room is the queue's, which `code_checks_backlog` watches, so the room is
asked before the claim.

A second address for pods would let a check's box and a run's box reach Gitlet
at different places, one of them wrong. A second slot setting for pods would
be a number nobody sizes, beside a quota that already bounds the cluster.

A new placement on the attempt's row (`kubernetes` beside `container`) would be
refused by data nodes of an older build during a rolling upgrade: the row keeps
`container`, meaning a box a Gitlet node's runner made, and its box id names
the pod.

## What this does not decide

A check's own image or namespace apart from its company's seats', or a size
learned from past checks: a check's pod is made as a seat's box is, at
`default_size`. Checks in the `remote` cell. How the
cluster isolates a check's pod (its RuntimeClass, network policies and quota)
stays the cluster operator's, as ADR-0192 says.
