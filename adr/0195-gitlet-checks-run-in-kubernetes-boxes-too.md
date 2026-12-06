# ADR-0195: Gitlet's checks run in kubernetes boxes too

- **Status:** accepted
- **Authority:** `internal/gitlet/checkrun`
- **Enforced-by:**
  - `internal/gitlet/checkrun.TestACheckRunsToItsVerdictInAKubernetesBox`
  - `internal/gitlet/checkrun.TestAFullCellHoldsTheCheckQueuedUntilThereIsRoom`
  - `internal/gitlet/checkrun.TestACheckHeldPastItsBoxsBudgetEndsSayingItsCellHadNoRoom`
  - `internal/gitlet/checkrun.TestAKubernetesCheckBoxItsAttemptLeftIsReclaimed`
  - `internal/gitlet/checkrun.TestANodeWhoseGitBaseIsLoopbackClaimsNoCheckForAPod`
  - `internal/gitlet/checkrun.TestTheKubernetesCellsPodLifeCountsACheckBoxsGrace`
  - `internal/config.TestAChecksCellIsKubernetesWhereItsDefaultOrItsCatalogueSaysSo`
  - `internal/config.TestTheChecksBlockIsHeldToItsRules`
  - `internal/config.TestAChecksContainerIsReachedExactlyWhereTheImageIs`
  - `internal/sandbox.TestAFullQuotaHoldsTheRunAndAReachedCeilingSaysWhich`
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
Gitlet node that claimed the check, through the same backend, namespace, image,
size and ceiling as a seat's, labelled as a check's and recording its attempt.
Its environment, its check's token file among the files its setup writes,
rides the pod's Secret, never its spec; the engine pins its helper's
certificate. The engine's rights in the namespace do not change.

**A pod reaches Gitlet where a run's box does.** A check's bases are the node's
`CREWLET_BOX_GIT_URL` and its `/box/gitlet` sibling, written as a pod dials
them, since a pod has no name for the engine host: the same address a run's
kubernetes box is given, never a second one. A node whose address names its
loopback, or whose catalogue lacks the checks' cell, claims no check and says
so once (`code_checks_cell_unconfigured`), leaving them to nodes that can, as
a run's launch is refused where such an address cannot reach its box.

**A full cell holds the check.** A pod the namespace's quota has no room for,
or that a reached ceiling refuses (`sandbox.ErrNoRoom`), is asked for again
every poll within the ten minutes a check's box may take to be made
(`gitlet.CheckBoxGrace`), and the node claims no other check meanwhile, so
those behind it wait queued, claimed by nobody, as `gitlet.max_checks` already
holds them. Past those ten minutes the attempt ends `errored box_failed`,
saying the cell had no room, and the home queues it again as any infrastructure
ending below `gitlet.AutoRequeueAttempts`.

**`gitlet.max_checks` bounds checks in either cell.** A pod runs off the
node's machine, but the node still polls and reads each one, and the
namespace's quota bounds the cluster's side.

**A pod lives as long as its check may.** A company whose checks run in the
`kubernetes` cell is refused a `max_run_seconds` below
`code.checks.max_timeout_seconds` plus the ten minutes of `CheckBoxGrace`, so a
check's own timeout always ends it before its pod's deadline, and a timeout
reads as the commit's, never as a lost box.

**A box an attempt left is reclaimed as a container is.** The node's runner
lists its check pods, judges each by its attempt's row and deletes those whose
attempt is over, the Secret going with the pod. A pod whose node never returns
is ended by its helper's lease and its deadline.

**A home-relative path is the box's home over the protocol.** A setup step's
file, the check's and a run's Gitlet credential among them, is written relative
to the home, which a local box reads as the home's; the remote client maps it
onto the protocol's home before it is sent, and a path out of the home is still
refused by the box.

## Why the obvious alternative is wrong

A switch of its own (`code.checks.run_in`) would repeat the cell blocks or
contradict them: a check needs the cell's block either way, and the default is
already where a company says its boxes run.

Failing an attempt at the first full quota would spend one of its three
automatic attempts on each refusal, so a busy namespace would error the checks
it is about to have room for. Holding it without bound would outlive the
check's token, which allows its timeout and `CheckBoxGrace` alone, and the
home's sweep, which counts the same grace; a wait longer than that is the
queue's, which `code_checks_backlog` watches.

A second address for pods would let a check's box and a run's box reach Gitlet
at different places, one of them wrong. A second slot setting for pods would
be a number nobody sizes, beside a quota that already bounds the cluster.

A new placement on the attempt's row (`kubernetes` beside `container`) would be
refused by data nodes of an older build during a rolling upgrade: the row keeps
`container`, meaning a box a Gitlet node's runner made, and its box id names
the pod.

## What this does not decide

A check's own image, size or namespace apart from its company's seats': a
check's pod is made as a seat's box is. Checks in the `remote` cell. How the
cluster isolates a check's pod (its RuntimeClass, network policies and quota)
stays the cluster operator's, as ADR-0192 says.
