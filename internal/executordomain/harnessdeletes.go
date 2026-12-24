package executordomain

import (
	"context"
	"database/sql"
	"errors"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// WHAT A PERSON DELETED STAYS DELETED for each job that still has it. A set forgets a
// removal once the file is written again; a person's is kept past that, by the
// position its record landed at, and each job is judged by whether it knew of it: it
// was launched from a read past that position, or its agent was told ([HarnessJob]'s
// Deleted). One that knew writes there as anyone does.

// harnessDelete is where a person last deleted a file of a set, and an entry of it:
// each record's packed position, 0 for none.
type harnessDelete struct{ file, entry int64 }

const (
	harnessDeletesKey = "sqlite_autoindex_executor_harness_deletes_1"

	harnessDeletesStatement = `SELECT path, file, entry FROM executor_harness_deletes INDEXED BY ` +
		harnessDeletesKey + ` WHERE agent_handle = ? AND harness = ?`
	harnessDeletesAtStatement = `SELECT path, at FROM executor_harness_deletes INDEXED BY ` + harnessDeletesKey + `
		WHERE agent_handle = ? AND harness = ?`
	putHarnessDeleteStatement = `
		INSERT INTO executor_harness_deletes (agent_handle, harness, path, file, entry, at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_handle, harness, path) DO UPDATE SET file = max(excluded.file, executor_harness_deletes.file),
			entry = max(excluded.entry, executor_harness_deletes.entry), at = excluded.at
		WHERE excluded.file > executor_harness_deletes.file OR excluded.entry > executor_harness_deletes.entry`
	dropHarnessDeleteStatement = `DELETE FROM executor_harness_deletes INDEXED BY ` + harnessDeletesKey + `
		WHERE agent_handle = ? AND harness = ? AND path = ?`

	seatHarnessDeletesStatement = `DELETE FROM executor_harness_deletes WHERE agent_handle = ?`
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

// deletedByPerson keeps that a person deleted path, or an entry of it, each at the
// packed position given, 0 for not.
func (w *harnessApply) deletedByPerson(path string, file, entry int64) error {
	return w.exec(putHarnessDeleteStatement, w.p.Handle, w.p.Harness, path, file, entry, w.c.at())
}

// forgetDeletes is [harnessApply.forgetRemovals] over a person's deletes: past the
// ledger's horizon no job that was launched before one can still write.
func (w *harnessApply) forgetDeletes() error {
	deletes, err := readHarnessInstants(w.ctx, w.tx, harnessDeletesAtStatement, w.p.Handle, w.p.Harness)
	if err != nil {
		return err
	}
	for _, path := range removalsPast(deletes, w.c.at()) {
		if err = w.exec(dropHarnessDeleteStatement, w.p.Handle, w.p.Harness, path); err != nil {
			return err
		}
	}
	return nil
}

// deletesHeld fills deletes, as this plan starts: the person's delete that holds back
// each change of t's to a file kept whole, whatever is stored there now. A JOB THAT
// SAVES AS IT WORKS IS HELD AT THE PATH, however it came by its text, since its agent is
// told and may write there again. One that cannot be told is held where it had the
// file: a note of its own beside another run's, deleted since, says nothing of that one.
func (p *harnessPlanner) deletesHeld(t HarnessTurn) {
	p.known, p.deletes = map[string]int64{}, map[string]int64{}
	for _, f := range t.Files {
		p.known[f.Path] = t.SetAt
		if t.Job != nil {
			p.known[f.Path] = max(t.SetAt, t.Job.Deleted[f.Path])
		}
		asGiven := f.Base != nil && f.Base.Digest == f.Digest
		if f.Removed() || f.Binary || asGiven || p.format(f.Format).Name() != executorkeep.WholeFile.Name() {
			continue
		}
		at := p.snap.basis.deletes[f.Path].file
		if at == 0 && p.snap.saved[f.Path].Refused != "" {
			at = p.skillDeleted(f.Path)
		}
		if was := p.stored(f.Path); at <= p.known[f.Path] || was != nil && was.Digest == f.Digest {
			continue
		}
		if t.Job != nil || f.Base != nil {
			p.deletes[f.Path] = at
		}
	}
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
	if at := p.snap.basis.deletes[path].file; at > p.known[path] {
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
