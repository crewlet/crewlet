package executordomain

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
)

// log is the component logger. The applier holds nothing (rule 1); a line
// it writes changes no row, so every node still writes the same ones.
var log = logging.Get("executordomain")

// THE HARNESS CASE (package doc, "A seat's harness files"): a record names
// the files it writes whole and the paths it removes, each decided by its
// writer from one snapshot of the set, and the apply writes exactly those.
//
// THE SET'S BOUNDS ARE THE WRITER'S, not repeated here: every record of a set
// is arbitrated on its subject, so it was decided from the very rows it lands
// on, and a seat's removal, the one record off the subject that writes them,
// refuses it by position ([HarnessFiles.SeenRemoval]). The apply holds a record
// to what the record alone shows — its paths, digests, sizes and entries — and
// one that fails writes nothing, as rule 2 of the applier says.

// The statements the harness case reads and writes by.
const (
	// harnessVersionsStatement is the version each of a set's files was
	// last written at and the instant it is as of, in path order: what a
	// writer's plan is held to. harnessFileVersionStatement is one file's.
	harnessVersionsStatement = `SELECT path, version, ` + harnessFileAsOf + ` FROM executor_harness_files INDEXED BY ` +
		harnessFilesKey + ` WHERE agent_handle = ? AND harness = ? ORDER BY path`
	harnessFileVersionStatement = `SELECT path, version, ` + harnessFileAsOf + ` FROM executor_harness_files INDEXED BY ` +
		harnessFilesKey + ` WHERE agent_handle = ? AND harness = ? AND path = ?`

	// harnessFileAsOf and harnessTurnAsOf are the instant a row is as of, its
	// own where the column names none ([harnessApply.asOf]).
	harnessFileAsOf = `CASE as_of WHEN 0 THEN written_at ELSE as_of END`
	harnessTurnAsOf = `CASE as_of WHEN 0 THEN at ELSE as_of END`

	// harnessTurnsAsOfStatement is the instant each of a set's turns is as of,
	// harnessTurnAsOfStatement one's, harnessRemovalsStatement that of each file
	// the set lost, and harnessRemovalStatement one's, which
	// putHarnessRemovalStatement raises and dropHarnessRemovalStatement forgets.
	harnessTurnsAsOfStatement = `SELECT turn_id, ` + harnessTurnAsOf + ` FROM executor_harness_turns INDEXED BY ` +
		harnessTurnsKey + ` WHERE agent_handle = ? AND harness = ?`
	harnessTurnAsOfStatement = `SELECT ` + harnessTurnAsOf + ` FROM executor_harness_turns INDEXED BY ` +
		harnessTurnsKey + ` WHERE agent_handle = ? AND harness = ? AND turn_id = ?`
	harnessRemovalsStatement = `SELECT path, as_of FROM executor_harness_removals INDEXED BY ` + harnessRemovalsKey + `
		WHERE agent_handle = ? AND harness = ?`
	harnessRemovalStatement = `SELECT as_of FROM executor_harness_removals INDEXED BY ` + harnessRemovalsKey + `
		WHERE agent_handle = ? AND harness = ? AND path = ?`
	// A PERSON'S DELETE STAYS ONE until the file is written again, whoever removed
	// it before or since; harnessRefusedStatement is a set's.
	putHarnessRemovalStatement = `
		INSERT INTO executor_harness_removals (agent_handle, harness, path, as_of, by_person) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (agent_handle, harness, path) DO UPDATE SET
			as_of = max(excluded.as_of, executor_harness_removals.as_of), by_person = max(excluded.by_person, executor_harness_removals.by_person)
		WHERE excluded.as_of > executor_harness_removals.as_of OR excluded.by_person > executor_harness_removals.by_person`
	harnessRefusedStatement = `SELECT path, as_of FROM executor_harness_removals INDEXED BY ` + harnessRemovalsKey + `
		WHERE agent_handle = ? AND harness = ? AND by_person = 1`
	dropHarnessRemovalStatement = `DELETE FROM executor_harness_removals INDEXED BY ` + harnessRemovalsKey + `
		WHERE agent_handle = ? AND harness = ? AND path = ?`

	// harnessFileTurnsStatement is the turns one file's entries name.
	harnessFileTurnsStatement = `SELECT turn_id FROM executor_harness_entries INDEXED BY ` +
		harnessEntriesKey + ` WHERE agent_handle = ? AND harness = ? AND path = ?`

	// harnessTurnNamedStatement is whether any entry of a set names a turn.
	harnessTurnNamedStatement = `SELECT 1 FROM executor_harness_entries INDEXED BY ` + harnessTurnIdx + `
		WHERE agent_handle = ? AND harness = ? AND turn_id = ? LIMIT 1`

	// putHarnessFileStatement writes one file whole.
	putHarnessFileStatement = `
		INSERT INTO executor_harness_files (agent_handle, harness, path, kind, format, digest, size,
			executable, unloaded, binary, kept_bytes, content, object, object_hash, object_size, content_key,
			written_by, written_at, as_of, version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_handle, harness, path) DO UPDATE SET kind = excluded.kind,
			format = excluded.format, digest = excluded.digest, size = excluded.size,
			executable = excluded.executable, unloaded = excluded.unloaded, binary = excluded.binary,
			kept_bytes = excluded.kept_bytes,
			content = excluded.content, object = excluded.object,
			object_hash = excluded.object_hash, object_size = excluded.object_size,
			content_key = excluded.content_key, written_by = excluded.written_by,
			written_at = excluded.written_at, as_of = excluded.as_of,
			version = excluded.version
		WHERE excluded.version > executor_harness_files.version`

	// removeHarnessFileStatement and removeHarnessEntriesStatement remove one
	// file and its entries; insertHarnessEntryStatement writes one entry.
	removeHarnessFileStatement = `DELETE FROM executor_harness_files INDEXED BY ` + harnessFilesKey + `
		WHERE agent_handle = ? AND harness = ? AND path = ?`
	removeHarnessEntriesStatement = `DELETE FROM executor_harness_entries INDEXED BY ` + harnessEntriesKey + `
		WHERE agent_handle = ? AND harness = ? AND path = ?`
	insertHarnessEntryStatement = `
		INSERT INTO executor_harness_entries (agent_handle, harness, path, entry_key, turn_id, version)
		VALUES (?, ?, ?, ?, ?, ?)`

	// putHarnessTurnStatement writes a turn's provenance; forgetHarnessTurn
	// removes one no entry names any more.
	putHarnessTurnStatement = `
		INSERT INTO executor_harness_turns (agent_handle, harness, turn_id, authors, more_authors, outside,
			web, at, as_of, version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_handle, harness, turn_id) DO UPDATE SET authors = excluded.authors,
			more_authors = excluded.more_authors, outside = excluded.outside, web = excluded.web,
			at = excluded.at, as_of = excluded.as_of, version = excluded.version
		WHERE excluded.version > executor_harness_turns.version`
	forgetHarnessTurnStatement = `DELETE FROM executor_harness_turns INDEXED BY ` + harnessTurnsKey + `
		WHERE agent_handle = ? AND harness = ? AND turn_id = ?`

	// putLeftOutStatement keeps what one take left out, by its operation;
	// leftOutTakesStatement is a set's rows, the newest first, each with whether
	// it is a take that left nothing out, and dropLeftOutStatement drops one.
	putLeftOutStatement = `
		INSERT INTO executor_harness_left_out (agent_handle, harness, op_id, turn_id, files, more, at, version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_handle, harness, op_id) DO UPDATE SET turn_id = excluded.turn_id,
			files = excluded.files, more = excluded.more, at = excluded.at, version = excluded.version
		WHERE excluded.version > executor_harness_left_out.version`
	leftOutTakesStatement = `SELECT op_id, turn_id, version, more = 0 AND files = '[]'
		FROM executor_harness_left_out INDEXED BY ` + harnessLeftIdx + `
		WHERE agent_handle = ? AND harness = ? ORDER BY version DESC`
	dropLeftOutStatement = `DELETE FROM executor_harness_left_out INDEXED BY ` + harnessLeftKey + `
		WHERE agent_handle = ? AND harness = ? AND op_id = ?`

	// The statements a seat's removal takes its harness files by.
	seatHarnessFilesStatement   = `DELETE FROM executor_harness_files WHERE agent_handle = ?`
	seatHarnessEntriesStatement = `DELETE FROM executor_harness_entries WHERE agent_handle = ?`
	seatHarnessTurnsStatement   = `DELETE FROM executor_harness_turns WHERE agent_handle = ?`
	seatHarnessLeftOutStatement = `DELETE FROM executor_harness_left_out WHERE agent_handle = ?`

	seatHarnessRemovalsStatement = `DELETE FROM executor_harness_removals WHERE agent_handle = ?`
)

// applyHarness writes one record of a seat's harness files.
func applyHarness(ctx context.Context, tx *sql.Tx, c applyContext, payload any) (int, error) {
	p, ok := payload.(HarnessFiles)
	if !ok {
		return 0, fmt.Errorf("executordomain: the %s record at %s carries a %T", c.record.Op, c.position, payload)
	}
	if err := harnessRefused(c, p); err != nil {
		// NEVER SILENT: its writer refuses such a record too, so one on the log came
		// from a build that holds others, and the rows of the two part here.
		log.WarnContext(ctx, "executor_harness_record_skipped",
			"position", c.position.String(), "op", string(c.record.Op), "subject", c.record.Subject.String(),
			"why", err.Error(), "detail", "the record writes no rows; find the writer that recorded it at this position")
		return 0, nil
	}
	if len(c.record.Actor) > executorkeep.ActorMaxBytes {
		// NEVER SILENT: the writer refuses such an actor, so a record carrying
		// one came from a build or a writer that broke that rule, and its rows
		// would break the read answer's bound ([HarnessSetMaxBytes]).
		log.WarnContext(ctx, "executor_harness_record_skipped",
			"position", c.position.String(), "op", string(c.record.Op), "handle", p.Handle,
			"harness", p.Harness, "actor_bytes", len(c.record.Actor), "cap", executorkeep.ActorMaxBytes,
			"detail", "the record names an actor longer than the cap and writes no rows; "+
				"find the writer that recorded it at this position")
		return 0, nil
	}
	removal, err := readRemoval(ctx, tx, p.Handle)
	if err != nil {
		return 0, err
	}
	if removal > p.SeenRemoval {
		return 0, nil
	}
	unknown, err := harnessUnknownTurn(ctx, tx, p)
	if err != nil {
		return 0, err
	}
	if unknown != "" {
		// AS LOUD AS THE TWO ABOVE: the whole record goes with it, the run's other notes too.
		log.WarnContext(ctx, "executor_harness_record_skipped",
			"position", c.position.String(), "op", string(c.record.Op), "handle", p.Handle,
			"harness", p.Harness, "turn", unknown, "detail", "the record names a turn the seat's files say nothing "+
				"of and writes no rows; find the writer that recorded it at this position")
		return 0, nil
	}
	w := harnessApply{ctx: ctx, tx: tx, c: c, p: p, unnamed: map[string]bool{}}
	for _, path := range p.Remove {
		if err = w.remove(path); err != nil {
			return w.written, err
		}
	}
	if len(p.Remove) > 0 {
		if err = w.forgetRemovals(); err != nil {
			return w.written, err
		}
	}
	for _, put := range p.Put {
		if err = w.put(put); err != nil {
			return w.written, err
		}
	}
	if err = w.unmerged(); err != nil {
		return w.written, err
	}
	if err = w.saved(); err != nil {
		return w.written, err
	}
	if p.Turn != nil {
		if err = w.putTurn(*p.Turn); err != nil {
			return w.written, err
		}
		// A TURN NO ENTRY AND NO UNMERGED TEXT NAMES (it only removed files)
		// keeps no provenance row: forget weighs it with the rest.
		w.unnamed[p.Turn.Turn] = true
	}
	if err = w.forget(); err != nil {
		return w.written, err
	}
	if c.record.Op == OpHarnessApply {
		err = w.leftOut()
	}
	return w.written, err
}

// harnessApply is one harness record's writes, and the turns its rewritten
// and removed files' entries named, which go once no entry names them.
type harnessApply struct {
	ctx     context.Context
	tx      *sql.Tx
	c       applyContext
	p       HarnessFiles
	unnamed map[string]bool
	written int
}

// exec runs one write, counting its rows.
func (w *harnessApply) exec(statement string, args ...any) error {
	res, err := w.tx.ExecContext(w.ctx, statement, args...)
	if err != nil {
		return fmt.Errorf("executordomain: apply %s's %s files at %s: %w", w.p.Handle, w.p.Harness,
			w.c.position, err)
	}
	w.written += affected(res)
	return nil
}

// file is path's version row, and whether it was last written at or past this
// record, so a redelivered record writes nothing new over it. Zero for no row.
func (w *harnessApply) file(path string) (_ harnessFileVersion, done bool, _ error) {
	v, _, err := readHarnessVersion(w.ctx, w.tx, w.p.Handle, w.p.Harness, path)
	return v, v.version >= w.c.packed, err
}

// change is the instant this record's change is of: a late apply's filing, or
// the broker's own.
func (w *harnessApply) change() int64 {
	if w.p.AsOf.IsZero() {
		return w.c.at()
	}
	return store.EncodeTime(w.p.AsOf)
}

// asOf is the column of a row this record writes over one as of was, 0 for none.
// NEVER LOWERED: what a late record writes was changed since by whoever wrote
// was. 0 where it is the record's own instant, which the row says already.
func (w *harnessApply) asOf(was int64) int64 {
	if of := max(was, w.change()); of != w.c.at() {
		return of
	}
	return 0
}

// one is the instant statement answers over the set and args, 0 for no row.
func (w *harnessApply) one(statement string, args ...any) (int64, error) {
	var at int64
	err := w.tx.QueryRowContext(w.ctx, statement, append([]any{w.p.Handle, w.p.Harness}, args...)...).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return at, err
}

// putTurn writes the provenance of the record's turn.
func (w *harnessApply) putTurn(turn executorkeep.TurnProvenance) error {
	was, err := w.one(harnessTurnAsOfStatement, turn.Turn)
	if err != nil {
		return err
	}
	authors, _ := json.Marshal(nonNil(turn.Authors))
	return w.exec(putHarnessTurnStatement, w.p.Handle, w.p.Harness, turn.Turn, string(authors),
		turn.MoreAuthors, flag(turn.Outside), flag(turn.Web), w.c.at(), w.asOf(was), w.c.packed)
}

// clearEntries removes path's entries, noting the turns they named.
func (w *harnessApply) clearEntries(path string) error {
	rows, err := w.tx.QueryContext(w.ctx, harnessFileTurnsStatement, w.p.Handle, w.p.Harness, path)
	if err != nil {
		return err
	}
	for rows.Next() {
		var turn string
		if err = rows.Scan(&turn); err != nil {
			_ = rows.Close()
			return err
		}
		if turn != "" {
			w.unnamed[turn] = true
		}
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	return w.exec(removeHarnessEntriesStatement, w.p.Handle, w.p.Harness, path)
}

// remove takes one file and its entries off the set, which keeps the instant that
// file was last changed as of: a person may have deleted an entry of it after a
// late record that empties it was filed. A person's delete of one gone already is
// kept as theirs.
func (w *harnessApply) remove(path string) error {
	was, done, err := w.file(path)
	if err != nil || done || was.version == 0 && !w.p.ByPerson {
		return err
	}
	if err = w.exec(putHarnessRemovalStatement, w.p.Handle, w.p.Harness, path, max(was.asOf, w.change()),
		flag(w.p.ByPerson)); err != nil {
		return err
	}
	if err = w.clearEntries(path); err != nil {
		return err
	}
	return w.exec(removeHarnessFileStatement, w.p.Handle, w.p.Harness, path)
}

// forgetRemovals drops the instant of every removed file no capture can still ask
// for, one past the operation ledger's horizon behind this record, and of each past
// [executorkeep.HarnessSetMaxRemovals], the oldest first and of one instant the
// first by path. BY THE RECORD'S OWN INSTANT AND NO SCAN'S ORDER, so every node
// drops the same.
func (w *harnessApply) forgetRemovals() error {
	removals, err := readHarnessInstants(w.ctx, w.tx, harnessRemovalsStatement, w.p.Handle, w.p.Harness)
	if err != nil {
		return err
	}
	for _, path := range removalsPast(removals, w.c.at()) {
		if err = w.exec(dropHarnessRemovalStatement, w.p.Handle, w.p.Harness, path); err != nil {
			return err
		}
	}
	return nil
}

// removalsPast is each of removals a record at the instant at forgets
// ([harnessApply.forgetRemovals]).
func removalsPast(removals map[string]int64, at int64) []string {
	oldest := slices.SortedFunc(maps.Keys(removals), func(a, b string) int {
		return cmp.Or(cmp.Compare(removals[a], removals[b]), cmp.Compare(a, b))
	})
	horizon := store.EncodeTime(store.DecodeTime(at).Add(-statelog.MintHorizon))
	for i, path := range oldest {
		if removals[path] >= horizon && len(oldest)-i <= executorkeep.HarnessSetMaxRemovals {
			return oldest[:i]
		}
	}
	return oldest
}

// madeAgain is the instant a file the set does not hold was last changed as of,
// which its new row carries on, 0 for none. A late record that finds none cannot
// tell a file never held from one removed it is not known when, so its row is as
// of its landing: dated by its filing, it would let the next capture write back
// what that removal took.
func (w *harnessApply) madeAgain(path string) (int64, error) {
	at, err := w.one(harnessRemovalStatement, path)
	switch {
	case err != nil:
		return 0, err
	case at != 0:
		return at, w.exec(dropHarnessRemovalStatement, w.p.Handle, w.p.Harness, path)
	case !w.p.AsOf.IsZero():
		return w.c.at(), nil
	}
	return 0, nil
}

// put writes one file whole, replacing its entries.
func (w *harnessApply) put(f HarnessPut) error {
	was, done, err := w.file(f.Path)
	if err != nil || done {
		return err
	}
	if was.version == 0 {
		if was.asOf, err = w.madeAgain(f.Path); err != nil {
			return err
		}
	}
	if err = w.clearEntries(f.Path); err != nil {
		return err
	}
	var content, object any
	if f.Inline() {
		content = f.Content
	} else {
		object = f.Object
	}
	if err = w.exec(putHarnessFileStatement, w.p.Handle, w.p.Harness, f.Path, string(f.Kind), f.Format,
		f.Digest, f.Size, flag(f.Executable), flag(f.Unloaded), flag(f.Binary), f.keptBytes(), content, object,
		f.ObjectHash, f.ObjectSize, f.ContentKey,
		w.c.record.Actor, w.c.at(), w.asOf(was.asOf), w.c.packed); err != nil {
		return err
	}
	for _, group := range f.Entries {
		for _, key := range group.Keys {
			if err = w.exec(insertHarnessEntryStatement, w.p.Handle, w.p.Harness, f.Path, key, group.Turn,
				w.c.packed); err != nil {
				return err
			}
		}
	}
	return nil
}

// forget removes every turn the record's files and unmerged texts stopped naming
// that no other of the set's names.
func (w *harnessApply) forget() error {
	turns := make([]string, 0, len(w.unnamed))
	for turn := range w.unnamed {
		turns = append(turns, turn)
	}
	slices.Sort(turns)
	for _, turn := range turns {
		named, err := w.names(turn)
		if err != nil {
			return err
		}
		if named {
			continue
		}
		if err = w.exec(forgetHarnessTurnStatement, w.p.Handle, w.p.Harness, turn); err != nil {
			return err
		}
	}
	return nil
}

// names reports whether an entry or an unmerged text of the set names turn.
func (w *harnessApply) names(turn string) (bool, error) {
	for _, statement := range []string{harnessTurnNamedStatement, harnessUnmergedTurnStatement} {
		switch one, err := w.one(statement, turn); {
		case err != nil:
			return false, err
		case one != 0:
			return true, nil
		}
	}
	return false, nil
}

// leftOut keeps what an apply left out, a row of its own, and drops each row it
// leaves behind: an earlier take's of its own job, whose one word is its last,
// and every one past [executorkeep.HarnessLeftOutTakes], the oldest first.
//
// A TAKE THAT LEFT NOTHING OUT HAS A ROW TOO, while it is the newest and an
// older one left something out: it is how a reader knows that what is listed is
// past. It counts for no bound, and the next take drops it.
func (w *harnessApply) leftOut() error {
	op, turn, clean := w.c.record.OpID, w.p.Turn.Turn, w.p.LeftOut.Empty()
	takes, err := w.leftOutTakes()
	if err != nil {
		return err
	}
	kept, newer := 0, false
	if !clean {
		kept++
	}
	for _, t := range takes {
		switch {
		case t.op == op:
			continue // this record, applied again
		case t.version > w.c.packed:
			newer = true
		case t.clean, t.turn == turn && sameJob(t.op, op), kept >= executorkeep.HarnessLeftOutTakes:
			if err = w.exec(dropLeftOutStatement, w.p.Handle, w.p.Harness, t.op); err != nil {
				return err
			}
			continue
		}
		kept++
	}
	if clean && (kept == 0 || newer) {
		return nil
	}
	files := []byte("[]") // one spelling of no file named, which leftOutTakesStatement reads
	if len(w.p.LeftOut.Files) > 0 {
		if files, err = json.Marshal(w.p.LeftOut.Files); err != nil {
			return err
		}
	}
	return w.exec(putLeftOutStatement, w.p.Handle, w.p.Harness, op, turn, string(files), w.p.LeftOut.More,
		w.c.at(), w.c.packed)
}

// leftOutTake is one row of a set's takes, clean for one that left nothing out.
type leftOutTake struct {
	op, turn string
	version  int64
	clean    bool
}

// leftOutTakes is the set's, the newest first.
func (w *harnessApply) leftOutTakes() ([]leftOutTake, error) {
	rows, err := w.tx.QueryContext(w.ctx, leftOutTakesStatement, w.p.Handle, w.p.Harness)
	if err != nil {
		return nil, err
	}
	var out []leftOutTake
	for rows.Next() {
		var t leftOutTake
		if err = rows.Scan(&t.op, &t.turn, &t.version, &t.clean); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, t)
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

// sameJob reports whether two takes of one turn are of one job of it: every
// take of a job is minted at one instant, its launch's, whatever it found the
// job in ([HarnessApplyOpID]), and two jobs of a turn never start at one.
func sameJob(a, b string) bool {
	x, xOK := statelog.OpMintedAt(a)
	y, yOK := statelog.OpMintedAt(b)
	return xOK && yOK && x.Equal(y)
}

// harnessUnknownTurn is a turn the record's entries or unmerged texts name that is
// neither its own nor one the set keeps the provenance of, "" for none: what it read
// nobody could say.
func harnessUnknownTurn(ctx context.Context, tx *sql.Tx, p HarnessFiles) (string, error) {
	named := map[string]bool{}
	for _, put := range p.Put {
		for _, group := range put.Entries {
			named[group.Turn] = true
		}
	}
	for _, u := range p.Unmerged {
		named[u.Turn] = true
	}
	for turn := range named {
		if turn == "" || (p.Turn != nil && turn == p.Turn.Turn) {
			continue
		}
		if _, err := scanHarnessTurn(tx.QueryRowContext(ctx, harnessTurnStatement, p.Handle, p.Harness,
			turn)); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return turn, nil
			}
			return "", err
		}
	}
	return "", nil
}

// harnessRefused is why the apply writes nothing for a record, by rule 2 of the
// applier, nil where it writes it: it names another set than its subject, or
// [harnessWellFormed] refuses it.
func harnessRefused(c applyContext, p HarnessFiles) error {
	if !c.on(HarnessSubject(p.Handle, p.Harness)) {
		return invalid("%q's harness %q is not the set its subject names", p.Handle, p.Harness)
	}
	return harnessWellFormed(c.record.Op, p)
}

// harnessWellFormed refuses a record its writer could not have decided: each
// refusal names the field, as [Writer] refuses the same before publishing.
func harnessWellFormed(op OpKind, p HarnessFiles) error {
	switch {
	case !iam.ValidSeatHandle(p.Handle) || !executorkeep.ValidHarness(p.Harness):
		return invalid("%q's harness %q names no set", p.Handle, p.Harness)
	case (op == OpHarnessApply) != (p.Turn != nil):
		return invalid("a turn's provenance rides an apply, and only an apply")
	case op != OpHarnessApply && !p.AsOf.IsZero():
		return invalid("only a late apply names the instant its change is of")
	case p.ByPerson && (op == OpHarnessApply || len(p.Remove) == 0):
		return invalid("only a person's delete of a file is by a person")
	case op != OpHarnessApply && !p.LeftOut.Empty():
		return invalid("only an apply names files it left out")
	case !p.LeftOut.Within():
		return invalid("the left-out files are past their bounds")
	case len(p.Put) > executorkeep.HarnessSetMaxFiles || len(p.Remove) > executorkeep.HarnessSetMaxFiles:
		return invalid("the record writes %d files and removes %d, past the %d a set holds", len(p.Put),
			len(p.Remove), executorkeep.HarnessSetMaxFiles)
	case op != OpHarnessApply && len(p.Put)+len(p.Remove)+len(p.UnmergedGone) == 0:
		return invalid("the record writes and removes nothing")
	}
	if err := p.unmergedWellFormed(op); err != nil {
		return err
	}
	if err := p.savedWellFormed(op); err != nil {
		return err
	}
	if p.Turn != nil {
		if err := p.Turn.Validate(); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	paths := map[string]bool{}
	for _, path := range p.Remove {
		if !executorkeep.ValidHarnessPath(path) || paths[path] {
			return invalid("the removed path %q is no path, or named twice", path)
		}
		paths[path] = true
	}
	keyed := 0
	for _, put := range p.Put {
		if !executorkeep.ValidHarnessPath(put.Path) || paths[put.Path] {
			return invalid("the written path %q is no path, or named twice", put.Path)
		}
		paths[put.Path] = true
		n, err := put.wellFormed()
		if err != nil {
			return err
		}
		keyed += n
	}
	if keyed > executorkeep.HarnessSetMaxEntries {
		return invalid("the record's files hold %d keyed entries, past the %d a set holds", keyed,
			executorkeep.HarnessSetMaxEntries)
	}
	if p.Wide != p.isWide() {
		return invalid("the record writes %d files, removes %d and holds %d keyed entries, and says wide: %t",
			len(p.Put), len(p.Remove), keyed, p.Wide)
	}
	return nil
}

// wellFormed refuses a file no reader could read back as it was written, and
// answers how many keyed entries it holds.
func (f HarnessPut) wellFormed() (int, error) {
	digest, err := hex.DecodeString(f.Digest)
	switch {
	case !f.Kind.Valid():
		return 0, invalid("file %q is of kind %q, not one of %s", f.Path, f.Kind, words.Or(executorkeep.FileKinds))
	case f.Format == "" || len(f.Format) > executorkeep.FormatNameMaxBytes:
		return 0, invalid("file %q names format %q", f.Path, f.Format)
	case err != nil || len(digest) != 32 || hex.EncodeToString(digest) != f.Digest:
		return 0, invalid("file %q's digest %q is no SHA-256 in lowercase hex", f.Path, f.Digest)
	case f.Size < 0 || f.Size > f.maxBytes():
		return 0, invalid("file %q is %d bytes, past the %d a file of its kind holds", f.Path, f.Size,
			f.maxBytes())
	case f.Binary && (f.Inline() || f.Format != executorkeep.WholeFile.Name()):
		return 0, invalid("file %q is a store, which a record names in its object and keeps whole", f.Path)
	case f.Inline() && (int64(len(f.Content)) != f.Size || !utf8.ValidString(f.Content) ||
		executorkeep.FileDigest(f.Content) != f.Digest || encodedLen(f.Content) > HarnessInlineMaxBytes):
		return 0, invalid("file %q's inline content is not the %d bytes of text its digest names, within "+
			"%d encoded", f.Path, f.Size, HarnessInlineMaxBytes)
	case !f.Inline() && (f.Content != "" || !nameable(f.Object, f.ObjectHash) || f.ObjectSize <= 0 ||
		f.ObjectSize > f.sealedMaxBytes() || f.ContentKey == "" ||
		len(f.ContentKey) > ContentKeyMaxBytes):
		return 0, invalid("file %q names an object no reader can open", f.Path)
	case len(f.Entries) == 0:
		return 0, invalid("file %q holds no entry: a file is at least its whole", f.Path)
	}
	keys := map[string]bool{}
	keyed := 0
	for _, group := range f.Entries {
		if len(group.Keys) == 0 {
			return 0, invalid("file %q names turn %q writing no entry", f.Path, group.Turn)
		}
		if group.Turn != "" && len(group.Turn) > executorkeep.TurnIDMaxBytes {
			return 0, invalid("file %q names turn %q", f.Path, group.Turn)
		}
		for _, key := range group.Keys {
			if keys[key] || !executorkeep.ValidEntryKey(key) {
				return 0, invalid("file %q names entry %q twice or past its alphabet", f.Path, key)
			}
			keys[key] = true
			if key != "" {
				keyed++
			}
		}
	}
	if f.Binary && keyed > 0 {
		return 0, invalid("file %q is a store and names %d keyed entries: a store is kept whole", f.Path, keyed)
	}
	return keyed, nil
}

// maxBytes is the most a file of the put's kind holds: a store's bound
// ([executorkeep.HarnessStoresMaxBytes]), or a text file's.
func (f HarnessPut) maxBytes() int64 {
	if f.Binary {
		return executorkeep.HarnessStoresMaxBytes
	}
	return executorkeep.HarnessFileMaxBytes
}

// sealedMaxBytes is the largest object a file of the put's kind is kept as.
func (f HarnessPut) sealedMaxBytes() int64 {
	if f.Binary {
		return executorkeep.HarnessStoreSealedMaxBytes
	}
	return executorkeep.HarnessSealedMaxBytes
}

// keptBytes is what the file costs its set's bound ([executorkeep.KeptBytes]).
func (f HarnessPut) keptBytes() int64 {
	return executorkeep.KeptBytes(f.Size, encodedLen(f.Content), f.Inline())
}

// encodedLen is how many bytes JSON writes s in, its quotes excluded.
func encodedLen(s string) int {
	raw, err := json.Marshal(s)
	if err != nil {
		return len(s) * 6
	}
	return len(raw) - 2
}

// nonNil is s, or an empty slice for none, so a column of JSON reads `[]`.
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
