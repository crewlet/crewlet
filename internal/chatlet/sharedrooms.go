package chatlet

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// The company export's reads (internal/companyexport): the rooms every seat
// of the company may read by [Visible] whoever it is, public and unit rooms,
// and their messages. Never a private room, a group or a direct conversation,
// which are their members' alone; there is no admin arm here either.

// ExportPage is how many rooms or messages one export read answers.
const ExportPage = 500

// SharedRooms is the rooms every seat may read after the room id after, in id
// order, at most [ExportPage], with the id to read after next ("" at the end).
func (r *Reader) SharedRooms(ctx context.Context, after string, fresh statelog.Freshness) ([]Channel, string, error) {
	if fresh.Level == "" {
		return nil, "", errNoLevel("a shared rooms read")
	}
	var out []Channel
	var next string
	_, err := r.log.Read(ctx, fresh.Query(ReadScope(""), true), func(tx *sql.Tx) error {
		out, next = nil, ""
		rows, err := tx.QueryContext(ctx, `SELECT id, document FROM chat_channels
			WHERE private = 0 AND id > ? ORDER BY id LIMIT ?`, after, ExportPage)
		if err != nil {
			return fmt.Errorf("chatlet: list the shared rooms: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id string
			var document []byte
			if err := rows.Scan(&id, &document); err != nil {
				return fmt.Errorf("chatlet: list the shared rooms: %w", err)
			}
			next = id
			room, err := DecodeChannel(document)
			if err != nil {
				return fmt.Errorf("chatlet: decode room %s: %w", id, err)
			}
			// THE ONE RULE: a room is exported only where any seat may read it.
			if Visible("company export", room, false) {
				out = append(out, room)
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, "", err
	}
	return out, next, nil
}

// ExportedMessage is one message as an export writes it.
type ExportedMessage struct {
	Message
	At  time.Time `json:"at"`
	Seq int64     `json:"seq"`
}

// SharedRoomMessages is a shared room's messages after the room sequence
// after, oldest first, replies included and deleted ones left out, at most
// [ExportPage], with the sequence to read after next (0 at the end). A room
// not every seat may read is [ErrForbidden].
func (r *Reader) SharedRoomMessages(ctx context.Context, roomID string, after int64,
	fresh statelog.Freshness) ([]ExportedMessage, int64, error) {

	if fresh.Level == "" {
		return nil, 0, errNoLevel("a shared room's messages read")
	}
	var out []ExportedMessage
	var next int64
	_, err := r.log.Read(ctx, fresh.Query(ReadScope(roomID), false), func(tx *sql.Tx) error {
		out, next = nil, 0
		room, held, err := readChannel(ctx, tx, roomID)
		switch {
		case err != nil:
			return err
		case !held || !Visible("company export", room, false):
			return fmt.Errorf("%w: room %s is not one every seat may read", ErrForbidden, roomID)
		}
		rows, err := tx.QueryContext(ctx, `SELECT document, channel_seq, created_at, deleted_at
			FROM chat_messages WHERE channel_id = ? AND event = '' AND channel_seq > ?
			ORDER BY channel_seq LIMIT ?`, roomID, after, ExportPage)
		if err != nil {
			return fmt.Errorf("chatlet: read room %s's messages: %w", roomID, err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var document []byte
			var seq, at int64
			var deleted sql.NullInt64
			if err := rows.Scan(&document, &seq, &at, &deleted); err != nil {
				return fmt.Errorf("chatlet: read room %s's messages: %w", roomID, err)
			}
			next = seq
			if deleted.Valid {
				continue
			}
			m, err := DecodeMessage(document)
			if err != nil {
				return fmt.Errorf("chatlet: decode a message of room %s: %w", roomID, err)
			}
			out = append(out, ExportedMessage{Message: m, At: store.DecodeTime(at), Seq: seq})
		}
		return rows.Err()
	})
	if err != nil {
		return nil, 0, err
	}
	return out, next, nil
}
