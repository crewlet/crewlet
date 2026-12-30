package artifactupload

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord/kv/kvtest"
)

// THE NEXT LEASE SUCCEEDS THE LAST ONE'S RUN, even where the record of their numbers was lost between the two.
//
// Mutation: count on from the record alone.
func TestTheNextLeaseSucceedsTheLastAcrossALoss(t *testing.T) {
	t.Parallel()
	older, newer := kvtest.AcrossALoss(t)
	now := time.Now()
	under := func(epoch int64) *run {
		return &run{claim: claimant{Run: "r", Epoch: epoch},
			lease: &finalizeLease{mono: func() time.Time { return now }, epoch: epoch, through: now.Add(time.Minute)}}
	}
	if err := under(newer).succeeds(&record{ID: "u", Claim: claimant{Run: "first", Epoch: older}}); err != nil {
		t.Errorf("the run under %d may not take up what one under %d left: %v", newer, older, err)
	}
	if err := under(older).succeeds(&record{ID: "u", Claim: claimant{Run: "next", Epoch: newer}}); err == nil {
		t.Errorf("the run under %d takes back what the one under %d has", older, newer)
	}
}
