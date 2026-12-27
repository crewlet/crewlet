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
  - `internal/sandbox.TestAStalePassFilesNoFoldedBox`
  - `internal/sandbox.TestAFullShardFoldsNoBoxEarly`
  - `internal/sandbox.TestTheMeterRemovesAnEndedPodItsNodeLeft`
  - `internal/sandbox.TestAnEndedPodsEndIsWhatItsRecordSays`
  - `internal/sandbox.TestABoxPodCarriesNoFinalizerAndGoesAtOnce`
  - `internal/engine.TestTheBoxMeterCountsTheCellOnlyUnderItsDuty`
  - `internal/coord.TestAGoneBoxIsFoldedAfterTheRetentionAndTheSumNeverFalls`
  - `internal/coord.TestAFullShardNeverFoldsABoxEarly`
  - `internal/coord.TestAReadingIsStaleHalfTheRetentionBeforeTheLastPass`
  - `internal/coord.TestTheWidestBoxMeterShardFitsASmallValue`
  - `internal/coord/kv.TestFleetContract`
  - `internal/coord/memory.TestFleetContract`
  - `internal/coord/kv.TestEveryPositionsFamilyIsDeclaredAtTheBoundItsWidestRecordFits`
  - `internal/api.TestTheUsageTotalsCarryTheBoxMeterRoundedOnceSummed`
  - `internal/api.TestABoxMeterHoldingLessThanTheMarkBeginsANewEpoch`
  - `internal/api.TestTwoNodesAnsweringWhileTheMeterWritesMintNoEpoch`
  - `internal/sandbox.TestATimedReadIsTheAPIServersClock`
  - `internal/sandbox.TestAMetricsSampleIsReadInWholeMillicoresAndMiBRoundedDown`
  - `internal/sandbox.TestABoxWhoseNodeLeftTheFleetIsEndedByTheMeter`
  - `internal/sandbox.TestAHomeCountsItsBoundCapacityAndItsRequestUntilBound`
  - `internal/sandbox.TestAHomeCountsWhileItWaitsAndStopsAtItsDeletion`
  - `internal/sandbox.TestAGoneHomeIsFoldedWithoutTheSumFalling`
  - `internal/sandbox.TestAFullShardCountsWhatItFilesAndLeavesTheRest`
  - `internal/sandbox.TestAStalePassFilesNoHome`
  - `internal/sandbox.TestAHomesFigureIsHeldAtTheLargest`
  - `internal/sandbox.TestAPassOfTheHomeCellCountsEachHomeAtItsBoundSizeOnTheAPIServersClock`
  - `internal/api.TestTheUsageTotalsCarryTheBoxHomeMeter`
  - `internal/sandbox.TestAPassSaysWhatTheBoxesUseTogether`
  - `internal/sandbox.TestAPassSaysHowMuchOfEachQuotaOnABoxIsTaken`
  - `internal/sandbox.TestAQuotaThatCannotBeReadIsNotSaidToBeNone`
  - `internal/sandbox.TestAPassThatFailedSaysWhatItRead`
  - `internal/engine.TestTheNodeThatCountsTheBoxesOnKubernetesSaysWhatTheyUse`
- **Measured:** a box meter shard at its widest (43 boxes of 64-byte UIDs, every figure and instant at its largest, and its last pass) is 14,708 bytes, and a box home meter shard at its widest (109 homes) 16,230, within the positions register's small value bound of 16,384. Both hash unevenly to their 32 shards: simulated, some box meter shard is likely full from about 850 boxes, live and retained, of the 1,376 it files, and some home shard 0.3% of the time at 2,400 homes and 11% at 2,700, of the 3,488.
- **Tag-status:** unreleased

## The decision

**What the `kubernetes` cell's boxes used is four cumulative meters on the
usage totals** (`GET /operate/v1/usage/totals`,
[ADR-0190](0190-usage-totals-are-each-nodes-day-meters-kept-past-the-horizon.md)):
`box_seconds`, the time box pods ran; `box_cpu_above_default_millicore_seconds`,
the CPU they used above the block's `default_size`; and
`box_memory_above_default_mib_seconds`, the memory they held above it; and
`box_home_gib_seconds`, the storage their home claims held. Each is a raw
total. The first three are kept in milliseconds and rounded down to whole
seconds once summed; a home's figure is rounded down to whole GiB-seconds once,
from its bytes, so no total saturates short of millions of homes at the 1 TiB
ceiling for a century.

**One node at a time counts them: the box meter.** The `box-meter` duty, a
`workers` singleton, runs every 15 seconds; every node whose configuration
reaches the `kubernetes` cell builds it, whatever its roles, so a node that
holds `workers` alone meters too. Each pass lists every box pod in the boxes namespace,
whichever node made it and for whatever purpose, deleting ones included, and
takes the API server's `Date` as the pass's time, never this node's clock. It
then raises each box's figures in the box meter's shards in the coordination
store:

- **Box time comes from the pod's own record.** It runs from the pod's start
  to the earlier of its end once it ended (the last finish of its
  containers, else the last change of its conditions) and its deletion less
  its grace period once deleted, else the API server's time; an ended pod
  whose record says no end counts nothing more. A figure is raised to what the record says,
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
- **Nothing a box reports about itself is counted.** Every figure is the pod's
  record or the cluster's metrics. Each sample also raises the box's peak CPU
  and memory on its entry, which size its seat's next box
  ([ADR-0194](0194-a-kubernetes-box-asks-for-what-its-seats-last-boxes-used.md)).

**A box is counted in full before its pod goes.** The node that ends a box
reads its pod and the API server's time, and counts it to its end before it
deletes the pod. An ended pod whose end cannot be counted is kept, and is
counted and deleted when the node next reaches it. A kill still stops the box
where the count fails, and logs `kubernetes_box_end_not_counted`: the box
keeps what the meter counted at its last good pass. The count fails when the
coordination store or the API server does, and the meter then fails too, so
such a kill loses what the box used since that pass, and a box that lived
only while counts failed is not counted. A pod removed by another party
between two passes loses at most the time since the last pass. Only the node
that made a box pod deletes it once it ends, so **the meter deletes an ended
pod no node removed**: ten minutes after it ended, by its UID, once its
figures are filed. A node that left, or one whose name changed, then holds none
of the meter's room.
**The meter also ends a running box whose node left the fleet.** Each pass
asks, once a node, how long each node of its own fleet that owns a box pod not
yet ended (the pod's `crewlet.ai/box-owner` annotation, `<fleet>/<node>`) has run
no engine; a box whose node has been silent for the host grace and four polls, by
the fleet's one count of it
([ADR-0065](0065-a-local-box-is-driven-by-the-node-that-launched-it.md)), is
counted to its end and deleted by its UID, its peaks kept for its seat. A node nobody can answer for is not judged,
and another fleet's box never is.
**So no box pod carries a finalizer**, and the block's `finalizers` setting is
removed: a deleted box pod goes at once and frees its room in the quota.

**The figures are kept per box, in fixed shards that only grow.** The
positions register's `box_meter` class holds 32 shards, each filing up to 43
boxes by their pod's UID (the shard is the UID's FNV-1a hash), never swept. A
box the meter finds gone stays filed for five minutes, longer than any node
takes from reading a pod to counting its end, so a late count raises the box's
own entry. It is then folded into its shard's folded figures in the same
write, so a shard's sum never falls. A gone box is never folded early: a full
shard logs `kubernetes_box_meter_full`, and the box it has no room for goes
uncounted until a gone box there is folded.

**A stalled pass or count never files a folded box.** Each pass and each count
of a box's end gives up after 45 seconds, well within the retention. Each
shard records the API server's time of the pod list of the last pass that
changed it. A pass whose list is older moves no gone mark there, and one
older by half the retention, or a count whose reading is, files no box there
and only raises the boxes the shard files, so a pass that stalled, or a
paused process, cannot file again a box folded since it read the pods. A
holder whose pass fails gives the duty back for a peer to take. The meter
counts every box pod in the namespace, which the engine manages alone.

**A box's home is counted by the same pass, apart from its pod.** A kept home
is a claim that outlives its pod, waiting for its conversation's next turn,
so pod time does not count it. Each pass also lists the fleet's home claims
and raises each one's figure, its size times its life from its creation to
its deletion, else to the API server's time, owned by a box or waiting alike.
Its size is its volume's capacity once bound, which a provisioner may round up
past the request, and its request until then. The `box_home_meter` class
holds them in 32 shards of up to 109 homes, by the claim's UID, filed, folded
and judged stale as a box is. No node counts a claim's end: a claim deleted
between two passes loses at most the time since the last.

**The same pass says what the boxes use now**, which no node can: each measures
the machine it runs on, and a box's pod is on another. It says how many are open,
what the cluster measures of them together, and how much of the namespace's quota
they have taken, on a row of the counting node's status record
(`box_pods_status.<node>`,
[ADR-0175](0175-a-coordination-read-is-given-the-time-its-bytes-take-to-cross.md)).
It is a reading, not a count: the next one replaces it, and a pass that reads none
withdraws it. The quota is read last and nothing else waits on it, so an engine
whose account may not list quotas counts as before and says the quota is not known.
What the cluster's machines use is not read: that takes rights on the whole cluster,
and the engine has them in its boxes' namespace alone.

**The totals read the meter after the epoch's mark, from the store's leader.**
A box or box home meter that holds less than the largest totals answered under
the epoch proves the store lost figures, and begins a new epoch as a copy that
went back does. The meters' buckets are restored with the rest of the estate, and a
restore mints a new epoch, as ADR-0190 decides.

## Why the obvious alternative is wrong

The obvious alternative is for each node to count the boxes it drives. A node
that leaves for good takes the count of its live boxes with it, and a box
another node finds after a restart has two counters or none. One reader of
every pod's record counts every box once, whichever node made it.

Reading the box's own cgroup from inside it would let code in the box change
what it reports. The pod's record and the kubelet's metrics are the
cluster's.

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
