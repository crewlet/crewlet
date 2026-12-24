package executordomain

import (
	"database/sql"
	"errors"
)

// The statements the applier writes the unmerged texts by ([HarnessUnmerged]).
const (
	putHarnessUnmergedStatement = `
		INSERT INTO executor_harness_unmerged (agent_handle, harness, path, digest, kind, size, content, turn_id,
			kept_at, version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_handle, harness, path, digest) DO NOTHING`
	dropHarnessUnmergedStatement = `DELETE FROM executor_harness_unmerged INDEXED BY ` + harnessUnmergedKey + `
		WHERE agent_handle = ? AND harness = ? AND path = ? AND digest = ? AND version < ?`
	lostAgainHarnessUnmergedStatement = `UPDATE executor_harness_unmerged INDEXED BY ` + harnessUnmergedKey + `
		SET version = ? WHERE agent_handle = ? AND harness = ? AND path = ? AND digest = ? AND version < ?`
	seatHarnessUnmergedStatement = `DELETE FROM executor_harness_unmerged WHERE agent_handle = ?`
)

// unmerged drops and keeps the texts the record names. A DROP MEETS ONLY AN
// OLDER ROW, so the record applied again takes nothing a later one kept. A text lost
// again is as new as the record, and still the turn's, and of the instant, that lost
// it first.
func (w *harnessApply) unmerged() error {
	for _, k := range w.p.UnmergedGone {
		u, err := scanHarnessUnmerged(w.tx.QueryRowContext(w.ctx, harnessUnmergedTextStatement, w.p.Handle,
			w.p.Harness, k.Path, k.Digest))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if u.version >= w.c.packed {
			continue
		}
		w.unnamed[u.Turn] = true
		if err = w.exec(dropHarnessUnmergedStatement, w.p.Handle, w.p.Harness, k.Path, k.Digest,
			w.c.packed); err != nil {
			return err
		}
	}
	unkept := func(k HarnessUnmergedText, is bool) error {
		return w.exec(unkeptHarnessSavedStatement, is, w.p.Handle, w.p.Harness, k.Path, k.Digest, w.c.packed)
	}
	for _, k := range w.p.UnmergedYielded {
		if err := unkept(k, true); err != nil {
			return err
		}
	}
	for _, k := range w.p.UnmergedAgain {
		if err := w.exec(lostAgainHarnessUnmergedStatement, w.c.packed, w.p.Handle, w.p.Harness, k.Path, k.Digest,
			w.c.packed); err != nil {
			return err
		}
	}
	for _, u := range w.p.Unmerged {
		if err := w.exec(putHarnessUnmergedStatement, w.p.Handle, w.p.Harness, u.Path, u.Digest, string(u.Kind),
			u.Size, u.Content, u.Turn, w.c.at(), w.c.packed); err != nil {
			return err
		}
		if err := unkept(u.key(), false); err != nil {
			return err
		}
	}
	return nil
}
