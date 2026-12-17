package screen

import (
	"cmp"
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/signedask"
)

// What a hub broadcasts while watched: its newest view and frame, sealed one
// way and numbered as sent, nothing while nobody watches, and `closed` once
// when it closes watched, its publisher's close included.

// startedClient is a started client of broker, stopped as t ends.
func startedClient(t *testing.T, broker *memory.Broker) *memory.Queue {
	t.Helper()
	q := broker.Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	return q
}

// air is what a follower's node would hear on one job's live subject: every
// message opened as a follower opens it, in order, and how many it refused.
type air struct {
	q       *memory.Queue
	mu      sync.Mutex
	heard   []liveMessage
	refused []signedask.Disposition
}

// listenTo listens on launch's live subject from a client of broker of its own.
func listenTo(t *testing.T, broker *memory.Broker, launch string) *air {
	t.Helper()
	a := &air{q: startedClient(t, broker)}
	unsub, err := a.q.Listen(t.Context(), topics.BrowserLive(uuid.MustParse(launch)), func(_ string, payload []byte) {
		m, disposition, err := suiteWires().frames.Open(payload, time.Now())
		a.mu.Lock()
		defer a.mu.Unlock()
		if err != nil {
			a.refused = append(a.refused, disposition)
			return
		}
		a.heard = append(a.heard, m)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unsub(context.WithoutCancel(t.Context())) })
	return a
}

// all is everything heard, once every goroutine of the bubble is idle and the
// listener has handled every broadcast handed to it.
func (a *air) all(t *testing.T) []liveMessage {
	t.Helper()
	synctest.Wait()
	if err := a.q.ListenBarrier(t.Context()); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.refused) > 0 {
		t.Errorf("the listener refused %d messages the hub sealed: %v", len(a.refused), a.refused)
	}
	return slices.Clone(a.heard)
}

// gate is a broker whose broadcasts wait while it is shut and then pass on: a
// broker that lags behind what its node sends.
type gate struct {
	next   Broadcaster
	opened chan struct{}
	once   sync.Once
}

// shut is a shut gate before next. Built inside the case's bubble, so a
// broadcast waiting at it is one the bubble waits on.
func shut(next Broadcaster) *gate { return &gate{next: next, opened: make(chan struct{})} }

func (g *gate) open() { g.once.Do(func() { close(g.opened) }) }

func (g *gate) Broadcast(ctx context.Context, subject string, payload []byte) error {
	<-g.opened
	return g.next.Broadcast(ctx, subject, payload)
}

// kinds is each message's kind and number, for a failure to show.
func kinds(heard []liveMessage) string {
	out := ""
	for _, m := range heard {
		out += fmt.Sprintf(" %s#%d", m.Kind, m.N)
	}
	return out
}

// NOTHING IS BROADCAST WHILE NOBODY WATCHES: a state, a check-in and a frame
// posted to a hub no lease names reach no listener, and the first lease brings
// the view, which is how the listener is known to hear at all.
//
// Mutation: send the view's every change whether or not anybody watches, and
// the unwatched state is heard.
func TestNothingIsBroadcastWhileNobodyWatches(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		heard := listenTo(t, broker, job)
		h := newHubOn(t, job, NewLimits(nil), newPublisher(t, startedClient(t, broker)))
		boot := bootOf(3)
		if err := h.State(t.Context(), readOf(stateOf(boot, 1))); err != nil {
			t.Fatal(err)
		}
		if err := h.Checkin(t.Context(), readOf(checkinOf(job, true, 1))); err != nil {
			t.Fatal(err)
		}
		if err := post(t, h, boot, 1); err != nil {
			t.Fatal(err)
		}
		if got := heard.all(t); len(got) > 0 {
			t.Fatalf("a hub nobody watches broadcast%s", kinds(got))
		}
		if err := h.Watch("node-a", nextOrder(), nil, 0); err != nil {
			t.Fatal(err)
		}
		if got := heard.all(t); len(got) != 1 || got[0].Kind != liveView || got[0].View.Rev != 1 {
			t.Errorf("the first lease brought%s, want the view of rev 1", kinds(got))
		}
	})
}

// A WATCHED HUB BROADCASTS ITS NEWEST, SEALED AND NUMBERED AS SENT: each
// message opens under the frame channel and names the hub and the launch
// inside the seal; while the broker lags the hub keeps only its newest frame,
// and the numbers run from one with no gap where it replaced one unsent, so a
// follower reads a gap as a message lost.
//
// Mutation: number a frame as the hub takes it from the box, and the frame
// sent after two replaced ones skips their numbers.
func TestAWatchedHubBroadcastsItsNewestSealedAndNumberedAtSend(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		heard := listenTo(t, broker, job)
		lag := shut(startedClient(t, broker))
		h := newHubOn(t, job, NewLimits(nil), newPublisher(t, lag))
		if err := h.Watch("node-a", nextOrder(), nil, 0); err != nil {
			t.Fatal(err)
		}
		boot := bootOf(5)
		for seq := range int64(3) {
			if err := post(t, h, boot, seq+1); err != nil {
				t.Fatal(err)
			}
		}
		lag.open()
		got := heard.all(t)
		if len(got) != 2 || got[0].Kind != liveView || got[1].Kind != liveFrame {
			t.Fatalf("the hub broadcast%s, want its view, then its newest frame", kinds(got))
		}
		for i, m := range got {
			if m.N != int64(i+1) || m.Hub != h.ID() || m.LaunchID != uuid.MustParse(job) || m.V != FleetWireVersion {
				t.Errorf("message %d is #%d of hub %s for launch %s, version %d; want #%d of %s for %s, "+
					"version %d", i, m.N, m.Hub, m.LaunchID, m.V, i+1, h.ID(), job, FleetWireVersion)
			}
		}
		if f := got[1].Frame; f == nil || f.Meta.Seq != 3 || f.Meta.Boot != boot || len(f.JPEG) != len(shot()) {
			t.Errorf("the frame broadcast is %+v, want frame 3 of boot %s whole", f, boot)
		}
	})
}

// A FRAME SENT FOR ONE REPLACED UNSENT LISTS ITS BATCHES TOO: of three frames
// posted while the broker lags, tagged with batch 3, untagged and tagged with
// batch 5, the one sent lists both, at its own box_ms, so a batch shown late
// is measured as late as it was shown; the frame after it, the last one sent,
// lists its own alone.
//
// Mutations, each red: keep the unsent frame's batches from the next; take in
// those of a frame already sent.
func TestAFrameSentForOneReplacedUnsentListsItsBatchesToo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		heard := listenTo(t, broker, job)
		lag := shut(startedClient(t, broker))
		h := newHubOn(t, job, NewLimits(nil), newPublisher(t, lag))
		if err := h.Watch("node-a", nextOrder(), nil, 0); err != nil {
			t.Fatal(err)
		}
		boot := bootOf(7)
		tag := func(box int64, seqs ...int64) *browser.BatchTag {
			return &browser.BatchTag{Epoch: 2, Seqs: seqs, BoxMS: box}
		}
		for i, tagged := range []*browser.BatchTag{tag(90, 3), nil, tag(40, 5)} {
			if err := postTagged(t, h, boot, int64(i+1), tagged); err != nil {
				t.Fatal(err)
			}
		}
		// sent is the tag of each frame broadcast, the zero one for none.
		sent := func() (tags []browser.BatchTag) {
			t.Helper()
			for _, m := range heard.all(t) {
				if m.Kind == liveFrame {
					tags = append(tags, *cmp.Or(m.Frame.Meta.Batch, &browser.BatchTag{}))
				}
			}
			return tags
		}
		lag.open()
		want := []browser.BatchTag{*tag(40, 3, 5)}
		if got := sent(); !reflect.DeepEqual(got, want) {
			t.Fatalf("of three frames posted while the broker lagged the hub broadcast frames tagged %+v, want one "+
				"tagged %+v", got, want)
		}
		if err := postTagged(t, h, boot, 4, tag(30, 6)); err != nil {
			t.Fatal(err)
		}
		want = append(want, *tag(30, 6))
		if got := sent(); !reflect.DeepEqual(got, want) {
			t.Errorf("a frame after it, nothing unsent before, had the hub broadcast frames tagged %+v, want %+v", got,
				want)
		}
	})
}

// A SLOW BROKER DROPS FRAMES RATHER THAN HOLDING THE POST: with every broadcast
// held, a box posting at its watched pace is answered at once, post after post,
// and once the broker moves only the newest frame is sent.
//
// Mutation: broadcast inside Frame, and the first post waits on the broker for
// as long as it lags, which leaves the bubble's every goroutine waiting.
func TestASlowBrokerDropsFramesRatherThanHoldingThePost(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		heard := listenTo(t, broker, job)
		lag := shut(startedClient(t, broker))
		h := newHubOn(t, job, NewLimits(nil), newPublisher(t, lag))
		if err := h.Watch("node-a", nextOrder(), nil, 0); err != nil {
			t.Fatal(err)
		}
		boot := bootOf(6)
		for seq := range int64(10) {
			time.Sleep(time.Second / 2)
			begun := time.Now()
			if err := post(t, h, boot, seq+1); err != nil {
				t.Fatalf("frame %d: %v", seq+1, err)
			}
			if took := time.Since(begun); took > 0 {
				t.Errorf("frame %d was answered %s after it was posted, with the broker lagging", seq+1, took)
			}
		}
		lag.open()
		got := heard.all(t)
		if len(got) != 2 || got[1].Kind != liveFrame || got[1].Frame.Meta.Seq != 10 {
			t.Errorf("once the broker moved the hub broadcast%s, want its view, then frame 10 alone", kinds(got))
		}
	})
}

// A HUB CLOSED WHILE WATCHED SAYS SO ONCE, numbered after what it sent, so its
// followers ask again as soon as their pace allows; a hub nobody watches
// closes in silence.
//
// Mutation: drop the hub's `closed`, and the watched hub's followers hear
// nothing of it.
func TestAHubClosedWhileWatchedSaysSoOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		watchedAir, quietAir := listenTo(t, broker, job), listenTo(t, broker, otherJob)
		p := newPublisher(t, startedClient(t, broker))
		watched, quiet := newHubOn(t, job, NewLimits(nil), p), newHubOn(t, otherJob, NewLimits(nil), p)
		if err := watched.Watch("node-a", nextOrder(), nil, 0); err != nil {
			t.Fatal(err)
		}
		before := len(watchedAir.all(t))
		watched.Close(false)
		quiet.Close(false)
		watched.Close(false)
		got := watchedAir.all(t)[before:]
		if len(got) != 1 || got[0].Kind != liveClosed || got[0].N != int64(before+1) || got[0].Hub != watched.ID() {
			t.Errorf("the watched hub's close broadcast%s, want one closed #%d of its own", kinds(got), before+1)
		}
		if got := quietAir.all(t); len(got) > 0 {
			t.Errorf("a hub nobody watched broadcast%s as it closed", kinds(got))
		}
	})
}

// A HUB CLOSED AS ITS PUBLISHER CLOSES STILL SAYS SO: a node's teardown
// releases its seats, closing their hubs, and closes the publisher right
// after, while a sender may not yet have sent the `closed` its hub handed it.
// Here the sender is held inside a broadcast by a broker that lags; the hub
// closes, the publisher's close begins while the sender is still held, and
// once the broker moves a listener has heard the `closed`, and the close has
// returned with every sender gone. The bubble holds the order on every run.
//
// Mutations, each red: have Close cancel the senders and wait for them
// without sending what they hold; have it cancel and wait before it gathers
// what they hold.
func TestAHubClosedAsItsPublisherClosesStillSaysSo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		heard := listenTo(t, broker, job)
		lag := shut(startedClient(t, broker))
		p, err := NewPublisher(PublisherOptions{Broker: lag, Wires: suiteWires()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			lag.open()
			p.Close(context.WithoutCancel(t.Context()))
		})
		h := newHubOn(t, job, NewLimits(nil), p)
		if err := h.Watch("node-a", nextOrder(), nil, 0); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		h.Close(false)
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			p.Close(t.Context())
		}()
		synctest.Wait()
		lag.open()
		<-closed
		got := heard.all(t)
		closes := slices.DeleteFunc(slices.Clone(got), func(m liveMessage) bool { return m.Kind != liveClosed })
		if len(closes) != 1 || closes[0].Hub != h.ID() || closes[0].N != 2 {
			t.Fatalf("the teardown broadcast%s, want the hub's one closed #2 beside the view its sender held",
				kinds(got))
		}
		p.mu.Lock()
		left := len(p.senders)
		p.mu.Unlock()
		if left > 0 {
			t.Errorf("the publisher closed with %d senders left", left)
		}
	})
}

// THE HUB SAYS ITS RELAY IS SILENT THIRTY SECONDS AFTER IT LAST HEARD IT: a
// relay that polls and posts nothing is heard, so the view of a hub watched
// and renewed stays ready; at RelaySilent past its last poll the view says
// helper_silent and is broadcast; its next poll makes it ready again,
// broadcast as well. A hub never heard counts from its start.
//
// Mutation: count the relay heard on its frames alone, and the polling relay
// reads as silent thirty seconds after the hub started.
func TestTheHubSaysItsRelayIsSilentThirtySecondsAfterItLastHeardIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		heard := listenTo(t, broker, job)
		h := newHubOn(t, job, NewLimits(nil), newPublisher(t, startedClient(t, broker)))
		poll := func() {
			t.Helper()
			if _, _, err := h.Poll(t.Context(), browser.PollQuery{}); err != nil {
				t.Fatal(err)
			}
		}
		renew := func() {
			t.Helper()
			if err := h.Watch("node-a", nextOrder(), nil, 0); err != nil {
				t.Fatal(err)
			}
		}
		outcomes := func() []ViewOutcome {
			var out []ViewOutcome
			for _, m := range heard.all(t) {
				if m.Kind == liveView {
					out = append(out, m.View.Outcome)
				}
			}
			return out
		}
		renew()
		time.Sleep(10 * time.Second)
		renew()
		time.Sleep(10 * time.Second)
		poll()
		for range 2 {
			renew()
			time.Sleep(10 * time.Second)
		}
		renew()
		time.Sleep(RelaySilent - 21*time.Second)
		if got := outcomes(); !slices.Equal(got, []ViewOutcome{OutcomeReady}) {
			t.Fatalf("a second before its relay's silence, %s after its last poll, the hub's views said %v, "+
				"want ready alone", RelaySilent-time.Second, got)
		}
		time.Sleep(time.Second)
		if got := outcomes(); !slices.Equal(got, []ViewOutcome{OutcomeReady, OutcomeHelperSilent}) {
			t.Fatalf("at its relay's silence the hub's views said %v, want ready then helper_silent", got)
		}
		poll()
		want := []ViewOutcome{OutcomeReady, OutcomeHelperSilent, OutcomeReady}
		if got := outcomes(); !slices.Equal(got, want) {
			t.Fatalf("after the relay's next poll the hub's views said %v, want %v", got, want)
		}

		never := newHub(t, otherJob, NewLimits(nil))
		time.Sleep(RelaySilent - time.Second)
		if got := viewOf(never).Outcome; got != OutcomeReady {
			t.Errorf("a hub never heard says %s a second before RelaySilent from its start, want ready", got)
		}
		time.Sleep(time.Second)
		if got := viewOf(never).Outcome; got != OutcomeHelperSilent {
			t.Errorf("a hub never heard says %s at RelaySilent from its start, want helper_silent", got)
		}
	})
}

// viewOf is h's view as it stands.
func viewOf(h *Hub) View {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.viewLocked(time.Now())
}

// A PERSON IS LISTED ONCE, AND A VIEW LISTS AT MOST SIXTY-FOUR: one person
// watching from two nodes is one watcher, under the name the newest renewal
// gave; seventy people across two nodes are sixty-four named, sorted by name,
// and six counted, with what each lease counts but does not name added.
//
// Mutations, each red: list a node's people per node, and the person on two
// nodes is listed twice; ignore a lease's count, and the view counts six.
func TestAPersonIsListedOnceAndAViewListsAtMostSixtyFour(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHub(t, job, NewLimits(nil))
		jane := Watcher{Person: uuid.New(), Name: "jane"}
		if err := h.Watch("node-a", nextOrder(), []Watcher{jane}, 0); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		renamed := Watcher{Person: jane.Person, Name: "jane-founder"}
		if err := h.Watch("node-b", nextOrder(), []Watcher{renamed}, 0); err != nil {
			t.Fatal(err)
		}
		if v := viewOf(h); !slices.Equal(v.Watchers, []Watcher{renamed}) || v.WatchersMore != 0 {
			t.Errorf("one person on two nodes is listed %+v and %d more, want once as renamed", v.Watchers,
				v.WatchersMore)
		}
		var a, b []Watcher
		for i := range 70 {
			w := Watcher{Person: uuid.New(), Name: fmt.Sprintf("person-%02d", i)}
			if i%2 == 0 {
				a = append(a, w)
			} else {
				b = append(b, w)
			}
		}
		if err := h.Watch("node-a", nextOrder(), a, 3); err != nil {
			t.Fatal(err)
		}
		if err := h.Watch("node-b", nextOrder(), b, 2); err != nil {
			t.Fatal(err)
		}
		v := viewOf(h)
		if len(v.Watchers) != MaxViewWatchers || v.WatchersMore != 6+3+2 {
			t.Fatalf("seventy people with five more counted are viewed as %d named and %d more, want %d and %d",
				len(v.Watchers), v.WatchersMore, MaxViewWatchers, 6+3+2)
		}
		for i, w := range v.Watchers {
			if want := fmt.Sprintf("person-%02d", i); w.Name != want {
				t.Fatalf("watcher %d is %q, want %q: the view lists the first by name", i, w.Name, want)
			}
		}
	})
}

// A RENEWAL NAMING OTHER PEOPLE IS BROADCAST AS A NEW VIEW: a listener following
// a watched hub hears nothing for a renewal naming the people it named, and,
// once a second node's watch names another person, a view naming both,
// numbered after the last message it heard, so a node whose people were not in
// the view yet is shown them without asking.
//
// Mutation: compare views without their watchers, and the second person is
// never broadcast.
func TestARenewalNamingOtherPeopleIsBroadcastAsANewView(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		heard := listenTo(t, broker, job)
		h := newHubOn(t, job, NewLimits(nil), newPublisher(t, startedClient(t, broker)))
		jane := Watcher{Person: uuid.New(), Name: "jane"}
		kim := Watcher{Person: uuid.New(), Name: "kim"}
		if err := h.Watch("node-a", nextOrder(), []Watcher{jane}, 0); err != nil {
			t.Fatal(err)
		}
		first := heard.all(t)
		if len(first) != 1 || first[0].Kind != liveView {
			t.Fatalf("the first lease brought%s, want its view", kinds(first))
		}
		if err := h.Watch("node-a", nextOrder(), []Watcher{jane}, 0); err != nil {
			t.Fatal(err)
		}
		if got := heard.all(t); len(got) != 1 {
			t.Errorf("a renewal naming the same people broadcast%s", kinds(got[1:]))
		}
		if err := h.Watch("node-b", nextOrder(), []Watcher{kim}, 0); err != nil {
			t.Fatal(err)
		}
		got := heard.all(t)
		if len(got) != 2 || got[1].Kind != liveView || got[1].N != first[0].N+1 ||
			!slices.Equal(got[1].View.Watchers, []Watcher{jane, kim}) {
			t.Fatalf("a second node's watch naming kim brought%s, want view #%d naming jane and kim",
				kinds(got[1:]), first[0].N+1)
		}
	})
}

// A NODE PAST THE WATCH BOUND TAKES THE LEASE NEAREST ITS LAPSE: sixty-four
// nodes watching, a sixty-fifth's watch replaces the lease renewed longest ago
// rather than being refused, so its people are listed and the screen stays on,
// and a renewal of a lease held at the bound replaces none.
//
// Mutation: refuse the sixty-fifth node, and its people are never listed.
func TestANodePastTheWatchBoundTakesTheLeaseNearestItsLapse(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHub(t, job, NewLimits(nil))
		watcherOf := func(n int) Watcher {
			return Watcher{Person: uuid.NewSHA1(uuid.NameSpaceOID, []byte{byte(n)}), Name: fmt.Sprintf("node-%02d", n)}
		}
		for n := range MaxWatchNodes {
			if err := h.Watch(fmt.Sprintf("node-%02d", n), nextOrder(), []Watcher{watcherOf(n)}, 0); err != nil {
				t.Fatalf("node %d's lease: %v", n, err)
			}
			time.Sleep(time.Millisecond)
		}
		level := func() int {
			answer, err := h.Answer(browser.PollQuery{})
			if err != nil {
				t.Fatal(err)
			}
			return answer.Level
		}
		on := level()
		if err := h.Watch("node-01", nextOrder(), []Watcher{watcherOf(1)}, 0); err != nil {
			t.Fatalf("a renewal at the bound: %v", err)
		}
		if err := h.Watch("node-past", nextOrder(), []Watcher{watcherOf(MaxWatchNodes)}, 0); err != nil {
			t.Fatalf("a sixty-fifth node's watch: %v, want it taken", err)
		}
		names := map[string]bool{}
		for _, w := range viewOf(h).Watchers {
			names[w.Name] = true
		}
		switch {
		case !names[watcherOf(MaxWatchNodes).Name]:
			t.Errorf("the sixty-fifth node's person is not listed: %v", names)
		case names[watcherOf(0).Name]:
			t.Errorf("the lease nearest its lapse, node-00's, was kept: %v", names)
		case !names[watcherOf(1).Name]:
			t.Errorf("node-01, renewed at the bound, lost its lease: %v", names)
		case level() != on:
			t.Errorf("the hub's level moved from %d to %d: replacing a lease turned the screen off", on, level())
		}
	})
}
