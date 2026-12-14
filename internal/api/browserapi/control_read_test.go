package browserapi_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
)

// heardControl is the job's control on the node holding its seat as its hub
// tells it: the control the case's store held at the hub's last read of the
// job's lease, free before its first. A real hub reads the lease once its
// watch of the store hears a write, some milliseconds after the store took
// it; a case has this one read where that hub would have (hear), so what a
// read on the node asking shows past that is that node's own doing.
type heardControl struct {
	store *controls

	mu    sync.Mutex
	heard control.View
}

func (*heardControl) Attach(func())                         {}
func (*heardControl) Poll(int64, int) (control.Poll, error) { return control.Poll{}, nil }
func (*heardControl) Box(*browser.StateHold)                {}
func (*heardControl) Checkin(browser.Checkin) bool          { return false }
func (*heardControl) Frame(*browser.BatchTag)               {}
func (*heardControl) Report(browser.HoldReport)             {}
func (*heardControl) Outcome(browser.Outcome)               {}
func (*heardControl) Close(bool)                            {}

func (c *heardControl) View(bool) *control.View {
	c.mu.Lock()
	defer c.mu.Unlock()
	heard := c.heard
	return &heard
}

// hear has the hub read the job's lease, as its watch hearing a write does.
func (c *heardControl) hear(t *testing.T) {
	t.Helper()
	stored, _, err := c.store.Backend.BrowserControl(t.Context(), launch)
	if err != nil {
		t.Fatal(err)
	}
	heard := control.View{Phase: control.PhaseFree}
	if held, live := stored.Held(); live {
		heard = control.View{Phase: control.PhaseTaking, Epoch: held.Epoch, Owner: held.Owner.Person,
			Holder: held.Holder.Seat, Since: held.TakenAt}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.heard = heard
}

// heldAsks is the broker the asking node's reader asks the seat's holder on,
// counting its asks and holding the reply to the one a case armed until the
// case lets it go: an ask still out.
type heldAsks struct {
	*memory.Queue
	asks atomic.Int32

	mu      sync.Mutex
	release chan struct{}
	inHand  chan struct{}
}

func (b *heldAsks) AskEach(ctx context.Context, subject string, request []byte, each func([]byte) bool) error {
	b.asks.Add(1)
	b.mu.Lock()
	release, inHand := b.release, b.inHand
	b.release, b.inHand = nil, nil
	b.mu.Unlock()
	return b.Queue.AskEach(ctx, subject, request, func(reply []byte) bool {
		if release != nil {
			close(inHand)
			<-release
		}
		return each(reply)
	})
}

// holdNext holds the reply to the next ask once it is in hand, which the
// channel it answers says, until letGo.
func (b *heldAsks) holdNext(t *testing.T) (inHand <-chan struct{}, letGo func()) {
	t.Helper()
	release, in := make(chan struct{}), make(chan struct{})
	b.mu.Lock()
	b.release, b.inHand = release, in
	b.mu.Unlock()
	letGo = sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	return in, letGo
}

// twoNodes is a person's node, A, taking and letting go of the browser of a
// run's job on its surface, whose control reads the holder's view through
// A's real reader, the one executor_browser reads, asking on its broker; and
// node B holding the job's seat, whose hub tells the control as it last read
// it from A's store.
type twoNodes struct {
	s       *surface
	reader  *screen.Reader
	asks    *heldAsks
	hub     *screen.Hub
	control *heardControl
	run     sandbox.PendingRun
	turn    uuid.UUID
}

// gestureFleet builds [twoNodes], B's hub having read no lease yet.
func gestureFleet(t *testing.T) *twoNodes {
	t.Helper()
	broker, leases := memory.NewBroker(), coordmemory.New()
	wires, err := screen.NewWires(recordseal.OneKey("k1", "the control's fleet key"))
	if err != nil {
		t.Fatal(err)
	}
	run := readyRun()
	run.TurnID = uuid.NewString()
	owner := "node-b:" + uuid.NewString()
	if lease, _, err := leases.TryAcquire(t.Context(), coord.SeatResource(uuid.MustParse(run.AgentID)),
		coord.AcquireOptions{Owner: owner, TTL: time.Hour}); err != nil || lease == nil {
		t.Fatalf("hold the seat for node B: %v", err)
	}
	asks := &heldAsks{Queue: started(t, broker)}
	reader, err := screen.NewReader(screen.FleetOptions{Node: "node-a", Broker: asks, Leases: leases,
		Wires: wires})
	if err != nil {
		t.Fatal(err)
	}
	s := newSurfaceViewing(t, &watches{}, newRuns(run), reader)
	s.controls.mu.Lock()
	s.controls.anchors[run.TurnID] = builtin.RunSeat{Agent: run.AgentID, Handle: run.AgentHandle}
	s.controls.mu.Unlock()
	publisher, err := screen.NewPublisher(screen.PublisherOptions{Broker: started(t, broker), Wires: wires})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { publisher.Close(context.WithoutCancel(t.Context())) })
	heard := &heardControl{store: s.controls, heard: control.View{Phase: control.PhaseFree}}
	hub, err := screen.NewHub(screen.HubOptions{Launch: launch, Turn: run.TurnID, Seat: run.AgentHandle,
		Serving: true, Limits: screen.NewLimits(nil), Publisher: publisher, Control: heard})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close(false) })
	stop, err := screen.ServeViews(t.Context(), screen.ViewServerOptions{Node: "node-b", Owner: owner,
		Held: signedasktest.Uncounted, Broker: started(t, broker), Wires: wires, Openings: opening{hub},
		Answers: queue.NewAnswerBudget(nil)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
	return &twoNodes{s: s, reader: reader, asks: asks, hub: hub, control: heard, run: run,
		turn: uuid.MustParse(run.TurnID)}
}

// readControl is ana's read of the run's browser on node A, as
// executor_browser asks A's reader: the control it shows her.
func readControl(t *testing.T, reader *screen.Reader, run sandbox.PendingRun) *screen.StatusControl {
	t.Helper()
	st, err := readOn(t.Context(), reader, run)
	if err != nil || st.Outcome != screen.OutcomeReady {
		t.Fatalf("ana's read was answered %s, %v; want ready", st.Outcome, err)
	}
	return st.Control
}

// readOn is ana's read of the run's browser through reader, from any
// goroutine.
func readOn(ctx context.Context, reader *screen.Reader, run sandbox.PendingRun) (screen.Status, error) {
	return reader.View(ctx, screen.ViewQuery{Run: run, Found: true, TurnID: run.TurnID, LaunchID: launch,
		Viewer: ana.ID})
}

// pastSharedReads moves the bubble's clock a whole WatchLapse, past any read
// node A's reads still share (a third of it), and has B's hub hear its relay
// then, so its view stays its own ready. Called only inside a bubble.
//
//fixedwait:bubble
func pastSharedReads(t *testing.T, hub *screen.Hub) {
	t.Helper()
	time.Sleep(screen.WatchLapse)
	state, _, _ := screenOf(t)
	if err := hub.State(t.Context(), readOf(state)); err != nil {
		t.Fatal(err)
	}
}

// heldBy says whether c shows ana's tenure at epoch, taking.
func heldBy(c *screen.StatusControl, epoch int64) bool {
	return c != nil && c.Phase == control.PhaseTaking && c.Epoch == epoch && c.Holder == "ana" && c.You
}

// A READ AFTER A GESTURE ITS NODE STORED IS ANSWERED BY AN ASK MADE AFTER IT.
// A node's reads of a job share one ask of its holder for ten seconds, a
// take's own read among them. Ana takes and lets go of the browser on node A
// and reads it there as executor_browser does, node B's hub hearing each
// write first: after her take it is hers, a read beside asking nothing more;
// after her release it is free to each read begun after, whatever ask was out.
//
// Mutations, each red: tell the reader nothing of a take, or of a release, and
// the read after it shows the browser as it was; forget only an ask that has
// ended, and the read after the release waits on the one out; have that one
// take the shared read back as it ends, and a later read shows her tenure;
// ask afresh for every read, and the read beside asks again.
func TestAReadAfterAGestureItsNodeStoredIsAnsweredByAnAskAfterIt(t *testing.T) {
	t.Parallel()
	t.Run("a take", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := gestureFleet(t)
			if c := readControl(t, f.reader, f.run); c == nil || c.Phase != control.PhaseFree {
				t.Fatalf("the read before the take shows %+v, want the browser free", c)
			}
			if status, body := f.s.take(t, ana, f.turn, launch, uuid.New()); status != http.StatusAccepted {
				t.Fatalf("ana's take answered %d %v, want 202", status, body)
			}
			f.control.hear(t)
			for _, which := range []string{"her read after her take", "a read beside it"} {
				if c := readControl(t, f.reader, f.run); !heldBy(c, 1) {
					t.Errorf("%s shows %+v, want her tenure at epoch 1, taking", which, c)
				}
			}
			if got := f.asks.asks.Load(); got != 2 {
				t.Errorf("the reads asked the holder %d times, want twice: before the take and after it", got)
			}
		})
	})
	t.Run("a release", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := gestureFleet(t)
			take := takenAndHeard(t, f)
			if c := readControl(t, f.reader, f.run); !heldBy(c, 1) {
				t.Fatalf("the read before her release shows %+v, want her tenure at epoch 1", c)
			}
			if status := f.s.release(t, ana, f.turn, launch, take, 1); status != http.StatusNoContent {
				t.Fatalf("ana's release answered %d, want 204", status)
			}
			f.control.hear(t)
			if c := readControl(t, f.reader, f.run); c == nil || c.Phase != control.PhaseFree {
				t.Errorf("her read after her release shows %+v, want the browser free", c)
			}
		})
	})
	t.Run("an ask out across a release", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := gestureFleet(t)
			take := takenAndHeard(t, f)
			type answer struct {
				st  screen.Status
				err error
			}
			read := func() chan answer {
				answered := make(chan answer, 1)
				go func() {
					st, err := readOn(t.Context(), f.reader, f.run)
					answered <- answer{st, err}
				}()
				return answered
			}
			inHand, letGo := f.asks.holdNext(t)
			before := read()
			<-inHand
			if status := f.s.release(t, ana, f.turn, launch, take, 1); status != http.StatusNoContent {
				t.Fatalf("ana's release answered %d, want 204", status)
			}
			f.control.hear(t)
			after := read()
			synctest.Wait()
			select {
			case got := <-after:
				if got.err != nil || got.st.Control == nil || got.st.Control.Phase != control.PhaseFree {
					t.Errorf("the read begun after her release shows %+v, %v; want the browser free",
						got.st.Control, got.err)
				}
			default:
				t.Error("the read begun after her release waits on the ask out from before it")
			}
			letGo()
			if got := <-before; got.err != nil || !heldBy(got.st.Control, 1) {
				t.Errorf("the read that joined the ask before her release shows %+v, %v; want that ask's "+
					"answer, her tenure at epoch 1", got.st.Control, got.err)
			}
			if got := <-read(); got.err != nil || got.st.Control == nil || got.st.Control.Phase != control.PhaseFree {
				t.Errorf("a read after the ask out across her release ended shows %+v, %v; want the browser free",
					got.st.Control, got.err)
			}
		})
	})
}

// A READ MADE BEFORE THE HOLDER HEARD OF A GESTURE ANSWERS NO READ AFTER IT.
// The node holding the seat hears a gesture's write once its watch of the
// store hears it and its read of the lease lands, milliseconds after the store
// took it, while the gesture records it; a read on the node asking made in
// between, another person's or another tab's, is answered the control from
// before, which the node's reads share. Here such a read is made while each
// gesture's record is published, B's hub then hears the write, and ana's read
// after the answer shows the change: her tenure after a take, the browser free
// after a release or a renewal the verb refuses, which revokes her hold.
//
// Mutation, red: tell the views as the store answers, before the gesture's
// record, and her read after each gesture shows the control from before it.
func TestAReadMadeBeforeTheHolderHeardOfAGestureAnswersNoReadAfterIt(t *testing.T) {
	t.Parallel()
	free := func(c *screen.StatusControl) bool { return c != nil && c.Phase == control.PhaseFree }
	hers := func(c *screen.StatusControl) bool { return heldBy(c, 1) }
	// meanwhile has a read on node A made while the next gesture's record is
	// published, B's hub not yet told of its write, which shows the control as
	// was does, and the hub hear the write after it.
	meanwhile := func(t *testing.T, f *twoNodes, was func(*screen.StatusControl) bool) {
		f.s.audit.whileRecording(func() {
			if c := readControl(t, f.reader, f.run); !was(c) {
				t.Errorf("a read made while the gesture was recorded shows %+v; the case wants B's hub not "+
					"yet told of its write", c)
			}
			f.control.hear(t)
		})
	}
	t.Run("a take", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := gestureFleet(t)
			meanwhile(t, f, free)
			if status, body := f.s.take(t, ana, f.turn, launch, uuid.New()); status != http.StatusAccepted {
				t.Fatalf("ana's take answered %d %v, want 202", status, body)
			}
			if c := readControl(t, f.reader, f.run); !hers(c) {
				t.Errorf("her read after her take's 202 shows %+v, want her tenure at epoch 1, taking", c)
			}
		})
	})
	t.Run("a release", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := gestureFleet(t)
			take := takenAndHeard(t, f)
			meanwhile(t, f, hers)
			if status := f.s.release(t, ana, f.turn, launch, take, 1); status != http.StatusNoContent {
				t.Fatalf("ana's release answered %d, want 204", status)
			}
			if c := readControl(t, f.reader, f.run); !free(c) {
				t.Errorf("her read after her release's 204 shows %+v, want the browser free", c)
			}
		})
	})
	t.Run("a renewal that revokes", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := gestureFleet(t)
			take := takenAndHeard(t, f)
			f.s.chart.lead("ana", "ops")
			meanwhile(t, f, hers)
			if status, body := f.s.renew(t, ana, f.turn, launch, take, 1); status != http.StatusForbidden {
				t.Fatalf("a renewal the verb refuses answered %d %v, want 403", status, body)
			}
			if c := readControl(t, f.reader, f.run); !free(c) {
				t.Errorf("the read after the renewal's 403 shows %+v, want the browser free", c)
			}
		})
	})
}

// takenAndHeard has ana take the job's browser, B's hub read her take, and
// node A's clock pass every read it shared, answering her take. Called only
// inside a bubble.
//
//fixedwait:bubble
func takenAndHeard(t *testing.T, f *twoNodes) uuid.UUID {
	t.Helper()
	take := uuid.New()
	if status, body := f.s.take(t, ana, f.turn, launch, take); status != http.StatusAccepted {
		t.Fatalf("ana's take answered %d %v, want 202", status, body)
	}
	f.control.hear(t)
	pastSharedReads(t, f.hub)
	return take
}

// EVERY CHANGE A GESTURE STORES IS TOLD TO THE NODE'S VIEWS, AND NOTHING ELSE
// IS. A take answered taken or an end answered ended (a release, a revocation,
// a take let go, a hand-back its holder or this node ended) tells its launch's
// views once and last, the store holding it, every record published, whatever
// the ask answers. A take kept, held or over, a renewal, a batch whatever its
// holder says, a gesture refused before it stores anything, a repeated release
// or hand-back, one found ended, and one the store did not answer tell nothing.
//
// Mutations, each red: tell before the store answers or the record; tell of a
// take kept or over, a refusal, an unanswered end, a lost answer, a hand-back
// found handed back or a batch; tell nothing of an end, a take ended before
// its answer, or a take let go only where the store answered its end.
func TestEveryChangeAGestureStoresIsToldToTheViewsAndNothingElse(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	turn, launch := s.run("swe")
	type change struct {
		what  string
		holds func(coord.BrowserControl) bool
	}
	taken := func(epoch int64) change {
		return change{fmt.Sprintf("taken at epoch %d", epoch), func(c coord.BrowserControl) bool {
			held, live := c.Held()
			return live && held.Epoch == epoch
		}}
	}
	ended := func(epoch int64, by coord.BrowserControlEnd) change {
		return change{fmt.Sprintf("epoch %d ended %s", epoch, by), func(c coord.BrowserControl) bool {
			tenure, ok := c.Of(epoch)
			return ok && tenure.EndedBy == by
		}}
	}
	seen := 0
	tells := func(gesture string, want ...change) {
		t.Helper()
		got := s.views.toldSince(seen)
		seen += len(got)
		if len(got) != len(want) {
			t.Errorf("%s told the views %d changes, want %d: %+v", gesture, len(got), len(want), got)
			return
		}
		published := s.audit.published()
		for i, w := range want {
			if got[i].launch != launch || !w.holds(got[i].held) {
				t.Errorf("%s told the views of launch %s, the store holding %+v; want %s already stored",
					gesture, got[i].launch, got[i].held, w.what)
			}
			if got[i].published != published {
				t.Errorf("%s told the views with %d gesture records published, want the %d it left: told "+
					"last, after its records", gesture, got[i].published, published)
			}
		}
	}
	status := func(gesture string, got, want int) {
		t.Helper()
		if got != want {
			t.Fatalf("%s answered %d, want %d", gesture, got, want)
		}
	}
	unrecorded := errors.New("the event store is unreachable")
	refusing := func(err error) {
		s.audit.mu.Lock()
		defer s.audit.mu.Unlock()
		s.audit.refuse = err
	}

	first := uuid.New()
	status("a take", statusOf(s.take(t, ana, turn, launch, first)), http.StatusAccepted)
	tells("a take", taken(1))
	status("the same take again", statusOf(s.take(t, ana, turn, launch, first)), http.StatusAccepted)
	tells("the same take again")
	status("another tab's take", statusOf(s.take(t, ana, turn, launch, uuid.New())), http.StatusConflict)
	tells("another tab's take")
	status("a renewal", statusOf(s.renew(t, ana, turn, launch, first, 1)), http.StatusOK)
	tells("a renewal")
	status("a release", s.release(t, ana, turn, launch, first, 1), http.StatusNoContent)
	tells("a release", ended(1, coord.ControlReleased))
	status("the release again", s.release(t, ana, turn, launch, first, 1), http.StatusNoContent)
	tells("the release again")

	second := uuid.New()
	status("a second take", statusOf(s.take(t, ana, turn, launch, second)), http.StatusAccepted)
	tells("a second take", taken(2))
	s.chart.lead("ana", "ops")
	status("a renewal the verb refuses", statusOf(s.renew(t, ana, turn, launch, second, 2)), http.StatusForbidden)
	s.chart.lead("ana", "swe")
	tells("a renewal that revoked it", ended(2, coord.ControlRevoked))

	refusing(unrecorded)
	status("a take whose record is refused", statusOf(s.take(t, ana, turn, launch, uuid.New())),
		http.StatusServiceUnavailable)
	tells("a take whose record is refused", ended(3, coord.ControlReleased))
	stuck := uuid.New()
	s.controls.failing("withdraw", down)
	status("a take whose record is refused and whose end the store does not answer",
		statusOf(s.take(t, ana, turn, launch, stuck)), http.StatusServiceUnavailable)
	s.controls.failing("withdraw", answered)
	refusing(nil)
	tells("a take whose record is refused and whose end the store does not answer", taken(4))
	status("that take's release", s.release(t, ana, turn, launch, stuck, 4), http.StatusNoContent)
	tells("that take's release", ended(4, coord.ControlReleased))

	s.controls.failing("take", lost)
	status("a take whose answer was lost", statusOf(s.take(t, ana, turn, launch, uuid.New())),
		http.StatusServiceUnavailable)
	s.controls.failing("take", answered)
	tells("a take whose answer was lost, read back and let go", ended(5, coord.ControlReleased))

	third := uuid.New()
	status("a third take", statusOf(s.take(t, ana, turn, launch, third)), http.StatusAccepted)
	tells("a third take", taken(6))
	s.controls.failing("end", down)
	for range 3 {
		status("a release the store does not answer", s.release(t, ana, turn, launch, third, 6),
			http.StatusServiceUnavailable)
	}
	s.controls.failing("end", answered)
	tells("a release the store does not answer, asked three times")

	status("the release answered at last", s.release(t, ana, turn, launch, third, 6), http.StatusNoContent)
	tells("the release answered at last", ended(6, coord.ControlReleased))

	s.controls.failing("take", down)
	status("a take the store does not answer", statusOf(s.take(t, ana, turn, launch, uuid.New())),
		http.StatusServiceUnavailable)
	s.controls.failing("take", answered)
	tells("a take the store does not answer")

	fourth := uuid.New()
	status("a fourth take", statusOf(s.take(t, ana, turn, launch, fourth)), http.StatusAccepted)
	tells("a fourth take", taken(7))
	refusing(unrecorded)
	status("the fourth take again, its record refused", statusOf(s.take(t, ana, turn, launch, fourth)),
		http.StatusAccepted)
	refusing(nil)
	tells("the fourth take again, kept, its record refused, an ask of it answered already")
	status("the fourth take's release", s.release(t, ana, turn, launch, fourth, 7), http.StatusNoContent)
	tells("the fourth take's release", ended(7, coord.ControlReleased))

	fifth := uuid.New()
	status("a fifth take", statusOf(s.take(t, ana, turn, launch, fifth)), http.StatusAccepted)
	tells("a fifth take", taken(8))
	s.chart.lead("ana", "ops")
	s.controls.failing("end", down)
	status("a renewal the verb refuses, its end unanswered", statusOf(s.renew(t, ana, turn, launch, fifth, 8)),
		http.StatusForbidden)
	s.controls.failing("end", answered)
	s.chart.lead("ana", "swe")
	tells("a renewal the verb refuses whose end the store does not answer")
	status("the fifth take's release", s.release(t, ana, turn, launch, fifth, 8), http.StatusNoContent)
	tells("the fifth take's release", ended(8, coord.ControlReleased))

	sixth := uuid.New()
	status("a sixth take", statusOf(s.take(t, ana, turn, launch, sixth)), http.StatusAccepted)
	tells("a sixth take", taken(9))
	s.controls.failing("take", lost)
	status("the sixth take again, its answer lost", statusOf(s.take(t, ana, turn, launch, sixth)),
		http.StatusAccepted)
	s.controls.failing("take", answered)
	tells("the sixth take again, its answer lost, found answered")
	status("the sixth take's release", s.release(t, ana, turn, launch, sixth, 9), http.StatusNoContent)
	tells("the sixth take's release", ended(9, coord.ControlReleased))

	unended := uuid.New()
	s.controls.failing("take", lost)
	s.controls.failing("withdraw", down)
	status("a take whose answer was lost and whose end the store does not answer",
		statusOf(s.take(t, ana, turn, launch, unended)), http.StatusServiceUnavailable)
	s.controls.failing("take", answered)
	s.controls.failing("withdraw", answered)
	tells("a take whose answer was lost and whose end the store does not answer")
	status("that take's release", s.release(t, ana, turn, launch, unended, 10), http.StatusNoContent)
	tells("that take's release", ended(10, coord.ControlReleased))

	s.controls.meanwhile("answer", false, func() {
		held, _ := s.tenure(t, launch)
		if _, done, err := s.controls.Backend.EndBrowserControl(t.Context(), launch, held.Current.Owner, 11,
			coord.ControlJobEnded); err != nil || !done {
			t.Fatalf("the job's end of the take at epoch 11 answered %v, %v", done, err)
		}
	})
	status("a take whose tenure ends before its mark", statusOf(s.take(t, ana, turn, launch, uuid.New())),
		http.StatusServiceUnavailable)
	tells("a take whose tenure ends before its mark", ended(11, coord.ControlJobEnded))

	// A TAKE WHOSE HOLD ANOTHER ASK OF IT MARKED HAS ENDED, answered 409: an ask
	// that stored the take tells it, its mark refused or its record refused;
	// an ask that stored nothing, its store answer read or lost, tells nothing.
	seventh := uuid.New()
	marking, mark := s.controls.pause("answer", false)
	t.Cleanup(mark)
	asked := make(chan int, 1)
	go func() {
		status, _, _, _ := s.send(context.WithoutCancel(t.Context()), ana, http.MethodPut, turn.String(), "control",
			map[string]any{"launch_id": launch, "take": seventh})
		asked <- status
	}()
	<-marking
	status("the seventh take asked again as its first ask marks it",
		statusOf(s.take(t, ana, turn, launch, seventh)), http.StatusAccepted)
	tells("the seventh take asked again as its first ask marks it, kept and marked")
	status("the seventh take's release", s.release(t, ana, turn, launch, seventh, 12), http.StatusNoContent)
	tells("the seventh take's release", ended(12, coord.ControlReleased))
	mark()
	status("the seventh take's first ask, its mark refused", <-asked, http.StatusConflict)
	tells("the seventh take's first ask, which stored it, its mark refused", ended(12, coord.ControlReleased))

	eighth := uuid.New()
	s.audit.whileRecording(func() {
		status("the eighth take asked again as its first ask records it",
			statusOf(s.take(t, ana, turn, launch, eighth)), http.StatusAccepted)
		tells("the eighth take asked again as its first ask records it, kept and marked")
		status("the eighth take's release", s.release(t, ana, turn, launch, eighth, 13), http.StatusNoContent)
		tells("the eighth take's release", ended(13, coord.ControlReleased))
		refusing(unrecorded)
	})
	status("the eighth take's first ask, its record refused", statusOf(s.take(t, ana, turn, launch, eighth)),
		http.StatusConflict)
	refusing(nil)
	tells("the eighth take's first ask, which stored it, its record refused", ended(13, coord.ControlReleased))

	ninth := uuid.New()
	status("a ninth take", statusOf(s.take(t, ana, turn, launch, ninth)), http.StatusAccepted)
	tells("a ninth take", taken(14))
	status("the ninth take's release", s.release(t, ana, turn, launch, ninth, 14), http.StatusNoContent)
	tells("the ninth take's release", ended(14, coord.ControlReleased))
	status("the ninth take asked again", statusOf(s.take(t, ana, turn, launch, ninth)), http.StatusConflict)
	tells("the ninth take asked again, its hold over")
	s.controls.failing("take", lost)
	status("the ninth take asked again, its store answer lost", statusOf(s.take(t, ana, turn, launch, ninth)),
		http.StatusConflict)
	s.controls.failing("take", answered)
	tells("the ninth take asked again, its hold over, its store answer lost")

	unadmitted := func(gesture string, run uuid.UUID, want int) {
		t.Helper()
		status(gesture, statusOf(s.take(t, ana, run, launch, uuid.New())), want)
		tells(gesture)
	}
	s.chart.lead("ana", "")
	unadmitted("a take by a person who leads nobody", turn, http.StatusForbidden)
	s.chart.lead("ana", "ops")
	unadmitted("a take the verb refuses on the run's seat", turn, http.StatusForbidden)
	s.chart.lead("ana", "swe")
	s.runs.mu.Lock()
	s.runs.unread = errors.New("the fleet's store is unreachable")
	s.runs.mu.Unlock()
	unadmitted("a take whose run's record cannot be read", turn, http.StatusServiceUnavailable)
	s.runs.mu.Lock()
	s.runs.unread = nil
	s.runs.mu.Unlock()
	unadmitted("a take of a run no record names", uuid.New(), http.StatusConflict)
	unsealed, _ := s.run("swe")
	s.controls.mu.Lock()
	delete(s.controls.anchors, unsealed.String())
	s.controls.mu.Unlock()
	unadmitted("a take whose run's seal vouches for no seat", unsealed, http.StatusServiceUnavailable)

	// Ana's take of another job, made on another node: this one keeps no seat
	// for its run, so her renewal and hand-back here read its record.
	elsewhere, job := s.run("swe")
	record, _, _ := s.runs.Get(t.Context(), elsewhere.String())
	stored, _ := s.tenure(t, launch)
	owner := stored.Current.Owner
	owner.Take = uuid.New()
	theirs, outcome, err := s.controls.Backend.TakeBrowserControl(t.Context(), coord.BrowserControlTake{
		Launch: job, Turn: elsewhere, Seat: uuid.MustParse(record.AgentID), Owner: owner,
		Holder: coord.BrowserControlHolder{Seat: "ana"}}, coord.BrowserControlTTL)
	if err != nil || outcome != coord.ControlTaken || theirs.Current == nil {
		t.Fatalf("ana's take on another node answered %s, %v", outcome, err)
	}
	s.controls.mu.Lock()
	delete(s.controls.anchors, elsewhere.String())
	s.controls.mu.Unlock()
	status("a renewal of a take another node made, its run's seal vouching for no seat",
		statusOf(s.renew(t, ana, elsewhere, job, owner.Take, theirs.Current.Epoch)), http.StatusServiceUnavailable)
	tells("a renewal of a take another node made, its run's seal vouching for no seat")

	// HER HAND-BACK OF THAT TAKE, refused before it stores anything: its run's
	// seal vouching for no seat, its record unread or gone, its tenure unread or
	// named by another run's path, or the verb undecided.
	handBackElsewhere := func(gesture string, path uuid.UUID, want int) {
		t.Helper()
		code, _, _ := s.handBack(t, ana, path, job, owner.Take, theirs.Current.Epoch, browser.HandBackDone,
			"Approved the invoice.")
		status(gesture, code, want)
		tells(gesture)
	}
	handBackElsewhere("a hand-back of a take another node made, its run's seal vouching for no seat", elsewhere,
		http.StatusServiceUnavailable)
	s.runs.mu.Lock()
	s.runs.unread = errors.New("the fleet's store is unreachable")
	s.runs.mu.Unlock()
	handBackElsewhere("a hand-back of a take another node made, its run's record unread", elsewhere,
		http.StatusServiceUnavailable)
	s.runs.mu.Lock()
	s.runs.unread = nil
	gone := s.runs.by[elsewhere.String()]
	delete(s.runs.by, elsewhere.String())
	s.runs.mu.Unlock()
	handBackElsewhere("a hand-back of a take another node made, its run no longer recorded", elsewhere,
		http.StatusConflict)
	s.runs.set(gone)
	s.controls.failing("read", down)
	handBackElsewhere("a hand-back whose tenure the store does not answer", elsewhere, http.StatusServiceUnavailable)
	s.controls.failing("read", answered)
	handBackElsewhere("a hand-back of that take through another run's path", turn, http.StatusConflict)
	s.controls.mu.Lock()
	s.controls.anchors[elsewhere.String()] = builtin.RunSeat{Agent: record.AgentID, Handle: "swe"}
	s.controls.mu.Unlock()
	s.chart.mu.Lock()
	s.chart.unread = errors.New("the company cannot be read")
	s.chart.mu.Unlock()
	handBackElsewhere("a hand-back whose verb cannot be decided", elsewhere, http.StatusServiceUnavailable)
	s.chart.mu.Lock()
	s.chart.unread = nil
	s.chart.mu.Unlock()

	// A HAND-BACK, on a take of its own each: its end stored by the seat's
	// holder or by this node's own end, told; found handed back already,
	// ended otherwise or not ended, nothing. The class mints its epochs for
	// every launch, so the next follows her take of the other job.
	epoch := theirs.Current.Epoch
	takeAnew := func(gesture string) (uuid.UUID, int64) {
		t.Helper()
		take := uuid.New()
		epoch++
		status(gesture+"'s take", statusOf(s.take(t, ana, turn, launch, take)), http.StatusAccepted)
		tells(gesture+"'s take", taken(epoch))
		return take, epoch
	}
	handBack := func(gesture string, take uuid.UUID, epoch int64,
		answer func(context.Context, *holder, control.Input) control.InputHeard, note string, want int,
		said browserapi.NoteDelivery) {

		t.Helper()
		s.holder.answering(answer)
		code, _, body := s.handBack(t, ana, turn, launch, take, epoch, browser.HandBackDone, note)
		s.holder.answering(nil)
		if code != want || code == http.StatusOK && body["note"] != string(said) {
			t.Fatalf("%s answered %d %v, want %d %s", gesture, code, body, want, said)
		}
	}
	const note = "Approved the invoice."
	take, at := takeAnew("a hand-back its holder carries out")
	handBack("a hand-back its holder carries out", take, at, nil, note, http.StatusOK, browserapi.NoteDelivered)
	tells("a hand-back its holder carries out", ended(at, coord.ControlHandedBack))
	handBack("the hand-back again", take, at, nil, note, http.StatusConflict, "")
	tells("the hand-back again")
	take, at = takeAnew("a hand-back with no note")
	handBack("a hand-back with no note", take, at, nil, "", http.StatusOK, browserapi.NoteNone)
	tells("a hand-back with no note its holder carries out", ended(at, coord.ControlHandedBack))
	for _, c := range []struct {
		name   string
		answer func(context.Context, *holder, control.Input) control.InputHeard
		note   string
		said   browserapi.NoteDelivery
		ends   bool
	}{
		{"a hand-back nobody hears, ended here", silent, note, browserapi.NoteUndelivered, true},
		{"a hand-back nobody hears, with no note", silent, "", browserapi.NoteNone, true},
		{"a hand-back whose holder's store did not answer it", saying(control.InputUnsettled), note,
			browserapi.NoteUndelivered, true},
		{"a hand-back carried out, its holder's answer lost", answerLost, note, browserapi.NoteUnknown, false},
		{"a hand-back carried out with no note, its answer lost", answerLost, "", browserapi.NoteNone, false},
		{"a hand-back whose holder's write landed unanswered", unsettledLanded, note, browserapi.NoteUnknown,
			false},
	} {
		take, at := takeAnew(c.name)
		handBack(c.name, take, at, c.answer, c.note, http.StatusOK, c.said)
		if c.ends {
			tells(c.name, ended(at, coord.ControlHandedBack))
		} else {
			tells(c.name)
		}
	}
	take, at = takeAnew("a hand-back its holder cannot carry out yet")
	for _, c := range []struct {
		name   string
		result control.InputResult
		want   int
	}{
		{"a hand-back its holder cannot carry out yet", control.InputUnavailable, http.StatusServiceUnavailable},
		{"a hand-back its holder's build cannot read", control.InputUndeclared, http.StatusServiceUnavailable},
		{"a hand-back its holder finds invalid", control.InputInvalid, http.StatusInternalServerError},
	} {
		handBack(c.name, take, at, saying(c.result), note, c.want, "")
		tells(c.name)
	}
	s.controls.failing("end", down)
	handBack("a hand-back nobody hears whose end the store does not answer", take, at, silent, note,
		http.StatusServiceUnavailable, "")
	s.controls.failing("end", answered)
	tells("a hand-back nobody hears whose end the store does not answer")
	handBack("that hand-back asked again", take, at, nil, note, http.StatusOK, browserapi.NoteDelivered)
	tells("that hand-back asked again", ended(at, coord.ControlHandedBack))
	take, at = takeAnew("a hand-back nobody hears whose end landed unanswered")
	s.controls.failing("end", lost)
	handBack("a hand-back nobody hears whose end landed unanswered", take, at, silent, note, http.StatusOK,
		browserapi.NoteUnknown)
	s.controls.failing("end", answered)
	tells("a hand-back nobody hears whose end landed unanswered")
	take, at = takeAnew("a hand-back the job's end beat")
	handBack("a hand-back the job's end beat", take, at, endingFirst(coord.ControlJobEnded), note,
		http.StatusConflict, "")
	tells("a hand-back the job's end beat")
	take, at = takeAnew("a hand-back whose record is refused")
	refusing(unrecorded)
	handBack("a hand-back whose record is refused", take, at, nil, note, http.StatusOK, browserapi.NoteDelivered)
	refusing(nil)
	tells("a hand-back whose record is refused", ended(at, coord.ControlHandedBack))
	take, at = takeAnew("a hand-back the verb refuses")
	s.chart.lead("ana", "ops")
	handBack("a hand-back the verb refuses", take, at, nil, note, http.StatusForbidden, "")
	s.chart.lead("ana", "swe")
	tells("a hand-back the verb refuses, which revoked it", ended(at, coord.ControlRevoked))
	take, at = takeAnew("a hand-back the verb refuses, its end unanswered")
	s.chart.lead("ana", "ops")
	s.controls.failing("end", down)
	handBack("a hand-back the verb refuses, its end unanswered", take, at, nil, note, http.StatusForbidden, "")
	s.controls.failing("end", answered)
	s.chart.lead("ana", "swe")
	tells("a hand-back the verb refuses whose end the store does not answer")
	status("its release", s.release(t, ana, turn, launch, take, at), http.StatusNoContent)
	tells("its release", ended(at, coord.ControlReleased))

	// A BATCH, on a take of its own: whatever the box or its holder answers,
	// or a batch refused before anything is asked, stores nothing a read
	// shows, and tells nothing; one under a tenure ended already reads its
	// end, recording it, and tells nothing; one the verb refuses revokes the
	// tenure, told, unless the store does not answer that end.
	act := func(gesture string, take uuid.UUID, epoch, seq int64,
		answer func(context.Context, *holder, control.Input) control.InputHeard, want int) {

		t.Helper()
		s.holder.answering(answer)
		code, _, body := s.act(t, ana, turn, launch, take, epoch, seq, typed("hello"))
		s.holder.answering(nil)
		if code != want {
			t.Fatalf("%s answered %d %v, want %d", gesture, code, body, want)
		}
	}
	take, at = takeAnew("a batch")
	act("a batch the box applies", take, at, 1, nil, http.StatusOK)
	tells("a batch the box applies")
	for _, c := range []struct {
		name   string
		answer func(context.Context, *holder, control.Input) control.InputHeard
		want   int
	}{
		{"a batch the box refuses", saying(control.InputRefused), http.StatusOK},
		{"a batch out of order", saying(control.InputOutOfOrder), http.StatusConflict},
		{"a batch while the box arms", saying(control.InputArming), http.StatusConflict},
		{"a batch past its bucket", saying(control.InputTooFast), http.StatusTooManyRequests},
		{"a batch with no room beside those waiting", saying(control.InputBusy), http.StatusServiceUnavailable},
		{"a batch its box has not answered yet", saying(control.InputPending), http.StatusServiceUnavailable},
		{"a batch whose holder's answer was lost", func(context.Context, *holder, control.Input) control.InputHeard {
			return control.InputHeard{Holder: "node-b:incarnation", Node: "node-b"}
		}, http.StatusServiceUnavailable},
		{"a batch nobody hears", silent, http.StatusServiceUnavailable},
		{"a batch its holder cannot play yet", saying(control.InputUnavailable), http.StatusServiceUnavailable},
		{"a batch its holder's build cannot read", saying(control.InputUndeclared), http.StatusServiceUnavailable},
		{"a batch its holder finds invalid", saying(control.InputInvalid), http.StatusServiceUnavailable},
		{"a batch for a box that plays none", saying(control.InputControlUnavailable), http.StatusConflict},
		{"a batch of a job its holder no longer runs", saying(control.InputNotRunning), http.StatusConflict},
	} {
		act(c.name, take, at, 2, c.answer, c.want)
		tells(c.name)
	}
	code, _, _ := s.answerAt(t, ana, http.MethodPost, turn.String(), "input",
		sent{contentType: "application/json", body: []byte(`{"launch_id":`)})
	status("a batch whose body cannot be read", code, http.StatusBadRequest)
	tells("a batch whose body cannot be read")
	code, _, _ = s.act(t, ana, unsealed, launch, take, at, 2, typed("hello"))
	status("a batch whose run's seal vouches for no seat", code, http.StatusServiceUnavailable)
	tells("a batch whose run's seal vouches for no seat")
	s.chart.mu.Lock()
	s.chart.unread = errors.New("the company cannot be read")
	s.chart.mu.Unlock()
	act("a batch whose verb cannot be decided", take, at, 2, nil, http.StatusServiceUnavailable)
	s.chart.mu.Lock()
	s.chart.unread = nil
	s.chart.mu.Unlock()
	tells("a batch whose verb cannot be decided")
	s.chart.lead("ana", "ops")
	act("a batch the verb refuses", take, at, 2, nil, http.StatusForbidden)
	s.chart.lead("ana", "swe")
	tells("a batch the verb refuses, which revoked it", ended(at, coord.ControlRevoked))
	act("a batch under the tenure it revoked", take, at, 3, nil, http.StatusConflict)
	tells("a batch under the tenure it revoked")
	take, at = takeAnew("a batch the job's end beat")
	act("a batch the job's end beat", take, at, 1,
		func(ctx context.Context, h *holder, in control.Input) control.InputHeard {
			if _, _, err := h.controls.Backend.EndBrowserControl(ctx, in.Launch, in.Owner, in.Epoch,
				coord.ControlJobEnded); err != nil {
				panic(err)
			}
			return plays(ctx, h, in)
		}, http.StatusConflict)
	tells("a batch the job's end beat")
	take, at = takeAnew("a batch the verb refuses, its end unanswered")
	s.chart.lead("ana", "ops")
	s.controls.failing("end", down)
	act("a batch the verb refuses, its end unanswered", take, at, 1, nil, http.StatusForbidden)
	s.controls.failing("end", answered)
	s.chart.lead("ana", "swe")
	tells("a batch the verb refuses whose end the store does not answer")
	status("its release", s.release(t, ana, turn, launch, take, at), http.StatusNoContent)
	tells("its release", ended(at, coord.ControlReleased))

	s.views.mu.Lock()
	s.views.by[launch] = screen.Status{Outcome: screen.OutcomeOwnerSilent}
	s.views.mu.Unlock()
	status("a take the holder's view refuses", statusOf(s.take(t, ana, turn, launch, uuid.New())),
		http.StatusServiceUnavailable)
	tells("a take the holder's view refuses")
}

// statusOf is a gesture's status, its body set aside.
func statusOf(status int, _ map[string]any) int { return status }
