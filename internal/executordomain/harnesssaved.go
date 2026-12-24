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
	"reflect"
	"slices"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT A RUNNING JOB HAS SAVED. A job saves its notes while it works, each save a
// record of the files changed since the last. What its box holds of a file and
// what the set holds then differ: another run's entries are merged in the set
// alone, and a text another run overtook is in the box alone. So the record that
// saves a file says what the box held of it, and the job's next save, and its
// final take, are judged against that instead of what the launch restored: against
// the launch's, a job would meet its own earlier text as another run's.

// HarnessJob is the job a turn's capture is of, for one that saves while it runs.
type HarnessJob struct {
	// Launch is the job's launch, which its saved copies are kept under.
	Launch string

	// Running is a save of a job that goes on. Its final take is not, and its
	// record ends the job's copies.
	Running bool

	// Cut is a job whose run did not end by itself. What its box holds may be a
	// change half made, so a line its index lost says nothing of a note that stands.
	Cut bool

	// Waits is that a note's change is not in this capture, or that one a capture before
	// it held was kept nowhere: words an older draft had may be in the box alone.
	Waits bool

	// Handed is each stored text the job's agent was handed to merge, by path:
	// where it is still what is stored, the agent wrote its file having seen it,
	// so the file replaces it.
	Handed map[string]HandedText

	// Deleted is each person's delete the agent was told of and has written the file
	// again since, by path, as [HarnessStanding]'s Deleted named it. EVERY CAPTURE
	// SAYS IT, not the next alone: a later delete holds its change back again.
	Deleted map[string]int64

	// Past is each text kept beside the set that this capture's own holds now: one
	// the job left there itself and has written on since, or one an earlier run left
	// that its agent merged. It goes with the change that holds it, never before.
	Past []HarnessUnmergedText

	// Shown is each text an earlier run left that this job was shown and did not
	// merge, said by its final take alone: each counts one run more.
	Shown []HarnessUnmergedText
}

// launch is the launch t's saved copies are kept under, "" for a turn with none.
func (t HarnessTurn) launch() string {
	if t.Job == nil {
		return ""
	}
	return t.Job.Launch
}

// HandedText is one text a job's agent was handed to merge into a file: Digest is
// "" where it was told the file was removed.
type HandedText struct {
	Digest string

	// Merged is that the agent said the file holds what both texts say. Without
	// it the text the file replaces is kept beside the set ([HarnessUnmerged]).
	Merged bool
}

// HarnessStanding is a file a running job changed that stands as stored: what its
// agent merges.
type HarnessStanding struct {
	Path string `json:"path" untrusted:"name"`

	// Wrote is the digest of what the job wrote, kept beside the set where it had
	// room ([HarnessUnmerged]).
	Wrote string `json:"wrote"`

	// Stored is the digest of what is stored, "" for a file removed meanwhile, and
	// Content its text, left out where one record could not hold it or the answer
	// has no room for it.
	Stored  string `json:"stored,omitempty"`
	Content string `json:"content,omitempty" untrusted:"fence"`

	// Deleted is the position a person removed it at, 0 for none, so what the job
	// wrote is kept nowhere; Stored is then what another run has written there since.
	// Of an index, where a person last removed an entry the job's copy had.
	Deleted int64 `json:"deleted,omitempty"`

	// NoRoom is that the job's text was to replace what is stored, unmerged, and there
	// is no room to keep that beside the set.
	NoRoom bool `json:"no_room,omitempty"`

	// Lines is that Content is the lines of the stored index that name a note that
	// stands and the job's own lacks ([executorkeep.LinedIndex]), "" for none lacking.
	Lines bool `json:"lines,omitempty"`
}

// HarnessSaved is what a record says of its job's saved copies.
type HarnessSaved struct {
	Launch string             `json:"launch"`
	Files  []HarnessSavedFile `json:"files,omitempty"`

	// Ended is the job's final take: every copy of the launch goes, and none is
	// written.
	Ended bool `json:"ended,omitempty"`

	// Shown is each text the job was shown and did not merge, with how many runs
	// that makes ([HarnessUnmerged]'s Shown): an ended job's alone.
	Shown []HarnessShown `json:"shown,omitempty"`
}

// HarnessShown is one text kept beside a set and how many runs were shown it.
type HarnessShown struct {
	HarnessUnmergedText
	Runs int `json:"runs"`
}

// HarnessSavedFile is one file as the job's box held it when it was saved: Base,
// nil for one the box no longer held, and Stored the digest of the set's file once
// the record landed, "" for none.
//
// Refused is the digest of the job's text another's stands in the place of, Base and
// Stored then being what they were before: a text kept beside the set, or refused for
// a person's delete, once. Gone from there since, it is not left there again, but where
// Unkept says it is kept nowhere for want of room alone.
type HarnessSavedFile struct {
	Path   string                 `json:"path"`
	Base   *executorkeep.FileBase `json:"base,omitempty"`
	Stored string                 `json:"stored,omitempty"`

	Refused string `json:"refused,omitempty"`
	Unkept  bool   `json:"unkept,omitempty"`

	// Given is that the job's launch gave it a text of the file ([givenAtLaunch]).
	Given bool `json:"given,omitempty"`
}

// savedRow is a saved copy's row, the position that wrote it, and since the one the job
// had a text of the file by: 0 where its launch gave it one.
type savedRow struct {
	HarnessSavedFile
	version, since int64
}

// How the saved copies are read; the applier writes them (apply_harnesssaved.go).
const (
	harnessSavedKey = "sqlite_autoindex_executor_harness_saved_1"

	harnessSavedStatement = `SELECT path, base, stored, refused, unkept, since, version FROM executor_harness_saved INDEXED BY ` +
		harnessSavedKey + ` WHERE agent_handle = ? AND harness = ? AND launch = ? ORDER BY path`
)

// readHarnessSaved is a job's saved copies in tx, by path: none for a launch of "".
func readHarnessSaved(ctx context.Context, tx *sql.Tx, handle, harness, launch string) (map[string]savedRow, error) {
	out := map[string]savedRow{}
	if launch == "" {
		return out, nil
	}
	rows, err := tx.QueryContext(ctx, harnessSavedStatement, handle, harness, launch)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r savedRow
		var base string
		err = rows.Scan(&r.Path, &base, &r.Stored, &r.Refused, &r.Unkept, &r.since, &r.version)
		r.Given = r.since == 0
		if err == nil && base != "" {
			err = json.Unmarshal([]byte(base), &r.Base)
		}
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		out[r.Path] = r
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

// HarnessSavedCopies is what a job saved last of each of a seat's harness files, by
// path. Complete is false where a record this node cannot read may have saved more.
type HarnessSavedCopies struct {
	Files    map[string]HarnessSavedFile
	Complete bool
}

// HarnessSaved reads the copies the job of launch saved of a seat's harness files,
// at the level fresh asks for: what its final take compares its box with
// ([HarnessJob]).
func (r *Reader) HarnessSaved(ctx context.Context, handle, harness, launch string,
	fresh statelog.Freshness) (HarnessSavedCopies, error) {

	if err := checkHarness(handle, harness); err != nil {
		return HarnessSavedCopies{}, err
	}
	var out HarnessSavedCopies
	answer, err := r.log.Read(ctx, fresh.Query(SeatScope(handle), true), func(tx *sql.Tx) error {
		rows, err := readHarnessSaved(ctx, tx, handle, harness, launch)
		out.Files = make(map[string]HarnessSavedFile, len(rows))
		for path, row := range rows {
			out.Files[path] = row.HarnessSavedFile
		}
		return err
	})
	if err != nil {
		return HarnessSavedCopies{}, fmt.Errorf("executordomain: read what launch %s saved of %s's %s files: %w", launch,
			handle, harness, err)
	}
	out.Complete = answer.Complete
	return out, nil
}

// asSaved is t judged against what its job saved last: each change's base the
// saved copy's, or the text its agent was handed where that is what is stored, and
// no change of a file that is as it was saved.
func (p *harnessPlanner) asSaved(t HarnessTurn) (HarnessTurn, error) {
	p.replaced, p.mergedOver, p.linesKept = nil, nil, map[string][]executorkeep.EntryDigest{}
	if t.Job == nil {
		return t, nil
	}
	files := make([]executorkeep.FileChange, 0, len(t.Files))
	for _, f := range t.Files {
		was := p.stored(f.Path)
		row, saved := p.snap.saved[f.Path]
		if saved {
			f.Base = row.Base
		}
		if p.deletes[f.Path] != 0 {
			if !saved || !asSavedLast(f, row.Base) {
				files = append(files, f)
			}
			continue
		}
		handed, told := t.Job.Handed[f.Path]
		if told && was == nil && handed.Digest == "" {
			// TOLD IT WAS REMOVED, and written again since: a file of its own.
			f.Base = nil
			files = append(files, f)
			continue
		}
		told = told && was != nil && !was.Binary && was.Digest == handed.Digest
		again, err := p.linesAgain(t, f)
		if err != nil {
			return HarnessTurn{}, err
		}
		if !told && len(again) == 0 && (saved || f.Base != nil) && asSavedLast(f, f.Base) {
			if row.Refused != "" && was == nil {
				files = append(files, f) // the job holds its refused text no more, which its row is to say
			}
			continue
		}
		// A COPY THAT DOES NOT SPLIT MERGES WHOLE, by its digest, the one saved or the
		// one now: where nobody wrote the set's since the save, that one is the base,
		// though the box's reads otherwise.
		whole := false
		if !told && saved && was != nil && !was.Binary && row.Base != nil && was.Digest == row.Stored {
			now, err := p.captured(t, f)
			if err != nil {
				return HarnessTurn{}, err
			}
			whole = row.Base.Unsplit || now != nil && executorkeep.BaseOf(p.format(f.Format), *now).Unsplit
		}
		if told || whole {
			text, err := p.content(was)
			if err != nil {
				return HarnessTurn{}, err
			}
			base := executorkeep.BaseOf(p.format(f.Format), *text)
			base.Executable = was.Executable
			f.Base = &base
			if told && f.Digest != was.Digest {
				u := HarnessUnmerged{Path: f.Path, Kind: was.Kind, Digest: was.Digest, Size: was.Size, Content: *text,
					Turn: cmp.Or(whoseText(was), t.Provenance.Turn)}
				if _, index := p.format(f.Format).(executorkeep.Index); !handed.Merged {
					p.replaced = append(p.replaced, u)
				} else if !index { // whose lines are its notes', and say nothing of their own
					p.mergedOver = append(p.mergedOver, u)
				}
			}
		}
		if len(again) > 0 && f.Base != nil {
			base := *f.Base
			base.Entries = slices.DeleteFunc(slices.Clone(base.Entries), func(e executorkeep.EntryDigest) bool { return again[e.Key] })
			f.Base = &base
		}
		f.Base = p.withoutLostLines(t, f)
		files = append(files, f)
	}
	t.Files = files
	return t, nil
}

// whoseText is the turn f's text is of: of several, one that read somebody outside
// or the web, so what it read is never lost with the file. "" for a person's.
func whoseText(f *HarnessFile) string {
	turn := ""
	for _, e := range f.Entries {
		if e.Turn != "" && (turn == "" || e.Provenance != nil && (e.Provenance.Outside || e.Provenance.Web)) {
			turn = e.Turn
		}
	}
	return turn
}

// withoutLostLines is the base of f less each line f lost of a note that stands, so
// the merge leaves the line as stored: a cut job's ([HarnessJob.Cut]), a running one's,
// which may be about to write the line again, and any job's of a note that is another's:
// it has none stored of it, or never had it. linesKept is each of them.
func (p *harnessPlanner) withoutLostLines(t HarnessTurn, f executorkeep.FileChange) *executorkeep.FileBase {
	index, ok := p.format(f.Format).(executorkeep.Index)
	if !ok || f.Base == nil {
		return f.Base
	}
	var now executorkeep.FileBase
	if f.Captured != nil {
		now = executorkeep.BaseOf(index, *f.Captured)
	}
	has := func(b executorkeep.FileBase, key string) bool {
		return slices.ContainsFunc(b.Entries, func(e executorkeep.EntryDigest) bool { return e.Key == key })
	}
	base := *f.Base
	base.Entries = slices.DeleteFunc(slices.Clone(base.Entries), func(was executorkeep.EntryDigest) bool {
		note, names := index.Refers(f.Path, executorkeep.Entry{Key: was.Key})
		if !names || has(now, was.Key) || p.stored(note) == nil {
			return false
		}
		row, saved := p.snap.saved[note]
		others := saved && row.Base == nil
		if !saved {
			// WRITTEN SINCE THE LAUNCH READ THE SET, and the capture says of no copy it gave.
			others = p.version(note) > t.SetAt && !slices.ContainsFunc(t.Files, func(o executorkeep.FileChange) bool {
				return o.Path == note && o.Base != nil
			})
		}
		removed := !others && slices.ContainsFunc(t.Files, func(o executorkeep.FileChange) bool {
			return o.Path == note && o.Removed() && (saved || o.Base != nil)
		})
		kept := !removed && (others || t.Job.Cut || t.Job.Running)
		if kept {
			p.linesKept[f.Path] = append(p.linesKept[f.Path], was)
		}
		return kept
	})
	return &base
}

// version is the position the stored file at path was written at, 0 for none.
func (p *harnessPlanner) version(path string) int64 {
	for _, v := range p.snap.basis.versions {
		if v.path == path {
			return v.version
		}
	}
	return 0
}

// linesAgain is each line of f, an index, that its job's copy had before and the set
// has not, though the note it names is there by this job's hand: one the turn writes,
// or that the job saved after its index and after a person last took an entry out of it.
// The note went with its line, and is back, or another run's had none. Where a note
// stands that the turn writes over, a person who took an entry out since the job knew of
// one is minded: nobody deleted the note.
func (p *harnessPlanner) linesAgain(t HarnessTurn, f executorkeep.FileChange) (map[string]bool, error) {
	index, ok := p.format(f.Format).(executorkeep.Index)
	if !ok || f.Base == nil || f.Removed() {
		return nil, nil
	}
	deleted := p.snap.basis.deletes[f.Path]
	after := max(p.snap.saved[f.Path].version, deleted.file, deleted.entry)
	back := func(note string) bool {
		stands := p.stored(note) != nil
		if writes := !p.lostHere(note) && p.deletes[note] == 0 && slices.ContainsFunc(t.Files,
			func(o executorkeep.FileChange) bool { return o.Path == note && !o.Removed() }); !stands ||
			writes && max(deleted.file, deleted.entry) <= p.known[f.Path] {
			return writes
		}
		at := p.snap.saved[note].version
		return at > after && p.version(note) == at
	}
	out := map[string]bool{}
	for _, e := range f.Base.Entries {
		if note, names := index.Refers(f.Path, executorkeep.Entry{Key: e.Key}); names && back(note) {
			out[e.Key] = true
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	if was := p.stored(f.Path); was != nil {
		stored, err := p.content(was)
		if err != nil {
			return nil, err
		}
		for _, e := range executorkeep.BaseOf(index, *stored).Entries {
			delete(out, e.Key)
		}
	}
	return out, nil
}

// asSavedLast reports whether f leaves its file as base, the copy its job saved
// last, has it.
func asSavedLast(f executorkeep.FileChange, base *executorkeep.FileBase) bool {
	if base == nil || f.Removed() {
		return base == nil && f.Removed()
	}
	return f.Digest == base.Digest && f.Executable == base.Executable
}

// savedNow is what the record says of the job's copies: each file of t the plan
// kept, as the box holds it. One it left out keeps the copy before, so the job's
// next save offers it again, and says which text of it was refused; where that has no
// room and an older one of the job's is still kept, the older one.
func (p *harnessPlanner) savedNow(t HarnessTurn) (*HarnessSaved, error) {
	if t.Job == nil {
		return nil, nil
	}
	if !t.Job.Running {
		out := &HarnessSaved{Launch: t.Job.Launch, Ended: true}
		for _, u := range p.snap.unmerged {
			if slices.Contains(t.Job.Shown, u.key()) && !slices.Contains(p.unmergedGone, u.key()) {
				out.Shown = append(out.Shown, HarnessShown{HarnessUnmergedText: u.key(), Runs: u.Shown + 1})
			}
		}
		return out, nil
	}
	out := &HarnessSaved{Launch: t.Job.Launch}
	for _, path := range slices.Sorted(maps.Keys(p.changes)) {
		f := p.changes[path]
		row, saved := p.snap.saved[path]
		given := row.Given || !saved && givenAtLaunch(t, f)
		if p.deletes[path] != 0 || f.Removed() && p.digestAfter(path) != "" {
			// Its text was kept nowhere, which a row would deny, and a removal held is still
			// the job's to make.
			continue
		}
		if p.lostHere(path) {
			base := f.Base
			if saved {
				base = row.Base
			}
			unkept := slices.ContainsFunc(p.unkept, func(u HarnessUnmerged) bool { return u.Path == path })
			_, draft := p.drafts[path]
			if p.isOvertaken(path) && !f.Removed() && (row.Refused != f.Digest || row.Unkept != unkept) &&
				(!unkept || !draft) {
				out.Files = append(out.Files, HarnessSavedFile{Path: path, Base: base, Stored: row.Stored,
					Refused: f.Digest, Unkept: unkept, Given: given})
			}
			continue
		}
		file := HarnessSavedFile{Path: path, Stored: p.digestAfter(path), Given: given}
		if !f.Removed() {
			text, err := p.captured(t, f)
			if err != nil {
				return nil, err
			}
			if text == nil {
				continue // a database: its harness's own, never saved while it writes
			}
			base := executorkeep.BaseOf(p.format(f.Format), *text)
			base.Executable = f.Executable
			if kept := p.linesKept[path]; len(kept) != 0 && !base.Unsplit && file.Stored != "" {
				// A LINE THE SAVE KEPT IS STILL THE JOB'S TO LOSE: said to be in its copy,
				// whose digest is then of no text, or its final take would find the file as
				// saved and the line would outlive a run that ended by itself. Nor is it the
				// set's: the job may write that very text yet.
				base.Entries, base.Digest = append(base.Entries, kept...),
					executorkeep.FileDigest("lines kept beside "+base.Digest)
			}
			file.Base = &base
		}
		if saved && reflect.DeepEqual(row.HarnessSavedFile, file) && p.digestNow(path) == file.Stored {
			continue // a copy put back over another's is as new as the record that does
		}
		out.Files = append(out.Files, file)
	}
	return out, nil
}

// savedWith is what the record that carries of the turn's new texts says of the job's
// copies: a text it has no room for is kept nowhere ([harnessPlanner.savedNow]).
func (p *harnessPlanner) savedWith(carries []HarnessUnmerged) *HarnessSaved {
	if p.saved == nil || len(carries) == len(p.unmerged) {
		return p.saved
	}
	out := *p.saved
	out.Files = nil
	for _, f := range p.saved.Files {
		of := func(u HarnessUnmerged) bool { return u.Path == f.Path && u.Digest == f.Refused }
		if slices.ContainsFunc(p.unmerged, of) && !slices.ContainsFunc(carries, of) {
			f.Unkept = true
			if _, draft := p.drafts[f.Path]; draft || reflect.DeepEqual(p.snap.saved[f.Path].HarnessSavedFile, f) {
				continue
			}
		}
		out.Files = append(out.Files, f)
	}
	return &out
}

// standingFor is each file of t that stands as stored in the place of what the job
// wrote, in path order, the texts an answer has no room for left out.
func (p *harnessPlanner) standingFor(t HarnessTurn) ([]HarnessStanding, error) {
	if t.Job == nil || !t.Job.Running {
		return nil, nil
	}
	var out []HarnessStanding
	room := statelog.AnswerBytes
	for _, path := range slices.Sorted(maps.Keys(p.changes)) {
		f := p.changes[path]
		if f.Binary || !p.isOvertaken(path) || p.digestAfter(path) == f.Digest {
			continue
		}
		s := HarnessStanding{Path: path, Wrote: f.Digest, Deleted: p.deletedByPerson(path), NoRoom: p.losses.full[path]}
		if _, index := p.format(f.Format).(executorkeep.Index); index && s.Deleted == 0 {
			if at := p.snap.basis.deletes[path].entry; at > max(p.known[path], p.snap.saved[path].version) {
				s.Deleted = at
			}
		}
		if was := p.stored(path); was != nil && !was.Binary {
			text, err := p.content(was)
			if err != nil {
				return nil, err
			}
			s.Stored = was.Digest
			if n := encodedLen(*text); n <= HarnessInlineMaxBytes && n <= room {
				s.Content, room = *text, room-n
				if index, ok := p.format(f.Format).(executorkeep.LinedIndex); ok && !f.Removed() {
					mine, err := p.captured(t, f)
					if err != nil {
						return nil, err
					}
					s.Lines, s.Content = true, index.LackedLines(*mine, *text, func(file string) bool {
						note, names := index.Refers(path, executorkeep.Entry{Key: file})
						return names && p.digestAfter(note) != ""
					})
				}
			}
		}
		out = append(out, s)
	}
	return out, nil
}

// savesNothing reports whether p is a running job's save that keeps no text.
func (p HarnessFiles) savesNothing() bool {
	return p.Saved != nil && !p.Saved.Ended && len(p.Saved.Files)+len(p.Unmerged) == 0
}

// savedWellFormed refuses saved copies no writer records.
func (p HarnessFiles) savedWellFormed(op OpKind) error {
	s := p.Saved
	if s == nil {
		return nil
	}
	if op != OpHarnessApply || s.Launch == "" || len(s.Launch) > executorkeep.TurnIDMaxBytes ||
		s.Ended && len(s.Files) > 0 || !s.Ended && len(s.Shown) > 0 || len(s.Files) > executorkeep.HarnessSetMaxFiles ||
		len(s.Shown) > executorkeep.HarnessUnmergedMax {
		return invalid("the record saves %d files of launch %q (ended: %t): only an apply does, of a named launch, "+
			"at most %d, and none once it ended", len(s.Files), s.Launch, s.Ended, executorkeep.HarnessSetMaxFiles)
	}
	for _, u := range s.Shown {
		if !executorkeep.ValidHarnessPath(u.Path) || u.Runs < 1 {
			return invalid("the text of %q is at no path, or was shown to %d runs", u.Path, u.Runs)
		}
	}
	named := map[string]bool{}
	for _, f := range s.Files {
		for _, digest := range []string{f.Stored, f.Refused} {
			if raw, err := hex.DecodeString(digest); err != nil || len(raw) != 0 && len(raw) != 32 {
				return invalid("the saved copy of %q names the digest %q, which is none", f.Path, digest)
			}
		}
		if !executorkeep.ValidHarnessPath(f.Path) || named[f.Path] || f.Base != nil && !f.Base.Within() {
			return invalid("the saved copy of %q is at no path, named twice, or past its bounds", f.Path)
		}
		named[f.Path] = true
	}
	return nil
}
