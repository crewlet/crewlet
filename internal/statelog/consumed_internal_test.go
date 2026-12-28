package statelog

import (
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// consumedInstant is a record's broker instant in these cases, one a sequence.
func consumedInstant(seq uint64) time.Time {
	return time.Date(2026, 9, 10, 12, 0, 0, 123_456_000, time.UTC).Add(time.Duration(seq) * time.Second)
}

// consumedEstate is an estate whose rows name the records given of stream.
func consumedEstate(t *testing.T, stream string, held ...ConsumedRecord) (store.ReplicatedHandle, tables) {
	t.Helper()
	db, estate := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = db.Close() })
	names := tables{stream: stream}
	records := make([]consumedName, len(held))
	for i, h := range held {
		records[i] = consumedName{Record: Record{Position: Position{Stream: stream, Generation: h.Generation, Seq: h.Seq},
			StoredAt: h.StoredAt}}
	}
	if err := estate.Tx(t.Context(), func(tx *sql.Tx) error {
		return names.writeConsumed(t.Context(), tx, records, db.Caps().MaxVariables)
	}); err != nil {
		t.Fatalf("name the records: %v", err)
	}
	return estate, names
}

// WHO HOLDS A NODE'S NEWEST RECORD. The same record at the same generation, or at any one
// here where the node never re-anchored: it follows a rebuilt log at 0, and the node that
// re-anchored has the same records at 1. The other way round is no answer, since what a
// node kept over its own reanchor is on no log. At a later one than the asked only where
// the rows went through the asked one, which a node that re-anchored apart did not: a
// reanchor on the log has to say so, up to its own generation, and the rows to name one there.
//
// Mutations: compare the position alone; read every generation for every node; read only
// the node's own; take an unknown instant for the same record; never look further than the
// asked generation; look further without the rows having been there, without a reanchor
// that says so, or past it.
func TestWhoHoldsARecordOfAnotherNodes(t *testing.T) {
	t.Parallel()
	const stream = "CREWLET_NAMES_LOG"
	other := consumedInstant(7).Add(time.Hour)
	for name, tc := range map[string]struct {
		here  []ConsumedRecord
		asked ConsumedRecord

		// through is the generation whose reanchor says it went through the asked one.
		through uint32
		wants   bool
	}{
		"the same record": {here: []ConsumedRecord{{0, 7, consumedInstant(7)}},
			asked: ConsumedRecord{0, 7, consumedInstant(7)}, wants: true},
		"the same record, and more since": {here: []ConsumedRecord{{0, 7, consumedInstant(7)}, {1, 9, consumedInstant(9)}},
			asked: ConsumedRecord{0, 7, consumedInstant(7)}, wants: true},
		"another record in its place": {here: []ConsumedRecord{{0, 7, other}},
			asked: ConsumedRecord{0, 7, consumedInstant(7)}},
		"only what came before it": {here: []ConsumedRecord{{0, 6, consumedInstant(6)}},
			asked: ConsumedRecord{0, 7, consumedInstant(7)}},
		"only what came after it": {here: []ConsumedRecord{{0, 8, consumedInstant(8)}},
			asked: ConsumedRecord{0, 7, consumedInstant(7)}},
		"nothing": {asked: ConsumedRecord{0, 7, consumedInstant(7)}},
		"re-anchored here, never there": {here: []ConsumedRecord{{1, 7, consumedInstant(7)}},
			asked: ConsumedRecord{0, 7, consumedInstant(7)}, wants: true},
		"re-anchored here twice, never there": {here: []ConsumedRecord{{2, 7, consumedInstant(7)}},
			asked: ConsumedRecord{0, 7, consumedInstant(7)}, wants: true},
		"re-anchored there, never here": {here: []ConsumedRecord{{0, 7, consumedInstant(7)}},
			asked: ConsumedRecord{1, 7, consumedInstant(7)}},
		"re-anchored on both, apart": {here: []ConsumedRecord{{2, 7, consumedInstant(7)}},
			asked: ConsumedRecord{1, 7, consumedInstant(7)}},
		"through the same reanchor, and one more since": {here: []ConsumedRecord{{1, 5, consumedInstant(5)}, {2, 7, consumedInstant(7)}},
			asked: ConsumedRecord{1, 7, consumedInstant(7)}, through: 2, wants: true},
		"through another reanchor of that number": {here: []ConsumedRecord{{1, 5, consumedInstant(5)}, {2, 7, consumedInstant(7)}},
			asked: ConsumedRecord{1, 7, consumedInstant(7)}},
		"further on than the reanchor that says so": {here: []ConsumedRecord{{1, 5, consumedInstant(5)}, {3, 7, consumedInstant(7)}},
			asked: ConsumedRecord{1, 7, consumedInstant(7)}, through: 2},
		"through the same reanchor, another record since": {here: []ConsumedRecord{{1, 5, consumedInstant(5)}, {2, 7, other}},
			asked: ConsumedRecord{1, 7, consumedInstant(7)}, through: 2},
		"only before the asked reanchor, and after the next": {here: []ConsumedRecord{{0, 5, consumedInstant(5)}, {2, 7, consumedInstant(7)}},
			asked: ConsumedRecord{1, 7, consumedInstant(7)}, through: 2},
		"at no known instant": {here: []ConsumedRecord{{0, 7, time.Time{}}}, asked: ConsumedRecord{0, 7, time.Time{}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			estate, names := consumedEstate(t, stream, tc.here...)
			var got bool
			if err := estate.Reader().Read(t.Context(), func(tx *sql.Tx) (err error) {
				got, err = names.holds(t.Context(), tx, AskedRecord{ConsumedRecord: tc.asked, Through: tc.through})
				return err
			}); err != nil || got != tc.wants {
				t.Fatalf("rows naming %v hold %v: %v, %v, want %v", tc.here, tc.asked, got, err, tc.wants)
			}
		})
	}
}

// THE SWEEP NEVER TAKES WHAT A NODE IT WAITED FOR COULD ASK FOR. Such a node consumed the
// log up to the bound, so it asks for the newest record at or below it, or a later one: a
// quiet log can end in barriers, which have no name. Every page of the sweep goes, and no
// other log's.
//
// Mutations: remove the bound's own record; stop after one page; leave the stream out.
func TestTheSweepKeepsTheNewestRecordAtItsBound(t *testing.T) {
	t.Parallel()
	const stream, other = "CREWLET_NAMES_LOG", "CREWLET_OTHER_LOG"
	const many = OpsPurgeBatch + 10
	held := make([]ConsumedRecord, 0, many+2)
	for seq := uint64(1); seq <= many; seq++ {
		held = append(held, ConsumedRecord{0, seq, consumedInstant(seq)})
	}
	held = append(held, ConsumedRecord{1, many + 20, consumedInstant(many + 20)}, ConsumedRecord{1, many + 40, consumedInstant(many + 40)})
	estate, names := consumedEstate(t, stream, held...)
	if err := estate.Tx(t.Context(), func(tx *sql.Tx) error {
		return tables{stream: other}.writeConsumed(t.Context(), tx, []consumedName{{Record: Record{
			Position: Position{Stream: other, Seq: 1}, StoredAt: consumedInstant(1)}}}, 999)
	}); err != nil {
		t.Fatalf("name another log's record: %v", err)
	}
	r := &Runner{db: estate, tables: names, domain: identityProbe{}}
	left := func() []ConsumedRecord {
		t.Helper()
		var out []ConsumedRecord
		if err := estate.Reader().Read(t.Context(), func(tx *sql.Tx) error {
			out = nil
			rows, err := tx.QueryContext(t.Context(), `SELECT position, stored_at FROM statelog_consumed
				WHERE stream = ? ORDER BY position`, stream)
			if err != nil {
				return err
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var packed, stored int64
				if err := rows.Scan(&packed, &stored); err != nil {
					return err
				}
				at := Unpack(stream, packed)
				out = append(out, ConsumedRecord{at.Generation, at.Seq, decodeInstant(stored)})
			}
			return rows.Err()
		}); err != nil {
			t.Fatalf("read the names: %v", err)
		}
		return out
	}
	for _, step := range []struct {
		upTo Position
		keep []ConsumedRecord
	}{
		// Trimmed in generation 1 up to before its first record: the last of
		// generation 0 is the newest a node there can hold.
		{Position{Stream: stream, Generation: 1, Seq: many + 19}, held[many-1:]},
		{Position{Stream: stream, Generation: 1, Seq: many + 20}, held[many:]},
		{Position{Stream: stream, Generation: 1, Seq: many + 39}, held[many:]},
		{Position{Stream: stream, Generation: 1, Seq: many + 400}, held[many+1:]},
	} {
		if _, err := r.PurgeConsumed(t.Context(), step.upTo); err != nil {
			t.Fatalf("sweep up to %s: %v", step.upTo, err)
		}
		if got := left(); !slices.Equal(got, step.keep) {
			t.Fatalf("swept up to %s, %d names are left, the first %v; want %d from %v", step.upTo, len(got), got[:1],
				len(step.keep), step.keep[0])
		}
	}
	if found, err := func() (found bool, err error) {
		err = estate.Reader().Read(t.Context(), func(tx *sql.Tx) (err error) {
			_, found, err = tables{stream: other}.newestConsumed(t.Context(), tx)
			return err
		})
		return found, err
	}(); err != nil || !found {
		t.Errorf("the other log's name is gone (%v, %v)", found, err)
	}
}

// A GATE'S NAME IS NEVER SWEPT, on any log that has them: whether these rows read an eviction is
// asked of one a broker brings back from before the last trim. A page's worth of them hides no
// name behind it from the sweep.
//
// Mutations: sweep them like any other; leave out the generation record; keep every name; pass
// over them after the page is cut.
func TestTheSweepKeepsTheNameOfEveryGate(t *testing.T) {
	t.Parallel()
	const stream = "CREWLET_NAMES_LOG"
	estate, names := consumedEstate(t, stream)
	r := &Runner{db: estate, tables: names, domain: gatedProbe{}}
	opens, _ := gatedOpeners{}.GenerationSubject(1)
	var held []consumedName
	for i := range OpsPurgeBatch {
		held = append(held, consumedName{gate: true, Record: Record{StoredAt: consumedInstant(0),
			Position: Position{Stream: stream, Seq: uint64(i + 1)}}})
	}
	for i, env := range []Envelope{
		{Kind: "edit", Subject: Subject{Kind: "edit", ID: "x"}},
		{Kind: "eviction", Subject: Subject{Kind: "eviction", ID: "node-b"}},
		{Kind: opens.Kind, Subject: opens, Gen: 1},
		{Kind: "edit", Subject: Subject{Kind: "edit", ID: "y"}, Gen: 1},
		{Kind: "edit", Subject: Subject{Kind: "edit", ID: "z"}, Gen: 1},
	} {
		held = append(held, r.nameOf(Record{Envelope: env, StoredAt: consumedInstant(uint64(i + 1)),
			Position: Position{Stream: stream, Generation: 1, Seq: uint64(i + 1)}}))
	}
	if err := estate.Tx(t.Context(), func(tx *sql.Tx) error {
		return names.writeConsumed(t.Context(), tx, held, 999)
	}); err != nil {
		t.Fatalf("name the records: %v", err)
	}
	if _, err := r.PurgeConsumed(t.Context(), Position{Stream: stream, Generation: 1, Seq: 9}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	for seq, kept := range map[uint64]bool{1: false, 2: true, 3: true, 4: false, 5: true} {
		var named bool
		if err := estate.Reader().Read(t.Context(), func(tx *sql.Tx) (err error) {
			named, err = names.consumedRecord(t.Context(), tx, 1, seq, consumedInstant(seq))
			return err
		}); err != nil || named != kept {
			t.Errorf("after the sweep the record at %d is named %v (%v), want %v", seq, named, err, kept)
		}
	}
}

// WHAT A NAME TAKES is what docs/guides/retention.md prices the code log's at: the table
// travels in every snapshot, a row a record. Most of it is the log's name, once in the row
// and once in the key. Rows of a log written alone, from a million on.
//
// Mutation: give the table one more index.
func TestANameTakesItsMeasuredBytes(t *testing.T) {
	t.Parallel()
	const stream, names, batch = "CREWLET_CODE_LOG", 20_000, 200
	db, estate := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = db.Close() })
	file := storetest.ReplicatedDB(t, estate)
	size := func() int64 {
		if err := store.Checkpoint(t.Context(), file.SQL(), file.Path()); err != nil {
			t.Fatal(err)
		}
		held, err := os.Stat(file.Path())
		if err != nil {
			t.Fatal(err)
		}
		return held.Size()
	}
	next := uint64(1_000_000)
	name := func() {
		records := make([]consumedName, batch)
		for i := range records {
			records[i] = consumedName{Record: Record{Position: Position{Stream: stream, Generation: 1, Seq: next},
				StoredAt: consumedInstant(next)}}
			next++
		}
		if err := estate.Tx(t.Context(), func(tx *sql.Tx) error {
			return tables{stream: stream}.writeConsumed(t.Context(), tx, records, db.Caps().MaxVariables)
		}); err != nil {
			t.Fatalf("name the records: %v", err)
		}
	}
	// THE PAGES A MIGRATION'S DROPPED TABLES LEFT ARE FILLED FIRST: a name written
	// into one grows the file by nothing.
	for empty := size(); size() == empty; {
		name()
	}
	before := size()
	for range names / batch {
		name()
	}
	if each := float64(size()-before) / names; each < 73 || each > 81 {
		t.Errorf("a name takes %.1f bytes, where docs/guides/retention.md says about 77", each)
	}
}

// identityProbe is a domain that claims identity, for a sweep that asks nothing else of it.
type identityProbe struct{ Domain }

func (identityProbe) ClaimsIdentity() bool { return true }

// gatedProbe is a domain whose log has evictions and generation records.
type gatedProbe struct {
	identityProbe
	EvictionProbe
}

func (gatedProbe) NodeGate(env Envelope) bool { return env.Kind == "eviction" }

func (gatedProbe) Generations() GenerationEncoder { return gatedOpeners{} }

type gatedOpeners struct{ GenerationEncoder }

func (gatedOpeners) GenerationSubject(gen uint32) (Subject, bool) {
	return Subject{Kind: "generation", ID: strconv.FormatUint(uint64(gen), 10)}, true
}

// EVERY STATEMENT SEEKS THE TABLE'S ONE INDEX. The table gets a row a record on every log,
// so one that walked it would cost a boot, an offer and each sweep the whole estate.
func TestEveryConsumedStatementSeeksItsKey(t *testing.T) {
	t.Parallel()
	estate, _ := consumedEstate(t, "CREWLET_NAMES_LOG", ConsumedRecord{0, 1, consumedInstant(1)})
	w, err := estate.Writer(t.Context())
	if err != nil {
		t.Fatalf("pin a writer: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	for name, tc := range map[string]struct {
		statement string
		args      []any
	}{
		"the newest record": {newestConsumedSQL, []any{"CREWLET_NAMES_LOG"}},
		"one generation":    {consumedInSQL, []any{"CREWLET_NAMES_LOG", int64(0), int64(9)}},
		"the one below":     {consumedBelowSQL, []any{"CREWLET_NAMES_LOG", int64(9)}},
		"one record":        {consumedAtSQL, []any{"CREWLET_NAMES_LOG", int64(7)}},
		"the sweep":         {purgeConsumedSQL, []any{"CREWLET_NAMES_LOG", "CREWLET_NAMES_LOG", int64(7), OpsPurgeBatch}},
	} {
		plan := storetest.Plan(t, writerPlans{w}, tc.statement, tc.args)
		said := strings.Join(plan, "\n")
		if !strings.Contains(said, "SEARCH") || strings.Contains(said, "SCAN statelog_consumed") {
			t.Errorf("%s walks the table:\n%s", name, said)
		}
	}
}

// WHOSE ROWS AN OPERATOR GAVE UP: that node's, at that generation, with no record newer than
// the operator knew of, by position and by instant. One from before a reanchor of its own
// is older than any it could have been known at.
//
// Mutations: drop each term in turn.
func TestARowsGivenUpAreThatNodesAndNoFurther(t *testing.T) {
	t.Parallel()
	given := GivenUp{Node: "node-b", Generation: 1, Seq: 7, StoredAt: consumedInstant(7)}
	for name, tc := range map[string]struct {
		given  GivenUp
		node   string
		gen    uint32
		newest ConsumedRecord
		wants  bool
	}{
		"as they were known":           {given, "node-b", 1, ConsumedRecord{1, 7, consumedInstant(7)}, true},
		"earlier than known":           {given, "node-b", 1, ConsumedRecord{1, 5, consumedInstant(5)}, true},
		"nothing since their reanchor": {given, "node-b", 1, ConsumedRecord{0, 9, consumedInstant(6)}, true},
		"another node's":               {given, "node-c", 1, ConsumedRecord{1, 7, consumedInstant(7)}, false},
		"further on":                   {given, "node-b", 1, ConsumedRecord{1, 8, consumedInstant(8)}, false},
		"further on, no later":         {given, "node-b", 1, ConsumedRecord{1, 8, consumedInstant(7)}, false}, // the broker's clock was set back
		"at an earlier generation":     {given, "node-b", 0, ConsumedRecord{0, 7, consumedInstant(7)}, false},
		"at a later generation":        {given, "node-b", 2, ConsumedRecord{1, 7, consumedInstant(7)}, false},
		"written later in place":       {given, "node-b", 1, ConsumedRecord{1, 6, consumedInstant(9)}, false},
		"at no known instant":          {given, "node-b", 1, ConsumedRecord{1, 7, time.Time{}}, false},
		"known by no instant": {GivenUp{Node: "node-b", Generation: 1, Seq: 7}, "node-b", 1,
			ConsumedRecord{1, 7, consumedInstant(7)}, false},
	} {
		if got := tc.given.Covers(tc.node, tc.gen, tc.newest); got != tc.wants {
			t.Errorf("%s: given up %v, want %v", name, got, tc.wants)
		}
	}
}
