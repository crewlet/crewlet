package executordomain

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// WHAT A PERSON DELETED STAYS DELETED for each job that still has it. A set forgets a
// removal once the file is written again; a person's is kept past that, by the
// position its record landed at, and holds back each run that HAD the note by then
// ([harnessPlanner.had]) and did not know of the delete: it was launched from a read
// before that position, and its agent was not told ([HarnessJob]'s Deleted). A note of a
// run's own where a person deleted another's is not the one they deleted.

// harnessDelete is where a person last deleted a file of a set, and an entry of it:
// each record's packed position, 0 for none.
type harnessDelete struct{ file, entry int64 }

const (
	harnessDeletesKey = "sqlite_autoindex_executor_harness_deletes_1"

	harnessDeletesStatement = `SELECT path, file, entry FROM executor_harness_deletes INDEXED BY ` +
		harnessDeletesKey + ` WHERE agent_handle = ? AND harness = ?`
	harnessDeletesAtStatement = `SELECT path, at FROM executor_harness_deletes INDEXED BY ` + harnessDeletesKey + `
		WHERE agent_handle = ? AND harness = ?`
)

// readHarnessDeletes is where a person last deleted each file of a set, by its path.
func readHarnessDeletes(ctx context.Context, tx *sql.Tx, handle, harness string) (map[string]harnessDelete, error) {
	rows, err := tx.QueryContext(ctx, harnessDeletesStatement, handle, harness)
	if err != nil {
		return nil, err
	}
	out := map[string]harnessDelete{}
	for rows.Next() {
		var path string
		var at harnessDelete
		if err = rows.Scan(&path, &at.file, &at.entry); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out[path] = at
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

// deletesHeld fills deletes, as this plan starts: the person's delete that holds back
// each change of t's to a file kept whole, whatever is stored there now.
func (p *harnessPlanner) deletesHeld(t HarnessTurn) {
	p.known, p.deletes, p.untold = map[string]int64{}, map[string]int64{}, map[string]int64{}
	for _, f := range t.Files {
		p.known[f.Path] = t.SetAt
		if t.Job != nil {
			p.known[f.Path] = max(t.SetAt, t.Job.Deleted[f.Path])
		}
		at := p.snap.basis.deletes[f.Path].file
		if at > p.known[f.Path] && p.had(t, f, at) {
			p.untold[f.Path] = at
		}
		// AS THE JOB HAD IT LAST, never as its launch gave it: one it removed since and
		// put back is a change.
		base := f.Base
		if row, saved := p.snap.saved[f.Path]; saved {
			base = row.Base
		}
		asGiven := base != nil && base.Digest == f.Digest
		if f.Removed() || f.Binary || asGiven || p.format(f.Format).Name() != executorkeep.WholeFile.Name() {
			continue
		}
		held := p.untold[f.Path]
		if at == 0 && p.snap.saved[f.Path].Refused != "" {
			held = p.skillDeleted(f.Path)
		}
		if was := p.stored(f.Path); held != 0 && (was == nil || was.Digest != f.Digest) {
			p.deletes[f.Path] = held
		}
	}
}

// had reports whether t's run had a text of the file f changes before at: its launch
// gave it one, in the set or beside it, or it saved one, or was answered another's.
func (p *harnessPlanner) had(t HarnessTurn, f executorkeep.FileChange, at int64) bool {
	if row, saved := p.snap.saved[f.Path]; saved {
		return row.since < at
	}
	return givenAtLaunch(t, f)
}

// givenAtLaunch reports whether t's launch gave its run a text of the file f changes, f
// being the first change to it that the log is told of.
func givenAtLaunch(t HarnessTurn, f executorkeep.FileChange) bool {
	return f.Base != nil || slices.Contains(t.Open, f.Path)
}

// deletedByPerson is the position of the person's delete that the turn's change at
// path does not know of and stands against, 0 for none: one that holds it back
// ([harnessPlanner.deletesHeld]), or one of the file, or of the skill it is in, with
// nothing written there since.
func (p *harnessPlanner) deletedByPerson(path string) int64 {
	if at := p.deletes[path]; at != 0 {
		return at
	}
	if p.stored(path) != nil {
		return 0
	}
	if at := p.untold[path]; at != 0 {
		return at
	}
	return p.skillDeleted(path)
}

// skillDeleted is the position a person deleted the skill of path at, which the set no
// longer holds, 0 for none the turn does not know of. A skill below a deleted one is
// another, whether the set holds it or the turn made it.
func (p *harnessPlanner) skillDeleted(path string) int64 {
	deleted := func(q string) int64 {
		if at := p.snap.basis.deletes[q].file; at > p.known[path] && p.stored(q) == nil {
			return at
		}
		return 0
	}
	dir, ok := executorkeep.SkillDir(path, func(q string) bool {
		f, made := p.changes[q]
		return deleted(q) != 0 || p.storedSkill(q) != nil || made && !f.Removed()
	})
	if !ok {
		return 0
	}
	return deleted(dir + "/" + executorkeep.SkillFile)
}
