package statelog

import (
	"context"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// stoodLog is a log by when each record was stored.
type stoodLog map[uint64]time.Time

func (l stoodLog) At(_ context.Context, seq uint64) (string, []byte, time.Time, bool, error) {
	at, held := l[seq]
	return "", nil, at, held, nil
}

// A NODE STOOD IN A GENERATION BY A RECORD OF IT THAT THE LOG HOLDS, at the one that opened it or past it, whatever
// the clock of the broker that stored it said. A restore gives its number out again, and a log built again starts
// at the first: only where a restore took that record does its instant say which of two it was.
//
// Mutations: go by the number alone; leave out which log it was; go by the instant alone; by the record alone.
func TestANodeStoodOnlyInTheGenerationThatThisRecordOpened(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return live.Add(time.Duration(h) * time.Hour) }
	rec := openedGeneration{gen: 2, seq: 5, stored: at(5)}
	log := stoodLog{4: at(4), 5: at(5), 6: at(3), 7: at(7)}
	for name, tc := range map[string]struct {
		stood coord.StoodIn
		want  bool
	}{
		"nowhere":                       {},
		"at its record":                 {coord.StoodIn{StreamCreatedAt: live, Generation: 2, Seq: 5, StoredAt: at(5)}, true},
		"past it":                       {coord.StoodIn{StreamCreatedAt: live, Generation: 2, Seq: 7, StoredAt: at(7)}, true},
		"past it, by a clock behind":    {coord.StoodIn{StreamCreatedAt: live, Generation: 2, Seq: 6, StoredAt: at(3)}, true},
		"past it, taken by a restore":   {coord.StoodIn{StreamCreatedAt: live, Generation: 2, Seq: 8, StoredAt: at(8)}, true},
		"in another generation":         {coord.StoodIn{StreamCreatedAt: live, Generation: 1, Seq: 8, StoredAt: at(8)}, false},
		"below it, of one a trim ended": {coord.StoodIn{StreamCreatedAt: live, Generation: 2, Seq: 4, StoredAt: at(8)}, false},
		"in one a restore took":         {coord.StoodIn{StreamCreatedAt: live, Generation: 2, Seq: 8, StoredAt: at(4)}, false},
		"on the log that was deleted":   {coord.StoodIn{StreamCreatedAt: at(-9), Generation: 2, Seq: 8, StoredAt: at(8)}, false},
	} {
		if got, err := stoodAt(t.Context(), log, tc.stood, rec, live); err != nil || got != tc.want {
			t.Errorf("%s: stood there %v (%v), want %v", name, got, err, tc.want)
		}
	}
}
