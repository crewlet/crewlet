# ADR-0196: A seat's browser runs in a kubernetes box, judged by its pod's own network

- **Status:** accepted
- **Authority:** `internal/browser`
- **Enforced-by:**
  - `internal/sandbox.TestAKubernetesBoxsBrowserGoesThroughEnsureOverExec`
  - `internal/sandbox.TestAKubernetesBoxsNetworkIsItsPodsNeverTheHostChecks`
  - `internal/sandbox.TestALaunchOutsideAContainerBoxNeverRunsAnythingInIt`
  - `internal/sandbox/executor.TestTheRelaysWiringsNameTheEngineHostAsTheBoxReachesIt`
  - `internal/config.TestABrowserSeatIsRefusedWhereAnyRunOfItLandsOutsideAContainer`
  - `internal/config.TestAKubernetesChromiumSandboxIsHeldToItsOwnCell`
  - `internal/config.TestTheChromiumSandboxIsRequiredUnlessTheContainerCellWaivesIt`
  - `internal/engine.TestABrowserSeatsLaunchCarriesItsChromiumSandboxSetting`
  - `internal/engine.TestTheConfigAndTheLaunchAdmitABrowserInTheSameCells`
- **Tag-status:** unreleased

## The decision

**A seat's browser runs in a `kubernetes` box as it runs in a `container`
box.** `role.sandbox.browser` is admitted where every run of the seat lands in
a container box off its host's network
([ADR-0181](0181-a-seats-browser-runs-only-in-a-container-box-off-its-hosts-network.md))
or in a kubernetes box
([ADR-0192](0192-an-engine-on-kubernetes-starts-its-boxes-as-pods-itself-and-drives-them-over-exec.md)).
The rule still names its cells, in config and in the launch alike, and a test
holds the two lists equal, so a cell added later has no browser until a
decision admits it. Direct and remote boxes keep none: a launch that lands
there is withheld as `cell_not_container`, a name that stays right, since a
kubernetes box is a container too, its pod's.

**A kubernetes box's network is its pod's.** A pod has a network namespace of
its own, which no route to the engine's loopback or its node's crosses. So the
launch does not run the container box's check of the box's network there: the
engine runs in another pod, perhaps on another node, and a sandboxed
RuntimeClass gives the box a kernel of its own. The launch reads the pod
instead, as the API server held it when the node reached the box (at its
create, or again after a restart), with no call of its own. A pod whose spec
shares its node's network namespace (`hostNetwork`), which the engine never
writes and an admission webhook could, is withheld as `host_network`
`loopback` before the helper is written or ensure is run, and a box whose
handle cannot say is withheld as `host_network` `unchecked`; either stops a
browser the box already runs, as a container box's verdict does. A pod's spec cannot
change, so that read answers for the box's life.

**Chromium's own sandbox is the cell's to waive.**
`providers.sandbox.kubernetes.chromium_sandbox` is `required` unless written
`waived`, and is held as `local.chromium_sandbox` is: an admission rule,
refused off its list and where no browser seat launches in the kubernetes
cell, with a value this build does not know read as `required`. Each cell
reads its own block, so a waiver for container boxes never reaches a pod, nor
the reverse. A box pod drops every capability and runs its runtime's default
seccomp profile, which refuses the sandbox's user namespaces on many runtimes:
ensure then withholds the browser as `chromium_sandbox_unavailable` with its
cause, until the operator waives the sandbox and the RuntimeClass is the
boundary a renderer exploit meets. Nothing waives it silently.

**The box image carries what a container box's does.** The image is the
cluster operator's own, as every kubernetes box's is (ADR-0192); the engine
ships none. A browser seat's needs Node.js 22 or newer with its npm and a
Chromium, as a container box's image does. Playwright MCP is not baked in:
ensure installs it from the engine's lock, from the registry, a mirror or an
npm cache in the image, as in a container box, so the engine's build decides
the tree. A pod's root filesystem is read-only, so such a cache must hold the
whole locked tree. Chromium runs with `--disable-dev-shm-usage`, a Playwright
default the helper keeps and `TestChromiumRunsWithTheListedCommandLine` pins,
so its shared memory lives in `/tmp`, the box's disk-backed emptyDir counted
as its ephemeral storage, rather than in the pod's 64 MiB `/dev/shm`.

**Everything else is the container box's.** The helper is written and ensure
is run over the pod's exec, as every file and command of a kubernetes box is
([ADR-0192](0192-an-engine-on-kubernetes-starts-its-boxes-as-pods-itself-and-drives-them-over-exec.md)). The harness drives the browser through the
box's own stdio `browser` server. The job's relay posts the screen, and polls
for a person's hold, to the bridge at the fleet's published address under the
run's token, as the harness reaches the bridge
([ADR-0182](0182-a-seats-browser-screen-leaves-its-box-only-for-its-seats-holder.md),
[ADR-0191](0191-a-person-takes-a-seats-browser-under-a-lease-and-its-box-holds-the-agent-off.md)).
So watching a kubernetes box's browser, and taking it over, need no port into
the pod and no network policy of their own.

**The cluster keeps a box's pages off what they must not reach.** A page
reaches what its pod reaches. Beside the pod's own namespace, the rule
requires of the cluster what ADR-0181 requires of a container box's host: the
boxes' network policy admits the engine's public port, the cluster's DNS and
the internet outside the cluster's own addresses, its nodes' and the cloud's
metadata address.

## Why the obvious alternatives are wrong

**The container box's check in a pod.** Its first test is the engine's own
kernel, which no pod on another node, nor any under gVisor or Kata Containers,
shares, so it would withhold every kubernetes box; and the loopback it probes
is the engine pod's, in a namespace no other pod enters.

**No verdict at all, since the engine writes the pod.** The engine writes no
`hostNetwork`, but what the API server stores is what admission let through,
and a mutating webhook may add it. The pod as stored is the authority, and the
node reads it to reach the box anyway.

**A read of the pod at every launch.** A pod's spec cannot change once it is
created, so the read that reached the box answers as well, without another
call against the API server's fairness limits.

**`local.chromium_sandbox` for every cell.** A company whose boxes are all
pods writes no `local` block, which would also serve the direct and container
cells; and one waiver would cross from container boxes on the engine host to
pods under a sandboxed runtime, two different boundaries.

**A DevTools or screen port on the pod.** It would be a second door into every
browser box beside the helper's, which its bearer token and pinned certificate
hold; the relay already carries the screen and the hold out over the bridge.

## What this does not decide

How a box pod is isolated (its RuntimeClass, seccomp profile and network
policy), which ADR-0192 leaves to the cluster's operator; and whether that
operator renders a seat's browser or `chromium_sandbox` for its box pods. The
live view and the takeover ride the same relay as a container box's, and are
not measured in a pod.
