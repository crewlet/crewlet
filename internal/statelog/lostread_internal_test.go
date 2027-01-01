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
// beside the node's own word; asked, it stays asked though the rows fill up, unless no leader held it against a log.
func TestWhatANodeHadReadIsLostOnlyWhereNothingHoldsIt(t *testing.T) {
	t.Parallel()
	live, gone, bad := atHour(0), atHour(0).Add(-time.Hour), errors.New("cut short")
	log := stoodLog{3: atHour(3), 4: atHour(4), 5: atHour(5), 6: atHour(6)} // begins at 3
	stood := func(gen uint32, seq uint64, stored int) coord.StoodIn {
		return coord.StoodIn{StreamCreatedAt: live, Generation: gen, Seq: seq, StoredAt: atHour(stored)}
	}
	says := func(by ReadWitness, s coord.StoodIn) KnownRead { return KnownRead{By: by, Stood: s} }
	asks := func(s coord.StoodIn) []KnownRead { return []KnownRead{{By: WitnessNode, Stood: s, Asked: true}} }
	ofRow := KnownRead{By: WitnessNode, Unread: bad, UnreadOf: WitnessRegister, UnreadOn: live}
	ofFile := KnownRead{By: WitnessNode, Unread: bad, UnreadOn: live}
	unheard := KnownRead{By: WitnessNode, Unread: bad, UnreadOf: WitnessRegister} // by a start that heard no leader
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
		"nobody knows anything":                    {},
		"the log holds it":                         {known: []KnownRead{says(WitnessNode, stood(0, 6, 6))}},
		"a trim took it":                           {known: []KnownRead{says(WitnessNode, stood(0, 2, 2))}},
		"past the log's end":                       {known: []KnownRead{says(WitnessNode, stood(0, 9, 9))}, by: WitnessNode},
		"another record is there":                  {known: []KnownRead{says(WitnessNode, stood(0, 6, 7))}, by: WitnessNode},
		"of a log that was deleted":                {known: []KnownRead{says(WitnessRegister, other)}, by: WitnessRegister},
		"the rows hold it":                         {rows: &rows{live, 0, 9, 9}, known: []KnownRead{says(WitnessNode, stood(0, 9, 9))}},
		"the rows are before it":                   {rows: &rows{live, 0, 6, 6}, known: []KnownRead{says(WitnessNode, stood(0, 9, 9))}, by: WitnessNode},
		"they are, by a record stored since":       {rows: &rows{live, 0, 2, 10}, known: []KnownRead{says(WitnessNode, stood(0, 9, 9))}, by: WitnessNode},
		"the rows went on past where it was":       {rows: &rows{live, 0, 6, 6}, known: []KnownRead{says(WitnessNode, stood(0, 5, 4))}, by: WitnessNode},
		"the rows were re-anchored past it":        {rows: &rows{live, 1, 3, 3}, known: []KnownRead{says(WitnessNode, stood(0, 9, 9))}},
		"the snapshot reaches furthest":            {known: []KnownRead{says(WitnessNode, stood(0, 6, 6)), says(WitnessSnapshot, stood(0, 9, 9))}, by: WitnessSnapshot},
		"a snapshot can't be read":                 {known: []KnownRead{{By: WitnessSnapshot, Unread: bad}}, by: WitnessSnapshot, unread: true},
		"it can't, over rows":                      {rows: &rows{live, 0, 6, 6}, known: []KnownRead{{By: WitnessSnapshot, Unread: bad}}},
		"it can't, beside the node's own word":     {known: []KnownRead{says(WitnessNode, stood(0, 6, 6)), {By: WitnessSnapshot, Unread: bad}}},
		"it can't, and the register reads less":    {known: []KnownRead{says(WitnessRegister, stood(0, 6, 6)), {By: WitnessSnapshot, Unread: bad}}, by: WitnessSnapshot, unread: true},
		"rows at a barrier past it":                {rows: &rows{live, 0, 6, 6}, known: []KnownRead{says(WitnessNode, stood(0, 4, 4)), says(WitnessSnapshot, stood(0, 3, 3))}},
		"they are, and a trim took it":             {rows: &rows{live, 0, 6, 6}, known: []KnownRead{says(WitnessNode, stood(0, 2, 2))}},
		"at the log's end after such a trim":       {rows: &rows{live, 0, 2, 2}, known: []KnownRead{says(WitnessNode, stood(0, 1, 1))}},
		"no rows after such a trim":                {known: []KnownRead{says(WitnessNode, stood(0, 1, 1)), says(WitnessSnapshot, stood(0, 2, 2))}},
		"a record past the trim is gone":           {rows: &rows{live, 0, 2, 2}, known: []KnownRead{says(WitnessNode, stood(0, 7, 7))}, by: WitnessNode},
		"asked, and the rows filled up":            {rows: &rows{live, 0, 6, 6}, known: []KnownRead{ofFile, {By: WitnessSnapshot, Unread: bad}}, by: WitnessSnapshot, unread: true},
		"asked, and the snapshot went away":        {rows: &rows{live, 0, 6, 6}, known: []KnownRead{ofFile}, by: WitnessSnapshot, unread: true},
		"asked, and it is read, on the log":        {rows: &rows{live, 0, 6, 6}, known: []KnownRead{ofFile, says(WitnessSnapshot, stood(0, 5, 5))}},
		"asked, and it is read, past the log":      {rows: &rows{live, 0, 6, 6}, known: []KnownRead{ofFile, says(WitnessSnapshot, stood(0, 9, 9))}, by: WitnessSnapshot},
		"its row can't be read":                    {known: []KnownRead{{By: WitnessRegister, Unread: bad}}, by: WitnessRegister, unread: true},
		"nor can a snapshot":                       {known: []KnownRead{{By: WitnessRegister, Unread: bad}, {By: WitnessSnapshot, Unread: bad}}, by: WitnessRegister, unread: true},
		"asked over its row, and rows filled up":   {rows: &rows{live, 0, 6, 6}, known: []KnownRead{ofRow}, by: WitnessRegister, unread: true},
		"asked unheard, over no rows":              {known: []KnownRead{unheard}, by: WitnessRegister, unread: true},
		"asked unheard, and over a peer's rows":    {rows: &rows{live, 0, 6, 6}, known: []KnownRead{unheard, {By: WitnessSnapshot, Unread: bad}}},
		"asked unheard, and its row reads further": {rows: &rows{live, 0, 6, 6}, known: []KnownRead{unheard, says(WitnessRegister, stood(0, 9, 9))}, by: WitnessRegister},
		"it did, and a snapshot is read":           {rows: &rows{live, 0, 6, 6}, known: []KnownRead{ofRow, says(WitnessRegister, stood(0, 6, 6)), says(WitnessSnapshot, stood(0, 5, 5))}, by: WitnessRegister, unread: true},
		"it did, and a snapshot can't be read":     {rows: &rows{live, 0, 6, 6}, known: []KnownRead{ofRow, {By: WitnessSnapshot, Unread: bad}}, by: WitnessRegister, unread: true},
		"it did, and a snapshot reaches further":   {rows: &rows{live, 0, 6, 6}, known: []KnownRead{ofRow, says(WitnessSnapshot, stood(0, 9, 9))}, by: WitnessSnapshot},
		"one snapshot is read and another can't":   {known: []KnownRead{says(WitnessSnapshot, stood(0, 5, 5)), {By: WitnessSnapshot, Unread: bad}}, by: WitnessSnapshot, unread: true},
		"asked, and a trim passed it":              {rows: &rows{live, 0, 6, 6}, known: asks(stood(0, 2, 2)), by: WitnessNode},
		"it did, and no rows are left":             {known: asks(stood(0, 2, 2)), by: WitnessNode},
		"it did, and the rows end before it":       {rows: &rows{live, 0, 1, 1}, known: asks(stood(0, 2, 2)), by: WitnessNode},
		"it did, and the rows name it":             {rows: &rows{live, 0, 6, 6}, known: asks(stood(0, 2, 2)), names: 2},
		"it did, and they name another there":      {rows: &rows{live, 0, 6, 6}, known: asks(stood(0, 2, 1)), names: 2, by: WitnessNode},
		"it did, and they were re-anchored":        {rows: &rows{live, 1, 6, 6}, known: asks(stood(0, 2, 2))},
		"asked, and the log holds it again":        {rows: &rows{live, 0, 4, 4}, known: asks(stood(0, 5, 5))},
		"asked, over rows past the log's end":      {rows: &rows{live, 0, 9, 9}, known: asks(stood(0, 7, 7)), by: WitnessNode},
		"asked about a log that was deleted":       {rows: &rows{gone, 0, 9, 10}, known: asks(other), by: WitnessNode},
		"the rows went on, on a deleted log":       {rows: &rows{gone, 0, 10, 10}, known: []KnownRead{says(WitnessNode, other)}},
		"they did, and past the log's end":         {rows: &rows{live, 0, 9, 9}, known: []KnownRead{says(WitnessNode, stood(0, 7, 7))}},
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
	// NOR IF THE NODE ASKED ALREADY: a start that heard no leader can't tell that nobody wrote to it.
	asked := KnownRead{By: WitnessNode, Unread: bad.Unread, UnreadOf: WitnessRegister}
	if lost, err := JudgeRead(t.Context(), estate, stoodLog{}, "PROBE", atHour(0), 1, 0, asked); err != nil || lost != nil {
		t.Fatalf("of a log with no record it goes on asking %+v (%v)", lost, err)
	}
	// IT DOES WHERE A LEADER HELD THE QUESTION AGAINST A LOG with records, which was deleted since: nobody decided.
	asked.UnreadOn = atHour(-1)
	if lost, err := JudgeRead(t.Context(), estate, stoodLog{}, "PROBE", atHour(0), 1, 0, asked); err != nil || lost == nil || lost.By != WitnessRegister {
		t.Fatalf("of a log that was built anew while it asked, it asks %+v (%v)", lost, err)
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
		"no witness can be read": LostRead{By: WitnessSnapshot, Unread: "cut short"}.err("PROBE").Error(),
		"nor its row":            LostRead{By: WitnessRegister, Unread: "cut short"}.err("PROBE").Error()} {
		backup, node := strings.Index(said, "newest backup"), strings.Index(said, "another data node")
		if way := strings.Index(said, "retention reanchor"); backup < 0 || node < 0 || way < max(backup, node) {
			t.Errorf("%s says %q, want a backup and another data node before the reanchor", name, said)
		}
		// A FILE CAN BE REPAIRED, and a row that the node has written over can't.
		if strings.Contains(said, "repair that file") != (name == "no witness can be read") {
			t.Errorf("%s says %q, want the repair of a file only where a file can't be read", name, said)
		}
		if name == "no witness can be read" || name == "nor its row" {
			continue
		}
		for _, want := range []string{"emptied the broker on purpose", "Where any node raises stream_copy_short or stream_writes_stopped", "copy this node's stream.store_dir before that start"} {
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
	unread := KnownRead{Unread: errors.New("cut short"), UnreadOf: WitnessRegister}
	onALog := unread
	onALog.UnreadOn = atHour(3)
	if err := errors.Join(WriteReadTo(ctx, node, map[string]KnownRead{"FIRST": unread, "THIRD": onALog, "FOURTH": unread}),
		WriteReadTo(ctx, node, map[string]KnownRead{"FIRST": {Stood: stood}, "SECOND": {Stood: stood, Asked: true}})); err != nil {
		t.Fatal(err)
	}
	known, err := ReadTo(ctx, node)
	if err != nil || len(known) != 4 || known["FIRST"].Unread != nil || !SameStood(known["FIRST"].Stood, stood) ||
		known["FIRST"].Asked || !known["SECOND"].Asked || !SameStood(known["SECOND"].Stood, stood) ||
		known["THIRD"].Unread == nil || known["THIRD"].Unread.Error() != "cut short" ||
		known["THIRD"].UnreadOf != WitnessRegister || known["FIRST"].UnreadOf != "" ||
		!known["THIRD"].UnreadOn.Equal(atHour(3)) || known["FOURTH"].Unread == nil || !known["FOURTH"].UnreadOn.IsZero() {
		t.Fatalf("it reads back %+v (%v)", known, err)
	}
	if err = errors.Join(ForgetUnread(ctx, node, "SECOND"), ForgetUnread(ctx, node, "THIRD"),
		ForgetUnread(ctx, node, "FOURTH")); err != nil {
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

// WHAT SOMEBODY GAVE UP ASKS NO MORE, whichever witness still names it, and WHAT THE NODE READ SINCE DOES: a second restore
// can take that too, though an older clock had stored it before the record that was given up.
//
// Mutations: let a snapshot's word count again; hold the node's own word to what was given up; compare the instants to
// the nanosecond, which its own database doesn't keep; let one of an earlier log ask, or keep one of a later log from it.
func TestWhatWasGivenUpAsksNoMore(t *testing.T) {
	t.Parallel()
	at := func(created, hour int, gen uint32) coord.StoodIn {
		return coord.StoodIn{StreamCreatedAt: atHour(created), Generation: gen, Seq: uint64(hour), StoredAt: atHour(hour)}
	}
	fine := at(0, 9, 1)
	fine.StoredAt = fine.StoredAt.Add(300 * time.Nanosecond)
	own := KnownRead{By: WitnessNode, Stood: at(0, 4, 1), GivenUp: at(0, 9, 1)}
	for name, c := range map[string]struct {
		word coord.StoodIn
		live int // the hour that the live log was created
		asks bool
	}{
		"the record itself": {fine, 0, false}, "one before it": {at(0, 7, 1), 0, false}, "one of an earlier log": {at(-9, 20, 3), 0, false},
		"one after it": {at(0, 10, 1), 0, true}, "one of a later generation": {at(0, 7, 2), 0, true}, "one of a later log": {at(5, 2, 1), 5, true},
	} {
		live := atHour(c.live)
		// AN OWN WORD THAT NAMES NO RECORD hides none of these, as one further on does.
		for _, node := range []KnownRead{own, {By: WitnessNode, GivenUp: own.GivenUp}} {
			for _, by := range []ReadWitness{WitnessSnapshot, WitnessRegister} {
				said, found := Furthest(live, node, KnownRead{By: by, Stood: c.word})
				if counts := found && said.By == by; counts != c.asks || !found && node.Stood.Seq > 0 {
					t.Errorf("%s, by the %s beside %+v: the furthest is %+v (%v), want its word to count: %v", name, by, node, said, found, c.asks)
				}
			}
		}
	}

	node, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	if err := WriteReadTo(t.Context(), node, map[string]KnownRead{"FIRST": own, "SECOND": {GivenUp: own.GivenUp}}); err != nil {
		t.Fatal(err)
	}
	known, err := ReadTo(t.Context(), node)
	if err != nil || !SameStood(known["FIRST"].GivenUp, own.GivenUp) || !SameStood(known["FIRST"].Stood, own.Stood) ||
		!SameStood(known["SECOND"].GivenUp, own.GivenUp) || known["SECOND"].Unread != nil {
		t.Fatalf("it reads back %+v (%v)", known, err)
	}
}

// WHERE OTHERS SERVE THE LOG, THE WAY ON COMES FIRST: whoever moved the replaced database aside, as a text here told them
// to, isn't sent to put it back.
func TestTheRefusalNamesTheWayOnWhereOthersServeTheLog(t *testing.T) {
	t.Parallel()
	read := LostRead{Read: HeldRecord{Seq: 9}, By: WitnessNode, LogEnds: 4, ServedBy: []string{"node-b", "node-c"}}
	halt := Halt{Cause: StopReadBefore, At: Position{Stream: "PROBE"}, Why: read.said("PROBE"), Way: takenBack("PROBE", read.ServedBy, false)}
	for name, said := range map[string]string{"the refusal": read.err("PROBE").Error(), "the alarm": halt.said()} {
		way, back := strings.Index(said, "`-discard`"), strings.Index(said, "put it back")
		if way < 0 || back < way || !strings.Contains(said, `"node-b" and "node-c" serve the log`) ||
			!strings.Contains(said, "gives up for good") {
			t.Errorf("%s says %q, want who serves the log, then the flag and what it gives up", name, said)
		}
	}
}

// AN EVICTED NODE that still asks is told what works there. Beside a node that serves the log its reanchor does, but from a
// database it had before only once it is readmitted, since that opens a generation. While nobody serves it only another eviction does, or a
// readmission; and no eviction gives up what has no name.
//
// Mutations: name the ways of a node that counts; have it evicted once more where its own reanchor answers, or for a witness
// that can't be read; have it repair a file where that witness is its row.
func TestAnEvictedNodesQuestionNamesWhatWorksThere(t *testing.T) {
	t.Parallel()
	const again, back = "`crewlet retention evict node-b -confirm node-b -force`", "`crewlet retention readmit node-b -confirm node-b`"
	alone := LostRead{Read: HeldRecord{Seq: 9}, By: WitnessNode, LogEnds: 4, Evicted: "node-b"}
	served, unread := alone, LostRead{By: WitnessSnapshot, Unread: "cut short", Evicted: "node-b"}
	served.ServedBy = []string{"node-a"}
	rowless := unread
	rowless.By = WitnessRegister
	alarm := Halt{Cause: StopReadBefore, At: Position{Stream: "PROBE"}, Why: alone.said("PROBE"), Way: alone.way("PROBE")}
	for name, tc := range map[string]struct {
		said                    string
		evicts, readmits, flags bool
	}{
		"the refusal":            {alone.err("PROBE").Error(), true, true, false},
		"the alarm":              {alarm.said(), true, true, false},
		"unread":                 {unread.err("PROBE").Error(), false, true, false},
		"its own row unread":     {rowless.err("PROBE").Error(), false, true, false},
		"while node-a serves it": {served.err("PROBE").Error(), false, false, true},
	} {
		if !strings.Contains(tc.said, "`crewlet retention reanchor -stream PROBE`") ||
			strings.Contains(tc.said, again) != tc.evicts || strings.Contains(tc.said, back) != tc.readmits ||
			strings.Contains(tc.said, "`-discard`") != tc.flags {
			t.Errorf("%s: want an eviction named %v, a readmission %v, the flag %v: %s", name, tc.evicts, tc.readmits, tc.flags, tc.said)
		}
		if strings.Contains(tc.said, "readmit this node first") != tc.flags {
			t.Errorf("%s: want the readmission before an older database named %v: %s", name, tc.flags, tc.said)
		}
		if strings.Contains(tc.said, "repair that file") != (name == "unread") {
			t.Errorf("%s: only a file can be repaired, not a row that the node has written over: %s", name, tc.said)
		}
		for _, dead := range []string{"replaced database", "put it back"} {
			if strings.Contains(tc.said, dead) {
				t.Errorf("%s names %q, which doesn't work on an evicted node: %s", name, dead, tc.said)
			}
		}
	}
}

// AN EVICTION THAT IS CLOSER TO THE RECORD THAN A BROKER'S CLOCK MAY GO BACK IS ASKED ABOUT: the node may have read that
// record once it was taken back. A question too many has an answer, and a loss nobody is told of has none.
//
// Mutations: count every later eviction; count one that is exactly that far; count one of a record nobody can name.
func TestAnEvictionGivesUpWhatWasReadWellBeforeIt(t *testing.T) {
	t.Parallel()
	read := LostRead{Read: HeldRecord{Seq: 9, StoredAt: atHour(9)}}
	for name, c := range map[string]struct {
		lost    LostRead
		evicted time.Time
		gone    bool
	}{
		"before it":                   {read, atHour(9).Add(-time.Hour), false},
		"just after it":               {read, atHour(9).Add(time.Second), false},
		"as far as a clock may go":    {read, atHour(9).Add(EvictionRoom), false},
		"further":                     {read, atHour(9).Add(EvictionRoom + time.Millisecond), true},
		"never":                       {read, time.Time{}, false},
		"a record nobody can name":    {LostRead{Unread: "unexpected end"}, atHour(9), false},
		"a record of unknown instant": {LostRead{Read: HeldRecord{Seq: 9}}, atHour(9), false},
	} {
		if got := c.lost.GivenUpBy(c.evicted); got != c.gone {
			t.Errorf("an eviction %s gives it up: %v, want %v", name, got, c.gone)
		}
	}
}
