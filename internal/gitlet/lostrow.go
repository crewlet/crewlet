package gitlet

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/statelog"
)

var _ statelog.Builder = (*Applier)(nil)

// BuildsOn implements [statelog.Builder]: every record on a repository's subject builds on the repository.
// NOT ITS PURGE, whose marker keeps the repository out, there or not.
func (a *Applier) BuildsOn(rec statelog.Record) ([]statelog.Subject, error) {
	if ObjectKind(rec.Subject.Kind) != KindRepo || OpKind(rec.Op) == OpPurge {
		return nil, nil
	}
	return []statelog.Subject{repoSubjectRow(rec.Subject.ID)}, nil
}

// Makes implements [statelog.Builder]: the repository of a create, which arbitrates on its name.
func (a *Applier) Makes(rec statelog.Record) ([]statelog.Subject, error) {
	if ObjectKind(rec.Subject.Kind) != KindName || OpKind(rec.Op) != OpCreate {
		return nil, nil
	}
	record, err := Decode(rec.Payload)
	if err != nil {
		return nil, fmt.Errorf("gitlet: decode the record at %s: %w", rec.Position, err)
	}
	payload, err := DecodeMutation(record)
	if err != nil {
		return nil, err
	}
	if create, ok := payload.(CreateRepo); ok {
		return []statelog.Subject{repoSubjectRow(create.RepoID)}, nil
	}
	return nil, nil
}

// HoldsRow implements [statelog.Builder] for a repository.
func (a *Applier) HoldsRow(ctx context.Context, tx *sql.Tx, row statelog.Subject) (bool, error) {
	var version int64
	var managed string
	err := tx.QueryRowContext(ctx, repoVersionSQL, row.ID).Scan(&version, &managed)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("gitlet: read whether repository %s is held: %w", row.ID, err)
	}
	return true, nil
}

func repoSubjectRow(id string) statelog.Subject {
	return statelog.Subject{Kind: string(KindRepo), ID: id}
}
