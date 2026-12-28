package coord

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// AN ADMISSION SAYS THAT A NODE MAY BE PUBLISHING, for what may run only while none is: the files'
// move to a bucket. A handshake rather than an absence check, since a client that is closed retires
// nothing that the broker has queued, and a node that isn't heard of may still write.

// Admission is one node's positive record that it is about to publish.
//
// NO TTL, EVER: a node whose admission expired while it went on publishing would be invisible to who
// looks for one. A crashed process's admission is withdrawn by the next process of its node, which alone
// can tell that it is the later one: a data node in service replaces it with its own, and any other
// withdraws it once neither the node's presence nor the record of the nodes away says that the process
// it names runs. That of a node that never runs again counts no more once somebody says so, and again as
// soon as the node does anything ([NodeRetirement.Stands]).
type Admission struct {
	// NodeID is who admitted itself, and the key.
	NodeID string `json:"node_id"`

	// Incarnation is the process that holds it. A late cleanup deletes an
	// admission only against this value, so it cannot remove a newer
	// process's.
	Incarnation string `json:"incarnation"`

	At time.Time `json:"at"`

	// StoredAt is the instant the store took it, by the clock a retirement is stored by
	// ([NodeRetirement.StoredAt]). Filled by every read, never written.
	StoredAt Stored[InPositions] `json:"-"`
}

// AdmissionRecords is the fleet's admissions.
type AdmissionRecords interface {
	// PutAdmission records that a node is about to publish, and
	// ForgetAdmission withdraws it: by its own process on an orderly
	// shutdown after publishers drain, or by the node's NEXT process once the
	// one named has ended. Always conditional on the incarnation, so neither
	// can remove a newer process's.
	PutAdmission(ctx context.Context, a Admission) error
	Admissions(ctx context.Context) ([]Admission, error)
	ForgetAdmission(ctx context.Context, nodeID, incarnation string) error
}

// AdmissionClass is the class an admission is filed under in the positions register, the bucket with no
// age: one that expired would hide a publisher.
const AdmissionClass = "admitted"

// AdmissionKey addresses one node's admission. Per node rather than per stream, because it is about which
// processes run.
func AdmissionKey(nodeID string) string { return DocumentKey(AdmissionClass, nodeID) }

// Validate reports why an admission cannot be written.
func (a Admission) Validate() error {
	switch {
	case strings.TrimSpace(a.NodeID) == "":
		return fmt.Errorf("coord: an admission names no node — it is the key")
	case !plainWithin(a.NodeID, MaxNodeIDBytes) || !plainWithin(a.Incarnation, MaxIncarnationBytes):
		return fmt.Errorf("coord: an admission names a node or process past its bound (%d and %d "+
			"plain bytes)", MaxNodeIDBytes, MaxIncarnationBytes)
	case strings.TrimSpace(a.Incarnation) == "":
		return fmt.Errorf("coord: node %s admitted itself with no incarnation: a "+
			"late cleanup deletes an admission only against this value, and an "+
			"empty one would let it remove a newer process's", a.NodeID)
	}
	return nil
}
