# ADR-3957: Ask Crewlet's pod shows that it is closed, and one stands ready

- **Status:** accepted
- **Authority:** `internal/assistant`
- **Enforced-by:**
  - `internal/config.TestAskCrewletsBoxGoesWhereItsModelsEntrySays`
  - `internal/sandbox.TestAClosedPodIsItsCommandsAlone`
  - `internal/sandbox.TestAClosedPodWithoutItsEngineEnds`
  - `internal/providers/llm/harness/boxrun.TestABoxThatStaysOpenIsNotHandedOver`
  - `internal/providers/llm/harness/boxrun.TestARunWhoseBoxOpensIsStopped`
  - `internal/engine.TestAPodIsTriedAtWhatItMustNotReach`
  - `internal/engine.TestOnePodStandsReadyForTheNextQuestion`
  - `internal/engine.TestAQuestionOnItsWayFindsItsPodReady`
  - `internal/engine.TestAQuestionWaitsOnlySoLongForItsPod`
  - `internal/engine.TestAStandingPodGivesItsRoomToAnAgent`
- **Measured:** under a policy that allows nothing, a pod reached nothing on kind, on k3s and on minikube with Calico and with Cilium. Calico and Cilium had it closed from its first moment; on k3s it got out once, and on kind for up to half a second. It was up 0.53 to 0.65 s after it was asked for. In a trial on kind with the engine and Claude Code 2.1.358, and a stand-in for its model, a short answer took 0.27 to 0.30 s from a pod that stood ready, 0.24 s without a box, and 2.3 to 3.0 s where the question waited for its own pod. A pod ended 4.1 s after its policy was deleted, and 0.2 s after its engine was killed.
- **Tag-status:** unreleased

## The decision

**An entry whose runs are made in the cluster has Ask Crewlet's box made there**, as
one with containers has it in a container
([ADR-3944](3944-ask-crewlet-works-in-a-box-of-its-own-closed-to-everything-but-its-model.md)).
The pod holds no login that a node keeps, for the reason that no agent's does
([ADR-0192](0192-an-engine-on-kubernetes-starts-its-boxes-as-pods-itself-and-drives-them-over-exec.md)).

**Its network is closed by whoever runs the cluster, and it shows that it is.** A
pod always has an interface, and only a policy beside the engine, enforced by a
plugin that the engine can't see, keeps it from being used. So a pod is given a run
once it has tried what none may reach, from inside, and nothing answered: the
cluster's API and name servers, the machine's metadata service, this company's
engine and wherever the entry's calls go. It keeps trying, and ends with the first
answer.

**One pod stands ready on each node that a question is likely to reach.** A pod takes
seconds where a container takes a fraction of one, and the look at a network that
drops what it forbids takes all of its time limit. A question is likely once the
dashboard says that somebody has Ask Crewlet open or types in it, and after one has
come. Nobody waits longer than five seconds for the pod. Its room is the company's, so
it goes when none is likely any more, and as soon as the quota has no room beside it
for an agent's run.

**It ends by itself.** Its own process waits for the command that the engine runs in
it, so a pod whose engine is gone ends with that and holds no room until its
deadline.

## Why the obvious alternatives are wrong

**To take the policy's word.** A cluster without a plugin that enforces policies
accepts one and does nothing, and a question's shell would be on the company's
network with nobody the wiser.

**A policy that the engine writes.** Its account may make pods in the boxes'
namespace and nothing else there. The right to write policies is the right to open
every agent's box.

**A network namespace of its own inside the pod.** It takes a privilege that the
pods are refused.

**A pod for the length of a conversation, or a pool of them.** The first would have
what an earlier question left running act under the next one. The second holds room
that agents could use, for a second question at the same moment, which can wait for
a pod of its own.

**To make the pod as the question comes, however long it takes.** The first answer
after a pause would come minutes late where the cluster adds a machine for it.

**A pod on every node that takes questions, once the dashboard says that one is
likely.** Only one node gets the question, and the others would hold a pod's room
each for nobody.

## What this does not decide

How a node that takes questions and makes no agents' boxes gets one: there is none
there.
