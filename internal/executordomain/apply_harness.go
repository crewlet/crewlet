package executordomain

import (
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
	// last written at, in path order: what a writer's plan is held to.
	harnessVersionsStatement = `SELECT path, version FROM executor_harness_files INDEXED BY ` +
		harnessFilesKey + ` WHERE agent_handle = ? AND harness = ? ORDER BY path`

	// harnessFileVersionStatement is one file's version, by its key.
	harnessFileVersionStatement = `SELECT version FROM executor_harness_files INDEXED BY ` +
		harnessFilesKey + ` WHERE agent_handle = ? AND harness = ? AND path = ?`

	// harnessFileTurnsStatement is the turns one file's entries name.
	harnessFileTurnsStatement = `SELECT turn_id FROM executor_harness_entries INDEXED BY ` +
		harnessEntriesKey + ` WHERE agent_handle = ? AND harness = ? AND path = ?`

	// harnessTurnNamedStatement is whether any entry of a set names a turn,
	// and harnessTurnPlacedStatement whether any of its places does.
	harnessTurnNamedStatement = `SELECT 1 FROM executor_harness_entries INDEXED BY ` + harnessTurnIdx + `
		WHERE agent_handle = ? AND harness = ? AND turn_id = ? LIMIT 1`
	harnessTurnPlacedStatement = `SELECT 1 FROM executor_harness_places INDEXED BY ` + harnessPlacesKey + `
		WHERE agent_handle = ? AND harness = ? AND turn_id = ? LIMIT 1`

	// harnessPlaceStatement is one place's turn and version, by its key.
	harnessPlaceStatement = `SELECT turn_id, version FROM executor_harness_places INDEXED BY ` +
		harnessPlacesKey + ` WHERE agent_handle = ? AND harness = ? AND dir = ?`

	// putHarnessFileStatement writes one file whole.
	putHarnessFileStatement = `
		INSERT INTO executor_harness_files (agent_handle, harness, path, kind, format, digest, size,
			executable, unloaded, kept_bytes, content, object, object_hash, object_size, content_key,
			written_by, written_at, version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_handle, harness, path) DO UPDATE SET kind = excluded.kind,
			format = excluded.format, digest = excluded.digest, size = excluded.size,
			executable = excluded.executable, unloaded = excluded.unloaded, kept_bytes = excluded.kept_bytes,
			content = excluded.content, object = excluded.object,
			object_hash = excluded.object_hash, object_size = excluded.object_size,
			content_key = excluded.content_key, written_by = excluded.written_by,
			written_at = excluded.written_at, version = excluded.version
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
			web, at, version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_handle, harness, turn_id) DO UPDATE SET authors = excluded.authors,
			more_authors = excluded.more_authors, outside = excluded.outside, web = excluded.web,
			at = excluded.at, version = excluded.version
		WHERE excluded.version > executor_harness_turns.version`
	forgetHarnessTurnStatement = `DELETE FROM executor_harness_turns INDEXED BY ` + harnessTurnsKey + `
		WHERE agent_handle = ? AND harness = ? AND turn_id = ?`

	// putLeftOutStatement keeps what a set's newest apply left out, and
	// clearLeftOutStatement drops it for one that left nothing out.
	putLeftOutStatement = `
		INSERT INTO executor_harness_left_out (agent_handle, harness, turn_id, files, more, at, version)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_handle, harness) DO UPDATE SET turn_id = excluded.turn_id,
			files = excluded.files, more = excluded.more, at = excluded.at, version = excluded.version
		WHERE excluded.version > executor_harness_left_out.version`
	clearLeftOutStatement = `DELETE FROM executor_harness_left_out INDEXED BY ` + harnessLeftKey + `
		WHERE agent_handle = ? AND harness = ? AND version < ?`

	// putPlaceStatement keeps where a set's harness last said it kept a memory
	// directory: replaced only by another place, deleted only with the seat.
	putPlaceStatement = `
		INSERT INTO executor_harness_places (agent_handle, harness, dir, place, turn_id, at, version)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_handle, harness, dir) DO UPDATE SET place = excluded.place,
			turn_id = excluded.turn_id, at = excluded.at, version = excluded.version
		WHERE excluded.version > executor_harness_places.version`
	unplaceStatement = `DELETE FROM executor_harness_places INDEXED BY ` + harnessPlacesKey + `
		WHERE agent_handle = ? AND harness = ? AND dir = ? AND version < ?`

	// The statements a seat's removal takes its harness files by.
	seatHarnessFilesStatement   = `DELETE FROM executor_harness_files WHERE agent_handle = ?`
	seatHarnessEntriesStatement = `DELETE FROM executor_harness_entries WHERE agent_handle = ?`
	seatHarnessTurnsStatement   = `DELETE FROM executor_harness_turns WHERE agent_handle = ?`
	seatHarnessLeftOutStatement = `DELETE FROM executor_harness_left_out WHERE agent_handle = ?`
	seatHarnessPlacesStatement  = `DELETE FROM executor_harness_places WHERE agent_handle = ?`
)

// applyHarness writes one record of a seat's harness files.
func applyHarness(ctx context.Context, tx *sql.Tx, c applyContext, payload any) (int, error) {
	p, ok := payload.(HarnessFiles)
	if !ok {
		return 0, fmt.Errorf("executordomain: the %s record at %s carries a %T", c.record.Op, c.position, payload)
	}
	if !c.on(HarnessSubject(p.Handle, p.Harness)) || !harnessAdmitted(c.record.Op, p) {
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
	named, err := harnessTurnsStand(ctx, tx, p)
	if err != nil || !named {
		return 0, err
	}
	w := harnessApply{ctx: ctx, tx: tx, c: c, p: p, unnamed: map[string]bool{}}
	for _, path := range p.Remove {
		if err = w.remove(path); err != nil {
			return w.written, err
		}
	}
	for _, put := range p.Put {
		if err = w.put(put); err != nil {
			return w.written, err
		}
	}
	if p.Turn != nil {
		authors, _ := json.Marshal(nonNil(p.Turn.Authors))
		if err = w.exec(putHarnessTurnStatement, p.Handle, p.Harness, p.Turn.Turn, string(authors),
			p.Turn.MoreAuthors, flag(p.Turn.Outside), flag(p.Turn.Web), c.at(), c.packed); err != nil {
			return w.written, err
		}
		// A TURN WHOSE CHANGE NAMES NO ENTRY AND NO PLACE (it only removed
		// files) keeps no provenance row: forget weighs it with the rest.
		w.unnamed[p.Turn.Turn] = true
	}
	switch c.record.Op {
	case OpHarnessApply:
		if err = w.leftOut(); err == nil {
			err = w.places()
		}
	case OpHarnessUnplace:
		err = w.place(p.Unplaced, "", "")
	}
	if err != nil {
		return w.written, err
	}
	return w.written, w.forget()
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

// current reports whether path was last written at or past this record, so a
// redelivered record writes nothing new over it.
func (w *harnessApply) current(path string) (bool, error) {
	var version int64
	err := w.tx.QueryRowContext(w.ctx, harnessFileVersionStatement, w.p.Handle, w.p.Harness, path).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil && version >= w.c.packed, err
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

// remove takes one file and its entries off the set.
func (w *harnessApply) remove(path string) error {
	if done, err := w.current(path); err != nil || done {
		return err
	}
	if err := w.clearEntries(path); err != nil {
		return err
	}
	return w.exec(removeHarnessFileStatement, w.p.Handle, w.p.Harness, path)
}

// put writes one file whole, replacing its entries.
func (w *harnessApply) put(f HarnessPut) error {
	if done, err := w.current(f.Path); err != nil || done {
		return err
	}
	if err := w.clearEntries(f.Path); err != nil {
		return err
	}
	var content, object any
	if f.Inline() {
		content = f.Content
	} else {
		object = f.Object
	}
	if err := w.exec(putHarnessFileStatement, w.p.Handle, w.p.Harness, f.Path, string(f.Kind), f.Format,
		f.Digest, f.Size, flag(f.Executable), flag(f.Unloaded), f.keptBytes(), content, object, f.ObjectHash, f.ObjectSize, f.ContentKey,
		w.c.record.Actor, w.c.at(), w.c.packed); err != nil {
		return err
	}
	for _, group := range f.Entries {
		for _, key := range group.Keys {
			if err := w.exec(insertHarnessEntryStatement, w.p.Handle, w.p.Harness, f.Path, key, group.Turn,
				w.c.packed); err != nil {
				return err
			}
		}
	}
	return nil
}

// forget removes every turn the record's files and places stopped naming that
// no other entry or place of the set names.
func (w *harnessApply) forget() error {
	turns := make([]string, 0, len(w.unnamed))
	for turn := range w.unnamed {
		turns = append(turns, turn)
	}
	slices.Sort(turns)
	for _, turn := range turns {
		named, err := w.named(turn)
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

// named reports whether an entry or a place of the set names turn.
func (w *harnessApply) named(turn string) (bool, error) {
	for _, statement := range []string{harnessTurnNamedStatement, harnessTurnPlacedStatement} {
		var one int
		err := w.tx.QueryRowContext(w.ctx, statement, w.p.Handle, w.p.Harness, turn).Scan(&one)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
	}
	return false, nil
}

// leftOut keeps what an apply left out, or drops what an older one did.
func (w *harnessApply) leftOut() error {
	if w.p.LeftOut.Empty() {
		return w.exec(clearLeftOutStatement, w.p.Handle, w.p.Harness, w.c.packed)
	}
	files, err := json.Marshal(w.p.LeftOut.Files)
	if err != nil {
		return err
	}
	return w.exec(putLeftOutStatement, w.p.Handle, w.p.Harness, w.p.Turn.Turn, string(files), w.p.LeftOut.More,
		w.c.at(), w.c.packed)
}

// places keeps each place the apply records, in path order.
func (w *harnessApply) places() error {
	for _, dir := range slices.Sorted(maps.Keys(w.p.Placed)) {
		if err := w.place(dir, w.p.Placed[dir], w.p.Turn.Turn); err != nil {
			return err
		}
	}
	return nil
}

// place writes dir's place as turn's, or deletes it for an empty place,
// unless the row was written at or past this record. The turn the row named
// before is weighed by forget: a place names its turn as an entry does.
func (w *harnessApply) place(dir, place, turn string) error {
	var was string
	var version int64
	err := w.tx.QueryRowContext(w.ctx, harnessPlaceStatement, w.p.Handle, w.p.Harness, dir).Scan(&was, &version)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return err
	case version >= w.c.packed:
		return nil
	case was != turn:
		w.unnamed[was] = true
	}
	if place == "" {
		return w.exec(unplaceStatement, w.p.Handle, w.p.Harness, dir, w.c.packed)
	}
	return w.exec(putPlaceStatement, w.p.Handle, w.p.Harness, dir, place, turn, w.c.at(), w.c.packed)
}

// harnessTurnsStand reports whether every turn the record's entries name is
// its own or one the set keeps the provenance of, so no entry names a turn
// nobody can read.
func harnessTurnsStand(ctx context.Context, tx *sql.Tx, p HarnessFiles) (bool, error) {
	asked := map[string]bool{}
	for _, put := range p.Put {
		for _, group := range put.Entries {
			if group.Turn == "" || asked[group.Turn] || (p.Turn != nil && group.Turn == p.Turn.Turn) {
				continue
			}
			asked[group.Turn] = true
			if _, err := scanHarnessTurn(tx.QueryRowContext(ctx, harnessTurnStatement, p.Handle, p.Harness,
				group.Turn)); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return false, nil
				}
				return false, err
			}
		}
	}
	return true, nil
}

// harnessAdmitted reports whether the apply writes a record: one
// [harnessWellFormed] refuses writes nothing, by rule 2 of the applier.
func harnessAdmitted(op OpKind, p HarnessFiles) bool { return harnessWellFormed(op, p) == nil }

// harnessWellFormed refuses a record its writer could not have decided: each
// refusal names the field, as [Writer] refuses the same before publishing.
func harnessWellFormed(op OpKind, p HarnessFiles) error {
	switch {
	case !iam.ValidSeatHandle(p.Handle) || !executorkeep.ValidHarness(p.Harness):
		return invalid("%q's harness %q names no set", p.Handle, p.Harness)
	case (op == OpHarnessApply) != (p.Turn != nil):
		return invalid("a turn's provenance rides an apply, and only an apply")
	case op != OpHarnessApply && !p.LeftOut.Empty():
		return invalid("only an apply names files it left out")
	case op != OpHarnessApply && len(p.Placed) > 0:
		return invalid("only an apply records where its harness kept its memory")
	case (op == OpHarnessUnplace) != (p.Unplaced != ""):
		return invalid("a person's delete of a place names its directory, and only it does")
	case op == OpHarnessUnplace && (len(p.Put)+len(p.Remove) > 0 || !executorkeep.ValidHarnessPath(p.Unplaced)):
		return invalid("a delete of a place writes no file, and %q is no path", p.Unplaced)
	case len(p.Placed) > executorkeep.HarnessPlacesMax:
		return invalid("the record places %d memory directories, past the %d a set records", len(p.Placed),
			executorkeep.HarnessPlacesMax)
	case !p.LeftOut.Within():
		return invalid("the left-out files are past their bounds")
	case len(p.Put) > executorkeep.HarnessSetMaxFiles || len(p.Remove) > executorkeep.HarnessSetMaxFiles:
		return invalid("the record writes %d files and removes %d, past the %d a set holds", len(p.Put),
			len(p.Remove), executorkeep.HarnessSetMaxFiles)
	case op != OpHarnessApply && op != OpHarnessUnplace && len(p.Put)+len(p.Remove) == 0:
		return invalid("the record writes and removes nothing")
	}
	if p.Turn != nil {
		if err := p.Turn.Validate(); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	for dir, place := range p.Placed {
		if !executorkeep.ValidHarnessPath(dir) || !executorkeep.ValidHarnessPath(place) {
			return invalid("the memory directory %q placed at %q is no path", dir, place)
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
	case f.Size < 0 || f.Size > executorkeep.HarnessFileMaxBytes:
		return 0, invalid("file %q is %d bytes, past the %d a file holds", f.Path, f.Size,
			executorkeep.HarnessFileMaxBytes)
	case f.Inline() && (int64(len(f.Content)) != f.Size || !utf8.ValidString(f.Content) ||
		executorkeep.FileDigest(f.Content) != f.Digest || encodedLen(f.Content) > HarnessInlineMaxBytes):
		return 0, invalid("file %q's inline content is not the %d bytes of text its digest names, within "+
			"%d encoded", f.Path, f.Size, HarnessInlineMaxBytes)
	case !f.Inline() && (f.Content != "" || !nameable(f.Object, f.ObjectHash) || f.ObjectSize <= 0 ||
		f.ObjectSize > executorkeep.HarnessSealedMaxBytes || f.ContentKey == "" ||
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
	return keyed, nil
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
