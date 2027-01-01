package maintenance_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/maintenance"
	"github.com/crewlet/crewlet/internal/queue"
	qmem "github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// letter is mail addressed to a seat, so a test can ask whether a mailbox
// still holds what was sent to it.
type letter struct {
	Body string `json:"body"`
}

func (letter) EventType() string { return "test.mailbox_letter" }

func init() { events.Register[letter]() }

// grace is the shipped grace period, named short for the arithmetic below.
const grace = maintenance.MailboxRetirementGrace

// roster is a controllable active revision: the handles it names, or the
// error that makes it unknown.
type roster struct {
	mu      sync.Mutex
	handles []string
	err     error
	// after, when set, runs once the next read has its answer and before the
	// reader has it, once: how a test changes the company right behind a read.
	after func()
}

func (r *roster) read(context.Context) ([]placement.Seat, error) {
	r.mu.Lock()
	after, handles, err := r.after, r.handles, r.err
	r.after = nil
	r.mu.Unlock()
	if after != nil {
		after()
	}
	if err != nil {
		return nil, err
	}
	return seats(handles...), nil
}

// then has f run right behind the next read ([roster.after]).
func (r *roster) then(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.after = f
}

func (r *roster) set(handles ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handles, r.err = handles, nil
}

func (r *roster) fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err = err
}

// gatedQueue counts subscription deletes, and can hold them at a gate or fail
// them, so a test can act in the middle of a retirement.
type gatedQueue struct {
	*qmem.Queue

	deletes atomic.Int32

	mu          sync.Mutex
	gate        chan struct{}
	entered     chan struct{}
	failure     error
	listFailure error
}

func (q *gatedQueue) ListSubscriptions(ctx context.Context, topicPattern string) ([]queue.Subscription, error) {
	q.mu.Lock()
	failure := q.listFailure
	q.mu.Unlock()
	if failure != nil {
		return nil, failure
	}
	return q.Queue.ListSubscriptions(ctx, topicPattern)
}

func (q *gatedQueue) failListings(err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.listFailure = err
}

func (q *gatedQueue) DeleteSubscription(ctx context.Context, topic, group string, end queue.MailEnd) (bool, error) {
	q.mu.Lock()
	gate, entered, failure := q.gate, q.entered, q.failure
	q.gate, q.entered = nil, nil
	q.mu.Unlock()
	if entered != nil {
		close(entered)
	}
	if gate != nil {
		// The caller's deadline still applies, as it does to a broker
		// request, so a test can tell a retirement that gave up on time
		// from one that waited out whatever held it.
		select {
		case <-gate:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	if failure != nil {
		return false, failure
	}
	q.deletes.Add(1)
	return q.Queue.DeleteSubscription(ctx, topic, group, end)
}

// holdNextDelete makes the next subscription delete wait until release is
// closed, returning a channel closed when the delete is reached.
func (q *gatedQueue) holdNextDelete(release chan struct{}) <-chan struct{} {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.gate, q.entered = release, make(chan struct{})
	return q.entered
}

func (q *gatedQueue) failDeletes(err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.failure = err
}

// runRetirements records every call a retirement makes to end a seat's executors,
// what it could see at that moment, and can be made to fail, or to leave runs
// waiting on calls still running.
type runRetirements struct {
	mu      sync.Mutex
	calls   []runRetirement
	failure error
	waiting maintenance.SeatRunsWaiting
	// observe, when set, runs inside each call, so a test can read the
	// state of the world the retirement is in the middle of. Handed the
	// SEAT, which is what the retirement ends runs by.
	observe func(seat uuid.UUID) runRetirement
}

type runRetirement struct {
	// seat is what the runs were selected by, and handle the label the
	// retirement's record carried beside it — empty for a mailbox the
	// broker's listing alone found.
	seat          uuid.UUID
	handle, owner string
	epoch         int64
	// inboxThere and controlThere are whether the seat's subscriptions still
	// existed when the runs were ended.
	inboxThere, controlThere bool
	// claimable is whether another node could claim the seat at that moment.
	claimable bool
}

func (r *runRetirements) retire(_ context.Context, seat uuid.UUID, handle, owner string, epoch int64,
) (maintenance.SeatRunsWaiting, error) {
	r.mu.Lock()
	observe, failure, waiting := r.observe, r.failure, r.waiting
	r.mu.Unlock()
	call := runRetirement{seat: seat, handle: handle, owner: owner, epoch: epoch}
	if observe != nil {
		seen := observe(seat)
		call.inboxThere, call.controlThere, call.claimable = seen.inboxThere, seen.controlThere, seen.claimable
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
	return waiting, failure
}

// wait has every later call leave runs waiting on the calls w names, or none
// for the zero value.
func (r *runRetirements) wait(w maintenance.SeatRunsWaiting) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.waiting = w
}

func (r *runRetirements) recorded() []runRetirement {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func (r *runRetirements) fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failure = err
}

// sessionRetirements records every call a retirement makes to remove a seat's
// executor sessions, what the retirement had done by then, and can be made to
// fail.
type sessionRetirements struct {
	mu      sync.Mutex
	calls   []sessionRetirement
	failure error
	// runs is the run retirer of the same harness, read inside each call so
	// a case can say whether the seat's runs were ended first.
	runs *runRetirements
}

type sessionRetirement struct {
	seat     uuid.UUID
	handle   string
	retiring time.Time
	// runsEnded is how many run retirements had been made when the
	// sessions were removed.
	runsEnded int
}

func (r *sessionRetirements) retire(_ context.Context, seat uuid.UUID, handle string,
	retiring time.Time) error {

	ended := len(r.runs.recorded())
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, sessionRetirement{seat: seat, handle: handle,
		retiring: retiring, runsEnded: ended})
	return r.failure
}

func (r *sessionRetirements) recorded() []sessionRetirement {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func (r *sessionRetirements) fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failure = err
}

// workRetirements records every call a retirement makes to re-home a seat's
// work, what the retirement had done by then, and can be made to fail.
type workRetirements struct {
	mu      sync.Mutex
	calls   []workRetirement
	failure error
	// runs is the run retirer of the same harness, read inside each call so
	// a case can say whether the seat's runs were still there.
	runs *runRetirements
	// observe, when set, runs inside each call, as [runRetirements.observe]
	// does.
	observe func(seat uuid.UUID) runRetirement
}

type workRetirement struct {
	seat     uuid.UUID
	handle   string
	retiring time.Time
	// runsEnded is how many run retirements had been made by then.
	runsEnded int
	// seen is what the call could see of the seat: its subscriptions, and
	// whether another node could claim it.
	seen runRetirement
}

func (r *workRetirements) retire(_ context.Context, seat uuid.UUID, handle string,
	retiring time.Time) error {

	r.mu.Lock()
	observe, failure := r.observe, r.failure
	r.mu.Unlock()
	call := workRetirement{seat: seat, handle: handle, retiring: retiring,
		runsEnded: len(r.runs.recorded())}
	if observe != nil {
		call.seen = observe(seat)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
	return failure
}

func (r *workRetirements) recorded() []workRetirement {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func (r *workRetirements) fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failure = err
}

// emailErasures is the book of all emails as a retirement reaches it: how many each seat has,
// and what the retirement had done when it was asked to delete them. It can be made to fail.
type emailErasures struct {
	mu      sync.Mutex
	kept    map[uuid.UUID]int
	calls   []runRetirement
	runs    []int
	failure error
	observe func(uuid.UUID) runRetirement
	ended   func() []runRetirement
}

func (e *emailErasures) erase(_ context.Context, seat uuid.UUID, _ string) error {
	seen, ended := e.observe(seat), len(e.ended())
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls, e.runs = append(e.calls, seen), append(e.runs, ended)
	if e.failure == nil {
		delete(e.kept, seat)
	}
	return e.failure
}

func (e *emailErasures) of(handle string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.kept[seatID(handle)]
}

type mailboxHarness struct {
	t       *testing.T
	records *coordmem.Fleet
	// registry is the registry's clock, in Unix nanoseconds: a tick sets it,
	// and the registry stamps every mark on it.
	registry atomic.Int64
	queue    *gatedQueue
	leases   coord.Backend
	roster   *roster
	work     *workRetirements
	runs     *runRetirements
	sessions *sessionRetirements
	emails   *emailErasures
	m        *maintenance.Mailboxes
	// builds numbers every Mailboxes this harness makes, so each claims
	// seat leases under an owner of its own, as each process does.
	builds atomic.Int32
}

// harnessLeaseTTL is the seat lease TTL the harness's retirements claim with:
// long enough that no test's work limit is the lease's rather than the budget's
// unless the test says so.
const harnessLeaseTTL = time.Hour

func newMailboxHarness(t *testing.T, tune func(*maintenance.MailboxOptions)) *mailboxHarness {
	t.Helper()
	q := qmem.New()
	if err := q.Start(t.Context()); err != nil {
		t.Fatalf("queue.Start: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	runs := &runRetirements{}
	h := &mailboxHarness{
		t: t, records: coordmem.NewFleet(), queue: &gatedQueue{Queue: q},
		leases: &coordmem.Backend{}, roster: &roster{}, runs: runs,
		work: &workRetirements{runs: runs}, sessions: &sessionRetirements{runs: runs},
		emails: &emailErasures{kept: map[uuid.UUID]int{seatID("swe"): 3, seatID("qa"): 2}},
	}
	h.emails.observe, h.emails.ended = h.observeRetirement, h.runs.recorded
	h.records.Clock = h.registryNow
	h.setRegistry(base)
	h.m = h.build(tune)
	return h
}

func (h *mailboxHarness) registryNow() time.Time { return time.Unix(0, h.registry.Load()).UTC() }

func (h *mailboxHarness) setRegistry(at time.Time) { h.registry.Store(at.UnixNano()) }

// stamped is the registry's stamp of a mark it took at at.
func stamped(at time.Time) coord.Stored[coord.InMailboxes] {
	return coord.StoredOn[coord.InMailboxes](at)
}

// build makes a Mailboxes over the harness's shared stores, as a second node
// in the same fleet would have.
func (h *mailboxHarness) build(tune func(*maintenance.MailboxOptions)) *maintenance.Mailboxes {
	h.t.Helper()
	opts := maintenance.MailboxOptions{
		Records: h.records, Queue: h.queue, Leases: h.leases, Roster: h.roster.read,
		Work:         h.work.retire,
		Runs:         h.runs.retire,
		Sessions:     h.sessions.retire,
		Emails:       h.emails.erase,
		Owner:        fmt.Sprintf("retirement-%d", h.builds.Add(1)),
		LeaseTTL:     harnessLeaseTTL,
		RegisterPoll: 5 * time.Millisecond,
	}
	if tune != nil {
		tune(&opts)
	}
	m, err := maintenance.NewMailboxes(opts)
	if err != nil {
		h.t.Fatalf("NewMailboxes: %v", err)
	}
	return m
}

// seat is what a node does for a seat in the revision it applied: register
// the mailbox, create the inbox, and (as the seat's owner) subscribe the
// control topic. One letter is then sent, so the mailbox holds
// something.
func (h *mailboxHarness) seat(handle string) {
	h.t.Helper()
	if err := h.m.Register(h.t.Context(), seat(handle)); err != nil {
		h.t.Fatalf("Register(%s): %v", handle, err)
	}
	h.ensure(handle)
	h.owned(handle)
	h.send(handle, "hello "+handle)
}

// owned subscribes what only the seat's holder attaches: its sandbox control
// topic.
func (h *mailboxHarness) owned(handle string) {
	h.t.Helper()
	for _, sub := range [][2]string{
		{control(handle), controlGroup(handle)},
	} {
		if _, err := h.queue.EnsureSubscription(h.t.Context(), sub[0], sub[1]); err != nil {
			h.t.Fatalf("subscription %s/%s: %v", sub[0], sub[1], err)
		}
	}
}

func (h *mailboxHarness) ensure(handle string) {
	h.t.Helper()
	if _, err := h.queue.EnsureSubscription(h.t.Context(),
		inbox(handle), inboxGroup(handle)); err != nil {
		h.t.Fatalf("inbox for %s: %v", handle, err)
	}
}

func (h *mailboxHarness) send(handle, body string) {
	h.t.Helper()
	ev := events.New(letter{Body: body}, events.TraceContext{})
	if err := h.queue.Publish(h.t.Context(), inbox(handle), ev); err != nil {
		h.t.Fatalf("publish to %s: %v", handle, err)
	}
}

// held is how many letters the seat's inbox retains.
func (h *mailboxHarness) held(handle string) int {
	mail, err := h.queue.Backlog(h.t.Context(), inbox(handle), inboxGroup(handle), 1<<12)
	if err != nil {
		h.t.Fatalf("read %s's inbox: %v", handle, err)
	}
	return len(mail)
}

// exists reports whether a subscription is there, without creating one.
func (h *mailboxHarness) exists(topic, group string) bool {
	h.t.Helper()
	made, err := h.queue.EnsureSubscription(h.t.Context(), topic, group)
	if err != nil {
		h.t.Fatalf("probe %s/%s: %v", topic, group, err)
	}
	if made {
		// The probe created what was not there; take it away again so the
		// probe does not change the state it reports on.
		if _, err := h.queue.Queue.DeleteSubscription(h.t.Context(), topic, group, 0); err != nil {
			h.t.Fatalf("undo probe %s/%s: %v", topic, group, err)
		}
	}
	return !made
}

func (h *mailboxHarness) inboxExists(handle string) bool {
	return h.exists(inbox(handle), inboxGroup(handle))
}

func (h *mailboxHarness) controlExists(handle string) bool {
	return h.exists(control(handle), controlGroup(handle))
}

func (h *mailboxHarness) record(handle string) (coord.MailboxRecord, bool) {
	h.t.Helper()
	rec, found, err := h.records.Mailbox(h.t.Context(), seatID(handle))
	if err != nil {
		h.t.Fatalf("Mailbox(%s): %v", handle, err)
	}
	return rec, found
}

// tick runs the sweep through a real worker with the registry's clock at at,
// the sweeping node's own clock at at too.
func (h *mailboxHarness) tick(m *maintenance.Mailboxes, at time.Time) (int64, error) {
	return h.tickOn(m, at, 0)
}

// tickOn is tick on a node whose own clock runs skew from the registry's.
func (h *mailboxHarness) tickOn(m *maintenance.Mailboxes, at time.Time, skew time.Duration) (int64, error) {
	h.setRegistry(at)
	w := newWorker(h.t, maintenance.Options{Now: fixed(at.Add(skew)), Jobs: m.Jobs()})
	swept, err := w.Tick(h.t.Context())
	return swept["seat_mailboxes"], err
}

func (h *mailboxHarness) mustTick(at time.Time) int64 {
	h.t.Helper()
	n, err := h.tick(h.m, at)
	if err != nil {
		h.t.Fatalf("tick at %s: %v", at, err)
	}
	return n
}

// removed sets up the ordinary starting point: two seats with mail, and a
// revision that no longer has one of them, already observed by a sweep.
func (h *mailboxHarness) removed() {
	h.t.Helper()
	h.seat("ceo")
	h.seat("swe")
	h.roster.set("ceo")
	if n := h.mustTick(base); n != 0 {
		h.t.Fatalf("the first sweep to see the absence retired %d mailboxes", n)
	}
	rec, _ := h.record("swe")
	if !rec.AbsentSince.Equal(stamped(base)) {
		h.t.Fatalf("the absence was stamped %v, want the registry's clock at the tick that saw it (%v)",
			rec.AbsentSince, base)
	}
}

// A seat deleted by accident and restored within the grace period must come
// back to the mail it was sent while it was gone. Retiring on the first sweep
// that noticed would make an undo lose a day of work.
func TestARemovedSeatsMailboxSurvivesTheGracePeriod(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.removed()

	for _, at := range []time.Time{base.Add(time.Hour), base.Add(grace - time.Minute)} {
		if n := h.mustTick(at); n != 0 {
			t.Fatalf("a sweep at %s retired %d mailboxes inside the grace period", at.Sub(base), n)
		}
		if got := h.held("swe"); got != 1 {
			t.Fatalf("at %s the removed seat's mailbox holds %d letters, want 1", at.Sub(base), got)
		}
		if !h.controlExists("swe") {
			t.Fatalf("at %s the removed seat's control subscription is gone", at.Sub(base))
		}
		rec, found := h.record("swe")
		if !found || !rec.AbsentSince.Equal(stamped(base)) || rec.Retiring {
			t.Fatalf("at %s the record is %+v (found %v), want it still absent since %s",
				at.Sub(base), rec, found, base)
		}
	}
	if got := h.queue.deletes.Load(); got != 0 {
		t.Fatalf("%d subscriptions were deleted inside the grace period", got)
	}
	// Nor was the seat's executor ended: a seat restored within the grace
	// comes back to its parked questions and running launches.
	if calls := h.runs.recorded(); len(calls) != 0 {
		t.Fatalf("a removed seat's executor was ended inside the grace period: %+v", calls)
	}
}

// Past the grace period the removed seat's mailbox is deleted, mail and all,
// and so is its sandbox control subscription. A seat still in the company is
// untouched, and a seat added again under the removed seat's handle starts empty
// rather than working the old backlog under a new role.
func TestARemovedSeatsMailboxIsRetiredAfterTheGracePeriod(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.removed()

	if n := h.mustTick(base.Add(grace + time.Minute)); n != 1 {
		t.Fatalf("the sweep after the grace period retired %d mailboxes, want 1", n)
	}
	if h.inboxExists("swe") || h.controlExists("swe") {
		t.Fatal("the removed seat's subscriptions survived its retirement, so its mail is retained for ever")
	}
	if _, found := h.record("swe"); found {
		t.Fatal("the retired mailbox's record survived, so the registry grows with every removed seat")
	}
	if got := h.held("ceo"); got != 1 {
		t.Fatalf("the retirement of one seat touched another: ceo holds %d letters, want 1", got)
	}
	if rec, found := h.record("ceo"); !found || !rec.Present() {
		t.Fatalf("ceo's record = %+v (found %v), want it present", rec, found)
	}

	// The same handle, added again.
	h.roster.set("ceo", "swe")
	if err := h.m.Register(t.Context(), seat("swe")); err != nil {
		t.Fatalf("Register after retirement: %v", err)
	}
	h.ensure("swe")
	if got := h.held("swe"); got != 0 {
		t.Fatalf("a seat added under a removed seat's handle inherited %d letters of its predecessor", got)
	}
}

// A seat that returns inside the grace period clears its absence, whichever
// writer sees it first, and a later removal starts the clock again rather than
// retiring on the first one's schedule.
func TestASeatReturningWithinTheGraceClearsTheRecord(t *testing.T) {
	for _, tc := range []struct {
		name     string
		comeBack func(h *mailboxHarness)
	}{
		{"seen by the sweep", func(h *mailboxHarness) {
			h.roster.set("ceo", "swe")
			h.mustTick(base.Add(time.Hour))
		}},
		{"registered by a node applying the revision", func(h *mailboxHarness) {
			h.roster.set("ceo", "swe")
			if err := h.m.Register(h.t.Context(), seat("swe")); err != nil {
				h.t.Fatalf("Register: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMailboxHarness(t, nil)
			h.removed()

			tc.comeBack(h)
			rec, found := h.record("swe")
			if !found || !rec.Present() {
				t.Fatalf("after the seat returned the record is %+v (found %v), want it present", rec, found)
			}
			if n := h.mustTick(base.Add(grace + time.Hour)); n != 0 {
				t.Fatalf("a seat that returned inside the grace period had %d mailboxes retired", n)
			}
			if got := h.held("swe"); got != 1 {
				t.Fatalf("the returned seat holds %d letters, want the one it was sent", got)
			}

			// Removed again: a new absence, measured from when it is seen.
			h.roster.set("ceo")
			again := base.Add(grace + 2*time.Hour)
			h.mustTick(again)
			if n := h.mustTick(again.Add(grace - time.Minute)); n != 0 {
				t.Fatal("a second removal was retired on the first removal's clock")
			}
			if n := h.mustTick(again.Add(grace + time.Minute)); n != 1 {
				t.Fatalf("the second removal retired %d mailboxes after its own grace period, want 1", n)
			}
		})
	}
}

// listingBarrier makes every caller of Mailboxes wait until the other has
// listed too, so two sweeps are guaranteed to decide from the same snapshot.
type listingBarrier struct {
	maintenance.MailboxRecords
	arrived sync.WaitGroup
	wait    chan struct{}
}

func (b *listingBarrier) Mailboxes(ctx context.Context) ([]coord.MailboxRecord, error) {
	records, err := b.MailboxRecords.Mailboxes(ctx)
	b.arrived.Done()
	<-b.wait
	return records, err
}

// Two sweeps overlap during a duty handoff: the lease moves while the previous
// holder's tick is still running. Both read the same record, and exactly one
// may retire it; the other must see that it lost and do nothing.
func TestTwoSweepsRetireAMailboxOnce(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.removed()

	barrier := &listingBarrier{MailboxRecords: h.records, wait: make(chan struct{})}
	barrier.arrived.Add(2)
	nodes := make([]*maintenance.Mailboxes, 2)
	for i := range nodes {
		nodes[i] = h.build(func(o *maintenance.MailboxOptions) { o.Records = barrier })
	}
	go func() {
		barrier.arrived.Wait()
		close(barrier.wait)
	}()

	at := base.Add(grace + time.Minute)
	var retired atomic.Int64
	var wg sync.WaitGroup
	for _, m := range nodes {
		wg.Go(func() {
			n, err := h.tick(m, at)
			if err != nil {
				t.Errorf("tick: %v", err)
			}
			retired.Add(n)
		})
	}
	wg.Wait()

	if got := retired.Load(); got != 1 {
		t.Fatalf("two overlapping sweeps retired the mailbox %d times, want once", got)
	}
	// The inbox and the control subscription, once each.
	if got := h.queue.deletes.Load(); got != 2 {
		t.Fatalf("%d subscription deletes, want 2: the losing sweep acted anyway", got)
	}
	if h.inboxExists("swe") {
		t.Fatal("neither sweep retired the mailbox")
	}
}

// UNKNOWN IS NEVER ABSENT. A roster that cannot be read, or a registry or a
// lease that cannot, must stamp nothing and retire nothing: a store blip or a
// node behind on the revision must not be able to delete a live seat's mail.
func TestNothingIsRetiredWhileTheActiveRevisionCannotBeRead(t *testing.T) {
	unreadable := errors.New("the activation pointer could not be read")

	t.Run("an unreadable roster retires nothing and says why", func(t *testing.T) {
		h := newMailboxHarness(t, nil)
		h.removed()
		h.roster.fail(unreadable)

		_, err := h.tick(h.m, base.Add(grace+time.Hour))
		if !errors.Is(err, unreadable) {
			t.Fatalf("tick = %v, want the roster's own error so the log says why nothing was retired", err)
		}
		if got := h.held("swe"); got != 1 || h.queue.deletes.Load() != 0 {
			t.Fatalf("a sweep with no roster deleted mail: %d letters left, %d deletes",
				got, h.queue.deletes.Load())
		}
		if rec, _ := h.record("swe"); rec.Retiring || !rec.AbsentSince.Equal(stamped(base)) {
			t.Fatalf("a sweep with no roster changed the record: %+v", rec)
		}
	})

	t.Run("an unreadable roster stamps no seat absent", func(t *testing.T) {
		h := newMailboxHarness(t, nil)
		h.seat("swe")
		h.roster.fail(unreadable)
		if _, err := h.tick(h.m, base); !errors.Is(err, unreadable) {
			t.Fatalf("tick = %v, want the roster's error", err)
		}
		if rec, _ := h.record("swe"); !rec.Present() {
			t.Fatalf("a seat was stamped absent against a roster nobody could read: %+v", rec)
		}
	})

	t.Run("a fleet with no revision is judged not at all, quietly", func(t *testing.T) {
		h := newMailboxHarness(t, nil)
		h.seat("swe")
		h.roster.fail(maintenance.ErrNoActiveRevision)
		if n, err := h.tick(h.m, base.Add(grace+time.Hour)); err != nil || n != 0 {
			t.Fatalf("tick = (%d, %v), want nothing done and nothing to report", n, err)
		}
		if rec, _ := h.record("swe"); !rec.Present() {
			t.Fatalf("a company with no revision had a seat stamped absent: %+v", rec)
		}
	})

	t.Run("a node still applying the fleet's revision is judged not at all, quietly", func(t *testing.T) {
		h := newMailboxHarness(t, nil)
		h.seat("swe")
		h.roster.fail(fmt.Errorf("epoch 4 of the fleet, 3 served: %w", maintenance.ErrRevisionPropagating))
		if n, err := h.tick(h.m, base.Add(grace+time.Hour)); err != nil || n != 0 {
			t.Fatalf("tick = (%d, %v), want nothing done and no failure: every activation "+
				"puts every node here for the seconds its apply takes", n, err)
		}
		if rec, _ := h.record("swe"); !rec.Present() {
			t.Fatalf("a node still applying the fleet's revision had a seat stamped absent: %+v", rec)
		}
	})

	t.Run("an unreadable seat lease retires nothing", func(t *testing.T) {
		faulty := coordtest.NewFaulty(&coordmem.Backend{})
		h := newMailboxHarness(t, func(o *maintenance.MailboxOptions) { o.Leases = faulty })
		h.removed()
		faulty.Break(nil)

		if _, err := h.tick(h.m, base.Add(grace+time.Hour)); !errors.Is(err, coord.ErrUnavailable) {
			t.Fatalf("tick = %v, want the lease store's error", err)
		}
		if got := h.held("swe"); got != 1 {
			t.Fatalf("a retirement went ahead without knowing who holds the seat: %d letters left", got)
		}
		if rec, _ := h.record("swe"); rec.Retiring {
			t.Fatalf("the record was marked for a retirement that could not be judged: %+v", rec)
		}
	})
}

// A node still holding a removed seat's lease is still consuming its mailbox,
// on a revision that has the seat. Deleting the subscription would pull it out
// from under that node's turns, so the retirement waits for the lease to go.
func TestAMailboxAHolderStillConsumesIsKept(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.removed()
	lease, _, err := h.leases.TryAcquire(t.Context(), coord.SeatResource(seatID("swe")),
		coord.AcquireOptions{Owner: "lagging-node", TTL: time.Hour})
	if err != nil || lease == nil {
		t.Fatalf("TryAcquire = (%v, %v)", lease, err)
	}

	if n := h.mustTick(base.Add(grace + time.Hour)); n != 0 {
		t.Fatalf("a mailbox a node still holds the seat for was retired (%d)", n)
	}
	if h.held("swe") != 1 {
		t.Fatal("the held seat's mail was deleted")
	}

	if _, err := h.leases.Release(t.Context(), lease.Resource, lease.Owner, lease.Epoch); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if n := h.mustTick(base.Add(grace + 2*time.Hour)); n != 1 {
		t.Fatalf("once the lease was released the sweep retired %d mailboxes, want 1", n)
	}
}

// A node that installs a revision adding a seat back claims the seat off that
// company without reading the mailbox record, and attaching its consumer creates
// the subscriptions a retirement may be deleting. The retirement holds the
// seat's lease for exactly that span, so the claim loses until the deletes are
// done and then succeeds at once.
func TestNoNodeCanClaimASeatWhileItsMailboxIsRetired(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.removed()

	release := make(chan struct{})
	entered := h.queue.holdNextDelete(release)
	retired := make(chan int64, 1)
	go func() {
		n, err := h.tick(h.m, base.Add(grace+time.Minute))
		if err != nil {
			t.Errorf("tick: %v", err)
		}
		retired <- n
	}()
	<-entered

	claim := func() *coord.Lease {
		t.Helper()
		lease, _, err := h.leases.TryAcquire(t.Context(), coord.SeatResource(seatID("swe")),
			coord.AcquireOptions{Owner: "returning-node", TTL: time.Minute})
		if err != nil {
			t.Fatalf("TryAcquire: %v", err)
		}
		return lease
	}
	if lease := claim(); lease != nil {
		t.Fatalf("a node claimed seat swe (epoch %d) while its mailbox was being deleted, so its "+
			"consumer attaches to a subscription the retirement is about to remove", lease.Epoch)
	}

	close(release)
	if n := <-retired; n != 1 {
		t.Fatalf("the retirement retired %d mailboxes, want 1", n)
	}
	if lease := claim(); lease == nil {
		t.Fatal("the retirement kept the seat's lease after it finished, so a seat added back " +
			"cannot be claimed until the lease lapses")
	}
}

// The lease is what keeps a claiming node off the seat, so a retirement that is
// still issuing deletes after it could have lapsed is not excluded from
// anything. Its work is held to half the lease TTL, however generous the budget.
func TestARetirementEndsWhileItsSeatLeaseIsStillLive(t *testing.T) {
	const leaseTTL = time.Second
	h := newMailboxHarness(t, func(o *maintenance.MailboxOptions) {
		o.LeaseTTL = leaseTTL
		o.RetireBudget = time.Hour
	})
	h.removed()

	// A delete that answers only well after the lease could have lapsed, so a
	// retirement bounded by anything longer finishes late and fails the
	// assertions below rather than hanging the suite.
	slow := make(chan struct{})
	h.queue.holdNextDelete(slow)
	defer time.AfterFunc(3*leaseTTL, func() { close(slow) }).Stop()
	started := time.Now()
	_, err := h.tick(h.m, base.Add(grace+time.Minute))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("tick = %v, want the retirement to stop on its own deadline", err)
	}
	if took := time.Since(started); took >= leaseTTL {
		t.Fatalf("the retirement acted for %v, past the %v lease that excluded a claiming node", took, leaseTTL)
	}
	if rec, _ := h.record("swe"); rec.Retiring {
		t.Fatalf("a retirement that ran out of time left its mark: %+v", rec)
	}
}

// movingSeatLeases moves the registry's clock on while one seat's lease is
// claimed, standing in for a broker that answers slowly while a sweep works
// through its records.
type movingSeatLeases struct {
	coord.Backend
	resource string
	move     func()
}

func (l *movingSeatLeases) TryAcquire(ctx context.Context, resource string, opts coord.AcquireOptions) (*coord.Lease, coord.Refusal, error) {
	if resource == l.resource {
		l.move()
	}
	return l.Backend.TryAcquire(ctx, resource, opts)
}

// markLog records every retirement mark written, by handle: the stamp the
// sweep wrote with it, which the registry alone sets.
type markLog struct {
	maintenance.MailboxRecords
	mu    sync.Mutex
	marks map[string]coord.Stored[coord.InMailboxes]
}

func (l *markLog) UpdateMailbox(ctx context.Context, rec coord.MailboxRecord) (coord.MailboxRecord, bool, error) {
	if rec.Retiring {
		l.mu.Lock()
		l.marks[rec.Handle] = rec.RetiringSince
		l.mu.Unlock()
	}
	return l.MailboxRecords.UpdateMailbox(ctx, rec)
}

// A sweep is not an instant: it retires one seat after another, and a slow
// broker stretches that to minutes. A mark stamped with the instant the tick
// began looks older to a peer than it is, and a peer that judges it stale
// resumes or clears a retirement still deleting. So the sweep writes each mark
// with no stamp of its own, and the registry stamps it as it takes it
// (ADR-0210), and the work it re-homes is named by that stamp.
//
// Mutation: carry the record's earlier RetiringSince into the mark, or stamp
// it with the tick's instant, and this is red.
func TestARetirementMarkIsStampedByTheRegistryAsItIsWritten(t *testing.T) {
	const moved = time.Minute
	h := newMailboxHarness(t, nil)
	marks := &markLog{MailboxRecords: h.records, marks: map[string]coord.Stored[coord.InMailboxes]{}}
	at := base.Add(grace + time.Minute)
	m := h.build(func(o *maintenance.MailboxOptions) {
		o.Records = marks
		// The first record in handle order is slow to claim, so the second
		// is marked a minute of the registry's clock after the tick began.
		o.Leases = &movingSeatLeases{Backend: h.leases, resource: coord.SeatResource(seatID("aaa")),
			move: func() { h.setRegistry(at.Add(moved)) }}
	})
	h.seat("aaa")
	h.removed()

	n, err := h.tick(m, at)
	if err != nil || n != 2 {
		t.Fatalf("tick = (%d, %v), want both removed seats retired", n, err)
	}
	for handle, written := range marks.marks {
		if !written.IsZero() {
			t.Errorf("seat %s's mark was written stamped %v; only the registry stamps it", handle, written)
		}
	}
	var swe workRetirement
	for _, call := range h.work.recorded() {
		if call.seat == seatID("swe") {
			swe = call
		}
	}
	if !swe.retiring.Equal(at.Add(moved)) {
		t.Fatalf("seat swe's retirement is named %v, want the registry's stamp of its mark (%v)",
			swe.retiring, at.Add(moved))
	}
}

// A node applying a revision that adds a seat back while a sweep is deleting
// that seat's previous mailbox must not create its inbox until the delete is
// done, or the delete lands on the new inbox and the seat is deaf.
func TestARegistrationWaitsForARetirementInFlight(t *testing.T) {
	h := newMailboxHarness(t, func(o *maintenance.MailboxOptions) { o.RetireBudget = 10 * time.Second })
	h.removed()

	release := make(chan struct{})
	entered := h.queue.holdNextDelete(release)
	retired := make(chan int64, 1)
	go func() {
		n, err := h.tick(h.m, base.Add(grace+time.Minute))
		if err != nil {
			t.Errorf("tick: %v", err)
		}
		retired <- n
	}()
	<-entered
	if rec, _ := h.record("swe"); !rec.Retiring {
		t.Fatalf("the retirement is deleting without having marked the record: %+v", rec)
	}

	registered := make(chan error, 1)
	go func() { registered <- h.m.Register(context.WithoutCancel(t.Context()), seat("swe")) }()
	select {
	case err := <-registered:
		t.Fatalf("Register returned (%v) while the previous mailbox was still being deleted", err)
	case <-time.After(100 * time.Millisecond):
	}

	close(release)
	if n := <-retired; n != 1 {
		t.Fatalf("the retirement retired %d mailboxes, want 1", n)
	}
	if err := <-registered; err != nil {
		t.Fatalf("Register after the retirement finished: %v", err)
	}
	if rec, found := h.record("swe"); !found || !rec.Present() {
		t.Fatalf("the returning seat's record is %+v (found %v), want it registered afresh", rec, found)
	}
	h.ensure("swe")
	h.send("swe", "welcome back")
	if got := h.held("swe"); got != 1 {
		t.Fatalf("the returning seat's new inbox holds %d letters, want only the new one", got)
	}
}

// A sweep that marked a retirement and then died leaves the mark behind. A seat
// that returns must not wait on it for ever: past twice the budget, the
// retiring sweep can no longer act, so the node takes the record over.
func TestARegistrationTakesOverAnAbandonedRetirement(t *testing.T) {
	budget := 20 * time.Millisecond
	h := newMailboxHarness(t, func(o *maintenance.MailboxOptions) { o.RetireBudget = budget })
	h.removed()
	h.markRetiring("swe", base.Add(grace))

	started := time.Now()
	if err := h.m.Register(t.Context(), seat("swe")); err != nil {
		t.Fatalf("Register over an abandoned retirement: %v", err)
	}
	if waited := time.Since(started); waited < 2*budget {
		t.Fatalf("Register took an in-flight retirement over after %v, before twice its budget (%v)",
			waited, 2*budget)
	}
	if rec, _ := h.record("swe"); !rec.Present() {
		t.Fatalf("the abandoned retirement was not taken over: %+v", rec)
	}
}

func (h *mailboxHarness) markRetiring(handle string, at time.Time) {
	h.t.Helper()
	rec, found := h.record(handle)
	if !found {
		h.t.Fatalf("no record for %s to mark", handle)
	}
	h.setRegistry(at)
	rec.Retiring, rec.RetiringSince = true, coord.Stored[coord.InMailboxes]{}
	if _, ok, err := h.records.UpdateMailbox(h.t.Context(), rec); err != nil || !ok {
		h.t.Fatalf("mark %s retiring = (%v, %v)", handle, ok, err)
	}
}

// A NODE AN HOUR AHEAD OF THE REGISTRY JUDGES NO MARK EARLY (ADR-0210): it
// neither retires a mailbox inside its grace nor resumes a peer's retirement
// whose mark is still fresh, since both are counted on the registry's clock.
//
// Mutation: judge a mark against the tick's own instant or its cutoff, and
// this is red.
func TestANodeAnHourAheadJudgesEveryMarkOnTheRegistrysClock(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.removed()
	if n, err := h.tickOn(h.m, base.Add(grace-time.Minute), time.Hour); err != nil || n != 0 {
		t.Fatalf("a node an hour ahead retired %d mailboxes (%v) a minute inside the grace", n, err)
	}
	marked := base.Add(grace)
	h.markRetiring("swe", marked)
	if n, err := h.tickOn(h.m, marked.Add(time.Minute), time.Hour); err != nil || n != 0 || h.held("swe") != 1 {
		t.Fatalf("a node an hour ahead resumed a peer's fresh retirement (%d retired, %v)", n, err)
	}
	if rec, _ := h.record("swe"); !rec.Retiring || !rec.RetiringSince.Equal(stamped(marked)) {
		t.Fatalf("a node an hour ahead changed a peer's fresh mark: %+v", rec)
	}
}

// A MARK ONE NODE STAMPED IS JUDGED BY ANOTHER ON THE REGISTRY'S CLOCK ALONE
// (ADR-0210): a node an hour behind sees the absence, one an hour ahead sweeps
// a minute inside the grace, their clocks twice the assumed skew apart, and
// nothing is retired; at the grace, on either node, it is.
//
// Mutation: stamp the mark or judge it on the sweeping node's own clock, and
// this is red.
func TestAMarkStampedOnOneNodeIsJudgedOnAnotherByTheRegistrysClock(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.seat("ceo")
	h.seat("swe")
	h.roster.set("ceo")
	if n, err := h.tickOn(h.m, base, -time.Hour); err != nil || n != 0 {
		t.Fatalf("the sweep an hour behind that saw the absence retired %d mailboxes (%v)", n, err)
	}
	if n, err := h.tickOn(h.m, base.Add(grace-time.Minute), time.Hour); err != nil || n != 0 || !h.inboxExists("swe") {
		t.Fatalf("a node an hour ahead retired %d mailboxes (%v) a minute inside a grace one an hour behind began",
			n, err)
	}
	if n, err := h.tickOn(h.m, base.Add(grace+time.Minute), -time.Hour); err != nil || n != 1 {
		t.Fatalf("a node an hour behind, past the grace, retired %d mailboxes (%v), want 1", n, err)
	}
}

// A sweep that died mid-retirement is resumed by a later one, but only once
// the mark is stale: a fresh mark is a peer's retirement still running, and
// resuming it would race that peer's deletes.
func TestASweepResumesAnAbandonedRetirementOnceItIsStale(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.removed()
	marked := base.Add(grace)
	h.markRetiring("swe", marked)

	if n := h.mustTick(marked.Add(time.Minute)); n != 0 || h.held("swe") != 1 {
		t.Fatalf("a fresh retirement mark was resumed by another sweep (%d retired)", n)
	}
	if n := h.mustTick(marked.Add(maintenance.Interval + time.Minute)); n != 1 {
		t.Fatalf("a stale retirement mark was not resumed (%d retired)", n)
	}
	if h.inboxExists("swe") {
		t.Fatal("the resumed retirement left the inbox behind")
	}
}

// A seat can come back while a peer's retirement of its previous mailbox is
// still deleting, started from a roster older than this sweep's. The peer
// re-reads the roster when it finishes and restores what the seat needs; a
// sweep that cleared the mark meanwhile would hand the record to a registering
// node while the peer's deletes can still land on the inbox that node creates.
func TestASweepLeavesAPeersFreshRetirementOfAReturningSeatAlone(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.removed()
	marked := base.Add(grace)
	h.markRetiring("swe", marked)
	h.roster.set("ceo", "swe")

	h.mustTick(marked.Add(time.Minute))
	if rec, _ := h.record("swe"); !rec.Retiring || !rec.RetiringSince.Equal(stamped(marked)) {
		t.Fatalf("a sweep interfered with a peer's retirement in flight: the record is %+v", rec)
	}
}

// An abandoned retirement of a seat that has since come back may have deleted
// its inbox before it died. The sweep that clears the record restores it.
func TestAnAbandonedRetirementOfAReturningSeatRestoresItsInbox(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.removed()
	marked := base.Add(grace)
	h.markRetiring("swe", marked)
	if _, err := h.queue.Queue.DeleteSubscription(t.Context(),
		inbox("swe"), inboxGroup("swe"), 0); err != nil {
		t.Fatalf("simulate the partial retirement: %v", err)
	}

	h.roster.set("ceo", "swe")
	h.mustTick(marked.Add(maintenance.Interval + time.Minute))
	if rec, _ := h.record("swe"); !rec.Present() {
		t.Fatalf("the returning seat's record is %+v, want it present", rec)
	}
	if !h.inboxExists("swe") {
		t.Fatal("the returning seat's inbox was left deleted, so nobody takes its mail")
	}
}

// A retirement whose record changed between its mark and its delete lost to a
// registration that took it over, which may have created the inbox before the
// retirement's delete landed. The inbox is restored rather than left deleted.
func TestARetirementThatLosesItsRecordRestoresTheInbox(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.removed()

	release := make(chan struct{})
	entered := h.queue.holdNextDelete(release)
	done := make(chan int64, 1)
	go func() {
		n, err := h.tick(h.m, base.Add(grace+time.Minute))
		if err != nil {
			t.Errorf("tick: %v", err)
		}
		done <- n
	}()
	<-entered
	// The takeover a registering node performs once a retirement outlives
	// its budget, and the inbox it then creates.
	rec, _ := h.record("swe")
	rec.Absent, rec.AbsentSince = false, coord.Stored[coord.InMailboxes]{}
	rec.Retiring, rec.RetiringSince = false, coord.Stored[coord.InMailboxes]{}
	if _, ok, err := h.records.UpdateMailbox(t.Context(), rec); err != nil || !ok {
		t.Fatalf("take over = (%v, %v)", ok, err)
	}
	h.ensure("swe")
	close(release)

	if n := <-done; n != 0 {
		t.Fatalf("a retirement that lost its record reported %d retired", n)
	}
	if !h.inboxExists("swe") {
		t.Fatal("the returning seat's inbox was deleted by the retirement it overtook")
	}
	if rec, _ := h.record("swe"); !rec.Present() {
		t.Fatalf("the returning seat's record is %+v, want it present", rec)
	}
}

// A retirement whose record was re-marked by a peer finishing the same work must
// restore nothing. The seat is still absent; an inbox created for it now outlives
// the peer's delete of the record, and a subscription the registry no longer
// names is exactly the leak the retirement exists to end.
func TestARetirementThatLosesItsRecordToAPeerRetirementRestoresNothing(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.removed()

	release := make(chan struct{})
	entered := h.queue.holdNextDelete(release)
	done := make(chan int64, 1)
	go func() {
		n, err := h.tick(h.m, base.Add(grace+time.Minute))
		if err != nil {
			t.Errorf("tick: %v", err)
		}
		done <- n
	}()
	<-entered
	// A peer's own mark over this retirement's.
	rec, _ := h.record("swe")
	rec.RetiringSince = coord.Stored[coord.InMailboxes]{}
	if _, ok, err := h.records.UpdateMailbox(t.Context(), rec); err != nil || !ok {
		t.Fatalf("peer mark = (%v, %v)", ok, err)
	}
	close(release)

	if n := <-done; n != 0 {
		t.Fatalf("a retirement that lost its record reported %d retired", n)
	}
	if h.inboxExists("swe") {
		t.Fatal("a retirement restored the inbox of a seat a peer is still retiring, which leaves a " +
			"subscription nothing will remember once the peer deletes the record")
	}
}

// A seat added back while the sweep is between its first roster read and the
// end of the retirement gets its inbox and its record restored, rather than
// waiting for its node's next apply.
func TestASeatAddedBackDuringItsRetirementIsRestored(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.removed()

	release := make(chan struct{})
	entered := h.queue.holdNextDelete(release)
	done := make(chan int64, 1)
	go func() {
		n, err := h.tick(h.m, base.Add(grace+time.Minute))
		if err != nil {
			t.Errorf("tick: %v", err)
		}
		done <- n
	}()
	<-entered
	h.roster.set("ceo", "swe")
	close(release)

	if n := <-done; n != 1 {
		t.Fatalf("retired %d, want the old mailbox retired once", n)
	}
	if !h.inboxExists("swe") {
		t.Fatal("a seat added back during its retirement was left without an inbox")
	}
	if got := h.held("swe"); got != 0 {
		t.Fatalf("the restored inbox holds %d letters of the retired one", got)
	}
	if rec, found := h.record("swe"); !found || !rec.Present() {
		t.Fatalf("the restored seat's record is %+v (found %v), want it present", rec, found)
	}
}

// NO LETTER SENT TO A SEAT SINCE ITS RETURN IS DELETED. A wake is sent to it as soon
// as a node has applied the revision that has it, and waits for no mark. So the
// retirement asks for the active revision again once all else is done: a seat that is
// back keeps all its mail, and a letter sent right behind that read is past the end
// the delete goes up to. With the seat's mailbox there, or only its letters. Its
// record starts a new grace if it goes again.
//
// Mutation: delete without the second read, ask where the mail ends after it, or undo
// the mark of a seat that is back and leave the absence.
func TestASeatHiredAgainDuringItsRetirementGetsWhatItIsSentSince(t *testing.T) {
	for _, before := range []struct {
		name  string
		leave func(h *mailboxHarness)
	}{
		{"it still has its mailbox", (*mailboxHarness).removed},
		{"only its letter was left", func(h *mailboxHarness) {
			h.seat("ceo")
			h.roster.set("ceo")
			h.send("swe", "sent while it was gone")
			h.mustTick(base)
		}},
	} {
		for _, back := range []struct {
			name    string
			returns func(h *mailboxHarness, comeBack func())
			retired int64
			held    int
		}{
			{"back before the revision is read again", func(_ *mailboxHarness, comeBack func()) { comeBack() }, 0, 2},
			{"back right behind that read", func(h *mailboxHarness, comeBack func()) { h.roster.then(comeBack) }, 1, 1},
		} {
			t.Run(before.name+", "+back.name, func(t *testing.T) {
				h := newMailboxHarness(t, nil)
				before.leave(h)
				h.work.observe = func(uuid.UUID) runRetirement {
					back.returns(h, func() {
						if rec, _ := h.record("swe"); !rec.Retiring {
							t.Errorf("premise: the seat comes back outside its retirement: %+v", rec)
						}
						h.roster.set("ceo", "swe")
						h.send("swe", "welcome back")
					})
					return runRetirement{}
				}

				if n := h.mustTick(base.Add(grace + time.Minute)); n != back.retired {
					t.Errorf("the sweep retired %d mailboxes, want %d", n, back.retired)
				}
				if len(h.work.recorded()) != 1 {
					t.Fatalf("premise: the retirement ran %d times, want once", len(h.work.recorded()))
				}
				if !h.inboxExists("swe") {
					t.Fatal("the seat that is back has no inbox")
				}
				mail, err := h.queue.Backlog(t.Context(), inbox("swe"), inboxGroup("swe"), 8)
				if err != nil {
					t.Fatalf("Backlog: %v", err)
				}
				if len(mail) != back.held {
					t.Errorf("the inbox holds %d letters, want %d", len(mail), back.held)
				}
				if len(mail) > 0 {
					newest, _ := events.DataAs[letter](mail[len(mail)-1])
					if newest.Body != "welcome back" {
						t.Errorf("the newest letter is %q, want the one sent on the seat's return", newest.Body)
					}
				}
				if rec, found := h.record("swe"); !found || !rec.Present() {
					t.Errorf("the seat's record is %+v (found %v), want it present, so that a later removal starts a new grace", rec, found)
				}
			})
		}
	}
}

// UNKNOWN IS NEVER ABSENT, AT THE DELETE EITHER: where the active revision can no
// longer be read, the seat may be back. Its mail is kept, the mark is undone, and the
// next tick that can read it retires the mailbox. A node that is only applying a newer
// revision fails no tick.
//
// Mutation: take the failed read for a seat that is still gone.
func TestARetirementThatCannotReadTheRevisionAgainKeepsTheMail(t *testing.T) {
	away := errors.New("the activation pointer could not be read")
	for _, unread := range []struct {
		name        string
		answer, err error
	}{
		{"the store is away", away, away},
		{"this node is applying a newer one", maintenance.ErrRevisionPropagating, nil},
	} {
		t.Run(unread.name, func(t *testing.T) {
			h := newMailboxHarness(t, nil)
			h.removed()
			h.work.observe = func(uuid.UUID) runRetirement {
				h.roster.fail(unread.answer)
				return runRetirement{}
			}

			n, err := h.tick(h.m, base.Add(grace+time.Minute))
			if n != 0 || !errors.Is(err, unread.err) {
				t.Errorf("tick = %d, %v, want nothing retired and %v", n, err, unread.err)
			}
			if !h.inboxExists("swe") || !h.controlExists("swe") || h.held("swe") != 1 {
				t.Fatal("the mailbox was deleted although nobody could say that its seat is still gone")
			}
			if rec, found := h.record("swe"); !found || rec.Retiring || !rec.AbsentSince.Equal(stamped(base)) {
				t.Errorf("the record is %+v (found %v), want the absence it had and no mark", rec, found)
			}

			h.work.observe = nil
			h.roster.set("ceo")
			if n := h.mustTick(base.Add(grace + time.Hour)); n != 1 || h.inboxExists("swe") {
				t.Errorf("the tick that could read the revision retired %d mailboxes, want 1", n)
			}
		})
	}
}

// A retirement that cannot delete the subscriptions is undone to an ordinary
// absence, so the next tick retries it and a returning seat does not wait out a
// mark nothing is acting on.
func TestAFailedRetirementIsRetriedOnTheNextTick(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.removed()
	broker := errors.New("the broker refused the delete")
	h.queue.failDeletes(broker)

	if _, err := h.tick(h.m, base.Add(grace+time.Minute)); !errors.Is(err, broker) {
		t.Fatalf("tick = %v, want the broker's refusal", err)
	}
	if rec, _ := h.record("swe"); rec.Retiring || !rec.AbsentSince.Equal(stamped(base)) {
		t.Fatalf("a failed retirement left the record %+v, want it absent since %s and unmarked", rec, base)
	}

	h.queue.failDeletes(nil)
	if n := h.mustTick(base.Add(grace + time.Hour)); n != 1 {
		t.Fatalf("the retry retired %d mailboxes, want 1", n)
	}
}

// THE RUNS END FIRST, UNDER THE LEASE. A detached run's completion travels on
// the seat's control topic and a parked question's answer on its inbox, so a
// retirement that deleted those and left the runs behind would strand them in
// the fleet's run records with nothing able to reach them. They are ended while
// both subscriptions still exist and while no other node can claim the seat and
// recover them, and exactly once, for the retired seat alone.
func TestARetirementEndsTheSeatsExecutorsBeforeItsSubscriptions(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.runs.observe = h.observeRetirement
	h.removed()

	if n := h.mustTick(base.Add(grace + time.Minute)); n != 1 {
		t.Fatalf("the sweep after the grace period retired %d mailboxes, want 1", n)
	}
	calls := h.runs.recorded()
	if len(calls) != 1 || calls[0].seat != seatID("swe") || calls[0].handle != "swe" {
		t.Fatalf("runs were ended for %+v, want once for the retired seat swe (%s)", calls, seatID("swe"))
	}
	call := calls[0]
	if !call.inboxThere || !call.controlThere {
		t.Fatalf("the runs were ended after the subscriptions they are reached through were deleted "+
			"(inbox %v, control %v)", call.inboxThere, call.controlThere)
	}
	if call.claimable {
		t.Fatal("another node could claim the seat while its runs were being ended, and recover them " +
			"out from under the retirement")
	}
	if call.owner == "" || call.epoch <= 0 {
		t.Fatalf("the runs were ended under owner %q epoch %d, want the retirement's own lease",
			call.owner, call.epoch)
	}
}

// A RETIREMENT RE-HOMES THE SEAT'S WORK BEFORE IT DELETES THE SEAT'S MAILBOX
// (ADR-0162): once, for the retired seat alone, by its id and under the instant
// the retirement was marked at; while the seat's subscriptions still exist and
// no other node can claim it; and before its runs are ended, so a run on an
// item is still a fact the rule reads. Never inside the grace period, where a
// removal can still be undone.
//
// Mutations: re-home after the subscriptions are deleted (inbox gone), outside
// the lease (claimable), after the runs (runs ended), or on the first sweep
// that saw the absence, and this fails on that fact.
func TestARetirementReHomesTheSeatsWorkBeforeItDeletesItsMailbox(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.work.observe = h.observeRetirement
	h.removed()
	if n := h.mustTick(base.Add(grace - time.Minute)); n != 0 || len(h.work.recorded()) != 0 {
		t.Fatalf("a sweep inside the grace period retired %d mailboxes and re-homed the work of %+v, "+
			"want neither", n, h.work.recorded())
	}

	if n := h.mustTick(base.Add(grace + time.Minute)); n != 1 {
		t.Fatalf("the sweep after the grace period retired %d mailboxes, want 1", n)
	}
	calls := h.work.recorded()
	if len(calls) != 1 || calls[0].seat != seatID("swe") || calls[0].handle != "swe" {
		t.Fatalf("work was re-homed for %+v, want once for the retired seat swe (%s)", calls, seatID("swe"))
	}
	call := calls[0]
	if !call.seen.inboxThere || !call.seen.controlThere {
		t.Errorf("the work was re-homed after the mailbox was deleted (inbox %v, control %v)",
			call.seen.inboxThere, call.seen.controlThere)
	}
	if call.seen.claimable {
		t.Error("another node could claim the seat while its work was being re-homed")
	}
	if call.runsEnded != 0 {
		t.Errorf("the work was re-homed after %d run retirements, want before the seat's runs are ended "+
			"while they are still facts", call.runsEnded)
	}
	// THE MARK'S OWN INSTANT, which the session removal is handed too: the
	// one instant this attempt's operations are derived from.
	if sessions := h.sessions.recorded(); len(sessions) != 1 ||
		!call.retiring.Equal(sessions[0].retiring) || call.retiring.Equal(base) {
		t.Errorf("the work was re-homed under %s, want the instant the retirement was marked at, "+
			"the one its sessions were removed under (%+v), never the absence's %s",
			call.retiring, sessions, base)
	}
	if h.inboxExists("swe") {
		t.Error("the retired seat's inbox is still there after its work was re-homed")
	}
}

// A SEAT WHOSE WORK COULD NOT BE RE-HOMED KEEPS ITS MAILBOX: the retirement is
// undone before its runs are ended or anything is deleted, and the next tick
// retries it, because a seat whose mailbox is gone is one no later sweep
// retires, and its work would stay with nobody for good.
//
// Mutation: ignore the re-homer's error, and the mailbox is deleted with the
// seat's work left where it was.
func TestARetirementThatCannotReHomeTheSeatsWorkIsRetried(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.removed()
	stale := errors.New("an item changed since it was read")
	h.work.fail(stale)

	if _, err := h.tick(h.m, base.Add(grace+time.Minute)); !errors.Is(err, stale) {
		t.Fatalf("tick = %v, want the re-homing's failure", err)
	}
	if got := h.queue.deletes.Load(); got != 0 {
		t.Fatalf("%d subscriptions were deleted although the seat's work was not re-homed", got)
	}
	if runs := h.runs.recorded(); len(runs) != 0 {
		t.Fatalf("the seat's runs were ended (%+v) although its work, which reads them, was not re-homed",
			runs)
	}
	if rec, _ := h.record("swe"); rec.Retiring || !rec.AbsentSince.Equal(stamped(base)) {
		t.Fatalf("the record is %+v, want it absent since %s and unmarked", rec, base)
	}

	h.work.fail(nil)
	if n := h.mustTick(base.Add(grace + time.Hour)); n != 1 {
		t.Fatalf("the retry retired %d mailboxes, want 1", n)
	}
	// A RETRY IS MARKED ANEW, and re-homes under its own mark.
	calls, sessions := h.work.recorded(), h.sessions.recorded()
	if len(calls) != 2 || len(sessions) != 1 || calls[1].retiring.Equal(calls[0].retiring) ||
		!calls[1].retiring.Equal(sessions[0].retiring) {
		t.Errorf("the work was re-homed under %+v and the sessions removed under %+v, want the "+
			"retry under its own mark", calls, sessions)
	}
}

// A seat whose runs cannot all be ended keeps its mailbox: the retirement is
// undone to an ordinary absence and retried on the next tick, exactly as one
// whose deletes fail.
func TestARetirementThatCannotEndTheSeatsRunsIsRetried(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.removed()
	stuck := errors.New("a box could not be reached")
	h.runs.fail(stuck)

	if _, err := h.tick(h.m, base.Add(grace+time.Minute)); !errors.Is(err, stuck) {
		t.Fatalf("tick = %v, want the runs' failure", err)
	}
	if got := h.queue.deletes.Load(); got != 0 {
		t.Fatalf("%d subscriptions were deleted although the seat's runs were not ended", got)
	}
	if !h.inboxExists("swe") || !h.controlExists("swe") {
		t.Fatal("the seat's subscriptions are gone although its runs were not ended")
	}
	if rec, _ := h.record("swe"); rec.Retiring || !rec.AbsentSince.Equal(stamped(base)) {
		t.Fatalf("the record is %+v, want it absent since %s and unmarked", rec, base)
	}

	h.runs.fail(nil)
	if n := h.mustTick(base.Add(grace + time.Hour)); n != 1 {
		t.Fatalf("the retry retired %d mailboxes, want 1", n)
	}
}

// A RETIREMENT WAITING ON A CALL STILL RUNNING KEEPS THE MAILBOX WITHOUT FAILING
// THE TICK. A run whose tool call is still running is no run that cannot be
// ended: the retirer ends it once the call is recorded or its bound passes. The
// retirement is undone and every subscription kept, as for a failure, but the
// tick answers no error and no warning; the wait is said at info, naming each
// call and the latest instant waited for. Once nothing waits, the mailbox goes.
// NOT PARALLEL: it reads the process-wide log sink, at info.
//
// Mutations: read a wait as a failure (wait-read-as-failure), and the tick
// fails; read it as the runs ended (wait-read-as-ended), and the subscriptions
// go while a run of the seat still lives.
func TestARetirementWaitingOnACallKeepsTheMailboxWithoutFailingTheTick(t *testing.T) {
	atInfo(t)
	h := newMailboxHarness(t, nil)
	h.removed()
	const call = "delegate at place 1, digest 01234567, in turn t1"
	until := base.Add(grace + 90*time.Minute)
	h.runs.wait(maintenance.SeatRunsWaiting{Calls: []string{call}, Until: until})

	_, mark := logs.since(0)
	if n, err := h.tick(h.m, base.Add(grace+time.Minute)); err != nil || n != 0 {
		t.Fatalf("a tick whose retirement waits on a call = %d retired, %v; want none retired, and no failure",
			n, err)
	}
	if got := h.queue.deletes.Load(); got != 0 {
		t.Fatalf("%d subscriptions were deleted although a run of the seat still waits on its call", got)
	}
	if !h.inboxExists("swe") || !h.controlExists("swe") {
		t.Fatal("the seat's subscriptions are gone although a run of the seat still waits on its call")
	}
	if rec, _ := h.record("swe"); rec.Retiring || !rec.AbsentSince.Equal(stamped(base)) {
		t.Fatalf("the record is %+v, want it absent since %s and unmarked", rec, base)
	}
	written, mark := logs.since(mark)
	line := logLine(written, "seat_mailbox_retirement_waiting")
	if !strings.Contains(line, "level=INFO") || !strings.Contains(line, call) ||
		!strings.Contains(line, until.Format("2006-01-02T15:04:05")) {
		t.Errorf("the tick said %q of the wait, want it at info naming %q and %s", line, call, until)
	}
	if strings.Contains(written, "level=WARN") {
		t.Errorf("a wait on a call still running was warned of: %q", written)
	}

	// EVERY TICK IT LASTS, each line naming the whole wait.
	if _, err := h.tick(h.m, base.Add(grace+16*time.Minute)); err != nil {
		t.Fatalf("the next tick of the wait = %v, want no failure", err)
	}
	if written, _ := logs.since(mark); !strings.Contains(logLine(written, "seat_mailbox_retirement_waiting"), call) {
		t.Errorf("the next tick of the wait said %q, want the wait said again", written)
	}

	h.runs.wait(maintenance.SeatRunsWaiting{})
	if n := h.mustTick(base.Add(grace + time.Hour)); n != 1 {
		t.Fatalf("the tick after the wait retired %d mailboxes, want 1", n)
	}
}

// A FAILURE BESIDE A WAIT STILL FAILS THE TICK. The wait covers the run whose
// call is still running and nothing else: a retirer that left one run waiting
// and could not end another answers both, and the tick fails on the failure
// while the wait is still said beside it.
//
// NOT PARALLEL, for [TestARetirementWaitingOnACallKeepsTheMailboxWithoutFailingTheTick]'s
// reason.
func TestARetirementFailingBesideAWaitFailsTheTick(t *testing.T) {
	atInfo(t)
	h := newMailboxHarness(t, nil)
	h.removed()
	const call = "read_page at place 2, no digest kept, in turn t2"
	stuck := errors.New("a box could not be reached")
	h.runs.fail(stuck)
	h.runs.wait(maintenance.SeatRunsWaiting{Calls: []string{call}, Until: base.Add(grace + time.Hour)})

	_, mark := logs.since(0)
	if _, err := h.tick(h.m, base.Add(grace+time.Minute)); !errors.Is(err, stuck) {
		t.Fatalf("tick = %v, want the runs' failure", err)
	}
	if written, _ := logs.since(mark); !strings.Contains(logLine(written, "seat_mailbox_retirement_waiting"), call) {
		t.Errorf("the failing tick said %q, want the wait said beside its failure", written)
	}
	if got := h.queue.deletes.Load(); got != 0 {
		t.Fatalf("%d subscriptions were deleted although the seat's runs were not ended", got)
	}
	if rec, _ := h.record("swe"); rec.Retiring || !rec.AbsentSince.Equal(stamped(base)) {
		t.Fatalf("the record is %+v, want it absent since %s and unmarked", rec, base)
	}
}

// logLine is the first line of written that says msg, or none.
func logLine(written, msg string) string {
	for line := range strings.Lines(written) {
		if strings.Contains(line, "msg="+msg) {
			return line
		}
	}
	return ""
}

// A RETIREMENT REMOVES THE SEAT'S EXECUTOR SESSIONS ONCE ITS RUNS ARE ENDED, by
// the seat's id and under the instant the retirement was marked at: the
// attempt's own, so the removal's operation is one every ledger can vouch for
// however long after the absence the retirement runs.
//
// Mutation: remove the sessions before the runs are ended and this fails on the
// call's order; pass the absence's instant rather than the mark's and it fails
// on the instant.
func TestARetirementRemovesTheSeatsSessionsAfterItsRuns(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.removed()
	marked := base.Add(grace + time.Minute)
	if n := h.mustTick(marked); n != 1 {
		t.Fatalf("the sweep after the grace period retired %d mailboxes, want 1", n)
	}
	calls := h.sessions.recorded()
	if len(calls) != 1 || calls[0].seat != seatID("swe") || calls[0].handle != "swe" {
		t.Fatalf("sessions were removed for %+v, want once for the retired seat swe", calls)
	}
	if got := calls[0].retiring; got.Before(marked) || got.Sub(marked) > time.Minute {
		t.Errorf("the removal was asked under %s, want the instant the retirement was "+
			"marked at, the tick's %s (the absence began at %s)", got, marked, base)
	}
	if calls[0].runsEnded != 1 {
		t.Errorf("the sessions were removed after %d run retirements, want after the seat's runs "+
			"were ended", calls[0].runsEnded)
	}
}

// A SEAT WHOSE SESSIONS THE NODE CANNOT TELL APART KEEPS ITS MAILBOX: the
// retirer's error (it cannot read the fleet's revision, or which seats hold
// sessions) undoes the retirement, and the next tick retries it, because a
// seat whose mailbox is gone is one no later sweep retires again.
//
// Mutation: ignore the session retirer's error and the mailbox is deleted with
// the seat's sessions left behind.
func TestARetirementThatCannotRemoveTheSeatsSessionsIsRetried(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.removed()
	unknown := errors.New("whether the removal landed is unknown")
	h.sessions.fail(unknown)

	if _, err := h.tick(h.m, base.Add(grace+time.Minute)); !errors.Is(err, unknown) {
		t.Fatalf("tick = %v, want the session removal's failure", err)
	}
	if got := h.queue.deletes.Load(); got != 0 {
		t.Fatalf("%d subscriptions were deleted although the seat's sessions were not removed", got)
	}
	if rec, _ := h.record("swe"); rec.Retiring || !rec.AbsentSince.Equal(stamped(base)) {
		t.Fatalf("the record is %+v, want it absent since %s and unmarked", rec, base)
	}

	h.sessions.fail(nil)
	if n := h.mustTick(base.Add(grace + time.Hour)); n != 1 {
		t.Fatalf("the retry retired %d mailboxes, want 1", n)
	}
	// A RETRY IS MARKED ANEW, and removes under its own instant: the first
	// attempt's operation may be one whose outcome nobody can learn.
	if calls := h.sessions.recorded(); len(calls) != 2 || !calls[1].retiring.After(calls[0].retiring) {
		t.Errorf("the removals were asked under %+v, want the retry under a later instant "+
			"than the attempt it retried", calls)
	}
}

// A SEAT'S EMAILS GO WITH ITS MAILBOX: once its runs are ended, so that none writes another,
// and before anything that a retry could not find again. So whoever is given the address later
// finds both or neither. Where they can't be deleted, the mailbox stays as well.
//
// Mutation: delete the emails after the subscriptions, or go on where they could not be.
func TestASeatsEmailsGoWithItsMailbox(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.removed()
	h.mustTick(base.Add(grace - time.Minute))
	if h.emails.of("swe") != 3 || len(h.emails.calls) != 0 {
		t.Fatalf("inside the grace period the seat has %d emails left", h.emails.of("swe"))
	}
	away := errors.New("the log of emails takes no write")
	h.emails.failure = away
	if _, err := h.tick(h.m, base.Add(grace+time.Minute)); !errors.Is(err, away) {
		t.Fatalf("tick = %v, want why the emails are still there", err)
	}
	if rec, found := h.record("swe"); !found || rec.Retiring || !h.exists(inbox("swe"), inboxGroup("swe")) {
		t.Fatalf("the seat's mailbox went without its emails: %+v (found %v)", rec, found)
	}
	h.emails.failure = nil
	if n := h.mustTick(base.Add(grace + time.Hour)); n != 1 || h.emails.of("swe") != 0 || h.emails.of("qa") != 2 {
		t.Errorf("the retry retired %d mailboxes and left the seat %d emails, and another %d", n, h.emails.of("swe"), h.emails.of("qa"))
	}
	for i, seen := range h.emails.calls {
		if !seen.inboxThere || seen.claimable || h.emails.runs[i] != i+1 {
			t.Errorf("emails were deleted with the seat's mailbox there %v, the seat free to claim %v and %d runs ended",
				seen.inboxThere, seen.claimable, h.emails.runs[i])
		}
	}
}

// observeRetirement is what a run retirement can see of the seat it is ending
// the runs of: whether the seat's inbox and control subscription are still
// there, and whether another node could claim the seat — all asked by the
// seat's id, the only thing a retirement is handed that names it for certain.
func (h *mailboxHarness) observeRetirement(seat uuid.UUID) runRetirement {
	lease, _, err := h.leases.TryAcquire(h.t.Context(), coord.SeatResource(seat),
		coord.AcquireOptions{Owner: "returning-node", TTL: time.Minute})
	if err != nil {
		h.t.Errorf("TryAcquire: %v", err)
	}
	return runRetirement{
		inboxThere:   h.exists(topics.AgentInbox(seat), topics.AgentInboxGroup(seat)),
		controlThere: h.exists(topics.AgentControl(seat), topics.AgentControlGroup(seat)),
		claimable:    lease != nil,
	}
}

// A MAILBOX ONLY THE BROKER REMEMBERED ENDS ITS SEAT'S RUNS TOO. Its record
// carries no handle — nothing the fleet still holds can say what the seat was
// called — so a retirement that ended runs by handle ended none of them, then
// deleted the inbox and control subscription every one of them is reached on:
// billed boxes no completion, answer or resume could ever reach again. The runs
// are ended by the seat's id, while both subscriptions are still there, and a
// retirer that cannot end them keeps the mailbox.
func TestADiscoveredMailboxEndsItsSeatsRunsByItsID(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.runs.observe = h.observeRetirement
	h.seat("ceo")
	h.unregistered("ghost",
		[2]string{inbox("ghost"), inboxGroup("ghost")},
		[2]string{control("ghost"), controlGroup("ghost")})
	h.roster.set("ceo")
	h.mustTick(base)
	if rec, found := h.record("ghost"); !found || rec.Handle != "" {
		t.Fatalf("the discovered record is %+v (found %v), want one that names no handle", rec, found)
	}

	stuck := errors.New("a box could not be reached")
	h.runs.fail(stuck)
	if _, err := h.tick(h.m, base.Add(grace+time.Minute)); !errors.Is(err, stuck) {
		t.Fatalf("tick = %v, want the runs' failure", err)
	}
	if !h.inboxExists("ghost") || !h.controlExists("ghost") {
		t.Fatal("the discovered seat's subscriptions are gone although its runs were not ended")
	}

	h.runs.fail(nil)
	if n := h.mustTick(base.Add(grace + time.Hour)); n != 1 {
		t.Fatalf("the retry retired %d mailboxes, want the discovered one", n)
	}
	calls := h.runs.recorded()
	if len(calls) != 2 {
		t.Fatalf("runs were ended %d times, want the refused attempt and the retry: %+v", len(calls), calls)
	}
	for _, call := range calls {
		if call.seat != seatID("ghost") {
			t.Fatalf("the runs were ended for seat %s, want the discovered seat %s — a "+
				"retirement that cannot name the seat ends nobody's runs", call.seat, seatID("ghost"))
		}
		if !call.inboxThere || !call.controlThere {
			t.Fatalf("the runs were ended after the subscriptions they are reached through were "+
				"deleted (inbox %v, control %v)", call.inboxThere, call.controlThere)
		}
		if call.claimable {
			t.Fatal("another node could claim the seat while its runs were being ended")
		}
	}
	if h.inboxExists("ghost") || h.controlExists("ghost") {
		t.Fatal("the discovered mailbox's subscriptions survived its retirement")
	}
}

// A DISCOVERED RECORD IS GIVEN ITS HANDLE when its seat comes back, by
// whichever writer sees the seat first, so every later line about the mailbox
// names whose it is rather than an id. A record already carrying it is not
// written again.
func TestADiscoveredRecordIsLabelledWhenItsSeatReturns(t *testing.T) {
	for _, tc := range []struct {
		name     string
		comeBack func(h *mailboxHarness)
	}{
		{"seen by the sweep", func(h *mailboxHarness) {
			h.roster.set("ceo", "ghost")
			h.mustTick(base.Add(time.Hour))
		}},
		{"registered by a node applying the revision", func(h *mailboxHarness) {
			h.roster.set("ceo", "ghost")
			if err := h.m.Register(h.t.Context(), seat("ghost")); err != nil {
				h.t.Fatalf("Register: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMailboxHarness(t, nil)
			h.seat("ceo")
			h.unregistered("ghost", [2]string{inbox("ghost"), inboxGroup("ghost")})
			h.roster.set("ceo")
			h.mustTick(base)

			tc.comeBack(h)
			rec, found := h.record("ghost")
			if !found || !rec.Present() || rec.Handle != "ghost" {
				t.Fatalf("the returned seat's record is %+v (found %v), want it present and "+
					"labelled ghost", rec, found)
			}
			version := rec.Version
			tc.comeBack(h)
			if again, _ := h.record("ghost"); again.Version != version {
				t.Fatalf("a labelled, present record was written again (version %d, then %d)",
					version, again.Version)
			}
		})
	}
}

// THE LABEL TOO, on a record that was never stamped absent: a discovery whose
// absence stamp did not land leaves a present record with no handle, and the
// seat it belongs to coming back must still name it.
func TestAPresentRecordWithNoHandleIsLabelled(t *testing.T) {
	h := newMailboxHarness(t, nil)
	if _, _, err := h.records.CreateMailbox(t.Context(),
		coord.MailboxRecord{Seat: seatID("ghost")}); err != nil {
		t.Fatalf("CreateMailbox: %v", err)
	}
	if err := h.m.Register(t.Context(), seat("ghost")); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if rec, _ := h.record("ghost"); !rec.Present() || rec.Handle != "ghost" {
		t.Fatalf("the record is %+v, want it present and labelled ghost", rec)
	}
}

// A mailbox created by a node whose registration failed is registered by the
// sweep while its seat is still in the company, so it can be retired if the
// seat is ever removed.
func TestASeatInTheRosterWithoutARecordIsRegistered(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.ensure("swe")
	h.roster.set("swe")
	h.mustTick(base)
	if rec, found := h.record("swe"); !found || !rec.Present() {
		t.Fatalf("the unregistered seat's record is %+v (found %v), want it registered", rec, found)
	}
}

// unregistered creates a seat's mailbox the way a node whose registration
// failed did: the subscriptions named and a letter if one is the inbox, and no
// record.
func (h *mailboxHarness) unregistered(handle string, subs ...[2]string) {
	h.t.Helper()
	for _, sub := range subs {
		if _, err := h.queue.EnsureSubscription(h.t.Context(), sub[0], sub[1]); err != nil {
			h.t.Fatalf("subscription %s/%s: %v", sub[0], sub[1], err)
		}
		if sub[0] == inbox(handle) {
			h.send(handle, "hello "+handle)
		}
	}
}

// A MAILBOX THE REGISTRY NEVER HEARD OF, of a seat already gone from the
// company. Nothing but the broker knows it is there, so without the listing it
// retains its mail for the life of the deployment. Found, stamped absent on the
// tick that finds it, kept through the grace period and then retired like any
// other. A control subscription left on its own (an inbox a failed
// retirement already deleted) is found the same way.
func TestAMailboxTheRegistryMissedIsFoundAndRetired(t *testing.T) {
	mail := [2]string{inbox("ghost"), inboxGroup("ghost")}
	ctl := [2]string{control("ghost"), controlGroup("ghost")}
	for _, tc := range []struct {
		name      string
		subs      [][2]string
		withInbox bool
	}{
		{"an inbox and its owner's subscription", [][2]string{mail, ctl}, true},
		{"a control subscription on its own", [][2]string{ctl}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMailboxHarness(t, nil)
			h.seat("ceo")
			h.unregistered("ghost", tc.subs...)
			h.roster.set("ceo")

			if n := h.mustTick(base); n != 0 {
				t.Fatalf("the tick that found the mailbox retired %d, want it kept through the grace", n)
			}
			rec, found := h.record("ghost")
			if !found || !rec.AbsentSince.Equal(stamped(base)) || rec.Retiring {
				t.Fatalf("the found mailbox's record is %+v (found %v), want it absent since %s",
					rec, found, base)
			}
			if tc.withInbox && h.held("ghost") != 1 {
				t.Fatalf("finding the mailbox touched its mail: %d letters, want 1", h.held("ghost"))
			}
			if n := h.mustTick(base.Add(grace - time.Minute)); n != 0 {
				t.Fatalf("a found mailbox was retired inside its grace period (%d)", n)
			}

			if n := h.mustTick(base.Add(grace + time.Minute)); n != 1 {
				t.Fatalf("the sweep after the grace retired %d mailboxes, want the found one", n)
			}
			if h.inboxExists("ghost") || h.controlExists("ghost") {
				t.Fatal("the found mailbox's subscriptions survived its retirement")
			}
			if _, found := h.record("ghost"); found {
				t.Fatal("the found mailbox's record survived its retirement")
			}
			if got := h.held("ceo"); got != 1 {
				t.Fatalf("the seat in the company lost mail: ceo holds %d letters, want 1", got)
			}
		})
	}
}

// A LETTER TO A SEAT THAT GETS NO READER GOES TOO: one sent after the seat's mailbox
// was retired or while it was deleted, or to a seat whose mailbox no node ever made, as
// by a node still on an older revision. Nobody makes a reader for it, so it would stay
// for the life of the deployment. It is found, kept through a grace period of its own
// and then deleted, from the priority lane too.
//
// Mutation: ask the broker for its subscriptions alone, and the letters stay.
func TestALetterToASeatWithoutAReaderIsFoundAndDeleted(t *testing.T) {
	for _, seat := range []struct {
		name, handle string
		comes        func(h *mailboxHarness, send func())
	}{
		{"its mailbox was retired", "swe", func(h *mailboxHarness, send func()) {
			h.removed()
			if n := h.mustTick(base.Add(grace + time.Minute)); n != 1 {
				h.t.Fatalf("premise: the sweep retired %d mailboxes, want 1", n)
			}
			send()
		}},
		{"its mailbox was being deleted", "swe", func(h *mailboxHarness, send func()) {
			h.removed()
			h.work.observe = func(uuid.UUID) runRetirement {
				h.roster.then(send)
				return runRetirement{}
			}
			if n := h.mustTick(base.Add(grace + time.Minute)); n != 1 {
				h.t.Fatalf("premise: the sweep retired %d mailboxes, want 1", n)
			}
			if _, registered := h.record("swe"); registered {
				h.t.Fatal("premise: the seat is still registered after its retirement")
			}
			h.work.observe = nil
		}},
		{"it never had a mailbox", "ghost", func(h *mailboxHarness, send func()) {
			h.seat("ceo")
			h.roster.set("ceo")
			send()
		}},
	} {
		for _, box := range []string{"inbox", "lane"} {
			t.Run(seat.name+", a letter in the "+box, func(t *testing.T) {
				h := newMailboxHarness(t, nil)
				waits := func() bool {
					t.Helper()
					mail, err := h.queue.ListMail(t.Context(), inbox(seat.handle))
					if err != nil {
						t.Fatalf("ListMail: %v", err)
					}
					return len(mail) > 0
				}
				late := events.New(letter{Body: "late"}, events.TraceContext{})
				if box == "lane" {
					queue.Prioritize(late)
				}
				seat.comes(h, func() {
					if err := h.queue.Publish(t.Context(), inbox(seat.handle), late); err != nil {
						t.Errorf("publish: %v", err)
					}
				})
				if !waits() {
					t.Fatal("premise: the letter was not kept")
				}

				found := base.Add(2 * grace)
				if n := h.mustTick(found); n != 0 || !waits() {
					t.Fatalf("the tick that found the letter retired %d mailboxes (letter kept: %t), want it kept through the grace", n, waits())
				}
				if rec, registered := h.record(seat.handle); !registered || !rec.AbsentSince.Equal(stamped(found)) {
					t.Fatalf("the letter's seat is registered as %+v (found %t), want it absent since %s", rec, registered, found)
				}
				if n := h.mustTick(found.Add(grace + time.Minute)); n != 1 || waits() {
					t.Fatalf("the sweep after the grace retired %d mailboxes (letter kept: %t), want the letter gone", n, waits())
				}
				if got := h.held("ceo"); got != 1 {
					t.Fatalf("the seat in the company lost mail: ceo holds %d letters, want 1", got)
				}
			})
		}
	}
}

// Only a pair the mailbox grammar produces is a mailbox. A subscription on a
// seat's inbox subject under some other group is somebody else's consumer, and
// registering it would send a retirement to delete the seat-named pair while
// the real consumer went on retaining its mail.
func TestASubscriptionThatIsNoSeatsMailboxIsNotRegistered(t *testing.T) {
	h := newMailboxHarness(t, nil)
	if _, err := h.queue.EnsureSubscription(t.Context(), inbox("ghost"), "audit-tap"); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	h.roster.set("ceo")
	h.mustTick(base)
	if rec, found := h.record("ghost"); found {
		t.Fatalf("a subscription that is no seat's mailbox was registered as ghost's: %+v", rec)
	}
}

// A seat in the active revision is never stamped absent by the listing, even
// when the roster's own registration of it failed on this tick: the listing
// finds its mailbox, and a seat that is in the company is not a removed one.
func TestTheListingNeverStampsASeatInTheRosterAbsent(t *testing.T) {
	refusal := errors.New("the registry refused the write")
	records := &failFirstCreate{MailboxRecords: coordmem.NewFleet(), seat: seatID("swe"), err: refusal}
	h := newMailboxHarness(t, func(o *maintenance.MailboxOptions) { o.Records = records })
	h.records = nil
	h.ensure("swe")
	h.roster.set("swe")

	if _, err := h.tick(h.m, base); !errors.Is(err, refusal) {
		t.Fatalf("tick = %v, want the refused registration reported", err)
	}
	rec, found, err := records.Mailbox(t.Context(), seatID("swe"))
	if err != nil {
		t.Fatalf("Mailbox: %v", err)
	}
	if found && !rec.Present() {
		t.Fatalf("a seat in the active revision was stamped absent: %+v", rec)
	}
}

// A sweep over a registry that already knows every mailbox writes nothing to
// it. The listing is a backstop for the rare mailbox that escaped the
// registry; a sweep that re-created every known record would put a store write
// per seat on every tick to find none.
func TestASweepWritesNothingForMailboxesItAlreadyKnows(t *testing.T) {
	counting := &countingCreates{MailboxRecords: coordmem.NewFleet()}
	h := newMailboxHarness(t, func(o *maintenance.MailboxOptions) { o.Records = counting })
	h.records = nil
	h.seat("ceo")
	h.seat("swe")
	// One seat still in the company and one removed: a registry that knows
	// both must not be re-registered from the listing on either side.
	h.roster.set("ceo")
	before := counting.creates.Load()
	h.mustTick(base)
	if got := counting.creates.Load() - before; got != 0 {
		t.Fatalf("a sweep over a complete registry issued %d registrations", got)
	}
}

// countingCreates counts registrations.
type countingCreates struct {
	maintenance.MailboxRecords
	creates atomic.Int32
}

func (c *countingCreates) CreateMailbox(ctx context.Context, rec coord.MailboxRecord) (coord.MailboxRecord, bool, error) {
	c.creates.Add(1)
	return c.MailboxRecords.CreateMailbox(ctx, rec)
}

// failFirstCreate refuses the first registration of one seat.
type failFirstCreate struct {
	maintenance.MailboxRecords
	seat uuid.UUID
	err  error
	done atomic.Bool
}

func (f *failFirstCreate) CreateMailbox(ctx context.Context, rec coord.MailboxRecord) (coord.MailboxRecord, bool, error) {
	if rec.Seat == f.seat && f.done.CompareAndSwap(false, true) {
		return coord.MailboxRecord{}, false, f.err
	}
	return f.MailboxRecords.CreateMailbox(ctx, rec)
}

// A broker that cannot list its subscriptions costs only the discovery. The
// registry's own mailboxes are judged and retired regardless, and the tick
// reports why nothing unregistered was found.
func TestAnUnlistableBrokerStillRetiresRegisteredMailboxes(t *testing.T) {
	h := newMailboxHarness(t, nil)
	h.removed()
	h.unregistered("ghost", [2]string{inbox("ghost"), inboxGroup("ghost")})
	unlistable := errors.New("the broker could not list its consumers")
	h.queue.failListings(unlistable)

	n, err := h.tick(h.m, base.Add(grace+time.Minute))
	if !errors.Is(err, unlistable) {
		t.Fatalf("tick = %v, want the listing's failure reported", err)
	}
	if n != 1 || h.inboxExists("swe") {
		t.Fatalf("the registered removed seat was not retired beside a failed listing (%d retired)", n)
	}
	if _, found := h.record("ghost"); found {
		t.Fatal("an unlistable broker still registered an unrecorded mailbox")
	}

	h.queue.failListings(nil)
	h.mustTick(base.Add(grace + time.Hour))
	if rec, found := h.record("ghost"); !found || rec.AbsentSince.IsZero() {
		t.Fatalf("once the broker lists again the mailbox is %+v (found %v), want it found and absent", rec, found)
	}
}

func TestNewMailboxesNamesEveryMissingDependency(t *testing.T) {
	_, err := maintenance.NewMailboxes(maintenance.MailboxOptions{})
	if err == nil {
		t.Fatal("NewMailboxes accepted no dependencies")
	}
	for _, field := range []string{"Records", "Queue", "Leases", "Owner", "LeaseTTL", "Roster", "Work",
		"Runs", "Sessions", "Emails"} {
		if !strings.Contains(err.Error(), "MailboxOptions."+field) {
			t.Errorf("the error does not name %s: %v", field, err)
		}
	}
}
