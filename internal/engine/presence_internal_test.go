package engine

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/presence"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/signedask"
)

// presenceEngine is the slice of an engine its presence wiring reads: its id,
// its broker and the sealed channel built from the fleet keyring.
func presenceEngine(t *testing.T, broker *memory.Broker, id string) *Engine {
	t.Helper()
	q := broker.Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.Background()) })
	ring := recordseal.OneKey("k1", "the engine presence suite's key material")
	wire, err := newPresenceWire(ring)
	if err != nil {
		t.Fatal(err)
	}
	people, err := newPeopleWire(ring)
	if err != nil {
		t.Fatal(err)
	}
	return &Engine{id: id, backends: &Backends{Queue: q}, presenceWire: wire, peopleWire: people}
}

// EVERY NODE KNOWS WHO IS USING ANOTHER'S DASHBOARD, so whichever of them
// notifies people's devices leaves alone the ones who are already looking.
//
// Mutation: start only the hub of rooms, or build the channel on another ring,
// and the other node has heard of nobody.
func TestEveryNodeKnowsWhoIsUsingAnothersDashboard(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		here, peer := presenceEngine(t, broker, "node-here"), presenceEngine(t, broker, "node-peer")
		for _, e := range []*Engine{here, peer} {
			if err := e.armPresence(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { e.stopPresence(context.Background()) })
			if e.PeopleUsing() == nil {
				t.Fatal("a node with a broker does not know who is using the dashboard")
			}
		}
		time.Sleep(presence.InUseFor)
		dana := uuid.MustParse("0f3c1a2e-0000-4000-8000-00000000000d")
		here.PeopleUsing().Using(dana)
		synctest.Wait()
		if at, err := peer.PeopleUsing().LastUse(dana); err != nil || !at.Equal(time.Now()) {
			t.Fatalf("dana is using one node's dashboard and the other says they last did at %v (%v)", at, err)
		}
	})
}

// EVERY NODE WITH A BROKER RUNS A PRESENCE HUB, sealed under the fleet keyring
// and named by the node's own id, and a seat's tool call on one node puts the
// seat in a room a socket holds on another: the hubs the engine arms are the
// ones that tell each other.
func TestEveryNodeRunsAPresenceHubTheFleetHears(t *testing.T) {
	t.Parallel()
	broker := memory.NewBroker()
	seats, api := presenceEngine(t, broker, "node-seats"), presenceEngine(t, broker, "node-api")
	for _, e := range []*Engine{seats, api} {
		if err := e.armPresence(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { e.stopPresence(context.Background()) })
		if e.Presence() == nil {
			t.Fatal("a node with a broker armed no presence hub")
		}
	}
	if got := api.PresenceDomain(); got != presence.Channel {
		t.Fatalf("presence frames are sealed in %q, want %q", got, presence.Channel)
	}

	room := presence.ArtifactRoom(artifacts.IDFor("engine-presence-suite"))
	shown := make(chan presence.Member, 16)
	api.Presence().OnChange(func(c presence.Change) {
		for _, m := range c.Upsert {
			shown <- m
		}
	})
	if _, err := api.Presence().Join(room, presence.Local{Seat: "dana", Kind: iam.ActorHuman},
		func(string, presence.Roster) bool { return true }); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(10 * time.Second)
	for {
		// TOUCHED AGAIN EACH ROUND: the API node's listen is its
		// reconciler's, and a touch before it holds the listen is heard
		// by nobody until the rebroadcast.
		seats.Presence().Touch(room, presence.Agent{Seat: "agent-cto", Turn: "run-1",
			Activity: presence.Editing, Focus: presence.Focus{Collection: "review"}})
		select {
		case m := <-shown:
			if m.Seat == "agent-cto" && m.Kind == iam.ActorAgent {
				return
			}
		case <-time.After(50 * time.Millisecond):
		case <-deadline:
			t.Fatal("the seats node's agent never appeared in the API node's room")
		}
	}
}

// A NODE WITH NO BROKER RUNS NO HUB, and a node with no router hands its
// datastore tools nothing to act through.
func TestANodeWithNoBrokerRunsNoPresence(t *testing.T) {
	t.Parallel()
	e := &Engine{}
	if err := e.armPresence(t.Context()); err != nil {
		t.Fatal(err)
	}
	if e.Presence() != nil || e.PeopleUsing() != nil {
		t.Fatal("a node with no broker armed a presence hub")
	}
	if deps := ArtifactDataToolDeps(e); deps.Store != nil || deps.Turns != nil {
		t.Fatalf("a node with no router was handed datastore tool deps %+v", deps)
	}
}

// A PRESENCE FRAME SEALED ON A CLOCK AN HOUR BEHIND IS SHOWN: the wire
// newPresenceWire builds believes a frame a peer sealed until its validity and
// the two hours presence allows two nodes' clocks have passed by the hearing
// node's own ([presence.FrameClockAllowance]), so a node an hour ahead of its
// peer shows the peer's people, and one further ahead than the allowance
// refuses the frame as stale.
//
// Mutation: build the wire with no allowance, or one of an hour, and the frame
// from an hour (or nearly two) behind is refused; with one of three hours, the
// frame past the allowance is believed.
func TestAPresenceFrameSealedOnAClockAnHourBehindIsShown(t *testing.T) {
	t.Parallel()
	ring := recordseal.OneKey("k1", "the engine presence suite's key material")
	peer, err := newPresenceWire(ring)
	if err != nil {
		t.Fatal(err)
	}
	here, err := newPresenceWire(ring)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	room := presence.ArtifactRoom(artifacts.IDFor("a room told across two clocks"))
	for _, tc := range []struct {
		name   string
		behind time.Duration
		shown  bool
	}{
		{"an hour behind", time.Hour, true},
		{"a second inside the allowance", presence.FrameValidity + presence.FrameClockAllowance - time.Second, true},
		{"a second past the allowance", presence.FrameValidity + presence.FrameClockAllowance + time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// SEALED AS THE PEER SEALS, by its own clock, which reads
			// tc.behind behind this node's.
			sealed := now.Add(-tc.behind)
			frame, err := peer.Seal(presence.Frame{Kind: presence.FrameState, Node: "node-behind",
				Room: room, Upsert: []presence.Member{{Session: "dana-session", Seat: "dana",
					Kind: iam.ActorHuman, Activity: presence.Viewing, At: sealed}},
				Until: sealed.Add(presence.FrameValidity)})
			if err != nil {
				t.Fatal(err)
			}
			_, disposition, err := here.Open(frame, now)
			switch {
			case tc.shown && disposition != signedask.Admitted:
				t.Fatalf("a frame sealed on a clock %v behind opened %s (%v), want admitted: the "+
					"node hearing it believes it within the %v two clocks are allowed", tc.behind,
					disposition, err, presence.FrameClockAllowance)
			case !tc.shown && disposition != signedask.Stale:
				t.Fatalf("a frame sealed on a clock %v behind opened %s (%v), want stale: past the "+
					"%v two clocks are allowed nothing believes it", tc.behind, disposition, err,
					presence.FrameClockAllowance)
			}
		})
	}
}
