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
  - `internal/sandbox.TestAMetricsSampleIsReadInWholeMillicoresAndMiBRoundedDown`
  - `internal/sandbox.TestALaunchRecordsItsNodeAndItsBoxRecordsItsTurn`
  - `internal/coord/kv.TestFleetContract`
  - `internal/coord/memory.TestFleetContract`
  - `internal/coord/kv.TestEveryPositionsFamilyIsDeclaredAtTheBoundItsWidestRecordFits`
  - `internal/engine.TestARemovedSeatLeavesNoBoxUse`
  - `internal/sandbox.TestASweptBoxsPeaksAreKeptForItsSeat`
  - `internal/coord.TestABoxMeterEntrysPeakIsNeverNegative`
  - `internal/machine.TestWhatARunUsedIsToldOnceItIsOver`
  - `internal/sandbox.TestAKeptBoxSaysItsRunIsOver`
  - `internal/engine.TestWhatARunUsedIsKeptForItsAgent`
- **Tag-status:** unreleased

## The decision

**A box starts small and grows by itself; nobody picks its size.** A box in
the `kubernetes` cell
([ADR-0192](0192-an-engine-on-kubernetes-starts-its-boxes-as-pods-itself-and-drives-them-over-exec.md))
requests what its seat's last boxes needed and is limited to the block's
`ceiling`. The request is never below `default_size` and never above the
ceiling. CPU and memory are learned apart.

**The box meter reads what a box used from the cluster's resource metrics.**
Each pass of the box meter
([ADR-0197](0197-the-fleet-counts-every-kubernetes-box-once.md)) lists the
pods' samples from `metrics.k8s.io`, the kubelet's reading of each pod's CPU
and memory working set (the memory in use less the inactive page cache the
kernel reclaims before it ends anything), and raises the box's peak CPU and
peak memory on its meter entry, each held to the ceiling, in whole millicores
and MiB rounded down. Where the cluster serves no metrics, nothing is read and
the seat keeps its size.

**The engine keeps the most a box used, once the box ends.** The node that
ends a box (its own node, or the meter's sweep where that node left the fleet)
reads the box's peaks off its meter entry as it counts the box to its end, and
then appends them to its seat's record in the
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
uses in one cell one at a time, so two of its boxes there ending at once both
count. Two nodes, or two cells of one node, ending boxes of one seat at once
each write the record whole, so the later write wins and the earlier box's use
is lost; it is one box of ten, and the next box adds its own.

**A box on a node's own machine is one of the seat's boxes too.** The node follows
each run's box there from one reading of its machine to the next, and once a
reading finds the run over (its box gone, kept for its conversation's next turn,
or already at work for that turn) it appends the most CPU and memory the box
used to the seat's record, and the CPU it used on average over the time it used
any. The record also adds up what those runs came to, which seats are spread over
the nodes by (ADR-3245). A run that starts and ends between two readings is not seen,
and a node that restarts follows the boxes it finds from then on. So a seat moved to
Kubernetes starts at the size its work already needed.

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

The obvious alternative is a helper in the box reading the box's own cgroup.
It would put the engine's binary in every box image, and code in the box runs
as the helper's user and could change what it reports. The metrics API is the
cluster's own reading, already listed every pass to charge what a box used
above its default size, and its resolution of a sample a pass catches a
build's sustained peak, which is what decides whether a box fits.

Learning on the pod rather than in the store would need `patch` of pods, which
ADR-0192 refuses the engine. Learning in the node's memory alone would have
two nodes of one fleet ask two sizes for one seat, and forget everything at a
restart.

Sizing a box from the latest box alone would shrink a seat after one light
run and grow it again after the next heavy one. Ten boxes, about a day of a
busy seat's runs, keep a heavy run in ten in the size. A week's horizon lets a
seat that went quiet start again from the default.

## Security notes

Code in the box can move its own seat's request only by using what it asks
for, and only within `[default_size, ceiling]`: the limit is the ceiling
either way, and the quota still bounds the namespace. The engine's account
lists `metrics.k8s.io` pods in the boxes namespace and nothing more. A learned
request the cluster does not grant is asked for once more at the default, so
code that drives its own
seat's request up (by reaching the ceiling on purpose, say) cannot keep the
seat from a box; it costs that seat one refused request, or the start budget
where no node takes the pod, once an hour on each node.

## What this does not decide

How a cluster meters what a box used is its operator's decision. A box whose
seat's work outgrows the ceiling is ended by the kernel, as before. Changing
the size of a running box is not decided here; its size is decided once, when
the box is made.
