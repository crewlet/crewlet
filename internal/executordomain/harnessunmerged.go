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
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
)

// THE TEXTS OF A SET NO RUN HAS MERGED YET. A file kept whole holds one run's
// change alone: where another run or a person changed it first, theirs stands
// and the later run's text is kept here, beside the set and never in it, so no
// launch restores it and it takes none of the set's room. A row is one text of one
// path, by its digest, so a text lost twice is one row. Its bounds are the
// writer's ([harnessPlanner.keepUnmerged]), as the set's are.

// HarnessUnmerged is one text a set's take could not keep, as its record and its
// row carry it: what a turn left at Path while what is stored there stood
// ([executorkeep.LeftChangedMeanwhile]).
type HarnessUnmerged struct {
	Path   string                `json:"path" untrusted:"name"`
	Kind   executorkeep.FileKind `json:"kind"`
	Digest string                `json:"digest"`
	Size   int64                 `json:"size"`

	// Content is the text, ALWAYS INLINE: one past what a record holds is not
	// kept, and the take's left-out files alone name it. Empty in a listing.
	Content string `json:"content,omitempty" untrusted:"fence"`

	// Turn is the turn whose text it is, the record's own or one the set keeps the
	// provenance of. Provenance is what that turn had read and KeptAt the log's
	// instant of the text: a row's alone.
	Turn       string                       `json:"turn,omitempty"`
	Provenance *executorkeep.TurnProvenance `json:"provenance,omitempty"`
	KeptAt     time.Time                    `json:"kept_at,omitzero"`

	// Shown is how many runs were shown the text and ended without merging it, a
	// row's alone: [executorkeep.HarnessUnmergedRuns] of them and no launch shows it.
	Shown int `json:"shown,omitempty"`
}

// unmergedRow is a text's row and the position of the last record that lost it, by
// which the oldest goes first and which no reader is answered.
type unmergedRow struct {
	HarnessUnmerged
	version int64
}

// HarnessUnmergedText names one such text: its path and its digest.
type HarnessUnmergedText struct {
	Path   string `json:"path"`
	Digest string `json:"digest"`
}

func (u HarnessUnmerged) key() HarnessUnmergedText {
	return HarnessUnmergedText{Path: u.Path, Digest: u.Digest}
}

// left is u as it is named left out for why.
func (u HarnessUnmerged) left(why executorkeep.LeftOutReason) executorkeep.LeftOut {
	return executorkeep.FileChange{Path: u.Path, Kind: u.Kind}.Left(why, u.Size)
}

// The statements the unmerged texts are read and written by.
const (
	harnessUnmergedKey = "sqlite_autoindex_executor_harness_unmerged_1"

	// harnessUnmergedStatement is a set's, in path order, contents left out:
	// what a listing shows and a plan is a function of.
	harnessUnmergedStatement = `SELECT path, digest, kind, size, '', turn_id, kept_at, shown, version
		FROM executor_harness_unmerged INDEXED BY ` + harnessUnmergedKey + `
		WHERE agent_handle = ? AND harness = ? ORDER BY path, digest`
	harnessUnmergedTextStatement = `SELECT path, digest, kind, size, content, turn_id, kept_at, shown, version
		FROM executor_harness_unmerged INDEXED BY ` + harnessUnmergedKey + `
		WHERE agent_handle = ? AND harness = ? AND path = ? AND digest = ?`

	// harnessOpenStatement is each a launch still shows, contents included.
	harnessOpenStatement = `SELECT path, digest, kind, size, content, turn_id, kept_at, shown, version
		FROM executor_harness_unmerged INDEXED BY ` + harnessUnmergedKey + `
		WHERE agent_handle = ? AND harness = ? AND shown < ? ORDER BY path, digest`

	// harnessNextUnmergedStatement is [harnessNextStatement] over them: a set
	// whose files a person deleted may keep a text alone.
	harnessNextUnmergedStatement = `SELECT harness FROM executor_harness_unmerged INDEXED BY ` + harnessUnmergedKey + `
		WHERE agent_handle = ? AND harness > ? ORDER BY harness LIMIT 1`

	// harnessUnmergedTurnStatement is whether a text of a set is a turn's.
	harnessUnmergedTurnStatement = `SELECT 1 FROM executor_harness_unmerged INDEXED BY ` + harnessUnmergedKey + `
		WHERE agent_handle = ? AND harness = ? AND turn_id = ? LIMIT 1`
)

// scanHarnessUnmerged reads one row in [harnessUnmergedStatement]'s order.
func scanHarnessUnmerged(row rowScanner) (unmergedRow, error) {
	var u unmergedRow
	var kind string
	var at int64
	if err := row.Scan(&u.Path, &u.Digest, &kind, &u.Size, &u.Content, &u.Turn, &at, &u.Shown,
		&u.version); err != nil {
		return unmergedRow{}, err
	}
	u.Kind, u.KeptAt = executorkeep.FileKind(kind), store.DecodeTime(at)
	return u, nil
}

// readHarnessUnmerged is a set's unmerged texts in tx, their contents left out,
// empty and never nil for none.
func readHarnessUnmerged(ctx context.Context, tx *sql.Tx, handle, harness string) ([]unmergedRow, error) {
	return queryHarnessUnmerged(ctx, tx, harnessUnmergedStatement, handle, harness)
}

func queryHarnessUnmerged(ctx context.Context, tx *sql.Tx, statement string, args ...any) ([]unmergedRow, error) {
	rows, err := tx.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	out := []unmergedRow{}
	for rows.Next() {
		u, scanErr := scanHarnessUnmerged(rows)
		if scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		out = append(out, u)
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

// listHarnessUnmerged is [readHarnessUnmerged] with what each text's turn had read.
func listHarnessUnmerged(ctx context.Context, tx *sql.Tx, handle, harness string) ([]HarnessUnmerged, error) {
	rows, err := readHarnessUnmerged(ctx, tx, handle, harness)
	if err != nil {
		return nil, err
	}
	out := make([]HarnessUnmerged, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	turns, err := readHarnessTurns(ctx, tx, handle, harness)
	if err != nil {
		return nil, err
	}
	for _, u := range rows {
		if p, ok := turns[u.Turn]; ok {
			u.Provenance = &p
		}
		out = append(out, u.HarnessUnmerged)
	}
	return out, nil
}

// HarnessUnmerged reads one unmerged text of a seat's harness file whole, by its
// digest, at the level fresh asks for; one the set does not keep is [ErrNotFound].
func (r *Reader) HarnessUnmerged(ctx context.Context, handle, harness, path, digest string,
	fresh statelog.Freshness) (HarnessUnmerged, error) {

	if err := checkHarnessFile(handle, harness, path); err != nil {
		return HarnessUnmerged{}, err
	}
	var out HarnessUnmerged
	var found bool
	_, err := r.log.Read(ctx, fresh.Query(SeatScope(handle), false), func(tx *sql.Tx) error {
		found = false
		row, err := scanHarnessUnmerged(tx.QueryRowContext(ctx, harnessUnmergedTextStatement, handle, harness, path,
			digest))
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return nil
		case err != nil:
			return err
		}
		out, found = row.HarnessUnmerged, true
		switch turn, turnErr := scanHarnessTurn(tx.QueryRowContext(ctx, harnessTurnStatement, handle, harness,
			out.Turn)); {
		case turnErr == nil:
			out.Provenance = &turn
		case !errors.Is(turnErr, sql.ErrNoRows):
			return turnErr
		}
		return nil
	})
	switch {
	case err != nil:
		return HarnessUnmerged{}, fmt.Errorf("executordomain: read %s's %s file %q as a run left it: %w", handle,
			harness, path, err)
	case !found:
		return HarnessUnmerged{}, fmt.Errorf("%w: %s's %s file %q, text %s", ErrNotFound, handle, harness, path, digest)
	}
	return out, nil
}

// HarnessOpenTexts is each text kept beside a set that a launch still shows its
// agent, contents included. Complete is false where a record this node cannot read
// may have left or merged one.
type HarnessOpenTexts struct {
	Texts    []HarnessUnmerged
	Complete bool
}

// HarnessOpen reads the texts kept beside a seat's set for harness that fewer than
// [executorkeep.HarnessUnmergedRuns] runs were shown, at the level fresh asks for:
// what its next launch hands its agent to merge. A READ OF ITS OWN, as
// [HarnessInstants] is: the set's answer at its caps has no room for them.
func (r *Reader) HarnessOpen(ctx context.Context, handle, harness string, fresh statelog.Freshness) (HarnessOpenTexts,
	error) {

	if err := checkHarness(handle, harness); err != nil {
		return HarnessOpenTexts{}, err
	}
	var out HarnessOpenTexts
	answer, err := r.log.Read(ctx, fresh.Query(SeatScope(handle), true), func(tx *sql.Tx) error {
		rows, err := queryHarnessUnmerged(ctx, tx, harnessOpenStatement, handle, harness,
			executorkeep.HarnessUnmergedRuns)
		out.Texts = make([]HarnessUnmerged, len(rows))
		for i, u := range rows {
			out.Texts[i] = u.HarnessUnmerged
		}
		return err
	})
	if err != nil {
		return HarnessOpenTexts{}, fmt.Errorf("executordomain: read the texts %s's %s runs left to merge: %w", handle,
			harness, err)
	}
	out.Complete = answer.Complete
	return out, nil
}

// keepUnmerged plans what the set keeps of t's texts that something changed
// meanwhile stands in the place of, once the rest of t is planned.
//
// NOT A FILE ITS HARNESS WRITES AGAIN or that goes with a store
// ([executorkeep.Together]), nor one of its state, whose text is no note; not an
// index a later line stands in, which names notes and says nothing of its own; and
// not a text the turn was given and left as it was. A text the set keeps already is
// as new as this turn, and one a person deleted, or its file, comes back by no run
// that still has it ([harnessPlanner.refused]). WHAT NO RECORD OR SET HAS ROOM FOR, in path order, is not
// kept ([executorkeep.LeftChangedUnkept]): a turn past a bound loses those texts
// and never its other changes.
func (p *harnessPlanner) keepUnmerged(t HarnessTurn) error {
	p.drafts = map[string]unmergedRow{}
	p.nowhere, p.waits = p.leavesNowhere(t) || p.goneSinceSaved(), t.Job != nil && t.Job.Waits
	held := map[HarnessUnmergedText]unmergedRow{}
	for _, u := range p.snap.unmerged {
		// SAID BY THE FILE ITSELF NOW: nothing of it is left to merge.
		if p.digestAfter(u.Path) == u.Digest {
			p.unmergedGone = append(p.unmergedGone, u.key())
			continue
		}
		if p.landed(t, u) {
			p.unmergedLanded = append(p.unmergedLanded, u)
			continue
		}
		held[u.key()] = u
	}
	var lost []HarnessUnmerged
	size := int64(0)
	for _, f := range p.changes {
		if !p.isOvertaken(f.Path) || f.Removed() || f.Binary || f.Base != nil && f.Base.Digest == f.Digest ||
			p.digestAfter(f.Path) == f.Digest ||
			slices.ContainsFunc(t.Together, func(at executorkeep.Together) bool { return at.Holds(f.Path) }) {
			continue
		}
		u := HarnessUnmerged{Path: f.Path, Kind: f.Kind, Digest: f.Digest, Size: f.Size, Turn: t.Provenance.Turn}
		// A JOB'S TEXT TAKES THE PLACE OF ITS OLDER ONE, or its drafts of one note would
		// take the room of every other run's. One another turn lost first is that one's.
		draft, ok := held[HarnessUnmergedText{Path: f.Path, Digest: p.snap.saved[f.Path].Refused}]
		if ok && draft.Digest != f.Digest && draft.Turn == u.Turn {
			p.drafts[f.Path] = draft
		}
		if _, ok = held[u.key()]; ok {
			p.unmergedAgain, size = append(p.unmergedAgain, u.key()), size+u.Size
			delete(held, u.key())
			continue
		}
		if p.refused(f) {
			p.nowhere = p.nowhere || p.deletedByPerson(f.Path) != 0
			continue
		}
		lost = append(lost, u)
	}
	slices.SortFunc(p.unmergedAgain, func(a, b HarnessUnmergedText) int { return strings.Compare(a.Path, b.Path) })
	slices.SortFunc(lost, func(a, b HarnessUnmerged) int { return strings.Compare(a.Path, b.Path) })
	p.unmergedStay = slices.SortedFunc(maps.Values(held), func(a, b unmergedRow) int {
		return cmp.Or(cmp.Compare(a.version, b.version), strings.Compare(a.Path, b.Path))
	})
	encoded := 0
	// BEFORE THE TURN'S OWN: that is still in its box, and these are in the set alone,
	// but for one the turn says its own holds.
	for _, u := range p.replaced {
		if _, ok := held[u.key()]; ok || p.lostHere(u.Path) ||
			slices.Contains(t.Job.Past, u.key()) || slices.Contains(p.unmergedGone, u.key()) {
			continue
		}
		n := encodedLen(u.Content)
		if encoded+n > HarnessInlineMaxBytes || size+u.Size > executorkeep.HarnessUnmergedMaxBytes ||
			len(p.unmergedAgain)+len(p.unmerged) == executorkeep.HarnessUnmergedMax {
			p.standsFull(u.Path)
			continue
		}
		encoded, size = encoded+n, size+u.Size
		p.unmerged = append(p.unmerged, u)
	}
	for _, u := range lost {
		if u.Size > HarnessInlineMaxBytes || size+u.Size > executorkeep.HarnessUnmergedMaxBytes ||
			len(p.unmergedAgain)+len(p.unmerged) == executorkeep.HarnessUnmergedMax {
			p.unkept = append(p.unkept, u)
			continue
		}
		text, err := p.captured(t, p.changes[u.Path])
		if err != nil {
			return err
		}
		switch {
		case text == nil || *text == "":
		case !utf8.ValidString(*text) || encoded+encodedLen(*text) > HarnessInlineMaxBytes:
			p.unkept = append(p.unkept, u)
		default:
			u.Content = *text
			encoded, size = encoded+encodedLen(*text), size+u.Size
			p.unmerged = append(p.unmerged, u)
		}
	}
	return nil
}

// isOvertaken reports whether another's text stands in the place of what the turn
// wrote at path.
func (p *harnessPlanner) isOvertaken(path string) bool {
	return p.lostText[path] || p.losses.files[path].Why == executorkeep.LeftChangedMeanwhile
}

// leavesNowhere reports whether a file the turn wrote is in neither the set nor beside
// it, but for the overtaken ones, whose texts [harnessPlanner.keepUnmerged] keeps.
func (p *harnessPlanner) leavesNowhere(t HarnessTurn) bool {
	left := func(f executorkeep.LeftOut) bool {
		return f.Holds() && f.Why != executorkeep.LeftChangedMeanwhile
	}
	return t.LeftOut.More > 0 || slices.ContainsFunc(t.LeftOut.Files, left) || len(p.noRoom) > 0 ||
		slices.ContainsFunc(slices.Collect(maps.Values(p.losses.files)), func(f executorkeep.LeftOut) bool {
			return left(f) && !p.changes[f.Path].Removed()
		})
}

// goneSinceSaved reports whether the set lost, since its job saved it, the text of a note
// the plan does not write: one a person deleted, whose job is told only once it writes the
// note again, or one refused that is beside the set no more. The box alone holds it.
func (p *harnessPlanner) goneSinceSaved() bool {
	for path, row := range p.snap.saved {
		if _, writes := p.changes[path]; writes || p.digestAfter(path) == row.Refused && row.Refused != "" {
			continue
		}
		beside := slices.ContainsFunc(p.snap.unmerged, func(u unmergedRow) bool {
			return u.key() == HarnessUnmergedText{Path: path, Digest: row.Refused}
		})
		if row.Refused != "" && !beside || row.Base != nil && p.snap.basis.deletes[path].file > row.version {
			return true
		}
	}
	return false
}

// lostHere reports whether the turn's change to path is not kept by this plan.
func (p *harnessPlanner) lostHere(path string) bool {
	_, lost := p.losses.files[path]
	return lost || p.lostText[path] || p.noRoom[path]
}

// refused reports whether f's text is not to be kept beside the set, for a person
// deleted its file, or for its job's text was kept there once and is gone since, merged
// or deleted: one that went for room is kept again.
func (p *harnessPlanner) refused(f executorkeep.FileChange) bool {
	row := p.snap.saved[f.Path]
	return p.deletedByPerson(f.Path) != 0 || row.Refused == f.Digest && !row.Unkept
}

// replaces reports whether k is a stored text one of the turn's was to take the place
// of, its agent not having said it merged it.
func (p *harnessPlanner) replaces(k HarnessUnmergedText) bool {
	return slices.ContainsFunc(p.replaced, func(u HarnessUnmerged) bool { return u.key() == k })
}

// standsFull has what is stored at path stand, the next plan leaving the turn's own out:
// it would have replaced a text that has no room beside the set.
func (p *harnessPlanner) standsFull(path string) {
	p.losses.full[path] = true
	p.lose(p.changes[path], executorkeep.LeftChangedMeanwhile, p.changes[path].Size)
}

// landed reports whether u is a text the capture holds in its own ([HarnessJob.Past])
// and that one is in the set after this plan. WHERE NO NOTE IS AT ITS PATH the text went
// into another, which may be one the plan leaves out. Of a note the plan does not write,
// u may be the only copy of its words: where the job's stands refused, and where u was
// kept after the job's last save of it, by a run that wrote over the note since.
func (p *harnessPlanner) landed(t HarnessTurn, u unmergedRow) bool {
	k := u.key()
	if _, writes := p.changes[k.Path]; !writes {
		row, saved := p.snap.saved[k.Path]
		if !saved {
			row.version = t.SetAt
		}
		if row.Refused != "" || u.version > row.version {
			return false
		}
	}
	return t.Job != nil && slices.Contains(t.Job.Past, k) && !p.lostHere(k.Path) && !t.mayLack(k.Path) &&
		(p.digestAfter(k.Path) != "" || !p.losses.holds)
}

// mayLack reports whether t's capture left out the file at path, or some it does not
// name, where path is none it holds.
func (t HarnessTurn) mayLack(path string) bool {
	return slices.ContainsFunc(t.LeftOut.Files, func(f executorkeep.LeftOut) bool { return f.Path == path }) ||
		t.LeftOut.More > 0 && !slices.ContainsFunc(t.Files, func(f executorkeep.FileChange) bool { return f.Path == path })
}

// roomForUnmerged is what the record that carries of the turn's new texts drops of
// those the set keeps, which of them yielded ([HarnessFiles.UnmergedYielded]), and what
// it left out: the oldest give their room to THE TEXTS THE RECORD REALLY CARRIES, each
// named [executorkeep.LeftUnmergedEvicted], after each its own turn has a newer one of
// ([harnessPlanner.drafted]), whoever writes, and a text
// of the turn's it does not carry is named one kept nowhere, before those that are,
// whose text a reader finds beside the set. A text the job says it merged, and an older
// draft of its own, GO ONLY WHERE EVERY NOTE OF THE CAPTURE IS KEPT SOMEWHERE: their words
// may have moved into one that is not. Nobody said where a draft's went, so it stays for
// a note of another capture too ([HarnessJob.Waits]).
func (p *harnessPlanner) roomForUnmerged(carries []HarnessUnmerged) (gone, yielded []HarnessUnmergedText,
	left executorkeep.LeftOuts) {

	left = p.leftOut
	left.Files = slices.Clone(left.Files)
	kept, size := map[string]bool{}, int64(0)
	for _, u := range carries {
		kept[u.Path], size = true, size+u.Size
	}
	unkept := p.unkeptBeside(carries)
	nowhere := p.nowhere || len(unkept) > 0
	replaced := func(u unmergedRow) bool {
		draft, ok := p.drafts[u.Path]
		return !nowhere && !p.waits && ok && draft.key() == u.key() && (kept[u.Path] || slices.ContainsFunc(p.unmergedAgain,
			func(k HarnessUnmergedText) bool { return k.Path == u.Path }))
	}
	var stay []unmergedRow
	for _, u := range p.unmergedStay {
		if replaced(u) {
			yielded, size = append(yielded, u.key()), size-u.Size
			continue
		}
		stay = append(stay, u)
	}
	// A TURN'S OLDER DRAFTS FIRST, or those of one note would take the room of every
	// other run's only copy.
	slices.SortStableFunc(stay, func(a, b unmergedRow) int {
		return cmp.Compare(flag(!p.drafted(a, carries)), flag(!p.drafted(b, carries)))
	})
	gone = slices.Clone(p.unmergedGone)
	if nowhere {
		stay = slices.Concat(p.unmergedLanded, stay) // the first to give their room
	} else {
		for _, u := range p.unmergedLanded {
			gone = append(gone, u.key())
		}
	}
	for _, u := range p.snap.unmerged {
		if !slices.Contains(gone, u.key()) {
			size += u.Size
		}
	}
	for _, u := range unkept {
		at := slices.IndexFunc(left.Files, func(f executorkeep.LeftOut) bool { return f.Path == u.Path })
		if at < 0 { // counted alone
			at = slices.IndexFunc(left.Files, func(f executorkeep.LeftOut) bool {
				return f.Why == executorkeep.LeftChangedMeanwhile && kept[f.Path]
			})
		}
		if at >= 0 {
			left.Files[at] = u.left(executorkeep.LeftChangedUnkept)
		}
	}
	for len(stay) > 0 && (len(stay)+len(p.unmergedAgain)+len(carries) > executorkeep.HarnessUnmergedMax ||
		size > executorkeep.HarnessUnmergedMaxBytes) {
		yielded = append(yielded, stay[0].key())
		left.Name(stay[0].left(executorkeep.LeftUnmergedEvicted))
		size, stay = size-stay[0].Size, stay[1:]
	}
	return append(gone, yielded...), yielded, left
}

// unkeptBeside is each text of the turn's kept nowhere, by a record that carries carries.
func (p *harnessPlanner) unkeptBeside(carries []HarnessUnmerged) []HarnessUnmerged {
	out := slices.Clone(p.unkept)
	for _, u := range p.unmerged {
		if !slices.ContainsFunc(carries, func(c HarnessUnmerged) bool { return c.Path == u.Path }) {
			out = append(out, u)
		}
	}
	return out
}

// drafted reports whether u's own turn has a newer text of its path beside the set, one
// a record that carries carries keeps or puts there.
func (p *harnessPlanner) drafted(u unmergedRow, carries []HarnessUnmerged) bool {
	return slices.ContainsFunc(carries, func(c HarnessUnmerged) bool { return c.Path == u.Path && c.Turn == u.Turn }) ||
		slices.ContainsFunc(p.snap.unmerged, func(o unmergedRow) bool {
			again := slices.Contains(p.unmergedAgain, o.key())
			return o.Path == u.Path && o.Turn == u.Turn && o.key() != u.key() && (again || o.version > u.version &&
				slices.ContainsFunc(p.unmergedStay, func(s unmergedRow) bool { return s.key() == o.key() }))
		})
}

// spare is each text the turn's note takes the place of and says it merged that record,
// of size bytes, keeps too while a note is kept nowhere, since what the text said may
// have moved on into that one. ONLY IN ROOM NOTHING ELSE NEEDS: for it no text goes, and
// none of the turn's own is left out.
func (p *harnessPlanner) spare(record HarnessFiles, size int) (out []HarnessUnmerged) {
	if !p.nowhere && !p.waits && len(p.unkeptBeside(record.Unmerged)) == 0 {
		return nil
	}
	texts, beside, inline := len(record.Unmerged), int64(0), 0
	for _, u := range record.Unmerged {
		beside, inline = beside+u.Size, inline+encodedLen(u.Content)
	}
	for _, u := range p.snap.unmerged {
		if !slices.Contains(record.UnmergedGone, u.key()) {
			texts, beside = texts+1, beside+u.Size
		}
	}
	for _, u := range p.mergedOver {
		raw, _ := json.Marshal(u) // strings and numbers cannot fail to encode
		n := encodedLen(u.Content)
		if p.lostHere(u.Path) || slices.ContainsFunc(p.snap.unmerged, func(o unmergedRow) bool { return o.key() == u.key() }) ||
			texts == executorkeep.HarnessUnmergedMax || beside+u.Size > executorkeep.HarnessUnmergedMaxBytes ||
			inline+n > HarnessInlineMaxBytes || size+len(raw)+len(`"unmerged":[],`) > MaxRecordBytes {
			continue
		}
		texts, beside, inline, size = texts+1, beside+u.Size, inline+n, size+len(raw)+len(`"unmerged":[],`)
		out = append(out, u)
	}
	return out
}

// dropUnmerged plans the going of every unmerged text whose path at answers true
// for, and reports whether there was one.
func (p *harnessPlanner) dropUnmerged(at func(u unmergedRow) bool) bool {
	gone := len(p.unmergedGone)
	for _, u := range p.snap.unmerged {
		if at(u) {
			p.unmergedGone = append(p.unmergedGone, u.key())
		}
	}
	return len(p.unmergedGone) > gone
}

// RemoveHarnessUnmerged removes one unmerged text of a seat's harness file, by its
// digest; one the set does not keep is [ErrNotFound].
func (w *Writer) RemoveHarnessUnmerged(ctx context.Context, c Call,
	handle, harness, path, digest string) (HarnessResult, error) {

	return w.writeHarness(ctx, c, handle, harness, harnessWrite{op: OpHarnessRemove,
		plan: func(p *harnessPlanner) error {
			if !p.dropUnmerged(func(u unmergedRow) bool { return u.Path == path && u.Digest == digest }) {
				return fmt.Errorf("%w: %s's %s file %q, text %s", ErrNotFound, handle, harness, path, digest)
			}
			if p.stored(path) == nil && !slices.ContainsFunc(p.snap.unmerged,
				func(u unmergedRow) bool { return u.Path == path && u.Digest != digest }) {
				p.removes = append(p.removes, path) // the last there was of the file
			}
			return nil
		}})
}

// HarnessRemoveUnmergedOpID is [HarnessRemoveOpID] for one unmerged text, by its
// digest: under a key no entry has ([executorkeep.ValidEntryKey]).
func HarnessRemoveUnmergedOpID(asked time.Time, ask string, by iam.Actor, handle, harness, path, digest string) string {
	return HarnessRemoveOpID(asked, ask, by, handle, harness, path, "\x00unmerged\x00"+digest)
}

// leastUnmerged is the text of texts a record does without first: the largest of the
// turn's own, which its box still holds, before the largest it replaces.
func (p *harnessPlanner) leastUnmerged(texts []HarnessUnmerged) int {
	least := slices.MaxFunc(texts, func(a, b HarnessUnmerged) int {
		return cmp.Or(cmp.Compare(flag(!p.replaces(a.key())), flag(!p.replaces(b.key()))),
			cmp.Compare(len(a.Content), len(b.Content)))
	})
	return slices.IndexFunc(texts, func(u HarnessUnmerged) bool { return u.key() == least.key() })
}

// unmergedWellFormed refuses texts no writer keeps: past what a take may, one at
// no path or that is not what its digest names, one named twice, or one both kept
// and gone, or of no turn.
func (p HarnessFiles) unmergedWellFormed(op OpKind) error {
	if len(p.Unmerged)+len(p.UnmergedAgain) > 0 && op != OpHarnessApply {
		return invalid("only an apply keeps a text no run has merged")
	}
	if n := len(p.Unmerged) + len(p.UnmergedAgain); n > executorkeep.HarnessUnmergedMax ||
		len(p.UnmergedGone) > executorkeep.HarnessUnmergedMax {
		return invalid("the record keeps %d unmerged texts and drops %d, past the %d a set holds", n,
			len(p.UnmergedGone), executorkeep.HarnessUnmergedMax)
	}
	if op != OpHarnessApply && len(p.UnmergedYielded) > 0 || len(p.UnmergedYielded) > len(p.UnmergedGone) ||
		slices.ContainsFunc(p.UnmergedYielded, func(k HarnessUnmergedText) bool { return !slices.Contains(p.UnmergedGone, k) }) {
		return invalid("the record says %d unmerged texts gave their room, which only an apply that drops them says",
			len(p.UnmergedYielded))
	}
	named := map[HarnessUnmergedText]bool{}
	check := func(k HarnessUnmergedText) error {
		digest, err := hex.DecodeString(k.Digest)
		if err != nil || len(digest) != 32 || hex.EncodeToString(digest) != k.Digest ||
			!executorkeep.ValidHarnessPath(k.Path) || named[k] {
			return invalid("the unmerged text %q of %q is at no path, has no digest, or is named twice", k.Digest,
				k.Path)
		}
		named[k] = true
		return nil
	}
	for _, k := range slices.Concat(p.UnmergedGone, p.UnmergedAgain) {
		if err := check(k); err != nil {
			return err
		}
	}
	for _, u := range p.Unmerged {
		if err := check(u.key()); err != nil {
			return err
		}
		if !u.Kind.Valid() {
			return invalid("the unmerged text of %q is of kind %q, not one of %s", u.Path, u.Kind,
				words.Or(executorkeep.FileKinds))
		}
		if u.Turn == "" || len(u.Turn) > executorkeep.TurnIDMaxBytes {
			return invalid("the unmerged text of %q names turn %q as the one whose text it is", u.Path, u.Turn)
		}
		if u.Content == "" || u.Size != int64(len(u.Content)) || executorkeep.FileDigest(u.Content) != u.Digest ||
			!utf8.ValidString(u.Content) || encodedLen(u.Content) > HarnessInlineMaxBytes {
			return invalid("the unmerged text of %q is not the %d bytes its digest names, within %d encoded", u.Path,
				u.Size, HarnessInlineMaxBytes)
		}
	}
	return nil
}
