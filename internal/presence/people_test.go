package presence

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/signedask"
)

// The people of every case here, by their ids in the identity directory.
var (
	danasID = uuid.MustParse("0f3c1a2e-0000-4000-8000-00000000000d")
	erinsID = uuid.MustParse("0f3c1a2e-0000-4000-8000-00000000000e")
)

// peopleNode is one node's [People] on a shared in-memory broker, and what it
// heard on the fleet's subject: every frame, its own among them.
type peopleNode struct {
	*People
	queue  *memory.Queue
	frames [][]byte
}

// startPeople starts a node of the fleet that holds ring, its clock ahead of
// the case's by ahead. Only inside a bubble: a frame has crossed once
// [synctest.Wait] returns.
func startPeople(t *testing.T, broker *memory.Broker, ring recordseal.Keyring, ahead time.Duration) *peopleNode {
	t.Helper()
	n := &peopleNode{queue: broker.Client()}
	if err := n.queue.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.queue.Stop(context.Background()) })
	if _, err := n.queue.Listen(t.Context(), topics.PeopleUsing, func(_ string, payload []byte) {
		n.frames = append(n.frames, slices.Clone(payload))
	}); err != nil {
		t.Fatal(err)
	}
	p, err := NewPeople(PeopleOptions{Queue: n.queue, Wire: peopleWireFor(t, ring),
		Now: func() time.Time { return time.Now().Add(ahead) }})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Stop(context.Background()) })
	n.People = p
	return n
}

// peopleWireFor is a test fleet node's wire, built as the engine builds one.
func peopleWireFor(t *testing.T, ring recordseal.Keyring) *PeopleWire {
	t.Helper()
	w, err := signedask.NewOneWay[PeopleFrame](PeopleChannel, ring, FrameClockAllowance)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// lastUse is when n last heard of person, by n's clock.
func (n *peopleNode) lastUse(t *testing.T, person uuid.UUID) time.Time {
	t.Helper()
	at, err := n.LastUse(person)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// SOMEBODY USING ONE NODE'S DASHBOARD IS USING IT ON EVERY NODE, at the moment
// each heard so by its own clock, and nothing durable is written to say it.
//
// Mutation: have hear stamp the frame's own instant and the node whose clock is
// forty minutes ahead dates the use by its peer's.
func TestSomebodyUsingOneNodesDashboardIsUsingItOnEveryNode(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		here := startPeople(t, broker, fleetRing, 0)
		peer := startPeople(t, broker, fleetRing, 40*time.Minute)
		time.Sleep(InUseFor)
		here.Using(danasID)
		synctest.Wait()
		used := time.Now()
		time.Sleep(3 * time.Minute)
		if got := here.lastUse(t, danasID); !got.Equal(used) {
			t.Errorf("the node serving the dashboard dates its use %v, want %v", got, used)
		}
		if got, want := peer.lastUse(t, danasID), used.Add(40*time.Minute); !got.Equal(want) {
			t.Errorf("a peer dates the use %v, want %v, when it heard of it by its own clock", got, want)
		}
		if got := peer.lastUse(t, erinsID); !got.IsZero() {
			t.Errorf("somebody nobody said anything of last used the dashboard at %v", got)
		}
		if n := len(here.queue.History()) + len(peer.queue.History()); n != 0 {
			t.Errorf("a person's use of the dashboard published %d durable events", n)
		}
	})
}

// A NODE THAT HAS JUST BEGUN TO LISTEN CANNOT SAY SOMEBODY IS AWAY: they may be
// using a peer's dashboard and not have been heard of yet.
//
// Mutation: answer from the first moment and the node that has just started
// says that dana, at a dashboard all along, never used one.
func TestANodeThatHasJustBegunToListenCannotSaySomebodyIsAway(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		here := startPeople(t, broker, fleetRing, 0)
		here.Using(danasID)
		time.Sleep(2 * time.Second)
		late := startPeople(t, broker, fleetRing, 0)
		if at, err := late.LastUse(danasID); !errors.Is(err, ErrNotHeardYet) {
			t.Fatalf("a node that has listened for no time says dana last used a dashboard at %v (%v), "+
				"want %v", at, err, ErrNotHeardYet)
		}
		for range 3 {
			time.Sleep(InUseFor / 3)
			here.Using(danasID)
		}
		synctest.Wait()
		if got := late.lastUse(t, danasID); !got.Equal(time.Now()) {
			t.Fatalf("a node that has listened for %v dates dana's last use %v, want now", InUseFor, got)
		}
	})
}

// A NODE TELLS ITS PEERS OF ONE PERSON AT MOST EVERY [tellEvery], however often
// their tabs say so, and remembers each time itself.
//
// Mutation: tell on every statement and the minute costs sixty frames; stamp
// only what is told and the node dates the last use to its last frame.
func TestANodePacesWhatItTellsOfOnePerson(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		here := startPeople(t, memory.NewBroker(), fleetRing, 0)
		for range 60 {
			here.Using(danasID)
			time.Sleep(time.Second)
		}
		synctest.Wait()
		if got, want := len(here.frames), int(time.Minute/tellEvery); got != want {
			t.Errorf("a minute of one person's use took %d frames, want %d", got, want)
		}
		if got, want := here.lastUse(t, danasID), time.Now().Add(-time.Second); !got.Equal(want) {
			t.Errorf("the last use is dated %v, want %v, when the tab last said so", got, want)
		}
	})
}

// A FRAME THE FLEET DID NOT SEAL SAYS NOTHING OF ANYBODY: it would keep them
// from being told what waits on them.
//
// Mutation: believe a frame whatever the seal answered and both forgeries put
// dana at a dashboard.
func TestAUseTheFleetDidNotSealIsNobodys(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		here := startPeople(t, memory.NewBroker(), fleetRing, 0)
		time.Sleep(InUseFor)
		f := PeopleFrame{V: frameVersion, From: "elsewhere", People: []uuid.UUID{danasID},
			Until: time.Now().Add(FrameValidity)}
		foreign, err := peopleWireFor(t, recordseal.OneKey("k1", "another fleet's key material")).Seal(f)
		if err != nil {
			t.Fatal(err)
		}
		// SEALED BY THIS FLEET FOR A ROOM: the other channel's key opens nothing here.
		room := sealedFrom(t, fleetRing, Frame{V: frameVersion, Kind: FrameState, Node: "node-b", Room: room1,
			Until: time.Now().Add(FrameValidity)})
		for name, payload := range map[string][]byte{"another fleet's": foreign, "a room's": room} {
			if err := here.queue.Broadcast(t.Context(), topics.PeopleUsing, payload); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if got := here.lastUse(t, danasID); !got.IsZero() {
				t.Errorf("%s frame says dana used a dashboard at %v", name, got)
			}
		}
	})
}

// A COPY OF A FRAME MOVES NOBODY'S LAST USE: sent again while the seal still
// holds, it would say somebody who left is still there, and what came since
// would be taken as seen. A process started again is believed at once, though
// its machine's clock went back meanwhile.
//
// Mutation: believe a frame no newer than the last from its process and the copy
// dates dana's use to now; order frames by the node instead of the process and
// the restarted peer's first frame is dropped as an old one.
func TestACopyOfAFrameMovesNobodysLastUse(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		here := startPeople(t, broker, fleetRing, 0)
		peer := startPeople(t, broker, fleetRing, 0)
		time.Sleep(InUseFor)
		peer.Using(danasID)
		synctest.Wait()
		left := time.Now()
		if len(here.frames) != 1 {
			t.Fatalf("one use took %d frames", len(here.frames))
		}
		time.Sleep(30 * time.Second)
		if err := here.queue.Broadcast(t.Context(), topics.PeopleUsing, here.frames[0]); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if got := here.lastUse(t, danasID); !got.Equal(left) {
			t.Errorf("a copy of the frame that said dana was there dates the use %v, want %v", got, left)
		}
		peer.Stop(t.Context())
		again := startPeople(t, broker, fleetRing, -time.Hour)
		again.Using(danasID)
		synctest.Wait()
		if got := here.lastUse(t, danasID); !got.Equal(time.Now()) {
			t.Errorf("a peer started again with its clock an hour back is not believed: %v", got)
		}
	})
}

// MORE PEOPLE THAN ONE FRAME NAMES ARE ALL TOLD OF, each frame after the first
// told apart from a copy of it though none took any time.
//
// Mutation: seal every frame of one round to one expiry and a peer hears of the
// first [framePeople] alone.
func TestMorePeopleThanOneFrameNamesAreAllToldOf(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		here := startPeople(t, broker, fleetRing, 0)
		peer := startPeople(t, broker, fleetRing, 0)
		time.Sleep(InUseFor)
		people := make([]uuid.UUID, 2*framePeople+1)
		for i := range people {
			people[i] = uuid.New()
			here.Using(people[i])
		}
		synctest.Wait()
		if len(peer.frames) < 3 {
			t.Fatalf("%d people took %d frames of %d", len(people), len(peer.frames), framePeople)
		}
		for i, person := range people {
			if peer.lastUse(t, person).IsZero() {
				t.Fatalf("a peer never heard of person %d of %d", i+1, len(people))
			}
		}
	})
}

// A NODE THAT STOPPED SAYS AND HEARS NOTHING MORE.
func TestANodeThatStoppedHearsNothingMore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		here := startPeople(t, broker, fleetRing, 0)
		peer := startPeople(t, broker, fleetRing, 0)
		time.Sleep(InUseFor)
		here.Stop(t.Context())
		here.Stop(t.Context())
		here.Using(erinsID)
		peer.Using(danasID)
		synctest.Wait()
		if got := here.lastUse(t, danasID); !got.IsZero() {
			t.Errorf("a stopped node heard of a peer's person at %v", got)
		}
		if got := peer.lastUse(t, erinsID); !got.IsZero() {
			t.Errorf("a stopped node told a peer of its person at %v", got)
		}
	})
}

// THE DASHBOARD SAYS IT IS IN USE WELL INSIDE THE ENGINE'S MINUTE.
//
// A person counts as using the dashboard for [InUseFor] after their tab last
// said so, and it says so at most every IN_USE_EVERY_MS. Neither side sees the
// other's number, and the drift is silent: past half of the minute, one frame
// lost between two nodes sends a notification to somebody reading the screen.
func TestTheDashboardSaysItIsInUseInsideTheEnginesMinute(t *testing.T) {
	t.Parallel()
	raw, err := clientsource.Scalar(clientsource.Tree(t), "IN_USE_EVERY_MS")
	if err != nil {
		// FAILS rather than skips: the dashboard source is committed, so a
		// missing declaration is a renamed one.
		t.Fatal(err)
	}
	ms, err := strconv.ParseInt(raw, 0, 64)
	if err != nil {
		t.Fatalf("IN_USE_EVERY_MS is %q, which is not an integer: %v", raw, err)
	}
	every := time.Duration(ms) * time.Millisecond
	if every < tellEvery {
		t.Errorf("a tab says its person is using it every %v and its node passes that on every %v, so the "+
			"fleet hears of them only every second time: change IN_USE_EVERY_MS in contract/presence.ts",
			every, tellEvery)
	}
	if 2*every >= InUseFor {
		t.Errorf("a tab says its person is using it every %v and they count as using it for %v, so one frame "+
			"lost has them told of what is in front of them: change IN_USE_EVERY_MS in contract/presence.ts",
			every, InUseFor)
	}
}
