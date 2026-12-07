# ADR-0194: A kubernetes box asks for what its seat's last boxes used

- **Status:** accepted
- **Authority:** `internal/sandbox`
- **Enforced-by:**
  - `internal/sandbox.TestAKubernetesBoxAsksWhatItsSeatsBoxesUsed`
  - `internal/sandbox.TestABoxAnotherEngineMadeIsSizedForItsSeat`
  - `internal/sandbox.TestABoxTheKernelEndedForItsMemorySaysItReachedItsCeiling`
  - `internal/sandbox.TestABoxsUseSizesItsSeatForAWeekAndTenBoxes`
  - `internal/sandbox.TestABoxTheKernelEndedForItsMemoryIsLostToItsMemory`
  - `internal/sandbox.TestABoxTheKernelEndedForItsMemoryIsKeptByAnEngineThatDidNotMakeIt`
  - `internal/sandbox.TestALearnedSizeTheClusterDoesNotGrantIsAskedForAtTheDefault`
  - `internal/sandbox.TestASeatWhoseLearnedSizeWasNotGrantedStartsAtTheDefaultForAnHour`
  - `internal/sandbox.TestASeatsBoxesEndingAtOnceOnOneNodeEachCount`
  - `internal/sandbox.TestAUseDatedAheadOfTheFleetsClocksDoesNotCount`
  - `internal/sandbox.TestAReadingNearItsLargestIsKeptInWholeMiB`
  - `internal/sandbox.TestALaunchRecordsItsNodeAndItsBoxRecordsItsTurn`
  - `internal/boxserve.TestTheHelperReportsWhatItsCgroupSaysTheBoxUsed`
  - `internal/boxserve.TestTheHelpersBoxRouteCarriesWhatTheBoxUsed`
  - `cmd/crewlet.TestBoxServeServesItsBoxAndEndsWithIt`
  - `internal/coord/kv.TestFleetContract`
  - `internal/coord/memory.TestFleetContract`
  - `internal/coord/kv.TestEveryPositionsFamilyIsDeclaredAtTheBoundItsWidestRecordFits`
  - `internal/engine.TestARemovedSeatLeavesNoBoxUse`
- **Tag-status:** unreleased

## The decision

**A box starts small and grows by itself; nobody picks its size.** A box in
the `kubernetes` cell
([ADR-0192](0192-an-engine-on-kubernetes-starts-its-boxes-as-pods-itself-and-drives-them-over-the-box-protocol.md))
requests what its seat's last boxes needed and is limited to the block's
`ceiling`. The request is never below `default_size` and never above the
ceiling. CPU and memory are learned apart.

**The helper reads what its box used from the box's own cgroup.** `crewlet
box-serve` samples the cgroup accounting its container sees under
`/sys/fs/cgroup` every five seconds: cgroup v2's files where they are
(`memory.current`, `memory.stat`, `cpu.stat`), else cgroup v1's
(`memory/memory.usage_in_bytes`, `memory/memory.stat`,
`cpuacct/cpuacct.usage`). Where the cgroup keeps `memory.stat`, memory is the
box's working set, the memory in use less the inactive page cache
(`inactive_file`, v1's `total_inactive_file`) that the kernel reclaims before
it ends anything, as the kubelet counts it. gVisor's cgroups keep no
`memory.stat` in either layout (its v1 memory controller has
`memory.usage_in_bytes` and its v2 `memory.current`), so under gVisor memory is
the box's whole usage, its page cache and tmpfs included, and a box that
filled `/tmp` asks for more than its working set; it is still held within the
ceiling. The highest sample is kept. `memory.peak` is not read: it counts the
page cache, so a box that cloned a large repository would read as one that
needed its limit. CPU is `cpu.stat`'s `usage_usec` (v1's `cpuacct.usage`, in
nanoseconds), averaged over each full minute between samples, the highest such
minute kept. The helper answers both
on the box's own route (`GET /v1/boxes/{box}`, the optional `usage` field),
which every poll of a running run already reads. A file it cannot read is a
value it does not report.

**The engine keeps the most a box used, once the box ends.** The node driving a
box keeps the highest reading its polls saw, reads the box once more as it
kills it, and then appends the box's use to its seat's record in the
coordination store (`box_use` in the positions register, one record per seat),
so every node of the fleet asks the same size. The record keeps the seat's last
10 boxes, oldest first, each with when it was read. The register keeps no age
of its own; a use older than the rule's 7 days no longer counts and is dropped
at the seat's next write, so the uses expire without one. A use dated further
ahead of the reading node's clock than two nodes' clocks may differ (twice the
fleet's assumed hour of skew) does not count either, and is dropped the same
way. A box nothing was read of adds nothing, so the seat keeps its last size. A
pod the kernel ended for its memory (`OOMKilled`) used its whole memory
ceiling, which is kept as that box's memory, by the node that drove it or,
after a restart, by the node that finds the pod and reads its seat off it. A
removed seat's record goes with it on the next apply. A node appends a seat's
uses one at a time, so two of its boxes of one seat ending at once both count.
Two nodes ending boxes of one seat at once each write the record whole, so the
later write wins and the earlier box's use is lost; it is one box of ten, and
the next box adds its own.

**The seat rides the pod.** The pod carries its seat's agent id as the
annotation `crewlet.ai/box-seat`, and nothing else of the seat. A node that
restarted, applied a new configuration, or finds a box another node made knows
the box only from its pod, so the annotation is what attributes the box's
reading to its seat; without it, every box that outlived its engine would add
nothing. A check's box carries no seat.

**The rule.** For each resource, the request is the most any of the seat's
kept boxes used in the last 7 days, plus 15%, rounded up to 100 millicores or
128 MiB, held within `[default_size, ceiling]`. With no reading in that window,
the request is `default_size`. A box made for a check belongs to no seat and
requests `default_size`.

**A learned size the cluster does not grant is asked for once more at the
default.** Where the namespace's quota has no room for a box at its learned
size, or no node takes its pod within the ten minutes a start may take, the
ungranted pod is removed and the box is asked for at `default_size`. A box that
starts at the default runs as any other, and the engine logs
`kubernetes_box_size_not_granted` with the size the cluster refused; where the
default is not granted either, the run is held as before and its words name
the learned size, why it was refused, and the default's refusal (within the
hour that follows, the node asks only for the default, and a refusal reads as
a full namespace's). A box that
asked for the default is not asked for again. So a seat whose uses outgrew
what the namespace or its nodes can grant, after a box the kernel ended at the
ceiling for instance, still gets a box. For an hour after such a refusal, the
node starts that seat's boxes at the default without asking for the learned
size: a refusal costs the start budget where no node takes the pod, and paying
it on every box would hold each of the seat's runs ten minutes. After the hour,
the learned size is asked for again, so room the cluster has since freed is
used within the hour. The note is the node's alone, kept in its memory: another
node, or the same one after a restart, asks for the learned size once before it
falls back.

**A box that reaches its memory ceiling says so.** The run's words name the
ceiling (`providers.sandbox.kubernetes.ceiling`) and its size, on every read
while the pod is held, and the job is recorded lost as `box_out_of_memory`, so
the run that carries its round on is told why. A loss of that kind counts
against the round's two, as any loss does.

## Why the obvious alternative is wrong

The obvious alternative is to read usage from the cluster's metrics API
(`metrics.k8s.io`). It would need metrics-server in every cluster and a wider
role for the engine's account, and it keeps a pod's working set at a
resolution of a minute or so, too coarse to see the peak that decides whether a
box fits. The helper samples the box's own cgroup every five seconds, and
already answers the engine on every poll.

Learning on the pod rather than in the store would need `patch` of pods, which
ADR-0192 refuses the engine. Learning in the node's memory alone would have
two nodes of one fleet ask two sizes for one seat, and forget everything at a
restart.

Sizing a box from the latest box alone would shrink a seat after one light
run and grow it again after the next heavy one. Ten boxes, about a day of a
busy seat's runs, keep a heavy run in ten in the size. A week's horizon lets a
seat that went quiet start again from the default.

## Security notes

The helper runs as the box's own user, so code in the box can change what the
helper reports. That moves only its own seat's request, and only within
`[default_size, ceiling]`: the limit is the ceiling either way, and the quota
still bounds the namespace. The engine accepts the field from a kubernetes box
alone. A remote service's `usage` is not read, a negative value is read as
unread, and a reading past the ceiling counts as the ceiling. The engine's
account in the cluster is unchanged. A learned request the cluster does not
grant is asked for once more at the default, so code that drives its own
seat's request up (by reaching the ceiling on purpose, say) cannot keep the
seat from a box; it costs that seat one refused request, or the start budget
where no node takes the pod, once an hour on each node.

## What this does not decide

How a cluster meters what a box used is its operator's decision. A box whose
seat's work outgrows the ceiling is ended by the kernel, as before. Changing
the size of a running box is not decided here; its size is decided once, when
the box is made.
