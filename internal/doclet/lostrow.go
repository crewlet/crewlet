package doclet

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/crewlet/crewlet/internal/statelog"
)

var _ statelog.Builder = (*Applier)(nil)

// BuildsOn implements [statelog.Builder]: every record of a page builds on the page, and so does a rename,
// which would otherwise claim its new title for a page nobody has, and nobody could take that title again.
// NOT A PURGE, whose marker keeps the page out, there or not.
func (a *Applier) BuildsOn(rec statelog.Record) ([]statelog.Subject, error) {
	switch kind, op := ObjectKind(rec.Subject.Kind), OpKind(rec.Op); {
	case kind == KindPage && op != OpPurge:
		return []statelog.Subject{pageSubjectRow(rec.Subject.ID)}, nil
	case kind == KindTitle && op == OpRename:
		payload, err := payloadOf(rec)
		if err != nil {
			return nil, err
		}
		if rename, ok := payload.(RenamePayload); ok {
			return []statelog.Subject{pageSubjectRow(rename.PageID)}, nil
		}
	}
	return nil, nil
}

// Makes implements [statelog.Builder]: the page of a create, which arbitrates on its title.
func (a *Applier) Makes(rec statelog.Record) ([]statelog.Subject, error) {
	if ObjectKind(rec.Subject.Kind) != KindTitle || OpKind(rec.Op) != OpCreate {
		return nil, nil
	}
	payload, err := payloadOf(rec)
	if err != nil {
		return nil, err
	}
	if create, ok := payload.(CreatePayload); ok {
		return []statelog.Subject{pageSubjectRow(create.PageID)}, nil
	}
	return nil, nil
}

// HoldsRow implements [statelog.Builder] for a page.
func (a *Applier) HoldsRow(ctx context.Context, tx *sql.Tx, row statelog.Subject) (bool, error) {
	_, held, err := readHead(ctx, tx, row.ID)
	return held, err
}

func pageSubjectRow(id string) statelog.Subject {
	return statelog.Subject{Kind: string(KindPage), ID: id}
}

// payloadOf is what rec changes. One of another type than its operation's is the applier's to refuse.
func payloadOf(rec statelog.Record) (any, error) {
	record, err := Decode(rec.Payload)
	if err != nil {
		return nil, fmt.Errorf("doclet: decode the record at %s: %w", rec.Position, err)
	}
	return DecodeMutation(record)
}
