package coord

import "time"

// BoxPods is what the company's boxes on Kubernetes use together, and how much of
// their namespace's quota they have taken, as the node that counts them last read
// it (ADR-0197). Each runs in a pod of its own, on a machine no node of the fleet
// is on, so no node's [machine.Reading] holds it.
type BoxPods struct {
	// At is when they were read, by the API server's clock: of two nodes' readings
	// the later is the newer, whatever their own clocks say.
	At time.Time `json:"at"`

	// Runs, Checks and Questions are how many boxes there are that have not ended, by
	// what each is for: an agent's run, a change's check, or questions to Ask Crewlet.
	Runs      int `json:"runs"`
	Checks    int `json:"checks"`
	Questions int `json:"questions"`

	// Measured is how many of them the cluster says the use of, and Cores and Memory
	// what those use together, nil where it says none's. A box has no sample for its
	// first minute or so, and none has one in a cluster that serves no pod metrics.
	Measured int      `json:"measured"`
	Cores    *float64 `json:"cores,omitempty"`
	Memory   *int64   `json:"memory_bytes,omitempty"`

	// Quota is what bounds them all, nil where that could not be read.
	Quota *BoxQuota `json:"quota,omitempty"`
}

// BoxQuota is what the namespace's quota holds the boxes to, each nil where none
// does: how many pods there are, and the processors and memory they asked for, and
// may grow to, when they were made. It counts what a box may take, never what it
// uses.
type BoxQuota struct {
	Pods           *QuotaTaken `json:"pods,omitempty"`
	RequestsCores  *QuotaTaken `json:"requests_cores,omitempty"`
	RequestsMemory *QuotaTaken `json:"requests_memory_bytes,omitempty"`
	LimitsCores    *QuotaTaken `json:"limits_cores,omitempty"`
	LimitsMemory   *QuotaTaken `json:"limits_memory_bytes,omitempty"`
}

// QuotaTaken is how much of one thing a quota has given out, and the most it may.
type QuotaTaken struct {
	Used float64 `json:"used"`
	Hard float64 `json:"hard"`
}

// Share is how much of it is taken, 0 to 1, and all of one that gives nothing: the
// next box is refused at either.
func (q QuotaTaken) Share() float64 {
	if q.Hard <= 0 {
		return 1
	}
	return min(max(q.Used/q.Hard, 0), 1)
}

// LatestBoxPods is the newest of records' readings of the boxes on Kubernetes, nil
// where none has one: two nodes say one for as long as their duty takes to move.
func LatestBoxPods(records map[string]NodeStatusRecord) *BoxPods {
	var latest *BoxPods
	for _, r := range records {
		if r.BoxPods != nil && (latest == nil || r.BoxPods.At.After(latest.At)) {
			latest = r.BoxPods
		}
	}
	return latest
}
