# ADR-0192: An engine on Kubernetes starts its boxes as pods itself, and drives them over exec

- **Status:** accepted
- **Authority:** `internal/sandbox`
- **Enforced-by:**
  - `internal/sandbox.TestAKubernetesBoxIsAPodTheEngineDrivesOverExec`
  - `internal/sandbox.TestAKubernetesBoxKeepsTheFileContract`
  - `internal/sandbox.TestTheRunsEnvironmentReachesEveryCommandAsWritten`
  - `internal/sandbox.TestAPausedBoxsJobStaysStoppedUntilTheBoxIsConnected`
  - `internal/sandbox.TestKillJobEndsTheJobPausedOrNotAndKeepsTheBox`
  - `internal/sandbox.TestAKubernetesWriteRefusesATargetThatIsNoRegularFile`
  - `internal/sandbox.TestANewEngineFindsItsBoxesAgainAndAnEndedPodIsGone`
  - `internal/sandbox.TestAQuotaWithNoRoomHoldsTheRun`
  - `internal/sandbox.TestAPodThatCannotStartIsRefusedAndRemoved`
  - `internal/sandbox.TestAStartThatGoesWrongIsHeldOrRefusedAndLeavesNoPod`
  - `internal/sandbox.TestAnotherNodesPodIsNoBoxOfThisNodes`
  - `internal/sandbox.TestABoxPodCarriesNoFinalizerAndGoesAtOnce`
  - `internal/sandbox.TestABoxWhoseNodeLeftTheFleetIsEndedByTheMeter`
  - `internal/sandbox.TestTheAPIClientFollowsNoRedirectTakesNoProxyAndThrottlesNothing`
  - `internal/sandbox.TestABoxWhoseHomeIsFixedHasItThereAndIsTheOnlyOne`
  - `internal/config.TestAKubernetesBlockIsHeldToWhatTheClusterAccepts`
  - `internal/config.TestAKubernetesEntryMaySignInOnlyWithAKeyAndItsBlockMustBeReached`
- **Tag-status:** unreleased

## The decision

**Kubernetes is the one scheduler the engine drives itself.** An engine that
runs in a Kubernetes cluster may serve the `kubernetes` cell
(`providers.sandbox.kubernetes`): each box is a pod the engine starts in the
namespace the block names, through the API server of the cluster it runs in,
with client-go and the service account of the engine's own pod. The engine
creates, reads, watches and deletes pods, execs into them, creates their
Secrets and lists their metrics; it never patches or updates a pod.

**A box pod runs the plain box image and the engine drives it over exec.**
The pod's one container sleeps out the pod's deadline; nothing of Crewlet runs
in it. Every command, read and write is one `pods/exec` of the same argv, a
`/bin/sh` frame that reads its script from the first line of stdin, the rest
of stdin a write's bytes, so no command, path or credential reaches the API
server's URL or its audit log. Reads and writes use only `sh`, `cat`, `dd`,
`wc`, `stat`, `mv`, `mkdir`, `rm` and `/proc`. A read names the file it opened
by its `stat` identity, so a later exec tells what became of the file and
reads its range again by its path. The pod's name is the box's id, the box is
a full `Sandbox` that answers to the same contract suites as every other, and
only the node that launched it drives it, as
[ADR-0065](0065-a-local-box-is-driven-by-the-node-that-launched-it.md) says of
a local box.

**The pod reaps what its execs leave.** The pod shares its process namespace,
so its pause process is PID 1 and reaps a background job its exec shell
orphaned. When a job started is recorded in the box's state directory, by
which pause, a keep and the job's kill tell its processes from the box's
others (`internal/sandbox`'s `sweep.go`).

**The run's secrets ride the box's Secret, never the pod's spec or an exec.**
The run's environment, less any credential an integration issues for a while,
is the per-box Secret, owned by the pod so it goes with it, mounted as a file
each exec's script sources. A command's own environment, those credentials
among it, rides its script on stdin.

**A box ends at its hard limit, when its node ends it, or when its node has
left the fleet.** The hard bounds are `activeDeadlineSeconds`, from the
block's `max_run_seconds`, and the quota. The box meter
([ADR-0197](0197-the-fleet-counts-every-kubernetes-box-once.md)) ends a box
whose node has been absent from the fleet's roster for the host grace and four
polls, paused or not. A pod that ended for any reason is a box that is gone,
and the engine deletes it when it sees it, once it has counted the box to its
end, so a box pod carries no finalizer. Pause stops the box's job inside its
pod, which keeps its room; reaching a box from another engine continues it.

**A box is limited to the block's ceiling and asks for at least its default
size;**
[ADR-0194](0194-a-kubernetes-box-asks-for-what-its-seats-last-boxes-used.md)
decides how much more. A quota with no room holds the run as a provider that
did not answer, whether it is full, which a box ending clears, or closed by the
cluster's operator, which tells the company why with a notice on its limits
record ([ADR-0198](0198-a-deployments-notice-to-the-members-is-written-on-the-limits-record.md)):
the engine reads nothing of the operator's but the quota's refusal.

**The client throttles nothing and takes no proxy.** The API server's priority
and fairness bound the engine's account; client-go's default of five calls a
second would throttle a node at about 70 running boxes. The engine dials its
own cluster whatever proxy the environment names, and follows no redirect,
since its token rides every request.

**A kubernetes box takes no login file of the engine host:** its harness signs
in with a credential its entry names.

## Why the obvious alternative is wrong

The obvious alternative is a helper in each box pod serving an HTTP protocol
of the engine's, the engine its client. It puts the engine's binary in every box image, a port
and a certificate in every pod, and leases in the box that the box's own code
could keep alive, for nothing exec does not already give: the API server
authenticates every exec, and the engine already holds the pod.

The other obvious shape is a box service in the cluster that every engine asks
for boxes. It would hold the right to start pods and run commands in every
company's boxes and see every company's run secrets. An engine that starts its
own pods needs rights in its own namespace alone.

Renewing a lease on the pod would need `patch` of pods, which would also let
an engine change the labels and annotations the fleet reads its boxes by.

## What this does not decide

Which cells a deployment allows: whatever renders the engine's configuration
(an operator, for example) decides that. How the cluster isolates a pod (its
RuntimeClass, network policies and quota) is the cluster operator's. Learning
a box's size from what its seat used is
[ADR-0194](0194-a-kubernetes-box-asks-for-what-its-seats-last-boxes-used.md)'s
decision, a browser in a kubernetes box is
[ADR-0196](0196-a-seats-browser-runs-in-a-kubernetes-box-judged-by-its-pods-own-network.md)'s,
and Gitlet's checks in this cell are
[ADR-0195](0195-gitlet-checks-run-in-kubernetes-boxes-too.md)'s.
