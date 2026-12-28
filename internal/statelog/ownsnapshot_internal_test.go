package statelog

import (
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
		refused bool
	}{
		"no rows, on the log":                 {at: 4, taken: 4},
		"rows past it, on the log":            {rows: 6, stored: 6, at: 4, taken: 4},
		"rows past it, not on the log":        {rows: 9, stored: 9, at: 4, taken: 4, refused: true},
		"rows past it, of another record":     {rows: 6, stored: 7, at: 4, taken: 4, refused: true},
		"trimmed past it":                     {rows: 6, stored: 6, at: 1, taken: 1, refused: true},
		"trimmed up to it":                    {rows: 6, stored: 6, at: 2, taken: 2},
		"the log doesn't hold its last":       {rows: 6, stored: 6, at: 4, taken: 5, refused: true},
		"nor does it, and that is asked":      {rows: 6, stored: 6, at: 9, taken: 9, asks: true},
		"asked, and written on past it":       {rows: 6, stored: 6, at: 4, taken: 5, asks: true},
		"the rows were re-anchored since":     {gen: 1, rows: 6, stored: 6, at: 4, taken: 4, asks: true, refused: true},
		"of a log built again":                {rows: 6, stored: 6, at: 4, taken: 4, created: live.Add(-time.Hour), refused: true},
		"of one built again, and that asked":  {rows: 6, stored: 6, at: 4, taken: 4, created: live.Add(-time.Hour), asks: true},
		"of a log that each node has its own": {rows: 9, stored: 9, at: 4, taken: 4, each: true},
		"of such a log, trimmed past it":      {rows: 6, stored: 6, at: 1, taken: 1, each: true, refused: true},
		"of such a one built again":           {rows: 6, stored: 6, at: 4, taken: 4, created: live.Add(-time.Hour), each: true, whole: true},
		"of such a one re-anchored since":     {gen: 1, rows: 6, stored: 6, at: 4, taken: 4, each: true, refused: true},
		"the log was re-anchored, no rows":    {at: 9, taken: 9, asks: true, open: 1, refused: true},
	} {
		if c.created.IsZero() {
			c.created = live
		}
		if c.rows > 0 {
			rowsAt(t, estate, name, live, c.gen, c.rows, atHour(c.stored))
		}
		m := Manifest{TakenAt: live, Domains: map[string]DomainPosition{"probe": {Stream: name, Seq: c.at,
			StreamCreatedAt: c.created, CheckpointStoredAt: atHour(c.taken)}}}
		own := OwnLog{Log: log, Created: live, First: 3, Last: 6, Generation: c.open, Asks: c.asks, EachOwn: c.each}
		if c.whole {
			own.First = 0
		}
		err := OwnSnapshotFits(t.Context(), estate, m, map[string]OwnLog{"probe": own})
		if (err != nil) != c.refused || c.refused && !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v, want it refused by name: %v", name, err, c.refused)
		}
	}
	m := Manifest{TakenAt: live, Domains: map[string]DomainPosition{}}
	if err := OwnSnapshotFits(t.Context(), estate, m, map[string]OwnLog{"probe": {Log: log, Created: live, First: 1, Last: 6}}); err == nil {
		t.Error("a snapshot with no rows of a log is put back over it, though that is whole")
	}
}
