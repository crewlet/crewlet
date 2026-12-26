package statelog

import (
	"testing"
	"time"
)

// A REANCHOR STOPS JUDGING AT THE RECORD OF A RESTORED ONE AFTER IT, for rows that read the log by what
// a generation record says as for those that went through it: a node left behind in a generation that one
// passed still has its gate counted, once the log was cut again further down.
//
// Mutation: take each reanchor as the record says it, with no end.
func TestRowsThatFollowARecordStopJudgingWhereItSaysTheLogWasCutAgain(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	f := &Followed{Opener: Opener{Generation: 3, Seq: 3}, Rows: []ReanchoredRows{
		{Opened: 3, From: 2, Restored: true, Seq: 3, StoredAt: opened.Add(time.Hour)},
		{Opened: 2, Restored: true, Seq: 9, StoredAt: opened},
	}}
	for seq, void := range map[uint64]bool{2: true, 10: false} {
		if _, got := f.stands().voids(1, seq, true); got != void {
			t.Errorf("a gate of generation 1 at %d is void: %v, want %v, by the reanchor whose log was cut again at 3", seq, got, void)
		}
	}
}
