package executordomain

import (
	"encoding/json"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// The statements the applier writes a job's saved copies by ([HarnessSaved]), and
// counts the runs an unmerged text was shown to.
const (
	// putHarnessSavedStatement leaves the since of a row there is: the job had the file by
	// then, whatever it saved after.
	putHarnessSavedStatement = `
		INSERT INTO executor_harness_saved (agent_handle, harness, launch, path, base, stored, refused, unkept,
			since, saved_at, version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_handle, harness, launch, path) DO UPDATE SET base = excluded.base,
			stored = excluded.stored, refused = excluded.refused, unkept = excluded.unkept, saved_at = excluded.saved_at,
			version = excluded.version
		WHERE excluded.version > executor_harness_saved.version`
	endHarnessSavedStatement = `DELETE FROM executor_harness_saved INDEXED BY ` + harnessSavedKey + `
		WHERE agent_handle = ? AND harness = ? AND launch = ? AND version < ?`

	// forgetHarnessSavedStatement drops the copies of a job whose final take never
	// landed: past the ledger's horizon no capture of it is applied any more.
	forgetHarnessSavedStatement = `DELETE FROM executor_harness_saved INDEXED BY ` + harnessSavedKey + `
		WHERE agent_handle = ? AND harness = ? AND saved_at < ?`
	seatHarnessSavedStatement = `DELETE FROM executor_harness_saved WHERE agent_handle = ?`

	// unkeptHarnessSavedStatement is whether a text a job was refused is kept nowhere for
	// want of room, for every job that still has it.
	unkeptHarnessSavedStatement = `UPDATE executor_harness_saved INDEXED BY ` + harnessSavedKey + `
		SET unkept = ? WHERE agent_handle = ? AND harness = ? AND path = ? AND refused = ? AND version < ?`

	// showHarnessUnmergedStatement counts a run more, never one twice: the record
	// says how many there are with it, so applied again it changes nothing.
	showHarnessUnmergedStatement = `UPDATE executor_harness_unmerged INDEXED BY ` + harnessUnmergedKey + `
		SET shown = ? WHERE agent_handle = ? AND harness = ? AND path = ? AND digest = ? AND shown < ?`
)

// saved writes the record's saved copies, or ends its job's.
func (w *harnessApply) saved() error {
	s := w.p.Saved
	if s == nil {
		return nil
	}
	if s.Ended {
		for _, u := range s.Shown {
			if err := w.exec(showHarnessUnmergedStatement, u.Runs, w.p.Handle, w.p.Harness, u.Path, u.Digest,
				u.Runs); err != nil {
				return err
			}
		}
		return w.exec(endHarnessSavedStatement, w.p.Handle, w.p.Harness, s.Launch, w.c.packed)
	}
	for _, f := range s.Files {
		base := ""
		if f.Base != nil {
			raw, _ := json.Marshal(f.Base) // strings and flags cannot fail to encode
			base = string(raw)
		}
		since := w.c.packed
		if f.Given {
			since = 0
		}
		if err := w.exec(putHarnessSavedStatement, w.p.Handle, w.p.Harness, s.Launch, f.Path, base, f.Stored, f.Refused,
			f.Unkept, since, w.c.at(), w.c.packed); err != nil {
			return err
		}
	}
	horizon := store.EncodeTime(store.DecodeTime(w.c.at()).Add(-statelog.MintHorizon))
	return w.exec(forgetHarnessSavedStatement, w.p.Handle, w.p.Harness, horizon)
}
