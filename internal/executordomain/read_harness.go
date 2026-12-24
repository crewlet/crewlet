package executordomain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// THE READS OF A SEAT'S HARNESS FILES (package doc, "A seat's harness
// files"): one harness's set whole, which a launch restores; a seat's sets a
// page at a time without their contents, which a person's view lists; and one
// file whole. Each over the seat's scope, at the level its caller asks for,
// each file with its entries and the provenance of the turn that wrote each.

// The indexes the harness statements are written for, named as for
// [sessionKey]: every one a primary key, so a set is read in path order.
const (
	harnessFilesKey   = "sqlite_autoindex_executor_harness_files_1"
	harnessEntriesKey = "sqlite_autoindex_executor_harness_entries_1"
	harnessTurnsKey   = "sqlite_autoindex_executor_harness_turns_1"
	harnessLeftKey    = "sqlite_autoindex_executor_harness_left_out_1"

	harnessRemovalsKey = "sqlite_autoindex_executor_harness_removals_1"

	// harnessTurnIdx is a set's entries by the turn that wrote them:
	// whether any still names a turn.
	harnessTurnIdx = "executor_harness_entries_turn_idx"

	// harnessLeftIdx is a set's takes that left something out by when each
	// applied: the newest first, and which are past the bound.
	harnessLeftIdx = "executor_harness_left_out_newest_idx"
)

// The statements the reads run, and the writer's decide reads a set by.
const (
	// harnessColumns are a file row's columns, its content included, and
	// harnessBareColumns the same with the content left out, its presence
	// alone told.
	harnessColumns = `path, kind, format, digest, size, executable, unloaded, binary, kept_bytes, content IS NOT NULL, content, object,
		object_hash, object_size, content_key, written_by, written_at`
	harnessBareColumns = `path, kind, format, digest, size, executable, unloaded, binary, kept_bytes, content IS NOT NULL, '', object,
		object_hash, object_size, content_key, written_by, written_at`

	// harnessSetStatement is one harness's files of a seat, in path order;
	// harnessBareSetStatement the same without their contents.
	harnessSetStatement = `SELECT ` + harnessColumns + ` FROM executor_harness_files INDEXED BY ` +
		harnessFilesKey + ` WHERE agent_handle = ? AND harness = ? ORDER BY path`
	harnessBareSetStatement = `SELECT ` + harnessBareColumns + ` FROM executor_harness_files INDEXED BY ` +
		harnessFilesKey + ` WHERE agent_handle = ? AND harness = ? ORDER BY path`

	// harnessFileStatement is one file, by its key.
	harnessFileStatement = `SELECT ` + harnessColumns + ` FROM executor_harness_files INDEXED BY ` +
		harnessFilesKey + ` WHERE agent_handle = ? AND harness = ? AND path = ?`

	// harnessNextStatement is the first harness of a seat after one that keeps
	// a file, and harnessNextLeftOutStatement the first that names a file left
	// out: a seat's harnesses are both, one seek each, since a harness whose
	// every change was left out (a first take of delivered files) keeps none.
	harnessNextStatement = `SELECT harness FROM executor_harness_files INDEXED BY ` + harnessFilesKey + `
		WHERE agent_handle = ? AND harness > ? ORDER BY harness LIMIT 1`
	harnessNextLeftOutStatement = `SELECT harness FROM executor_harness_left_out INDEXED BY ` +
		harnessLeftKey + ` WHERE agent_handle = ? AND harness > ? ORDER BY harness LIMIT 1`

	// harnessEntriesStatement is a set's entries in path then key order, and
	// harnessFileEntriesStatement one file's.
	harnessEntriesStatement = `SELECT path, entry_key, turn_id FROM executor_harness_entries INDEXED BY ` +
		harnessEntriesKey + ` WHERE agent_handle = ? AND harness = ? ORDER BY path, entry_key`
	harnessFileEntriesStatement = `SELECT path, entry_key, turn_id FROM executor_harness_entries INDEXED BY ` +
		harnessEntriesKey + ` WHERE agent_handle = ? AND harness = ? AND path = ? ORDER BY entry_key`

	// harnessTurnsStatement is the provenance of every turn a set's entries
	// name, and harnessTurnStatement one turn's.
	harnessTurnsStatement = `SELECT turn_id, authors, more_authors, outside, web FROM executor_harness_turns
		INDEXED BY ` + harnessTurnsKey + ` WHERE agent_handle = ? AND harness = ?`
	harnessTurnStatement = `SELECT turn_id, authors, more_authors, outside, web FROM executor_harness_turns
		INDEXED BY ` + harnessTurnsKey + ` WHERE agent_handle = ? AND harness = ? AND turn_id = ?`

	// harnessSetVersionStatement is what a set's version is made of
	// ([HarnessSet.Version]).
	harnessSetVersionStatement = `SELECT count(*), coalesce(max(version), 0) FROM executor_harness_files
		INDEXED BY ` + harnessFilesKey + ` WHERE agent_handle = ? AND harness = ?`

	// harnessLeftOutsStatement is what each of a set's takes left out, the
	// newest first, and harnessLeftOutStatement one take's, by its operation.
	harnessLeftOutsStatement = `SELECT turn_id, files, more, at FROM executor_harness_left_out INDEXED BY ` +
		harnessLeftIdx + ` WHERE agent_handle = ? AND harness = ? ORDER BY version DESC`
	harnessLeftOutStatement = `SELECT turn_id, files, more, at FROM executor_harness_left_out INDEXED BY ` +
		harnessLeftKey + ` WHERE agent_handle = ? AND harness = ? AND op_id = ?`
)

// HarnessFile is one of a seat's harness files, as its row keeps it.
type HarnessFile struct {
	Handle  string
	Harness string
	Path    string `untrusted:"name"`
	Kind    executorkeep.FileKind
	Format  string

	// Digest is the content's SHA-256 and Size its length; KeptBytes what it
	// costs its set's bound ([executorkeep.KeptBytes]).
	Digest    string
	Size      int64
	KeptBytes int64

	// Executable is whether a launch restores it with its executable bit.
	Executable bool

	// Unloaded is whether its harness keeps it and never loads it
	// ([executorkeep.FileChange]'s Unloaded): a full set gives its room to a
	// file the harness loads ([executorkeep.LeftEvicted]).
	Unloaded bool

	// Binary is whether it is a store its harness's row declares, kept whole
	// in its object, never inline, and never handed to a model as text
	// ([executorkeep.FileChange]'s Binary).
	Binary bool

	// Inline says the row holds the content, which Content then is, unless
	// the read left contents out. Otherwise Object names the sealed object
	// holding it under ContentKey ([SessionStore.OpenHarnessFile]).
	Inline     bool
	Content    string `untrusted:"fence"`
	Object     objstore.Object
	ContentKey string

	// WrittenBy is the actor of the record that last wrote it and WrittenAt
	// the broker's instant of that record.
	WrittenBy string `untrusted:"name"`
	WrittenAt time.Time

	// Entries is every entry the file holds, in key order.
	Entries []HarnessEntry
}

// HarnessEntry is one entry of a harness file: its key ("" for a file kept
// whole), the turn that wrote it ("" for one a record's actor wrote whole),
// and what that turn had read.
type HarnessEntry struct {
	Key        string `untrusted:"name"`
	Turn       string
	Provenance *executorkeep.TurnProvenance
}

// HarnessLeftOut is what one take of a set left out, the turn whose capture it
// was, and when the log applied it.
type HarnessLeftOut struct {
	Turn string
	At   time.Time
	executorkeep.LeftOuts
}

// HarnessSet is one harness's files of a seat, in path order.
//
// LeftOuts is what its takes left out, the newest first, one for each job and
// at most [executorkeep.HarnessLeftOutTakes]: read by [Reader.HarnessSets]
// alone, for a person. An empty one leads them where the newest take left
// nothing out. NIL IS NOT READ, never "none", which is empty: a launch
// restores a set without them, and a data node of a build that kept only the
// newest answers no such field.
type HarnessSet struct {
	Handle   string
	Harness  string
	Files    []HarnessFile
	LeftOuts []HarnessLeftOut

	// Unmerged is each text a take left out that is kept beside the set, in path
	// order without its content, read by [Reader.HarnessSets] alone. Nil is not
	// read, as LeftOuts is.
	Unmerged []HarnessUnmerged

	// Version is the set the files are of, whichever node answered: how many
	// files it holds and the last position one was written at. A write puts that
	// past every earlier one and a delete leaves one file fewer, so two sets of
	// one version hold the same files. Read by [Reader.HarnessSet] alone.
	Version string
}

// Bytes is what the set keeps of text, as its bound counts it
// ([executorkeep.HarnessSetMaxBytes]); its stores are [HarnessSet.StoreBytes].
func (s HarnessSet) Bytes() int64 {
	var n int64
	for _, f := range s.Files {
		if !f.Binary {
			n += f.KeptBytes
		}
	}
	return n
}

// StoreBytes is what the set's stores hold together, as their bound counts
// them ([executorkeep.HarnessStoresMaxBytes]).
func (s HarnessSet) StoreBytes() int64 {
	var n int64
	for _, f := range s.Files {
		if f.Binary {
			n += f.Size
		}
	}
	return n
}

// SkillRecords is each file of the set that keeps skills' records by name
// ([executorkeep.SkillRecords], by formats) and whose harness loads the skill
// at dir: the files a delete of dir takes its record out of, unless another
// skill the set holds carries its name.
func (s HarnessSet) SkillRecords(formats executorkeep.Formats, dir string) []HarnessFile {
	holds := func(path string) bool {
		return slices.ContainsFunc(s.Files, func(f HarnessFile) bool {
			return f.Kind == executorkeep.FileSkill && f.Path == path
		})
	}
	isSkill := func(d string) bool { return holds(d + "/" + executorkeep.SkillFile) }
	var out []HarnessFile
	for _, f := range s.Files {
		records, ok := formats[f.Format].(executorkeep.SkillRecords)
		in, _ := executorkeep.SkillDir(f.Path, holds)
		if ok && in != dir && records.Loads(f.Path, dir, isSkill) {
			out = append(out, f)
		}
	}
	return out
}

// HarnessRead is one harness's set as [Reader.HarnessSet] answers it, where it
// was read, and whether an undecodable record may hold more of it.
type HarnessRead struct {
	Set      HarnessSet
	Position statelog.Position
	Complete bool
}

// HarnessSet reads one harness's files of a seat, contents included, in one
// transaction at the level fresh asks for: what a launch restores. A seat
// holding none answers an empty set. Its rows at their caps fit one read
// answer ([executorkeep.HarnessSetMaxBytes]).
func (r *Reader) HarnessSet(ctx context.Context, handle, harness string,
	fresh statelog.Freshness) (HarnessRead, error) {

	if err := checkHarness(handle, harness); err != nil {
		return HarnessRead{}, err
	}
	var out HarnessSet
	answer, err := r.log.Read(ctx, fresh.Query(SeatScope(handle), true), func(tx *sql.Tx) error {
		var readErr error
		if out, readErr = readHarnessSet(ctx, tx, handle, harness, harnessSetStatement); readErr != nil {
			return readErr
		}
		out.Version, readErr = readHarnessSetVersion(ctx, tx, handle, harness)
		return readErr
	})
	if err != nil {
		return HarnessRead{}, fmt.Errorf("executordomain: read %s's %s files: %w", handle, harness, err)
	}
	return HarnessRead{Set: out, Position: answer.Position, Complete: answer.Complete}, nil
}

// readHarnessSetVersion is a set's version in tx ([HarnessSet.Version]).
func readHarnessSetVersion(ctx context.Context, tx *sql.Tx, handle, harness string) (string, error) {
	var files, last int64
	if err := tx.QueryRowContext(ctx, harnessSetVersionStatement, handle, harness).Scan(&files, &last); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d.%d", files, last), nil
}

// HarnessInstants is the instant each part of a set was last changed as of, what a
// capture that waited is judged by ([HarnessOverlay]): before it was written, where a
// late capture wrote it. Files is each file's, by its path, Turns each turn's its
// entries name, Lost that of each file the set lost and still keeps one for, Deletes
// the packed position a person last deleted each file at, and SeatRemovedAt when the
// seat was last removed, zero for never.
//
// A READ OF ITS OWN, never a part of the set's, whose answer at its caps leaves it
// no room; so it names the set it is of ([HarnessSet.Version]).
type HarnessInstants struct {
	Version            string
	Files, Turns, Lost map[string]time.Time
	Deletes            map[string]int64
	SeatRemovedAt      time.Time
	Complete           bool
}

// HarnessInstants reads one harness's instants of a seat in one transaction at the
// level fresh asks for.
func (r *Reader) HarnessInstants(ctx context.Context, handle, harness string, fresh statelog.Freshness) (
	HarnessInstants, error) {

	if err := checkHarness(handle, harness); err != nil {
		return HarnessInstants{}, err
	}
	var out HarnessInstants
	answer, err := r.log.Read(ctx, fresh.Query(SeatScope(handle), true), func(tx *sql.Tx) (readErr error) {
		out, readErr = readInstants(ctx, tx, handle, harness)
		return readErr
	})
	if err != nil {
		return HarnessInstants{}, fmt.Errorf("executordomain: read when %s's %s files were changed: %w", handle,
			harness, err)
	}
	out.Complete = answer.Complete
	return out, nil
}

// readInstants is a set's [HarnessInstants] in tx.
func readInstants(ctx context.Context, tx *sql.Tx, handle, harness string) (HarnessInstants, error) {
	basis, err := readHarnessBasis(ctx, tx, handle, harness, "", "")
	if err != nil {
		return HarnessInstants{}, err
	}
	out := HarnessInstants{Files: map[string]time.Time{}, Turns: decodedInstants(basis.turns),
		Lost: decodedInstants(basis.lost), Deletes: map[string]int64{}}
	for path, at := range basis.deletes {
		if at.file != 0 {
			out.Deletes[path] = at.file
		}
	}
	if out.SeatRemovedAt, err = readRemovedAt(ctx, tx, handle); err != nil {
		return HarnessInstants{}, err
	}
	for _, v := range basis.versions {
		out.Files[v.path] = store.DecodeTime(v.asOf)
	}
	out.Version, err = readHarnessSetVersion(ctx, tx, handle, harness)
	return out, err
}

// HarnessPage is a page of a seat's harness sets, without their contents, and
// Next where more follow.
type HarnessPage struct {
	Sets []HarnessSet
	Next string
}

// HarnessSets reads a seat's harness sets after the harness `after` (empty for
// the first), a harness that names files left out and keeps none among them,
// each with what its takes left out and without its files' contents, as many
// whole sets as one answer
// holds ([statelog.RowsOf]), at the level fresh asks for: what a person's view
// of a seat's harness memory lists. An answer that may be missing a set is
// [ErrIncomplete].
func (r *Reader) HarnessSets(ctx context.Context, handle, after string,
	fresh statelog.Freshness) (HarnessPage, error) {

	if err := checkSeat(handle, ""); err != nil {
		return HarnessPage{}, err
	}
	var out HarnessPage
	answer, err := r.log.Read(ctx, fresh.Query(SeatScope(handle), true), func(tx *sql.Tx) error {
		out = HarnessPage{}
		held := statelog.RowsOf(ctx)
		for at := after; ; {
			harness, err := nextHarness(ctx, tx, handle, at)
			if err != nil || harness == "" {
				return err
			}
			set, err := readHarnessSet(ctx, tx, handle, harness, harnessBareSetStatement)
			if err != nil {
				return err
			}
			if set.LeftOuts, err = readLeftOuts(ctx, tx, handle, harness); err != nil {
				return err
			}
			if set.Unmerged, err = listHarnessUnmerged(ctx, tx, handle, harness); err != nil {
				return err
			}
			if !held.TakeEncoded(set) {
				out.Next = at
				return nil
			}
			out.Sets = append(out.Sets, set)
			at = harness
		}
	})
	switch {
	case err != nil:
		return HarnessPage{}, fmt.Errorf("executordomain: list %s's harness files: %w", handle, err)
	case !answer.Complete:
		return HarnessPage{}, fmt.Errorf("%w: list %s's harness files", ErrIncomplete, handle)
	}
	return out, nil
}

// nextHarness is the first of handle's harnesses after `after` that keeps a
// file, names one left out or keeps an unmerged text, "" past the last.
func nextHarness(ctx context.Context, tx *sql.Tx, handle, after string) (string, error) {
	next := ""
	for _, statement := range []string{harnessNextStatement, harnessNextLeftOutStatement, harnessNextUnmergedStatement} {
		var harness string
		err := tx.QueryRowContext(ctx, statement, handle, after).Scan(&harness)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return "", err
		case next == "" || harness < next:
			next = harness
		}
	}
	return next, nil
}

// HarnessFile reads one of a seat's harness files whole, at the level fresh
// asks for; a file the set does not hold is [ErrNotFound].
func (r *Reader) HarnessFile(ctx context.Context, handle, harness, path string,
	fresh statelog.Freshness) (HarnessFile, error) {

	if err := checkHarnessFile(handle, harness, path); err != nil {
		return HarnessFile{}, err
	}
	var (
		out   HarnessFile
		found bool
	)
	_, err := r.log.Read(ctx, fresh.Query(SeatScope(handle), false), func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, harnessFileStatement, handle, harness, path)
		f, err := scanHarnessFile(row, handle, harness)
		if errors.Is(err, sql.ErrNoRows) {
			found = false
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		files := []HarnessFile{f}
		if err = withHarnessEntries(ctx, tx, handle, harness, files, harnessFileEntriesStatement, path); err != nil {
			return err
		}
		out = files[0]
		return nil
	})
	switch {
	case err != nil:
		return HarnessFile{}, fmt.Errorf("executordomain: read %s's %s file %q: %w", handle, harness, path, err)
	case !found:
		return HarnessFile{}, fmt.Errorf("%w: %s's %s file %q", ErrNotFound, handle, harness, path)
	}
	return out, nil
}

// readHarnessSet is one harness's set of a seat in tx, its files read by
// statement, with their entries and provenance.
func readHarnessSet(ctx context.Context, tx *sql.Tx, handle, harness, statement string) (HarnessSet, error) {
	set := HarnessSet{Handle: handle, Harness: harness}
	rows, err := tx.QueryContext(ctx, statement, handle, harness)
	if err != nil {
		return HarnessSet{}, err
	}
	for rows.Next() {
		f, scanErr := scanHarnessFile(rows, handle, harness)
		if scanErr != nil {
			_ = rows.Close()
			return HarnessSet{}, scanErr
		}
		set.Files = append(set.Files, f)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return HarnessSet{}, err
	}
	if err = withHarnessEntries(ctx, tx, handle, harness, set.Files, harnessEntriesStatement); err != nil {
		return HarnessSet{}, err
	}
	return set, nil
}

// scanHarnessFile reads one file row in [harnessColumns]' order.
func scanHarnessFile(row rowScanner, handle, harness string) (HarnessFile, error) {
	f := HarnessFile{Handle: handle, Harness: harness}
	var (
		kind            string
		content, object sql.NullString
		objectHash      string
		objectSize, at  int64
		inline          bool
	)
	if err := row.Scan(&f.Path, &kind, &f.Format, &f.Digest, &f.Size, &f.Executable, &f.Unloaded, &f.Binary, &f.KeptBytes, &inline,
		&content, &object, &objectHash, &objectSize, &f.ContentKey, &f.WrittenBy, &at); err != nil {
		return HarnessFile{}, err
	}
	f.Kind, f.Inline, f.Content, f.WrittenAt = executorkeep.FileKind(kind), inline, content.String, store.DecodeTime(at)
	if object.Valid {
		o, err := parsedObject(object.String, objectHash, objectSize)
		if err != nil {
			return HarnessFile{}, fmt.Errorf("executordomain: %s's %s file %q names %w", handle, harness, f.Path, err)
		}
		f.Object = o
	}
	return f, nil
}

// withHarnessEntries fills files' entries, each with its turn's provenance,
// from statement over the set (and args past the seat and harness).
func withHarnessEntries(ctx context.Context, tx *sql.Tx, handle, harness string, files []HarnessFile,
	statement string, args ...any) error {

	turns, err := readHarnessTurns(ctx, tx, handle, harness)
	if err != nil {
		return err
	}
	at := make(map[string]int, len(files))
	for i, f := range files {
		at[f.Path] = i
	}
	rows, err := tx.QueryContext(ctx, statement, append([]any{handle, harness}, args...)...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var path string
		var e HarnessEntry
		if err = rows.Scan(&path, &e.Key, &e.Turn); err != nil {
			_ = rows.Close()
			return err
		}
		if p, ok := turns[e.Turn]; ok {
			e.Provenance = &p
		}
		if i, ok := at[path]; ok {
			files[i].Entries = append(files[i].Entries, e)
		}
	}
	return errors.Join(rows.Err(), rows.Close())
}

// readHarnessTurns is the provenance of every turn a set's entries name, by
// turn.
func readHarnessTurns(ctx context.Context, tx *sql.Tx, handle, harness string) (
	map[string]executorkeep.TurnProvenance, error) {

	rows, err := tx.QueryContext(ctx, harnessTurnsStatement, handle, harness)
	if err != nil {
		return nil, err
	}
	out := map[string]executorkeep.TurnProvenance{}
	for rows.Next() {
		p, scanErr := scanHarnessTurn(rows)
		if scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		out[p.Turn] = p
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

// scanHarnessTurn reads one turn row in [harnessTurnsStatement]'s order.
func scanHarnessTurn(row rowScanner) (executorkeep.TurnProvenance, error) {
	var (
		p            executorkeep.TurnProvenance
		authors      string
		outside, web bool
	)
	if err := row.Scan(&p.Turn, &authors, &p.MoreAuthors, &outside, &web); err != nil {
		return p, err
	}
	if err := json.Unmarshal([]byte(authors), &p.Authors); err != nil {
		return p, fmt.Errorf("executordomain: turn %s's authors: %w", p.Turn, err)
	}
	p.Outside, p.Web = outside, web
	return p, nil
}

// readLeftOuts is what each of a set's takes left out, the newest first, empty
// and never nil where none did.
func readLeftOuts(ctx context.Context, tx *sql.Tx, handle, harness string) ([]HarnessLeftOut, error) {
	rows, err := tx.QueryContext(ctx, harnessLeftOutsStatement, handle, harness)
	if err != nil {
		return nil, err
	}
	out := []HarnessLeftOut{}
	for rows.Next() {
		take, scanErr := scanLeftOut(rows, handle, harness)
		if scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		out = append(out, take)
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

// scanLeftOut reads one take's row in [harnessLeftOutsStatement]'s order.
func scanLeftOut(row rowScanner, handle, harness string) (HarnessLeftOut, error) {
	var (
		out   HarnessLeftOut
		files string
		at    int64
	)
	if err := row.Scan(&out.Turn, &files, &out.More, &at); err != nil {
		return HarnessLeftOut{}, err
	}
	if err := json.Unmarshal([]byte(files), &out.Files); err != nil {
		return HarnessLeftOut{}, fmt.Errorf("executordomain: %s's %s left-out files: %w", handle, harness, err)
	}
	out.At = store.DecodeTime(at)
	return out, nil
}
