package artifactsdomain

import (
	"context"
	"database/sql"
	"fmt"
)

// applyModule applies one record on a package's subject.
func (a *Applier) applyModule(ctx context.Context, tx *sql.Tx, c applyContext) (int, error) {
	payload, err := DecodeMutation(c.record)
	if err != nil {
		return 0, err
	}
	hash := c.record.Subject.ID
	var res sql.Result
	switch p := payload.(type) {
	case ModuleKeepPayload:
		if string(p.Object.Hash) != hash {
			return 0, fmt.Errorf("artifactsdomain: the record at %s keeps package %s under %s",
				c.position, p.Object.Hash, hash)
		}
		res, err = tx.ExecContext(ctx, `
			INSERT INTO module_packages (hash, object, size, kept_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (hash) DO UPDATE SET object = excluded.object, released_at = NULL`,
			hash, p.Object.Key.String(), p.Object.Size, c.at())
	case ModuleReleasePayload:
		res, err = tx.ExecContext(ctx, `
			UPDATE module_packages SET released_at = ? WHERE hash = ?`, c.at(), hash)
	case ModuleRemovePayload:
		res, err = tx.ExecContext(ctx, `
			DELETE FROM module_packages WHERE hash = ?`, hash)
	default:
		return 0, fmt.Errorf("artifactsdomain: the module record at %s carries a %T", c.position, payload)
	}
	if err != nil {
		return 0, fmt.Errorf("artifactsdomain: apply the %s of package %s at %s: %w", c.record.Op, hash,
			c.position, err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}
