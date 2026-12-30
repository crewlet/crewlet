package statelog_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// WHETHER AN EVICTED NODE CAN READ ON IS JUDGED AS THAT NODE JUDGES IT ITSELF: by the record its rows end at where the log holds it,
// and by the trim's row where that took the very one. A row that names no record there leaves it open, and the node goes on; one that
// can't be read leaves it unknown.
//
// Mutations: ask the log alone; ask no trim's row; pass over that it names another record; take a silent row, or an unread one, for a
// yes or for a no; count one that ends below the first record's place, or past the log's end.
func TestWhoCanReadOnIsJudgedAsItJudgesItself(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	at := func(minute int) time.Time { return created.Add(time.Duration(minute) * time.Minute) }
	log := &timedLog{first: 6, last: 9, stored: map[uint64]time.Time{6: at(6), 7: at(7), 8: at(8), 9: at(9)}}
	names := func(last time.Time) statelog.RemovedOf {
		return func(context.Context, time.Time, uint64) (statelog.Removed, error) {
			return statelog.Removed{Below: 6, LastAt: last, LeftAt: at(6)}, nil
		}
	}
	unread := errors.New("the floor's bucket didn't answer")
	const no, yes, untold, unknown = "it can't", "it can", "it can, and may lack some", "nobody knows"
	for name, tc := range map[string]struct {
		seq    uint64
		stored time.Time
		trim   statelog.RemovedOf
		want   string
	}{
		"it ends at the last one trimmed":              {5, at(5), names(at(5)), yes},
		"another record was trimmed in its place":      {5, at(5), names(at(50)), no},
		"it ends below that":                           {4, at(4), names(at(5)), no},
		"it ends at a record on the log":               {7, at(7), names(at(5)), yes},
		"the log holds another in its place":           {7, at(70), names(at(5)), no},
		"it ends past the log's end":                   {10, at(10), names(at(5)), no},
		"it ends past the log's end, naming no record": {10, time.Time{}, names(at(5)), no},
		"the trim's row doesn't say which": {5, at(5), func(context.Context, time.Time, uint64) (statelog.Removed, error) {
			return statelog.Removed{Unstated: true}, nil
		}, untold},
		"no trim's row is there": {5, at(5), func(context.Context, time.Time, uint64) (statelog.Removed, error) {
			return statelog.Removed{}, nil
		}, untold},
		"the trim's row can't be read": {5, at(5), func(context.Context, time.Time, uint64) (statelog.Removed, error) {
			return statelog.Removed{Unstated: true}, unread
		}, unknown},
		"nor does it have to be, on the log": {7, at(7), func(context.Context, time.Time, uint64) (statelog.Removed, error) {
			return statelog.Removed{Unstated: true}, unread
		}, yes},
	} {
		in := statelog.ReanchorInputs{Stream: "S", StreamCreatedAt: created, FirstSeq: log.first, LastSeq: log.last,
			Followed: &statelog.Followed{Generation: 1},
			Others: []statelog.RegisterRow{{Node: "node-a", Evicted: true,
				Held: statelog.HeldRecord{StreamCreatedAt: created, Generation: 1, Seq: tc.seq, StoredAt: tc.stored}}}}
		on, err := in.ReadOnBy(t.Context(), statelog.LogPlaces{Log: log, Trim: statelog.TrimWord{Of: tc.trim, Exact: true}})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		got := no
		for _, r := range on {
			switch {
			case r.Unread != nil:
				got = unknown
			case r.Untold:
				got = untold
			default:
				got = yes
			}
		}
		if got != tc.want {
			t.Errorf("%s: %s, want: %s", name, got, tc.want)
		}
	}
}
