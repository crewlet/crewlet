package chatlet_test

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/chatlet"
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

	rooms, next, err := reader.SharedRooms(t.Context(), "", h.session())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range rooms {
		ids = append(ids, r.ID)
	}
	if len(ids) != 2 || ids[0] != "room-open" || ids[1] != "room-unit" || next != "room-unit" {
		t.Fatalf("the shared rooms are %v (next %q); want the public and the unit room", ids, next)
	}
	if more, _, err := reader.SharedRooms(t.Context(), next, h.session()); err != nil || len(more) != 0 {
		t.Errorf("after the last room: %v, %v", more, err)
	}
	messages, _, err := reader.SharedRoomMessages(t.Context(), "room-open", 0, h.session())
	if err != nil || len(messages) != 2 || messages[0].Body != "first" || messages[1].Body != "second" {
		t.Fatalf("the open room's messages = %+v, %v; want both, oldest first", messages, err)
	}
	if _, _, err := reader.SharedRoomMessages(t.Context(), "room-shut", 0, h.session()); !errors.Is(err, chatlet.ErrForbidden) {
		t.Errorf("a private room's messages were read: %v", err)
	}
}
