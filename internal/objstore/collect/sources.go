package collect

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
)

// Source is one domain whose rows refer to objects, as the collector reads it.
//
// The engine builds these with [Sources] from the declared tables and never
// by hand: a source written for one table is a second answer to which tables
// name objects, and the day it and the declarations disagree is the day the
// backup carries a file's bytes that the collector has deleted. The one source
// that is no table's is [Records], over coordination records (ADR-0206).
type Source interface {
	// Name is the domain, for a log line.
	Name() string

	// Barrier answers a position at or past everything the domain's log
	// had committed when it was called, having waited for this node to
	// apply that far.
	Barrier(ctx context.Context) (statelog.Position, error)

	// Referenced answers which of among any of the domain's declared
	// tables names — a retired or derived one included, since such a row
	// keeps its object from collection as surely as a live one — read no
	// earlier than at (zero: whatever this node holds), and whether the
	// answer is COMPLETE: false while this node holds a record it could not
	// apply that might refer to an object.
	Referenced(ctx context.Context, among []objstore.Key, at statelog.Position) (map[objstore.Key]struct{}, bool, error)

	// Required is a walk of each of the domain's REQUIRED tables — never a
	// retired or derived one's, whose objects the company is not owed
	// (ADR-0081) — read no earlier than at, each in KEY ORDER
	// ([objstore.Key.Compare]): the audit's ([objstore.PassAudit]).
	//
	// IN KEY ORDER because the audit merges every walk into one ordered
	// stream of references, and a store that lists its names in order is
	// then asked about a range of them at once rather than about each.
	//
	// NAMED FOR WHAT IT LEAVES OUT, beside a Referenced that leaves out
	// nothing: a reader seeing a bare Walks would take it for every table.
	Required(at statelog.Position) []objstore.Walk

	// Moved is a walk of each of the domain's tables a STORE MOVE copies
	// (internal/objstore/migrate, [objstore.PassMove]) — its Required ones
	// and its Derived ones, never a retired one's — read no earlier than at,
	// every reference carrying its table's standing: the move owes the
	// store it copies into every object a Required row names, and copies
	// one a Derived row names where the source can give it back whole.
	//
	// NO MERGE, unlike the audit's: a move copies each object on its own, so
	// it needs neither one order across the tables nor a key two rows name
	// handed on once — a second copy finds the first already there.
	Moved(at statelog.Position) []objstore.Walk

	// Named answers what the domain's REQUIRED tables say of among: for each
	// that one of them names, a row that does, read and judged complete as
	// Referenced is.
	Named(ctx context.Context, among []objstore.Key, at statelog.Position) (map[objstore.Key]objstore.Reference, bool, error)

	// Expendable answers which of among the domain's EXPENDABLE tables name, as this node holds them: what a reader goes on
	// without, so that a move may leave it behind.
	Expendable(ctx context.Context, among []objstore.Key) (map[objstore.Key]struct{}, error)

	// Stored is how many objects the domain's tables of these standings name,
	// each once, and how many bytes they take, as this node holds them, and
	// whether that is COMPLETE. The company's storage limit is held to its
	// REQUIRED ones; a store that all of its files go into has to take what is
	// kept beside them too.
	Stored(ctx context.Context, of ...objstore.Standing) (objstore.Amount, bool, error)
}

// References is every source the engine runs.
type References []Source

// Estate is one state-log domain's rows on this node, as the collector reads
// them.
//
// ONLY THE READ, never the statement: which tables to read and how is the
// declaration's ([objstore.ReferenceTable]), so a domain supplies the two
// things only it can — a barrier on its own log, and a read of its own rows
// that reports whether it covers every record.
type Estate interface {
	// Name is the domain, as a declaration's Domain spells it.
	Name() string

	// Barrier answers a position at or past everything the domain's log
	// had committed when it was called, having waited for this node to
	// apply that far.
	Barrier(ctx context.Context) (statelog.Position, error)

	// Read runs fn over this node's rows of the domain, no earlier than at
	// (zero: whatever this node holds), and reports whether they are
	// COMPLETE — false while this node holds a record of the domain it
	// could not apply.
	Read(ctx context.Context, at statelog.Position, fn func(*sql.Tx) error) (bool, error)
}

// Sources is every declared table, read through the estate of the domain it
// names — the one constructor [References] is built with.
//
// Refused rather than degraded, every way the two can disagree: a table whose
// domain has no estate here would read as naming nothing, the failure that
// deletes files; an estate no table names is a barrier every pass takes for
// nothing; one named twice would be read twice under two positions.
//
// Collection reads every table of a source; the audit only its Required ones,
// a store move its Required and Derived ones ([objstore.Pass.Reads] decides
// both). A domain whose every table is retired or derived is accepted.
func Sources(tables []objstore.ReferenceTable, estates ...Estate) (References, error) {
	if len(tables) == 0 {
		return nil, errors.New("objstore/collect: no table is declared as naming objects — " +
			"with none, every object reads as unreferenced")
	}
	byDomain := map[string]*tableSource{}
	var built []*tableSource
	for _, e := range estates {
		if e == nil {
			return nil, errors.New("objstore/collect: a nil estate")
		}
		if _, dup := byDomain[e.Name()]; dup {
			return nil, fmt.Errorf("objstore/collect: the %s estate is given twice", e.Name())
		}
		src := &tableSource{estate: e}
		byDomain[e.Name()] = src
		built = append(built, src)
	}
	for _, t := range tables {
		if err := t.Validate(); err != nil {
			return nil, err
		}
		src, ok := byDomain[t.Domain]
		if !ok {
			return nil, fmt.Errorf("objstore/collect: %s names objects and is written by "+
				"the %s log, which this node reads no estate of — its objects would read "+
				"as unreferenced", t.Table, t.Domain)
		}
		src.tables = append(src.tables, t)
		// AFTER Validate, which has refused a standing that is none of the
		// three: only a Required table's objects are the company's to audit,
		// and a store move copies a Derived table's besides.
		if objstore.PassAudit.Reads(t.Standing) {
			src.required = append(src.required, t)
		}
		if objstore.PassMove.Reads(t.Standing) {
			src.moved = append(src.moved, t)
		}
		if t.Standing == objstore.Expendable {
			src.expendable = append(src.expendable, t)
		}
	}
	out := make(References, 0, len(built))
	for _, src := range built {
		if len(src.tables) == 0 {
			return nil, fmt.Errorf("objstore/collect: the %s estate is given and no "+
				"declared table is in it", src.estate.Name())
		}
		out = append(out, src)
	}
	return out, nil
}

// tableSource is one domain's declared tables, read through its estate:
// tables is every one of them, each of whose rows keeps the object it names
// from collection; required is those the audit walks ([objstore.PassAudit]:
// the Required ones), and moved those a store move walks
// ([objstore.PassMove]: the Required and the Derived ones). expendable is those
// whose objects a reader goes on without.
type tableSource struct {
	estate     Estate
	tables     []objstore.ReferenceTable
	required   []objstore.ReferenceTable
	moved      []objstore.ReferenceTable
	expendable []objstore.ReferenceTable
}

func (s *tableSource) Name() string { return s.estate.Name() }

func (s *tableSource) Barrier(ctx context.Context) (statelog.Position, error) {
	return s.estate.Barrier(ctx)
}

// Referenced reads every declared table of the domain, whatever its standing.
func (s *tableSource) Referenced(ctx context.Context, among []objstore.Key,
	at statelog.Position) (map[objstore.Key]struct{}, bool, error) {
	return s.naming(ctx, s.tables, among, at)
}

// Expendable reads the expendable tables alone.
func (s *tableSource) Expendable(ctx context.Context, among []objstore.Key) (map[objstore.Key]struct{}, error) {
	named, _, err := s.naming(ctx, s.expendable, among, statelog.Position{})
	return named, err
}

// naming is which of among the rows of tables name.
func (s *tableSource) naming(ctx context.Context, tables []objstore.ReferenceTable, among []objstore.Key,
	at statelog.Position) (map[objstore.Key]struct{}, bool, error) {

	out := map[objstore.Key]struct{}{}
	complete, err := s.ask(ctx, tables, objstore.ReferenceTable.ObjectsAmong, among, at,
		func(t objstore.ReferenceTable, rows *sql.Rows) error {
			return t.ScanObjectsAmong(rows, func(k objstore.Key) error {
				out[k] = struct{}{}
				return nil
			})
		})
	if err != nil {
		return nil, false, err
	}
	return out, complete, nil
}

// Named reads the required tables alone. Of several rows that name an object any will do: each names it by the bytes
// that one upload stored.
func (s *tableSource) Named(ctx context.Context, among []objstore.Key,
	at statelog.Position) (map[objstore.Key]objstore.Reference, bool, error) {

	out := map[objstore.Key]objstore.Reference{}
	complete, err := s.ask(ctx, s.required, objstore.ReferenceTable.ReferencesAmong, among, at,
		func(t objstore.ReferenceTable, rows *sql.Rows) error {
			return t.ScanReferences(rows, func(o objstore.Object, namedBy string) error {
				out[o.Key] = objstore.Reference{Object: o, NamedBy: namedBy, Table: t.Table, Standing: t.Standing}
				return nil
			})
		})
	if err != nil {
		return nil, false, err
	}
	return out, complete, nil
}

// ask puts one question about among to each of tables, all in ONE read, so they are judged at one position and one
// completeness.
func (s *tableSource) ask(ctx context.Context, tables []objstore.ReferenceTable,
	question func(t objstore.ReferenceTable, n int) (string, error), among []objstore.Key, at statelog.Position,
	scan func(t objstore.ReferenceTable, rows *sql.Rows) error) (bool, error) {

	if len(among) == 0 || len(tables) == 0 {
		return true, nil
	}
	args := make([]any, len(among))
	for i, k := range among {
		args[i] = k.String()
	}
	return s.estate.Read(ctx, at, func(tx *sql.Tx) error {
		for _, t := range tables {
			query, err := question(t, len(among))
			if err != nil {
				return err
			}
			rows, err := tx.QueryContext(ctx, query, args...)
			if err != nil {
				return fmt.Errorf("read the objects %s names: %w", t.Table, err)
			}
			err = scan(t, rows)
			_ = rows.Close()
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// Required is a keyset walk of each REQUIRED table of the domain
// ([objstore.ReferenceTable.WalkOf], for [objstore.PassAudit]), each page read
// through the estate no earlier than at, so a record the node could not apply
// at any of them is seen — see [Source.Required]. With no required table it is
// none, and the audit has nothing of this domain to ask about.
func (s *tableSource) Required(at statelog.Position) []objstore.Walk {
	return s.walks(s.required, objstore.PassAudit, at)
}

// Moved is a keyset walk of each table of the domain a store move copies
// ([objstore.PassMove]), read as [tableSource.Required] reads — see
// [Source.Moved].
func (s *tableSource) Moved(at statelog.Position) []objstore.Walk {
	return s.walks(s.moved, objstore.PassMove, at)
}

// Stored counts what the domain's tables of these standings name in one read,
// so it is counted at one position; with none, the domain stores nothing of
// the kind.
func (s *tableSource) Stored(ctx context.Context, of ...objstore.Standing) (objstore.Amount, bool, error) {
	var tables []objstore.ReferenceTable
	for _, t := range s.tables {
		if slices.Contains(of, t.Standing) {
			tables = append(tables, t)
		}
	}
	if len(tables) == 0 {
		return objstore.Amount{}, true, nil
	}
	query, err := objstore.Stored(tables)
	if err != nil {
		return objstore.Amount{}, false, err
	}
	var n objstore.Amount
	complete, err := s.estate.Read(ctx, statelog.Position{}, func(tx *sql.Tx) error {
		if scanErr := tx.QueryRowContext(ctx, query).Scan(&n.Objects, &n.Bytes); scanErr != nil {
			return fmt.Errorf("count the objects %s names: %w", s.Name(), scanErr)
		}
		return nil
	})
	if err != nil {
		return objstore.Amount{}, false, err
	}
	return n, complete, nil
}

// Stored is what every source's tables of these standings name, and whether
// every source counted completely.
func (r References) Stored(ctx context.Context, of ...objstore.Standing) (objstore.Amount, bool, error) {
	var total objstore.Amount
	whole := true
	for _, s := range r {
		n, complete, err := s.Stored(ctx, of...)
		if err != nil {
			return objstore.Amount{}, false, fmt.Errorf("objstore/collect: %s: %w", s.Name(), err)
		}
		total.Add(n.Objects, n.Bytes)
		whole = whole && complete
	}
	return total, whole, nil
}

// Named is what the REQUIRED tables say of among ([Source.Named]), and whether every source answered completely: as
// this node holds them, or with current once it holds whatever the logs had committed as it was asked. A move of the
// objects to another backend learns from it what each has to be (internal/objstore/move).
func (r References) Named(ctx context.Context, among []objstore.Key, current bool) (map[objstore.Key]objstore.Reference, bool, error) {
	at := make(view, len(r))
	if current {
		var err error
		if at, err = r.pin(ctx); err != nil {
			return nil, false, err
		}
	}
	all, complete := map[objstore.Key]objstore.Reference{}, true
	for i, s := range r {
		named, whole, err := s.Named(ctx, among, at[i])
		if err != nil {
			return nil, false, fmt.Errorf("objstore/collect: read what %s's rows say of their objects: %w", s.Name(), err)
		}
		maps.Copy(all, named)
		complete = complete && whole
	}
	return all, complete, nil
}

// Expendable is which of among a row names whose object a reader goes on without ([Source.Expendable]).
func (r References) Expendable(ctx context.Context, among []objstore.Key) (map[objstore.Key]struct{}, error) {
	all := map[objstore.Key]struct{}{}
	for _, s := range r {
		named, err := s.Expendable(ctx, among)
		if err != nil {
			return nil, fmt.Errorf("objstore/collect: read which of %s's objects a reader goes on without: %w", s.Name(), err)
		}
		maps.Copy(all, named)
	}
	return all, nil
}

// Lacking hands found each object that a REQUIRED row names and that in doesn't hold as the row says, or, as open says, only
// didn't answer for: once, with one of the rows that name it. It reports whether every one of those rows was read, no older
// than the logs were as it was asked. It asks in as an audit does ([Collector.Audit]) and tells nobody else what it found,
// since in may be a store that no file is read from yet. An error that found answers ends the walk, and found isn't called
// again then.
//
// WHAT A COORDINATION RECORD NAMES ([Records]) AND in DOESN'T HAVE COMES FIRST, by its key alone: before the tables are
// pinned, for [References.recordsRead]'s reason.
func (r References) Lacking(ctx context.Context, in objstore.Backend, found func(ref objstore.Reference, open bool) error) (bool, error) {
	store, err := objstore.NewStore(in)
	if err != nil {
		return false, err
	}
	handed := map[objstore.Key]bool{}
	for _, s := range r {
		records, ok := s.(recordSource)
		if !ok {
			continue
		}
		read, unread := records.read(ctx)
		if unread != nil {
			return false, fmt.Errorf("objstore/collect: read the records of %s: %w", s.Name(), unread)
		}
		for _, key := range slices.SortedFunc(maps.Keys(read.held), objstore.Key.Compare) {
			if handed[key] {
				continue
			}
			_, err = store.Stat(ctx, key)
			if errors.Is(err, objstore.ErrNotFound) {
				handed[key] = true
				err = found(objstore.Reference{Object: objstore.Object{Key: key}}, false)
			}
			if err != nil {
				return false, err
			}
		}
	}
	c, err := New(Options{Store: store, References: r})
	if err != nil {
		return false, err
	}
	ctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	c.found = func(ref objstore.Reference, f Finding) {
		if ctx.Err() != nil || handed[ref.Object.Key] {
			return
		}
		if why := found(ref, f == FindingUnanswered); why != nil {
			end(why)
		}
	}
	var report AuditReport
	_, err = c.audit(ctx, &report)
	if err != nil && ctx.Err() != nil {
		err = context.Cause(ctx)
	}
	return report.Completed, err
}

// walks is a keyset walk of each of tables for pass, each page read through
// the estate no earlier than at.
func (s *tableSource) walks(tables []objstore.ReferenceTable, pass objstore.Pass,
	at statelog.Position) []objstore.Walk {

	read := func(ctx context.Context, fn func(*sql.Tx) error) (bool, error) {
		return s.estate.Read(ctx, at, fn)
	}
	out := make([]objstore.Walk, 0, len(tables))
	for _, t := range tables {
		out = append(out, t.WalkOf(read, pass))
	}
	return out
}

// Records is a source over the coordination records that name objects
// (ADR-0206) and no replicated table does: a company export's parts, what a
// waiting harness memory names. named lists every key the records name now,
// and raises when the store cannot be read, never answering an empty list. A
// collection calls it ONCE ([References.recordsRead]).
//
// KEPT FROM THE COLLECTOR AND NOTHING ELSE: never audited, carried by a
// backup or counted against the storage limit, since a record is short-lived.
// A store move lists what waiting harness memory names for itself
// (internal/objstore/migrate). ADR-0027's rule holds as for a row: a record names
// only a key minted within [objstore.RecordWithin] of its write, so no record can
// come to name a key the collector judges.
func Records(name string, named func(ctx context.Context) ([]objstore.Key, error)) Source {
	return recordSource{name: name, named: named}
}

type recordSource struct {
	name  string
	named func(ctx context.Context) ([]objstore.Key, error)
}

func (s recordSource) Name() string { return s.name }

// Barrier is no position: the records are the store's current values, so a
// read after the pass began is at least as new as the pass.
func (s recordSource) Barrier(context.Context) (statelog.Position, error) {
	return statelog.Position{}, nil
}

// Referenced is which of among the records name now, read whole or not at all.
func (s recordSource) Referenced(ctx context.Context, among []objstore.Key,
	at statelog.Position) (map[objstore.Key]struct{}, bool, error) {

	if len(among) == 0 {
		return map[objstore.Key]struct{}{}, true, nil
	}
	read, err := s.read(ctx)
	if err != nil {
		return nil, false, err
	}
	return read.Referenced(ctx, among, at)
}

// read is the source as its records stand now, read whole or not at all.
func (s recordSource) read(ctx context.Context) (readRecords, error) {
	keys, err := s.named(ctx)
	if err != nil {
		return readRecords{}, err
	}
	held := make(map[objstore.Key]struct{}, len(keys))
	for _, k := range keys {
		held[k] = struct{}{}
	}
	return readRecords{recordSource: s, held: held}, nil
}

func (recordSource) Required(statelog.Position) []objstore.Walk { return nil }

func (recordSource) Moved(statelog.Position) []objstore.Walk { return nil }

// Named names none: a record is no row, and the company is owed no object by one.
func (recordSource) Named(context.Context, []objstore.Key, statelog.Position) (map[objstore.Key]objstore.Reference, bool, error) {
	return nil, true, nil
}

// Expendable names none: whoever wrote a record waits for its object.
func (recordSource) Expendable(context.Context, []objstore.Key) (map[objstore.Key]struct{}, error) {
	return nil, nil
}

func (recordSource) Stored(context.Context, ...objstore.Standing) (objstore.Amount, bool, error) {
	return objstore.Amount{}, true, nil
}

// readRecords is a [recordSource] over what its records named at one read.
type readRecords struct {
	recordSource
	held map[objstore.Key]struct{}
}

func (r readRecords) Referenced(_ context.Context, among []objstore.Key,
	_ statelog.Position) (map[objstore.Key]struct{}, bool, error) {

	out := map[objstore.Key]struct{}{}
	for _, k := range among {
		if _, ok := r.held[k]; ok {
			out[k] = struct{}{}
		}
	}
	return out, true, nil
}

// recordsRead is r with its coordination records read, once for the whole
// pass, however many objects it judges. Any that do not answer fail it.
//
// BEFORE THE TABLES ARE PINNED ([References.pin]). A harness memory that waits
// becomes a row, and its record goes only once the row is committed, so a
// record already gone here has its row in every table read after.
func (r References) recordsRead(ctx context.Context) (References, error) {
	out := slices.Clone(r)
	for i, s := range r {
		records, ok := s.(recordSource)
		if !ok {
			continue
		}
		read, err := records.read(ctx)
		if err != nil {
			return nil, fmt.Errorf("objstore/collect: read the records of %s: %w", s.Name(), err)
		}
		out[i] = read
	}
	return out, nil
}

// view is what one pass read the references at: a floor per source.
type view []statelog.Position

// pin takes a barrier on every source, so a pass reads an estate at least as
// new as the moment it began.
func (r References) pin(ctx context.Context) (view, error) {
	out := make(view, len(r))
	for i, s := range r {
		at, err := s.Barrier(ctx)
		if err != nil {
			return nil, fmt.Errorf("objstore/collect: bring %s's view current: %w", s.Name(), err)
		}
		out[i] = at
	}
	return out, nil
}

// referenced is which of among any source refers to, and whether every
// source answered completely, each read no earlier than the view pinned for
// it.
func (r References) referenced(ctx context.Context, among []objstore.Key, v view) (map[objstore.Key]struct{}, bool, error) {
	all := map[objstore.Key]struct{}{}
	complete := true
	for i, s := range r {
		set, whole, err := s.Referenced(ctx, among, v[i])
		if err != nil {
			return nil, false, fmt.Errorf("objstore/collect: read %s's references: %w", s.Name(), err)
		}
		for k := range set {
			all[k] = struct{}{}
		}
		complete = complete && whole
	}
	return all, complete, nil
}
