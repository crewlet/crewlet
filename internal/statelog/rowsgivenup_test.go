package statelog_test

import (
	"context"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// evictionsProbe is the probe domain over rows that hold these evictions.
type evictionsProbe struct {
	evictingProbe
	rows []statelog.EvictionRow
}

func (p evictionsProbe) Evictions(context.Context, store.ReplicatedReader) ([]statelog.EvictionRow, error) {
	return p.rows, nil
}

// AN EVICTION GIVES UP WHAT THE NODE HELD BY THEN AND NOTHING THAT IT READ SINCE: by the order in which its rows read the two, or, of
// one that they never read, by the place where it says that the node stood. The broker's instants say it only where it names none, since
// they are those of two logs once one was deleted, and of a clock that may have run ahead.
//
// Mutations: take one for a word on all that the node holds; go by the log's last word where the rows read an earlier one; go by the
// instants alone; take a place in another log, or another record's, for one past these rows; take a last word for a place; drop what the
// rows say where the log says nothing any more, or names an earlier one; go by the instant of one that a reanchor brought along.
func TestAnEvictionGivesUpWhatWasHeldByThen(t *testing.T) {
	t.Parallel()
	stored := func(seq uint64) time.Time { return reanchorCreated.Add(time.Duration(seq) * time.Second) }
	held := func(seq uint64) statelog.ConsumedRecord {
		return statelog.ConsumedRecord{Generation: 3, Seq: seq, StoredAt: stored(seq)}
	}
	read := func(seq uint64) []statelog.EvictionRow {
		return []statelog.EvictionRow{{NodeID: "node-b", By: "ops", At: stored(seq),
			From: uint64(statelog.Position{Stream: probeStream, Generation: 3, Seq: seq}.Packed())}}
	}
	evicted := gateLine{writer: "node-a", gen: 3, node: "node-b", evicts: true}
	back := gateLine{writer: "node-a", gen: 3, node: "node-b"}
	plain := gateLine{writer: "node-a", gen: 3, plain: true}
	// names is the eviction that says where the node stood, in its log and at that record.
	names := func(at statelog.PeerStands) gateLine {
		return gateLine{writer: "node-a", gen: 3, node: "node-b", evicts: true, stands: &at}
	}
	stood := func(gen uint32, seq uint64) statelog.PeerStands {
		return statelog.PeerStands{StreamCreatedAt: reanchorCreated, Generation: gen, Seq: seq, StoredAt: stored(seq)}
	}
	elsewhere, other, lastWord := stood(3, 9), stood(3, 5), stood(3, 1)
	elsewhere.StreamCreatedAt, other.StoredAt, lastWord.SaidAt = reanchorCreated.Add(-time.Hour), stored(4), stored(1)
	// brought is a reanchor's record of an eviction at 9, by whose instant that came after all that the rows below hold but the last.
	brought := gateLine{writer: "node-c", gen: 4, opens: true, from: []uint32{3}, through: []uint32{3}, carries: "node-b", carried: stored(9)}
	lostOnLog := brought
	lostOnLog.since, lostOnLog.lost = 2, true
	older := held(9)
	older.Generation = 2
	for name, tc := range map[string]struct {
		lines        []gateLine
		late         time.Duration // how much later the broker stored them
		lost         []uint64
		to           int // the rows read the log up to there
		rows         []statelog.EvictionRow
		held         statelog.ConsumedRecord
		asked        bool // about an eviction that is still to come
		gave, stands bool
	}{
		"nothing read since":                                           {lines: []gateLine{evicted}, to: 1, rows: read(1), held: held(1), gave: true, stands: true},
		"a record read since":                                          {lines: []gateLine{evicted, plain}, to: 2, rows: read(1), held: held(2), stands: true},
		"one read since that the log lost":                             {lines: []gateLine{evicted}, to: 5, rows: read(1), held: held(5), stands: true},
		"evicted again, which the rows read":                           {lines: []gateLine{evicted, plain, evicted}, to: 3, rows: read(3), held: held(3), gave: true, stands: true},
		"evicted again, which they didn't":                             {lines: []gateLine{evicted, plain, evicted}, to: 2, rows: read(1), held: held(2), gave: true, stands: true},
		"evicted on the log alone":                                     {lines: []gateLine{plain, evicted}, to: 1, held: held(1), gave: true, stands: true},
		"there, on a broker from before the record":                    {lines: []gateLine{plain, evicted}, to: 1, held: held(9), stands: true},
		"the log lost the eviction":                                    {lines: []gateLine{evicted, plain}, lost: []uint64{1}, to: 2, rows: read(1), held: held(2), stands: true},
		"the log lost it, and nothing was read since":                  {lines: []gateLine{evicted, plain}, lost: []uint64{1}, to: 2, rows: read(1), held: held(1), gave: true, stands: true},
		"the log came back from before the second one":                 {lines: []gateLine{evicted, plain}, to: 5, rows: read(5), held: held(5), gave: true, stands: true},
		"it came back with an earlier one that they never read":        {lines: []gateLine{evicted, plain}, late: time.Second, to: 5, rows: read(5), held: held(5), gave: true, stands: true},
		"unread, and brought along by a reanchor":                      {lines: []gateLine{plain, brought}, to: 1, held: held(5), stands: true},
		"unread, and brought along to a restored log that lost it":     {lines: []gateLine{plain, lostOnLog}, to: 1, held: held(5), stands: true},
		"brought along, and the rows read it last":                     {lines: []gateLine{plain, brought}, to: 9, rows: read(9), held: held(9), gave: true, stands: true},
		"brought along, and the rows read on since":                    {lines: []gateLine{plain, brought}, to: 12, rows: read(9), held: held(12), stands: true},
		"unread, and names an earlier place":                           {lines: []gateLine{plain, names(stood(3, 1))}, late: time.Hour, to: 1, held: held(5), stands: true},
		"unread, and names this very place, on a clock that is behind": {lines: []gateLine{plain, names(stood(3, 5))}, to: 1, held: held(5), gave: true, stands: true},
		"unread, and names one past it, a read's":                      {lines: []gateLine{plain, names(stood(3, 6))}, to: 1, held: held(5), gave: true, stands: true},
		"unread, and names another record there":                       {lines: []gateLine{plain, names(other)}, late: time.Hour, to: 1, held: held(5), stands: true},
		"unread, and names a place in another log":                     {lines: []gateLine{plain, names(elsewhere)}, late: time.Hour, to: 1, held: held(5), stands: true},
		"unread, and names an earlier generation":                      {lines: []gateLine{plain, names(stood(2, 9))}, late: time.Hour, to: 1, held: held(5), stands: true},
		"unread, and the node re-anchored what it held":                {lines: []gateLine{plain, names(stood(3, 1))}, to: 1, held: older, gave: true, stands: true},
		"unread, and names a generation these rows aren't in":          {lines: []gateLine{plain, names(stood(4, 9))}, late: time.Hour, to: 1, held: held(5), stands: true},
		"unread, and names its last word, stored later":                {lines: []gateLine{plain, names(lastWord)}, late: time.Hour, to: 1, held: held(5), gave: true, stands: true},
		"unread, and names its last word, stored before":               {lines: []gateLine{plain, names(lastWord)}, to: 1, held: held(5), stands: true},
		"unread, and the node had no row":                              {lines: []gateLine{plain, names(statelog.PeerStands{})}, late: time.Hour, to: 1, held: held(5), gave: true, stands: true},
		"readmitted":                                                   {lines: []gateLine{evicted, back}, to: 1, rows: read(1), held: held(1)},
		"nobody evicted it":                                            {lines: []gateLine{plain}, to: 1, held: held(1)},
		"a record read since, and an eviction asked for":               {lines: []gateLine{evicted, plain}, to: 2, rows: read(1), held: held(2), asked: true, gave: true, stands: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			log := gateLogLate(tc.late, tc.lines...)
			log.forget(tc.lost...)
			var on statelog.StandingLog = log
			if tc.asked {
				on = statelog.Evicting(log, []string{"node-b"})
			}
			s := standingsOn(t, evictionsProbe{rows: tc.rows}, on, rowsAt(t, uint64(tc.to), reanchorCreated, tc.to).Reader())
			gave, stands, err := s.EvictedForGood(t.Context(), "node-b",
				statelog.Position{Stream: probeStream, Generation: tc.held.Generation, Seq: tc.held.Seq}, tc.held)
			if err != nil || gave != tc.gave || stands != tc.stands {
				t.Errorf("the eviction gave the rows up: %v, and is in force: %v (%v), want %v and %v", gave, stands, err, tc.gave, tc.stands)
			}
		})
	}
}
