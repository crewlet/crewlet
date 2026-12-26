package jetstream

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/shortcopy"
)

// ONE THAT CAN'T TELL ITS GROUP YET ISN'T OFF: while its broker starts it is kept, since its copies
// may be the ones that count, and once its streams are off it goes. A server that runs standalone
// stands in for the one that starts: its streams are on, and it reports no group.
//
// Mutation: whoever reports no group counted as off.
func TestAMemberThatReportsNoGroupYetIsKept(t *testing.T) {
	t.Parallel()
	e, err := startEmbedded(t.Context(), Config{ClusterName: "alone", ServerName: "a"})
	if err != nil {
		t.Fatalf("start the member: %v", err)
	}
	t.Cleanup(e.shutdown)
	e.copies = &shortcopy.Watch{}
	err = e.watchList(t.Context())
	e.copies = nil
	if err != nil {
		t.Fatalf("have it answer the others: %v", err)
	}
	q := &Queue{embedded: e}
	if _, err := q.LeaveCluster(t.Context(), false); !errors.Is(err, ErrMetaGroupDown) {
		t.Errorf("a member that can't report its group yet leaves with %v, want ErrMetaGroupDown", err)
	}
	if err := e.ns.ShutdownJetStream(); err != nil {
		t.Fatal(err)
	}
	if _, err := q.LeaveCluster(t.Context(), false); err != nil {
		t.Errorf("a member with its streams off is kept: %v", err)
	}
}
