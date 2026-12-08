# ADR-0192: An engine on Kubernetes starts its boxes as pods itself, and drives them over the box protocol

- **Status:** accepted
- **Authority:** `internal/sandbox`
- **Enforced-by:**
  - `internal/sandbox.TestAKubernetesBoxIsAPodTheEngineDrivesOverTheProtocol`
  - `internal/sandbox.TestANewEngineFindsItsBoxesAgainAndAnEndedPodIsGone`
  - `internal/sandbox.TestAQuotaWithNoRoomHoldsTheRun`
  - `internal/sandbox.TestAPodThatCannotStartIsRefusedAndRemoved`
  - `internal/sandbox.TestAStartThatGoesWrongIsHeldOrRefusedAndLeavesNoPod`
  - `internal/sandbox.TestAnotherNodesPodAndAnotherPodsCertificateAreRefused`
  - `internal/sandbox.TestABoxPodCarriesNoFinalizerAndGoesAtOnce`
  - `internal/sandbox.TestABoxWhoseHomeIsFixedHasItThereAndIsTheOnlyOne`
  - `internal/boxserve.TestTheHelperAnswersForItsOneBoxToTheEngineAlone`
  - `internal/boxserve.TestTheBoxEndsWhenItsEngineStopsTouchingIt`
  - `cmd/crewlet.TestBoxServeServesItsBoxAndEndsWithIt`
  - `internal/kubeapi.TestTheTokenIsReadForEveryCallAndNeverFollowsARedirect`
  - `internal/kubeapi.TestAQuotasRefusalIsToldFromAnyOther`
  - `internal/config.TestAKubernetesBlockIsHeldToWhatTheClusterAccepts`
  - `internal/config.TestAKubernetesEntryMaySignInOnlyWithAKeyAndItsBlockMustBeReached`
- **Tag-status:** unreleased

## The decision

**Kubernetes is the one scheduler the engine drives itself.** An engine that
runs in a Kubernetes cluster may serve the `kubernetes` cell
(`providers.sandbox.kubernetes`): each box is a pod the engine starts in the
namespace the block names, through the API server of the cluster it runs in,
with plain HTTPS calls (`internal/kubeapi`) authenticated by the token the
kubelet projects into the engine's pod. The engine creates, reads, watches and
deletes pods and creates and reads their Secrets; it never
execs into a pod and never patches or updates one. Every other place a box runs keeps the open box
protocol of [ADR-0188](0188-a-remote-box-is-driven-over-an-open-protocol-by-the-node-that-launched-it.md)
as it is.

**A box pod is driven over the box protocol, served by a helper inside it.**
The pod's one container runs `crewlet box-serve` from the box image, which
makes the one box its pod was made for at the protocol's home and serves the
protocol's routes for it (`internal/boxserve`, shared with the reference
service). The pod's name is the box's id. The engine's side is the remote
backend's client, so a kubernetes box answers to the same contract suites as a
remote one, and the node that launched it drives it as ADR-0188 says.

**The run's secrets ride the box's Secret, never the pod's spec.** The box as
the protocol makes it (its environment included), the bearer token the helper
knows the engine by, and the helper's TLS certificate and key are the per-box
Secret, owned by the pod so it goes with it. The engine trusts that one
certificate alone for that one pod, so nothing else on the pod network can
answer for a box.

**A box ends when its engine stops touching it, and at its hard limit.** The
helper keeps the protocol's two leases (ADR-0188) and, past them, ends its box
and exits, so the pod stops and frees its room in the namespace's quota. The
lease is housekeeping: the box's own code runs as the helper's user and could
keep it alive, so the hard bounds are `activeDeadlineSeconds`, from the block's
`max_run_seconds`, and the quota. A pod that ended for any reason (its
deadline, its helper's exit, an eviction, a deletion) is a box that is gone,
and the engine deletes it when it sees it, once it has counted the box to its
end ([ADR-0197](0197-the-fleet-counts-every-kubernetes-box-once.md)), so a box
pod carries no finalizer and a deleted one goes at once. Pause stops the box's processes
inside its pod, which keeps its room.

**A box is limited to the block's ceiling and asks for at least its default
size;**
[ADR-0194](0194-a-kubernetes-box-asks-for-what-its-seats-last-boxes-used.md)
decides how much more. A quota with no room holds the run as a provider that
did not answer, whether it is full, which a box ending clears, or closed by the
cluster's operator, which tells the company why with a notice on its limits
record ([ADR-0198](0198-a-deployments-notice-to-the-members-is-written-on-the-limits-record.md)):
the engine reads nothing of the operator's but the quota's refusal.

**A kubernetes box takes no login file of the engine host,** as a remote box
takes none: its harness signs in with a credential its entry names.

## Why the obvious alternative is wrong

The obvious alternative is a box service in the cluster that every engine asks
for boxes. It would hold the right to start pods and run commands in every
company's boxes, see every company's run secrets, and keep its leases in
memory, and it would drive a box through the API server's `exec`, which clips
long output and commands and which the API server's fairness rules do not
cover. An engine that starts its own pods needs rights in its own namespace
alone, and the shared part is the Kubernetes API itself.

The other obvious shape is a Kubernetes client library. It would bring a code
generator's types and a dependency tree larger than the engine's into every
build, for a handful of calls on three kinds that the API server documents and
keeps stable.

Renewing a lease on the pod rather than through the helper would need `patch`
of pods, which would also let an engine change the labels and annotations the
fleet reads its boxes by.

## What this does not decide

Which cells a deployment allows: whatever renders the engine's configuration
(an operator, for example) decides that. How the cluster
isolates a pod (its RuntimeClass, network policies and quota) is the cluster
operator's. Learning a box's size from what its seat used is
[ADR-0194](0194-a-kubernetes-box-asks-for-what-its-seats-last-boxes-used.md)'s
decision, a browser in a kubernetes box is
[ADR-0196](0196-a-seats-browser-runs-in-a-kubernetes-box-judged-by-its-pods-own-network.md)'s,
and Gitlet's checks in this cell are
[ADR-0195](0195-gitlet-checks-run-in-kubernetes-boxes-too.md)'s.
