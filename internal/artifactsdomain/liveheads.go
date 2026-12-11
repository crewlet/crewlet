package artifactsdomain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/statelog"
)

// ExportPage is how many artifacts one [Reader.LiveHeads] read answers.
const ExportPage = 500

// LiveHead is one live artifact as a company export takes it: its id, title
// and the number of its head version.
type LiveHead struct {
	ID    artifacts.ID
	Title string
	Head  int
}

// LiveHeads is the company's live artifacts after the id after, in id order,
// at most [ExportPage], with the id to read after next ("" at the end): what a
// reader of the whole company (internal/companyexport) walks, reading each
// head version through [Reader.Version]. A trashed artifact is left out.
func (r *Reader) LiveHeads(ctx context.Context, after string, fresh statelog.Freshness) ([]LiveHead, string, error) {
	if fresh.Level == "" {
		return nil, "", errors.New("artifactsdomain: this read names no level: a surface " +
			"resolves an absent read_level to its own default before it reads")
	}
	var out []LiveHead
	var next string
	_, err := r.log.Read(ctx, fresh.Query(DomainScope(), true), func(tx *sql.Tx) error {
		out, next = nil, ""
		rows, err := tx.QueryContext(ctx, `SELECT id, title, head_number, status FROM artifacts
			WHERE id > ? ORDER BY id LIMIT ?`, after, ExportPage)
		if err != nil {
			return fmt.Errorf("artifactsdomain: list the live artifacts: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id, title, status string
			var head int
			if err := rows.Scan(&id, &title, &head, &status); err != nil {
				return fmt.Errorf("artifactsdomain: list the live artifacts: %w", err)
			}
			next = id
			if Status(status) != StatusLive {
				continue
			}
			parsed, err := artifacts.ParseID(id)
			if err != nil {
				return fmt.Errorf("artifactsdomain: artifact id %q: %w", id, err)
			}
			out = append(out, LiveHead{ID: parsed, Title: title, Head: head})
		}
		return rows.Err()
	})
	if err != nil {
		return nil, "", err
	}
	return out, next, nil
}
