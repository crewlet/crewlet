package screen

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/httprelay"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
)

// A viewer's node following a watched job: one follower for every stream of
// it, which takes only the hub its newest reply named and only what is newer,
// ends a stream only on the run's record, and bounds a person's streams.

// recordsOf is a stand-in for the fleet's run records: one record, or an
// error, counting its reads.
type recordsOf struct {
	mu    sync.Mutex
	run   sandbox.PendingRun
	found bool
	err   error
	reads int
}

func (r *recordsOf) Get(context.Context, string) (sandbox.PendingRun, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads++
	return r.run, r.found, r.err
}

// set makes the record run, found or not, or an error.
func (r *recordsOf) set(run sandbox.PendingRun, found bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.run, r.found, r.err = run, found, err
}

// read is the record as a decision would have read it, and how often it was.
func (r *recordsOf) read() (sandbox.PendingRun, bool, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.run, r.found, r.reads
}

// listens is a viewer's client of the broker counting the subscriptions made
// on it and the asks it was handed.
type listens struct {
	*memory.Queue
	mu   sync.Mutex
	n    int
	asks int
}

func (l *listens) Listen(ctx context.Context, pattern string, h queue.ListenFunc) (queue.Unsubscribe, error) {
	l.mu.Lock()
	l.n++
	l.mu.Unlock()
	return l.Queue.Listen(ctx, pattern, h)
}

func (l *listens) AskEach(ctx context.Context, subject string, request []byte, each func(reply []byte) bool) error {
	l.mu.Lock()
	l.asks++
	l.mu.Unlock()
	return l.Queue.AskEach(ctx, subject, request, each)
}

func (l *listens) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.n
}

// asked is how many asks the client was handed.
func (l *listens) asked() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.asks
}

// viewer is node viewAsker's followers on a client of broker, over the seat's
// leases and the run's records, closed as t ends.
type viewer struct {
	f       *Followers
	q       *listens
	records *recordsOf
}

func newViewer(t *testing.T, broker *memory.Broker, leases *seatLease, records *recordsOf) *viewer {
	t.Helper()
	q := &listens{Queue: startedClient(t, broker)}
	f, err := NewFollowers(t.Context(), FleetOptions{Node: viewAsker, Broker: q, Leases: leases, Wires: suiteWires(),
		Records: records})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close(context.WithoutCancel(t.Context())) })
	return &viewer{f: f, q: q, records: records}
}

// watch opens person's stream of the cases' job under name, from the record
// as the decision read it, admitted and then watched, closed as t ends.
func (v *viewer) watch(t *testing.T, person uuid.UUID, name string) *Stream {
	t.Helper()
	return v.watchTaking(t, person, name, false)
}

// watchTaking is [viewer.watch] of a person whose take the API admits, or
// does not.
func (v *viewer) watchTaking(t *testing.T, person uuid.UUID, name string, take bool) *Stream {
	t.Helper()
	run, found, _ := v.records.read()
	admitted, err := v.f.Admit(WatchSpec{Run: run, Found: found, LaunchID: uuid.MustParse(job),
		Session: uuid.New(), Person: person, Name: name, TakeAdmitted: take})
	if err != nil {
		t.Fatalf("the watch was refused: %v", err)
	}
	s, err := v.f.Watch(t.Context(), admitted)
	if err != nil {
		t.Fatalf("the admitted watch was not started: %v", err)
	}
	t.Cleanup(s.Close)
	return s
}

// settle waits until the bubble is idle and the viewer's listener has handled
// every broadcast handed to it.
func (v *viewer) settle(t *testing.T) {
	t.Helper()
	synctest.Wait()
	if err := v.q.ListenBarrier(t.Context()); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
}

// drain is everything s holds once the viewer settled: its records in the
// order Take hands them, and its end.
func (v *viewer) drain(t *testing.T, s *Stream) ([]Record, error) {
	t.Helper()
	v.settle(t)
	var all []Record
	for {
		r, ok, err := s.Take()
		if err != nil || !ok {
			return all, err
		}
		all = append(all, r)
	}
}

// seqs is the sequence numbers of the frames among records.
func seqs(records []Record) []int64 {
	var out []int64
	for _, r := range records {
		if r.Frame != nil {
			out = append(out, r.Frame.Seq)
		}
	}
	return out
}

// lastView is the last view among records, nil for none.
func lastView(records []Record) *StreamView {
	var v *StreamView
	for _, r := range records {
		if r.View != nil {
			v = r.View
		}
	}
	return v
}

// liveOut broadcasts sealed live messages of the cases' job, as a hub's
// publisher would, from a client of broker of its own.
type liveOut struct {
	q     *memory.Queue
	wires *Wires
}

func newLiveOut(t *testing.T, broker *memory.Broker) *liveOut {
	t.Helper()
	return &liveOut{q: startedClient(t, broker), wires: suiteWires()}
}

// raw is m sealed, valid for liveValidity from now unless m names its own
// instant.
func (s *liveOut) raw(t *testing.T, m liveMessage) []byte {
	t.Helper()
	if m.V == 0 {
		m.V = FleetWireVersion
	}
	if m.LaunchID == uuid.Nil {
		m.LaunchID = uuid.MustParse(job)
	}
	if m.Until.IsZero() {
		m.Until = time.Now().Add(liveValidity)
	}
	sealed, err := s.wires.frames.Seal(m)
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

// send broadcasts sealed on the cases' job's live subject.
func (s *liveOut) send(t *testing.T, sealed []byte) {
	t.Helper()
	if err := s.q.Broadcast(t.Context(), topics.BrowserLive(uuid.MustParse(job)), sealed); err != nil {
		t.Fatal(err)
	}
}

// frameAt is a live frame of hub numbered n, the frame boot's seq.
func frameAt(hub string, n int64, boot string, seq int64) liveMessage {
	jpeg := shot()
	return liveMessage{Hub: hub, N: n, Kind: liveFrame, Frame: &frame{Meta: browser.FrameMeta{V: 1, Boot: boot,
		Seq: seq, Tab: "t1", Capture: browser.CaptureScreencast, AtMS: 1, Width: 8, Height: 8, DeviceWidth: 8,
		DeviceHeight: 8, PageScale: 1, Bytes: len(jpeg)}, JPEG: jpeg}}
}

// readyAt is a holder's ready of hub at its first publication, carrying view.
func readyAt(hub string, view *View) func(viewRequest) *viewReply {
	return func(viewRequest) *viewReply { return &viewReply{Answer: answerReady, Hub: hub, N: 1, View: view} }
}

// running is the cases' run running its launch with a browser that relays its
// screen.
func running() sandbox.PendingRun { return runOf(sandbox.StatusRunning, readyBrowser(158)) }

// stopped is run as the store holds it once a person's stop is decided: its
// ending and the stop on the record, whose status stays until the job is over.
func stopped(run sandbox.PendingRun) sandbox.PendingRun {
	run.Ending = &sandbox.RecordedEnding{ID: "ending-1", At: time.Now().UTC(), Reclaim: true}
	run.Stop = &sandbox.RunStop{By: "founder", ByKind: "human"}
	return run
}

// lost is run as the store holds it once a loss is decided: its ending, naming
// why, on the record, whose status stays until the box is reclaimed.
func lost(run sandbox.PendingRun) sandbox.PendingRun {
	run.Ending = &sandbox.RecordedEnding{ID: "ending-1", At: time.Now().UTC(),
		Reason: types.ExecutorFailureResumeBroken, Reclaim: true}
	return run
}

// claimed is run as the store holds it once its collection claimed it for its
// job's completion (sandbox.CompletionTail): resumed with no answer, naming
// its box, which the collection reads and then pauses, stamping the pause on
// the record only as its read ends.
func claimed(run sandbox.PendingRun) sandbox.PendingRun {
	run.Status, run.SandboxID = sandbox.StatusResumed, "box-1"
	return run
}

// followingReady is a viewer of its own following the running job, so no
// other stream's unwatch holds its node's turn ([pacer]), and kim's stream of
// it, shown ready.
func followingReady(t *testing.T) (*memory.Broker, *standIn, *recordsOf, *viewer, *Stream) {
	t.Helper()
	broker := memory.NewBroker()
	holder := serveHolder(t, broker, viewOwner, says(answerReady, &View{Outcome: OutcomeReady}))
	records := &recordsOf{run: running(), found: true}
	v := newViewer(t, broker, &seatLease{owner: viewOwner}, records)
	s := v.watch(t, uuid.New(), "kim")
	if shown, err := v.drain(t, s); err != nil || lastView(shown) == nil ||
		lastView(shown).Outcome != OutcomeReady {
		t.Fatalf("the stream of the running job shows %v (%v), want ready", lastView(shown), err)
	}
	return broker, holder, records, v, s
}

// watchesAsked is how many watches holder was asked.
func watchesAsked(holder *standIn) (n int) {
	for _, r := range holder.requests() {
		if r.Mode == modeWatch {
			n++
		}
	}
	return n
}

// A FRAME THE FLEET DID NOT SEAL SHOWS NOTHING: on a followed job's subject, a
// message whose seal was changed, one sealed under a key this node does not
// hold, one past its validity and its channel's allowance, one the fleet
// sealed for another job, and one of a version this build does not read, a
// newer holder's, each reach no stream, while the hub's own frame does.
//
// Mutations, each red: read a message's body without opening its seal; take a
// sealed message whatever launch it names; read a message of another version
// as this build's shape.
func TestAFrameTheFleetDidNotSealShowsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		serveHolder(t, broker, viewOwner, readyAt("hub-1", &View{Outcome: OutcomeReady}))
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
		s := v.watch(t, uuid.New(), "jane")
		if _, err := v.drain(t, s); err != nil {
			t.Fatal(err)
		}
		out := newLiveOut(t, broker)
		tampered := out.raw(t, frameAt("hub-1", 2, bootOf(1), 2))
		tampered[len(tampered)-1] ^= 0xff
		elsewhere, err := NewWires(recordseal.OneKey("k9", "another fleet's key material"))
		if err != nil {
			t.Fatal(err)
		}
		foreign, err := elsewhere.frames.Seal(liveMessage{V: FleetWireVersion, LaunchID: uuid.MustParse(job),
			Hub: "hub-1", N: 3, Until: time.Now().Add(liveValidity), Kind: liveFrame,
			Frame: frameAt("hub-1", 3, bootOf(1), 3).Frame})
		if err != nil {
			t.Fatal(err)
		}
		stale := frameAt("hub-1", 4, bootOf(1), 4)
		stale.Until = time.Now().Add(-ClockAllowance - time.Second)
		another := frameAt("hub-1", 5, bootOf(1), 5)
		another.LaunchID = uuid.MustParse(otherJob)
		newer := frameAt("hub-1", 6, bootOf(1), 6)
		newer.V = FleetWireVersion + 1
		for _, c := range []struct {
			name   string
			sealed []byte
		}{
			{"a message whose seal was changed", tampered},
			{"a message under a key this node does not hold", foreign},
			{"a message past its validity and the allowance", out.raw(t, stale)},
			{"a message the fleet sealed for another job", out.raw(t, another)},
			{"a message of a version this build does not read", out.raw(t, newer)},
		} {
			out.send(t, c.sealed)
			if records, err := v.drain(t, s); err != nil || len(seqs(records)) > 0 {
				t.Errorf("%s handed the stream frames %v (%v), want none", c.name, seqs(records), err)
			}
		}
		out.send(t, out.raw(t, frameAt("hub-1", 7, bootOf(1), 7)))
		records, err := v.drain(t, s)
		if err != nil {
			t.Fatal(err)
		}
		if got := seqs(records); !slices.Equal(got, []int64{7}) {
			t.Errorf("the stream was handed frames %v, want the hub's own sealed frame 7", got)
		}
	})
}

// A FOLLOWER TAKES ONLY THE HUB ITS REPLY NAMED, AND ONLY WHAT IS NEWER: a
// frame the hub sent before its reply reached the follower is taken once the
// reply names the hub; a copy of a message already taken shows nothing;
// another hub's message shows nothing and has the holder asked again at once,
// but no sooner than a second after the last ask; and so does a gap in the
// numbers.
//
// Mutations, each red: take any hub's frame; drop what came before the reply.
func TestAFollowerTakesOnlyTheHubItsReplyNamedAndOnlyNewer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		out := newLiveOut(t, broker)
		early := out.raw(t, frameAt("hub-1", 2, bootOf(1), 1))
		var asked []time.Time
		var mu sync.Mutex
		serveHolder(t, broker, viewOwner, func(req viewRequest) *viewReply {
			mu.Lock()
			asked = append(asked, time.Now())
			first := len(asked) == 1
			mu.Unlock()
			if first {
				// SENT BEFORE THE REPLY: the hub's next frame, broadcast as
				// the holder answers.
				if err := out.q.Broadcast(t.Context(), topics.BrowserLive(req.LaunchID), early); err != nil {
					t.Errorf("the hub's next frame was not sent: %v", err)
				}
			}
			return &viewReply{Answer: answerReady, Hub: "hub-1", N: 1, View: &View{Outcome: OutcomeReady}}
		})
		asks := func() []time.Time {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(asked)
		}
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
		s := v.watch(t, uuid.New(), "jane")
		records, err := v.drain(t, s)
		if err != nil {
			t.Fatal(err)
		}
		if got := seqs(records); !slices.Equal(got, []int64{1}) {
			t.Fatalf("the stream was handed frames %v, want frame 1, sent before the reply named its hub", got)
		}
		took := out.raw(t, frameAt("hub-1", 3, bootOf(1), 2))
		out.send(t, took)
		out.send(t, took)
		out.send(t, out.raw(t, frameAt("another-hub", 9, bootOf(2), 9)))
		records, err = v.drain(t, s)
		if err != nil {
			t.Fatal(err)
		}
		if got := seqs(records); !slices.Equal(got, []int64{2}) {
			t.Errorf("the stream was handed frames %v, want frame 2 once and nothing of another hub", got)
		}
		time.Sleep(renewFloor)
		v.settle(t)
		at := asks()
		if len(at) != 2 || at[1].Sub(at[0]) != renewFloor {
			t.Errorf("the holder was asked at %v: another hub's message has it asked again at once, a second "+
				"after the last ask", at)
		}
		out.send(t, out.raw(t, frameAt("hub-1", 6, bootOf(1), 3)))
		time.Sleep(renewFloor)
		v.settle(t)
		if got := asks(); len(got) != 3 || got[2].Sub(got[1]) != renewFloor {
			t.Errorf("the holder was asked at %v: a gap in the numbers has it asked again at once, a second "+
				"after the last ask", got)
		}
	})
}

// A REPLY STATES WHAT ITS HUB HELD AS OF ITS NUMBER, CARRIED OR NOT: a copy of
// an earlier frame of the followed hub, sealed an hour ago and replayed after a
// reply that named the hub at a later number and carried no frame, shows
// nothing; and a renewal's reply made before a view and a frame the follower
// already took from the hub's broadcasts, arriving after them, hands the
// stream nothing older, neither its word (helper_silent), view nor frame.
//
// Mutations, each red: take a reply's view and frame, and their numbers, only
// where it carries them, and the replayed frame is shown and the older reply's
// view and frame follow the broadcasts'; take every reply's word whatever its
// number, and the stream is shown its helper_silent over the broadcasts' ready.
func TestAReplyStatesWhatItsHubHeldAsOfItsNumber(t *testing.T) {
	t.Parallel()
	t.Run("a copy of an earlier message", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			broker := memory.NewBroker()
			serveHolder(t, broker, viewOwner, func(viewRequest) *viewReply {
				return &viewReply{Answer: answerReady, Hub: "hub-1", N: 100, View: &View{Outcome: OutcomeReady}}
			})
			v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
			s := v.watch(t, uuid.New(), "jane")
			if _, err := v.drain(t, s); err != nil {
				t.Fatal(err)
			}
			out := newLiveOut(t, broker)
			earlier := frameAt("hub-1", 5, bootOf(1), 5)
			earlier.Until = time.Now().Add(-time.Hour + liveValidity)
			out.send(t, out.raw(t, earlier))
			records, err := v.drain(t, s)
			if err != nil {
				t.Fatal(err)
			}
			if got := seqs(records); len(got) > 0 {
				t.Errorf("a copy of hub-1's frame #5, sealed an hour ago, was handed to the stream after a reply "+
					"named hub-1 at #100: frames %v", got)
			}
		})
	})
	t.Run("a reply older than the broadcasts taken", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			broker := memory.NewBroker()
			out := newLiveOut(t, broker)
			var following atomic.Pointer[viewer]
			var calls atomic.Int32
			inHand, release := make(chan struct{}), make(chan struct{})
			letGo := sync.OnceFunc(func() { close(release) })
			t.Cleanup(letGo)
			newer := &View{Outcome: OutcomeReady, Running: browser.RunStateRunning}
			serveHolder(t, broker, viewOwner, func(req viewRequest) *viewReply {
				switch calls.Add(1) {
				case 1:
					return &viewReply{Answer: answerReady, Hub: "hub-1", N: 1, View: &View{Outcome: OutcomeReady},
						Frame: frameAt("hub-1", 1, bootOf(1), 1).Frame}
				case 2:
					// THE HUB'S NEXT VIEW AND FRAME GO OUT, and the follower
					// takes both, before this reply, made at #2 with what the
					// hub held then, its relay silent, reaches it.
					subject := topics.BrowserLive(req.LaunchID)
					for _, m := range []liveMessage{{Hub: "hub-1", N: 3, Kind: liveView, View: newer},
						frameAt("hub-1", 4, bootOf(1), 4)} {
						if err := out.q.Broadcast(t.Context(), subject, out.raw(t, m)); err != nil {
							t.Errorf("the hub's broadcast was not sent: %v", err)
						}
					}
					if err := following.Load().q.ListenBarrier(t.Context()); err != nil {
						t.Errorf("the follower did not hear the hub's broadcasts: %v", err)
					}
					return &viewReply{Answer: answerHelperSilent, Hub: "hub-1", N: 2,
						View: &View{Outcome: OutcomeHelperSilent}, Frame: frameAt("hub-1", 2, bootOf(1), 2).Frame}
				case 3:
					// THE RENEWAL THE GAP BEFORE #3 BROUGHT FORWARD, held in
					// hand, so no newer reply restates the word before the
					// stream is read.
					close(inHand)
					<-release
				}
				return &viewReply{Answer: answerReady, Hub: "hub-1", N: 4}
			})
			v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
			following.Store(v)
			s := v.watch(t, uuid.New(), "jane")
			if records, err := v.drain(t, s); err != nil || !slices.Equal(seqs(records), []int64{1}) {
				t.Fatalf("the first reply handed the stream frames %v (%v), want frame 1", seqs(records), err)
			}
			<-inHand
			records, err := v.drain(t, s)
			letGo()
			if err != nil {
				t.Fatal(err)
			}
			if got := seqs(records); !slices.Equal(got, []int64{4}) {
				t.Errorf("the stream was handed frames %v past the renewal, want the broadcast's frame 4 alone, "+
					"never the older reply's frame 2 after it", got)
			}
			if got := lastView(records); got == nil || got.Outcome != OutcomeReady ||
				got.Running != browser.RunStateRunning {
				t.Errorf("the stream shows %+v past the renewal, want the broadcast's newer view, ready, never the "+
					"older reply's helper_silent", got)
			}
		})
	})
}

// A FRAME SEALED ON A CLOCK AN HOUR BEHIND IS SHOWN: the broadcast channel
// allows two nodes' clocks two hours apart, so a holder whose clock runs an
// hour behind the viewer's is followed, and only a frame past its validity by
// more than the allowance is refused.
//
// Mutation: build the frame channel with no allowance, and the hour-behind
// frame is refused.
func TestAFrameSealedOnAClockAnHourBehindIsShown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		serveHolder(t, broker, viewOwner, readyAt("hub-1", &View{Outcome: OutcomeReady}))
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
		s := v.watch(t, uuid.New(), "jane")
		if _, err := v.drain(t, s); err != nil {
			t.Fatal(err)
		}
		out := newLiveOut(t, broker)
		behind := frameAt("hub-1", 2, bootOf(1), 1)
		behind.Until = time.Now().Add(-time.Hour + liveValidity)
		out.send(t, out.raw(t, behind))
		past := frameAt("hub-1", 3, bootOf(1), 2)
		past.Until = time.Now().Add(-ClockAllowance - time.Second)
		out.send(t, out.raw(t, past))
		records, err := v.drain(t, s)
		if err != nil {
			t.Fatal(err)
		}
		if got := seqs(records); !slices.Equal(got, []int64{1}) {
			t.Errorf("the stream was handed frames %v, want the frame sealed an hour behind and not the one "+
				"past the allowance", got)
		}
	})
}

// A JOB'S STREAMS ON ONE NODE SHARE ONE SUBSCRIPTION AND ONE RENEWAL: three
// people's streams of one job make one listener on its live subject and one
// request a renewal at the holder, which names all three.
//
// Mutation: build a follower for every stream, and the job is listened to,
// and asked about, three times.
func TestAJobsStreamsOnOneNodeShareOneSubscriptionAndOneRenewal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		holder := serveHolder(t, broker, viewOwner, readyAt("hub-1", &View{Outcome: OutcomeReady}))
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
		for _, name := range []string{"jane", "kim", "lee"} {
			v.watch(t, uuid.New(), name)
		}
		v.settle(t)
		if got := v.q.count(); got != 1 {
			t.Errorf("the job's three streams listen %d times, want once", got)
		}
		time.Sleep(renewEvery + renewEvery/5)
		v.settle(t)
		asked := holder.requests()
		if len(asked) != 2 {
			t.Fatalf("the holder was asked %d times over a renewal's span, want twice", len(asked))
		}
		if last := asked[1]; len(last.Watchers) != 3 {
			t.Errorf("a renewal names %d people, want the three watching", len(last.Watchers))
		}
	})
}

// A SLOW READER GETS THE NEWEST FRAME, NOT A BACKLOG: five frames heard while
// its reader takes nothing leave it one frame, the newest.
//
// Mutation: queue the frames a stream is handed, and the reader is handed all
// five.
func TestASlowReaderGetsTheNewestFrameNotABacklog(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		serveHolder(t, broker, viewOwner, readyAt("hub-1", &View{Outcome: OutcomeReady}))
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
		s := v.watch(t, uuid.New(), "jane")
		if _, err := v.drain(t, s); err != nil {
			t.Fatal(err)
		}
		out := newLiveOut(t, broker)
		for seq := int64(1); seq <= 5; seq++ {
			out.send(t, out.raw(t, frameAt("hub-1", 1+seq, bootOf(1), seq)))
		}
		records, err := v.drain(t, s)
		if err != nil {
			t.Fatal(err)
		}
		if got := seqs(records); !slices.Equal(got, []int64{5}) {
			t.Errorf("a reader that took nothing for five frames is handed %v, want the newest alone", got)
		}
	})
}

// A SLOW READER'S FRAME LISTS THE BATCHES OF THOSE IT REPLACED: of three
// frames tagged with batch 1, untagged and tagged with batches 2 and 3, a
// reader that takes none until the last is handed it listing all three, while
// one that takes each is handed each one's own; and a frame of another boot,
// whose box started its browser afresh, lists none of the last boot's.
//
// Mutations, each red: hand the newest its own batches alone; change the frame
// every stream shares; take in another boot's.
func TestASlowReadersFrameListsTheBatchesOfThoseItReplaced(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		serveHolder(t, broker, viewOwner, readyAt("hub-1", &View{Outcome: OutcomeReady}))
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
		slow, quick := v.watch(t, uuid.New(), "jane"), v.watch(t, uuid.New(), "kim")
		// listed is the batches each frame s was handed since lists, in order.
		listed := func(s *Stream) (out [][]int64) {
			t.Helper()
			records, err := v.drain(t, s)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range records {
				switch {
				case r.Frame == nil:
				case r.Frame.Batch == nil:
					out = append(out, nil)
				default:
					out = append(out, r.Frame.Batch.Seqs)
				}
			}
			return out
		}
		listed(slow)
		out := newLiveOut(t, broker)
		n := int64(1)
		send := func(boot string, seq int64, batches ...int64) {
			t.Helper()
			n++
			m := frameAt("hub-1", n, boot, seq)
			if len(batches) > 0 {
				m.Frame.Meta.Batch = &browser.BatchTag{Epoch: 2, Seqs: batches, BoxMS: 40}
			}
			out.send(t, out.raw(t, m))
		}
		var each [][]int64
		for i, batches := range [][]int64{{1}, nil, {2, 3}} {
			send(bootOf(1), int64(i+1), batches...)
			each = append(each, listed(quick)...)
		}
		if want := [][]int64{{1}, nil, {2, 3}}; !reflect.DeepEqual(each, want) {
			t.Errorf("a reader that took each frame was handed them listing %v, want %v", each, want)
		}
		if got, want := listed(slow), [][]int64{{1, 2, 3}}; !reflect.DeepEqual(got, want) {
			t.Errorf("a reader that took none until the last was handed frames listing %v, want %v", got, want)
		}
		send(bootOf(1), 4, 4)
		send(bootOf(2), 1, 5)
		if got, want := listed(slow), [][]int64{{5}}; !reflect.DeepEqual(got, want) {
			t.Errorf("across a boot a reader was handed frames listing %v, want the new boot's own, %v", got, want)
		}
	})
}

// A FOLLOWER'S FRAME LISTS THE BATCHES OF THOSE IT NEVER HANDED: frames of the
// hub a reply names, heard before that reply, are taken with the reply's own in
// one hand, and the frame handed lists the batches of each it replaced: two
// heard before a reply that carried none; the reply's own and a newer one
// heard before it; and one heard before a reply whose own is newer.
//
// Mutations, each red: keep the newer of two frames heard alone; take a newer
// one in place of the reply's alone; leave an older one heard out.
func TestAFollowersFrameListsTheBatchesOfThoseItNeverHanded(t *testing.T) {
	t.Parallel()
	// tagged is m listing batches of hold 2.
	tagged := func(m liveMessage, batches ...int64) liveMessage {
		m.Frame.Meta.Batch = &browser.BatchTag{Epoch: 2, Seqs: batches, BoxMS: 40}
		return m
	}
	for _, c := range []struct {
		name  string
		heard []liveMessage
		reply *frame
		n     int64
	}{
		{"two heard before a reply that carried none", []liveMessage{tagged(frameAt("hub-1", 2, bootOf(1), 2), 1),
			tagged(frameAt("hub-1", 3, bootOf(1), 3), 2)}, nil, 1},
		{"the reply's own and a newer one heard before it", []liveMessage{tagged(frameAt("hub-1", 3, bootOf(1), 3), 2)},
			tagged(frameAt("hub-1", 2, bootOf(1), 2), 1).Frame, 2},
		{"one heard before a reply whose own is newer", []liveMessage{tagged(frameAt("hub-1", 2, bootOf(1), 2), 1)},
			tagged(frameAt("hub-1", 3, bootOf(1), 3), 2).Frame, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				broker := memory.NewBroker()
				out := newLiveOut(t, broker)
				var following atomic.Pointer[viewer]
				var calls atomic.Int32
				serveHolder(t, broker, viewOwner, func(req viewRequest) *viewReply {
					if calls.Add(1) == 1 {
						for _, m := range c.heard {
							if err := out.q.Broadcast(t.Context(), topics.BrowserLive(req.LaunchID), out.raw(t, m)); err != nil {
								t.Errorf("the hub's broadcast was not sent: %v", err)
							}
						}
						if err := following.Load().q.ListenBarrier(t.Context()); err != nil {
							t.Errorf("the follower did not hear the hub's broadcasts: %v", err)
						}
					}
					return &viewReply{Answer: answerReady, Hub: "hub-1", N: c.n, View: &View{Outcome: OutcomeReady},
						Frame: c.reply}
				})
				v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
				following.Store(v)
				records, err := v.drain(t, v.watch(t, uuid.New(), "jane"))
				if err != nil {
					t.Fatal(err)
				}
				var handed [][]int64
				for _, r := range records {
					if r.Frame != nil && r.Frame.Batch != nil {
						handed = append(handed, r.Frame.Batch.Seqs)
					}
				}
				if want := [][]int64{{1, 2}}; !reflect.DeepEqual(handed, want) {
					t.Errorf("the stream was handed frames listing %v, want one listing %v", handed, want)
				}
			})
		})
	}
}

// takable is a hub's ready view of a browser a take can hold: its box checked
// in naming the hold among what it plays, and nobody holding it.
func takable() *View {
	return &View{Outcome: OutcomeReady, Checkin: &Checkin{Connected: true, Supervisor: browser.SupervisorAnswering},
		ControlServed: true, Control: &control.View{Phase: control.PhaseFree}}
}

// offers is every may_control among the views s holds once v settled.
func (v *viewer) offers(t *testing.T, s *Stream) []bool {
	t.Helper()
	records, err := v.drain(t, s)
	if err != nil {
		t.Fatalf("the stream ended: %v", err)
	}
	var out []bool
	for _, r := range records {
		if r.View != nil {
			out = append(out, r.View.MayControl)
		}
	}
	return out
}

// A STREAM'S MAY_CONTROL IS ITS PERSON'S, AND A NEW ONE IS A NEW VIEW: beside
// a browser a take can hold, a stream tells the may_control its watch was
// admitted with in every view it is handed, and each other stream of its job
// its own; told its person's take admitted otherwise, it is handed the view
// again at once, the other streams nothing, and told the same, or told once it
// ended, it is handed nothing and its reader is not woken.
//
// Mutations, each red: start a stream admitting no take whatever it was
// admitted with; tell every stream's view alike; hand nothing when told
// another; hand a view when told the same; hand an ended stream a view.
func TestAStreamsMayControlIsItsPersonsAndANewOneIsANewView(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		serveHolder(t, broker, viewOwner, readyAt("hub-1", takable()))
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
		jane := v.watchTaking(t, uuid.New(), "jane", true)
		ben := v.watchTaking(t, uuid.New(), "ben", false)
		for s, want := range map[*Stream]bool{jane: true, ben: false} {
			if got := v.offers(t, s); len(got) == 0 || slices.Contains(got, !want) {
				t.Errorf("a stream admitted offering %v was handed views offering %v", want, got)
			}
		}
		ben.SetTakeAdmitted(true)
		if got, other := v.offers(t, ben), v.offers(t, jane); !slices.Equal(got, []bool{true}) || len(other) != 0 {
			t.Errorf("told true, ben was handed views offering %v and jane %v, want one offering it and none",
				got, other)
		}
		ben.SetTakeAdmitted(true)
		if got := v.offers(t, ben); len(got) != 0 {
			t.Errorf("told what it shows, ben was handed views offering %v, want none", got)
		}
		jane.Close()
		<-jane.Ready()
		jane.SetTakeAdmitted(false)
		select {
		case <-jane.Ready():
			t.Error("told once ended, jane's reader was woken, want nothing handed after her end")
		default:
		}
		if r, ok, err := jane.Take(); ok || !errors.As(err, new(*Ended)) {
			t.Errorf("told once ended, jane was handed %+v (%v), want only her end", r, err)
		}
	})
}

// A TAKE ADMITTED BEFORE ITS JOB SHOWS ANYTHING IS IN ITS FIRST VIEW: the API
// decides it again as soon as the stream is watched, which may be before the
// holder's first answer, so a stream keeps what it is told while it has
// nothing to show, and every view it is handed from then on offers the
// browser a take can hold.
//
// Mutation: keep a new value only where a view is shown, and the stream shows
// the one it was admitted with.
func TestATakeAdmittedBeforeItsJobShowsAnythingIsInItsFirstView(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		answer := make(chan struct{})
		serveHolder(t, broker, viewOwner, func(r viewRequest) *viewReply {
			<-answer
			return readyAt("hub-1", takable())(r)
		})
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
		release := sync.OnceFunc(func() { close(answer) })
		t.Cleanup(release)
		jane := v.watchTaking(t, uuid.New(), "jane", false)
		jane.job.mu.Lock()
		_, shown := jane.job.shownLocked()
		jane.job.mu.Unlock()
		if shown {
			t.Fatal("the job shows something before its holder answered")
		}
		jane.SetTakeAdmitted(true)
		release()
		if offers := v.offers(t, jane); len(offers) == 0 || slices.Contains(offers, false) {
			t.Errorf("told her take admitted before anything was shown, jane was handed views offering %v, "+
				"want each offering it", offers)
		}
	})
}

// A STREAM OFFERS THE BROWSER AS THE STATE READ DOES, THROUGH A PARK: kim,
// whose take is admitted, is told alike by her stream and the state read,
// through a box's check-in, her hold, its relay gone unheard, a park, the run
// running on, and the seat's holder silent and then serving no screen for the
// job, that she may take the browser only while its hub's own ready tells who
// controls it. Told her take admitted otherwise during the park, her stream is
// handed nothing: no may_control moves beside a browser a take cannot hold.
//
// Mutations, each red: tell may_control by the admission alone, or beside
// `ready` or a told control alone, or offer it beside owner_silent or a holder
// serving no screen too; tell a stream's apart from the read's; hand a stream
// a view whenever its admission moves.
func TestAStreamOffersTheBrowserAsTheStateReadDoesThroughAPark(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		kim := uuid.New()
		since := time.Date(2026, 12, 10, 9, 14, 3, 0, time.UTC)
		broker := memory.NewBroker()
		leases := &seatLease{owner: viewOwner}
		// HER HOLD AS THE HUB TELLS IT under outcome: held, or taking while
		// the relay is unheard.
		heldAs := func(outcome ViewOutcome) *View {
			v := takable()
			v.Outcome, v.Running, v.RelaySeen, v.Checkin.Since = outcome, browser.RunStateRunning, since, since
			v.Watchers = []Watcher{{Person: kim, Name: "kim"}}
			v.Control = &control.View{Phase: control.PhaseHeld, Epoch: 2, Owner: kim, Holder: "lead", Since: since}
			if outcome == OutcomeHelperSilent {
				v.Control.Phase = control.PhaseTaking
			}
			return v
		}
		holder := serveHolder(t, broker, viewOwner, says(answerReady, &View{Outcome: OutcomeReady,
			ControlServed: true}))
		records := &recordsOf{run: running(), found: true}
		v := newViewer(t, broker, leases, records)
		s := v.watchTaking(t, kim, "kim", true)
		// TOLD ALIKE, once a renewal's longest wait has asked the holder and
		// read the record again: the stream's newest view and the state read
		// kim asks now, her take admitted, are one answer, may_control among it.
		told := func(stage string, want ViewOutcome, may bool) {
			t.Helper()
			time.Sleep(renewEvery + renewEvery/5 + askBudget)
			shown, err := v.drain(t, s)
			last := lastView(shown)
			if err != nil || last == nil {
				t.Fatalf("%s, the stream shows %+v (%v), want a view", stage, last, err)
			}
			run, found, _ := records.read()
			read, rerr := newReader(t, broker, leases).View(t.Context(), ViewQuery{Run: run, Found: found,
				TurnID: run.TurnID, LaunchID: uuid.MustParse(job), Viewer: kim, TakeAdmitted: true})
			if rerr != nil {
				t.Fatal(rerr)
			}
			got, gerr := json.Marshal(last.Status)
			wanted, werr := json.Marshal(read)
			if gerr != nil || werr != nil {
				t.Fatal(errors.Join(gerr, werr))
			}
			if string(got) != string(wanted) {
				t.Errorf("%s, the stream tells %s and the state read %s: want one answer", stage, got, wanted)
			}
			if last.Outcome != want || last.MayControl != may || read.MayControl != may {
				t.Errorf("%s, the stream tells %s offering %v and the state read offers %v, want %s offering %v",
					stage, last.Outcome, last.MayControl, read.MayControl, want, may)
			}
		}
		told("before the box's check-in", OutcomeReady, false)
		holder.answering(says(answerReady, heldAs(OutcomeReady)))
		told("held by kim and ready", OutcomeReady, true)
		holder.answering(says(answerHelperSilent, heldAs(OutcomeHelperSilent)))
		told("its relay unheard, her hold told", OutcomeHelperSilent, false)
		parked := runOf(sandbox.StatusAwaiting, readyBrowser(158))
		parked.SandboxID, parked.UpdatedAt = "box-1", time.Now().UTC()
		records.set(parked, true, nil)
		told("parked on its question", OutcomeBoxPaused, false)
		s.SetTakeAdmitted(false)
		s.SetTakeAdmitted(true)
		if shown, err := v.drain(t, s); err != nil || len(shown) != 0 {
			t.Errorf("told her take admitted otherwise during the park, kim's stream was handed %d records (%v), "+
				"want none", len(shown), err)
		}
		holder.answering(says(answerReady, takable()))
		records.set(running(), true, nil)
		told("running on, the hold free", OutcomeReady, true)
		holder.answering(func(viewRequest) *viewReply { return nil })
		told("its seat's holder silent", OutcomeOwnerSilent, false)
		holder.answering(says(answerNoScreen, nil))
		told("its seat's holder serving no screen for the job", OutcomeHelperSilent, false)
	})
}

// A RENEWAL HANDS ITS VIEW BEFORE ITS FRAME: a stream whose job's first reply
// carries the hub's view and frame, or its view while a frame the hub sent
// before it waits, takes the view first however soon its reader takes, as a
// stream joining a followed job does; and the hub's next view is handed alone,
// the frame never twice. A second stream's lock holds the follower once it has
// handed the first, so the first's reader takes there.
//
// Mutations, each red: hand a reply's frame, or the frame waiting for it, to
// every stream before its view, and the first stream's reader takes the frame
// first; hand the frame taken at every push, and the next view brings it again.
func TestARenewalHandsItsViewBeforeItsFrame(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// n and frame are the reply's number and frame, early what the hub
		// sent before it, and want the seq of the frame the streams are
		// handed.
		n     int64
		frame *frame
		early []liveMessage
		want  int64
	}{
		{name: "a reply carrying the hub's view and frame", n: 2, frame: frameAt("hub-1", 2, bootOf(1), 1).Frame,
			want: 1},
		{name: "a reply's view and a frame the hub sent before it", n: 1,
			early: []liveMessage{frameAt("hub-1", 2, bootOf(1), 2)}, want: 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				broker := memory.NewBroker()
				out := newLiveOut(t, broker)
				asked, answer := make(chan struct{}), make(chan struct{})
				letGo := sync.OnceFunc(func() { close(answer) })
				t.Cleanup(letGo)
				var calls atomic.Int32
				serveHolder(t, broker, viewOwner, func(viewRequest) *viewReply {
					if calls.Add(1) == 1 {
						close(asked)
						<-answer
					}
					return &viewReply{Answer: answerReady, Hub: "hub-1", N: c.n, View: &View{Outcome: OutcomeReady},
						Frame: c.frame}
				})
				v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
				first := v.watch(t, uuid.New(), "jane")
				<-asked
				for _, m := range c.early {
					out.send(t, out.raw(t, m))
				}
				if err := v.q.ListenBarrier(t.Context()); err != nil {
					t.Fatal(err)
				}
				second := v.watch(t, uuid.New(), "kim")
				second.mu.Lock()
				letGo()
				<-first.Ready()
				took, ok, err := first.Take()
				second.mu.Unlock()
				if err != nil || !ok || took.View == nil || took.View.Outcome != OutcomeReady {
					t.Errorf("signalled by the reply, the first stream's reader took a view %v, a frame %v (%v, %v): "+
						"want the view, ready, before the frame", took.View != nil, took.Frame != nil, ok, err)
				}
				rest, err := v.drain(t, first)
				if err != nil || len(rest) != 1 || !slices.Equal(seqs(rest), []int64{c.want}) {
					t.Errorf("then the first stream holds %d records, frames %v (%v): want frame %d alone",
						len(rest), seqs(rest), err, c.want)
				}
				both, err := v.drain(t, second)
				if err != nil || len(both) != 2 || both[0].View == nil || !slices.Equal(seqs(both), []int64{c.want}) {
					t.Errorf("the second stream holds %d records, frames %v (%v): want its view, then frame %d",
						len(both), seqs(both), err, c.want)
				}
				out.send(t, out.raw(t, liveMessage{Hub: "hub-1", N: 3, Kind: liveView,
					View: &View{Outcome: OutcomeReady, Running: browser.RunStateRunning}}))
				for _, s := range []*Stream{first, second} {
					rest, err = v.drain(t, s)
					if err != nil || len(rest) != 1 || rest[0].View == nil ||
						rest[0].View.Running != browser.RunStateRunning {
						t.Errorf("the hub's next view handed a stream %d records, frames %v (%v): want that view alone",
							len(rest), seqs(rest), err)
					}
				}
			})
		})
	}
}

// holderRig is a seat's real holder on broker: one job's hub broadcasting
// through its node's publisher, answered for by its node's view server.
func holderRig(t *testing.T, broker *memory.Broker) *Hub {
	t.Helper()
	h := newHubOn(t, job, NewLimits(nil), newPublisher(t, startedClient(t, broker)))
	stop, err := ServeViews(t.Context(), ViewServerOptions{Node: "node-b", Owner: viewOwner,
		Held: signedasktest.Uncounted, Broker: startedClient(t, broker), Wires: suiteWires(),
		Openings: &openingsOf{verdict: httprelay.Serve, hub: h}, Answers: queue.NewAnswerBudget(nil)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
	return h
}

// askingOf is a state of boot at rev whose two tabs' pages ask what dialogs,
// chooser and offered say, nil for nothing.
func askingOf(boot string, rev int64, dialogs []browser.Dialog, chooser *browser.FileChooser,
	offered *browser.Select) []byte {
	raw, err := json.Marshal(browser.State{V: 1, Boot: boot, Rev: rev, Running: browser.RunStateRunning,
		Tabs: []browser.Tab{{ID: "t1", Title: "a page", URL: "https://example.com/", Front: true},
			{ID: "t2", Title: "another", URL: "https://example.com/2"}}, Dialogs: dialogs, FileChooser: chooser,
		Select: offered})
	if err != nil {
		panic(err)
	}
	return raw
}

// A WATCHED STREAM IS SHOWN THE BOX'S DIALOGS, SELECT AND FILE CHOOSER: over a
// seat's real holder, a stream of its job shows dialogs [], no select and no
// file chooser while the box's state names none; the box's next state, new in
// its rev alone beside two dialogs, a select and a file chooser, reaches the
// stream with them as the box wrote them, every page word whole; and a read's
// reply and the query's answer carry none of them, so they cross the fleet
// only for a watch. Neither view offers control, though kim's take is
// admitted: the hub serves none, so nothing a page lists makes the browser
// one a take could hold.
//
// Mutations, each red: pass them in a read's reply; drop rev from sameView;
// offer control wherever the take is admitted.
func TestAWatchedStreamIsShownTheBoxsDialogsSelectAndFileChooser(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		h := holderRig(t, broker)
		boot := bootOf(12)
		if err := h.State(t.Context(), readOf(askingOf(boot, 1, nil, nil, nil))); err != nil {
			t.Fatal(err)
		}
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
		s := v.watchTaking(t, uuid.New(), "kim", true)
		shown, err := v.drain(t, s)
		quiet := lastView(shown)
		if err != nil || quiet == nil || quiet.Rev != 1 || quiet.Dialogs == nil || len(quiet.Dialogs) != 0 ||
			quiet.FileChooser != nil || quiet.Select != nil || quiet.MayControl {
			t.Fatalf("a stream of a page asking nothing shows %+v (%v), want rev 1, dialogs [], no select, no "+
				"file chooser and no control offered", quiet, err)
		}
		dialogs := []browser.Dialog{
			{ID: "d1", Tab: "t1", Type: browser.DialogPrompt, Message: "Name <it> & go\non", Cut: true,
				Default: "a <default> & more"},
			{ID: "d2", Tab: "t2", Type: browser.DialogConfirm, Message: "Leave <b>this</b> & that?"},
		}
		chooser := browser.FileChooser{Tab: "t1", Multiple: true}
		offered := browser.Select{ID: "s7", Tab: "t2", Cut: true, Options: []browser.Option{
			{Value: "a <b> & c", Label: "Pick <me> & go", Selected: true},
			{Value: "", Label: "Never <this>", Disabled: true},
		}}
		if err := h.State(t.Context(), readOf(askingOf(boot, 2, dialogs, &chooser, &offered))); err != nil {
			t.Fatal(err)
		}
		shown, err = v.drain(t, s)
		if asked := lastView(shown); err != nil || asked == nil || asked.Rev != 2 ||
			!slices.Equal(asked.Dialogs, dialogs) || asked.FileChooser == nil || *asked.FileChooser != chooser ||
			asked.Select == nil || !reflect.DeepEqual(*asked.Select, offered) || asked.MayControl {
			t.Fatalf("the box's next state reached the stream as %+v (%v), want rev 2 with %+v, %+v and %+v and "+
				"no control offered", asked, err, dialogs, chooser, offered)
		}

		kept := &replies{Queue: startedClient(t, broker)}
		r, err := NewReader(FleetOptions{Node: viewAsker, Broker: kept, Leases: &seatLease{owner: viewOwner},
			Wires: suiteWires()})
		if err != nil {
			t.Fatal(err)
		}
		st, err := r.View(t.Context(), ViewQuery{Run: running(), Found: true, TurnID: "turn-1",
			LaunchID: uuid.MustParse(job), Viewer: uuid.New()})
		if err != nil || st.Outcome != OutcomeReady {
			t.Fatalf("the read was answered %s, %v; want ready", st.Outcome, err)
		}
		raw, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		for _, word := range []string{`"dialogs"`, `"file_chooser"`, `"select"`, "Name <it>", "Name \\u003cit",
			"Leave", "Pick", "Never"} {
			if strings.Contains(string(raw), word) {
				t.Errorf("the query's answer carries %s: %s", word, raw)
			}
		}
		kept.mu.Lock()
		defer kept.mu.Unlock()
		for _, rep := range kept.got {
			if rep.View == nil || rep.View.Dialogs != nil || rep.View.FileChooser != nil || rep.View.Select != nil {
				t.Errorf("the read was sent a view %+v, want one with no dialog, select or file chooser", rep.View)
			}
		}
		if len(kept.got) == 0 {
			t.Error("the read was handed no reply")
		}
	})
}

// THE LAST STREAM'S CLOSE UNWATCHES WITHIN THE FLOOR: a job's hub, watched for
// two streams, is still watched once one closes, and unwatched once the other
// does, its unwatch waiting at most renewFloor for the node's pace, the
// first watch having just gone out: delayed, never dropped, and never a
// lease's lapse later.
//
// Mutations, each red: end a follower without unwatching, and the hub stays
// watched until its lease lapses; drop an ask that must wait its turn, and the
// same.
func TestTheLastStreamsCloseUnwatchesWithinTheFloor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		h := holderRig(t, broker)
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
		first, second := v.watch(t, uuid.New(), "jane"), v.watch(t, uuid.New(), "kim")
		v.settle(t)
		if !watched(t, h) {
			t.Fatal("the hub is not watched for two streams")
		}
		first.Close()
		v.settle(t)
		if !watched(t, h) {
			t.Error("the hub was unwatched with a stream of its job still open")
		}
		second.Close()
		time.Sleep(renewFloor)
		v.settle(t)
		if watched(t, h) {
			t.Error("the hub is still watched a floor after its job's last stream closed")
		}
	})
}

// A RUN COLLECTED WHILE WATCHED IS UNWATCHED AT ONCE: its record gone, the
// renewal ends the job's stream not_running, and its unwatch, the node having
// asked the holder nothing within the floor, goes out at once, asked by the
// last record that named the run, so it reaches the seat's holder, never a
// lease's lapse later.
//
// Mutation: ask the unwatch by the record the renewal read, which names no
// seat, and the hub stays watched.
func TestARunCollectedWhileWatchedIsUnwatchedAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		h := holderRig(t, broker)
		records := &recordsOf{run: running(), found: true}
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, records)
		s := v.watch(t, uuid.New(), "jane")
		v.settle(t)
		if !watched(t, h) {
			t.Fatal("the hub is not watched for its job's stream")
		}
		records.set(sandbox.PendingRun{}, false, nil)
		time.Sleep(renewEvery + renewEvery/5)
		_, err := v.drain(t, s)
		var ended *Ended
		if !errors.As(err, &ended) || ended.Reason != types.WatchNotRunning {
			t.Fatalf("the run's record gone ended the stream %v, want not_running", err)
		}
		if watched(t, h) {
			t.Error("the hub is still watched once the stream its run's collection ended has gone")
		}
	})
}

// heldLease is the seat's lease whose next read, once armed, waits until it
// is let go: an ask decided and not yet sent.
type heldLease struct {
	seatLease
	armed   atomic.Bool
	release chan struct{}
	letGo   func()
}

// newHeldLease is a held lease naming owner, let go as t ends at the latest.
func newHeldLease(t *testing.T, owner string) *heldLease {
	t.Helper()
	l := &heldLease{seatLease: seatLease{owner: owner}, release: make(chan struct{})}
	l.letGo = sync.OnceFunc(func() { close(l.release) })
	t.Cleanup(l.letGo)
	return l
}

func (l *heldLease) Get(ctx context.Context, key string) (*coord.Lease, error) {
	if l.armed.CompareAndSwap(true, false) {
		<-l.release
	}
	return l.seatLease.Get(ctx, key)
}

// heldReplies is a viewer's client of the broker whose next ask, once armed,
// reaches the holder and is answered there, its reply kept from its asker
// until the ask ends: an unwatch that landed while its asker still waits.
type heldReplies struct {
	*listens
	armed    atomic.Bool
	answered chan struct{}
}

func (q *heldReplies) AskEach(ctx context.Context, subject string, request []byte,
	each func(reply []byte) bool) error {
	if !q.armed.CompareAndSwap(true, false) {
		return q.listens.AskEach(ctx, subject, request, each)
	}
	return q.listens.AskEach(ctx, subject, request, func([]byte) bool {
		close(q.answered)
		<-ctx.Done()
		return false
	})
}

// A STREAM OPENED WHILE ITS JOB'S FOLLOWER UNWATCHES REJOINS IT, AND THE
// FOLLOWER RENEWS AT ONCE: the last stream's unwatch reaches the hub, dropping
// the lease, while its asker still waits; a stream opening on the node then
// rejoins the follower, calling the unwatch off, and since it may have landed
// the follower renews as soon as the node's pace allows: watched again a floor
// after the unwatch went out, under one subscription, and still a lapse later.
//
// Mutations, each red: end a follower the moment its last stream leaves, and
// the stream opened next starts a second follower, listening twice; keep the
// renewals as they stood after any called-off unwatch, and the job stays
// unwatched until the next renewal.
func TestAStreamOpenedWhileItsJobsFollowerUnwatchesRejoinsIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		h := holderRig(t, broker)
		q := &heldReplies{listens: &listens{Queue: startedClient(t, broker)}, answered: make(chan struct{})}
		records := &recordsOf{run: running(), found: true}
		f, err := NewFollowers(t.Context(), FleetOptions{Node: viewAsker, Broker: q,
			Leases: &seatLease{owner: viewOwner}, Wires: suiteWires(), Records: records})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close(context.WithoutCancel(t.Context())) })
		v := &viewer{f: f, q: q.listens, records: records}
		person := uuid.New()
		first := v.watch(t, person, "jane")
		v.settle(t)
		if !watched(t, h) {
			t.Fatal("the job is not watched for its first stream")
		}
		q.armed.Store(true)
		first.Close()
		<-q.answered
		if watched(t, h) {
			t.Fatal("the job is still watched once its follower's unwatch reached the hub")
		}
		second := v.watch(t, person, "jane")
		time.Sleep(renewFloor)
		v.settle(t)
		if got := q.count(); got != 1 || !watched(t, h) {
			t.Fatalf("a stream opened while the job's follower unwatched made %d subscriptions in all, watched "+
				"%v a floor later; want it to rejoin the one follower, watched again", got, watched(t, h))
		}
		time.Sleep(WatchLapse)
		if records, err := v.drain(t, second); err != nil || !watched(t, h) {
			t.Errorf("a lease's lapse after rejoining, the stream ended %v (%d records), watched %v; want it "+
				"going on, watched", err, len(records), watched(t, h))
		}
	})
}

// A CALLED-OFF UNWATCH IS ASKED AGAIN WHEN THE LAST STREAM LEAVES: the job's
// last stream closes, and while its follower's unwatch is out, its ask begun
// and not yet sent, a stream opens and closes again; the unwatch called off
// may not have reached the holder, so the follower asks it again before it
// goes, and the job is unwatched within the floor, never a lease's lapse
// later.
//
// Mutation: take a called-off unwatch as sent, and the follower goes leaving
// the job watched until its lease lapses.
func TestACalledOffUnwatchIsAskedAgainWhenTheLastStreamLeaves(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		h := holderRig(t, broker)
		lease := newHeldLease(t, viewOwner)
		q := &listens{Queue: startedClient(t, broker)}
		records := &recordsOf{run: running(), found: true}
		f, err := NewFollowers(t.Context(), FleetOptions{Node: viewAsker, Broker: q, Leases: lease,
			Wires: suiteWires(), Records: records})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close(context.WithoutCancel(t.Context())) })
		v := &viewer{f: f, q: q, records: records}
		first := v.watch(t, uuid.New(), "jane")
		v.settle(t)
		if !watched(t, h) {
			t.Fatal("the job is not watched for its first stream")
		}
		lease.armed.Store(true)
		first.Close()
		time.Sleep(renewFloor)
		v.settle(t)
		v.watch(t, uuid.New(), "kim").Close()
		lease.letGo()
		time.Sleep(renewFloor)
		v.settle(t)
		if watched(t, h) {
			t.Error("the job is still watched a floor after its last stream left again: the unwatch called off " +
				"was never asked again")
		}
	})
}

// A STREAM JOINING BEFORE THE UNWATCH WENT OUT ASKS NOTHING UNTIL THE NEXT
// RENEWAL: the job's last stream closes and another opens, while a renewal is
// out or while the follower's unwatch waits its turn on the node's pace, the
// first watch having just gone out; either way the follower keeps the lease
// as it stands and asks again only at its next renewal, naming the new
// stream's person then.
//
// Mutations, each red: renew at once whenever the last stream left, whether
// or not a stream joined since, and the holder is asked again a floor after
// the renewal out; renew at once after any called-off unwatch, and it is
// asked again a floor after the first watch.
func TestAStreamJoiningBeforeTheUnwatchWentOutAsksNothingUntilTheNextRenewal(t *testing.T) {
	t.Parallel()
	t.Run("while a renewal is out", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			broker := memory.NewBroker()
			inHand, release := make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			holder := serveHolder(t, broker, viewOwner, func(viewRequest) *viewReply {
				if calls.Add(1) == 2 {
					close(inHand)
					<-release
				}
				return &viewReply{Answer: answerReady, Hub: "hub-1", N: 1, View: &View{Outcome: OutcomeReady}}
			})
			v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
			first := v.watch(t, uuid.New(), "jane")
			v.settle(t)
			<-inHand
			first.Close()
			kim := uuid.New()
			v.watch(t, kim, "kim")
			close(release)
			v.settle(t)
			time.Sleep(renewFloor)
			v.settle(t)
			if got := len(holder.requests()); got != 2 {
				t.Errorf("the holder was asked %d times a floor after the renewal out, want 2: a stream closed "+
					"and opened again is no reason to ask sooner", got)
			}
			time.Sleep(renewEvery + renewEvery/5 - renewFloor)
			v.settle(t)
			asked := holder.requests()
			if len(asked) != 3 || len(asked[2].Watchers) != 1 || asked[2].Watchers[0].Person != kim {
				t.Errorf("the next renewal named %+v (%d asks in all), want kim alone, at the renewals' pace",
					asked[len(asked)-1].Watchers, len(asked))
			}
		})
	})
	t.Run("while the unwatch waits its turn", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			broker := memory.NewBroker()
			holder := serveHolder(t, broker, viewOwner, readyAt("hub-1", &View{Outcome: OutcomeReady}))
			v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
			first := v.watch(t, uuid.New(), "jane")
			v.settle(t)
			first.Close()
			v.settle(t)
			kim := uuid.New()
			v.watch(t, kim, "kim")
			time.Sleep(renewFloor)
			v.settle(t)
			if got := len(holder.requests()); got != 1 {
				t.Errorf("the holder was asked %d times a floor after the first watch, want once: an unwatch "+
					"called off before it went out changed nothing at the holder", got)
			}
			time.Sleep(renewEvery + renewEvery/5 - renewFloor)
			v.settle(t)
			asked := holder.requests()
			if len(asked) != 2 || len(asked[1].Watchers) != 1 || asked[1].Watchers[0].Person != kim {
				t.Errorf("the next renewal named %+v (%d asks in all), want kim alone, at the renewals' pace",
					asked[len(asked)-1].Watchers, len(asked))
			}
		})
	})
}

// A NODE'S NEXT PROCESS NUMBERS ITS WATCHES PAST THIS ONE'S: the numbers a
// node's followers draw count up from the wall clock's nanoseconds as they
// started, so followers built later on the same node, a restarted process's,
// draw past every number the earlier ones drew, and the hub takes their
// watches rather than refusing them as overtaken until the old lease lapses.
//
// Mutation: count the numbers from zero, and the later followers draw below
// the earlier ones.
func TestANodesNextProcessNumbersItsWatchesPastThisOnes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		before := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
		var last int64
		for range 1000 {
			last = before.f.draw()
		}
		time.Sleep(time.Second)
		after := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
		if first := after.f.draw(); first <= last {
			t.Errorf("followers built a second later drew %d first, at or below the earlier ones' %d", first, last)
		}
	})
}

// transit is a viewer's client of the broker that can hold the next request
// handed to it in transit past its asker's wait: the asker hears nothing, and
// the request reaches the holder, its reply read by nobody, when
// [transit.land] lets it.
type transit struct {
	*listens
	mu      sync.Mutex
	holding chan struct{}
	late    []lateAsk
}

// lateAsk is a request held in transit: its subject and its bytes.
type lateAsk struct {
	subject string
	request []byte
}

func (q *transit) AskEach(ctx context.Context, subject string, request []byte, each func(reply []byte) bool) error {
	q.mu.Lock()
	hold := q.holding != nil
	if hold {
		close(q.holding)
		q.holding = nil
		q.late = append(q.late, lateAsk{subject: subject, request: slices.Clone(request)})
	}
	q.mu.Unlock()
	if !hold {
		return q.listens.AskEach(ctx, subject, request, each)
	}
	<-ctx.Done()
	return nil
}

// holdNext holds the next request handed to the client in transit, and is a
// channel closed once it is held.
func (q *transit) holdNext() <-chan struct{} {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.holding = make(chan struct{})
	return q.holding
}

// land delivers every request held in transit and waits for the holder's
// answer to each, which nobody reads.
func (q *transit) land(t *testing.T) {
	t.Helper()
	q.mu.Lock()
	late := q.late
	q.late = nil
	q.mu.Unlock()
	for _, a := range late {
		ctx, cancel := context.WithTimeout(t.Context(), askBudget)
		answered := 0
		err := q.listens.AskEach(ctx, a.subject, a.request, func([]byte) bool {
			answered++
			return false
		})
		cancel()
		if err != nil || answered != 1 {
			t.Fatalf("a request held in transit landed and was answered %d times (%v), want once", answered, err)
		}
	}
}

// A WATCH OR AN UNWATCH LANDING LATE NEVER UNDOES A NEWER ONE OF ITS NODE: the
// job's last stream closes and its follower's unwatch is held in transit past
// its wait, the follower going; a stream opened next starts a new follower,
// whose watch the hub takes, and the old unwatch, landing after it, leaves the
// job watched. Then that follower's renewal is held in transit, its last
// stream closes, and its unwatch goes out though the renewal was never
// answered; the renewal, landing after the unwatch, takes no lease back. Each
// is ordered by the number its node drew as it decided it.
//
// Mutations, each red: have the hub apply every watch and unwatch whatever its
// number; unwatch only where the last reply took a lease.
func TestAWatchOrAnUnwatchLandingLateNeverUndoesANewerOneOfItsNode(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		h := holderRig(t, broker)
		q := &transit{listens: &listens{Queue: startedClient(t, broker)}}
		records := &recordsOf{run: running(), found: true}
		f, err := NewFollowers(t.Context(), FleetOptions{Node: viewAsker, Broker: q,
			Leases: &seatLease{owner: viewOwner}, Wires: suiteWires(), Records: records})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close(context.WithoutCancel(t.Context())) })
		v := &viewer{f: f, q: q.listens, records: records}
		first := v.watch(t, uuid.New(), "jane")
		v.settle(t)
		if !watched(t, h) {
			t.Fatal("the job is not watched for its first stream")
		}
		unwatch := q.holdNext()
		first.Close()
		<-unwatch
		time.Sleep(askBudget)
		v.settle(t)
		second := v.watch(t, uuid.New(), "kim")
		v.settle(t)
		q.land(t)
		if got := q.count(); got != 2 || !watched(t, h) {
			t.Errorf("the old follower's unwatch, landing after the next follower's watch (%d subscriptions), "+
				"left the job watched %v; want it watched", got, watched(t, h))
		}
		renewal := q.holdNext()
		<-renewal
		second.Close()
		time.Sleep(askBudget)
		v.settle(t)
		if watched(t, h) {
			t.Fatal("the job is still watched once its last stream closed with its renewal unanswered")
		}
		q.land(t)
		if watched(t, h) {
			t.Error("a renewal landing after its follower's unwatch took the lease back for nobody")
		}
	})
}

// A FIRST WATCH LANDING AFTER ITS UNWATCH TAKES NO LEASE: a follower's first
// watch is held in transit past its asker's wait, the job's stream closes, and
// the follower's unwatch reaches a hub holding no lease of its node; the
// watch, landing after it, is overtaken, so the job stays unwatched rather
// than showing its screen to the fleet for a lease's lapse with nobody
// watching.
//
// Mutations, each red: have the hub remember only an unwatch that dropped a
// lease, and the late watch takes one; unwatch only where the last reply took
// a lease, and the same.
func TestAFirstWatchLandingAfterItsUnwatchTakesNoLease(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		h := holderRig(t, broker)
		q := &transit{listens: &listens{Queue: startedClient(t, broker)}}
		records := &recordsOf{run: running(), found: true}
		f, err := NewFollowers(t.Context(), FleetOptions{Node: viewAsker, Broker: q,
			Leases: &seatLease{owner: viewOwner}, Wires: suiteWires(), Records: records})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close(context.WithoutCancel(t.Context())) })
		v := &viewer{f: f, q: q.listens, records: records}
		held := q.holdNext()
		first := v.watch(t, uuid.New(), "jane")
		<-held
		first.Close()
		time.Sleep(askBudget)
		v.settle(t)
		if watched(t, h) {
			t.Fatal("the job is watched though its first watch never landed and its stream closed")
		}
		q.land(t)
		if watched(t, h) {
			t.Error("a first watch landing after its follower's unwatch took a lease for nobody")
		}
	})
}

// A NODE ASKS ONE LAUNCH'S HOLDER AT MOST ONCE A FLOOR, WHICHEVER FOLLOWER
// ASKS: a person's stream of the job opened and closed again and again, each
// follower gone, its unwatch answered, before the next stream starts another,
// leaves every two of the node's asks of the launch's holder, watches and
// unwatches alike, at least renewFloor apart; each unwatch waits its turn and
// goes out.
//
// Mutations, each red: ask without the node's pace, and each follower's watch
// and unwatch, and the next one's watch, reach the holder at once; pace each
// follower's own asks alone, and each follower's first watch reaches the
// holder at once after the last one's unwatch.
func TestANodeAsksOneLaunchsHolderAtMostOnceAFloor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		modes := make(chan viewMode, 8)
		var mu sync.Mutex
		var asked []time.Time
		serveHolder(t, broker, viewOwner, func(req viewRequest) *viewReply {
			mu.Lock()
			asked = append(asked, time.Now())
			mu.Unlock()
			modes <- req.Mode
			return &viewReply{Answer: answerReady, Hub: "hub-1", N: 1, View: &View{Outcome: OutcomeReady}}
		})
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
		const rounds = 3
		person := uuid.New()
		for round := range rounds {
			s := v.watch(t, person, "jane")
			if mode := <-modes; mode != modeWatch {
				t.Fatalf("round %d: the holder was asked %s first, want a watch", round, mode)
			}
			v.settle(t)
			s.Close()
			if mode := <-modes; mode != modeUnwatch {
				t.Fatalf("round %d: the holder was asked %s once the stream closed, want an unwatch", round, mode)
			}
			v.settle(t)
		}
		if got := v.q.count(); got != rounds {
			t.Errorf("%d rounds started %d followers, want one each, the last gone before the next", rounds, got)
		}
		mu.Lock()
		defer mu.Unlock()
		for i := 1; i < len(asked); i++ {
			if gap := asked[i].Sub(asked[i-1]); gap < renewFloor {
				t.Errorf("asks %d and %d of the launch's holder came %v apart, want at least %v: %v", i, i+1, gap,
					renewFloor, asked)
			}
		}
	})
}

// A FIRST WATCH WHOSE STREAM LEFT WHILE IT WAITED ITS TURN ASKS NOTHING: the
// job's last stream closes and its follower's unwatch goes out, the follower
// going; within the floor a stream opens, its new follower's first watch
// waiting its turn, and closes again. That watch would name nobody, so it is
// never asked: at its turn the holder is asked nothing, neither a watch naming
// nobody nor an unwatch, holds no lease of the node and has broadcast nothing
// since the unwatch landed; and the turn goes back, so a stream opened then
// is watched at once.
//
// Mutations, each red: ask a watch whatever people it names, and the new
// follower's takes a lease for nobody; hand back only a turn whose follower
// owes an unwatch, and the next stream's first watch waits a floor.
func TestAFirstWatchWhoseStreamLeftWhileItWaitedItsTurnAsksNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		h := holderRig(t, broker)
		heard := listenTo(t, broker, job)
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
		first := v.watch(t, uuid.New(), "jane")
		v.settle(t)
		if !watched(t, h) {
			t.Fatal("the job is not watched for its first stream")
		}
		first.Close()
		time.Sleep(renewFloor)
		v.settle(t)
		if watched(t, h) {
			t.Fatal("the job is still watched a floor after its last stream closed")
		}
		asked, landed := v.q.asked(), len(heard.all(t))
		second := v.watch(t, uuid.New(), "kim")
		v.settle(t)
		if got := v.q.count(); got != 2 || v.q.asked() != asked {
			t.Fatalf("the stream opened next made %d subscriptions in all and asked %d times, want a second "+
				"follower whose first watch waits its turn", got, v.q.asked()-asked)
		}
		second.Close()
		time.Sleep(renewFloor)
		v.settle(t)
		if watched(t, h) {
			t.Error("the hub holds a lease of the node once the new follower's turn came, taken for nobody")
		}
		if got := v.q.asked() - asked; got != 0 {
			t.Errorf("the holder was asked %d times by the new follower's turn, want none: no watch naming "+
				"nobody and no unwatch", got)
		}
		if got := heard.all(t)[landed:]; len(got) > 0 {
			t.Errorf("the hub broadcast%s once the unwatch landed, nobody watching", kinds(got))
		}
		v.watch(t, uuid.New(), "lee")
		v.settle(t)
		if got := v.q.asked() - asked; got != 1 || !watched(t, h) {
			t.Errorf("a stream opened as the new follower's turn came had the holder asked %d times, watched "+
				"%v; want its first watch asked at once, at the turn handed back", got, watched(t, h))
		}
	})
}

// A RENEWAL WHOSE PEOPLE LEFT WHILE IT WAITED HANDS ITS TURN TO THE UNWATCH:
// the job's last stream closes, and while its follower's unwatch is out a
// stream opens, calling it off, so the follower renews as soon as the node's
// pace allows; that stream closes while the renewal waits its turn. The
// renewal would name nobody, so it is never asked, and the unwatch the
// follower then owes is asked at the instant the renewal's turn came, never
// a floor later.
//
// Mutations, each red: ask a watch whatever people it names, and a watch
// naming nobody reaches the holder, its unwatch a floor later; keep the
// renewal's turn rather than hand it back, and the unwatch goes a floor later.
func TestARenewalWhosePeopleLeftWhileItWaitedHandsItsTurnToTheUnwatch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		type stamped struct {
			at  time.Time
			req viewRequest
		}
		var mu sync.Mutex
		var asked []stamped
		serveHolder(t, broker, viewOwner, func(req viewRequest) *viewReply {
			mu.Lock()
			asked = append(asked, stamped{at: time.Now(), req: req})
			mu.Unlock()
			return &viewReply{Answer: answerReady, Hub: "hub-1", N: 1, View: &View{Outcome: OutcomeReady}}
		})
		asks := func() []stamped {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(asked)
		}
		q := &heldReplies{listens: &listens{Queue: startedClient(t, broker)}, answered: make(chan struct{})}
		records := &recordsOf{run: running(), found: true}
		f, err := NewFollowers(t.Context(), FleetOptions{Node: viewAsker, Broker: q,
			Leases: &seatLease{owner: viewOwner}, Wires: suiteWires(), Records: records})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close(context.WithoutCancel(t.Context())) })
		v := &viewer{f: f, q: q.listens, records: records}
		first := v.watch(t, uuid.New(), "jane")
		v.settle(t)
		q.armed.Store(true)
		first.Close()
		<-q.answered
		out := time.Now()
		second := v.watch(t, uuid.New(), "kim")
		v.settle(t)
		if got := len(asks()); got != 2 {
			t.Fatalf("the holder was asked %d times once a stream rejoined the follower whose unwatch was out, "+
				"want 2, a watch and that unwatch, the renewal waiting its turn", got)
		}
		second.Close()
		for range 2 {
			time.Sleep(renewFloor)
			v.settle(t)
		}
		var unwatched []time.Duration
		for _, a := range asks()[2:] {
			switch {
			case a.req.Mode == modeWatch && len(a.req.Watchers) == 0 && a.req.More == 0:
				t.Errorf("a watch naming nobody reached the holder %v after the unwatch called off went out",
					a.at.Sub(out))
			case a.req.Mode == modeUnwatch:
				unwatched = append(unwatched, a.at.Sub(out))
			}
		}
		if len(unwatched) != 1 || unwatched[0] != renewFloor {
			t.Errorf("the follower unwatched %v after the unwatch called off went out, want once, %v after it: "+
				"at the turn the renewal handed back", unwatched, renewFloor)
		}
	})
}

// A TURN HANDED BACK FREES ONLY ITSELF: a turn the node's pace counted and
// had handed back, no ask begun in it, lets the launch's next ask go at once;
// and one handed back only after the next ask counted its own turn, a floor
// later, leaves that turn standing, so the ask after it still waits a floor.
// A renewal stalled past the floor between its turn and its hand-back, while
// a follower the record ended unwatches the launch, hands back that late.
//
// Mutations, each red: hand a turn back whatever turn stands, and the late
// hand-back frees the newer turn, the ask after it going at once; hand
// nothing back, and the next ask waits a floor after the turn handed back.
func TestATurnHandedBackFreesOnlyItself(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var p pacer
		launch := uuid.MustParse(job)
		turn := func() time.Time {
			t.Helper()
			at, ok := p.wait(t.Context(), launch)
			if !ok {
				t.Fatal("the pace's wait ended counting no turn, its context alive")
			}
			return at
		}
		first := turn()
		p.handBack(launch, first)
		if next := turn(); !next.Equal(first) {
			t.Errorf("the ask after a turn handed back went out %v later, want at once", next.Sub(first))
		}
		stalled := turn()
		newer := turn()
		p.handBack(launch, stalled)
		if after := turn(); after.Sub(newer) != renewFloor {
			t.Errorf("the ask after a turn handed back late went out %v after the newer turn, want %v",
				after.Sub(newer), renewFloor)
		}
	})
}

// A PACE HANDS OUT THE TURN IT COUNTED, so a turn handed back frees its launch
// on the machine's clock as in a bubble. Inside one every reading of the clock
// at one instant is equal, so only a case outside one tells the instant the
// pace counted from a second reading of the clock; it waits for nothing, the
// launch's first turn being free, and reads no elapsed time.
//
// Mutation: have wait hand out a second reading of the clock rather than the
// instant it counted, and the turn handed back frees nothing.
func TestAPaceHandsOutTheTurnItCounted(t *testing.T) {
	t.Parallel()
	var p pacer
	launch := uuid.MustParse(job)
	turn, ok := p.wait(t.Context(), launch)
	if !ok {
		t.Fatal("the pace's wait ended counting no turn, its context alive")
	}
	p.handBack(launch, turn)
	p.mu.Lock()
	_, counted := p.began[launch]
	p.mu.Unlock()
	if counted {
		t.Error("the launch's turn still stands once the turn its wait handed out was handed back: wait " +
			"handed out another instant than the one it counted")
	}
}

// A FIFTH STREAM OF ONE PERSON SUPERSEDES THE OLDEST: the person's oldest
// stream of the job on the node ends superseded, their other three and
// everybody else's going on.
//
// Mutation: refuse the fifth stream, ending it at once, and the oldest is never
// ended.
func TestAFifthStreamOfOnePersonSupersedesTheOldest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		serveHolder(t, broker, viewOwner, readyAt("hub-1", &View{Outcome: OutcomeReady}))
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
		jane := uuid.New()
		other := v.watch(t, uuid.New(), "kim")
		var hers []*Stream
		for range MaxStreamsPerPerson + 1 {
			hers = append(hers, v.watch(t, jane, "jane"))
		}
		for i, s := range append(hers, other) {
			_, err := v.drain(t, s)
			var ended *Ended
			switch {
			case i == 0 && (!errors.As(err, &ended) || ended.Reason != types.WatchSuperseded):
				t.Errorf("the person's oldest stream ended %v, want superseded", err)
			case i != 0 && err != nil:
				t.Errorf("stream %d ended %v, want it going on", i, err)
			}
		}
	})
}

// ONLY THE RECORD ENDS A STREAM: the holder's not_running or no_screen for a
// launch the record runs shows helper_silent and ends nothing; a record that
// cannot be read ends nothing; a run parked on a question holding its box
// shows box_paused and goes on; and only the record naming another launch
// ends the stream not_running, carrying the refusal a watch meets now, its
// status.
//
// Mutations, each red: end on the holder's word; end at the park.
func TestOnlyTheRecordEndsAStream(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		holder := serveHolder(t, broker, viewOwner, readyAt("hub-1", &View{Outcome: OutcomeReady}))
		records := &recordsOf{run: running(), found: true}
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, records)
		s := v.watch(t, uuid.New(), "jane")
		if _, err := v.drain(t, s); err != nil {
			t.Fatal(err)
		}
		renewal := func(step string, want ViewOutcome) {
			t.Helper()
			time.Sleep(renewEvery + renewEvery/5)
			records, err := v.drain(t, s)
			if err != nil {
				t.Fatalf("%s: the stream ended %v", step, err)
			}
			if got := lastView(records); want != "" && (got == nil || got.Outcome != want) {
				t.Errorf("%s: the stream shows %v, want %s", step, got, want)
			}
		}
		holder.answering(says(answerNotRunning, nil))
		renewal("the holder holding no opening of the job", OutcomeHelperSilent)
		holder.answering(says(answerReady, &View{Outcome: OutcomeReady}))
		renewal("the holder ready again", OutcomeReady)
		holder.answering(says(answerNoScreen, nil))
		renewal("the holder serving no screen", OutcomeHelperSilent)
		records.set(running(), true, errors.New("the store is unreachable"))
		renewal("a record that cannot be read", "")
		parked := runOf(sandbox.StatusAwaiting, readyBrowser(158))
		parked.SandboxID, parked.UpdatedAt = "box-1", time.Now().UTC()
		records.set(parked, true, nil)
		renewal("the run parked on a question", OutcomeBoxPaused)
		renewal("the run still parked", "")
		replaced := running()
		replaced.LaunchID = otherJob
		records.set(replaced, true, nil)
		time.Sleep(renewEvery + renewEvery/5)
		_, err := v.drain(t, s)
		var ended *Ended
		if !errors.As(err, &ended) || ended.Reason != types.WatchNotRunning || ended.Unwatchable == nil ||
			ended.Unwatchable.Outcome != OutcomeNotRunning || ended.Unwatchable.Status != sandbox.StatusReplaced {
			t.Errorf("a record naming another launch ended the stream %v, want not_running (replaced)", err)
		}
	})
}

// A DECIDED ENDING ENDS THE STREAM, never shown as a relay unheard first: a
// person's stop decided on a running record, which says running until the job
// is over, ends it not_running, ended, at the renewal its hub's `closed` brings
// forward, asking the holder no watch; and one decided while a renewal is out,
// which read the record before and hears the holder's not_running after the
// job's opening closed, ends it at that renewal. Each case is a viewer of its
// own, so no earlier stream's unwatch holds its node's turn ([pacer]).
//
// Mutations, each red: judge the record by its status alone; name the record's
// own status for its decided ending; take the holder's not_running without
// reading the record again (the stop during a renewal).
func TestAStreamEndsOnceItsRunsEndingIsDecided(t *testing.T) {
	t.Parallel()
	endedThen := func(t *testing.T, when string, shown []Record, err error) {
		t.Helper()
		var ended *Ended
		if !errors.As(err, &ended) || ended.Reason != types.WatchNotRunning || ended.Unwatchable == nil ||
			ended.Unwatchable.Outcome != OutcomeNotRunning || ended.Unwatchable.Status != StatusEnded {
			t.Errorf("a stop decided %s left the stream %v, showing %v, want it ended not_running (%s) then",
				when, err, lastView(shown), StatusEnded)
		}
	}
	t.Run("as it lands", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			broker, holder, records, v, s := followingReady(t)
			before := watchesAsked(holder)
			// THE STOP AS IT LANDS: decided on the record, which says running
			// until the job is over, then the job's opening closed, and its hub
			// with it, which says so once; the holder answers not_running.
			records.set(stopped(running()), true, nil)
			holder.answering(says(answerNotRunning, nil))
			time.Sleep(renewFloor)
			out := newLiveOut(t, broker)
			out.send(t, out.raw(t, liveMessage{Hub: "hub-1", N: 2, Kind: liveClosed}))
			shown, err := v.drain(t, s)
			endedThen(t, "and its hub closed", shown, err)
			if got := watchesAsked(holder) - before; got != 0 {
				t.Errorf("the holder was asked to watch %d times once the stop was decided, want the record "+
					"alone to decide", got)
			}
		})
	})
	t.Run("while a renewal is out", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			_, holder, records, v, s := followingReady(t)
			// THE STOP LANDS AS THE NEXT RENEWAL ASKS, having read the record
			// before the decision: the holder, the job's opening closed by
			// then, answers not_running.
			landed := make(chan struct{})
			var once sync.Once
			holder.answering(func(viewRequest) *viewReply {
				once.Do(func() {
					records.set(stopped(running()), true, nil)
					close(landed)
				})
				return &viewReply{Answer: answerNotRunning}
			})
			<-landed
			shown, err := v.drain(t, s)
			endedThen(t, "while a renewal was out", shown, err)
		})
	})
}

// renewedOpen waits out a renewal of v's follower and drains s, which must
// still be open, its last view showing want where want is not "": only inside
// a bubble, whose clock the wait moves on at once.
//
//fixedwait:bubble
func renewedOpen(t *testing.T, v *viewer, s *Stream, step string, want ViewOutcome) {
	t.Helper()
	time.Sleep(renewEvery + renewEvery/5)
	shown, err := v.drain(t, s)
	if err != nil {
		t.Fatalf("%s ended the stream %v, want it open", step, err)
	}
	if got := lastView(shown); want != "" && (got == nil || got.Outcome != want) {
		t.Errorf("%s: the stream shows %v, want %s", step, got, want)
	}
}

// A STREAM STAYS OPEN THROUGH ITS RUN'S COLLECTION: the record a collection
// claimed for its job's completion, naming its box with no pause stamped yet,
// shows box_paused, asking the holder no watch, as do the stamp, the job's
// opening closing and the park; the record naming the next launch, or
// releasing the box, ends it not_running. A renewal hearing no screen after a
// cap's claim closed the opening reads the claim and shows box_paused, never
// helper_silent; a watch asked during the collection is admitted, box_paused;
// a stop decided during it ends the stream not_running, ended.
//
// Mutations, each red: judge a claim by its pause's stamp alone
// (sandbox.PendingRun.HeldSince); judge a kept box before a decided ending;
// believe the holder's no screen without reading the record again.
func TestAStreamStaysOpenThroughItsRunsCollection(t *testing.T) {
	t.Parallel()
	t.Run("claimed, stamped, closed and parked, then the next launch", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			broker, holder, records, v, s := followingReady(t)
			before := watchesAsked(holder)
			records.set(claimed(running()), true, nil)
			renewedOpen(t, v, s, "the record its collection claimed, no pause stamped", OutcomeBoxPaused)
			stamped := claimed(running())
			stamped.PausedAt = time.Now().UTC()
			records.set(stamped, true, nil)
			renewedOpen(t, v, s, "the pause stamped", "")
			// THE JOB'S OPENING CLOSES once the read is over, and its hub says
			// so once: the holder serves no screen for the job.
			holder.answering(says(answerNotRunning, nil))
			out := newLiveOut(t, broker)
			out.send(t, out.raw(t, liveMessage{Hub: "hub-1", N: 2, Kind: liveClosed}))
			time.Sleep(renewFloor)
			if shown, err := v.drain(t, s); err != nil {
				t.Fatalf("the job's opening closing ended the stream %v, showing %v", err, lastView(shown))
			}
			parked := stamped
			parked.Status, parked.UpdatedAt = sandbox.StatusAwaiting, time.Now().UTC()
			records.set(parked, true, nil)
			renewedOpen(t, v, s, "the run parked on its question", "")
			if got := watchesAsked(holder) - before; got != 0 {
				t.Errorf("the holder was asked to watch %d times once the collection claimed the run, want the "+
					"record alone to decide", got)
			}
			next := running()
			next.LaunchID = otherJob
			records.set(next, true, nil)
			time.Sleep(renewEvery + renewEvery/5)
			_, err := v.drain(t, s)
			var ended *Ended
			if !errors.As(err, &ended) || ended.Reason != types.WatchNotRunning || ended.Unwatchable == nil ||
				ended.Unwatchable.Status != sandbox.StatusReplaced {
				t.Errorf("the record naming the next launch ended the stream %v, want not_running (%s)", err,
					sandbox.StatusReplaced)
			}
		})
	})
	t.Run("a park that releases the box", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			_, _, records, v, s := followingReady(t)
			records.set(claimed(running()), true, nil)
			renewedOpen(t, v, s, "the record its collection claimed", OutcomeBoxPaused)
			// A PARK KEEPING NO PAUSED BOX tears the box down and releases it
			// from the record, which parks on with none.
			released := claimed(running())
			released.Status, released.SandboxID = sandbox.StatusAwaiting, ""
			records.set(released, true, nil)
			time.Sleep(renewEvery + renewEvery/5)
			_, err := v.drain(t, s)
			var ended *Ended
			if !errors.As(err, &ended) || ended.Reason != types.WatchNotRunning || ended.Unwatchable == nil ||
				ended.Unwatchable.Status != sandbox.StatusAwaiting {
				t.Errorf("the record releasing the box ended the stream %v, want not_running (%s)", err,
					sandbox.StatusAwaiting)
			}
		})
	})
	t.Run("a cap's claim heard during a renewal", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			_, holder, records, v, s := followingReady(t)
			// THE CAP'S CLAIM LANDS AS THE NEXT RENEWAL ASKS, which read the
			// record running: a cap's collection closes the job's opening
			// before it reads the box, so the holder answers not_running.
			landed := make(chan struct{})
			var once sync.Once
			holder.answering(func(viewRequest) *viewReply {
				once.Do(func() {
					records.set(claimed(running()), true, nil)
					close(landed)
				})
				return &viewReply{Answer: answerNotRunning}
			})
			<-landed
			shown, err := v.drain(t, s)
			if err != nil || lastView(shown) == nil || lastView(shown).Outcome != OutcomeBoxPaused {
				t.Fatalf("a cap's claim heard during a renewal left the stream %v, showing %v, want it open "+
					"showing %s", err, lastView(shown), OutcomeBoxPaused)
			}
			for _, r := range shown {
				if r.View != nil && r.View.Outcome != OutcomeBoxPaused {
					t.Errorf("the stream showed %s once the claim was made, want %s alone", r.View.Outcome,
						OutcomeBoxPaused)
				}
			}
		})
	})
	t.Run("a watch asked during the collection", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			broker := memory.NewBroker()
			holder := serveHolder(t, broker, viewOwner, says(answerReady, &View{Outcome: OutcomeReady}))
			v := newViewer(t, broker, &seatLease{owner: viewOwner},
				&recordsOf{run: claimed(running()), found: true})
			s := v.watch(t, uuid.New(), "kim")
			if shown, err := v.drain(t, s); err != nil || lastView(shown) == nil ||
				lastView(shown).Outcome != OutcomeBoxPaused {
				t.Fatalf("a watch asked during the collection shows %v (%v), want %s", lastView(shown), err,
					OutcomeBoxPaused)
			}
			renewedOpen(t, v, s, "a renewal during the collection", "")
			if asked := len(holder.requests()); asked != 0 {
				t.Errorf("the holder was asked %d times during the collection, want the record alone to decide",
					asked)
			}
		})
	})
	t.Run("a stop decided during the collection", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			_, _, records, v, s := followingReady(t)
			records.set(claimed(running()), true, nil)
			renewedOpen(t, v, s, "the record its collection claimed", OutcomeBoxPaused)
			records.set(stopped(claimed(running())), true, nil)
			time.Sleep(renewEvery + renewEvery/5)
			shown, err := v.drain(t, s)
			var ended *Ended
			if !errors.As(err, &ended) || ended.Reason != types.WatchNotRunning || ended.Unwatchable == nil ||
				ended.Unwatchable.Outcome != OutcomeNotRunning || ended.Unwatchable.Status != StatusEnded {
				t.Errorf("a stop decided during the collection left the stream %v, showing %v, want it ended "+
					"not_running (%s)", err, lastView(shown), StatusEnded)
			}
		})
	})
}

// A BOX THE RECORD KEEPS IS NEVER ASKED OF THE HOLDER: a record running again
// with its box stamped paused, a claim its collection handed back after the
// pause, shows box_paused and asks the holder no watch, renewal after
// renewal, and neither does the completion claimed again.
//
// Mutation: relay a running record whatever box it keeps, and the holder is
// asked to watch the paused box at every renewal.
func TestABoxTheRecordKeepsIsNeverAskedOfTheHolder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		_, holder, records, v, s := followingReady(t)
		before := watchesAsked(holder)
		handedBack := running()
		handedBack.SandboxID, handedBack.PausedAt = "box-1", time.Now().UTC()
		records.set(handedBack, true, nil)
		renewedOpen(t, v, s, "the claim handed back after its pause", OutcomeBoxPaused)
		renewedOpen(t, v, s, "a renewal of the claim handed back", "")
		records.set(claimed(handedBack), true, nil)
		renewedOpen(t, v, s, "the completion claimed again", "")
		if got := watchesAsked(holder) - before; got != 0 {
			t.Errorf("the holder was asked to watch %d times for a box the record keeps paused, want none", got)
		}
	})
}

// A CLAIM HANDED BACK SHOWS NOTHING THE HOLDER SAID BEFORE IT: a collection
// whose read fails before the pause hands its claim back, running and naming
// its box with no pause stamped, which leaves the outcome to the holder again;
// while the renewal that reads it waits on the holder, the stream still shows
// box_paused, never the ready heard before the claim, then what the holder
// answers.
//
// Mutation: keep the holder's word across the record's verdict, and the
// stream shows the ready heard before the claim while the holder is asked.
func TestAClaimHandedBackShowsNothingTheHolderSaidBeforeIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		_, holder, records, v, s := followingReady(t)
		records.set(claimed(running()), true, nil)
		renewedOpen(t, v, s, "the record its collection claimed", OutcomeBoxPaused)
		// THE HOLDER IS HELD on the renewal that reads the claim handed back,
		// until the stream has been read.
		asked, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		holder.answering(func(viewRequest) *viewReply {
			once.Do(func() { close(asked) })
			<-release
			return &viewReply{Answer: answerHelperSilent, Hub: "hub-1", N: 2}
		})
		handedBack := running()
		handedBack.SandboxID = "box-1"
		records.set(handedBack, true, nil)
		<-asked
		shown, err := v.drain(t, s)
		if err != nil {
			t.Fatalf("the claim handed back ended the stream %v", err)
		}
		for _, r := range shown {
			if r.View != nil && r.View.Outcome != OutcomeBoxPaused {
				t.Errorf("while the holder was asked of the claim handed back, the stream showed %s, want "+
					"nothing new until the holder answers", r.View.Outcome)
			}
		}
		close(release)
		shown, err = v.drain(t, s)
		if err != nil || lastView(shown) == nil || lastView(shown).Outcome != OutcomeHelperSilent {
			t.Errorf("the holder's answer of the claim handed back left the stream %v, showing %v, want it "+
				"open showing %s", err, lastView(shown), OutcomeHelperSilent)
		}
	})
}

// A STREAM JOINING A CLAIM HANDED BACK IS HANDED WHAT THE JOB'S STREAMS KEEP:
// one opened while the renewal that reads the claim handed back waits on the
// holder is handed box_paused, the view the job's streams keep until the
// holder is heard again, before the frame taken before the claim, never that
// frame alone; then what the holder answers.
//
// Mutations, each red: show a joining stream only what the record or the
// holder's word decides, handing it the frame alone, and its reader takes the
// frame first; or nothing, and it shows nothing until the holder answers.
func TestAStreamJoiningAClaimHandedBackIsHandedWhatTheStreamsKeep(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		holder := serveHolder(t, broker, viewOwner, func(viewRequest) *viewReply {
			return &viewReply{Answer: answerReady, Hub: "hub-1", N: 1, View: &View{Outcome: OutcomeReady},
				Frame: frameAt("hub-1", 1, bootOf(1), 7).Frame}
		})
		records := &recordsOf{run: running(), found: true}
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, records)
		kim := v.watch(t, uuid.New(), "kim")
		if shown, err := v.drain(t, kim); err != nil || lastView(shown) == nil ||
			lastView(shown).Outcome != OutcomeReady || !slices.Equal(seqs(shown), []int64{7}) {
			t.Fatalf("the stream of the running job shows %v, frames %v (%v): want ready and frame 7",
				lastView(shown), seqs(shown), err)
		}
		records.set(claimed(running()), true, nil)
		renewedOpen(t, v, kim, "the record its collection claimed", OutcomeBoxPaused)
		// THE HOLDER IS HELD on the renewal that reads the claim handed back,
		// until the joining stream has been read.
		asked, release := make(chan struct{}), make(chan struct{})
		letGo := sync.OnceFunc(func() { close(release) })
		t.Cleanup(letGo)
		var once sync.Once
		holder.answering(func(viewRequest) *viewReply {
			once.Do(func() { close(asked) })
			<-release
			return &viewReply{Answer: answerHelperSilent, Hub: "hub-1", N: 2}
		})
		handedBack := running()
		handedBack.SandboxID = "box-1"
		records.set(handedBack, true, nil)
		<-asked
		lee := v.watch(t, uuid.New(), "lee")
		shown, err := v.drain(t, lee)
		if err != nil || len(shown) != 2 || shown[0].View == nil || shown[0].View.Outcome != OutcomeBoxPaused ||
			!slices.Equal(seqs(shown), []int64{7}) {
			first := "nothing"
			switch {
			case len(shown) > 0 && shown[0].View != nil:
				first = "view " + string(shown[0].View.Outcome)
			case len(shown) > 0:
				first = "a frame"
			}
			t.Errorf("a stream joining the claim handed back took %s first, of %d records, frames %v (%v): "+
				"want box_paused, then frame 7", first, len(shown), seqs(shown), err)
		}
		letGo()
		shown, err = v.drain(t, lee)
		if err != nil || len(shown) != 1 || lastView(shown) == nil || lastView(shown).Outcome != OutcomeHelperSilent {
			t.Errorf("the holder's answer handed the joined stream %d records, showing %v (%v): want %s alone",
				len(shown), lastView(shown), err, OutcomeHelperSilent)
		}
	})
}

// A STREAM JOINING WHILE A RENEWAL ASKS IS HANDED WHAT THE JOB SHOWS: a stream
// joining while a renewal of the running job waits on the holder is handed
// what the job's streams show, the holder's ready, at once.
//
// Mutation: hand a joining stream a view only where the record decides one,
// and the stream joining then is handed none until the holder's word changes.
func TestAStreamJoiningWhileARenewalAsksIsHandedWhatTheJobShows(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		_, holder, _, v, _ := followingReady(t)
		asked, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		holder.answering(func(viewRequest) *viewReply {
			once.Do(func() { close(asked) })
			<-release
			return &viewReply{Answer: answerReady, Hub: "hub-1", N: 1, View: &View{Outcome: OutcomeReady}}
		})
		<-asked
		joined := v.watch(t, uuid.New(), "lee")
		shown, err := v.drain(t, joined)
		if err != nil || lastView(shown) == nil || lastView(shown).Outcome != OutcomeReady {
			t.Errorf("a stream joining while a renewal waited on the holder was handed %v (%v), want %s",
				lastView(shown), err, OutcomeReady)
		}
		close(release)
	})
}

// A JOB LOST WITH A BOX NOTHING READS AGAIN ENDS ITS WATCH AT ITS CLAIM: its
// round goes on in a box of its own, so its record keeps no box, and the claim
// ends the stream not_running, resumed, whether the loss is the collection's,
// recorded on its claim, or its waiter's, claimed after; a claim whose loss
// left its box keeps the stream open, box_paused.
//
// Mutations, each red: keep a lost job's box whatever its loss; keep none.
func TestAJobLostWithABoxNothingReadsAgainEndsItsWatchAtItsClaim(t *testing.T) {
	t.Parallel()
	lostTo := func(run sandbox.PendingRun, cause sandbox.LossCause) sandbox.PendingRun {
		run.Lost = &sandbox.JobLoss{Cause: cause, Node: "node-b", At: time.Now().UTC()}
		return run
	}
	endedResumed := func(t *testing.T, step string, shown []Record, err error) {
		t.Helper()
		var ended *Ended
		if !errors.As(err, &ended) || ended.Reason != types.WatchNotRunning || ended.Unwatchable == nil ||
			ended.Unwatchable.Outcome != OutcomeNotRunning || ended.Unwatchable.Status != sandbox.StatusResumed {
			t.Errorf("%s left the stream %v, showing %v, want it ended not_running (%s)", step, err,
				lastView(shown), sandbox.StatusResumed)
		}
	}
	t.Run("lost on its collection's claim", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			_, _, records, v, s := followingReady(t)
			records.set(claimed(running()), true, nil)
			renewedOpen(t, v, s, "the record its collection claimed", OutcomeBoxPaused)
			records.set(lostTo(claimed(running()), sandbox.LossLaunchNodeStoreSilent), true, nil)
			time.Sleep(renewEvery + renewEvery/5)
			shown, err := v.drain(t, s)
			endedResumed(t, "a loss its collection recorded on its claim", shown, err)
		})
	})
	t.Run("lost by its waiter, then claimed", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			_, _, records, v, s := followingReady(t)
			records.set(lostTo(running(), sandbox.LossBoxGone), true, nil)
			renewedOpen(t, v, s, "the job its waiter recorded lost", "")
			records.set(lostTo(claimed(running()), sandbox.LossBoxGone), true, nil)
			time.Sleep(renewEvery + renewEvery/5)
			shown, err := v.drain(t, s)
			endedResumed(t, "the claim of a job lost with its box", shown, err)
		})
	})
	t.Run("lost leaving its box", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			_, _, records, v, s := followingReady(t)
			records.set(lostTo(claimed(running()), sandbox.LossEngineRestarted), true, nil)
			renewedOpen(t, v, s, "the claim of a job whose loss left its box", OutcomeBoxPaused)
			renewedOpen(t, v, s, "a renewal of that claim", "")
		})
	})
}

// A STREAM'S VIEW TELLS WHAT THE STATE READ TELLS: once the hub showed kim
// holding the browser, kim's stream tells under every outcome who controls it,
// and the rest of the hub's account of the box, as the state read tells kim:
// none of it under an outcome the record decides, a park's among them, nor
// under a holder silent or serving no screen, even one that follows the hub's
// own helper_silent; a stream the record ends shows nothing more; the page is
// the one the box last reported, one the hub broadcasts after a park included,
// its file chooser and select, a hold's, shown beside the hub's account alone.
//
// Mutations, each red: tell the hub's view taken before under every outcome;
// take the chooser or the select from the page; count two views the same that
// differ only in whether the hub's account is told, or only in their page.
func TestAStreamsViewTellsWhatTheStateReadTells(t *testing.T) {
	t.Parallel()
	kim := uuid.New()
	// THE HUB'S VIEW before each change: the box's page and the hub's whole
	// account of the box, kim holding the browser.
	hubView := func(outcome ViewOutcome) *View {
		since := time.Date(2026, 12, 9, 22, 42, 12, 0, time.UTC)
		return &View{Outcome: outcome, Running: browser.RunStateRunning, Boot: bootOf(1), Rev: 11,
			Tabs:        []browser.Tab{{ID: "t1", Title: "The ledger", URL: "https://example.com/ledger", Front: true}},
			Dialogs:     []browser.Dialog{{ID: "d1", Tab: "t1", Type: browser.DialogAlert, Message: "Saved"}},
			FileChooser: &browser.FileChooser{Tab: "t1"},
			Select:      &browser.Select{ID: "s1", Tab: "t1", Options: []browser.Option{{Value: "eur", Label: "Euro"}}},
			Checkin:     &Checkin{Connected: true, Supervisor: browser.SupervisorAnswering, Since: since},
			RelaySeen:   since, Watchers: []Watcher{{Person: kim, Name: "kim"}}, ControlServed: true,
			Control: &control.View{Phase: control.PhaseHeld, Epoch: 2, Owner: kim, Holder: "lead", Since: since}}
	}
	record := func(status string, b *types.ExecutorBrowser, shape func(*sandbox.PendingRun)) func() sandbox.PendingRun {
		return func() sandbox.PendingRun {
			run := runOf(status, b)
			shape(&run)
			return run
		}
	}
	as := func(*sandbox.PendingRun) {}
	parked := record(sandbox.StatusAwaiting, readyBrowser(158),
		func(r *sandbox.PendingRun) { r.SandboxID, r.UpdatedAt = "box-1", time.Now().UTC() })
	withheld := &types.ExecutorBrowser{State: browser.EnsureWithheld, Reason: browser.ReasonChromiumMissing,
		Cause: browser.CauseNotOnPath}
	// THE BOX'S NEXT PAGE, as its hub broadcasts it: the tab's title changed.
	nextPage := hubView(OutcomeReady)
	nextPage.Rev, nextPage.Tabs = 12, []browser.Tab{{ID: "t1", Title: "The ledger, saved",
		URL: "https://example.com/ledger", Front: true}}
	// THE HUB'S VIEW ONCE KIM HANDS THE BROWSER BACK: its control free.
	handedBack := hubView(OutcomeReady)
	handedBack.Control = &control.View{Phase: control.PhaseFree}
	cases := []struct {
		name string
		// from is the holder's answer the stream is first shown, nil for the
		// hub's ready; record and answer are the run's record and the holder's
		// answer from then on, nil to keep the running record and that answer;
		// next is a view the hub broadcasts once the stream shows the change;
		// hubs is whether the hub's own word tells the outcome.
		from, answer func(viewRequest) *viewReply
		record       func() sandbox.PendingRun
		next         *View
		want         ViewOutcome
		ends, hubs   bool
		// offered is whether kim's take is admitted, so that a browser a take
		// can hold is offered to her.
		offered bool
	}{
		{name: "a run parked on its question", record: parked, want: OutcomeBoxPaused},
		{name: "the box's next page, heard after the park", record: parked, next: nextPage, want: OutcomeBoxPaused},
		{name: "a run its collection claimed", record: record(sandbox.StatusResumed, readyBrowser(158),
			func(r *sandbox.PendingRun) { r.SandboxID = "box-1" }), want: OutcomeBoxPaused},
		{name: "a claim handed back after its pause", record: record(sandbox.StatusRunning, readyBrowser(158),
			func(r *sandbox.PendingRun) { r.SandboxID, r.PausedAt = "box-1", time.Now().UTC() }), want: OutcomeBoxPaused},
		{name: "a launch still starting", record: record(sandbox.StatusLaunching, readyBrowser(158), as),
			want: OutcomeLaunching},
		{name: "the next launch", record: record(sandbox.StatusRunning, readyBrowser(158),
			func(r *sandbox.PendingRun) { r.LaunchID = otherJob }), want: OutcomeNotRunning, ends: true},
		{name: "no browser", record: record(sandbox.StatusRunning, nil, as), want: OutcomeNoBrowser, ends: true},
		{name: "a browser withheld", record: record(sandbox.StatusRunning, withheld, as), want: OutcomeWithheld,
			ends: true},
		{name: "a browser below the floor", record: record(sandbox.StatusRunning,
			readyBrowser(browser.MinChromiumMajor-1), as), want: OutcomeLiveViewUnavailable, ends: true},
		{name: "a silent holder", answer: func(viewRequest) *viewReply { return nil }, want: OutcomeOwnerSilent},
		{name: "a holder serving no screen", answer: says(answerNoScreen, nil), want: OutcomeHelperSilent},
		{name: "a holder serving no screen after its hub's silence", from: says(answerHelperSilent,
			hubView(OutcomeHelperSilent)), answer: says(answerNoScreen, nil), want: OutcomeHelperSilent},
		{name: "a hub whose relay went silent", answer: says(answerHelperSilent, hubView(OutcomeHelperSilent)),
			want: OutcomeHelperSilent, hubs: true},
		{name: "a hub hearing its relay", want: OutcomeReady, hubs: true},
		// Both tell the browser free, nobody holding it, and offer it to kim,
		// whose take is admitted. Mutations, each red: name a free control's
		// holder on the stream alone; offer a browser only while it is held.
		{name: "kim's hold handed back", answer: says(answerReady, handedBack), want: OutcomeReady, hubs: true,
			offered: true},
	}
	covered := map[ViewOutcome]bool{}
	for _, c := range cases {
		covered[c.want] = true
	}
	for _, o := range ViewOutcomes {
		if !covered[o] {
			t.Errorf("no case holds a stream's view under %s to the state read's", o)
		}
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				broker := memory.NewBroker()
				leases := &seatLease{owner: viewOwner}
				first := says(answerReady, hubView(OutcomeReady))
				if c.from != nil {
					first = c.from
				}
				holder := serveHolder(t, broker, viewOwner, first)
				records := &recordsOf{run: running(), found: true}
				v := newViewer(t, broker, leases, records)
				s := v.watchTaking(t, kim, "kim", c.offered)
				shown, err := v.drain(t, s)
				last := lastView(shown)
				if err != nil || last == nil || last.Control == nil || !last.Control.You {
					t.Fatalf("the running job's stream shows %+v (%v), want kim holding the browser", last, err)
				}
				if c.record != nil {
					records.set(c.record(), true, nil)
				}
				if c.answer != nil {
					holder.answering(c.answer)
				}
				// A RENEWAL'S LONGEST WAIT, with its ask of a silent holder.
				time.Sleep(renewEvery + renewEvery/5 + askBudget)
				shown, err = v.drain(t, s)
				page := hubView(OutcomeReady)
				if c.next != nil && err == nil {
					// THE HUB'S NEXT VIEW, numbered past its reply's, heard once the
					// stream shows the change, so that its page alone is new.
					if before := lastView(shown); before == nil || before.Outcome != c.want {
						t.Fatalf("the stream shows %+v before the hub's next view, want %s", before, c.want)
					}
					page = c.next
					out := newLiveOut(t, broker)
					out.send(t, out.raw(t, liveMessage{Hub: "hub-1", N: 2, Kind: liveView, View: page}))
					more, merr := v.drain(t, s)
					shown, err = append(shown, more...), merr
				}
				run, found, _ := records.read()
				read, rerr := newReader(t, broker, leases).View(t.Context(), ViewQuery{Run: run, Found: found,
					TurnID: run.TurnID, LaunchID: uuid.MustParse(job), Viewer: kim, TakeAdmitted: c.offered})
				if rerr != nil || read.Outcome != c.want {
					t.Fatalf("the state read tells %s (%v), want %s", read.Outcome, rerr, c.want)
				}
				if c.ends {
					var ended *Ended
					if !errors.As(err, &ended) || ended.Unwatchable == nil || ended.Unwatchable.Outcome != c.want ||
						len(shown) > 0 {
						t.Errorf("the stream ended %v, showing %d records more, want it ended %s, showing nothing",
							err, len(shown), c.want)
					}
					return
				}
				if err != nil {
					t.Fatalf("the stream ended %v, want it open", err)
				}
				if newer := lastView(shown); newer != nil {
					last = newer
				}
				got, gerr := json.Marshal(last.Status)
				want, werr := json.Marshal(read)
				if gerr != nil || werr != nil {
					t.Fatal(errors.Join(gerr, werr))
				}
				if string(got) != string(want) || last.ControlServed != read.ControlServed {
					t.Errorf("the stream tells %s (control served %v), and the state read %s (%v): want one answer",
						got, last.ControlServed, want, read.ControlServed)
				}
				if (read.Control != nil) != c.hubs {
					t.Errorf("the state read tells control %+v, the hub's own word telling the outcome %v: want "+
						"kim's hold told beside it alone", read.Control, c.hubs)
				}
				if last.MayControl != c.offered || read.MayControl != c.offered {
					t.Errorf("the stream offers kim the browser %v and the state read %v, want %v",
						last.MayControl, read.MayControl, c.offered)
				}
				if !slices.Equal(last.Tabs, page.Tabs) || !slices.Equal(last.Dialogs, page.Dialogs) ||
					last.Boot != page.Boot || last.Rev != page.Rev {
					t.Errorf("the stream shows tabs %+v, dialogs %+v, boot %q and rev %d, want the page as the box "+
						"last reported it", last.Tabs, last.Dialogs, last.Boot, last.Rev)
				}
				if chooser := last.FileChooser; (chooser != nil) != c.hubs ||
					(chooser != nil && *chooser != *page.FileChooser) {
					t.Errorf("the stream shows file chooser %+v, the hub's account told %v: want the box's %+v "+
						"beside it alone", chooser, c.hubs, *page.FileChooser)
				}
				if offered := last.Select; (offered != nil) != c.hubs ||
					(offered != nil && !reflect.DeepEqual(*offered, *page.Select)) {
					t.Errorf("the stream shows select %+v, the hub's account told %v: want the box's %+v beside it "+
						"alone", offered, c.hubs, *page.Select)
				}
			})
		})
	}
}

// A RECORD'S END CARRIES THE REFUSAL A WATCH MEETS NOW: a stream opened on a
// launch still starting ends no_browser once the record says its browser was
// withheld, or ready below the floor, carrying what Followers.Admit refuses a
// watch of that record with before any stream (the outcome, the record's
// browser and the floor), so the end can be written as that refusal is.
//
// Mutations, each red: end no_browser without the refusal; end it with the
// record's browser left out.
func TestARecordsEndCarriesTheRefusalAWatchMeetsNow(t *testing.T) {
	t.Parallel()
	withheld := &types.ExecutorBrowser{State: browser.EnsureWithheld, Reason: browser.ReasonChromiumMissing,
		Cause: browser.CauseNotOnPath}
	below := readyBrowser(browser.MinChromiumMajor - 1)
	for _, c := range []struct {
		name    string
		browser *types.ExecutorBrowser
		want    ViewOutcome
	}{
		{"its browser withheld", withheld, OutcomeWithheld},
		{"its browser below the floor", below, OutcomeLiveViewUnavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				broker := memory.NewBroker()
				serveHolder(t, broker, viewOwner, readyAt("hub-1", &View{Outcome: OutcomeReady}))
				records := &recordsOf{run: runOf(sandbox.StatusLaunching, nil), found: true}
				v := newViewer(t, broker, &seatLease{owner: viewOwner}, records)
				s := v.watch(t, uuid.New(), "jane")
				if _, err := v.drain(t, s); err != nil {
					t.Fatalf("a launch still starting ended the stream %v", err)
				}
				records.set(runOf(sandbox.StatusRunning, c.browser), true, nil)
				time.Sleep(renewEvery + renewEvery/5)
				_, err := v.drain(t, s)
				var ended *Ended
				if !errors.As(err, &ended) || ended.Reason != types.WatchNoBrowser {
					t.Fatalf("the stream ended %v, want no_browser", err)
				}
				_, refused := v.f.Admit(WatchSpec{Run: runOf(sandbox.StatusRunning, c.browser), Found: true,
					LaunchID: uuid.MustParse(job), Session: uuid.New(), Person: uuid.New(), Name: "kim"})
				var before *Unwatchable
				if !errors.As(refused, &before) {
					t.Fatalf("a watch of that record was answered %v, want refused", refused)
				}
				if got := ended.Unwatchable; got == nil || got.Outcome != c.want || got.Floor != before.Floor ||
					got.Status != before.Status || got.Browser == nil || *got.Browser != *before.Browser {
					t.Errorf("the stream ended carrying %+v, want the refusal before any stream, %+v", got, before)
				}
			})
		})
	}
}

// A SEAT MOVED TO ANOTHER NODE IS FOLLOWED THERE: the old hub's `closed` has
// the follower ask again at once, the seat's lease now naming the new
// holder's incarnation, whose hub is followed from then on, its numbers
// counted afresh from one however far the old hub's had gone, and the old
// hub's later messages show nothing.
//
// Mutations, each red: keep the first hub a reply named, and the new holder's
// frames show nothing while the old one's do; keep the old hub's numbers
// across the move, and the new hub's first view and frame, numbered below
// them, show nothing.
func TestASeatMovedToAnotherNodeIsFollowedThere(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		leases := &seatLease{owner: viewOwner}
		old := serveHolder(t, broker, viewOwner, readyAt("hub-b", &View{Outcome: OutcomeReady}))
		const next = "node-c:7a2e4c10-0000-4000-8000-0000000000c2"
		moved := serveHolder(t, broker, next, readyAt("hub-c", &View{Outcome: OutcomeReady,
			Running: browser.RunStateRunning}))
		v := newViewer(t, broker, leases, &recordsOf{run: running(), found: true})
		s := v.watch(t, uuid.New(), "jane")
		if _, err := v.drain(t, s); err != nil {
			t.Fatal(err)
		}
		// THE OLD HUB'S NUMBERS GO FAR past the new hub's first: its view at
		// #39 and its frame at #40 are taken.
		out := newLiveOut(t, broker)
		out.send(t, out.raw(t, liveMessage{Hub: "hub-b", N: 39, Kind: liveView,
			View: &View{Outcome: OutcomeHelperSilent}}))
		out.send(t, out.raw(t, frameAt("hub-b", 40, bootOf(1), 5)))
		if records, err := v.drain(t, s); err != nil || !slices.Equal(seqs(records), []int64{5}) {
			t.Fatalf("the old hub's frame #40 handed the stream frames %v (%v), want frame 5", seqs(records), err)
		}
		// THE GAP BEFORE #39 had the old holder asked again a second later.
		time.Sleep(renewFloor)
		v.settle(t)
		leases.set(next)
		old.answering(says(answerMoved, nil))
		out.send(t, out.raw(t, liveMessage{Hub: "hub-b", N: 41, Kind: liveClosed}))
		time.Sleep(renewFloor)
		v.settle(t)
		if got := len(moved.requests()); got != 1 {
			t.Fatalf("the seat's new holder was asked %d times once the old hub closed, want once", got)
		}
		out.send(t, out.raw(t, frameAt("hub-b", 42, bootOf(1), 7)))
		out.send(t, out.raw(t, frameAt("hub-c", 2, bootOf(2), 1)))
		records, err := v.drain(t, s)
		if err != nil {
			t.Fatal(err)
		}
		if got := seqs(records); !slices.Equal(got, []int64{1}) {
			t.Errorf("the stream was handed frames %v, want the new holder's frame 1 alone", got)
		}
		if got := lastView(records); got == nil || got.Outcome != OutcomeReady || got.Running != browser.RunStateRunning {
			t.Errorf("the stream shows %+v once the seat moved, want the new hub's first view", got)
		}
	})
}

// A DRAIN ENDS EVERY STREAM DRAINING AND UNWATCHES: closing a node's followers
// ends each stream draining and leaves the job's hub unwatched by the time
// Close returns, its unwatch having waited its turn on the node's pace; and a
// watch admitted after is refused ErrFollowersClosed.
//
// Mutations, each red: end a follower without unwatching, and the hub stays
// watched; start a watch on followers that closed, and it is taken.
func TestADrainEndsEveryStreamDrainingAndUnwatches(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		h := holderRig(t, broker)
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
		streams := []*Stream{v.watch(t, uuid.New(), "jane"), v.watch(t, uuid.New(), "kim")}
		v.settle(t)
		if !watched(t, h) {
			t.Fatal("the hub is not watched")
		}
		v.f.Close(t.Context())
		for i, s := range streams {
			_, err := v.drain(t, s)
			var ended *Ended
			if !errors.As(err, &ended) || ended.Reason != types.WatchDraining {
				t.Errorf("stream %d ended %v, want draining", i, err)
			}
		}
		if watched(t, h) {
			t.Error("the hub is still watched once the viewer's followers drained")
		}
		admitted, err := v.f.Admit(WatchSpec{Run: running(), Found: true, LaunchID: uuid.MustParse(job),
			Session: uuid.New(), Person: uuid.New()})
		if err != nil {
			t.Fatal(err)
		}
		if s, err := v.f.Watch(t.Context(), admitted); !errors.Is(err, ErrFollowersClosed) {
			t.Errorf("a watch started on followers that drained was answered %v, want ErrFollowersClosed", err)
			if s != nil {
				s.Close()
			}
		}
	})
}

// A DRAIN UNWATCHES A JOB WHOSE UNWATCH A JOINING STREAM CALLED OFF: the job's
// last stream closes, and while its follower's unwatch is out, its ask begun
// and not yet sent, a stream opens, calling it off, and the node drains. The
// unwatch called off may not have reached the holder, so the follower the
// drain ended asks it again before it goes, its turn allowing: the job is
// unwatched by the time Close returns, within a floor of the drain, never a
// lease's lapse later.
//
// Mutation: let a follower the drain ended go without the unwatch it owes,
// and the hub stays watched until its lease lapses.
func TestADrainUnwatchesAJobWhoseUnwatchAJoiningStreamCalledOff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		h := holderRig(t, broker)
		lease := newHeldLease(t, viewOwner)
		q := &listens{Queue: startedClient(t, broker)}
		records := &recordsOf{run: running(), found: true}
		f, err := NewFollowers(t.Context(), FleetOptions{Node: viewAsker, Broker: q, Leases: lease,
			Wires: suiteWires(), Records: records})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close(context.WithoutCancel(t.Context())) })
		v := &viewer{f: f, q: q, records: records}
		first := v.watch(t, uuid.New(), "jane")
		v.settle(t)
		if !watched(t, h) {
			t.Fatal("the job is not watched for its first stream")
		}
		lease.armed.Store(true)
		first.Close()
		time.Sleep(renewFloor)
		v.settle(t)
		v.watch(t, uuid.New(), "kim")
		began := time.Now()
		drained := make(chan struct{})
		go func() {
			defer close(drained)
			f.Close(context.WithoutCancel(t.Context()))
		}()
		synctest.Wait()
		lease.letGo()
		<-drained
		if took := time.Since(began); took > renewFloor {
			t.Errorf("the drain returned %v after it began, want within a floor, at the unwatch's turn", took)
		}
		if watched(t, h) {
			t.Error("the hub is still watched once the node drained: the follower whose unwatch a joining " +
				"stream called off went without asking it again")
		}
	})
}

// A WATCH NAMING NO PERSON, OR A NAME PAST ITS BOUND, IS REFUSED BEFORE ANY
// ASK: a renewal naming either would be refused whole by the holder, and
// every stream of the job on the node shown a silent holder, so Admit refuses
// both, asking and starting nothing, and the job's other stream goes on shown
// ready through the next renewal.
//
// Mutation: admit any spec, and both are admitted and watched, and the other
// stream is shown a silent holder.
func TestAWatchNamingNoPersonOrANamePastItsBoundIsRefused(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		holderRig(t, broker)
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
		s := v.watch(t, uuid.New(), "jane")
		if _, err := v.drain(t, s); err != nil {
			t.Fatal(err)
		}
		var taken []*Stream
		before := v.q.asked()
		for _, spec := range []WatchSpec{
			{Run: running(), Found: true, LaunchID: uuid.MustParse(job), Session: uuid.New(), Name: "nobody"},
			{Run: running(), Found: true, LaunchID: uuid.MustParse(job), Session: uuid.New(), Person: uuid.New(),
				Name: strings.Repeat("a", MaxWatcherNameBytes+1)},
		} {
			admitted, err := v.f.Admit(spec)
			if err == nil {
				t.Errorf("a watch naming person %v under a name of %d bytes was admitted, want it refused",
					spec.Person, len(spec.Name))
				if bad, err := v.f.Watch(t.Context(), admitted); err == nil {
					taken = append(taken, bad)
				}
				continue
			}
			if !errors.Is(err, errWatchSpec) {
				t.Errorf("a watch naming person %v under a name of %d bytes was refused %v, want the spec's "+
					"refusal", spec.Person, len(spec.Name), err)
			}
		}
		v.settle(t)
		if got := v.q.asked() - before; got != 0 {
			t.Errorf("refusing the two watches asked the holder %d times, want none", got)
		}
		time.Sleep(renewEvery + renewEvery/5)
		records, err := v.drain(t, s)
		if err != nil {
			t.Fatal(err)
		}
		if got := lastView(records); got != nil && got.Outcome != OutcomeReady {
			t.Errorf("the job's other stream is shown %s past the renewal, want ready", got.Outcome)
		}
		for _, bad := range taken {
			bad.Close()
		}
	})
}

// A PERSON PAST THE NODE'S WATCHER BOUND IS COUNTED, NOT TURNED AWAY: a 65th
// person's stream opens like the rest, and the renewal names 64 people and
// counts one more.
//
// Mutations, each red: refuse the 65th person; name every person.
func TestAPersonPastTheNodesWatcherBoundIsCountedNotTurnedAway(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		holder := serveHolder(t, broker, viewOwner, readyAt("hub-1", &View{Outcome: OutcomeReady}))
		records := &recordsOf{run: running(), found: true}
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, records)
		for i := range MaxNodeWatchers + 1 {
			run, found, _ := records.read()
			admitted, err := v.f.Admit(WatchSpec{Run: run, Found: found, LaunchID: uuid.MustParse(job),
				Session: uuid.New(), Person: uuid.New(), Name: fmt.Sprintf("p%02d", i)})
			if err != nil {
				t.Fatalf("person %d was turned away: %v", i+1, err)
			}
			s, err := v.f.Watch(t.Context(), admitted)
			if err != nil {
				t.Fatalf("person %d's admitted watch was not started: %v", i+1, err)
			}
			t.Cleanup(s.Close)
		}
		time.Sleep(renewEvery + renewEvery/5)
		v.settle(t)
		asked := holder.requests()
		if last := asked[len(asked)-1]; len(last.Watchers) != MaxNodeWatchers || last.More != 1 {
			t.Errorf("a renewal for %d people names %d and counts %d more, want %d and 1", MaxNodeWatchers+1,
				len(last.Watchers), last.More, MaxNodeWatchers)
		}
	})
}

// A RUN THE RECORD REFUSES IS UNWATCHABLE BEFORE ANY STREAM: no record, one
// naming another launch, one ended, no browser, one withheld and one below the
// floor, a run parked holding its box with no browser or a withheld one, a
// claim naming no box or whose loss took it, and one whose ending is decided,
// running, launching, parked or claimed holding its box, are each refused by
// Admit with their outcome, status (ended for a decided ending), browser and
// the floor, reading, listening to and asking nothing.
//
// Mutations, each red: admit every record; judge a held box before its
// browser, and the parked runs are admitted; judge a decided ending after the
// status, or not at all, or keep a lost job's box whatever its loss, and those
// are admitted.
func TestARunTheRecordRefusesIsUnwatchableBeforeAnyStream(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		holder := serveHolder(t, broker, viewOwner, readyAt("hub-1", &View{Outcome: OutcomeReady}))
		records := &recordsOf{}
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, records)
		replaced := running()
		replaced.LaunchID = otherJob
		withheld := &types.ExecutorBrowser{State: browser.EnsureWithheld, Reason: browser.ReasonWebDenied}
		parkedNone := runOf(sandbox.StatusAwaiting, nil)
		parkedNone.SandboxID, parkedNone.UpdatedAt = "box-1", time.Now().UTC()
		parkedWithheld := runOf(sandbox.StatusAwaiting, withheld)
		parkedWithheld.SandboxID, parkedWithheld.UpdatedAt = "box-1", time.Now().UTC()
		parked := runOf(sandbox.StatusAwaiting, readyBrowser(158))
		parked.SandboxID, parked.UpdatedAt = "box-1", time.Now().UTC()
		claimedBoxless := running()
		claimedBoxless.Status = sandbox.StatusResumed
		claimedLost := claimed(running())
		claimedLost.Lost = &sandbox.JobLoss{Cause: sandbox.LossBoxGone, Node: "node-b", At: time.Now().UTC()}
		for _, c := range []struct {
			name   string
			run    sandbox.PendingRun
			found  bool
			want   ViewOutcome
			status string
		}{
			{"no record", sandbox.PendingRun{}, false, OutcomeNotRunning, ""},
			{"another launch", replaced, true, OutcomeNotRunning, sandbox.StatusReplaced},
			{"an ended run", runOf("completed", readyBrowser(158)), true, OutcomeNotRunning, "completed"},
			{"no browser", runOf(sandbox.StatusRunning, nil), true, OutcomeNoBrowser, ""},
			{"a browser withheld", runOf(sandbox.StatusRunning, withheld), true, OutcomeWithheld, ""},
			{"a browser below the floor", runOf(sandbox.StatusRunning, readyBrowser(browser.MinChromiumMajor-1)),
				true, OutcomeLiveViewUnavailable, ""},
			{"a parked run holding its box, with no browser", parkedNone, true, OutcomeNoBrowser, ""},
			{"a parked run holding its box, its browser withheld", parkedWithheld, true, OutcomeWithheld, ""},
			{"a run its collection claimed, naming no box", claimedBoxless, true, OutcomeNotRunning,
				sandbox.StatusResumed},
			{"a lost job's claim, its box gone with its host", claimedLost, true, OutcomeNotRunning,
				sandbox.StatusResumed},
			{"a running run whose stop is decided", stopped(running()), true, OutcomeNotRunning, StatusEnded},
			{"a launch still starting whose stop is decided", stopped(runOf(sandbox.StatusLaunching, nil)), true,
				OutcomeNotRunning, StatusEnded},
			{"a parked run holding its box, its loss decided", lost(parked), true, OutcomeNotRunning, StatusEnded},
			{"a run its collection claimed naming its box, its stop decided", stopped(claimed(running())), true,
				OutcomeNotRunning, StatusEnded},
		} {
			_, err := v.f.Admit(WatchSpec{Run: c.run, Found: c.found, LaunchID: uuid.MustParse(job),
				Session: uuid.New(), Person: uuid.New(), Name: "jane"})
			var refused *Unwatchable
			switch {
			case !errors.As(err, &refused):
				t.Errorf("%s: the watch was admitted (%v), want it refused", c.name, err)
			case refused.Outcome != c.want || refused.Status != c.status || refused.Floor != browser.MinChromiumMajor:
				t.Errorf("%s: refused %+v, want %s with status %q and the floor", c.name, refused, c.want, c.status)
			case c.want == OutcomeWithheld && (refused.Browser == nil ||
				refused.Browser.Reason != browser.ReasonWebDenied):
				t.Errorf("%s: refused with browser %+v, want its reason", c.name, refused.Browser)
			}
		}
		v.settle(t)
		if _, _, reads := records.read(); reads != 0 || v.q.count() != 0 || len(holder.requests()) != 0 {
			t.Errorf("refusing read the record %d times, listened %d times and asked the holder %d times, "+
				"want none", reads, v.q.count(), len(holder.requests()))
		}
	})
}

// A RUN WHOSE RECORD KEEPS ITS BOX IS ADMITTED AS BOX_PAUSED, by the judge
// every end follows, with no record read again and nothing listened to or
// asked: a run its collection claimed for its job's completion, no pause
// stamped yet; a claimed answer whose park stamped no pause; a lost job's
// claim whose loss left its box where it was; and a parked run holding its
// box.
//
// Mutations, each red: judge a claimed record by its pause's stamp alone, and
// the claims are refused not_running (resumed); keep no lost job's box, and
// the claim whose loss left its box is refused.
func TestARunWhoseRecordKeepsItsBoxIsAdmittedAsBoxPaused(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		holder := serveHolder(t, broker, viewOwner, readyAt("hub-1", &View{Outcome: OutcomeReady}))
		records := &recordsOf{}
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, records)
		answered := claimed(running())
		answered.Answer = &sandbox.RecordedAnswer{Via: types.AnswerViaChat}
		left := claimed(running())
		left.Lost = &sandbox.JobLoss{Cause: sandbox.LossEngineRestarted, Node: "node-b", At: time.Now().UTC()}
		parked := runOf(sandbox.StatusAwaiting, readyBrowser(158))
		parked.SandboxID, parked.UpdatedAt = "box-1", time.Now().UTC()
		for _, c := range []struct {
			name string
			run  sandbox.PendingRun
		}{
			{"a run its collection claimed, no pause stamped", claimed(running())},
			{"a claimed answer whose park stamped no pause", answered},
			{"a lost job's claim, its loss having left its box", left},
			{"a parked run holding its box", parked},
		} {
			admitted, err := v.f.Admit(WatchSpec{Run: c.run, Found: true, LaunchID: uuid.MustParse(job),
				Session: uuid.New(), Person: uuid.New(), Name: "jane"})
			if err != nil || admitted.verdict.outcome != OutcomeBoxPaused || admitted.verdict.relays {
				t.Errorf("%s: admitted as %q asking the holder %v (%v), want admitted as %s with no holder to "+
					"ask", c.name, admitted.verdict.outcome, admitted.verdict.relays, err, OutcomeBoxPaused)
			}
		}
		v.settle(t)
		if _, _, reads := records.read(); reads != 0 || v.q.count() != 0 || len(holder.requests()) != 0 {
			t.Errorf("admitting read the record %d times, listened %d times and asked the holder %d times, "+
				"want none", reads, v.q.count(), len(holder.requests()))
		}
	})
}

// AN ADMITTED WATCH STARTS NOTHING UNTIL IT IS WATCHED: Admit judges a watch
// of a running record reading, listening to and asking nothing, so a watch
// can be recorded before anybody is named to the seat's holder; only Watch,
// handed its Admission, starts the job's follower, which listens and asks.
//
// Mutation: start the job's follower in Admit, and the holder is asked before
// the watch is started.
func TestAnAdmittedWatchStartsNothingUntilItIsWatched(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		holder := serveHolder(t, broker, viewOwner, readyAt("hub-1", &View{Outcome: OutcomeReady}))
		records := &recordsOf{run: running(), found: true}
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, records)
		admitted, err := v.f.Admit(WatchSpec{Run: running(), Found: true, LaunchID: uuid.MustParse(job),
			Session: uuid.New(), Person: uuid.New(), Name: "jane"})
		if err != nil {
			t.Fatal(err)
		}
		v.settle(t)
		if _, _, reads := records.read(); reads != 0 || v.q.count() != 0 || len(holder.requests()) != 0 {
			t.Fatalf("admitting read the record %d times, listened %d times and asked the holder %d times, "+
				"want none", reads, v.q.count(), len(holder.requests()))
		}
		s, err := v.f.Watch(t.Context(), admitted)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		v.settle(t)
		if got, asked := v.q.count(), len(holder.requests()); got != 1 || asked != 1 {
			t.Errorf("the admitted watch, started, listened %d times and asked the holder %d times, want once "+
				"each", got, asked)
		}
	})
}

// A WATCH NOBODY ADMITTED STARTS NOTHING: the zero Admission, which Admit
// never makes, is its caller's fault, and Watch panics on it before it joins
// or starts a follower.
//
// Mutation: start whatever Watch is handed, and the zero Admission starts a
// follower of no launch for no person.
func TestAWatchNobodyAdmittedStartsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		holder := serveHolder(t, broker, viewOwner, readyAt("hub-1", &View{Outcome: OutcomeReady}))
		v := newViewer(t, broker, &seatLease{owner: viewOwner}, &recordsOf{run: running(), found: true})
		func() {
			defer func() {
				if recover() == nil {
					t.Error("Watch took an Admission Admit did not make, want it to panic")
				}
			}()
			if s, err := v.f.Watch(t.Context(), Admission{}); err == nil {
				t.Cleanup(s.Close)
			}
		}()
		v.settle(t)
		if v.q.count() != 0 || len(holder.requests()) != 0 {
			t.Errorf("an Admission nobody made listened %d times and asked the holder %d times, want none",
				v.q.count(), len(holder.requests()))
		}
	})
}

// A RENEWAL'S WAIT IS NEVER SPREAD BELOW THE FLOOR: every wait after a
// renewal, after a reply that took a lease or at any step of the floor's
// doubling, spread by its jitter, is at least renewFloor, so a follower's own
// renewals keep the floor's pace however the spread falls.
//
// Mutation: spread the wait with no floor, and the doubling's first step
// falls below a second about half the time.
func TestARenewalsWaitIsNeverSpreadBelowTheFloor(t *testing.T) {
	t.Parallel()
	for attempt := range 6 {
		for _, soon := range []bool{true, false} {
			for range 2000 {
				if wait := renewalWait(soon, attempt+1); wait < renewFloor {
					t.Fatalf("a renewal at the floor's pace %v, attempt %d, waits %v for the next, below the "+
						"floor's %v", soon, attempt+1, wait, renewFloor)
				}
			}
		}
	}
}
