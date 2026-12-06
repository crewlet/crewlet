# ADR-0197: The fleet counts every kubernetes box once, from its pod's record and the cluster's resource metrics

- **Status:** accepted
- **Authority:** `internal/sandbox`
- **Enforced-by:**
  - `internal/sandbox.TestBoxTimeIsReadOffThePodsRecordOnce`
  - `internal/sandbox.TestABoxThatRanWhileNoMeterDidIsCountedInFull`
  - `internal/sandbox.TestCPUAndMemoryAreChargedAboveTheDefaultOncePerSample`
  - `internal/sandbox.TestAMissedReadingIsNotCharged`
  - `internal/sandbox.TestEveryBoxIsCountedOnceAcrossARestartAndANodeChange`
  - `internal/sandbox.TestAnEndedBoxIsCountedBeforeItsPodGoes`
  - `internal/sandbox.TestABoxPodCarriesNoFinalizerAndGoesAtOnce`
  - `internal/engine.TestTheBoxMeterCountsTheCellOnlyUnderItsDuty`
  - `internal/coord.TestAGoneBoxIsFoldedAfterTheRetentionAndTheSumNeverFalls`
  - `internal/coord.TestAFullShardFoldsGoneBoxesEarlyThenRefuses`
  - `internal/coord/kv.TestFleetContract`
  - `internal/coord/memory.TestFleetContract`
  - `internal/coord/kv.TestEveryPositionsFamilyIsDeclaredAtTheBoundItsWidestRecordFits`
  - `internal/kubeapi.TestATimedReadAnswersTheServersClockAndRefusesNone`
  - `internal/kubeapi.TestPodMetricsAreListedAndARefusalIsItsStatus`
  - `internal/kubeapi.TestAQuantityIsReadExactlyAndRoundedDown`
  - `internal/api.TestTheUsageTotalsCarryTheBoxMeterRoundedOnceSummed`
  - `internal/api.TestABoxMeterHoldingLessThanTheMarkBeginsANewEpoch`
  - `internal/api.TestTwoNodesAnsweringWhileTheMeterWritesMintNoEpoch`
- **Measured:** a shard at its widest (56 boxes of 64-byte UIDs, every figure at its largest) fits the positions register's small value bound, so the 32 shards file 1,792 boxes at once, live and retained.
- **Tag-status:** unreleased

## The decision

**What the `kubernetes` cell's boxes used is three cumulative meters on the
usage totals** (`GET /operate/v1/usage/totals`,
[ADR-0190](0190-usage-totals-are-each-nodes-day-meters-kept-past-the-horizon.md)):
`box_seconds`, the time box pods ran; `box_cpu_above_default_millicore_seconds`,
the CPU they used above the block's `default_size`; and
`box_memory_above_default_mib_seconds`, the memory they held above it. Each is
a raw total, kept in milliseconds and rounded down to whole seconds once
summed.

**One node at a time counts them: the box meter.** The `box-meter` duty, a
`workers` singleton, runs every 15 seconds; every node whose configuration
reaches the `kubernetes` cell builds it, whatever its roles, so a node that
holds `workers` alone meters too. Each pass lists every box pod in the boxes namespace,
whichever node made it and for whatever purpose, deleting ones included, and
takes the API server's `Date` as the pass's time, never this node's clock. It
then raises each box's figures in the box meter's shards in the coordination
store:

- **Box time comes from the pod's own record.** It runs from the pod's start
  to its end: the last finish of its containers once it ended, else the last
  change of its conditions; its deletion less its grace period once deleted;
  else the API server's time. A figure is raised to what the record says,
  never added to, so a pass run again, on a restarted node or on two nodes
  while the duty moves, counts nothing twice. A pod that ran while no meter
  did is counted in full from its record when a meter next reads it.
- **CPU and memory come from the cluster's resource metrics API**
  (`pods.metrics.k8s.io` for the boxes namespace). Each sample is charged once,
  over its own window, or less where the last sample charged or the pod's
  start is nearer. It is charged only above `default_size`, each container
  and the pod held to the block's `ceiling`, which the pod cannot pass. A
  stretch with no sample charges nothing. Where the cluster serves no pod
  metrics, or the engine's account may not read them, CPU and memory stay
  still, box time goes on, and the engine logs
  `kubernetes_box_metrics_unavailable` once, and
  `kubernetes_box_metrics_available` once they return.
- **Nothing a box reports about itself is counted.** Its helper's cgroup
  reading sizes its own seat's next box
  ([ADR-0194](0194-a-kubernetes-box-asks-for-what-its-seats-last-boxes-used.md))
  and nothing else.

**A box is counted in full before its pod goes.** The node that ends a box
reads its pod and the API server's time, and counts it to its end before it
deletes the pod. An ended pod whose end cannot be counted is kept, and is
counted and deleted when the node next reaches it. A kill still stops the box
where the count fails, and logs `kubernetes_box_end_not_counted`: the meter
has counted the box to its last pass, at most one interval short. A pod
removed by another party between two passes loses at most that interval.
**So no box pod carries a finalizer**, and the block's `finalizers` setting is
removed: a deleted box pod goes at once and frees its room in the quota.

**The figures are kept per box, in fixed shards that only grow.** The
positions register's `box_meter` class holds 32 shards, each filing up to 56
boxes by their pod's UID (the shard is the UID's FNV-1a hash), never swept. A
box the meter finds gone stays filed for five minutes, longer than any node
takes from reading a pod to counting its end, so a late count raises the box's
own entry. It is then folded into its shard's folded figures in the same
write, so a shard's sum never falls. A full shard folds its gone boxes early
to file a new one. Where every box it files is live, the meter logs
`kubernetes_box_meter_full`, and that box goes uncounted until a box the shard
files ends.

**The totals read the meter after the epoch's mark, from the store's leader.**
A box meter that holds less than the largest totals answered under the epoch
proves the store lost figures, and begins a new epoch as a copy that went back
does. The box meter's buckets are restored with the rest of the estate, and a
restore mints a new epoch, as ADR-0190 decides.

## Why the obvious alternative is wrong

The obvious alternative is for each node to count the boxes it drives. A node
that leaves for good takes the count of its live boxes with it, and a box
another node finds after a restart has two counters or none. One reader of
every pod's record counts every box once, whichever node made it.

The box's helper already reads the box's cgroup, but code in the box runs as
the helper's user and can change what it reports. The pod's record and the
kubelet's metrics are the cluster's.

A finalizer each box pod carries until a meter has read it would make the
meter's absence hold every deleted pod and its room in the quota for ever.
Counting a box before its pod is deleted gives the same guarantee and blocks
nothing.

Publishing box use on the usage log, as the day meters are, would make every
data node apply a figure only one reader can know. The box meter is the
fleet's single counter, so it lives where the fleet's single writers already
coordinate.

## What this does not decide

What the meters cost, and what limit closes the quota once they reach it: the
party that reads the totals decides that, and the cluster's operator closes
the quota. How fine a sample is: the metrics server's own window.
