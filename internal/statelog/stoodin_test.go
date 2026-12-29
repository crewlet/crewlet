package statelog_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// A READ'S BARRIER IS NOTHING TO LOSE, so neither a node's row nor its snapshot's manifest names one: both say the newest
// record that the rows hold, below a checkpoint which the barrier moved. Rows that hold none have read nothing yet.
//
// Mutation: name the checkpoint's record in either.
func TestWhatANodeHadReadIsNeverABarrier(t *testing.T) {
	t.Parallel()
	h := newApplyHarness(t, probeDomain{})
	barrier(h, 1, probeStoredAt(1))
	placeReanchor(t, h.estate, 1, 0, 0, statelog.Opener{Seq: 1, StoredAt: probeStoredAt(1)}) // the harness stands in 1
	reads := func(through, want uint64) {
		t.Helper()
		if err := h.run(through); err != nil {
			t.Fatalf("run through %d: %v", through, err)
		}
		stood, err := statelog.StoodIn(t.Context(), h.estate, probeDomain{})
		if err != nil || stood.Seq != want || want > 0 && !stood.StoredAt.Equal(probeStoredAt(want)) {
			t.Errorf("at %d the row says %+v (%v), want record %d", through, stood, err, want)
		}
		at, err := statelog.Cursors(t.Context(), h.estate)
		if file := at[probeStream]; err != nil || file.Position.Seq != through || file.Holds.Seq != want {
			t.Errorf("at %d the copy says %+v (%v), want the checkpoint there and record %d", through, file, err, want)
		}
	}
	reads(1, 0)
	h.fetch.offer(2, env(2, "edit", "2", "op-2", nil))
	barrier(h, 3, probeStoredAt(3))
	reads(3, 2)
}
