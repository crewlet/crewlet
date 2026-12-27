package coord

import (
	"context"
	"fmt"
	"time"
)

// A NODE'S CLOCK ROW is how a node without the `data` role has its clock
// measured against the fleet's (internal/engine, fleetclock.go): it writes the
// row on every beat, stamped by its own clock, and the register's stream
// leader stores it, so the one leader that stamps the data nodes' positions
// rows stamps it too. A data node is measured off its positions row and writes
// none. For the same reason the later that either of a node's two rows says is when an
// engine last ran there (silence.go there). In the positions register, never a bucket of its own: a second bucket
// has a stream of its own, led by whichever member it elects, and an offset
// taken against another member's clock is off by the two members' disagreement.

// NO AGE AND NO REMOVAL, as the positions rows and capture stamp records
// beside it: a row stored outside the measure's freshness window counts for
// nothing, and never joins the fleet's median. Bounded by the node ids a fleet
// has ever run, each distinct and stable per process (docs/concepts/scaling.md):
// crewlet-operator names a node by its StatefulSet pod, so a pool's name times
// the most replicas it ran.

// NodeClock is one node's clock row, as the register holds it.
type NodeClock struct {
	// NodeID is the node, and the key.
	NodeID string `json:"node_id"`

	// At is when the node wrote it, by ITS OWN clock; zero has the store's
	// client fill it, in the writer's process from the same clock.
	At time.Time `json:"at"`

	// AckWithin is how long the node's previous write of this row took from
	// its stamp to the store's acknowledgement ([NodePositions.AckWithin]).
	AckWithin time.Duration `json:"ack_within,omitempty"`

	// LastRan is as on the positions row ([NodePositions.LastRan]).
	LastRan Stored[InPositions] `json:"last_ran,omitzero"`

	// StoredAt is the instant the store took the row, by the store's clock
	// (on the KV backend the register's stream leader's), filled by every
	// [ClockRegister.Clocks] and never written. ZERO ON A ROW NOTHING READ
	// BACK, which a reader takes as nothing measured.
	StoredAt Stored[InPositions] `json:"-"`
}

// Ran is when an engine last ran on c's node ([NodePositions.Ran]).
func (c NodeClock) Ran() Stored[InPositions] { return lastRan(c.LastRan, c.StoredAt) }

// Validate reports why a row cannot be written.
func (c NodeClock) Validate() error {
	switch {
	case c.NodeID == "" || !plainWithin(c.NodeID, MaxNodeIDBytes):
		return fmt.Errorf("coord: a clock row needs the node id it is keyed by: at most %d plain bytes",
			MaxNodeIDBytes)
	case c.AckWithin < 0:
		return fmt.Errorf("coord: node %s's clock row says its last write was acknowledged %v before "+
			"its stamp", c.NodeID, c.AckWithin)
	}
	return nil
}

// ClockClass is the key class a node's clock row is filed under in the
// positions register.
const ClockClass = "clock"

// ClockKey is a node's clock row's key in the register.
func ClockKey(nodeID string) string { return DocumentKey(ClockClass, nodeID) }

// ClockRegister is the fleet's clock rows.
type ClockRegister interface {
	// PutClock writes this node's row, replacing it. A plain write: only the
	// node writes its own key.
	PutClock(ctx context.Context, c NodeClock) error

	// Clocks reads every node's row, each with the instant the store took it.
	Clocks(ctx context.Context) ([]NodeClock, error)
}
