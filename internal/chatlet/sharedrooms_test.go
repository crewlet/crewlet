package chatlet_test

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/statelog"
)

// AN EXPORT READS ONLY THE ROOMS EVERY SEAT MAY READ: public and unit rooms
// and their messages, oldest first, and never a private room, a group or a
// direct conversation, whose messages stay their members' alone.
//
// Mutation: drop the private filter, and the private room's message is
// exported.
func TestAnExportReadsOnlyTheRoomsEverySeatMayRead(t *testing.T) {
	t.Parallel()
	h := newReadHarness(t)
	h.apply(readCreateRoom("room-open", "open", chatlet.KindPublic, "ada", "bob"))
	h.apply(readCreateRoom("room-unit", "unit", chatlet.KindUnit, "bob"))
	h.apply(readCreateRoom("room-shut", "shut", chatlet.KindPrivate, "bob"))
	h.apply(readPost("room-open", "msg-1", "bob", "first"))
	h.apply(readPost("room-open", "msg-2", "ada", "second"))
	h.apply(readPost("room-shut", "msg-secret", "bob", "only for members"))
	reader := h.reader()

	page, err := reader.SharedRooms(t.Context(), "", h.session())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range page.Rooms {
		ids = append(ids, r.ID)
	}
	if len(ids) != 2 || ids[0] != "room-open" || ids[1] != "room-unit" || page.Next != "room-unit" {
		t.Fatalf("the shared rooms are %v (next %q); want the public and the unit room", ids, page.Next)
	}
	if more, err := reader.SharedRooms(t.Context(), page.Next, h.session()); err != nil || len(more.Rooms) != 0 ||
		more.Next != "" {
		t.Errorf("after the last room: %+v, %v", more, err)
	}
	messages, err := reader.SharedRoomMessages(t.Context(), "room-open", 0, h.session())
	if err != nil || len(messages.Messages) != 2 || messages.Messages[0].Body != "first" ||
		messages.Messages[1].Body != "second" {
		t.Fatalf("the open room's messages = %+v, %v; want both, oldest first", messages, err)
	}
	if _, err := reader.SharedRoomMessages(t.Context(), "room-shut", 0, h.session()); !errors.Is(err, chatlet.ErrForbidden) {
		t.Errorf("a private room's messages were read: %v", err)
	}
}

// AN EXPORT'S READS NAME THEIR LEVEL: the export resolves its own, and a
// default chosen here would be chosen for every caller at once. The refusal
// is this package's, saying what the caller must do, not the log's.
//
// Mutation: drop either read's level check, and its refusal is the log's.
func TestAnExportReadRefusesAnAbsentFreshness(t *testing.T) {
	t.Parallel()
	h := newReadHarness(t)
	h.apply(readCreateRoom("room-open", "open", chatlet.KindPublic, "ada"))
	reader := h.reader()

	if _, err := reader.SharedRooms(t.Context(), "", statelog.Freshness{}); err == nil ||
		!strings.Contains(err.Error(), "names no read level") {
		t.Errorf("a shared rooms read naming no read level answered %v", err)
	}
	if _, err := reader.SharedRoomMessages(t.Context(), "room-open", 0, statelog.Freshness{}); err == nil ||
		!strings.Contains(err.Error(), "names no read level") {
		t.Errorf("a shared room's messages read naming no read level answered %v", err)
	}
}

// A ROW A NEWER BUILD WROTE IS LEFT OUT AND COUNTED, and the cursor passes
// it: one room or message this build cannot decode must not fail the export
// of every other.
//
// Mutation: return the decode error again, and both reads fail.
func TestAnExportCountsWhatANewerBuildWroteAndReadsOn(t *testing.T) {
	t.Parallel()
	h := newReadHarness(t)
	h.apply(readCreateRoom("room-a", "a", chatlet.KindPublic, "ada"))
	h.apply(readCreateRoom("room-b", "b", chatlet.KindPublic, "ada"))
	h.apply(readCreateRoom("room-c", "c", chatlet.KindPublic, "ada"))
	for i := 1; i <= 3; i++ {
		h.apply(readPost("room-a", fmt.Sprintf("msg-%d", i), "ada", fmt.Sprintf("message %d", i)))
	}
	if err := h.db.Tx(t.Context(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(t.Context(), `UPDATE chat_channels SET document = ? WHERE id = 'room-b'`,
			[]byte(`{"v":999,"id":"room-b"}`)); err != nil {
			return err
		}
		_, err := tx.ExecContext(t.Context(), `UPDATE chat_messages SET document = ? WHERE id = 'msg-2'`,
			[]byte(`{"v":999,"id":"msg-2"}`))
		return err
	}); err != nil {
		t.Fatalf("plant a newer build's room and message: %v", err)
	}
	reader := h.reader()

	rooms, err := reader.SharedRooms(t.Context(), "", h.session())
	if err != nil {
		t.Fatalf("the rooms read failed on a newer build's room: %v", err)
	}
	if len(rooms.Rooms) != 2 || rooms.Rooms[1].ID != "room-c" || rooms.Unreadable != 1 || rooms.Next != "room-c" {
		t.Errorf("the rooms page is %+v; want room-a and room-c, the other counted", rooms)
	}
	messages, err := reader.SharedRoomMessages(t.Context(), "room-a", 0, h.session())
	if err != nil {
		t.Fatalf("the messages read failed on a newer build's message: %v", err)
	}
	if len(messages.Messages) != 2 || messages.Messages[1].ID != "msg-3" || messages.Unreadable != 1 {
		t.Errorf("the messages page is %+v; want msg-1 and msg-3, the other counted", messages)
	}
}
