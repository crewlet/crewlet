package metrics

// nodeInstruments is the instruments of the machine a node runs on. The node
// itself is the exporter's resource, never an attribute.
func nodeInstruments() []Instrument {
	return []Instrument{
		// ---- the processors -------------------------------------------
		{
			Name: NodeCPUCores, Kind: KindGauge, Unit: UnitCount,
			Shows: "The processors this node may use: its machine's, or fewer " +
				"where a limit or a pin holds it to fewer. It is what " +
				"`crewlet.node.cpu.used` is held against, and like every " +
				"`crewlet.node` figure it is read every 15 seconds and has no " +
				"series where the machine does not give it.",
		},
		{
			Name: NodeCPUUsed, Kind: KindGauge, Unit: UnitCount,
			Shows: "How many of `crewlet.node.cpu.cores` were busy since the " +
				"reading before, by any process on the machine or, where a " +
				"quota limits the node, by what counts against it. Held at all " +
				"of them for minutes, the runs and the engine on this node are " +
				"slowing each other down.",
		},
		{
			Name: NodeCPUIOWait, Kind: KindGauge, Unit: UnitCount,
			Shows: "The share of those processors' time, 0 to 1, they stood " +
				"idle with work waiting for a disk. High, the disk is what is " +
				"slow, and more processors help nothing. Absent under a CPU " +
				"quota, whose count is not told it.",
		},
		{
			Name: NodeCPUSteal, Kind: KindGauge, Unit: UnitCount,
			Shows: "The share of the same time, 0 to 1, their host gave to " +
				"other virtual machines. Any that lasts is a host with more " +
				"machines on it than it has processors for, which nothing on " +
				"this node can put right. Absent as `crewlet.node.cpu.iowait` is.",
		},
		{
			Name: NodeLoadAverage, Kind: KindGauge, Unit: UnitCount,
			Attributes: []string{"window"},
			Shows: "How much work was running or waiting to, averaged by the " +
				"kernel over the last 1, 5 and 15 minutes (`window`: `1m`, " +
				"`5m`, `15m`). Past `crewlet.node.cpu.cores`, work is queuing; " +
				"the three together say whether it is growing. Absent where the " +
				"node may use less than its whole machine.",
		},
		// ---- memory ---------------------------------------------------
		{
			Name: NodeMemoryTotal, Kind: KindGauge, Unit: UnitBytes,
			Shows: "The memory this node may use: its machine's, or the limit " +
				"on it where that is less.",
		},
		{
			Name: NodeMemoryUsed, Kind: KindGauge, Unit: UnitBytes,
			Shows: "Memory that cannot be had back without ending or swapping " +
				"something. The file cache, which the kernel drops when asked, " +
				"is not in it, so a climb here is work that really holds more.",
		},
		{
			Name: NodeMemoryAvailable, Kind: KindGauge, Unit: UnitBytes,
			Shows: "What this node may still take: the rest of " +
				"`crewlet.node.memory.total_bytes`, or less where the machine, " +
				"or a limit others count against too, has less left. Near " +
				"nothing, the kernel ends a process to get some back, and a run " +
				"or the engine itself is gone without a word of why.",
		},
		{
			Name: NodeSwapTotal, Kind: KindGauge, Unit: UnitBytes,
			Shows: "The swap this node may use, 0 where it has none.",
		},
		{
			Name: NodeSwapUsed, Kind: KindGauge, Unit: UnitBytes,
			Shows: "How much of `crewlet.node.swap.total_bytes` is in use. " +
				"Climbing, the node is short of memory and slows down before " +
				"anything on it is ended.",
		},
		// ---- what Crewlet itself uses ---------------------------------
		{
			Name: NodeOwnCPUUsed, Kind: KindGauge, Unit: UnitCount,
			Attributes: []string{"of"},
			Shows: "How many processors Crewlet itself kept busy, by `of`: " +
				"`engine` (this node's own process and what it runs outside any " +
				"box), `runs` (the boxes its agents' runs work in, together) and " +
				"`checks` (those a change is checked in). What " +
				"`crewlet.node.cpu.used` is above their sum is other programs', " +
				"where the node may use its whole machine. A box on Kubernetes is " +
				"on another machine and in none of them.",
		},
		{
			Name: NodeOwnMemoryUsed, Kind: KindGauge, Unit: UnitBytes,
			Attributes: []string{"of"},
			Shows: "The memory each of them holds, file cache left out, by `of` " +
				"as `crewlet.node.own.cpu.used`. With " +
				"`crewlet.node.memory.available_bytes` low, it says whether " +
				"fewer runs at once would help or something else has the memory.",
		},
		// ---- the volumes ----------------------------------------------
		{
			Name: NodeVolumeTotal, Kind: KindGauge, Unit: UnitBytes,
			Attributes: []string{"holds"},
			Shows: "The size of the volume a thing this node keeps is on, by " +
				"`holds`: `store` (its databases), `snapshots`, `stream` (its " +
				"part of the embedded broker), `git_cache`, `boxes` (what its " +
				"runs work in), `harnesses` (their sign-ins and conversations), " +
				"`backups` and `temp`. Things on one volume each report that " +
				"volume, and one kept on several reports the fullest.",
		},
		{
			Name: NodeVolumeUsed, Kind: KindGauge, Unit: UnitBytes,
			Attributes: []string{"holds"},
			Shows: "What is taken of `crewlet.node.volume.total_bytes`, by " +
				"anything on that volume.",
		},
		{
			Name: NodeVolumeFree, Kind: KindGauge, Unit: UnitBytes,
			Attributes: []string{"holds"},
			Shows: "What this node may still write there, which is less than " +
				"the rest where some is kept for root. At nothing, what it " +
				"`holds` can no longer be written: the store's is a node that " +
				"can take no more work, a box's is a run whose build fails.",
		},
		{
			Name: NodeVolumeRead, Kind: KindCounter, Unit: UnitBytes,
			Attributes: []string{"holds"},
			Shows: "Bytes read off the disk under each volume, by anything on " +
				"the machine. Beside `crewlet.node.cpu.iowait`, it says whether " +
				"a slow node is one that asks a lot of its disk or one whose " +
				"disk gives little. No series for a volume on no disk of this " +
				"machine, such as a network mount, nor on macOS.",
		},
		{
			Name: NodeVolumeWritten, Kind: KindCounter, Unit: UnitBytes,
			Attributes: []string{"holds"},
			Shows: "Bytes written to the disk under each volume, counted as " +
				"`crewlet.node.volume.read_bytes` is.",
		},
		// ---- the network ----------------------------------------------
		{
			Name: NodeNetworkIn, Kind: KindCounter, Unit: UnitBytes,
			Shows: "Bytes that came in over the network, to anything on the " +
				"machine or in the node's container, loopback left out. A rate " +
				"that stands at the link's speed is what a slow clone, download " +
				"or model answer was waiting for.",
		},
		{
			Name: NodeNetworkOut, Kind: KindCounter, Unit: UnitBytes,
			Shows: "Bytes that went out, counted as " +
				"`crewlet.node.network.in_bytes` is.",
		},
		// ---- waiting --------------------------------------------------
		{
			Name: NodePressure, Kind: KindGauge, Unit: UnitCount,
			Attributes: []string{"resource"},
			Shows: "The share of the time, 0 to 1, some work stood waiting for a " +
				"processor (`cpu`), for memory (`memory`) or for a disk (`io`), by " +
				"`resource`, as Linux counts it (pressure stall information). It " +
				"tells a machine that is busy from one that is too small: with " +
				"every core in use and none of this, nothing is held up. Absent " +
				"where the kernel does not count it: on macOS, and for a limit " +
				"set through control groups v1.",
		},
	}
}

// boxPodInstruments is the instruments of the boxes on Kubernetes, which run on
// machines no node reads.
func boxPodInstruments() []Instrument {
	return []Instrument{
		{
			Name: BoxPodsOpen, Kind: KindGauge, Unit: UnitCount,
			Attributes: []string{"for"},
			Shows: "The boxes open on Kubernetes, by what they are `for`: `run` " +
				"(an agent's run), `check` (a change's) or `question` (Ask " +
				"Crewlet's, one of which may be waiting for the next question). " +
				"One node counts them, " +
				"every 15 seconds, and is the only one to report them or any " +
				"other `crewlet.box_pods` figure. No node does where the company " +
				"has no boxes there or the cluster does not answer.",
		},
		{
			Name: BoxPodsCPUUsed, Kind: KindGauge, Unit: UnitCount,
			Shows: "How many processors those boxes use together, by the " +
				"cluster's metrics server. One it has not measured yet, as in a " +
				"box's first minute, is not in the sum, and there is no series " +
				"while boxes are open and none is measured.",
		},
		{
			Name: BoxPodsMemoryUsed, Kind: KindGauge, Unit: UnitBytes,
			Shows: "The memory they hold together, measured as " +
				"`crewlet.box_pods.cpu.used` is.",
		},
		{
			Name: BoxPodsQuotaTaken, Kind: KindGauge, Unit: UnitCount,
			Attributes: []string{"resource"},
			Shows: "How much of the quota on the boxes' namespace is taken, 0 to " +
				"1, by `resource` as Kubernetes names it: `pods`, " +
				"`requests.cpu`, `requests.memory`, `limits.cpu` or " +
				"`limits.memory`. A run whose box needs more than is left waits " +
				"until one ends or the quota is raised. No series for what no " +
				"quota limits, nor where the engine's account may not read it.",
		},
	}
}
