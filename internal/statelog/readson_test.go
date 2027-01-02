package statelog_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// WHETHER AN EVICTED NODE CAN READ ON IS JUDGED AS THAT NODE JUDGES IT ITSELF: by the record its rows end at where the log holds it, by
// the record of its own reanchor where it hasn't read that yet, and by the trim's row where that took the very one. A row that names no
// record there leaves it open, and the node goes on; one that can't be read leaves it unknown.
//
// Mutations: ask the log alone; ask no trim's row; pass over that it names another record; take a silent row, or an unread one, for a
// yes or for a no; count one that ends below the first record's place, or past the log's end; leave out its own reanchor's record;
// have one read on that can't say where its rows are.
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
		opener statelog.Opener
		bad    bool // its row can't say where its rows are
	}{
		"its own reanchor's record is on the log, unread": {seq: 7, stored: at(7), trim: names(at(5)), want: yes, opener: statelog.Opener{Seq: 8, StoredAt: at(8)}},
		"it can't say where its rows are":                 {seq: 7, stored: at(7), trim: names(at(5)), want: no, bad: true},
		"another stands in that one's place":              {seq: 7, stored: at(7), trim: names(at(5)), want: no, opener: statelog.Opener{Seq: 8, StoredAt: at(80)}},
		"it ends at the last one trimmed":                 {seq: 5, stored: at(5), trim: names(at(5)), want: yes},
		"another record was trimmed in its place":         {seq: 5, stored: at(5), trim: names(at(50)), want: no},
		"it ends below that":                              {seq: 4, stored: at(4), trim: names(at(5)), want: no},
		"it ends at a record on the log":                  {seq: 7, stored: at(7), trim: names(at(5)), want: yes},
		"the log holds another in its place":              {seq: 7, stored: at(70), trim: names(at(5)), want: no},
		"it ends past the log's end":                      {seq: 10, stored: at(10), trim: names(at(5)), want: no},
		"it ends past the log's end, naming no record":    {seq: 10, stored: time.Time{}, trim: names(at(5)), want: no},
		"the trim's row doesn't say which": {seq: 5, stored: at(5), trim: func(context.Context, time.Time, uint64) (statelog.Removed, error) {
			return statelog.Removed{Unstated: true}, nil
		}, want: untold},
		"no trim's row is there": {seq: 5, stored: at(5), trim: func(context.Context, time.Time, uint64) (statelog.Removed, error) {
			return statelog.Removed{}, nil
		}, want: untold},
		"the trim's row can't be read": {seq: 5, stored: at(5), trim: func(context.Context, time.Time, uint64) (statelog.Removed, error) {
			return statelog.Removed{Unstated: true}, unread
		}, want: unknown},
		"nor does it have to be, on the log": {seq: 7, stored: at(7), trim: func(context.Context, time.Time, uint64) (statelog.Removed, error) {
			return statelog.Removed{Unstated: true}, unread
		}, want: yes},
	} {
		in := statelog.ReanchorInputs{Stream: "S", StreamCreatedAt: created, FirstSeq: log.first, LastSeq: log.last,
			Followed: &statelog.Followed{Generation: 1},
			Others: []statelog.RegisterRow{{Node: "node-a", Evicted: true, Opener: tc.opener, Unplaced: tc.bad,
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
