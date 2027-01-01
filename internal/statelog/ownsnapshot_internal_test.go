package statelog

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// A SNAPSHOT IS PUT BACK ONLY WHERE NO LOG LOSES BY IT, and the refusal names each that does: what the rows hold past
// it has to be on the log, or be what the operator goes back for.
func TestAnOwnSnapshotFitsOnlyWhereNoLogLoses(t *testing.T) {
	t.Parallel()
	live := atHour(0)
	log := stoodLog{3: atHour(3), 4: atHour(4), 5: atHour(5), 6: atHour(6)}
	_, estate := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	for name, c := range map[string]struct {
		gen     uint32 // of the rows
		rows    uint64 // 0 for none
		stored  int
		at      uint64
		taken   int
		created time.Time
		asks    bool
		each    bool
		whole   bool   // the trim took nothing
		open    uint32 // the generation that the log is known to be in
		of      uint32 // the generation of the snapshot
		holds   uint64 // the newest record it holds, with barriers alone after it; 0 for its last
		below   uint64 // the trim's row is of one up to there; 0 for the one the log begins at
		left    int    // when the first record that the trim left was stored; 0 for that of the log's
		none    bool   // it holds none
		from    uint64 // where its rows go on from, where that isn't its last
		moved   bool   // that is so
		edge    int    // when the record that the trim took last was stored, 0 for the one that was there
		silent  bool   // the trim's row doesn't say
		dark    bool   // the rows' own checkpoint can't be read
		told    bool   // and something else says where they stand
		refused bool
	}{
		"no rows, on the log":                  {at: 4, taken: 4},
		"rows past it, on the log":             {rows: 6, stored: 6, at: 4, taken: 4},
		"rows past it, not on the log":         {rows: 9, stored: 9, at: 4, taken: 4, refused: true},
		"rows past it, of another record":      {rows: 6, stored: 7, at: 4, taken: 4, refused: true},
		"rows nobody can place":                {rows: 6, stored: 6, at: 4, taken: 4, dark: true, refused: true},
		"rows placed by another word":          {rows: 6, stored: 6, at: 4, taken: 4, dark: true, told: true},
		"and so not on the log":                {rows: 9, stored: 9, at: 4, taken: 4, dark: true, told: true, refused: true},
		"trimmed past it":                      {rows: 6, stored: 6, at: 1, taken: 1, refused: true},
		"trimmed up to it":                     {rows: 6, stored: 6, at: 2, taken: 2},
		"trimmed up to another record there":   {rows: 6, stored: 6, at: 2, taken: 2, edge: 9, refused: true},
		"up to it, by a row of another trim":   {rows: 6, stored: 6, at: 2, taken: 2, below: 4, refused: true},
		"up to it, and begins otherwise since": {rows: 6, stored: 6, at: 2, taken: 2, left: 9, refused: true},
		"trimmed up to it, and nobody says so": {rows: 6, stored: 6, at: 2, taken: 2, silent: true, refused: true},
		"trimmed up to the record it holds":    {rows: 6, stored: 6, at: 4, taken: 9, holds: 2, moved: true, from: 2},
		"up to another one than it holds":      {rows: 6, stored: 6, at: 4, taken: 9, holds: 2, edge: 9, refused: true},
		"the log doesn't hold its last":        {rows: 6, stored: 6, at: 4, taken: 5, refused: true},
		"nor does it, and that is asked":       {rows: 6, stored: 6, at: 9, taken: 9, asks: true},
		"asked, and written on past it":        {rows: 6, stored: 6, at: 4, taken: 5, asks: true},
		"the rows were re-anchored since":      {gen: 1, rows: 6, stored: 6, at: 4, taken: 4, asks: true, refused: true},
		"of a log built again":                 {rows: 6, stored: 6, at: 4, taken: 4, created: live.Add(-time.Hour), refused: true},
		"of one built again, and that asked":   {rows: 6, stored: 6, at: 4, taken: 4, created: live.Add(-time.Hour), asks: true},
		"of a log that each node has its own":  {rows: 9, stored: 9, at: 4, taken: 4, each: true},
		"of such a log, trimmed past it":       {rows: 6, stored: 6, at: 1, taken: 1, each: true, refused: true},
		"of such a one built again":            {rows: 6, stored: 6, at: 4, taken: 4, created: live.Add(-time.Hour), each: true, whole: true},
		"of such a one re-anchored since":      {gen: 1, rows: 6, stored: 6, at: 4, taken: 4, each: true, refused: true},
		"the log was re-anchored, no rows":     {at: 9, taken: 9, asks: true, open: 1, refused: true},
		"a barrier past the log's end":         {rows: 6, stored: 6, at: 9, taken: 9, holds: 4, moved: true, from: 4},
		"another record where the barrier was": {rows: 6, stored: 6, at: 6, taken: 9, holds: 4, moved: true, from: 4},
		"and no rows yet":                      {at: 9, taken: 9, holds: 4, moved: true, from: 4},
		"and rows that are not on the log":     {rows: 9, stored: 10, at: 8, taken: 8, holds: 4, refused: true},
		"the record before it is lost too":     {rows: 6, stored: 6, at: 9, taken: 9, holds: 7, refused: true},
		"nothing but barriers":                 {rows: 6, stored: 6, at: 9, taken: 9, none: true, whole: true, moved: true},
		"nothing else, and trimmed since":      {rows: 6, stored: 6, at: 9, taken: 9, none: true, refused: true},
		"nothing else, on a log built again": {rows: 6, stored: 6, at: 4, taken: 4, none: true, whole: true, moved: true,
			created: live.Add(-time.Hour)},
		"nothing else of its generation": {rows: 6, stored: 6, at: 9, taken: 9, of: 1, none: true, whole: true, refused: true},
	} {
		if c.created.IsZero() {
			c.created = live
		}
		holds := ConsumedRecord{Generation: c.of, Seq: c.at, StoredAt: atHour(c.taken)}
		if c.holds > 0 {
			holds.Seq, holds.StoredAt = c.holds, atHour(int(c.holds))
		}
		if c.none {
			holds = ConsumedRecord{}
		}
		if c.rows > 0 {
			rowsAt(t, estate, name, live, c.gen, c.rows, atHour(c.stored))
		}
		m := Manifest{TakenAt: live, Domains: map[string]DomainPosition{"probe": {Stream: name, Generation: c.of, Seq: c.at,
			StreamCreatedAt: c.created, CheckpointStoredAt: atHour(c.taken), Holds: holds}}}
		own := OwnLog{Log: log, Created: live, First: 3, Last: 6, Generation: c.open, Asks: c.asks, EachOwn: c.each}
		if c.told {
			own.Rows = &Checkpoint{At: Position{Stream: name, Seq: c.rows}, KeyedTo: live, StoredAt: atHour(c.stored)}
		}
		if c.dark {
			if err := estate.Tx(t.Context(), func(tx *sql.Tx) error {
				_, err := tx.ExecContext(t.Context(), `UPDATE statelog_cursor SET generation = 'g' WHERE stream = ?`, name)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		if c.edge == 0 {
			c.edge = 2
		}
		if c.below == 0 {
			c.below = 3
		}
		if c.left == 0 {
			c.left = int(c.below)
		}
		if own.Trim = (Removed{Below: c.below, LastAt: atHour(c.edge), LeftAt: atHour(c.left)}); c.silent {
			own.Trim = Removed{Unstated: true}
		}
		if c.whole {
			own.First, own.Trim = 0, Removed{}
		}
		places, err := OwnSnapshotFits(t.Context(), estate, m, map[string]OwnLog{"probe": own})
		if (err != nil) != c.refused || c.refused && !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v, want it refused by name: %v", name, err, c.refused)
		}
		if err != nil && strings.Contains(err.Error(), "ends at 0") {
			t.Errorf("%s: %v, want where the snapshot ends", name, err)
		}
		want := Placement{At: Position{Stream: name, Generation: c.of, Seq: c.from}, KeyedTo: live, Names: holds.StoredAt, From: c.of}
		if place, moved := places["probe"]; moved != c.moved || moved && place != want {
			t.Errorf("%s: its rows go on from %+v (%v), want %+v (%v)", name, place, moved, want, c.moved)
		}
	}
	m := Manifest{TakenAt: live, Domains: map[string]DomainPosition{}}
	if _, err := OwnSnapshotFits(t.Context(), estate, m, map[string]OwnLog{"probe": {Log: log, Created: live, First: 1, Last: 6}}); err == nil {
		t.Error("a snapshot with no rows of a log is put back over it, though that is whole")
	}
}

// ROWS STAND BACK ONLY OVER RECORDS THAT LEFT NOTHING: a subject whose anchor lies past where they are to stand was
// written by a record that the log lost, and its next write would be refused for good.
//
// Mutation: write the checkpoint whatever the anchors say.
func TestRowsStandBackOnlyOverTheFrameworksRecords(t *testing.T) {
	t.Parallel()
	_, estate := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	for stream, anchor := range map[string]uint64{"QUIET": 4, "WRITTEN": 6} {
		rowsAt(t, estate, stream, atHour(0), 0, 9, atHour(9))
		back := Checkpoint{At: Position{Stream: stream, Seq: 4}, KeyedTo: atHour(0), StoredAt: atHour(4)}
		err := estate.Tx(t.Context(), func(tx *sql.Tx) error {
			tab := tables{stream: stream}
			if err := tab.advanceAnchor(t.Context(), tx, "probe.task.t-1", Position{Stream: stream, Seq: anchor}); err != nil {
				return err
			}
			return tab.restCursor(t.Context(), tx, back, atHour(10))
		})
		if (err != nil) != (anchor > back.At.Seq) || err != nil && !strings.Contains(err.Error(), "probe.task.t-1") {
			t.Errorf("%s: %v, want it refused by its subject: %v", stream, err, anchor > back.At.Seq)
		}
		if err != nil {
			continue
		}
		if cp, _, err := CheckpointOf(t.Context(), estate, stream); err != nil || cp.At != back.At || !cp.StoredAt.Equal(back.StoredAt) {
			t.Errorf("%s: its rows stand at %+v (%v), want %+v", stream, cp, err, back)
		}
	}
}
