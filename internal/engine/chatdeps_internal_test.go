package engine

import (
	"testing"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/org"
)

// The chat surface's own wiring guards: unless `equip` assigns `deps.Chat`,
// every chat tool is gated off against a zero [builtin.ChatDeps] while a
// Chatlet company's seats are still woken about messages they have no tool to
// answer with, and nothing else goes red.

// roomsNode is a data node running Chatlet, with a router.
func roomsNode(t *testing.T) *Engine {
	t.Helper()
	e, _ := statelessOver(t)
	e.epoch.current.Store(onOurs(false, false, true))
	e.native.Store(&native{chat: &chatlet.Store{}, chatReader: &chatlet.Reader{}})
	return e
}

// EVERY NODE HANDS ITS SEATS THE ROUTER'S ROOMS, never its own copy: a data
// node answers them from its copy through the router while that copy serves and
// from a peer's while it does not, and a node that holds no data asks a data
// node for every one — so the seat's tools are the same tools on both.
func TestChatDepsReachTheRoomsThroughTheRouter(t *testing.T) {
	t.Parallel()
	c := &Company{Config: &config.Company{}, Org: &org.Organization{}}

	stateless, _ := statelessOver(t)
	stateless.epoch.current.Store(onOurs(false, false, true))
	stateless.remote.Store(&remoteNative{})
	for name, e := range map[string]*Engine{
		"a data node running chat": roomsNode(t),
		"a node holding no data":   stateless,
	} {
		deps := e.chatDeps(c)
		if _, routed := deps.Reader.(estate.Chat); !routed {
			t.Errorf("%s gave its seats the reader %T, want the router's — read off this "+
				"node's own copy, a copy out of service answers its seats from rows it "+
				"no longer vouches for", name, deps.Reader)
		}
		if _, routed := deps.Writer.(estate.Chat); !routed {
			t.Errorf("%s gave its seats the writer %T, want the router's — six of the "+
				"nine tools write, including every one that counts as a delivery",
				name, deps.Writer)
		}
		if _, routed := deps.Search.(estate.ChatSearch); !routed {
			t.Errorf("%s gave its seats the chat search %T, want the router's — "+
				"the serving data node resolves the viewer's rooms beside the "+
				"index it reads", name, deps.Search)
		}
		if deps.Mentions == nil {
			t.Errorf("%s: chat deps carry no mention resolver, so `@alice` in a "+
				"message would resolve to nobody and wake nobody, while the "+
				"tool's own description promises otherwise", name)
		}
		if deps.Await == nil {
			t.Errorf("%s: chat deps carry no Await, so a seat that posts and then "+
				"reads the room may not see its own message — which is exactly "+
				"how a model comes to say the same thing twice", name)
		}
		// AND NO ACTOR, which is what tells a seat's deps from the
		// operator surface's: nil attributes the write to the turn's own
		// seat, and a model that could name its author could speak as
		// anybody.
		if deps.Actor != nil {
			t.Errorf("%s: the seat surface set an Actor — a seat writes as itself, "+
				"resolved from the turn rather than from anything a model says", name)
		}
	}
}

// A NODE THAT CANNOT SERVE THE ROOMS OFFERS NOTHING, rather than tools whose
// every call is refused: the tools are OMITTED on a zero deps, which is how a
// seat is never offered a tool its company cannot serve.
func TestChatDepsAreEmptyWhereNoRoomsAreServed(t *testing.T) {
	t.Parallel()
	vendors, _ := statelessOver(t)
	vendors.epoch.current.Store(onOurs(true, true, false))
	vendors.remote.Store(&remoteNative{})
	bare := &Engine{}
	bare.epoch.current.Store(onOurs(false, false, true))
	for name, e := range map[string]*Engine{
		"no native runtime":                     bare,
		"a stateless node of a vendor-chat one": vendors,
	} {
		if got := e.chatDeps(e.Company()); got.Reader != nil || got.Writer != nil || got.Search != nil {
			t.Errorf("%s offered chat deps %+v", name, got)
		}
	}
}

// THE SEARCH FOLLOWS THE COMPANY'S CHAT, NOT THIS NODE'S INDEX: the index read
// is the serving data node's, beside the rooms it resolves the viewer's set
// from ([estate.ChatQuery]), so a node holding no data offers the operator
// surface the search too. A company whose chat is a vendor's has nothing to
// search.
func TestChatSearchFollowsTheCompanysChat(t *testing.T) {
	t.Parallel()
	stateless, _ := statelessOver(t)
	stateless.epoch.current.Store(onOurs(false, false, true))
	stateless.remote.Store(&remoteNative{})
	for name, e := range map[string]*Engine{
		"a data node running chat": roomsNode(t),
		"a node holding no data":   stateless,
	} {
		if _, ok := OperatorChatSearch(e); !ok {
			t.Errorf("%s offered its operator surface no chat search, though the "+
				"company's chat is the engine's own", name)
		}
	}
	vendors, _ := statelessOver(t)
	vendors.epoch.current.Store(onOurs(true, false, false))
	vendors.remote.Store(&remoteNative{})
	if _, ok := OperatorChatSearch(vendors); ok {
		t.Error("a company whose chat is a vendor's was offered a Chatlet search")
	}
}
