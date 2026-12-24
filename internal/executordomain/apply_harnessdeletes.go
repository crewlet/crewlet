package executordomain

// The statements the applier writes a person's deletes by ([harnessDelete]).
const (
	putHarnessDeleteStatement = `
		INSERT INTO executor_harness_deletes (agent_handle, harness, path, file, entry, at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_handle, harness, path) DO UPDATE SET file = max(excluded.file, executor_harness_deletes.file),
			entry = max(excluded.entry, executor_harness_deletes.entry), at = excluded.at
		WHERE excluded.file > executor_harness_deletes.file OR excluded.entry > executor_harness_deletes.entry`
	dropHarnessDeleteStatement = `DELETE FROM executor_harness_deletes INDEXED BY ` + harnessDeletesKey + `
		WHERE agent_handle = ? AND harness = ? AND path = ?`
	seatHarnessDeletesStatement = `DELETE FROM executor_harness_deletes WHERE agent_handle = ?`
)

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
