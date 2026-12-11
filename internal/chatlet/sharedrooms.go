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
// which are their members' alone; there is no admin arm here either. A page
// ends at [ExportPage] rows or the bytes [statelog.RowsOf] holds, and a row a
// newer build wrote is left out and counted, its cursor passing it.

// ExportPage is how many rooms or messages one export read answers.
const ExportPage = 500

// SharedRoomsPage is a page of the rooms every seat may read.
type SharedRoomsPage struct {
	Rooms []Channel
	// Next is the room id to read after next, "" once a page read none.
	Next string
	// Unreadable is how many rooms on this page a newer build wrote.
	Unreadable int
}

// SharedRooms is the rooms every seat may read after the room id after, in id
// order.
func (r *Reader) SharedRooms(ctx context.Context, after string, fresh statelog.Freshness) (SharedRoomsPage, error) {
	if fresh.Level == "" {
		return SharedRoomsPage{}, errNoLevel("a shared rooms read")
	}
	var out SharedRoomsPage
	_, err := r.log.Read(ctx, fresh.Query(ReadScope(""), true), func(tx *sql.Tx) error {
		out = SharedRoomsPage{}
		rows, err := tx.QueryContext(ctx, `SELECT id, document FROM chat_channels
			WHERE private = 0 AND id > ? ORDER BY id LIMIT ?`, after, ExportPage)
		if err != nil {
			return fmt.Errorf("chatlet: list the shared rooms: %w", err)
		}
		defer func() { _ = rows.Close() }()
		held := statelog.RowsOf(ctx)
		for rows.Next() {
			var id string
			var document []byte
			if err := rows.Scan(&id, &document); err != nil {
				return fmt.Errorf("chatlet: list the shared rooms: %w", err)
			}
			room, err := DecodeChannel(document)
			switch {
			case err != nil:
				out.Unreadable++
			// THE ONE RULE: a room is exported only where any seat may read it.
			case !Visible("company export", room, false):
			case !held.Take(len(document)):
				return rows.Err()
			default:
				out.Rooms = append(out.Rooms, room)
			}
			out.Next = id
		}
		return rows.Err()
	})
	if err != nil {
		return SharedRoomsPage{}, err
	}
	return out, nil
}

// ExportedMessage is one message as an export writes it.
type ExportedMessage struct {
	Message
	At  time.Time `json:"at"`
	Seq int64     `json:"seq"`
}

// SharedMessagesPage is a page of one shared room's messages.
type SharedMessagesPage struct {
	Messages []ExportedMessage
	// Next is the room sequence to read after next, 0 once a page read none.
	Next int64
	// Unreadable is how many messages on this page a newer build wrote.
	Unreadable int
}

// SharedRoomMessages is a shared room's messages after the room sequence
// after, oldest first, replies included and deleted ones left out. A room not
// every seat may read is [ErrForbidden].
func (r *Reader) SharedRoomMessages(ctx context.Context, roomID string, after int64,
	fresh statelog.Freshness) (SharedMessagesPage, error) {

	if fresh.Level == "" {
		return SharedMessagesPage{}, errNoLevel("a shared room's messages read")
	}
	var out SharedMessagesPage
	_, err := r.log.Read(ctx, fresh.Query(ReadScope(roomID), false), func(tx *sql.Tx) error {
		out = SharedMessagesPage{}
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
		budget := statelog.RowsOf(ctx)
		for rows.Next() {
			var document []byte
			var seq, at int64
			var deleted sql.NullInt64
			if err := rows.Scan(&document, &seq, &at, &deleted); err != nil {
				return fmt.Errorf("chatlet: read room %s's messages: %w", roomID, err)
			}
			if !deleted.Valid {
				m, err := DecodeMessage(document)
				switch {
				case err != nil:
					out.Unreadable++
				case !budget.Take(len(document)):
					return rows.Err()
				default:
					out.Messages = append(out.Messages, ExportedMessage{Message: m, At: store.DecodeTime(at), Seq: seq})
				}
			}
			out.Next = seq
		}
		return rows.Err()
	})
	if err != nil {
		return SharedMessagesPage{}, err
	}
	return out, nil
}
