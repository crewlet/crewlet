package statelog

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// placesLog is a log of which only the record at each of these sequences is asked, by the instant it was stored at.
type placesLog struct {
	ReanchorStream
	holds map[uint64]time.Time
}

func (l placesLog) At(_ context.Context, seq uint64) (string, []byte, time.Time, bool, error) {
	storedAt, ok := l.holds[seq]
	return "", nil, storedAt, ok, nil
}

// ROWS THAT GO ON NAME WHAT THEY LEFT OUT AS LONG AS THE LOG HOLDS IT, OR NOTHING SAYS THAT IT DOESN'T. Either word is
// enough: another record in its place says it where no reanchor does, and a reanchor says it once a trim took that place.
//
// Mutations: drop only what is read again; ask the reanchors alone; ask the log alone; take a place that a trim took
// for another record; hold only the newest against the log.
func TestRowsDropWhatTheyLeftOutOnceTheLogLostIt(t *testing.T) {
	t.Parallel()
	const stream = "CREWLET_NAMES_LOG"
	same, other := consumedInstant, func(seq uint64) time.Time { return consumedInstant(seq).Add(time.Hour) }
	for name, tc := range map[string]struct {
		left           []uint64
		holds          map[uint64]time.Time
		last           uint64
		cursor, parted uint64
		from           uint64
	}{
		"nothing was left out":                     {last: 20, cursor: 12, from: 13},
		"the log holds it":                         {left: []uint64{8}, holds: map[uint64]time.Time{8: same(8)}, last: 20, cursor: 12, from: 13},
		"they read it again":                       {left: []uint64{8}, holds: map[uint64]time.Time{8: same(8)}, last: 20, cursor: 6, from: 7},
		"the log ends below it":                    {left: []uint64{8}, last: 6, cursor: 12, from: 7},
		"another is in its place":                  {left: []uint64{8}, holds: map[uint64]time.Time{8: other(8)}, last: 20, cursor: 12, from: 8},
		"others are in the place of the later two": {left: []uint64{5, 7, 8}, holds: map[uint64]time.Time{5: same(5), 7: other(7), 8: other(8)}, last: 20, cursor: 12, from: 7},
		"a trim took it":                           {left: []uint64{8}, last: 20, cursor: 12, from: 13},
		"a trim took it, and a reanchor says that the log had lost it":   {left: []uint64{8}, last: 20, cursor: 12, parted: 7, from: 7},
		"the log holds it, and a reanchor says that it lost a later one": {left: []uint64{8}, holds: map[uint64]time.Time{8: same(8)}, last: 20, cursor: 12, parted: 9, from: 9},
		"another is in its place, and a reanchor says it of a later one": {left: []uint64{8}, holds: map[uint64]time.Time{8: other(8)}, last: 20, cursor: 12, parted: 9, from: 8},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			estate, names := consumedEstate(t, stream)
			if err := estate.Tx(t.Context(), func(tx *sql.Tx) error {
				for _, seq := range tc.left {
					rec := Record{Position: Position{Stream: stream, Seq: seq}, StoredAt: same(seq)}
					if err := names.nameLeftOut(t.Context(), tx, rec); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("name what was left out: %v", err)
			}
			deps := ReanchorDeps{DB: estate, Stream: placesLog{holds: tc.holds}}
			from, err := deps.leftOutPast(t.Context(), names, ReanchorInputs{LastSeq: tc.last}, tc.cursor, tc.parted)
			if err != nil || from != tc.from {
				t.Fatalf("the rows drop what they left out from sequence %d on (%v), want from %d on", from, err, tc.from)
			}
		})
	}
}

// ONLY A LOSS THAT STANDS TAKES WHAT WAS LEFT OUT: one that is over, since a longer copy came back, left the records
// where they were, and one from before these rows took nothing of what they read since.
//
// Mutations: ask one that is over; ask one that these rows stand after; take the newest one's word alone.
func TestAReanchorSaysWhereRowsPartedFromTheLogWhileItsLossStands(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		rows reanchorRows
		from uint64
	}{
		"no reanchor":                          {nil, 0},
		"one that lost nothing":                {reanchorRows{{opened: 2}}, 0},
		"one that lost some":                   {reanchorRows{{opened: 2, lacked: 7}}, 7},
		"one that is over":                     {reanchorRows{{opened: 2, lacked: 7, end: 9}}, 0},
		"one that stands, over one that is":    {reanchorRows{{opened: 3, lacked: 9}, {opened: 2, lacked: 7, end: 9}}, 9},
		"two, the earlier from further down":   {reanchorRows{{opened: 3, lacked: 9}, {opened: 2, lacked: 7}}, 7},
		"two, the later from further down":     {reanchorRows{{opened: 3, lacked: 7}, {opened: 2, lacked: 9}}, 7},
		"one that these rows stand after":      {reanchorRows{{opened: 1, lacked: 7}}, 0},
		"one since, over one they stand after": {reanchorRows{{opened: 2, lacked: 9}, {opened: 1, lacked: 7}}, 9},
	} {
		if from := tc.rows.parted(1); from != tc.from {
			t.Errorf("%s: rows of generation 1 parted from the log at %d, want %d", name, from, tc.from)
		}
	}
}
