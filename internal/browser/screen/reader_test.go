package screen

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/holderask"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/httprelay"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
)

// A read of a seat's browser from a viewer's node: the one judge of the run's
// record, the asker of the seat's holder, and the reader's answer, which
// carries no word of the page.

// seatLease is a stand-in for the coordination store's leases: one owner for
// every seat, none, or an error.
type seatLease struct {
	mu    sync.Mutex
	owner string
	err   error
}

func (l *seatLease) Get(context.Context, string) (*coord.Lease, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil || l.owner == "" {
		return nil, l.err
	}
	return &coord.Lease{Resource: coord.SeatResource(viewSeat), Owner: l.owner}, nil
}

func (l *seatLease) set(owner string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.owner = owner
}

// standIn is a stand-in for one process of a seat's holder on its node's view
// subject, answering each request the fleet signed with what its answer makes
// of it, or with nothing where that is nil, and keeping what it was asked.
type standIn struct {
	mu     sync.Mutex
	answer func(viewRequest) *viewReply
	asked  []viewRequest
}

// serveHolder serves owner's node's view subject on a client of broker as the
// process owner, answering with answer.
func serveHolder(t *testing.T, broker *memory.Broker, owner string, answer func(viewRequest) *viewReply) *standIn {
	t.Helper()
	s := &standIn{answer: answer}
	guard := suiteWires().views.Guard(signedasktest.Uncounted)
	unsub, err := startedClient(t, broker).Serve(t.Context(), viewSubject(incarnation.Node(owner)),
		queue.ConcurrentAnswers, func(ctx context.Context, raw []byte) ([]byte, error) {
			admitted := suiteWires().views.Admit(raw, guard, time.Now())
			if admitted.Disposition != signedask.Admitted {
				return nil, errors.New(admitted.Why)
			}
			s.mu.Lock()
			s.asked = append(s.asked, admitted.Request)
			answer := s.answer
			s.mu.Unlock()
			rep := answer(admitted.Request)
			if rep == nil {
				return nil, errors.New("the stand-in says nothing")
			}
			rep.Request = admitted.Request.ID
			if rep.V == 0 {
				rep.V = FleetWireVersion
			}
			if rep.Holder == "" {
				rep.Holder = owner
			}
			return suiteWires().views.SealReply(*rep)
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unsub(context.WithoutCancel(t.Context())) })
	return s
}

// answering has the stand-in answer with answer from now on.
func (s *standIn) answering(answer func(viewRequest) *viewReply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = answer
}

// requests is everything the stand-in was asked.
func (s *standIn) requests() []viewRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]viewRequest(nil), s.asked...)
}

// says is an answer of the holder's own word, carrying view.
func says(answer holderAnswer, view *View) func(viewRequest) *viewReply {
	return func(viewRequest) *viewReply { return &viewReply{Answer: answer, Hub: "hub-1", N: 1, View: view} }
}

// newReader is node viewAsker's reader on a client of broker, over leases.
func newReader(t *testing.T, broker *memory.Broker, leases coord.LeaseGetter) *Reader {
	t.Helper()
	r, err := NewReader(FleetOptions{Node: viewAsker, Broker: startedClient(t, broker), Leases: leases,
		Wires: suiteWires()})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// runOf is the cases' run on viewSeat at launch job, in status, with browser
// b.
func runOf(status string, b *types.ExecutorBrowser) sandbox.PendingRun {
	return sandbox.PendingRun{TurnID: "turn-1", AgentID: viewSeat.String(), AgentHandle: "dev", LaunchID: job,
		Status: status, Launch: sandbox.LaunchRecord{Browser: b}}
}

// readyBrowser is a ready browser at Chromium major, with what the box printed
// of its other parts.
func readyBrowser(major int) *types.ExecutorBrowser {
	return &types.ExecutorBrowser{State: browser.EnsureReady, Chromium: "158.0.8127.18", ChromiumMajor: major,
		Build: browser.BuildExpected, Sandbox: browser.SandboxRequired, Node: "v22.11.0", Helper: "1",
		Pin: "0.0.41"}
}

// EACH OUTCOME IS DECIDED WHERE IT IS KNOWN: the record decides what it can,
// asking no holder: not_running for none, another launch's, a decided ending
// (ended, never running) or a status other than running keeping no box;
// launching; a browser none, withheld or below the floor, held box or not;
// box_paused for a box the record keeps, paused or claimed, unless a loss took
// it. Only a running record whose browser relays its screen asks the holder:
// silence, busy, another build or version is owner_silent naming the node
// asked, none where nothing holds the seat; an unheard relay is null.
//
// Mutations, each red: judge box_paused by the stamp alone, or keep a lost
// job's box whatever its loss; judge a held box before its browser; read a
// later version's reply as this build's; judge a stopped run by status alone.
func TestEachOutcomeIsDecidedWhereItIsKnown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		leases := &seatLease{owner: viewOwner}
		holder := serveHolder(t, broker, viewOwner, says(answerReady, &View{Outcome: OutcomeReady}))
		r := newReader(t, broker, leases)
		viewer, other := uuid.New(), uuid.New()
		parked := runOf(sandbox.StatusAwaiting, readyBrowser(158))
		parked.SandboxID, parked.UpdatedAt = "box-1", time.Now().UTC()
		stamped := runOf(sandbox.StatusRunning, readyBrowser(158))
		stamped.SandboxID, stamped.PausedAt = "box-1", time.Now().UTC()
		ended := runOf("completed", readyBrowser(158))
		withheld := &types.ExecutorBrowser{State: browser.EnsureWithheld, Reason: browser.ReasonChromiumMissing,
			Cause: browser.CauseNotOnPath}
		parkedNone := runOf(sandbox.StatusAwaiting, nil)
		parkedNone.SandboxID, parkedNone.UpdatedAt = "box-1", time.Now().UTC()
		parkedWithheld := runOf(sandbox.StatusAwaiting, withheld)
		parkedWithheld.SandboxID, parkedWithheld.UpdatedAt = "box-1", time.Now().UTC()
		// A CLAIM: the record a collection claimed for its job's completion,
		// or an answer's resume claimed, resumed and naming its box, whose
		// pause a collection stamps only as its read ends.
		claim := runOf(sandbox.StatusResumed, readyBrowser(158))
		claim.SandboxID = "box-1"
		claimedAnswer := claim
		claimedAnswer.Answer = &sandbox.RecordedAnswer{Via: types.AnswerViaChat}
		claimedBoxless := runOf(sandbox.StatusResumed, readyBrowser(158))
		boxGone := &sandbox.JobLoss{Cause: sandbox.LossBoxGone, Node: "node-b", At: time.Now().UTC()}
		lostWithBox, lostBoxLeft, stampedLost := claim, claim, stamped
		lostWithBox.Lost, stampedLost.Lost = boxGone, boxGone
		lostBoxLeft.Lost = &sandbox.JobLoss{Cause: sandbox.LossEngineRestarted, Node: "node-b",
			At: time.Now().UTC()}
		seen := time.Now().UTC().Add(-time.Second)
		for _, c := range []struct {
			name   string
			run    sandbox.PendingRun
			found  bool
			owner  string
			answer func(viewRequest) *viewReply
			want   ViewOutcome
			status string
			node   string
			asks   bool
		}{
			{name: "no record", want: OutcomeNotRunning},
			{name: "a record of another launch", run: func() sandbox.PendingRun {
				r := runOf(sandbox.StatusRunning, readyBrowser(158))
				r.LaunchID = otherJob
				return r
			}(), found: true, want: OutcomeNotRunning, status: sandbox.StatusReplaced},
			{name: "a launch starting", run: runOf(sandbox.StatusLaunching, nil), found: true,
				want: OutcomeLaunching},
			{name: "no browser", run: runOf(sandbox.StatusRunning, nil), found: true, want: OutcomeNoBrowser},
			{name: "a browser withheld", run: runOf(sandbox.StatusRunning, withheld), found: true,
				want: OutcomeWithheld},
			{name: "a browser below the floor", run: runOf(sandbox.StatusRunning,
				readyBrowser(browser.MinChromiumMajor-1)), found: true, want: OutcomeLiveViewUnavailable},
			{name: "a parked run holding its box, no pause stamped", run: parked, found: true,
				want: OutcomeBoxPaused},
			{name: "a parked run holding its box, with no browser", run: parkedNone, found: true,
				want: OutcomeNoBrowser},
			{name: "a parked run holding its box, its browser withheld", run: parkedWithheld, found: true,
				want: OutcomeWithheld},
			{name: "a running record whose box is stamped paused", run: stamped, found: true,
				want: OutcomeBoxPaused},
			{name: "a run its collection claimed, naming its box, no pause stamped", run: claim, found: true,
				want: OutcomeBoxPaused},
			{name: "a claimed answer naming its box, no pause stamped", run: claimedAnswer, found: true,
				want: OutcomeBoxPaused},
			{name: "a run its collection claimed, naming no box", run: claimedBoxless, found: true,
				want: OutcomeNotRunning, status: sandbox.StatusResumed},
			{name: "a lost job's claim, its box gone with its host", run: lostWithBox, found: true,
				want: OutcomeNotRunning, status: sandbox.StatusResumed},
			{name: "a lost job's claim, its loss having left its box", run: lostBoxLeft, found: true,
				want: OutcomeBoxPaused},
			{name: "a running record stamped paused, its job lost with its box", run: stampedLost, found: true,
				owner: viewOwner, answer: says(answerReady, &View{Outcome: OutcomeReady}), want: OutcomeReady,
				asks: true},
			{name: "an ended run", run: ended, found: true, want: OutcomeNotRunning, status: "completed"},
			{name: "a running record whose stop is decided", run: stopped(running()), found: true, owner: viewOwner,
				answer: says(answerNotRunning, nil), want: OutcomeNotRunning, status: StatusEnded},
			{name: "a holder hearing its relay", run: runOf(sandbox.StatusRunning, readyBrowser(158)), found: true,
				owner: viewOwner, answer: says(answerReady, &View{Outcome: OutcomeReady,
					Running: browser.RunStateRunning, RelaySeen: seen, Watchers: []Watcher{{Person: viewer,
						Name: "jane"}, {Person: other, Name: "kim"}}, WatchersMore: 2}), want: OutcomeReady,
				asks: true},
			{name: "a holder whose relay is silent", run: runOf(sandbox.StatusRunning, readyBrowser(158)),
				found: true, owner: viewOwner, answer: says(answerHelperSilent, &View{Outcome: OutcomeHelperSilent}),
				want: OutcomeHelperSilent, asks: true},
			{name: "a holder serving no screen yet", run: runOf(sandbox.StatusRunning, readyBrowser(158)),
				found: true, owner: viewOwner, answer: says(answerNoScreen, nil), want: OutcomeHelperSilent,
				asks: true},
			{name: "a silent holder", run: runOf(sandbox.StatusRunning, readyBrowser(158)), found: true,
				owner: viewOwner, answer: func(viewRequest) *viewReply { return nil }, want: OutcomeOwnerSilent,
				node: "node-b", asks: true},
			{name: "a busy holder", run: runOf(sandbox.StatusRunning, readyBrowser(158)), found: true,
				owner: viewOwner, answer: says(answerBusy, nil), want: OutcomeOwnerSilent, node: "node-b",
				asks: true},
			{name: "a holder of another build", run: runOf(sandbox.StatusRunning, readyBrowser(158)), found: true,
				owner: viewOwner, answer: func(viewRequest) *viewReply {
					return &viewReply{Answer: answerUndeclared, Why: "/control"}
				}, want: OutcomeOwnerSilent, node: "node-b", asks: true},
			{name: "a holder of a later version", run: runOf(sandbox.StatusRunning, readyBrowser(158)), found: true,
				owner: viewOwner, answer: func(viewRequest) *viewReply {
					return &viewReply{V: FleetWireVersion + 1, Answer: answerReady, Hub: "hub-1", N: 1,
						View: &View{Outcome: OutcomeReady}}
				}, want: OutcomeOwnerSilent, node: "node-b", asks: true},
			{name: "a seat nothing holds", run: runOf(sandbox.StatusRunning, readyBrowser(158)), found: true,
				want: OutcomeOwnerSilent},
		} {
			time.Sleep(readReuse) // each case a read of its own, past the last one's reuse
			leases.set(c.owner)
			if c.answer != nil {
				holder.answering(c.answer)
			}
			before := len(holder.requests())
			st, err := r.View(t.Context(), ViewQuery{Run: c.run, Found: c.found, TurnID: "turn-1",
				LaunchID: uuid.MustParse(job), Viewer: viewer})
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if st.Outcome != c.want || st.RecordStatus != c.status || st.Node != c.node {
				t.Errorf("%s: %s with status %q naming node %q, want %s with %q naming %q", c.name, st.Outcome,
					st.RecordStatus, st.Node, c.want, c.status, c.node)
			}
			if asked := len(holder.requests()) - before; (asked > 0) != c.asks {
				t.Errorf("%s: the holder was asked %d times: the record decided %v", c.name, asked, !c.asks)
			}
			if st.Floor != browser.MinChromiumMajor || st.TurnID != "turn-1" || st.LaunchID != uuid.MustParse(job) {
				t.Errorf("%s: answered for %s at %s with floor %d", c.name, st.TurnID, st.LaunchID, st.Floor)
			}
			switch c.name {
			case "a browser withheld":
				if b := st.Browser; b == nil || b.Reason != browser.ReasonChromiumMissing ||
					b.Cause != browser.CauseNotOnPath {
					t.Errorf("%s: the browser is %+v, want its reason and cause", c.name, b)
				}
			case "a holder hearing its relay":
				want := []StatusWatcher{{Name: "jane", You: true}, {Name: "kim"}}
				if len(st.Watchers) != 2 || st.Watchers[0] != want[0] || st.Watchers[1] != want[1] ||
					st.WatchersMore != 2 || st.Running != browser.RunStateRunning {
					t.Errorf("%s: watchers %+v and %d more, running %q, want %+v and 2 more, running", c.name,
						st.Watchers, st.WatchersMore, st.Running, want)
				}
				if st.RelaySeen == nil || !st.RelaySeen.Equal(seen) {
					t.Errorf("%s: the relay was last heard %v, want %v", c.name, st.RelaySeen, seen)
				}
			case "a holder whose relay is silent":
				if raw, err := json.Marshal(st); err != nil || !strings.Contains(string(raw), `"relay_seen":null`) {
					t.Errorf("%s: a relay never heard is sent as %s (%v), want null", c.name, raw, err)
				}
			}
		}
	})
}

// AN ANSWER CARRIES THE RECORD'S BROWSER WHATEVER ITS OUTCOME, wherever the
// record names the launch: a launch still starting whose job's attach recorded
// it, a run whose ending is decided, running or parked, one that ended, one
// its collection claimed naming its box, one parked holding its box and one
// running; and none where no record is left or it names another launch, whose
// browser is not the launch's.
//
// Mutations, each red: judge a decided ending, or a launch still starting,
// without the record's browser.
func TestAnAnswerCarriesTheRecordsBrowserWhateverItsOutcome(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		serveHolder(t, broker, viewOwner, says(answerReady, &View{Outcome: OutcomeReady}))
		r := newReader(t, broker, &seatLease{owner: viewOwner})
		parked := runOf(sandbox.StatusAwaiting, readyBrowser(158))
		parked.SandboxID, parked.UpdatedAt = "box-1", time.Now().UTC()
		replaced := running()
		replaced.LaunchID = otherJob
		for _, c := range []struct {
			name  string
			run   sandbox.PendingRun
			found bool
			want  ViewOutcome
		}{
			{"a launch still starting", runOf(sandbox.StatusLaunching, readyBrowser(158)), true, OutcomeLaunching},
			{"a running run whose stop is decided", stopped(running()), true, OutcomeNotRunning},
			{"a parked run whose loss is decided", lost(parked), true, OutcomeNotRunning},
			{"an ended run", runOf("completed", readyBrowser(158)), true, OutcomeNotRunning},
			{"a run its collection claimed, naming its box", claimed(running()), true, OutcomeBoxPaused},
			{"a parked run holding its box", parked, true, OutcomeBoxPaused},
			{"a running run", running(), true, OutcomeReady},
			{"a record of another launch", replaced, true, OutcomeNotRunning},
			{"no record", sandbox.PendingRun{}, false, OutcomeNotRunning},
		} {
			time.Sleep(readReuse) // each case a read of its own, past the last one's reuse
			st, err := r.View(t.Context(), ViewQuery{Run: c.run, Found: c.found, TurnID: "turn-1",
				LaunchID: uuid.MustParse(job), Viewer: uuid.New()})
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			var want *Browser
			if c.found && c.run.LaunchID == job {
				want = browserOf(c.run.Launch.Browser)
			}
			if st.Outcome != c.want || (st.Browser == nil) != (want == nil) || want != nil && *st.Browser != *want {
				t.Errorf("%s: %s with browser %+v, want %s with %+v", c.name, st.Outcome, st.Browser, c.want, want)
			}
		}
	})
}

// leasesFunc is leases read through a case's own function, which a bubble
// hands its waits as a literal (internal/fixedwait).
type leasesFunc func(ctx context.Context, key string) (*coord.Lease, error)

func (f leasesFunc) Get(ctx context.Context, key string) (*coord.Lease, error) { return f(ctx, key) }

// AN ASK CARRIES THE WAIT IT WAITS: an ask whose read of the seat's lease took
// half a second less half a millisecond of its two-second budget tells the
// holder 1,501 ms, the wait left in whole milliseconds rounded up
// (signedask.WaitMS), so the holder never counts a wait shorter than its
// asker's; and a read whose caller's context has ended asks nothing.
//
// Mutations, each red: carry the wait truncated to its milliseconds, and the
// holder is told 1,500; start the ask for a read whose context has ended, and
// the holder is asked again.
func TestAnAskCarriesTheWaitItWaits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		holder := serveHolder(t, broker, viewOwner, says(answerReady, &View{Outcome: OutcomeReady}))
		leases := &seatLease{owner: viewOwner}
		r := newReader(t, broker, leasesFunc(func(ctx context.Context, key string) (*coord.Lease, error) {
			time.Sleep(500*time.Millisecond - 500*time.Microsecond)
			return leases.Get(ctx, key)
		}))
		query := ViewQuery{Run: runOf(sandbox.StatusRunning, readyBrowser(158)), Found: true, TurnID: "turn-1",
			LaunchID: uuid.MustParse(job), Viewer: uuid.New()}
		if st, err := r.View(t.Context(), query); err != nil || st.Outcome != OutcomeReady {
			t.Fatalf("the read was answered %s, %v; want ready", st.Outcome, err)
		}
		if asked := holder.requests(); len(asked) != 1 || asked[0].BudgetMS != 1501 {
			t.Errorf("an ask with 1,500.5 ms left was asked %+v; want once, carrying 1501 ms", asked)
		}
		time.Sleep(readReuse)
		gone, end := context.WithCancel(t.Context())
		end()
		if st, err := r.View(gone, query); !errors.Is(err, context.Canceled) {
			t.Errorf("a read whose context had ended was answered %s, %v; want its context's end", st.Outcome, err)
		}
		time.Sleep(askBudget)
		if got := len(holder.requests()); got != 1 {
			t.Errorf("a read whose context had ended asked the holder: %d asks in all, want 1", got)
		}
	})
}

// READS OF ONE LAUNCH ON A NODE SHARE ONE ASK AND ITS ANSWER: five people
// reading a launch at once are answered from one ask of its holder, each
// marked as themselves among its watchers; a read inside [readReuse] of that
// answer asks nothing, one after it asks again, and another launch's read is
// asked on its own. So what a node's readers make a holder keep is one ask a
// launch each ten seconds, however many read it.
//
// Mutation: ask the holder for every read, and it is asked five times at once
// and again inside the reuse.
func TestReadsOfOneLaunchShareOneAskAndItsAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		people := make([]uuid.UUID, 5)
		watchers := make([]Watcher, len(people))
		for i := range people {
			people[i] = uuid.New()
			watchers[i] = Watcher{Person: people[i], Name: fmt.Sprintf("p%d", i)}
		}
		holder := serveHolder(t, broker, viewOwner, func(viewRequest) *viewReply {
			time.Sleep(askBudget / 4)
			return &viewReply{Answer: answerReady, Hub: "hub-1", N: 1, View: &View{Outcome: OutcomeReady,
				Watchers: watchers}}
		})
		r := newReader(t, broker, &seatLease{owner: viewOwner})
		read := func(person uuid.UUID, launch string) Status {
			run := runOf(sandbox.StatusRunning, readyBrowser(158))
			run.LaunchID = launch
			st, err := r.View(t.Context(), ViewQuery{Run: run, Found: true, TurnID: "turn-1",
				LaunchID: uuid.MustParse(launch), Viewer: person})
			if err != nil || st.Outcome != OutcomeReady {
				t.Errorf("a read was answered %s, %v; want ready", st.Outcome, err)
			}
			return st
		}
		var wg sync.WaitGroup
		for i, person := range people {
			wg.Go(func() {
				st := read(person, job)
				for j, w := range st.Watchers {
					if w.You != (j == i) {
						t.Errorf("person %d's read marks watcher %d as them: %v", i, j, w.You)
					}
				}
			})
		}
		wg.Wait()
		if got := len(holder.requests()); got != 1 {
			t.Errorf("five reads at once asked the holder %d times, want once", got)
		}
		time.Sleep(readReuse - time.Nanosecond)
		read(people[0], job)
		if got := len(holder.requests()); got != 1 {
			t.Errorf("a read inside the reuse asked the holder again: %d asks, want 1", got)
		}
		time.Sleep(time.Nanosecond)
		read(people[0], job)
		read(people[0], otherJob)
		if got := len(holder.requests()); got != 3 {
			t.Errorf("a read once the reuse ran out and one of another launch made %d asks in all, want 3", got)
		}
	})
}

// AN ASK OUTLIVES THE READER THAT STARTED IT: one reader's ask of a launch is
// in the holder's hand when a second reader comes to wait on it, and the first
// reader's context ends. The first stops waiting, answered its own end, and
// the ask goes on: the second is answered ready from it, and so is a read
// inside readReuse. A reader that leaves with nobody waiting leaves its ask
// going too, and the next read is answered from it. So the node asks a
// launch's holder once each readReuse, whatever its readers do.
//
// Mutations, each red: run the ask on its first reader's context, and the
// second is answered that reader's end; keep a reader waiting for the ask past
// its own end, and the first is told owner_silent; keep nothing an ask heard,
// and the read inside readReuse asks again.
func TestAnAskOutlivesTheReaderThatStartedIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		type hold struct {
			inHand, release chan struct{}
			letGo           func()
		}
		holds := make([]hold, 2)
		for i := range holds {
			release := make(chan struct{})
			holds[i] = hold{inHand: make(chan struct{}), release: release,
				letGo: sync.OnceFunc(func() { close(release) })}
			t.Cleanup(holds[i].letGo)
		}
		var calls atomic.Int32
		holder := serveHolder(t, broker, viewOwner, func(viewRequest) *viewReply {
			if n := int(calls.Add(1)) - 1; n < len(holds) {
				close(holds[n].inHand)
				<-holds[n].release
			}
			return &viewReply{Answer: answerReady, Hub: "hub-1", N: 1, View: &View{Outcome: OutcomeReady}}
		})
		r := newReader(t, broker, &seatLease{owner: viewOwner})
		query := ViewQuery{Run: runOf(sandbox.StatusRunning, readyBrowser(158)), Found: true, TurnID: "turn-1",
			LaunchID: uuid.MustParse(job), Viewer: uuid.New()}
		type answer struct {
			st  Status
			err error
		}
		read := func(ctx context.Context) chan answer {
			answered := make(chan answer, 1)
			go func() {
				st, err := r.View(ctx, query)
				answered <- answer{st, err}
			}()
			return answered
		}
		leaving, leave := context.WithCancel(t.Context())
		defer leave()
		first := read(leaving)
		<-holds[0].inHand
		second := read(t.Context())
		synctest.Wait()
		leave()
		if got := <-first; !errors.Is(got.err, context.Canceled) {
			t.Errorf("the read whose context ended was answered %s naming %q, %v; want its context's end",
				got.st.Outcome, got.st.Node, got.err)
		}
		holds[0].letGo()
		if got := <-second; got.err != nil || got.st.Outcome != OutcomeReady {
			t.Errorf("the read waiting on the ask its first reader left was answered %s naming %q, %v; want ready "+
				"from that ask", got.st.Outcome, got.st.Node, got.err)
		}
		time.Sleep(readReuse - time.Nanosecond)
		if got := <-read(t.Context()); got.err != nil || got.st.Outcome != OutcomeReady {
			t.Errorf("a read inside the reuse was answered %s, %v; want that ask's ready", got.st.Outcome, got.err)
		}
		if asked := len(holder.requests()); asked != 1 {
			t.Errorf("three reads inside the reuse asked the holder %d times, want once", asked)
		}

		time.Sleep(time.Nanosecond)
		alone, goAway := context.WithCancel(t.Context())
		defer goAway()
		third := read(alone)
		<-holds[1].inHand
		goAway()
		if got := <-third; !errors.Is(got.err, context.Canceled) {
			t.Errorf("the read nobody waited with was answered %s, %v; want its context's end", got.st.Outcome,
				got.err)
		}
		holds[1].letGo()
		synctest.Wait()
		if got := <-read(t.Context()); got.err != nil || got.st.Outcome != OutcomeReady {
			t.Errorf("a read after its reader left the ask was answered %s naming %q, %v; want that ask's ready",
				got.st.Outcome, got.st.Node, got.err)
		}
		if asked := len(holder.requests()); asked != 2 {
			t.Errorf("the holder was asked %d times in all, want twice: once each readReuse", asked)
		}
	})
}

// A CHANGE A GESTURE HERE STORED ENDS THE SHARED READ OF ITS LAUNCH. Told of
// it ([Reader.Forget]) well inside [readReuse], the node asks the holder
// afresh for its next read of the launch, which shows the change, and the
// reads after share that ask. An ask out when it was told answers only the
// reads already waiting on it; another launch's read stays shared.
//
// Mutations, each red: forget nothing, and the read after the change shows
// the browser free; forget only a read whose ask has ended, and the read after
// the change waits on the ask still out; have that ask take the shared read
// back as it ends, and a later read shows the change undone; forget every
// launch, and another launch's read asks again; ask afresh for every read
// after a change, and the read beside it asks again.
func TestAChangeAGestureHereStoredEndsTheSharedReadOfItsLaunch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		var (
			mu              sync.Mutex
			epoch           int64
			release, inHand chan struct{}
		)
		holder := serveHolder(t, broker, viewOwner, func(viewRequest) *viewReply {
			mu.Lock()
			held := &control.View{Phase: control.PhaseFree}
			if epoch > 0 {
				held = &control.View{Phase: control.PhaseTaking, Epoch: epoch}
			}
			hold, told := release, inHand
			release, inHand = nil, nil
			mu.Unlock()
			if hold != nil {
				close(told)
				<-hold
			}
			return &viewReply{Answer: answerReady, Hub: "hub-1", N: 1, View: &View{Outcome: OutcomeReady,
				ControlServed: true, Control: held}}
		})
		r := newReader(t, broker, &seatLease{owner: viewOwner})
		type answer struct {
			st  Status
			err error
		}
		read := func(launch string) chan answer {
			answered := make(chan answer, 1)
			go func() {
				run := runOf(sandbox.StatusRunning, readyBrowser(158))
				run.LaunchID = launch
				st, err := r.View(t.Context(), ViewQuery{Run: run, Found: true, TurnID: "turn-1",
					LaunchID: uuid.MustParse(launch), Viewer: uuid.New()})
				answered <- answer{st, err}
			}()
			return answered
		}
		shows := func(what string, got answer, phase control.Phase, at int64) {
			t.Helper()
			if c := got.st.Control; got.err != nil || c == nil || c.Phase != phase || c.Epoch != at {
				t.Errorf("%s shows %+v, %v; want %s at epoch %d", what, c, got.err, phase, at)
			}
		}
		change := func(to int64) {
			mu.Lock()
			epoch = to
			mu.Unlock()
			r.Forget(uuid.MustParse(job))
		}
		asked := func(what string, want int) {
			t.Helper()
			if got := len(holder.requests()); got != want {
				t.Errorf("%s: the holder was asked %d times in all, want %d", what, got, want)
			}
		}

		shows("the first read", <-read(job), control.PhaseFree, 0)
		<-read(otherJob)
		change(1)
		shows("the read after the change", <-read(job), control.PhaseTaking, 1)
		shows("a read beside it", <-read(job), control.PhaseTaking, 1)
		<-read(otherJob)
		asked("a read after a change, one beside it and another launch's", 3)

		time.Sleep(readReuse)
		mu.Lock()
		hold, told := make(chan struct{}), make(chan struct{})
		release, inHand = hold, told
		mu.Unlock()
		letGo := sync.OnceFunc(func() { close(hold) })
		defer letGo()
		before := read(job)
		<-told
		change(2)
		after := read(job)
		synctest.Wait()
		select {
		case got := <-after:
			shows("the read begun after the second change", got, control.PhaseTaking, 2)
		default:
			t.Error("the read begun after the second change waits on the ask out from before it")
		}
		letGo()
		shows("the read waiting on the ask out before the second change", <-before, control.PhaseTaking, 1)
		shows("a read after the ask out across the second change ended", <-read(job), control.PhaseTaking, 2)
		asked("the ask out across the second change, the one after it and a read sharing that", 5)
	})
}

// THE QUERY CARRIES NO WORD OF THE PAGE: whatever a holder's read sends, its
// view's tabs, dialogs, file chooser, boot or rev included (one of a build
// that did not leave them out), the reader's answer names no tab, title,
// address or dialog, and no boot or rev, while it does carry the box's state.
//
// Mutation: pass the holder's view through, its tabs, dialogs, boot and rev
// with it, and the page's words reach the answer.
func TestTheQueryCarriesNoWordOfThePage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		serveHolder(t, broker, viewOwner, says(answerReady, &View{Outcome: OutcomeReady,
			Running: browser.RunStateRunning, Boot: "0123456789abcdef", Rev: 41,
			Tabs: []browser.Tab{{ID: "t1", Title: "The quarterly ledger", Front: true,
				URL: "https://example.com/ledger?token=SECRET-IN-ADDRESS"}},
			Dialogs: []browser.Dialog{{ID: "d1", Tab: "t1", Type: browser.DialogPrompt,
				Message: "Your SECRET-IN-DIALOG?", Default: "SECRET-IN-DEFAULT"}},
			FileChooser: &browser.FileChooser{Tab: "t1"}}))
		r := newReader(t, broker, &seatLease{owner: viewOwner})
		st, err := r.View(t.Context(), ViewQuery{Run: runOf(sandbox.StatusRunning, readyBrowser(158)), Found: true,
			TurnID: "turn-1", LaunchID: uuid.MustParse(job), Viewer: uuid.New()})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"running":"running"`) {
			t.Fatalf("the answer carries no state of the box: %s", raw)
		}
		for _, word := range []string{`"tabs"`, "quarterly ledger", "SECRET-IN-ADDRESS", `"boot"`,
			"0123456789abcdef", `"rev"`, `"dialogs"`, "SECRET-IN-DIALOG", "SECRET-IN-DEFAULT", `"file_chooser"`} {
			if strings.Contains(string(raw), word) {
				t.Errorf("the answer carries %s of the page: %s", word, raw)
			}
		}
	})
}

// A READ CARRIES THE HOLDER'S CONTROL ACROSS THE FLEET: a holder's view of a
// person's control crosses the signed view reply whole, so the node asking
// tells each reader its phase, epoch, the holder's seat handle and since
// when, marked you for the person holding it alone, which the holder's id,
// crossing between nodes and told no reader, is what lets it; and whether the
// holder serves control. One ask's answer is every reader's here, so only the
// id it carries can mark each.
//
// Mutations, each red: leave the control out of the view between nodes;
// leave its owner out.
func TestAReadCarriesTheHoldersControlAcrossTheFleet(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		jane, ben := uuid.New(), uuid.New()
		since := time.Date(2026, 12, 5, 14, 5, 0, 0, time.UTC)
		serveHolder(t, broker, viewOwner, says(answerReady, &View{Outcome: OutcomeReady,
			Running: browser.RunStateRunning, Watchers: []Watcher{}, ControlServed: true,
			Control: &control.View{Phase: control.PhaseHeld, Epoch: 3, Owner: jane, Holder: "jane-founder",
				Since: since}}))
		r := newReader(t, broker, &seatLease{owner: viewOwner})
		for _, viewer := range []uuid.UUID{jane, ben} {
			st, err := r.View(t.Context(), ViewQuery{Run: runOf(sandbox.StatusRunning, readyBrowser(158)),
				Found: true, TurnID: "turn-1", LaunchID: uuid.MustParse(job), Viewer: viewer})
			want := StatusControl{Phase: control.PhaseHeld, Epoch: 3, Holder: "jane-founder", You: viewer == jane,
				Since: &since}
			if err != nil || st.Control == nil || !reflect.DeepEqual(*st.Control, want) || !st.ControlServed {
				t.Errorf("a read for %s across the fleet showed %+v (served %v, %v), want %+v", viewer, st.Control,
					st.ControlServed, err, want)
			}
		}
	})
}

// replies is an asker that keeps every reply its asks were handed, each
// opened as the reply to the request it was handed for.
type replies struct {
	*memory.Queue
	mu  sync.Mutex
	got []viewReply
}

func (r *replies) AskEach(ctx context.Context, subject string, request []byte, each func([]byte) bool) error {
	asked := suiteWires().views.Admit(request, suiteWires().views.Guard(signedasktest.Uncounted), time.Now())
	return r.Queue.AskEach(ctx, subject, request, func(reply []byte) bool {
		if rep, why, err := suiteWires().views.OpenReply(reply, asked.Request.ID); err == nil && why == "" {
			r.mu.Lock()
			r.got = append(r.got, rep)
			r.mu.Unlock()
		}
		return each(reply)
	})
}

// THE QUERY TAKES NO LEASE AND NO FRAME: a read of a watched hub's browser,
// over the holder's real view server, leaves the hub's leases as they were
// and is answered with no frame and a view without its tabs.
//
// Mutation: ask in watch mode, and the read takes the asking node's lease and
// is sent the hub's frame.
func TestTheQueryTakesNoLeaseAndNoFrame(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		h := newHub(t, job, NewLimits(nil))
		stop, err := ServeViews(t.Context(), ViewServerOptions{Node: "node-b", Owner: viewOwner,
			Held: signedasktest.Uncounted, Broker: startedClient(t, broker), Wires: suiteWires(),
			Openings: &openingsOf{verdict: httprelay.Serve, hub: h}, Answers: queue.NewAnswerBudget(nil)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
		if err := h.Watch("node-c", nextOrder(), []Watcher{{Person: uuid.New(), Name: "kim"}}, 0); err != nil {
			t.Fatal(err)
		}
		boot := bootOf(5)
		if err := h.State(t.Context(), readOf(stateOf(boot, 1))); err != nil {
			t.Fatal(err)
		}
		if err := post(t, h, boot, 1); err != nil {
			t.Fatal(err)
		}
		kept := &replies{Queue: startedClient(t, broker)}
		r, err := NewReader(FleetOptions{Node: viewAsker, Broker: kept, Leases: &seatLease{owner: viewOwner},
			Wires: suiteWires()})
		if err != nil {
			t.Fatal(err)
		}
		st, err := r.View(t.Context(), ViewQuery{Run: runOf(sandbox.StatusRunning, readyBrowser(158)), Found: true,
			TurnID: "turn-1", LaunchID: uuid.MustParse(job), Viewer: uuid.New()})
		if err != nil || st.Outcome != OutcomeReady {
			t.Fatalf("the read was answered %s, %v; want ready", st.Outcome, err)
		}
		h.mu.Lock()
		_, leased := h.leases[viewAsker]
		leases := len(h.leases)
		h.mu.Unlock()
		if leased || leases != 1 {
			t.Errorf("a read left the hub %d leases, the asking node's among them %v: want node-c's alone", leases,
				leased)
		}
		kept.mu.Lock()
		defer kept.mu.Unlock()
		if len(kept.got) != 1 {
			t.Fatalf("the read was handed %d replies, want one", len(kept.got))
		}
		if rep := kept.got[0]; rep.Frame != nil || rep.View == nil || rep.View.Tabs != nil {
			t.Errorf("the read was sent frame %v and a view with tabs %v, want no frame and no tabs",
				rep.Frame != nil, rep.View != nil && rep.View.Tabs != nil)
		}
	})
}

// THE VIEW'S MESSAGES TELL THE ASKING LOOP WHAT THEY CARRY
// (internal/browser/holderask): a request is about its seat and run, and
// takes every member of a binding, the rest kept; a reply names its version,
// the incarnation that sent it, its answer and why; and read as another
// build's, it keeps only its version, request and holder, undeclared, saying
// why.
//
// Mutations, each red: name the launch for the seat; leave the wait unbound;
// name no holder in a reply, so another process's answer passes for the
// incarnation's; drop why; keep another build's view.
func TestTheViewsMessagesTellTheAskingLoopWhatTheyCarry(t *testing.T) {
	t.Parallel()
	q := viewRequest{Node: viewAsker, Seat: viewSeat, TurnID: "turn-1", LaunchID: uuid.MustParse(job),
		Mode: modeWatch, Order: 7, Watchers: []Watcher{{Person: uuid.New(), Name: "kim"}}, More: 2}
	if seat, turn := q.About(); seat != viewSeat || turn != "turn-1" {
		t.Errorf("a request is about seat %s and run %q, want %s and turn-1", seat, turn, viewSeat)
	}
	deadline := time.Date(2026, time.December, 4, 9, 0, 0, 0, time.UTC)
	want := q
	want.V, want.ID, want.Deadline, want.BudgetMS, want.Holder = FleetWireVersion, "request-1", deadline, 1501,
		viewOwner
	if got := q.Bound(holderask.Binding{V: FleetWireVersion, ID: "request-1", Deadline: deadline,
		BudgetMS: 1501, Holder: viewOwner}); !reflect.DeepEqual(got, want) {
		t.Errorf("a request bound is %+v, want %+v", got, want)
	}
	invalid := viewReply{V: FleetWireVersion, Request: "request-1", Holder: viewOwner, Answer: answerInvalid,
		Why: "more watchers than the bound"}
	if said := invalid.Said(); said != (holderask.Said{V: FleetWireVersion, Holder: viewOwner,
		Answer: holderask.Invalid, Why: "more watchers than the bound"}) {
		t.Errorf("a reply tells the loop %+v; want its version, holder, answer and why", said)
	}
	newer := viewReply{V: FleetWireVersion + 1, Request: "request-1", Holder: viewOwner, Answer: answerReady,
		Hub: "hub-1", N: 3, View: &View{Outcome: OutcomeReady}}
	if got := newer.Foreign("another build's"); !reflect.DeepEqual(got, viewReply{V: FleetWireVersion + 1,
		Request: "request-1", Holder: viewOwner, Answer: answerUndeclared, Why: "another build's"}) {
		t.Errorf("another build's reply reads %+v; want its version, request and holder alone, undeclared, "+
			"saying why", got)
	}
}
