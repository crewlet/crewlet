package sandbox

import "github.com/crewlet/crewlet/internal/coord"

// BoxKeeper is the process of a box's host that makes its keep ([PendingRun.BoxKeeper]).
type BoxKeeper struct {
	Node string `json:"node"`
	// Boot is the process, as the node's presence names it: one that ended makes no keep.
	Boot string `json:"boot"`
	// At is when it last said so, on the runs bucket's clock.
	At coord.Stored[coord.InRuns] `json:"at,omitzero"`
}
