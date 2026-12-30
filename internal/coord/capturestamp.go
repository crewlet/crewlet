package coord

import (
	"context"
	"fmt"
	"time"
)

// A NODE'S CAPTURE STAMP RECORD says, past its presence, the capture stamp
// version its build asks again whole when it settles a run's row
// ([NodeStatus.CaptureStampVersion]): a take keeps a capture's media apart,
// or a session at the kept bound, only once every node that may settle the run
// says a version reading it, and an offline node (a seats-only one has no positions row) says it nowhere
// else. Every node writes its own as it starts, before it claims presence.
//
// NO AGE AND NO REMOVAL, as the positions rows beside it: the version is what
// the node asks on its return. A node that was removed and is out counts no
// more ([NodeRemoval.Gone]), and does again once it writes its record anew.

// CaptureStampRecord is one node's record, as the register holds it.
type CaptureStampRecord struct {
	// NodeID is the node, and the key.
	NodeID string `json:"node_id"`

	// CaptureStampVersion is the version the node's build asks again whole;
	// zero is a node not saying.
	CaptureStampVersion int `json:"capture_stamp_version"`

	// At is when the node wrote it, by its own clock.
	At time.Time `json:"at"`

	// StoredAt is the instant the store took it, by the clock a removal
	// is stored by ([NodeRemoval.StoredAt]). Filled by every read, never
	// written.
	StoredAt Stored[InPositions] `json:"-"`
}

// Validate reports why a record cannot be written.
func (r CaptureStampRecord) Validate() error {
	switch {
	case r.NodeID == "" || !plainWithin(r.NodeID, MaxNodeIDBytes):
		return fmt.Errorf("coord: a capture stamp record needs the node id it is keyed by: "+
			"at most %d plain bytes", MaxNodeIDBytes)
	case r.CaptureStampVersion < 0:
		return fmt.Errorf("coord: node %s's capture stamp version %d is below zero, which "+
			"is a node not saying", r.NodeID, r.CaptureStampVersion)
	}
	return nil
}

// CaptureStampClass is the key class a node's record is filed under in the
// positions register.
const CaptureStampClass = "capture_stamp"

// CaptureStampKey is a node's record's key in the register.
func CaptureStampKey(nodeID string) string { return DocumentKey(CaptureStampClass, nodeID) }

// CaptureStampRecords is the fleet's record of the capture stamp version each
// node asks again whole.
type CaptureStampRecords interface {
	// PutCaptureStamp writes this node's record, replacing it. A plain write:
	// only the node writes its own key.
	PutCaptureStamp(ctx context.Context, r CaptureStampRecord) error

	// NodeRecords reads what the register holds of every node ([NodeRecords]), as far as read asks for it.
	NodeRecords(ctx context.Context, read NodeRecordsRead) (NodeRecords, error)
}

// NodeRecords is what the positions register holds of every node: its position
// row, its clock row, its capture stamp record, its admission to publish and its
// removal, each with the instant the store took it. READ TOGETHER, in one listing:
// who may read a record or write one, and when a node last ran, turn on several of them,
// two listings may be answered by replicas that stand apart, and one costs a round trip
// however few keys it answers.
type NodeRecords struct {
	Positions     []NodePositions
	Clocks        []NodeClock
	CaptureStamps []CaptureStampRecord
	Admissions    []Admission
	Removals      []NodeRemoval

	// Unread is each node whose position row doesn't decode, with nothing but its id and the instant the store
	// took that row: its node wrote none since, and an engine last ran there no later as far as the row can say.
	Unread []NodePositions
}

// NodeRecordsRead is which of them a reader goes by. All of them together cross a slow
// link in seconds, so it names no other. The zero value reads none.
type NodeRecordsRead struct {
	Positions, Clocks, CaptureStamps, Admissions, Removals bool

	// Unread has a position row that doesn't decode named in [NodeRecords.Unread], where the read fails on it
	// otherwise: for a reader that says what it does about such a node.
	Unread bool
}
