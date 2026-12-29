package worklet

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/crewlet/crewlet/internal/statelog"
)

var _ statelog.Builder = (*Applier)(nil)

// BuildsOn implements [statelog.Builder]: a change of a task, a turn's spend on it, its flow, a watch over it
// and the claim on a key it had all build on the task. The last three write a row of their own beside it,
// which would stand for a task nobody has. NOT A PURGE, whose marker keeps the task out, there or not.
//
// WHAT ELSE A RECORD NAMES MAY BE MISSING ANY DAY, purged or not here yet: a parent, a blocker, a task in
// a rank order. The applier has an answer for each.
func (a *Applier) BuildsOn(rec statelog.Record) ([]statelog.Subject, error) {
	switch ObjectKind(rec.Subject.Kind) {
	case KindTask:
		if op := OpKind(rec.Op); op == OpCreate || op == OpPurge {
			return nil, nil
		}
		return []statelog.Subject{taskSubjectRow(rec.Subject.ID)}, nil
	case KindTurn, KindFlow, KindWatch:
		return []statelog.Subject{taskSubjectRow(rec.Subject.ID)}, nil
	case KindAlias:
		record, err := Decode(rec.Payload)
		if err != nil {
			return nil, fmt.Errorf("worklet: decode the record at %s: %w", rec.Position, err)
		}
		var alias KeyAlias
		if err = decodePayload(record.Mutation, &alias); err != nil {
			return nil, fmt.Errorf("worklet: decode the alias at %s: %w", rec.Position, err)
		}
		return []statelog.Subject{taskSubjectRow(alias.TaskID)}, nil
	}
	return nil, nil
}

// Makes implements [statelog.Builder]: a create's task.
func (a *Applier) Makes(rec statelog.Record) ([]statelog.Subject, error) {
	if ObjectKind(rec.Subject.Kind) != KindTask || OpKind(rec.Op) != OpCreate {
		return nil, nil
	}
	return []statelog.Subject{taskSubjectRow(rec.Subject.ID)}, nil
}

// HoldsRow implements [statelog.Builder] for a task.
func (a *Applier) HoldsRow(ctx context.Context, tx *sql.Tx, row statelog.Subject) (bool, error) {
	_, held, err := readTask(ctx, tx, row.ID)
	return held, err
}

func taskSubjectRow(id string) statelog.Subject {
	return statelog.Subject{Kind: string(KindTask), ID: id}
}
