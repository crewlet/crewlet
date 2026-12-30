package engine

import (
	"testing"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/events/types"
)

// A ROOM MADE WITH NO VISIBILITY TAKES THE DEFAULT OF THE REVISION IN FORCE, both ways: the
// chat's store is built once per node, and the dashboard says the current default beside it.
//
// Mutation: read the default where the store is built, and the private room is public.
func TestANewRoomTakesTheDefaultOfTheRevisionInForce(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNodeOf(t, nativeCleanupCompany)
	rooms, ok := OperatorChatWriter(e)
	if !ok {
		t.Fatal("a Chatlet company's data node hands out no chat writer")
	}
	made := func(name string) chatlet.Kind {
		t.Helper()
		room, err := rooms.CreateChannel(t.Context(), chatlet.Actor{Handle: "ceo", Kind: chatlet.AuthorAgent,
			WrittenFor: types.ForTurn(nil)}, chatlet.NewChannel{Name: name})
		if err != nil {
			t.Fatalf("create #%s: %v", name, err)
		}
		return room.Channel.Kind
	}
	if got := made("before"); got != chatlet.KindPublic {
		t.Fatalf("a company that said nothing got a %s room, want a public one", got)
	}
	applyOK(t, e, nativeCleanupCompany+"chat: {chatlet: {default_channel_private: true}}\n")
	if got := made("private-from-now"); got != chatlet.KindPrivate {
		t.Errorf("after the company made its rooms private by default it got a %s one", got)
	}
	applyOK(t, e, nativeCleanupCompany)
	if got := made("public-again"); got != chatlet.KindPublic {
		t.Errorf("after the company took that back it got a %s room", got)
	}
}
