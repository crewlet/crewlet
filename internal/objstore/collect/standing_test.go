package collect

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// liveRefs, retiredRefs, derivedRefs and expendableRefs are one domain's
// declared tables, one of each standing — what a domain that retires the
// objects it replaces, keeps objects the engine can build again and keeps
// objects a reader goes on without declares (ADR-0081) — in a
// database of the test's own, read through [Sources] exactly as the engine
// builds the collector's: the fake source the other cases use stands in for
// the declarations, and so cannot say what a declaration's standing does.
var (
	liveRefs = objstore.ReferenceTable{Domain: "files", Table: "live_refs", Key: "object",
		Hash: "hash", Size: "size", Owner: []string{"owner"}, Standing: objstore.Required}
	retiredRefs = objstore.ReferenceTable{Domain: "files", Table: "retired_refs", Key: "object",
		Hash: "hash", Size: "size", Owner: []string{"owner"}, Standing: objstore.Retired}
	derivedRefs = objstore.ReferenceTable{Domain: "files", Table: "derived_refs", Key: "object",
		Hash: "hash", Size: "size", Owner: []string{"owner"}, Standing: objstore.Derived}
	expendableRefs = objstore.ReferenceTable{Domain: "files", Table: "expendable_refs", Key: "object",
		Hash: "hash", Size: "size", Owner: []string{"owner"}, Standing: objstore.Expendable}
)

// sqlEstate is that domain: always current, always complete.
type sqlEstate struct{ db *store.DB }

func (sqlEstate) Name() string { return "files" }

func (sqlEstate) Barrier(context.Context) (statelog.Position, error) {
	return statelog.Position{}, nil
}

func (e sqlEstate) Read(ctx context.Context, _ statelog.Position, fn func(*sql.Tx) error) (bool, error) {
	return true, e.db.Read(ctx, fn)
}

// standingHarness is [harness] with its collector built over liveRefs,
// retiredRefs, derivedRefs and expendableRefs rather than the fake source.
type standingHarness struct {
	*harness
	db *store.DB
}

// newStandingHarness is the standing tables over [newHarness]'s store, which
// keeps no order, so the audit reads its listing a window at a time.
func newStandingHarness(t *testing.T) *standingHarness {
	t.Helper()
	return standingOver(t, newHarness(t))
}

// standingOver is h with its collector rebuilt over the standing tables, on
// h's own store — a [newRangedHarness]'s, for a case auditing a store that
// lists ranges in order.
func standingOver(t *testing.T, h *harness) *standingHarness {
	t.Helper()
	declared := []objstore.ReferenceTable{liveRefs, retiredRefs, derivedRefs, expendableRefs}
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Tx(t.Context(), func(tx *sql.Tx) error {
		for _, ref := range declared {
			for _, stmt := range []string{
				`CREATE TABLE ` + ref.Table + ` (object TEXT, hash TEXT NOT NULL,
					size INTEGER NOT NULL, owner TEXT NOT NULL)`,
				`CREATE INDEX ` + ref.Table + `_object_idx ON ` + ref.Table + ` (object)`,
			} {
				if _, err := tx.ExecContext(t.Context(), stmt); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	refs, err := Sources(declared, sqlEstate{db: db})
	if err != nil {
		t.Fatal(err)
	}
	if h.c, err = New(Options{Store: h.store, References: refs, Now: h.clock.Now}); err != nil {
		t.Fatal(err)
	}
	return &standingHarness{harness: h, db: db}
}

// name writes a row of ref naming o, owned by owner.
func (h *standingHarness) name(ref objstore.ReferenceTable, o objstore.Object, owner string) {
	h.t.Helper()
	if err := h.db.Tx(h.t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(h.t.Context(), `INSERT INTO `+ref.Table+
			` (object, hash, size, owner) VALUES (?, ?, ?, ?)`,
			o.Key.String(), string(o.Hash), o.Size, owner)
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
}

// unname deletes ref's row naming k — for a retired row, its domain sweeping
// it once its grace has passed; for a derived one, its domain replacing what
// the row named.
func (h *standingHarness) unname(ref objstore.ReferenceTable, k objstore.Key) {
	h.t.Helper()
	if err := h.db.Tx(h.t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(h.t.Context(), `DELETE FROM `+ref.Table+` WHERE object = ?`, k.String())
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
}

// A RETIRED REFERENCE KEEPS ITS OBJECT FROM COLLECTION, for as long as its row
// stands, and no longer (ADR-0081). The collector's grace dates an object's
// UPLOAD, so a replaced object older than a day would go at the first pass
// after its live row stopped naming it; a retired row is what keeps it for a
// reader that has not caught up — and once its domain sweeps the row, the
// object goes at the next pass like any other nothing names.
func TestARetiredReferenceKeepsItsObjectFromCollection(t *testing.T) {
	t.Parallel()
	h := newStandingHarness(t)
	live := h.putObject("a live file's bytes")
	h.name(liveRefs, live, "live.md")
	replaced := h.putObject("the bytes a rewrite replaced")
	h.name(retiredRefs, replaced, "replaced.md")
	orphan := h.put("an upload whose record never came")

	h.clock.advance(PendingGrace + time.Hour)
	r, err := h.c.Collect(t.Context())
	if err != nil || !r.Completed || r.Aged != 3 || r.Deleted != 1 || r.Referenced != 2 {
		t.Fatalf("a pass past the grace = %+v, %v; want the orphan deleted and the "+
			"live and the retired objects both kept", r, err)
	}
	if h.held(orphan) {
		t.Fatal("an object nothing names was kept")
	}
	if !h.held(live.Key) || !h.held(replaced.Key) {
		t.Fatalf("a named object was deleted: live held %v, retired held %v",
			h.held(live.Key), h.held(replaced.Key))
	}

	h.unname(retiredRefs, replaced.Key)
	h.clock.advance(CollectInterval)
	if r, err = h.c.Collect(t.Context()); err != nil || !r.Completed || r.Deleted != 1 {
		t.Fatalf("the first pass after the retired row was swept = %+v, %v; want its object deleted", r, err)
	}
	if h.held(replaced.Key) {
		t.Fatal("an object kept only by a swept retired row outlived it")
	}
	if !h.held(live.Key) {
		t.Fatal("the live file's object was deleted")
	}
}

// THE AUDIT ASKS ONLY AFTER REQUIRED REFERENCES (ADR-0081). An object a
// retired row keeps is one the company has let go of, one a derived row names
// is one the engine builds again, and one an expendable row names is one its
// reader goes on without: a store that lost any of them, or holds it
// wrong, has lost nothing anybody can miss, so it is never asked after, never
// counted and never raises objects_missing — while a required table's lost
// object still is.
func TestTheAuditAsksOnlyAfterRequiredReferences(t *testing.T) {
	t.Parallel()
	h := newStandingHarness(t)
	h.name(liveRefs, h.putObject("kept"), "kept.md")
	lost := h.putObject("lost")
	h.name(liveRefs, lost, "lost.md")
	gone := h.putObject("a replaced object the store lost")
	h.name(retiredRefs, gone, "gone.md")
	bent := h.putObject("a replaced object the store holds wrong")
	h.name(retiredRefs, bent, "bent.md")
	rebuilt := h.putObject("an index the store lost")
	h.name(derivedRefs, rebuilt, "rebuilt")
	warped := h.putObject("an index the store holds wrong")
	h.name(derivedRefs, warped, "warped")
	vanished := h.putObject("a sealed box the store lost")
	h.name(expendableRefs, vanished, "vanished")
	for _, k := range []objstore.Key{lost.Key, gone.Key, rebuilt.Key, vanished.Key} {
		if err := h.store.Delete(t.Context(), k); err != nil {
			t.Fatal(err)
		}
	}
	h.backend.Corrupt(bent.Key.Name(), []byte("other length"))
	h.backend.Corrupt(warped.Key.Name(), []byte("another length"))

	r, err := h.c.Audit(t.Context())
	if err != nil || !r.Completed || r.Referenced != 2 || r.Missing != 1 || r.Damaged != 0 {
		t.Fatalf("Audit = %+v, %v; want the two required references asked after and "+
			"one of them missing, and no retired or derived one asked after", r, err)
	}
	want := []MissingFile{{Object: lost.Key, NamedBy: "lost.md", Finding: FindingMissing}}
	if r.Found == nil || !slices.Equal(r.Found.MissingFiles, want) {
		t.Fatalf("the findings = %+v, want %+v", r.Found, want)
	}
}

// A STORE MOVE WALKS THE REQUIRED AND THE DERIVED TABLES, AND NEVER A RETIRED
// ONE (ADR-0081), while the audit walks the Required tables alone: a derived
// object left behind by a move is one every node of the moved fleet builds
// again, and a retired one is one no reader of the moved fleet is left to
// want. Every reference a move's walk hands on carries its table's standing,
// which is how the move tells an object it owes the target from one it copies
// where the source has it.
func TestAStoreMoveWalksTheRequiredAndDerivedTablesAlone(t *testing.T) {
	t.Parallel()
	h := newStandingHarness(t)
	live := h.putObject("a file's bytes")
	h.name(liveRefs, live, "file.md")
	replaced := h.putObject("the bytes a rewrite replaced")
	h.name(retiredRefs, replaced, "replaced.md")
	index := h.putObject("an index the engine builds again")
	h.name(derivedRefs, index, "index")
	box := h.putObject("a sealed box a reader goes on without")
	h.name(expendableRefs, box, "box")

	walked := func(walks []objstore.Walk) map[objstore.Key]objstore.Standing {
		t.Helper()
		out := map[objstore.Key]objstore.Standing{}
		for _, w := range walks {
			for {
				page, whole, err := w.Next(t.Context())
				if err != nil || !whole {
					t.Fatalf("a walk's page = %v (whole %v)", err, whole)
				}
				if len(page) == 0 {
					break
				}
				for _, ref := range page {
					out[ref.Object.Key] = ref.Standing
				}
			}
		}
		return out
	}
	src := h.c.opts.References[0]
	if got, want := walked(src.Moved(statelog.Position{})), map[objstore.Key]objstore.Standing{
		live.Key: objstore.Required, index.Key: objstore.Derived,
	}; !maps.Equal(got, want) {
		t.Errorf("a store move walked %v; want the live object and the derived one, each with "+
			"its table's standing, and neither the retired nor the expendable one", got)
	}
	if got, want := walked(src.Required(statelog.Position{})), map[objstore.Key]objstore.Standing{
		live.Key: objstore.Required,
	}; !maps.Equal(got, want) {
		t.Errorf("the audit walked %v; want the live object alone", got)
	}
}

// WHAT AN OBJECT HAS TO BE IS SAID BY THE REQUIRED TABLES' ROWS ALONE: the company is owed no object that another names.
func TestARequiredRowSaysWhatItsObjectHasToBe(t *testing.T) {
	t.Parallel()
	h := newStandingHarness(t)
	among := make([]objstore.Key, 0, 5)
	var live objstore.Object
	for _, table := range []objstore.ReferenceTable{liveRefs, retiredRefs, derivedRefs, expendableRefs} {
		o := h.putObject("the bytes of " + table.Table)
		h.name(table, o, table.Table+".md")
		if among = append(among, o.Key); table.Standing == objstore.Required {
			live = o
		}
	}
	h.name(liveRefs, h.putObject("another file's bytes"), "another.md")
	among = append(among, h.putObject("what no row names").Key)
	want := map[objstore.Key]objstore.Reference{live.Key: {Object: live, NamedBy: "live_refs.md", Table: "live_refs",
		Standing: objstore.Required}}
	if got, whole, err := h.c.opts.References.Named(t.Context(), among, false); err != nil || !whole || !maps.Equal(got, want) {
		t.Errorf("of all these the rows say %+v (all of them: %t), %v; want %+v", got, whole, err, want)
	}
	if got, whole, err := h.c.opts.References.Named(t.Context(), nil, false); err != nil || !whole || len(got) != 0 {
		t.Errorf("of none the rows say %+v (all of them: %t), %v", got, whole, err)
	}
}

// spared is a source whose expendable rows name key, or can't be read.
type spared struct {
	*fakeSource
	key   objstore.Key
	fails error
}

func (s *spared) Expendable(context.Context, []objstore.Key) (map[objstore.Key]struct{}, error) {
	return map[objstore.Key]struct{}{s.key: {}}, s.fails
}

// ONLY AN EXPENDABLE ROW SAYS THAT A READER GOES ON WITHOUT ITS OBJECT, whichever source it is in. A source that can't say leaves the whole
// unanswered, since a move would copy what it has no place for.
//
// Mutations: read every table, or each that isn't required; ask one source alone; pass over one that fails.
func TestOnlyAnExpendableRowNamesWhatAReaderGoesOnWithout(t *testing.T) {
	t.Parallel()
	h := newStandingHarness(t)
	other := &spared{fakeSource: &fakeSource{}, key: objstore.KeyAt(time.Now())}
	among, want := []objstore.Key{other.key}, map[objstore.Key]struct{}{other.key: {}}
	for _, table := range []objstore.ReferenceTable{liveRefs, retiredRefs, derivedRefs, expendableRefs} {
		o := h.putObject("the bytes of " + table.Table)
		h.name(table, o, table.Table+".md")
		if among = append(among, o.Key); table.Standing == objstore.Expendable {
			want[o.Key] = struct{}{}
		}
	}
	waits := Records("waiting", func(context.Context) ([]objstore.Key, error) { return among, nil })
	refs := append(slices.Clone(h.c.opts.References), waits, other)
	if got, err := refs.Expendable(t.Context(), among); err != nil || !maps.Equal(got, want) {
		t.Errorf("a reader goes on without %v, %v; want %v", got, err, want)
	}
	if got, err := refs.Expendable(t.Context(), among[1:2]); err != nil || len(got) != 1 {
		t.Errorf("of a file alone it goes on without %v, %v; want no more than the other source names", got, err)
	}
	other.fails = errors.New("the log is closed")
	if _, err := refs.Expendable(t.Context(), among); !errors.Is(err, other.fails) {
		t.Errorf("with a source that can't say: %v", err)
	}
}

// barred is a source whose log stands at one position, and which keeps what it was asked at.
type barred struct {
	*fakeSource
	at    statelog.Position
	asked []statelog.Position
}

func (b *barred) Barrier(context.Context) (statelog.Position, error) { return b.at, nil }

func (b *barred) Named(ctx context.Context, among []objstore.Key, at statelog.Position) (map[objstore.Key]objstore.Reference, bool, error) {
	b.asked = append(b.asked, at)
	return b.fakeSource.Named(ctx, among, at)
}

// EVERY SOURCE IS ASKED, each at its own log's newest position where the rows have to be current, and one that can't read
// all of its rows is said.
func TestEverySourcesRowsAreAsked(t *testing.T) {
	t.Parallel()
	source := func(seq uint64) *barred {
		return &barred{fakeSource: &fakeSource{named: map[objstore.Key]objstore.Reference{}}, at: statelog.Position{Seq: seq}}
	}
	first, second := source(3), source(5)
	one, other := objstore.Object{Key: objstore.KeyAt(time.Now()), Size: 1}, objstore.Object{Key: objstore.KeyAt(time.Now()), Size: 2}
	first.name(one, "one.md")
	second.name(other, "other.md")
	for _, current := range []bool{false, true} {
		for _, broken := range []*barred{nil, first, second} {
			if broken != nil {
				broken.incomplete = true
			}
			got, whole, err := References{first, second}.Named(t.Context(), []objstore.Key{one.Key, other.Key}, current)
			if err != nil || whole != (broken == nil) || got[one.Key].NamedBy != "ENG/one.md" || got[other.Key].NamedBy != "ENG/other.md" {
				t.Errorf("current %t: the rows say %+v (all of them: %t), %v", current, got, whole, err)
			}
			first.incomplete, second.incomplete = false, false
		}
		var at [2]statelog.Position
		if current {
			at = [2]statelog.Position{first.at, second.at}
		}
		if got := [2]statelog.Position{first.asked[len(first.asked)-1], second.asked[len(second.asked)-1]}; got != at {
			t.Errorf("current %t: they were asked at %v, want %v", current, got, at)
		}
	}
}

// A DERIVED REFERENCE IS KEPT, AND NEVER AUDITED (ADR-0081). A derived row
// names an object the engine can build again from what live rows name, so its
// object is kept from collection for as long as the row stands, exactly as a
// live row's is, and goes at the next pass once the row does, with no grace of
// its own. But the audit never asks after it: a store that lost it has lost a
// rebuild, not a file, and objects_missing would page somebody about a loss
// nobody has to repair. In BOTH of the audit's modes, since each merges the
// same walks: a store that keeps no order, whose whole listing is read a
// window at a time (`nats`), and one that lists ranges in order (S3).
func TestADerivedReferenceIsKeptAndNeverAudited(t *testing.T) {
	t.Parallel()
	for _, store := range []struct {
		name string
		// open is the case's harness, and how many listings of its audit's
		// mode the store has answered — whole listings, or ranges.
		open func(*testing.T) (*standingHarness, func() int)
	}{
		{"a store that keeps no order", func(t *testing.T) (*standingHarness, func() int) {
			h := newStandingHarness(t)
			return h, h.backend.listings
		}},
		{"a store that lists ranges in order", func(t *testing.T) (*standingHarness, func() int) {
			base, r := newRangedHarness(t)
			return standingOver(t, base), r.listings
		}},
	} {
		t.Run(store.name, func(t *testing.T) {
			t.Parallel()
			h, listings := store.open(t)
			live := h.putObject("a file's bytes")
			h.name(liveRefs, live, "file.md")
			kept := h.putObject("an index the engine builds again")
			h.name(derivedRefs, kept, "index")
			lost := h.putObject("an index the store has lost")
			h.name(derivedRefs, lost, "lost-index")

			// TWO DAYS ON every object is past the grace, so only a row
			// keeps it.
			h.clock.advance(2 * PendingGrace)
			r, err := h.c.Collect(t.Context())
			if err != nil || !r.Completed || r.Aged != 3 || r.Deleted != 0 || r.Referenced != 3 {
				t.Fatalf("a pass past the grace = %+v, %v; want the live object and both "+
					"derived ones kept", r, err)
			}

			// THE AUDIT ASKS AFTER THE LIVE ONE ALONE, and the derived object
			// the store has lost raises nothing.
			if err := h.store.Delete(t.Context(), lost.Key); err != nil {
				t.Fatal(err)
			}
			before := listings()
			a, err := h.c.Audit(t.Context())
			if err != nil || !a.Completed || a.Referenced != 1 || a.Missing != 0 ||
				a.Damaged != 0 || a.Unanswered != 0 {
				t.Fatalf("Audit = %+v, %v; want the one live reference asked after and found, "+
					"and neither derived one asked after", a, err)
			}
			if a.Found == nil || a.Found.Lost() != 0 || len(a.Found.MissingFiles) != 0 {
				t.Fatalf("the findings = %+v; want nothing lost", a.Found)
			}
			if listings() == before {
				t.Fatal("the audit made no listing of the kind this store answers, so this " +
					"arm did not audit the way its store is audited")
			}

			// ONCE ITS ROW GOES, its object goes at the next pass: a derived
			// row keeps its object for no grace.
			h.unname(derivedRefs, kept.Key)
			h.clock.advance(CollectInterval)
			if r, err = h.c.Collect(t.Context()); err != nil || !r.Completed || r.Deleted != 1 {
				t.Fatalf("the first pass after the derived row went = %+v, %v; want its "+
					"object deleted", r, err)
			}
			if h.held(kept.Key) {
				t.Fatal("an object only a removed derived row named outlived it")
			}
			if !h.held(live.Key) {
				t.Fatal("the live file's object was deleted")
			}
		})
	}
}

// AN EXPENDABLE REFERENCE KEEPS ITS OBJECT WHILE IT STANDS, AND DOES NOTHING
// ELSE (ADR-0081): a sealed box a conversation's next turn may restore is kept
// from collection while its row names it, and goes at the next pass once the
// row does, with no grace of its own. The audit never asks after it (covered
// with the other standings in TestTheAuditAsksOnlyAfterRequiredReferences), a
// store move never walks it (TestAStoreMoveWalksTheRequiredAndDerivedTablesAlone),
// and no backup carries it (internal/backup).
func TestAnExpendableReferenceKeepsItsObjectOnlyWhileItStands(t *testing.T) {
	t.Parallel()
	h := newStandingHarness(t)
	box := h.putObject("a box sealed for its conversation's next turn")
	h.name(expendableRefs, box, "box")

	h.clock.advance(2 * PendingGrace)
	r, err := h.c.Collect(t.Context())
	if err != nil || !r.Completed || r.Deleted != 0 || r.Referenced != 1 {
		t.Fatalf("a pass past the grace = %+v, %v; want the named box kept", r, err)
	}
	if !h.held(box.Key) {
		t.Fatal("an object an expendable row names was collected")
	}

	h.unname(expendableRefs, box.Key)
	h.clock.advance(CollectInterval)
	if r, err = h.c.Collect(t.Context()); err != nil || !r.Completed || r.Deleted != 1 {
		t.Fatalf("the first pass after the expendable row went = %+v, %v; want its object deleted", r, err)
	}
	if h.held(box.Key) {
		t.Fatal("an object only a removed expendable row named outlived it")
	}
}

// WHAT THE ROWS HAVE IN THE STORE IS COUNTED BY STANDING, each object once: the company's storage limit is held to the required ones alone, and a
// store that all of it goes into has to take what is kept beside them too.
//
// Mutations: count every table whatever is asked; the required ones whatever is asked; an object once for each row that names it.
func TestEachStandingIsCountedWhereItIsAskedFor(t *testing.T) {
	t.Parallel()
	h := newStandingHarness(t)
	file, old := h.putObject("a live file's bytes"), h.putObject("one that was replaced")
	index, box := h.putObject("an index over them"), h.putObject("a box sealed for its conversation's next turn")
	h.name(liveRefs, file, "live.md")
	h.name(liveRefs, file, "its version before.md")
	h.name(retiredRefs, old, "old.md")
	h.name(derivedRefs, old, "the index of it")
	h.name(derivedRefs, index, "index")
	h.name(expendableRefs, box, "box")
	for name, tc := range map[string]struct {
		of   []objstore.Standing
		want objstore.Amount
	}{
		"what the company is owed":      {of: []objstore.Standing{objstore.Required}, want: objstore.Amount{Objects: 1, Bytes: file.Size}},
		"what is kept beside it":        {of: []objstore.Standing{objstore.Retired, objstore.Derived}, want: objstore.Amount{Objects: 2, Bytes: old.Size + index.Size}},
		"what a reader goes on without": {of: []objstore.Standing{objstore.Expendable}, want: objstore.Amount{Objects: 1, Bytes: box.Size}},
		"nothing":                       {},
	} {
		if got, complete, err := h.c.opts.References.Stored(t.Context(), tc.of...); err != nil || !complete || got != tc.want {
			t.Errorf("%s is %+v (complete %v, %v), want %+v", name, got, complete, err, tc.want)
		}
	}
}
