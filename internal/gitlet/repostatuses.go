package gitlet

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/crewlet/crewlet/internal/statelog"
)

// MaxRepoStatusIDs is the most repositories one [Reader.RepoStatusesOf] names:
// a thousand primary-key seeks in one statement, a request of about 40 KB and
// an answer of about 50 KB, each well inside one message. A caller with more
// asks in pages.
const MaxRepoStatusIDs = 1_000

// RepoStatusQuery names repositories by id.
type RepoStatusQuery struct {
	IDs []string `json:"ids"`
}

// repoStatusesSQL is the status of each repository its argument lists by id
// (a JSON array) that holds a row.
const repoStatusesSQL = `SELECT id, status FROM code_repos
	WHERE id IN (SELECT CAST(value AS TEXT) FROM json_each(?))`

// RepoStatusesOf answers the status of each of q's repositories the code log
// holds a row for, deleted and purging included. An id the answer leaves out
// has no row: purged, or never a repository here. LINEARIZABLE, because a
// caller decides from what is missing: a repository created before the call is
// never left out, and a read this node cannot serve that fresh is an error,
// never a shorter answer.
func (r *Reader) RepoStatusesOf(ctx context.Context, q RepoStatusQuery) (map[string]RepoStatus, error) {
	out := map[string]RepoStatus{}
	switch {
	case len(q.IDs) == 0:
		return out, nil
	case len(q.IDs) > MaxRepoStatusIDs:
		return nil, refusedf("%w: ids: %d repositories, past the %d one read names", ErrInvalid,
			len(q.IDs), MaxRepoStatusIDs)
	}
	list, err := jsonList(q.IDs)
	if err != nil {
		return nil, err
	}
	query := statelog.Freshness{Level: statelog.ReadLinearizable}.Query(
		statelog.ScopeSet{Paths: []string{DomainPath()}}, true)
	_, err = r.log.Read(ctx, query, func(tx *sql.Tx) error {
		clear(out)
		rows, qerr := tx.QueryContext(ctx, repoStatusesSQL, list)
		if qerr != nil {
			return qerr
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id, status string
			if serr := rows.Scan(&id, &status); serr != nil {
				return serr
			}
			out[id] = RepoStatus(status)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("gitlet: read the status of %d repositories by id: %w", len(q.IDs), err)
	}
	return out, nil
}
