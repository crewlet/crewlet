package chatlet

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/statelog"
)

var _ statelog.Builder = (*Applier)(nil)

// BuildsOn implements [statelog.Builder]: a room's settings, retention and members, and a post, build on the
// room.
//
// NOT WHAT A PRUNE OR AN ERASE LEAVES BEHIND EVERY DAY: an edit, a deletion, a reaction or a receipt of a
// message that is gone answers [VerdictGone] by itself. NOR AN ERASE, whose marker is what keeps the message
// out, room or no room, nor a prune, which deletes nothing where there is nothing.
func (a *Applier) BuildsOn(rec statelog.Record) ([]statelog.Subject, error) {
	op := OpKind(rec.Op)
	switch ObjectKind(rec.Subject.Kind) {
	case KindChannel:
		if op != OpPatch && op != OpRetention && op != OpMembers {
			return nil, nil
		}
	case KindMessage:
		if op != OpPost {
			return nil, nil
		}
	default:
		return nil, nil
	}
	return []statelog.Subject{roomSubjectRow(rec.Subject.ID)}, nil
}

// Makes implements [statelog.Builder]: the room of a create, which a named one arbitrates on its name.
func (a *Applier) Makes(rec statelog.Record) ([]statelog.Subject, error) {
	if OpKind(rec.Op) != OpCreate {
		return nil, nil
	}
	record, err := Decode(rec.Payload)
	if err != nil {
		return nil, fmt.Errorf("chatlet: decode the record at %s: %w", rec.Position, err)
	}
	payload, err := DecodeMutation(record)
	if err != nil {
		return nil, err
	}
	if create, ok := payload.(ChannelCreate); ok {
		return []statelog.Subject{roomSubjectRow(create.ChannelID)}, nil
	}
	return nil, nil
}

// HoldsRow implements [statelog.Builder] for a room.
func (a *Applier) HoldsRow(ctx context.Context, tx *sql.Tx, row statelog.Subject) (bool, error) {
	var one int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM chat_channels WHERE id = ?`, row.ID).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("chatlet: read whether room %s is held: %w", row.ID, err)
	}
	return true, nil
}

func roomSubjectRow(id string) statelog.Subject {
	return statelog.Subject{Kind: string(KindChannel), ID: id}
}
