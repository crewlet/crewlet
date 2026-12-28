package statelog

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// rowsAt puts a checkpoint of stream there, on the log created at created, at a record stored at stored.
func rowsAt(t *testing.T, db store.ReplicatedHandle, stream string, created time.Time, gen uint32, seq uint64, stored time.Time) {
	t.Helper()
	if err := db.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `
			INSERT INTO statelog_cursor (stream, generation, seq, stream_created_at, stored_at, updated_at, applied_fields)
			VALUES (?, ?, ?, ?, ?, 0, '[]')`,
			stream, int64(gen), int64(seq), store.EncodeTime(created), encodeInstant(stored))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// WHAT A NODE HAD READ IS LOST WHERE NEITHER ITS ROWS NOR THE LOG HOLD THAT RECORD, by the record and never by its
// number, and by whichever witness reaches furthest. A witness that can't be read asks over empty rows alone, and not
// beside the node's own word; asked, it stays asked though the rows fill up.
func TestWhatANodeHadReadIsLostOnlyWhereNothingHoldsIt(t *testing.T) {
	t.Parallel()
	live, gone, bad := atHour(0), atHour(0).Add(-time.Hour), errors.New("cut short")
	log := stoodLog{3: atHour(3), 4: atHour(4), 5: atHour(5), 6: atHour(6)} // begins at 3
	stood := func(gen uint32, seq uint64, stored int) coord.StoodIn {
		return coord.StoodIn{StreamCreatedAt: live, Generation: gen, Seq: seq, StoredAt: atHour(stored)}
	}
	says := func(by ReadWitness, s coord.StoodIn) KnownRead { return KnownRead{By: by, Stood: s} }
	asks := func(s coord.StoodIn) []KnownRead { return []KnownRead{{By: WitnessNode, Stood: s, Asked: true}} }
	other := stood(0, 9, 9)
	other.StreamCreatedAt = gone
	type rows struct {
		created time.Time
		gen     uint32
		seq     uint64
		stored  int
	}
	_, estate := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	for name, c := range map[string]struct {
		rows   *rows
		known  []KnownRead
		by     ReadWitness // "" for nothing lost
		unread bool
		names  int // the record its rows name beside the one they end with, 0 for none
	}{
		"nobody knows anything":                  {},
		"the log holds it":                       {known: []KnownRead{says(WitnessNode, stood(0, 6, 6))}},
		"a trim took it":                         {known: []KnownRead{says(WitnessNode, stood(0, 2, 2))}},
		"past the log's end":                     {known: []KnownRead{says(WitnessNode, stood(0, 9, 9))}, by: WitnessNode},
		"another record is there":                {known: []KnownRead{says(WitnessNode, stood(0, 6, 7))}, by: WitnessNode},
		"of a log that was deleted":              {known: []KnownRead{says(WitnessRegister, other)}, by: WitnessRegister},
		"the rows hold it":                       {rows: &rows{live, 0, 9, 9}, known: []KnownRead{says(WitnessNode, stood(0, 9, 9))}},
		"the rows are before it":                 {rows: &rows{live, 0, 6, 6}, known: []KnownRead{says(WitnessNode, stood(0, 9, 9))}, by: WitnessNode},
		"the rows went on past where it was":     {rows: &rows{live, 0, 6, 6}, known: []KnownRead{says(WitnessNode, stood(0, 5, 4))}, by: WitnessNode},
		"the rows were re-anchored past it":      {rows: &rows{live, 1, 3, 3}, known: []KnownRead{says(WitnessNode, stood(0, 9, 9))}},
		"the snapshot reaches furthest":          {known: []KnownRead{says(WitnessNode, stood(0, 6, 6)), says(WitnessSnapshot, stood(0, 9, 9))}, by: WitnessSnapshot},
		"a snapshot can't be read":               {known: []KnownRead{{By: WitnessSnapshot, Unread: bad}}, by: WitnessSnapshot, unread: true},
		"it can't, over rows":                    {rows: &rows{live, 0, 6, 6}, known: []KnownRead{{By: WitnessSnapshot, Unread: bad}}},
		"it can't, beside the node's own word":   {known: []KnownRead{says(WitnessNode, stood(0, 6, 6)), {By: WitnessSnapshot, Unread: bad}}},
		"it can't, and the register reads less":  {known: []KnownRead{says(WitnessRegister, stood(0, 6, 6)), {By: WitnessSnapshot, Unread: bad}}, by: WitnessSnapshot, unread: true},
		"rows at a barrier past it":              {rows: &rows{live, 0, 6, 6}, known: []KnownRead{says(WitnessNode, stood(0, 4, 4)), says(WitnessSnapshot, stood(0, 3, 3))}},
		"they are, and a trim took it":           {rows: &rows{live, 0, 6, 6}, known: []KnownRead{says(WitnessNode, stood(0, 2, 2))}},
		"at the log's end after such a trim":     {rows: &rows{live, 0, 2, 2}, known: []KnownRead{says(WitnessNode, stood(0, 1, 1))}},
		"no rows after such a trim":              {known: []KnownRead{says(WitnessNode, stood(0, 1, 1)), says(WitnessSnapshot, stood(0, 2, 2))}},
		"a record past the trim is gone":         {rows: &rows{live, 0, 2, 2}, known: []KnownRead{says(WitnessNode, stood(0, 7, 7))}, by: WitnessNode},
		"asked, and the rows filled up":          {rows: &rows{live, 0, 6, 6}, known: []KnownRead{{By: WitnessNode, Unread: bad}, {By: WitnessSnapshot, Unread: bad}}, by: WitnessSnapshot, unread: true},
		"asked, and the snapshot went away":      {rows: &rows{live, 0, 6, 6}, known: []KnownRead{{By: WitnessNode, Unread: bad}}, by: WitnessSnapshot, unread: true},
		"asked, and it is read, on the log":      {rows: &rows{live, 0, 6, 6}, known: []KnownRead{{By: WitnessNode, Unread: bad}, says(WitnessSnapshot, stood(0, 5, 5))}},
		"asked, and it is read, past the log":    {rows: &rows{live, 0, 6, 6}, known: []KnownRead{{By: WitnessNode, Unread: bad}, says(WitnessSnapshot, stood(0, 9, 9))}, by: WitnessSnapshot},
		"one snapshot is read and another can't": {known: []KnownRead{says(WitnessSnapshot, stood(0, 5, 5)), {By: WitnessSnapshot, Unread: bad}}, by: WitnessSnapshot, unread: true},
		"asked, and a trim passed it":            {rows: &rows{live, 0, 6, 6}, known: asks(stood(0, 2, 2)), by: WitnessNode},
		"it did, and no rows are left":           {known: asks(stood(0, 2, 2)), by: WitnessNode},
		"it did, and the rows end before it":     {rows: &rows{live, 0, 1, 1}, known: asks(stood(0, 2, 2)), by: WitnessNode},
		"it did, and the rows name it":           {rows: &rows{live, 0, 6, 6}, known: asks(stood(0, 2, 2)), names: 2},
		"it did, and they name another there":    {rows: &rows{live, 0, 6, 6}, known: asks(stood(0, 2, 1)), names: 2, by: WitnessNode},
		"it did, and they were re-anchored":      {rows: &rows{live, 1, 6, 6}, known: asks(stood(0, 2, 2))},
		"asked, and the log holds it again":      {rows: &rows{live, 0, 4, 4}, known: asks(stood(0, 5, 5))},
		"asked, over rows past the log's end":    {rows: &rows{live, 0, 9, 9}, known: asks(stood(0, 7, 7)), by: WitnessNode},
		"asked about a log that was deleted":     {rows: &rows{gone, 0, 9, 10}, known: asks(other), by: WitnessNode},
	} {
		if c.rows != nil {
			rowsAt(t, estate, name, c.rows.created, c.rows.gen, c.rows.seq, atHour(c.rows.stored))
		}
		if c.names > 0 {
			if err := estate.Tx(t.Context(), func(tx *sql.Tx) error {
				_, err := tx.ExecContext(t.Context(), `INSERT INTO statelog_consumed (stream, position, stored_at) VALUES (?, ?, ?)`,
					name, Position{Stream: name, Seq: uint64(c.names)}.Packed(), encodeInstant(atHour(c.names)))
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		lost, err := JudgeRead(t.Context(), estate, log, name, live, 3, 6, c.known...)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		switch {
		case c.by == "" && lost != nil:
			t.Errorf("%s: it asks about %+v, and nothing is lost", name, lost)
		case c.by != "" && (lost == nil || lost.By != c.by || (lost.Unread != "") != c.unread || (lost.Read.Seq == 0) != c.unread):
			t.Errorf("%s: it asks %+v, want by %s, unread %v", name, lost, c.by, c.unread)
		}
	}
}

// A LOG THAT NOBODY WROTE TO HAS NOTHING TO ASK ABOUT, whatever a manifest that can't be read may say of others: each
// question takes an operator's own word to answer.
func TestAnEmptyLogIsNeverAskedAbout(t *testing.T) {
	t.Parallel()
	_, estate := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	bad := KnownRead{By: WitnessSnapshot, Unread: errors.New("cut short")}
	if lost, err := JudgeRead(t.Context(), estate, stoodLog{}, "PROBE", atHour(0), 1, 0, bad); err != nil || lost != nil {
		t.Fatalf("of a log with no record it asks %+v (%v)", lost, err)
	}
	// ONE THAT THIS NODE READ and that is empty now lost all of it.
	stood := KnownRead{By: WitnessNode, Stood: coord.StoodIn{StreamCreatedAt: atHour(-1), Seq: 3, StoredAt: atHour(3)}}
	if lost, err := JudgeRead(t.Context(), estate, stoodLog{}, "PROBE", atHour(0), 1, 0, stood, bad); err != nil || lost == nil {
		t.Fatalf("of a log that it had read, and that was built anew, it asks %+v (%v)", lost, err)
	}
}

// WHOEVER READS THE REFUSAL AND NO FURTHER still learns of all that may hold more, before the way that gives it up.
func TestTheRefusalNamesWhatMayHoldMoreBeforeTheReanchor(t *testing.T) {
	t.Parallel()
	read := LostRead{Read: HeldRecord{Seq: 9}, By: WitnessNode, LogEnds: 4}
	halt := Halt{Cause: StopReadBefore, At: Position{Stream: "PROBE"}, Why: read.said("PROBE")}
	for name, said := range map[string]string{"the refusal": read.err("PROBE").Error(), "the alarm": halt.said(),
		"no witness can be read": LostRead{By: WitnessSnapshot, Unread: "cut short"}.err("PROBE").Error()} {
		backup, node := strings.Index(said, "newest backup"), strings.Index(said, "another data node")
		if way := strings.Index(said, "retention reanchor"); backup < 0 || node < 0 || way < max(backup, node) {
			t.Errorf("%s says %q, want a backup and another data node before the reanchor", name, said)
		}
		if name == "no witness can be read" {
			continue
		}
		for _, want := range []string{"emptied the broker on purpose", "copy its stream.store_dir before that start"} {
			if !strings.Contains(said, want) {
				t.Errorf("%s says %q, want %q in it", name, said, want)
			}
		}
	}
}

// THE NODE'S OWN WORD COMES BACK AS IT WAS WRITTEN, and what a decision takes back is that nobody can say, never a
// record that it read.
func TestANodesOwnWordIsReadBack(t *testing.T) {
	t.Parallel()
	node, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	ctx, stood := t.Context(), coord.StoodIn{StreamCreatedAt: atHour(0), Generation: 2, Seq: 7, StoredAt: atHour(7)}
	unread := KnownRead{Unread: errors.New("cut short")}
	if err := errors.Join(WriteReadTo(ctx, node, map[string]KnownRead{"FIRST": unread, "THIRD": unread}),
		WriteReadTo(ctx, node, map[string]KnownRead{"FIRST": {Stood: stood}, "SECOND": {Stood: stood, Asked: true}})); err != nil {
		t.Fatal(err)
	}
	known, err := ReadTo(ctx, node)
	if err != nil || len(known) != 3 || known["FIRST"].Unread != nil || !SameStood(known["FIRST"].Stood, stood) ||
		known["FIRST"].Asked || !known["SECOND"].Asked || !SameStood(known["SECOND"].Stood, stood) ||
		known["THIRD"].Unread == nil || known["THIRD"].Unread.Error() != "cut short" {
		t.Fatalf("it reads back %+v (%v)", known, err)
	}
	if err = errors.Join(ForgetUnread(ctx, node, "SECOND"), ForgetUnread(ctx, node, "THIRD")); err != nil {
		t.Fatal(err)
	}
	if known, err = ReadTo(ctx, node); err != nil || len(known) != 2 || !SameStood(known["SECOND"].Stood, stood) {
		t.Fatalf("after a decision it holds %+v (%v), want both records and no more", known, err)
	}
}

// ROWS PAST THE LOG'S END ARE THE QUESTION THAT IS ASKED where both hold: the reanchor that answers it names what was
// read beyond them too, and the way on from the other would leave those rows out.
func TestRowsPastTheEndAreAskedAboutFirst(t *testing.T) {
	t.Parallel()
	lost := &LostRead{Read: HeldRecord{Seq: 9}, By: WitnessNode, LogEnds: 4}
	ahead := &aheadOfLog{at: Position{Stream: "PROBE", Seq: 7}, last: 4}
	for name, c := range map[string]struct {
		lost  *LostRead
		ahead *aheadOfLog
		want  error
	}{
		"both":                {lost, ahead, ErrAheadOfLog},
		"what was read alone": {lost, nil, ErrReadBefore},
		"the rows alone":      {nil, ahead, ErrAheadOfLog},
	} {
		if err := identityOf("probe", "PROBE", nil, nil, nil, c.lost, c.ahead); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}
