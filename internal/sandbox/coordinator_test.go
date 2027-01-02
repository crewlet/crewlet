package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// captureLogs points the engine logger at a buffer for the length of one test
// and puts it back afterwards.
//
// The writer is mutex-guarded because the root logger is process-wide: this
// package's TestMain sends every line to io.Discard, and a swap that handed
// out an unguarded buffer would be a data race the moment anything else in
// the process logged.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureLogs(t *testing.T) *syncBuffer {
	t.Helper()
	var out syncBuffer
	logging.Configure(slog.LevelInfo, logging.FormatText, &out)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
	return &out
}

// resumeSpy records re-entries and can be made to fail.
type resumeSpy struct {
	mu       sync.Mutex
	requests []ResumeRequest
	err      error

	// owned counts the re-entries after which the TURN's own frame is
	// answerable for whatever was held up while it worked: one that returned
	// nil ran to its end, and one that returned [ErrResumeAbandoned] broke after
	// acting — both took their hold down on the way out.
	//
	// NOT EVERY RE-ENTRY, which is the distinction the coordinator's contract
	// turns on: any OTHER error leaves the hold standing, because the engine
	// keeps it on this package's promise to give the claim back so the
	// completion comes round again. A promise the coordinator then breaks —
	// a revert it cannot write — is exactly when it still owes somebody a
	// word, which is why [entryDrive.run] counts this rather than the calls.
	owned int

	// during runs inside the resumed turn, before any error is returned:
	// the turn relaunching its executor (the box-reuse branch), or an event
	// redelivered to the seat while the turn runs.
	during func(ctx context.Context, run PendingRun)

	// beforeTurn makes an [ErrResumeAbandoned] one that broke BEFORE the
	// turn began — a panic re-entering the conversation — rather than one
	// that broke after acting: [ResumeRequest.Begin] is never called.
	beforeTurn bool

	// begun counts the re-entries whose turn began ([ResumeRequest.Begin]
	// answered nil).
	begun int

	// beforeBegin runs inside a re-entry whose turn is about to begin, before
	// [ResumeRequest.Begin]: the window between a claim and its turn, which
	// a stalled process can be caught in while the seat moves.
	beforeBegin func(ctx context.Context)

	// failsInTurn makes an ordinary error one the turn returned AFTER it
	// began — it took the answer, then gave its claim back as a retry — rather
	// than one that stopped the re-entry before its turn.
	failsInTurn bool

	// parked, where set, is the instant of the completion a turn that broke left
	// itself parked with ([ResumeRequest.Parked]).
	parked time.Time
}

// Resume is a re-entry as the engine makes one: a turn that runs — one that
// returns nil, or breaks after acting — BEGINS first, and a Begin that refuses
// stops it before it runs, with Begin's own error; every other failure is a
// re-entry that never reached its turn.
func (s *resumeSpy) Resume(ctx context.Context, req ResumeRequest) error {
	s.mu.Lock()
	err, during, beforeBegin, parked := s.err, s.during, s.beforeBegin, s.parked
	acts := err == nil || (errors.Is(err, ErrResumeAbandoned) && !s.beforeTurn)
	runs := acts || (err != nil && s.failsInTurn)
	s.mu.Unlock()
	if runs && beforeBegin != nil {
		beforeBegin(ctx)
	}
	if runs && req.Begin != nil {
		// WHAT THE ENGINE'S TURN SAYS IT DOES WITH THE ROUND: a person's
		// answer and a loss carry it on, and a completion is collected.
		carry := ResumeCollects
		if req.Asked != nil || req.Lost != nil {
			carry = ResumeCarriesOn
		}
		if beginErr := req.Begin(ctx, carry); beginErr != nil {
			return beginErr
		}
	}
	s.mu.Lock()
	if runs {
		s.begun++
	}
	if acts {
		s.owned++
	}
	if err == nil {
		s.requests = append(s.requests, req)
	}
	s.mu.Unlock()
	// Before the error, as a real turn does: a resumed turn can relaunch
	// its executor and break later in the same round.
	if during != nil {
		during(ctx, req.Run)
	}
	if runs && !parked.IsZero() {
		req.Parked(parked)
	}
	return err
}

// turnsBegun is how many re-entries began their turn. See begun.
func (s *resumeSpy) turnsBegun() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.begun
}

// ownedHolds is how many re-entries ended their own hold. See owned.
func (s *resumeSpy) ownedHolds() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.owned
}

func (s *resumeSpy) calls() []ResumeRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]ResumeRequest(nil), s.requests...)
}

// audienceSpy resolves every question to the seats it is told to, and records
// what each park asked it. Every seat's holder may act unless the spy is told
// otherwise ([audienceSpy.mayNotAct], [audienceSpy.unknown]).
type audienceSpy struct {
	mu     sync.Mutex
	answer Audience
	asked  []string
	// barred are the seats whose holder may not act now, agents the seats an agent
	// holds now, which gives no approval, and unreadable the error every MayAnswer
	// answers while it is set.
	barred, agents map[string]bool
	unreadable     error
	// admins are the seats an administrator holds, untold the error every
	// AudienceOf answers while it is set, and unlisted the one every Administers
	// does.
	admins   map[string]bool
	untold   error
	unlisted error
}

func (a *audienceSpy) AudienceOf(run PendingRun) (Audience, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, run.TurnID+"/"+run.Audience)
	if a.untold != nil {
		return Audience{}, a.untold
	}
	if len(a.answer.Handles) == 0 && !a.answer.Fallback && !a.answer.Administrators {
		// PUT TO [askedSeat], who writes every [chatReply], for a case
		// whose subject is not who may answer.
		return Audience{Handles: []string{askedSeat}}, nil
	}
	return Audience{Handles: append([]string(nil), a.answer.Handles...), Administrators: a.answer.Administrators,
		Fallback: a.answer.Fallback}, nil
}

func (a *audienceSpy) Administers(_ context.Context, seat string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.unlisted == nil && a.admins[seat], a.unlisted
}

// labelled puts a run's question to the seats its label lists, split at commas,
// for a case over runs made by hand.
type labelled struct{ audienceSpy }

func (*labelled) AudienceOf(run PendingRun) (Audience, error) {
	return Audience{Handles: strings.FieldsFunc(run.Audience, func(r rune) bool { return r == ',' })}, nil
}

func (a *audienceSpy) MayAnswer(_ context.Context, run PendingRun, seat string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.unreadable != nil {
		return false, a.unreadable
	}
	return !a.barred[seat] && (!a.agents[seat] || !run.AsksApproval()), nil
}

// agentNow says an agent holds seat now.
func (a *audienceSpy) agentNow(seat string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.agents = map[string]bool{seat: true}
}

// mayNotAct says whoever holds seat may not act now: suspended, removed, or
// nobody at all.
func (a *audienceSpy) mayNotAct(seat string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.barred == nil {
		a.barred = map[string]bool{}
	}
	a.barred[seat] = true
}

// unknown makes every MayAnswer answer err: a directory that cannot say.
func (a *audienceSpy) unknown(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.unreadable = err
}

func (a *audienceSpy) resolves(to Audience) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.answer = to
}

func (a *audienceSpy) questions() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.asked...)
}

// ledgerSpy records post-charges, on the company's counter and the seat's.
//
// IT RECORDS AN OVER-CAP CHARGE, as the engine's accountant does
// (coord.Budgets.PostCharge moves both counters whatever the caps say and
// answers whether the run went PAST its cap). A spy that dropped those tokens
// would certify a coordinator that offers an over-cap run again on every retry.
//
// AND IT KEEPS A PARTIAL as the counter does: a charge reaching the company and
// failing on the seat leaves the company's share counted, and a charge of the
// seat alone records the seat's share alone. One figure could not tell a
// retry that finished the seat from one that counted the company twice.
type ledgerSpy struct {
	mu      sync.Mutex
	charged int // the company's counter
	seat    int // the seat's
	calls   int
	over    bool
	err     error
	// partial makes the next charge reach the company and fail on the seat.
	partial bool
	handed  []bool
	// days are the day each first charge counts in, one after another, the
	// last standing ([spyDay] where none); ins the windows each charge was
	// handed.
	days []string
	ins  [][]BudgetWindow
}

// spyDay is the day a ledgerSpy charges in where it is told none.
const spyDay = "2026-09-23"

// spyWindows is the windows a charge on day counts in, its week and month
// those of 2026-09-23.
func spyWindows(day string) []BudgetWindow {
	return []BudgetWindow{{Period: period.Day, Label: day},
		{Period: period.Week, Label: "2026-W39"}, {Period: period.Month, Label: "2026-09"}}
}

func (l *ledgerSpy) Charge(_ context.Context, agentID, _ string, tokens int,
	named []BudgetWindow, seatOnly bool) ([]BudgetWindow, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	l.handed = append(l.handed, seatOnly)
	l.ins = append(l.ins, named)
	if l.err != nil {
		return nil, false, l.err
	}
	in := named
	if len(in) == 0 {
		in = spyWindows(l.dayLocked())
	}
	if !seatOnly {
		l.charged += tokens
	}
	if l.partial {
		l.partial = false
		return in, false, fmt.Errorf("engine: %w", &coord.SeatUncountedError{
			Seat: coord.AgentScope(agentID), Tokens: tokens, Err: errors.New("the seat's write failed"),
		})
	}
	l.seat += tokens
	return in, l.over, nil
}

// dayLocked is the day the next first charge counts in, taken.
func (l *ledgerSpy) dayLocked() string {
	if len(l.days) == 0 {
		return spyDay
	}
	day := l.days[0]
	if len(l.days) > 1 {
		l.days = l.days[1:]
	}
	return day
}

// Day is the day a charge made now would count in.
func (l *ledgerSpy) Day(string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.days) == 0 {
		return spyDay
	}
	return l.days[0]
}

// total is what the company's counter holds.
func (l *ledgerSpy) total() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.charged
}

// seatTotal is what the seat's counter holds.
func (l *ledgerSpy) seatTotal() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seat
}

// seatOnlyHanded is whether each charge was handed the seat alone, in order.
func (l *ledgerSpy) seatOnlyHanded() []bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]bool(nil), l.handed...)
}

func (l *ledgerSpy) set(over bool, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.over, l.err = over, err
}

func (l *ledgerSpy) asked() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls
}

// failWith sets the error every later Resume returns, nil to let them through.
func (s *resumeSpy) failWith(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

type coordRig struct {
	*waiterRig
	coordinator *Coordinator
	// opts is what the coordinator was built with, for a peer on the same
	// store ([coordRig.peer]).
	opts       CoordinatorOptions
	resumer    *resumeSpy
	accountant *ledgerSpy
	audience   *audienceSpy
	// pushes is what the coordinator reads a collected run's pushes from.
	pushes *pushSpy
	// line is what the engine says of each seat's next turn, in a case of the line for
	// room ([lineRig]).
	line *lineSeats

	mu      sync.Mutex
	stopped []string

	// spent is every delivery the coordinator recorded as worked
	// ([CoordinatorOptions.Spent]), in order, with how many messages had
	// reached the seat's inbox when it did.
	spent []spentAt

	// retries are the owed-answer attempts the coordinator scheduled, by
	// the order it scheduled them: a test fires them when it chooses (see
	// [coordRig.fireRetries]) rather than waiting out a real backoff.
	retries scheduled
}

// spentAt is one delivery the coordinator recorded as worked.
type spentAt struct {
	handle, id      string
	publishedBefore int
}

// spentDeliveries is every delivery the coordinator recorded as worked, in
// order.
func (r *coordRig) spentDeliveries() []spentAt {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]spentAt(nil), r.spent...)
}

// stoppedTurns is every turn the coordinator reported as stopped, in order,
// however it stopped: parked on a question, destroyed, or ended.
func (r *coordRig) stoppedTurns() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.stopped...)
}

func newCoordRig(t *testing.T) *coordRig {
	t.Helper()
	return newCoordRigWith(t, nil)
}

// newCoordRigWith is [newCoordRig] whose coordinator is built with what with
// sets on its options beside the rig's own — through [NewCoordinator], so a
// case about an option holds the copy the constructor makes of it too. Nil
// sets nothing.
func newCoordRigWith(t *testing.T, with func(*CoordinatorOptions)) *coordRig {
	t.Helper()
	base := newWaiterRig(t)
	rig := &coordRig{
		waiterRig:  base,
		resumer:    &resumeSpy{},
		accountant: &ledgerSpy{},
		audience:   &audienceSpy{},
		pushes:     &pushSpy{},
	}
	opts := CoordinatorOptions{
		FailureKind: func(cause error) string { return "kind of: " + cause.Error() },
		Pushes:      rig.pushes,
		Audience:    rig.audience, Answers: rigAnswers(), Leads: rigLeads(),
		Queue: base.queue, Pending: base.pending, Manager: base.manager,
		Resume: rig.resumer, Account: rig.accountant,
		Stopped: func(_ context.Context, handle, turnID string) {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			rig.stopped = append(rig.stopped, handle+"/"+turnID)
		},
		Spent: func(_ context.Context, handle string, evs []*events.Event) {
			published := len(rig.handedBack())
			rig.mu.Lock()
			defer rig.mu.Unlock()
			for _, ev := range evs {
				rig.spent = append(rig.spent, spentAt{
					handle: handle, id: ev.ID.String(), publishedBefore: published,
				})
			}
		},
		Now:   func() time.Time { return base.now },
		Mint:  base.minted,
		After: rig.retries.after,
		// THE SEAT HELD UNDER THE LEASE EVERY RIG LAUNCH IS STAMPED WITH, as
		// a real node's coordinator holds its seats: a case that hands the
		// seat to a successor gives that successor its own, newer lease.
		Lease: leased(rigLease),
	}
	if with != nil {
		with(&opts)
	}
	if opts.Fleet == nil {
		// ON THE CASE'S OWN CLOCK, unmeasured, whichever it left in Now.
		opts.Fleet = fleetOf(opts.Now)
	}
	coordinator, err := NewCoordinator(opts)
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	t.Cleanup(coordinator.Stop)
	// AN END'S WAIT A CASE CAN SIT OUT: a stop's or a loss's read waits for a
	// job its script was asked to end ([Coordinator.endJob]), and a case
	// whose job never ends — a poll it fails, a script it leaves running —
	// would otherwise wait the real two and a quarter minutes for it. A case
	// about the wait sets its own.
	coordinator.endWait, coordinator.endPoll = time.Second, 10*time.Millisecond
	rig.coordinator, rig.opts = coordinator, opts
	return rig
}

// peer is another node's coordinator on the rig's store, queue, boxes and
// counters, as a second node of the fleet is.
func (r *coordRig) peer(t *testing.T) *Coordinator {
	t.Helper()
	peer, err := NewCoordinator(r.opts)
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	t.Cleanup(peer.Stop)
	peer.endWait, peer.endPoll = r.coordinator.endWait, r.coordinator.endPoll
	return peer
}

// recoverSeat takes the seat for this rig's coordinator under owner and epoch,
// as a seat host's acquisition does: the lease the coordinator writes on the
// seat's behalf under from then on, and its recovery pass over the seat's runs,
// for the attachment [rigInbox].
func (r *coordRig) recoverSeat(ctx context.Context, owner string, epoch int64) error {
	return r.recoverSeatOn(ctx, owner, epoch, rigInbox)
}

// rigInbox is the attachment of the seat's inbox a rig's recovery is handed:
// any one, since a rig's holds are taken on a spy that keeps no queue.
const rigInbox queue.Attachment = 1

// recoverSeatOn is [coordRig.recoverSeat] for the attachment inbox names.
func (r *coordRig) recoverSeatOn(ctx context.Context, owner string, epoch int64,
	inbox queue.Attachment) error {
	r.coordinator.lease = leased(Fence{Owner: owner, Epoch: epoch})
	return r.coordinator.RecoverSeat(ctx, "swe", owner, epoch, inbox, nil)
}

// fireRetries runs every owed-answer attempt the coordinator has scheduled
// and not cancelled, in order, and reports how many ran — the attempts they
// schedule in turn included only on the next call.
func (r *coordRig) fireRetries() int { return r.retries.fire() }

// failures is every ExecutorFailed the coordinator announced, deduped
// across the two topics each one goes to.
func (r *coordRig) failures() []types.ExecutorFailed {
	r.queue.mu.Lock()
	defer r.queue.mu.Unlock()
	var out []types.ExecutorFailed
	seen := map[string]bool{}
	for _, p := range r.queue.published {
		payload, ok := p.event.Data.(*types.ExecutorFailed)
		if !ok || seen[p.event.ID.String()] {
			continue
		}
		seen[p.event.ID.String()] = true
		out = append(out, *payload)
	}
	return out
}

// completion is the signal the waiter raises for the job the row holds now.
func (r *coordRig) completion(turnID string) (types.ExecutorFinished, *events.Event) {
	return r.completionIn(r.t.Context(), turnID)
}

// completionIn is completion from inside a call the coordinator made, under
// that call's context.
//
// IT SAYS NO READ OF THE RUN'S ROW ([rowAskedField]), so it is never read as
// the waiter's announcement made from a read since a clock on the store of the
// job's box's host started ([announcedAfter]): a case that has the waiter
// announce the job from a later read says that read itself ([askedRow]).
func (r *coordRig) completionIn(ctx context.Context, turnID string) (types.ExecutorFinished, *events.Event) {
	run := r.getIn(ctx, turnID)
	payload := types.ExecutorFinished{
		Agent: run.AgentID, AgentHandle: run.AgentHandle, RoleName: run.Role,
		TurnID: run.TurnID, LaunchID: run.LaunchID,
		SandboxID: run.SandboxID, Harness: run.Harness,
	}
	return payload, events.New(payload, events.TraceContext{TraceID: run.TraceID})
}

// ---------------------------------------------------------------------
// the busy gate
// ---------------------------------------------------------------------

// An executor can run for hours, far past any broker ack window, so its
// seat's mail is parked rather than consumed and held.
func TestALaunchedRunParksTheSeatsMail(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")

	if rig.coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("the seat was busy before the start event arrived")
	}
	if err := rig.coordinator.OnStarted(t.Context(), types.ExecutorLaunched{
		AgentHandle: "swe", TurnID: "t1",
	}); err != nil {
		t.Fatalf("OnStarted: %v", err)
	}
	if !rig.coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("the seat is not parked on its detached run")
	}
	// AND NO QUESTION IS OPEN ON IT. The two answers are disjoint by
	// construction, and a running job is the half that holds.
	if _, awaits := rig.coordinator.SeatRuns("swe"); awaits {
		t.Fatal("a running job counted as a run waiting for somebody's answer")
	}
}

// At-least-once means the start event can arrive twice, and a double
// increment would leave the seat parked forever after the run settled.
func TestARedeliveredStartDoesNotDoubleParkTheSeat(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")

	started := types.ExecutorLaunched{AgentHandle: "swe", TurnID: "t1"}
	for range 3 {
		if err := rig.coordinator.OnStarted(t.Context(), started); err != nil {
			t.Fatalf("OnStarted: %v", err)
		}
	}
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if rig.coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("the seat stayed parked after its only run settled")
	}
}

// A person can take days to answer, and the answer arrives on the seat's own
// inbox — which a parked seat would never read.
func TestAParkedClarificationFreesTheSeat(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?"), Branch: "wip/t1"})
	rig.runner.Finish(Result{})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if rig.coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("a seat waiting on a person's answer cannot receive it while parked")
	}
	got := rig.get("t1")
	if got.Status != StatusAwaiting {
		t.Fatalf("status = %q, want %q", got.Status, StatusAwaiting)
	}
	if got.Question != "which branch?" || got.Branch != "wip/t1" {
		t.Fatalf("the question and its branch were not recorded: %+v", got)
	}
	// AND THE QUESTION IS OPEN ON THE SEAT, which is the other half of the
	// same fact and was answered by nothing. Freeing the seat is what lets
	// the reply arrive; knowing a question is open is what makes the engine
	// recognise it as one instead of running it as an unrelated turn.
	held, awaits := rig.coordinator.SeatRuns("swe")
	if held || !awaits {
		t.Fatalf("SeatRuns = held %v / awaiting %v, want a free seat with an "+
			"open question", held, awaits)
	}
}

// AND THE PARK IS REPORTED TO THE ENGINE, which is the only way anything above
// this package can learn that an agent STOPPED.
//
// A parked run is neither finished nor working: the suspended turn does not
// return, so nothing on the Ended path fires and the working indicator has
// nothing else to come down on.
//
// AFTER THE QUESTION IS ON THE ROW, and NOT BEFORE: until that write lands the
// completion can be retried, and a retry that resumed the turn would find the
// hold already dropped. The ANNOUNCEMENT goes first and is not asserted here:
// see [Coordinator.park].
func TestAParkedRunIsReportedOnlyOnceItsQuestionIsOnTheRow(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("asks")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.ask("asks", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?")})
	rig.runner.Finish(Result{})
	// The publish tells the order from the other end: it happens FIRST, so
	// a report made before the row was written is visible here as a stop
	// with no question recorded.
	rig.queue.before = func() {
		if got := rig.stoppedTurns(); len(got) != 0 {
			t.Errorf("%v was reported stopped before the question was recorded, "+
				"so a completion retried from here resumes a turn whose hold is "+
				"already down", got)
		}
	}
	payload, ev := rig.completion("asks")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if got := rig.stoppedTurns(); len(got) != 1 || got[0] != "swe/asks" {
		t.Fatalf("the park reported %v, want the seat and turn that stopped", got)
	}
	if run := rig.get("asks"); run.Status != StatusAwaiting || run.Question == "" {
		t.Fatalf("the stop was reported with the row in %q / question %q, want "+
			"it recorded first", run.Status, run.Question)
	}
}

// ---------------------------------------------------------------------
// the at-most-once claim
// ---------------------------------------------------------------------

func TestACompletionResumesTheSuspendedLoop(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.runner.Finish(Result{
		Success: true, Text: "fixed the flake", DeliveredRefs: []string{"pr/42"},
		InputTokens: 900, OutputTokens: 200, CacheReadTokens: 600, CacheWriteTokens: 150,
	})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	calls := rig.resumer.calls()
	if len(calls) != 1 {
		t.Fatalf("resumed %d times, want 1", len(calls))
	}
	if !calls[0].Success {
		t.Fatal("a successful run was reported as failed to the resumed phase")
	}
	if !strings.Contains(calls[0].Answer, "fixed the flake") {
		t.Fatalf("the answer does not carry the findings: %q", calls[0].Answer)
	}
	if !strings.Contains(calls[0].Answer, "pr/42") {
		t.Fatalf("the answer does not carry what was delivered: %q", calls[0].Answer)
	}
	// AND HOW THE RUN SAID IT ENDED, verbatim, for the resuming node to read
	// a vendor's spent-plan report off before its next launch, with when it
	// was read back, which a reset named as a time of day is read against.
	if calls[0].Ended != (RunEnding{Text: "fixed the flake", Success: true, Wrote: true, At: rig.now}) {
		t.Fatalf("the resume carries the run's ending as %+v, want it verbatim", calls[0].Ended)
	}
	// THE JOB'S TOKENS REACH THE SEGMENT THAT PAYS FOR THEM: the resumed
	// turn charges its work item for the job it collected (ADR-0022).
	// The cached share with them, which the charge reports as it does for
	// every phase: every executor is a job, so without it nearly all of a
	// turn's cached share would be missing from its account.
	if calls[0].InputTokens != 900 || calls[0].OutputTokens != 200 ||
		calls[0].CacheReadTokens != 600 || calls[0].CacheWriteTokens != 150 {
		t.Fatalf("the resume carries %d/%d tokens (%d/%d cached), want the job's 900/200 (600/150)",
			calls[0].InputTokens, calls[0].OutputTokens,
			calls[0].CacheReadTokens, calls[0].CacheWriteTokens)
	}
	rig.finished("t1")
}

// A JOB THAT PARKED ON A QUESTION IS PAID FOR BY THE ANSWER'S RESUME.
//
// The completion that parked resumes nothing, so the answer's resume is that
// job's ONLY segment — days later, possibly on another node, with nothing
// collected. The job's tokens therefore travel on the row with its question,
// or the turn's work item is charged for the collection and never for the
// launch that asked.
func TestAParkedJobsTokensReachTheAnswersResume(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("asks")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.ask("asks", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?")})
	rig.runner.Finish(Result{
		InputTokens: 700, OutputTokens: 80, CacheReadTokens: 400, CacheWriteTokens: 90,
	})
	payload, ev := rig.completion("asks")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if got := len(rig.resumer.calls()); got != 0 {
		t.Fatalf("a job that asked a question resumed %d times before any answer", got)
	}
	if run := rig.get("asks"); run.ParkedInputTokens != 700 || run.ParkedOutputTokens != 80 ||
		run.ParkedCacheReadTokens != 400 || run.ParkedCacheWriteTokens != 90 {
		t.Fatalf("the parked row holds %d/%d tokens (%d/%d cached), want the job's 700/80 (400/90)",
			run.ParkedInputTokens, run.ParkedOutputTokens,
			run.ParkedCacheReadTokens, run.ParkedCacheWriteTokens)
	}

	disposition, err := rig.coordinator.TryResumeFromAnswer(
		t.Context(), "swe", chatReply(answerOnTheDM, "use main", nil))
	if err != nil || disposition != AnswerConsumed {
		t.Fatalf("TryResumeFromAnswer = %q, %v", disposition, err)
	}
	calls := rig.resumer.calls()
	if len(calls) != 1 || calls[0].InputTokens != 700 || calls[0].OutputTokens != 80 ||
		calls[0].CacheReadTokens != 400 || calls[0].CacheWriteTokens != 90 {
		t.Fatalf("the answer's resume carries %+v, want the parked job's 700/80 tokens (400/90 cached)", calls)
	}
	if len(calls[0].DeliveredRefs) != 0 {
		t.Errorf("the answer's resume claims deliveries %v for a run that did "+
			"not finish", calls[0].DeliveredRefs)
	}
}

// A START EVENT REDELIVERED WHILE THE RESUME RUNS must not park the seat for
// good. At-least-once delivery can hand the seat its run's start again at any
// moment, and the busy count it recomputes from the store counts the run as
// holding the seat, because a claimed run is. The count was freed before the
// resume and nothing touched it after the settle, so the seat stayed parked on
// a run that no longer existed until the seat changed hands.
func TestARedeliveredStartDuringAResumeDoesNotParkTheSeatForGood(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.resumer.during = func(ctx context.Context, r PendingRun) {
		if err := rig.coordinator.OnStarted(ctx, types.ExecutorLaunched{
			AgentHandle: r.AgentHandle, TurnID: r.TurnID,
		}); err != nil {
			t.Errorf("OnStarted: %v", err)
		}
	}
	rig.runner.Finish(Result{Success: true, Text: "done"})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	rig.finished("t1")
	if rig.coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("the seat stayed parked on a run that settled while its start was redelivered")
	}
}

// Successive poll ticks can both fire before the first claim lands, and queue
// delivery is at-least-once.
func TestADuplicateCompletionResumesOnlyOnce(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "done"})

	payload, ev := rig.completion("t1")
	for range 4 {
		if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
			t.Fatalf("OnCompleted: %v", err)
		}
	}
	if got := len(rig.resumer.calls()); got != 1 {
		t.Fatalf("resumed %d times for one run — the suspended conversation ran more than once", got)
	}
}

func TestConcurrentCompletionsResumeOnlyOnce(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "done"})
	payload, ev := rig.completion("t1")

	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			<-start
			if err := rig.coordinator.OnCompleted(context.Background(), payload, ev); err != nil {
				t.Errorf("OnCompleted: %v", err)
			}
		})
	}
	close(start)
	wg.Wait()

	if got := len(rig.resumer.calls()); got != 1 {
		t.Fatalf("resumed %d times under contention, want 1", got)
	}
}

// Without the revert the next announcement's claim is refused, and the suspended
// conversation is permanently lost with the row stuck in resumed.
func TestAFailedResumeUnclaimsSoTheRetryCanWin(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.runner.Finish(Result{Success: true, Text: "done"})
	rig.resumer.err = errors.New("the node lost the seat mid-resume")

	payload, ev := rig.completion("t1")
	spentByAFailedResume(t, rig.coordinator.OnCompleted(t.Context(), payload, ev))
	if got := rig.get("t1"); got.Status != StatusRunning {
		t.Fatalf("status = %q, want it reverted to %q so the retry can re-claim", got.Status, StatusRunning)
	}
	// Running again, the run holds its seat again: the resume freed it,
	// and a turn slipped in now would run beside a job still owed a tail.
	if !rig.coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("the seat took new turns while its run waited for the retry")
	}

	rig.resumer.mu.Lock()
	rig.resumer.err = nil
	rig.resumer.mu.Unlock()
	rig.pastItsWait()
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the retry failed: %v", err)
	}
	if got := len(rig.resumer.calls()); got != 1 {
		t.Fatalf("resumed %d times, want the retry to succeed exactly once", got)
	}
}

// AND A REVERT THAT CANNOT BE WRITTEN IS NOT A RETRY AT ALL.
//
// The un-claim above is why a failed resume is harmless, so its write is
// load-bearing: refused, the row stays in [StatusResumed], where the completion
// poll does not look, a redelivery is refused by the claim it would retake, no
// answer matches and no reaper expires it. That is a turn destroyed in silence,
// its box paused and held until the seat changes hands and its indicator
// heart-beating for the life of the process, the same hole as a park that could
// not be written.
//
// So the run is ENDED instead, under the reason a stranded park takes: the two
// failures do not differ once the claim is stuck.
func TestAResumeWhoseClaimCannotBeGivenBackEndsTheRun(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.runner.Finish(Result{Success: true, Text: "done"})
	rig.resumer.err = errors.New("the node lost the seat mid-resume")
	rig.coordinator.pending = &refusingStore{
		inner: rig.pending, refuse: []string{"ReleaseClaim"},
	}

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted = %v, want nil: the run is settled, so a redelivery would "+
			"find nothing to claim", err)
	}
	rig.finished("t1")
	if killed := rig.provider.KilledIDs(); len(killed) != 1 || killed[0] != run.SandboxID {
		t.Errorf("killed %v, want the paused box of a turn nothing can resume reclaimed", killed)
	}
	if got := rig.stoppedTurns(); len(got) != 1 || got[0] != "swe/t1" {
		t.Errorf("reported %v as stopped, want the turn whose claim is stuck", got)
	}
	failed := rig.failures()
	if len(failed) != 1 || failed[0].Reason != types.ExecutorFailureClaimStranded {
		t.Fatalf("announced %+v, want one %q", failed, types.ExecutorFailureClaimStranded)
	}
	if held, awaits := rig.coordinator.SeatRuns("swe"); held || awaits {
		t.Errorf("SeatRuns = held %v / awaiting %v, want neither: the seat's only run is over",
			held, awaits)
	}
}

// A RESUME THAT BROKE AFTER WRITING OUTSIDE THE ENGINE KEEPS ITS CLAIM.
//
// The counterpart of the un-claim above and the reason that one needs a
// condition. Reverting hands the completion back to a retry, and the retry
// re-enters the SAME suspended conversation — so every branch pushed and every
// issue commented on since the box came back happens a second time, up to the
// broker's whole delivery budget. The suspended turn is lost either way once
// the phase breaks; only one of the two outcomes also repeats the writes.
func TestAResumeThatBrokeAfterActingKeepsItsClaim(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "done"})
	rig.resumer.err = fmt.Errorf("%w: the reviewer's provider went away", ErrResumeAbandoned)
	rig.coordinator.countRun("swe", StatusRunning)

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the completion was NAKed, so it will be redelivered into a "+
			"conversation whose writes already landed: %v", err)
	}
	if got, found, err := rig.pending.Get(t.Context(), "t1"); err != nil || (found && got.Status == StatusRunning) {
		t.Fatalf("Get = %+v, found %v, %v; want the claim left taken so no retry wins the flip", got, found, err)
	}

	// AND THE LOST TURN IS SETTLED, like every other one. Nothing else will
	// ever act on it: no completion can claim it again, and recovery runs only
	// when the seat changes hands. Left claimed and busy, the seat parked
	// every message it received for as long as this node kept it, and the
	// paused box and its record stayed for good.
	if rig.coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("the seat stayed parked on a run whose resumed turn is over")
	}
	if killed := rig.provider.KilledIDs(); len(killed) != 1 || killed[0] != run.SandboxID {
		t.Fatalf("killed %v, want the lost turn's box %q reclaimed", killed, run.SandboxID)
	}
	rig.finished("t1")
	// The resumed turn published its own failed completion; this is not a
	// run that never resumed, so it is not announced as one.
	if failed := rig.failures(); len(failed) != 0 {
		t.Fatalf("announced %+v for a turn that did resume", failed)
	}

	// AND THE RETRY DOES NOT WIN. This is the invariant, not the status
	// string: a second delivery of the same completion must not resume.
	rig.resumer.mu.Lock()
	rig.resumer.err = nil
	rig.resumer.mu.Unlock()
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the redelivery raised: %v", err)
	}
	if got := len(rig.resumer.calls()); got != 0 {
		t.Fatalf("resumed %d times after abandoning, want none", got)
	}
}

// A resumed turn that relaunched its executor and then broke after acting
// leaves a relaunched job no turn will ever suspend into: the conversation that
// would have been written is gone with the turn. So the settle reads the record
// as it is NOW and reclaims the box the relaunch is running in, rather than
// reading it as a reuse to leave alone.
func TestAResumeThatRelaunchedAndThenBrokeReclaimsTheRelaunchedBox(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")
	var relaunched string
	rig.resumer.during = func(ctx context.Context, r PendingRun) {
		req := launchReq(r.TurnID)
		res, err := rig.launchVia(ctx, rig.manager, req)
		if err != nil {
			t.Errorf("relaunch: %v", err)
		}
		relaunched = res.SandboxID
		// The relaunch's start event reaches the seat before the turn
		// breaks, so the seat is counted busy on the relaunched job.
		if err := rig.coordinator.OnStarted(ctx, types.ExecutorLaunched{
			AgentHandle: r.AgentHandle, TurnID: r.TurnID,
		}); err != nil {
			t.Errorf("OnStarted: %v", err)
		}
	}
	rig.resumer.err = fmt.Errorf("%w: the reviewer's provider went away", ErrResumeAbandoned)
	rig.runner.Finish(Result{Success: true, Text: "first pass"})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	rig.finished("t1")
	// ONE BOX, continued in: the relaunch reattached to the box its turn
	// left, so reclaiming the relaunched job's box reclaims the only one.
	if relaunched != run.SandboxID {
		t.Fatalf("the relaunch ran in %q, want it continued in the turn's box %q",
			relaunched, run.SandboxID)
	}
	if killed := rig.provider.KilledIDs(); !slices.Contains(killed, run.SandboxID) {
		t.Fatalf("killed %v, want the relaunched job's box %q reclaimed", killed, run.SandboxID)
	}
	if rig.coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("the seat stayed parked on a relaunch nothing will ever resume")
	}
}

// AN ABANDONED RESUME IS OVER, AND SETTLED LIKE ONE.
//
// Keeping the claim is what stops the completion re-entering the conversation;
// it is not a reason to keep the run. The abandon path re-marked the seat busy
// and returned before the settle, so the row stayed in resumed, which holds
// the seat, and only a seat acquisition ever reaps a resumed row: on a live
// node the seat requeued every delivery it was sent, and its box stayed up,
// until the process restarted or the seat moved.
//
// BOTH CAUSES, because they reach this path from opposite directions and only
// the sentinel is shared: a turn that wrote outside the engine, and one that
// panicked.
func TestAnAbandonedResumeFreesTheSeatAndReclaimsTheBox(t *testing.T) {
	t.Parallel()
	for name, cause := range map[string]string{
		"after acting":    "the reviewer's provider went away",
		"after panicking": "panic: assignment to entry in nil map",
	} {
		t.Run(name, func(t *testing.T) {
			rig := newCoordRig(t)
			run := rig.launch("t1")
			if err := rig.coordinator.OnStarted(t.Context(), types.ExecutorLaunched{
				AgentHandle: "swe", TurnID: "t1",
			}); err != nil {
				t.Fatalf("OnStarted: %v", err)
			}
			rig.runner.Finish(Result{Success: true, Text: "done"})
			rig.resumer.err = fmt.Errorf("%w: %s", ErrResumeAbandoned, cause)

			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			if rig.coordinator.SeatHeldBySandbox("swe") {
				t.Fatal("the seat stayed parked on a run whose turn is over, so it " +
					"requeues every delivery until the process restarts")
			}
			rig.finished("t1")
			if killed := rig.provider.KilledIDs(); len(killed) != 1 || killed[0] != run.SandboxID {
				t.Fatalf("killed %v, want the finished run's box reclaimed", killed)
			}
		})
	}
}

// AND NEITHER SETTLE IS SILENT WHEN THE RECORD CANNOT BE READ.
//
// Both tails above read the row back before settling it, to learn which box to
// reclaim — and answered an unreadable read by returning, which leaves the run
// exactly where the two cases above spend their whole argument not leaving it:
// [StatusResumed], where no poll looks, no redelivery can re-claim, no answer
// matches and no reaper expires. The box stays paused and held until the
// seat happens to change hands, and on a node that keeps its seat that is for
// ever.
//
// Driven for BOTH tails from one table, because the defect was one shape
// written twice and a case covering one of them is how the second survived.
func TestASettleWhoseRecordCannotBeReadEndsTheRunAnyway(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		resume error
	}{
		{"a resumed turn that finished", nil},
		{"a resumed turn that broke after acting", fmt.Errorf(
			"%w: the reviewer's provider went away", ErrResumeAbandoned)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newCoordRig(t)
			run := rig.launch("t1")
			rig.coordinator.countRun("swe", StatusRunning)
			rig.runner.Finish(Result{Success: true, Text: "done"})
			rig.resumer.err = tc.resume
			// The read that says which box to settle, and nothing else:
			// the claim, the collect and the resume all land.
			rig.unreadOnceResumed()

			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted = %v, want nil: the turn was re-entered, so the "+
					"completion must not come round again", err)
			}
			rig.finished("t1")
			if killed := rig.provider.KilledIDs(); len(killed) != 1 || killed[0] != run.SandboxID {
				t.Errorf("killed %v, want the paused box of a run nothing else will "+
					"ever settle reclaimed", killed)
			}
			if held, awaits := rig.coordinator.SeatRuns("swe"); held || awaits {
				t.Errorf("SeatRuns = held %v / awaiting %v, want neither", held, awaits)
			}
			if got := rig.stoppedTurns(); len(got) != 1 || got[0] != "swe/t1" {
				t.Errorf("reported %v as stopped, want the turn this settle ended", got)
			}
		})
	}
}

// AND IT STILL DOES NOT KILL A RELAUNCHED JOB, which is the one hazard the
// read ever guarded against and the reason the old answer was to do nothing.
//
// The condition moves to the store instead: the ending is licensed for the
// claim alone, and a resumed turn that relaunched its executor has taken
// the row back through launching — so the delete declines, the box the new job
// is running in survives, and the row is left to the paths that end a
// launching run. Doing nothing bought the same protection at the price of
// stranding every run that had NOT relaunched, which is nearly all of them.
func TestAnUnreadableSettleLeavesARelaunchedJobAlone(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.runner.Finish(Result{Success: true, Text: "first pass"})
	var relaunched string
	rig.resumer.during = func(ctx context.Context, r PendingRun) {
		req := launchReq(r.TurnID)
		res, err := rig.launchVia(ctx, rig.manager, req)
		if err != nil {
			t.Errorf("relaunch: %v", err)
		}
		relaunched = res.SandboxID
	}
	rig.unreadOnceResumed()

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if killed := rig.provider.KilledIDs(); len(killed) != 0 {
		t.Fatalf("killed %v out from under the job the resumed turn relaunched", killed)
	}
	got := rig.get("t1")
	if got.Status != StatusLaunching {
		t.Fatalf("status = %q, want the relaunch left where its own turn will take it",
			got.Status)
	}
	if relaunched == "" || got.SandboxID != relaunched {
		t.Fatalf("sandbox_id = %q, want the relaunched job's box %q still named by the row",
			got.SandboxID, relaunched)
	}
}

// The claim snapshots the EXACT prior status, so a run resumed with a recorded
// answer reverts to owing that answer's resume rather than to running — and
// rather than to waiting on its question, which would hand it to the next
// reply.
func TestAFailedResumeRevertsToWhereTheClaimFoundIt(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.ask("t1", whichBranch())
	if err := rig.pending.MarkAwaiting(t.Context(), "t1", questionAt(rig.now)); err != nil {
		t.Fatalf("MarkAwaiting: %v", err)
	}
	rig.resumer.err = errors.New("no seat here")

	disposition, err := rig.coordinator.TryResumeFromAnswer(
		t.Context(), "swe", chatReply(answerOnTheDM, "use main", nil))
	if err != nil || disposition != AnswerConsumed {
		t.Fatalf("disposition = %q, %v, want %q: the answer is recorded on the run "+
			"before the resume is tried, so the delivery is spent whatever the resume "+
			"does", disposition, err, AnswerConsumed)
	}
	got := rig.get("t1")
	if got.Status != StatusAnswered || got.Answer == nil || openedOn(t, got).Text != "use main" {
		t.Fatalf("run = %q with answer %+v, want it back at %q with the answer still on it",
			got.Status, got.Answer, StatusAnswered)
	}
}

// A node with no seat to resume into must send the completion back rather than
// settle the run and tear the box down with the turn inside it, AND give the
// claim back, so the node that does hold the seat can win it.
//
// The resumer is what says so: only the engine knows which seats it holds.
// This used to be a nil resumer instead, for a node that could resume nothing
// at all, and that path returned before the revert below it, stranding the row
// in resumed where no retry could claim it.
func TestANodeThatCannotResumeSaysSoRatherThanSettling(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "done"})
	rig.resumer.err = fmt.Errorf("%w: seat %q is not held on this node",
		ErrResumeElsewhere, "swe")

	payload, ev := rig.completion("t1")
	err := rig.coordinator.OnCompleted(t.Context(), payload, ev)
	if !errors.Is(err, ErrResumeElsewhere) {
		t.Fatalf("OnCompleted = %v, want ErrResumeElsewhere", err)
	}
	if got := rig.get("t1"); got.Status != StatusRunning {
		t.Fatalf("status = %q, want the claim reverted to %q: the NAK'd completion comes back "+
			"to a claim that refuses it, and the suspended conversation is stranded", got.Status, StatusRunning)
	}
	// And the completion, redelivered once this node DOES hold the seat, wins.
	rig.resumer.err = nil
	rig.pastItsWait()
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the redelivery failed: %v", err)
	}
	if got := len(rig.resumer.calls()); got != 1 {
		t.Fatalf("resumed %d times after the redelivery, want 1", got)
	}
}

// A row with nothing to re-enter cannot continue its turn, and the seat must
// not stay parked on it.
//
// No LIVE path produces one — a run holds [StatusLaunching] until its
// conversation is written and a launching run is not claimable — so this
// reaches the state by writing the row directly, bypassing the launch path:
// the guard is the assertion that the launching state does its job.
func TestARunWithNoSuspendedConversationIsFailedAndFreed(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launching("t1")
	if err := rig.pending.SetStatus(t.Context(), "t1", StatusRunning, Fence{}); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}
	rig.coordinator.countRun("swe", StatusRunning)
	rig.runner.Finish(Result{Success: true, Text: "done"})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	rig.finished("t1")
	if rig.coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("the seat stayed parked on a run that can never continue")
	}
	if killed := rig.provider.KilledIDs(); len(killed) != 1 || killed[0] != run.SandboxID {
		t.Fatalf("killed %v, want the orphaned box reclaimed", killed)
	}
}

// ---------------------------------------------------------------------
// the box across a resume
// ---------------------------------------------------------------------

// A RELAUNCH CONTINUES IN THE BOX ITS TURN LEFT. A reviewer that sends the
// work back relaunches the executor on the same work, and the checkout is the
// expensive half of a run: the collect pauses the box rather than tearing it
// down, and the relaunch — the same harness in the same cell — reattaches to it
// rather than provisioning beside it.
//
// THROUGH THE REAL LAUNCH, not a hand-written status flip: a case that set the
// row back to running itself certified a branch no production path reached.
// And the box is asserted to be the SAME box, not merely an unclosed one: a
// relaunch that provisioned a fresh box left this one unclosed too — paused,
// named by nothing once the attach overwrote the row, and reclaimed by nobody.
func TestARelaunchContinuesInTheBoxItsTurnLeft(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")
	box := rig.provider.Box(run.SandboxID)
	var paused bool
	var relaunch LaunchResult
	rig.resumer.during = func(ctx context.Context, r PendingRun) {
		paused = box.Paused()
		res, err := rig.launchVia(ctx, rig.manager, launchReq(r.TurnID))
		if err != nil {
			t.Errorf("relaunch: %v", err)
		}
		relaunch = res
	}
	rig.runner.Finish(Result{Success: true, Text: "first pass"})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if !paused {
		t.Error("the collected box was left running while its turn resumed")
	}
	if !relaunch.Reused || relaunch.SandboxID != run.SandboxID {
		t.Fatalf("relaunch = %+v, want it continued in the turn's box %q", relaunch, run.SandboxID)
	}
	if box.Closed() || box.Paused() {
		t.Fatalf("the box the relaunch runs in is closed=%v paused=%v", box.Closed(), box.Paused())
	}
	if killed := rig.provider.KilledIDs(); len(killed) != 0 {
		t.Fatalf("killed %v mid-turn", killed)
	}
	got := rig.get("t1")
	if got.Status != StatusLaunching || got.SandboxID != run.SandboxID {
		t.Fatalf("row = %s in %q, want the relaunch to own it, in the same box", got.Status, got.SandboxID)
	}
}

// A RELAUNCH WHOSE BOX IS GONE STARTS IN A FRESH ONE — the case the pushed
// branch exists for — and the row moves onto it.
func TestARelaunchWhoseBoxIsGoneStartsInAFreshOne(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")
	var relaunch LaunchResult
	rig.resumer.during = func(ctx context.Context, r PendingRun) {
		rig.provider.Vanish(run.SandboxID, true)
		res, err := rig.launchVia(ctx, rig.manager, launchReq(r.TurnID))
		if err != nil {
			t.Errorf("a relaunch whose box is gone must still run: %v", err)
		}
		relaunch = res
	}
	rig.runner.Finish(Result{Success: true, Text: "first pass"})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if relaunch.Reused || relaunch.SandboxID == "" || relaunch.SandboxID == run.SandboxID {
		t.Fatalf("relaunch = %+v, want a fresh box", relaunch)
	}
	// RECLAIMED AS WELL AS REPLACED: a reattach that failed for a moment
	// names a box that may still exist, and nothing would name it again.
	if killed := rig.provider.KilledIDs(); !slices.Contains(killed, run.SandboxID) {
		t.Fatalf("killed %v, want the unreachable box %q reclaimed before it was replaced",
			killed, run.SandboxID)
	}
	if got := rig.get("t1"); got.SandboxID != relaunch.SandboxID {
		t.Fatalf("row names %q, want the fresh box %q", got.SandboxID, relaunch.SandboxID)
	}
}

// A RELAUNCH DOES NOT CONTINUE IN A BOX AT ITS BOUND. A box's checkouts are as
// old as the box, and every job continued in it is a fresh launch with a fresh
// credential, so send-backs and answered parks could keep one checkout pushing
// for as long as the turn lasts — past the two weeks Gitlet keeps a
// deleted seat branch's engine commits, after which such a push is refused as
// a forgery ([KeptBoxMaxAge]). Past the bound the box is reclaimed and the job
// starts in a fresh one, from the pushed branch, dated anew.
func TestARelaunchOfABoxPastItsKeptAgeStartsFresh(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")
	rig.now = rig.now.Add(KeptBoxMaxAge)
	var relaunch LaunchResult
	rig.resumer.during = func(ctx context.Context, r PendingRun) {
		res, err := rig.launchVia(ctx, rig.manager, launchReq(r.TurnID))
		if err != nil {
			t.Errorf("a relaunch whose box is too old must still run: %v", err)
		}
		relaunch = res
	}
	rig.runner.Finish(Result{Success: true, Text: "first pass"})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if relaunch.Reused || relaunch.SandboxID == "" || relaunch.SandboxID == run.SandboxID {
		t.Fatalf("relaunch = %+v, want a fresh box in place of the aged %q", relaunch, run.SandboxID)
	}
	if killed := rig.provider.KilledIDs(); !slices.Contains(killed, run.SandboxID) {
		t.Fatalf("killed %v, want the aged box %q reclaimed before it was replaced",
			killed, run.SandboxID)
	}
	got := rig.get("t1")
	if got.SandboxID != relaunch.SandboxID || !got.BoxSince.Shown().Equal(rig.now) {
		t.Fatalf("row names %q dated %v, want the fresh box %q dated %v",
			got.SandboxID, got.BoxSince, relaunch.SandboxID, rig.now)
	}
}

// A KEPT BOX IS DATED FROM ITS FIRST LAUNCH, NOT ITS LATEST. A job continued
// in the turn's box attaches it again, and a box re-dated by each of those
// would never reach [KeptBoxMaxAge]: one a second short of it is continued
// in, and its date stays the one its first launch's write stamped.
func TestAKeptBoxIsDatedFromItsFirstLaunch(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")
	first := rig.now
	rig.now = first.Add(KeptBoxMaxAge - time.Second)
	var relaunch LaunchResult
	rig.resumer.during = func(ctx context.Context, r PendingRun) {
		res, err := rig.launchVia(ctx, rig.manager, launchReq(r.TurnID))
		if err != nil {
			t.Errorf("relaunch: %v", err)
		}
		relaunch = res
	}
	rig.runner.Finish(Result{Success: true, Text: "first pass"})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if !relaunch.Reused || relaunch.SandboxID != run.SandboxID {
		t.Fatalf("relaunch = %+v, want it continued in the turn's box %q, short of its bound",
			relaunch, run.SandboxID)
	}
	if got := rig.get("t1"); !got.BoxSince.Shown().Equal(first) {
		t.Fatalf("the continued box is dated %v, want its first launch's %v", got.BoxSince, first)
	}
}

// A NODE A DAY OFF JUDGES A BOX'S AGE ON THE RUNS BUCKET'S CLOCK: the box is
// dated by that bucket's stamp, so a node a day ahead still continues in a box
// an hour short of [KeptBoxMaxAge] there, and one a day behind starts fresh
// past a box at the bound there.
//
// Mutation: judge the age on this node's clock, and both go the other way.
func TestANodeADayOffJudgesABoxsAgeOnTheRunsBucketsClock(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		age   time.Duration
		off   time.Duration
		fresh bool
	}{
		{"a day ahead, an hour short of the bound", KeptBoxMaxAge - time.Hour, -24 * time.Hour, false},
		{"a day behind, at the bound", KeptBoxMaxAge, 24 * time.Hour, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			run := rig.launch("t1")
			dated := rig.get("t1").BoxSince
			rig.now = rig.now.Add(c.age - c.off)
			rig.runsOff = c.off
			var relaunch LaunchResult
			rig.resumer.during = func(ctx context.Context, r PendingRun) {
				res, err := rig.launchVia(ctx, rig.manager, launchReq(r.TurnID))
				if err != nil {
					t.Errorf("relaunch: %v", err)
				}
				relaunch = res
			}
			rig.runner.Finish(Result{Success: true, Text: "first pass"})
			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			if fresh := !relaunch.Reused || relaunch.SandboxID != run.SandboxID; fresh != c.fresh {
				t.Fatalf("relaunch = %+v of the box %q dated %v, want fresh %v", relaunch, run.SandboxID,
					dated, c.fresh)
			}
		})
	}
}

// A RELAUNCH ON ANOTHER HARNESS RECLAIMS THE BOX IT LEAVES. Launch-time fallback
// picks a member at every launch, so a turn's next job can run another harness
// than its last — which the box was installed for and no other harness can run in.
// The attach overwrites the row's reference, so a box the relaunch walked
// away from was named by nothing: no settle, no reaper would ever reclaim it.
func TestARelaunchOnAnotherHarnessReclaimsTheBoxItLeaves(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	opencode := NewFakeRunner("opencode")
	m, err := NewManager(ManagerOptions{
		Providers: map[Placement]Provider{Direct: rig.provider},
		Runners:   map[string]Runner{"claude-code": rig.runner, "opencode": opencode},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	rig.coordinator.SetManager(m)
	run := rig.launch("t1")
	var relaunch LaunchResult
	rig.resumer.during = func(ctx context.Context, r PendingRun) {
		req := launchReq(r.TurnID)
		req.Spec.Harness = "opencode"
		res, err := rig.launchVia(ctx, m, req)
		if err != nil {
			t.Errorf("relaunch: %v", err)
		}
		relaunch = res
	}
	rig.runner.Finish(Result{Success: true, Text: "first pass"})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if relaunch.Reused || relaunch.SandboxID == run.SandboxID {
		t.Fatalf("relaunch = %+v, want a fresh box for the other harness", relaunch)
	}
	if killed := rig.provider.KilledIDs(); !slices.Contains(killed, run.SandboxID) {
		t.Fatalf("killed %v, want the claude-code box %q reclaimed as the opencode job "+
			"took a box of its own", killed, run.SandboxID)
	}
	if len(opencode.Started()) != 1 {
		t.Fatalf("the opencode runner started %d jobs, want the relaunch", len(opencode.Started()))
	}
	got := rig.get("t1")
	if got.SandboxID != relaunch.SandboxID || got.Harness != "opencode" {
		t.Fatalf("row = box %q on %q, want the relaunch's box %q on opencode",
			got.SandboxID, got.Harness, relaunch.SandboxID)
	}
}

// A RELAUNCH INTO ANOTHER CELL MOVES THE ROW WITH IT, and reclaims the box it
// leaves through the cell that holds it. A fallback onto a member with a
// run_in of its own moves the run between backends, and every reader reaches
// the box through the row's cell: a row that took the new box and kept the old
// cell was polled, collected and killed through a backend that answers "gone"
// for a box it never made — the run was lost as a failed collection and its
// box never reclaimed.
func TestARelaunchIntoAnotherCellMovesTheRowWithIt(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	container := NewFakeProvider()
	m, err := NewManager(ManagerOptions{
		Providers: map[Placement]Provider{Direct: rig.provider, Container: container},
		Runners:   map[string]Runner{"claude-code": rig.runner},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	rig.coordinator.SetManager(m)
	first, err := rig.launchVia(t.Context(), m, func() LaunchRequest {
		req := launchReq("t1")
		req.Spec.Placement = Direct
		return req
	}())
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	rig.suspend("t1")
	var relaunch LaunchResult
	rig.resumer.during = func(ctx context.Context, r PendingRun) {
		req := launchReq(r.TurnID)
		req.Spec.Placement = Container
		res, err := rig.launchVia(ctx, m, req)
		if err != nil {
			t.Errorf("relaunch: %v", err)
		}
		relaunch = res
		rig.suspendIn(ctx, r.TurnID)
	}
	rig.runner.Finish(Result{Success: true, Text: "first pass"})
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}

	if killed := rig.provider.KilledIDs(); !slices.Contains(killed, first.SandboxID) {
		t.Fatalf("the direct cell killed %v, want the first job's box %q reclaimed there",
			killed, first.SandboxID)
	}
	if container.Box(relaunch.SandboxID) == nil {
		t.Fatalf("the relaunch's box %q is not on the container cell", relaunch.SandboxID)
	}
	got := rig.get("t1")
	if got.Placement != string(Container) || got.SandboxID != relaunch.SandboxID {
		t.Fatalf("row = box %q in %q, want the relaunch's box %q in container",
			got.SandboxID, got.Placement, relaunch.SandboxID)
	}

	// AND THE NEXT COLLECTION REACHES IT, through the cell the row now names:
	// the relaunched job's completion resumes its turn with what it reported.
	rig.resumer.during = nil
	rig.runner.Finish(Result{Success: true, Text: "second pass"})
	payload, ev = rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted (relaunch): %v", err)
	}
	calls := rig.resumer.calls()
	if len(calls) != 2 || !calls[1].Success || !strings.Contains(calls[1].Answer, "second pass") {
		t.Fatalf("resumes = %+v, want the relaunched job collected through the container cell", calls)
	}
}

// THE LAUNCH WINDOW. An executor's job can finish between the launch starting
// it and the turn writing the conversation a resume re-enters — a few
// milliseconds on an idle host, hundreds on a loaded one, and every trivial
// run is a candidate. Claiming there hands the coordinator a run it cannot
// resume, and its only honest answer to that is to fail the turn: the agent's
// whole in-progress turn destroyed by a job that was too quick.
func TestACompletionInTheLaunchWindowLeavesTheTurnAlone(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launching("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.runner.Finish(Result{Success: true, Text: "done before the turn unwound"})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}

	if calls := rig.resumer.calls(); len(calls) != 0 {
		t.Fatalf("resumed %d times from a run with no conversation to resume", len(calls))
	}
	got := rig.get("t1")
	if got.Status != StatusLaunching {
		t.Fatalf("status = %q, want the launch left untouched", got.Status)
	}
	if killed := rig.provider.KilledIDs(); len(killed) != 0 {
		t.Fatalf("killed %v out from under a turn that is still suspending", killed)
	}
	if !rig.coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("the seat was freed while its run was still launching")
	}

	// And the turn then suspends normally: the next completion resumes it,
	// which is the whole point of leaving it alone.
	rig.suspend("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted after the suspend: %v", err)
	}
	if calls := rig.resumer.calls(); len(calls) != 1 {
		t.Fatalf("resumed %d times after the suspend landed, want 1", len(calls))
	}
	rig.finished("t1")
	if killed := rig.provider.KilledIDs(); len(killed) != 1 || killed[0] != run.SandboxID {
		t.Fatalf("killed %v, want the box reclaimed once the turn was done", killed)
	}
}

// A destroyed turn must be as loud as a question. settleFailed marked the row,
// killed the box and freed the seat — and published nothing, so all three ways
// of reaching it presented to the seat, the dashboard and the requester as an
// identical silence. The first symptom was a wait that never ended.
func TestALostRunIsAnnouncedWithTheReasonItWasLost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		derail func(*coordRig)
		want   string
	}{
		{"the box cannot be read back", func(r *coordRig) {
			r.runner.CollectErr = errBoxGoneMidRead
		}, types.ExecutorFailureCollect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newCoordRig(t)
			rig.launch("t1")
			rig.runner.Finish(Result{Success: true})
			tc.derail(rig)
			before := rig.queue.count()

			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}

			failed := rig.failures()
			if len(failed) != 1 {
				t.Fatalf("published %d failure events for a destroyed turn (queue grew by %d)",
					len(failed), rig.queue.count()-before)
			}
			if failed[0].Reason != tc.want {
				t.Fatalf("reason = %q, want %q", failed[0].Reason, tc.want)
			}
			if failed[0].TurnID != "t1" || failed[0].AgentHandle != "swe" {
				t.Fatalf("the announcement does not name the run: %+v", failed[0])
			}
			if failed[0].Detail == "" {
				t.Fatal("the announcement says what failed but not what it means")
			}
			// Both copies: the board reads the events topic, and the node
			// running the turn reads the seat's control topic.
			topicsSeen := rig.queue.topics()
			for _, want := range []string{
				topics.Event(types.ExecutorFailed{}.EventType()),
				sweControl(),
			} {
				if !slices.Contains(topicsSeen, want) {
					t.Fatalf("the failure did not reach %q; published to %v", want, topicsSeen)
				}
			}
		})
	}
}

// AND SO IS EVERY OTHER WAY A RUN STOPS.
//
// A settle ends a turn still SUSPENDED into its run, so nothing above this
// package learns the agent stopped unless [CoordinatorOptions.Stopped] says so.
//
// EVERY ENDING, NOT EVERY ENDING SOMEBODY ENUMERATED: the report is made by
// [Coordinator.endRecord], the one place a run's record is deleted, so the cases
// below are evidence, not the rule; a retirement, which ends runs without
// [Coordinator.finish], is one. So is a run whose turn came back and ended its
// own hold: "this run is over" is TRUE there, and a gate would second-guess it.
func TestEveryWayARunStopsReportsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		drive func(*testing.T, *coordRig)
		want  []string
	}{
		{"a collect that could not read the box back", func(t *testing.T, rig *coordRig) {
			rig.launch("t1")
			rig.coordinator.countRun("swe", StatusRunning)
			rig.runner.Finish(Result{Success: true})
			rig.runner.CollectErr = errBoxGoneMidRead
			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
		}, []string{"swe/t1"}},
		{"a row carrying no suspended conversation", func(t *testing.T, rig *coordRig) {
			rig.launching("t1")
			if err := rig.pending.SetStatus(t.Context(), "t1", StatusRunning, Fence{}); err != nil {
				t.Fatalf("SetStatus: %v", err)
			}
			rig.coordinator.countRun("swe", StatusRunning)
			rig.runner.Finish(Result{Success: true, Text: "done"})
			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
		}, []string{"swe/t1"}},
		{"a suspension the engine could not record", func(t *testing.T, rig *coordRig) {
			rig.launching("t1")
			if _, err := rig.coordinator.FailRun(t.Context(), "swe", "t1", rig.get("t1").LaunchID, Fence{}, time.Time{},
				types.ExecutorFailureSuspensionUnrecorded,
				"the suspended conversation could not be written"); err != nil {
				t.Fatalf("FailRun: %v", err)
			}
			// REPORTED HERE TOO, although the suspending frame is still
			// on the stack and clears its own indicator off this same
			// settle. One rule for every settle rather than a branch for
			// the one caller that happens to have another way of
			// knowing: the release is idempotent, and a gate here would
			// be a second answer to "did this turn stop".
		}, []string{"swe/t1"}},
		{"a park whose question could not be written", func(t *testing.T, rig *coordRig) {
			rig.launch("t1")
			rig.coordinator.countRun("swe", StatusRunning)
			// Neither write lands: the question, and then the claim the
			// completion would have been retried from. Nothing will ever
			// pick the run up, so the stop is real and this is the one
			// path that reports it through a settle it chose itself.
			rig.coordinator.pending = &refusingStore{
				inner: rig.pending, refuse: []string{"MarkAwaiting", "ReleaseClaim"},
			}
			rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?")})
			rig.runner.Finish(Result{})
			payload, ev := rig.completion("t1")
			// WHAT IT RETURNS IS ASSERTED WHERE IT MEANS SOMETHING —
			// [TestAParkThatCouldNotBeWrittenIsRetriedOrEnded] — because
			// here the only question is whether the stop was reported,
			// and failing on the error would mask that answer.
			_ = rig.coordinator.OnCompleted(t.Context(), payload, ev)
		}, []string{"swe/t1"}},
		{"a resume whose claim could not be given back", func(t *testing.T, rig *coordRig) {
			rig.launch("t1")
			rig.coordinator.countRun("swe", StatusRunning)
			rig.coordinator.pending = &refusingStore{
				inner: rig.pending, refuse: []string{"ReleaseClaim"},
			}
			rig.resumer.err = errors.New("the node lost the seat mid-resume")
			rig.runner.Finish(Result{Success: true, Text: "done"})
			payload, ev := rig.completion("t1")
			// As above: the return is this path's own test's business.
			_ = rig.coordinator.OnCompleted(t.Context(), payload, ev)
		}, []string{"swe/t1"}},
		{"a run that parked on a question", func(t *testing.T, rig *coordRig) {
			rig.launch("t1")
			rig.coordinator.countRun("swe", StatusRunning)
			rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?")})
			rig.runner.Finish(Result{})
			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
		}, []string{"swe/t1"}},
		{"a completion that resumed its turn and ended it", func(t *testing.T, rig *coordRig) {
			rig.launch("t1")
			rig.coordinator.countRun("swe", StatusRunning)
			rig.runner.Finish(Result{Success: true, Text: "done"})
			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
		}, []string{"swe/t1"}},
		{"a run ended because its seat left the company", func(t *testing.T, rig *coordRig) {
			rig.launch("t1")
			rig.coordinator.countRun("swe", StatusRunning)
			// The retirement does not go through the settle every other
			// path uses — it keeps the record of a box it could not
			// reclaim — so it is the ending most likely to be forgotten,
			// and it was: the contract's own doc named two reporting
			// sites and this was the third.
			if _, err := rig.coordinator.RetireSeat(t.Context(), sweSeat(), "swe", "retirement:1", 12); err != nil {
				t.Fatalf("RetireSeat: %v", err)
			}
		}, []string{"swe/t1"}},
		{"an ending whose record could not be deleted", func(t *testing.T, rig *coordRig) {
			rig.launch("t1")
			rig.coordinator.countRun("swe", StatusRunning)
			rig.coordinator.pending = &refusingStore{
				inner: rig.pending, refuse: []string{"Finish"},
			}
			// A delete that errored MAY have landed, and nothing here
			// can tell. The retirement retries on its next tick, where a
			// second report finds nothing left to drop — while staying
			// quiet is the indicator standing over an agent that stopped.
			_, _ = rig.coordinator.RetireSeat(t.Context(), sweSeat(), "swe", "retirement:1", 12)
		}, []string{"swe/t1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newCoordRig(t)
			tc.drive(t, rig)
			if got := rig.stoppedTurns(); !slices.Equal(got, tc.want) {
				t.Errorf("reported %v as stopped, want %v", got, tc.want)
			}
		})
	}
}

// A PARK THAT COULD NOT BE WRITTEN IS A RETRY OR AN ENDING, NEVER A SILENCE.
//
// The run arrives claimed, and a claim promises a tail will run:
//   - THE CLAIM GOES BACK, so the completion comes round again; nothing stopped,
//     so nothing is reported and the indicator is CORRECT to stay up. The error
//     goes to the caller so the delivery retries.
//   - THE CLAIM CANNOT GO BACK, and then nothing retries: a row left in
//     [StatusResumed] is polled, claimed, matched or expired by nothing. So the
//     run is ENDED and the stop reported; that turn is never coming back.
//
// AND THE SEAT'S COUNTS FOLLOW THE ROW: moved before the write, an unrecorded
// question left the seat free, so a reply ran as an unrelated turn.
func TestAParkThatCouldNotBeWrittenIsRetriedOrEnded(t *testing.T) {
	t.Parallel()
	asks := whichBranch()

	t.Run("the claim goes back", func(t *testing.T) {
		rig := newCoordRig(t)
		run := rig.launch("t1")
		rig.coordinator.countRun("swe", StatusRunning)
		rig.coordinator.pending = &refusingStore{
			inner: rig.pending, refuse: []string{"MarkAwaiting"},
		}
		rig.ask("t1", asks)
		rig.runner.Finish(Result{})

		payload, ev := rig.completion("t1")
		if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err == nil {
			t.Fatal("OnCompleted = nil, want the park's error so the completion comes back")
		}
		if got := rig.get("t1"); got.Status != StatusRunning {
			t.Errorf("the row is %q, want %q: nothing polls or re-claims a row left in the claim",
				got.Status, StatusRunning)
		}
		if got := rig.stoppedTurns(); len(got) != 0 {
			t.Errorf("reported %v as stopped, want nothing: the box is still there and the "+
				"completion is retried, so the suspended turn's indicator is honest", got)
		}
		// COUNTED AS IT IS FILED. The row went back to running, which is a
		// seat HELD — where a delivery is offered to the answer match and
		// then requeued — and never a free seat with a question open on it,
		// which is a delivery consumed as an unrelated turn.
		held, awaits := rig.coordinator.SeatRuns("swe")
		if !held || awaits {
			t.Errorf("SeatRuns = held %v / awaiting %v, want the seat still held on a "+
				"run that is not parked", held, awaits)
		}
		// AND THE RETRY REALLY DOES COME ROUND, which is the whole
		// justification for keeping the indicator up: the poll fires the
		// completion again, the paused box is collected a second time and
		// the park lands.
		rig.coordinator.pending = rig.pending
		if fired := rig.tick(); fired != 1 {
			t.Fatalf("the poll fired %d completions for the reverted run, want 1", fired)
		}
		payload, ev = rig.completion("t1")
		if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
			t.Fatalf("the retried completion: %v", err)
		}
		if got := rig.get("t1"); got.Status != StatusAwaiting || got.Question != asks.Question {
			t.Errorf("after the retry the row is %q / %q, want the question parked",
				got.Status, got.Question)
		}
		if got := rig.stoppedTurns(); len(got) != 1 || got[0] != "swe/t1" {
			t.Errorf("the retried park reported %v, want the stop it did not report first "+
				"time round", got)
		}
		if killed := rig.provider.KilledIDs(); len(killed) != 0 {
			t.Errorf("killed %v; a run that is coming back keeps its box %q",
				killed, run.SandboxID)
		}
	})

	t.Run("the claim cannot go back", func(t *testing.T) {
		rig := newCoordRig(t)
		run := rig.launch("t1")
		rig.coordinator.countRun("swe", StatusRunning)
		rig.coordinator.pending = &refusingStore{
			inner: rig.pending, refuse: []string{"MarkAwaiting", "ReleaseClaim"},
		}
		rig.ask("t1", asks)
		rig.runner.Finish(Result{})

		payload, ev := rig.completion("t1")
		if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
			t.Fatalf("OnCompleted = %v, want nil: the run is settled, so there is nothing "+
				"for a redelivery to claim", err)
		}
		rig.finished("t1")
		if killed := rig.provider.KilledIDs(); len(killed) != 1 || killed[0] != run.SandboxID {
			t.Errorf("killed %v, want the box of the run that can never resume reclaimed", killed)
		}
		if got := rig.stoppedTurns(); len(got) != 1 || got[0] != "swe/t1" {
			t.Errorf("reported %v as stopped, want the turn nothing will ever resume", got)
		}
		failed := rig.failures()
		if len(failed) != 1 || failed[0].Reason != types.ExecutorFailureClaimStranded {
			t.Fatalf("announced %+v, want one %q: a lost turn cannot be quieter than the "+
				"question it was about to ask", failed, types.ExecutorFailureClaimStranded)
		}
		if held, awaits := rig.coordinator.SeatRuns("swe"); held || awaits {
			t.Errorf("SeatRuns = held %v / awaiting %v, want neither on a seat whose only "+
				"run is over", held, awaits)
		}
	})
}

// AND A RUN THIS CALL DID NOT END REPORTS NOTHING, on the gate the failure
// announcement takes.
//
// A run a newer lease owns, or one somebody else settled between the claim and
// this settle, is that party's to end and to explain — and its holds are that
// party's to drop. Reporting it here would tell a node that is still running
// the turn that its turn is over.
func TestASettleSomebodyElseEndedReportsNoStop(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	var stopped []string
	coordinator, err := NewCoordinator(CoordinatorOptions{
		Fleet:    fleetOf(nil),
		Pushes:   &pushSpy{},
		Answers:  rigAnswers(),
		Lease:    leased(rigLease),
		Audience: &audienceSpy{},
		Queue:    rig.queue, Pending: endedFirst{rig.pending},
		Manager: rig.manager, Resume: rig.resumer,
		Stopped: func(_ context.Context, handle, turnID string) {
			stopped = append(stopped, handle+"/"+turnID)
		},
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	coordinator.countRun("swe", StatusRunning)
	rig.runner.Finish(Result{Success: true})
	rig.runner.CollectErr = errBoxGoneMidRead

	payload, ev := rig.completion("t1")
	if err := coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	rig.finished("t1")
	if len(stopped) != 0 {
		t.Errorf("reported %v as stopped for a run somebody else had already ended", stopped)
	}
}

// The recovery pass reaps a tail its previous owner abandoned, and that is a
// turn lost too — the seat's new owner is about to open its mailbox.
func TestAReapedAbandonedTailIsAnnounced(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launching("t1")

	if err := rig.recoverSeat(t.Context(), "node-2", 7); err != nil {
		t.Fatalf("RecoverSeat: %v", err)
	}
	failed := rig.failures()
	if len(failed) != 1 || failed[0].Reason != types.ExecutorFailureAbandoned {
		t.Fatalf("failures = %+v, want one %q", failed, types.ExecutorFailureAbandoned)
	}
}

// A launch that never got to write its conversation is an unresumable tail
// holding a box, exactly like a claimed one whose engine died mid-resume.
// Nothing else will ever look at that row, and taking the seat's lease is what
// proves no live process is still driving it.
func TestSeatRecoveryReapsALaunchNobodyFinished(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launching("t1")

	if err := rig.recoverSeat(t.Context(), "node-2", 7); err != nil {
		t.Fatalf("RecoverSeat: %v", err)
	}
	rig.finished("t1")
	if killed := rig.provider.KilledIDs(); len(killed) != 1 || killed[0] != run.SandboxID {
		t.Fatalf("killed %v, want the abandoned launch's box reclaimed", killed)
	}
	if rig.coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("the new owner took the seat parked on a run nothing can finish")
	}
}

func TestAFinishedTurnTearsTheBoxDown(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "done"})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if killed := rig.provider.KilledIDs(); len(killed) != 1 || killed[0] != run.SandboxID {
		t.Fatalf("killed %v, want [%s]", killed, run.SandboxID)
	}
	rig.finished("t1")
}

// A collect whose box is gone means the job is over regardless: the seat must
// not be left parked on a run that finished.
func TestAFailedCollectStillFreesTheSeat(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.runner.Finish(Result{Success: true})
	rig.runner.CollectErr = errBoxGoneMidRead

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if rig.coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("the seat stayed parked after a failed collect")
	}
	rig.finished("t1")
}

// A run somebody else ended between the claim and the settle (a new owner's
// recovery, a retirement) was announced by that party, for the reason it was
// really lost. The seat is still freed here, and the loss is not announced a
// second time under a reason it did not end for.
func TestASettleSomebodyElseEndedIsNotAnnouncedTwice(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	coordinator, err := NewCoordinator(CoordinatorOptions{
		Fleet:    fleetOf(nil),
		Pushes:   &pushSpy{},
		Answers:  rigAnswers(),
		Lease:    leased(rigLease),
		Audience: &audienceSpy{},
		Queue:    rig.queue, Pending: endedFirst{rig.pending}, Manager: rig.manager, Resume: rig.resumer,
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	coordinator.countRun("swe", StatusRunning)
	rig.runner.Finish(Result{Success: true})
	rig.runner.CollectErr = errBoxGoneMidRead

	payload, ev := rig.completion("t1")
	if err := coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("the seat stayed parked on a run that is over")
	}
	rig.finished("t1")
	if failed := rig.failures(); len(failed) != 0 {
		t.Fatalf("announced %+v for a run somebody else had already ended", failed)
	}
}

// endedFirst is a store where another party always ends a run — decides its
// ending, finishes it and deletes the record — a moment before this caller
// decides one.
type endedFirst struct{ PendingStore }

func (s endedFirst) DecideEnding(ctx context.Context, turnID string, d Decision,
) (PendingRun, bool, error) {
	other := d
	other.Reason, other.Detail = "", ""
	decided, ok, err := s.PendingStore.DecideEnding(ctx, turnID, other)
	if err != nil {
		return PendingRun{}, false, err
	}
	if ok {
		if _, _, err := s.PendingStore.Finish(ctx, turnID, decided.Ending.ID); err != nil {
			return PendingRun{}, false, err
		}
	}
	return s.PendingStore.DecideEnding(ctx, turnID, d)
}

// ---------------------------------------------------------------------
// a claim names the job it is for
// ---------------------------------------------------------------------

// questions is every clarification the coordinator announced.
func (r *coordRig) questions() []types.ExecutorAsked {
	r.queue.mu.Lock()
	defer r.queue.mu.Unlock()
	var out []types.ExecutorAsked
	for _, p := range r.queue.published {
		if ask, ok := p.event.Data.(*types.ExecutorAsked); ok {
			out = append(out, *ask)
		}
	}
	return out
}

// failPublishes makes every later publish fail, nil to let them through.
func (r *coordRig) failPublishes(err error) {
	r.queue.mu.Lock()
	defer r.queue.mu.Unlock()
	r.queue.err = err
}

// A COMPLETION THAT OUTLIVED ITS JOB. A failed resume leaves two completions in
// flight for one job, the NAK'd delivery and the waiter's next announcement of
// it, and the retry that wins resumes the turn, which may relaunch its
// executor. The other then arrived at a row holding the NEXT job,
// still running, and claimed it: it collected a half-written result, resumed
// the turn on it and tore the new job's box down.
func TestAStaleCompletionDoesNotClaimTheNextRun(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.resumer.during = func(ctx context.Context, r PendingRun) {
		req := launchReq(r.TurnID)
		if _, err := rig.launchVia(ctx, rig.manager, req); err != nil {
			t.Errorf("relaunch: %v", err)
		}
	}
	rig.runner.Finish(Result{Success: true, Text: "first pass", InputTokens: 500})
	stale, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), stale, ev); err != nil {
		t.Fatalf("the first run's completion: %v", err)
	}
	rig.suspend("t1")
	next := rig.get("t1")

	if err := rig.coordinator.OnCompleted(t.Context(), stale, ev); err != nil {
		t.Fatalf("the stale completion: %v", err)
	}
	if got := len(rig.resumer.calls()); got != 1 {
		t.Fatalf("resumed %d times, want only the first run's completion to resume", got)
	}
	if got := rig.get("t1"); got.Status != StatusRunning || got.LaunchID != next.LaunchID {
		t.Fatalf("row = %s/%s, want the second run still running", got.Status, got.LaunchID)
	}
	if killed := rig.provider.KilledIDs(); len(killed) != 0 {
		t.Fatalf("killed %v under a job that was still running", killed)
	}
	if got := rig.accountant.total(); got != 500 {
		t.Fatalf("charged %d, want only the first run's 500", got)
	}
}

// THE SETTLE IS THE CLAIM'S TOO. A resumed turn that relaunched its executor
// returns only once its frame has unwound, and the new job can finish, be
// claimed by its own completion and park on a question of its own inside that
// window. The settle read the row back, saw a status that was neither running
// nor launching, and tore down the paused box holding that question's
// checkout, then marked the run done under the question.
func TestASettleLeavesTheNextJobItsOwnTail(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.resumer.during = func(ctx context.Context, r PendingRun) {
		req := launchReq(r.TurnID)
		if _, err := rig.launchVia(ctx, rig.manager, req); err != nil {
			t.Errorf("relaunch: %v", err)
		}
		if suspended, err := rig.pending.MarkSuspended(ctx, r.TurnID, Suspension{Launch: heldJob(ctx, t, rig.pending, r.TurnID),
			State: json.RawMessage(
				`{"version":4,"iteration":1}`)}); err != nil || !suspended {
			t.Errorf("the relaunch's suspension: suspended=%v err=%v", suspended, err)
		}
		// ASKED UNDER THE RESUME'S OWN CONTEXT, as the relaunched job's
		// question is recorded while the resume holds the run.
		asking, _, err := rig.pending.Get(ctx, r.TurnID)
		if err != nil {
			t.Errorf("Get: %v", err)
		}
		if got, err := rig.pending.RecordAsk(ctx, r.TurnID, asking.LaunchID,
			Ask{Question: "which file?", To: AskToRequester, Decision: choosing("which file?")}); err != nil || got != AskRecorded {
			t.Errorf("the relaunch's ask: %q, %v", got, err)
		}
		rig.runner.Finish(Result{})
		next, _, err := rig.pending.Get(ctx, r.TurnID)
		if err != nil {
			t.Errorf("Get: %v", err)
		}
		completion := types.ExecutorFinished{
			AgentHandle: next.AgentHandle, TurnID: next.TurnID, LaunchID: next.LaunchID,
			SandboxID: next.SandboxID, Harness: next.Harness,
		}
		if err := rig.coordinator.OnCompleted(ctx, completion, events.New(completion, events.TraceContext{})); err != nil {
			t.Errorf("the next job's completion: %v", err)
		}
	}
	rig.runner.Finish(Result{Success: true, Text: "first pass"})
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the first job's completion: %v", err)
	}

	got := rig.get("t1")
	if got.Status != StatusAwaiting || got.Question != "which file?" {
		t.Fatalf("row = %s %q, want the next job waiting on its question", got.Status, got.Question)
	}
	if killed := rig.provider.KilledIDs(); len(killed) != 0 {
		t.Fatalf("killed %v under a question still waiting for its answer", killed)
	}
}

// A RELAUNCH THAT NEVER STARTED LEAVES NO BOX BEHIND. It could neither
// continue in the previous job's box — the reattach failed — nor get a fresh
// one, and the previous job's box is reclaimed all the same: the row named it,
// and once the relaunch gives the row up nothing else will — a paused box has
// no provider-side expiry, and the pause reaper only looks at runs waiting on
// a person.
func TestAFailedRelaunchLeavesNoBoxBehind(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")
	rig.resumer.during = func(ctx context.Context, r PendingRun) {
		rig.provider.Vanish(run.SandboxID, true)
		rig.provider.CreateErr = errors.New("no capacity")
		defer func() {
			rig.provider.Vanish(run.SandboxID, false)
			rig.provider.CreateErr = nil
		}()
		if _, err := rig.launchVia(ctx, rig.manager, launchReq(r.TurnID)); err == nil {
			t.Error("the relaunch got a box the fixture refuses")
		}
	}
	rig.runner.Finish(Result{Success: true, Text: "first pass"})
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if killed := rig.provider.KilledIDs(); !slices.Contains(killed, run.SandboxID) {
		t.Fatalf("killed %v, want the paused box %q the failed relaunch left named", killed, run.SandboxID)
	}
	rig.finished("t1")
}

// THE WAITER'S OWN SIGNAL IS ONE THE COORDINATOR CLAIMS. Every other case
// here hands the coordinator a completion built from the row; this one takes
// the one the poll published, so the two cannot disagree about what names a
// job without a test noticing that every run would then wait forever.
func TestTheWaitersCompletionIsClaimed(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "done"})
	if fired := rig.tick(); fired != 1 {
		t.Fatalf("fired %d completions, want 1", fired)
	}

	rig.queue.mu.Lock()
	var control *events.Event
	for _, p := range rig.queue.published {
		if p.topic == sweControl() {
			control = p.event
		}
	}
	rig.queue.mu.Unlock()
	if control == nil {
		t.Fatal("the completion never reached the seat's control topic")
	}
	if err := rig.coordinator.OnEvent(t.Context(), control); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	if got := len(rig.resumer.calls()); got != 1 {
		t.Fatalf("resumed %d times from the waiter's completion, want 1", got)
	}
}

// A DUPLICATE COMPLETION OF A PARKED RUN. The row is waiting on a person, and
// only their answer may take it; a completion that could claim it too
// reconnected to the paused box, collected the same result and asked the same
// question a second time.
func TestADuplicateCompletionDoesNotAskAParkedQuestionAgain(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?")})
	rig.runner.Finish(Result{})

	payload, ev := rig.completion("t1")
	for range 2 {
		if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
			t.Fatalf("OnCompleted: %v", err)
		}
	}
	if got := len(rig.questions()); got != 1 {
		t.Fatalf("the question was asked %d times, want once", got)
	}
	if got := rig.get("t1"); got.Status != StatusAwaiting {
		t.Fatalf("status = %q, want the run still waiting on its answer", got.Status)
	}
	// THE QUESTION NAMES THE ITEM THE RUN IS ON, off the row: it is shown
	// against the work it is about, and the row is the only thing that
	// still knows which work that is. And the park kept it on the row.
	if asked := rig.questions()[0]; asked.WorkItem == nil || *asked.WorkItem != rigItem {
		t.Errorf("the question names %+v, want the run's item", asked.WorkItem)
	}
	if got := rig.get("t1"); got.WorkItem == nil || *got.WorkItem != rigItem {
		t.Errorf("the parked row holds %+v, want the run's item", got.WorkItem)
	}
}

// staleFind answers the seat's FIRST run listing from a snapshot taken before
// the row moved on, which is what the lookup is by the time the record lands,
// and every later one from the store.
type staleFind struct {
	PendingStore
	snapshot PendingRun
	served   *atomic.Bool
}

func (s staleFind) ListActiveForSeat(ctx context.Context, handle string) ([]PendingRun, error) {
	if s.served.CompareAndSwap(false, true) {
		return []PendingRun{s.snapshot}, nil
	}
	return s.PendingStore.ListActiveForSeat(ctx, handle)
}

// AN ANSWER BELONGS TO THE JOB THAT ASKED. The lookup that matched it is a
// snapshot, and a record or a claim that took whatever the row held by then
// handed the answer to the job that had replaced the one asking: it resumed
// the turn with a reply to a question nothing had asked, on top of a job still
// running. The record names the asker's launch, so it is refused; the
// listing is read again, finds nothing waiting, and the reply is the ordinary
// message it now is.
func TestAnAnswerDoesNotClaimTheJobThatReplacedTheAsker(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.park("t1")
	asked := rig.get("t1")
	if _, err := rig.launchVia(t.Context(), rig.manager, launchReq("t1")); err != nil {
		t.Fatalf("relaunch: %v", err)
	}
	rig.suspend("t1")

	coordinator, err := NewCoordinator(CoordinatorOptions{
		Fleet:    fleetOf(nil),
		Pushes:   &pushSpy{},
		Answers:  rigAnswers(),
		Lease:    leased(rigLease),
		Audience: &audienceSpy{},
		Queue:    rig.queue,
		Pending:  staleFind{PendingStore: rig.pending, snapshot: asked, served: &atomic.Bool{}},
		Manager:  rig.manager, Resume: rig.resumer, Account: rig.accountant,
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	t.Cleanup(coordinator.Stop)
	handled, err := coordinator.TryResumeFromAnswer(t.Context(), "swe", chatReply(answerOnTheDM, "use main", nil))
	if err != nil {
		t.Fatalf("TryResumeFromAnswer: %v", err)
	}
	if handled != AnswerNotMine {
		t.Fatalf("disposition = %q, want %q: the question this reply matched is gone, "+
			"so it is an ordinary message", handled, AnswerNotMine)
	}
	if got := len(rig.resumer.calls()); got != 0 {
		t.Fatalf("resumed %d times into a job that asked nothing", got)
	}
	if got := rig.get("t1"); got.Status != StatusRunning || got.Answer != nil {
		t.Fatalf("status = %q with answer %+v, want the replacing job left running",
			got.Status, got.Answer)
	}
}

// parkFails is a store whose MarkAwaiting fails a set number of times.
type parkFails struct {
	PendingStore
	mu   sync.Mutex
	left int
}

func (p *parkFails) MarkAwaiting(ctx context.Context, turnID string, q Clarification) error {
	p.mu.Lock()
	if p.left > 0 {
		p.left--
		p.mu.Unlock()
		return errors.New("the coordination store did not answer")
	}
	p.mu.Unlock()
	return p.PendingStore.MarkAwaiting(ctx, turnID, q)
}

// A QUESTION THAT COULD NOT BE RECORDED IS ASKED AGAIN. The failed park left
// the row resumed, which the completion's retry can never claim, so the run
// sat stranded with its box paused and its seat freed until the seat changed
// hands and recovery reaped it as abandoned.
func TestAQuestionThatCouldNotBeRecordedIsAskedAgain(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?")})
	rig.runner.Finish(Result{})

	coordinator, err := NewCoordinator(CoordinatorOptions{
		Fleet:    fleetOf(nil),
		Pushes:   &pushSpy{},
		Answers:  rigAnswers(),
		Lease:    leased(rigLease),
		Audience: &audienceSpy{},
		Queue:    rig.queue, Pending: &parkFails{PendingStore: rig.pending, left: 1},
		Manager: rig.manager, Resume: rig.resumer, Account: rig.accountant,
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	coordinator.countRun("swe", StatusRunning)
	payload, ev := rig.completion("t1")
	if err := coordinator.OnCompleted(t.Context(), payload, ev); err == nil {
		t.Fatal("a question that was never recorded was acked")
	}
	if got := rig.get("t1"); got.Status != StatusRunning {
		t.Fatalf("status = %q, want the claim handed back for the retry", got.Status)
	}
	if !coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("the seat was freed before its question was on the row")
	}

	if err := coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if got := rig.get("t1"); got.Status != StatusAwaiting || got.Question != "which branch?" {
		t.Fatalf("row = %s %q, want the retry to park the question", got.Status, got.Question)
	}
	if coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("the seat stayed parked once its question was recorded")
	}
}

// statusAtAsk records the run's status at the instant its question is
// announced.
type statusAtAsk struct {
	*recorder
	rig    *coordRig
	status []string
}

func (s *statusAtAsk) Publish(ctx context.Context, topic string, ev *events.Event) error {
	if ask, ok := ev.Data.(*types.ExecutorAsked); ok {
		run, _, err := s.rig.pending.Get(ctx, ask.TurnID)
		if err != nil {
			return err
		}
		s.status = append(s.status, run.Status)
	}
	return s.recorder.Publish(ctx, topic, ev)
}

// A RUN IS PARKED ONLY ONCE ITS QUESTION IS OUT. From the moment the row says
// awaiting, a completion can no longer reach it and an answer can, so a
// question that failed to go out after that point could neither be asked again
// nor handed back without stomping on the answer's claim. Zero pause TTL
// included: tearing the box down before the question is out would leave a
// retry nothing to collect.
func TestAQuestionIsAskedBeforeTheRunIsParked(t *testing.T) {
	t.Parallel()
	for _, ttl := range []float64{DefaultPauseTTL.Seconds(), 0} {
		t.Run(fmt.Sprintf("pause ttl %gs", ttl), func(t *testing.T) {
			rig := newCoordRig(t)
			rig.launch("t1")
			if err := rig.pending.AttachSandbox(t.Context(), "t1", BoxRef{
				SandboxID: rig.get("t1").SandboxID, CommandID: "cmd-1",
				Harness: "claude-code", PauseTTLSec: ttl,
			}, Fence{}); err != nil {
				t.Fatalf("AttachSandbox: %v", err)
			}
			rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?")})
			rig.runner.Finish(Result{})

			spy := &statusAtAsk{recorder: rig.queue, rig: rig}
			coordinator, err := NewCoordinator(CoordinatorOptions{
				Fleet:    fleetOf(nil),
				Pushes:   &pushSpy{},
				Answers:  rigAnswers(),
				Lease:    leased(rigLease),
				Audience: &audienceSpy{},
				Queue:    spy, Pending: rig.pending, Manager: rig.manager,
				Resume: rig.resumer, Account: rig.accountant,
			})
			if err != nil {
				t.Fatalf("NewCoordinator: %v", err)
			}
			payload, ev := rig.completion("t1")
			if err := coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			if len(spy.status) != 1 || spy.status[0] != StatusResumed {
				t.Fatalf("status when the question went out = %v, want it still claimed", spy.status)
			}
			if got := rig.get("t1"); !slices.Contains(Awaiting, got.Status) {
				t.Fatalf("status = %q, want the run parked once the question was out", got.Status)
			}
		})
	}
}

// A QUESTION THAT COULD NOT BE ANNOUNCED IS ASKED AGAIN. It goes out before the
// row says awaiting, because once it does no redelivery of the completion can
// reach it: a question recorded but never asked would wait for an answer
// nobody knew to give.
func TestAQuestionThatCouldNotBeAnnouncedIsAskedAgain(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?")})
	rig.runner.Finish(Result{})

	rig.failPublishes(errors.New("the stream did not answer"))
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err == nil {
		t.Fatal("a question that was never asked was acked")
	}
	if got := rig.get("t1"); got.Status != StatusRunning {
		t.Fatalf("status = %q, want the claim handed back for the retry", got.Status)
	}

	rig.failPublishes(nil)
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if got := len(rig.questions()); got != 1 {
		t.Fatalf("the question was announced %d times, want once", got)
	}
	if got := rig.get("t1"); got.Status != StatusAwaiting {
		t.Fatalf("status = %q, want the run waiting on its answer", got.Status)
	}
}

// ---------------------------------------------------------------------
// a claim is handed back only while it stands
// ---------------------------------------------------------------------

// relaunchThenBreak is a resumed turn that relaunches its executor and
// then breaks before its turn can suspend on the new job, having written
// nothing outside the engine: a failed relaunch is a failed call, and a
// failed call proves no outward write.
type relaunchThenBreak struct {
	relaunch func(ctx context.Context, run PendingRun)
}

func (r relaunchThenBreak) Resume(ctx context.Context, req ResumeRequest) error {
	r.relaunch(ctx, req.Run)
	return errors.New("the model provider did not answer")
}

// withResumer is the rig's coordinator over the same store, box and clock,
// resuming through r.
func (r *coordRig) withResumer(t *testing.T, resume Resumer) *Coordinator {
	t.Helper()
	coordinator, err := NewCoordinator(CoordinatorOptions{
		Fleet:    fleetOf(func() time.Time { return r.now }),
		Now:      func() time.Time { return r.now },
		Pushes:   r.pushes,
		Answers:  rigAnswers(),
		Lease:    leased(rigLease),
		Audience: &audienceSpy{},
		Queue:    r.queue, Pending: r.pending, Manager: r.manager,
		Resume: resume, Account: r.accountant, After: r.retries.after,
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	return coordinator
}

// A RELAUNCH IS NOT THE CLAIM'S TO HAND BACK. The resumed turn relaunched its
// executor, so the row holds a new launch with the previous job's
// conversation cleared, and that launch failed to start and was settled
// failed. Reverting it to running left a row with no box and no conversation
// that no poll would ever complete, and a seat re-marked busy on it, its mail
// parked until the seat changed hands (where recovery re-marked it again).
func TestAFailedResumeLeavesARelaunchItsOwnOutcome(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "first pass", InputTokens: 1000})
	coordinator := rig.withResumer(t, relaunchThenBreak{relaunch: func(ctx context.Context, r PendingRun) {
		rig.runner.StartErr = errors.New("the harness would not start")
		req := launchReq(r.TurnID)
		if _, err := rig.launchVia(ctx, rig.manager, req); err == nil {
			t.Error("the relaunch started a job the fixture refuses")
		}
	}})
	coordinator.countRun("swe", StatusRunning)

	payload, ev := rig.completion("t1")
	spentByAFailedResume(t, coordinator.OnCompleted(t.Context(), payload, ev))
	// The relaunch ENDED the run when it could not start, and the hand-back
	// of the PREVIOUS job's claim must not bring it back: a release names the
	// launch it took, and that launch went with the record.
	rig.finished("t1")
	if coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("the seat was parked on a run nothing will ever complete")
	}
	if fired := rig.tick(); fired != 0 {
		t.Fatalf("the poll fired %d completions for a run that has none", fired)
	}
}

// AND NOT A SECOND CHARGE OF THE FIRST JOB. A relaunch that could get no box at
// all leaves the row naming the previous one, finished and paused. Reverted to
// running under the new launch's name, the poll found that job finished, and
// its completion claimed the relaunch, collected the first job's result a
// second time and charged it again, the relaunch having cleared the record of
// the first charge, before failing the turn for having nothing to resume.
func TestAFailedRelaunchDoesNotChargeThePreviousJobAgain(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "first pass", InputTokens: 1000})
	coordinator := rig.withResumer(t, relaunchThenBreak{relaunch: func(ctx context.Context, r PendingRun) {
		// A reattach that failed falls through to a fresh box, and none
		// could be had either.
		rig.provider.Vanish(r.SandboxID, true)
		rig.provider.CreateErr = errors.New("no capacity")
		defer func() {
			rig.provider.Vanish(r.SandboxID, false)
			rig.provider.CreateErr = nil
		}()
		if _, err := rig.launchVia(ctx, rig.manager, launchReq(r.TurnID)); err == nil {
			t.Error("the relaunch got a box the fixture refuses")
		}
	}})

	payload, ev := rig.completion("t1")
	spentByAFailedResume(t, coordinator.OnCompleted(t.Context(), payload, ev))
	if fired := rig.tick(); fired != 0 {
		t.Fatalf("the poll fired %d completions for the previous job", fired)
	}
	rig.deliverControl(t)
	if got := rig.accountant.total(); got != 1000 {
		t.Fatalf("charged %d tokens for one job of 1000", got)
	}
	if failed := rig.failures(); len(failed) != 0 {
		t.Fatalf("announced %d failures for a turn nothing tried to resume again", len(failed))
	}
}

// NOR A RUN THE SEAT'S NEXT OWNER HAS REAPED. A lease that moved mid-resume
// hands the seat to a node whose recovery finds the row resumed, reaps it as
// abandoned, tears its box down and announces the loss. Reverted after that,
// the run came back as running with no box, a turn announced lost and never
// completed, holding its seat on every node that recovered it afterwards.
func TestAFailedResumeDoesNotReviveARunTheSeatsNextOwnerReaped(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "done", InputTokens: 1000})
	successor := rig.withResumer(t, &resumeSpy{})
	coordinator := rig.withResumer(t, relaunchThenBreak{relaunch: func(ctx context.Context, _ PendingRun) {
		if err := successor.RecoverSeat(ctx, "swe", "node-b:1", 2, rigInbox, nil); err != nil {
			t.Errorf("the successor's recovery: %v", err)
		}
	}})

	payload, ev := rig.completion("t1")
	spentByAFailedResume(t, coordinator.OnCompleted(t.Context(), payload, ev))
	// The reap ended the run, and the hand-back leaves it ended.
	rig.finished("t1")
	if err := successor.RecoverSeat(t.Context(), "swe", "node-c:1", 3, rigInbox, nil); err != nil {
		t.Fatalf("a later recovery: %v", err)
	}
	if successor.SeatHeldBySandbox("swe") {
		t.Fatal("a later owner parked the seat on a run already announced lost")
	}
}

// honoursCancel refuses a release on a cancelled context, the way the fleet's
// store does over the wire and the in-memory twin does not.
type honoursCancel struct{ PendingStore }

func (s honoursCancel) ReleaseClaim(ctx context.Context, turnID string, release Release) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return s.PendingStore.ReleaseClaim(ctx, turnID, release)
}

// drained is a resume a drain breaks: the delivery's context is cancelled
// under it, and it fails with that cancellation.
type drained struct{ cancel context.CancelFunc }

func (d drained) Resume(ctx context.Context, _ ResumeRequest) error {
	d.cancel()
	return ctx.Err()
}

// A DRAIN THAT BREAKS A RESUME STILL HANDS THE CLAIM BACK. The release is a
// rollback of the claim, and the failure it undoes is the drain's own
// cancellation: inheriting it, the release wrote nothing, the run stayed
// resumed, and the node the drain handed the seat to reaped it as abandoned
// rather than resuming it.
func TestADrainThatBreaksAResumeStillHandsTheClaimBack(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "done"})
	delivery, cancel := context.WithCancel(t.Context())
	defer cancel()
	coordinator, err := NewCoordinator(CoordinatorOptions{
		Fleet:    fleetOf(nil),
		Pushes:   &pushSpy{},
		Answers:  rigAnswers(),
		Lease:    leased(rigLease),
		Audience: &audienceSpy{},
		Queue:    rig.queue, Pending: honoursCancel{rig.pending}, Manager: rig.manager,
		Resume: drained{cancel: cancel},
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}

	payload, ev := rig.completion("t1")
	if err := coordinator.OnCompleted(delivery, payload, ev); !errors.Is(err, context.Canceled) {
		t.Fatalf("OnCompleted = %v, want the drain's cancellation sent back", err)
	}
	if got := rig.get("t1"); got.Status != StatusRunning {
		t.Fatalf("status = %q, want the claim handed back for the seat's next owner", got.Status)
	}
	if err := rig.recoverSeat(t.Context(), "node-b:1", 2); err != nil {
		t.Fatalf("the next owner's recovery: %v", err)
	}
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the redelivery to the next owner: %v", err)
	}
	if got := len(rig.resumer.calls()); got != 1 {
		t.Fatalf("the next owner resumed %d times, want the turn continued once", got)
	}
}

// deliverControl hands the coordinator every completion published to the
// seat's control topic, as the broker would.
func (r *coordRig) deliverControl(t *testing.T) {
	t.Helper()
	r.queue.mu.Lock()
	var completions []*events.Event
	for _, p := range r.queue.published {
		if _, ok := p.event.Data.(*types.ExecutorFinished); ok && p.topic == sweControl() {
			completions = append(completions, p.event)
		}
	}
	r.queue.mu.Unlock()
	for _, ev := range completions {
		if err := r.coordinator.OnEvent(t.Context(), ev); err != nil {
			t.Fatalf("OnEvent: %v", err)
		}
	}
}

// A FAILED ANSWER DOES NOT PARK THE SEAT. The claim goes back to owing the
// answer's resume, which does not hold the seat — the seat's later mail waits
// behind it on an inbox HOLD instead, lifted when the resume returns — and
// marking it busy regardless parked every later delivery until something
// recounted the seat. Nothing did: the retry resumes and settles the run, and
// neither step takes back a mark the failure left, so the seat stayed parked
// after its run was done.
func TestAFailedAnswerLeavesTheSeatFree(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.park("t1")
	rig.resumer.failWith(errors.New("the model provider did not answer"))

	handled, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe", chatReply(answerOnTheDM, "use main", nil))
	if err != nil || handled != AnswerConsumed {
		t.Fatalf("TryResumeFromAnswer = %v, %v, want the answer recorded", handled, err)
	}
	if got := rig.get("t1"); got.Status != StatusAnswered {
		t.Fatalf("status = %q, want the run owing its answer's resume again", got.Status)
	}
	if held, _ := rig.coordinator.SeatRuns("swe"); held {
		t.Fatal("a seat whose run went back to owing an answer's resume was parked")
	}

	rig.resumer.failWith(nil)
	if fired := rig.fireRetries(); fired != 1 {
		t.Fatalf("%d retries fired, want the one the failure scheduled", fired)
	}
	rig.finished("t1")
	if held, awaits := rig.coordinator.SeatRuns("swe"); held || awaits {
		t.Fatalf("the seat is held=%v awaiting=%v after its only run settled", held, awaits)
	}
}

// ---------------------------------------------------------------------
// accounting
// ---------------------------------------------------------------------

// A cap cannot un-spend a collected run, so a run that takes its seat past a
// ceiling does not stop the turn: the tokens are spent and the work they
// bought continues. The accountant post-charges — it records the run whole and
// only reports that the counter went over — so "over" is a fact about the
// counter, never a refusal of the run.
func TestAnOverBudgetChargeDoesNotStopTheResume(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.accountant.set(true, nil)
	rig.runner.Finish(Result{Success: true, Text: "done", InputTokens: 4000, OutputTokens: 1000})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if got := rig.accountant.asked(); got != 1 {
		t.Fatalf("offered the run's spend %d times, want once", got)
	}
	if len(rig.resumer.calls()) != 1 {
		t.Fatal("an over-budget charge stopped the turn from continuing")
	}
}

// THE RETRY IS NOT A SECOND RUN. A resume that fails reverts the claim and the
// completion comes back, and the retry collects the same finished job again.
// Charging on every pass billed the seat and the company once per retry, for
// as long as the resume kept failing: every poll tick, on a node that had lost
// the seat.
func TestARetriedResumeChargesTheRunOnce(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "done", InputTokens: 900, OutputTokens: 100})
	rig.resumer.failWith(fmt.Errorf("%w: the seat moved", ErrResumeUnavailable))

	payload, ev := rig.completion("t1")
	for range 3 {
		rig.pastItsWait()
		spentByAFailedResume(t, rig.coordinator.OnCompleted(t.Context(), payload, ev))
	}
	rig.resumer.failWith(nil)
	rig.pastItsWait()
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the retry that resumes: %v", err)
	}

	if got := len(rig.resumer.calls()); got != 1 {
		t.Fatalf("resumed %d times, want the last retry to resume once", got)
	}
	if got := rig.accountant.total(); got != 1000 {
		t.Fatalf("charged %d tokens over four deliveries of one run, want its 1000 once", got)
	}
}

// THE RECORD IS THE FLEET'S, NOT THE COORDINATOR'S. A failed resume's retry
// goes wherever the seat is, which after a lease move or a restart is a
// coordinator that never saw the first charge. Only the run's own row can tell
// it the spend is already counted.
func TestARetryOnAnotherNodeChargesTheRunOnce(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "done", InputTokens: 900, OutputTokens: 100})
	rig.resumer.failWith(fmt.Errorf("%w: the seat moved", ErrResumeElsewhere))

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err == nil {
		t.Fatal("a failed resume was acked")
	}

	// The seat's next owner: a coordinator of its own over the same store,
	// charging the same fleet counter.
	successor := &ledgerSpy{}
	next, err := NewCoordinator(CoordinatorOptions{
		Fleet:    fleetOf(nil),
		Pushes:   &pushSpy{},
		Answers:  rigAnswers(),
		Lease:    leased(rigLease),
		Audience: &audienceSpy{},
		Queue:    rig.queue, Pending: rig.pending, Manager: rig.manager,
		Resume: &resumeSpy{}, Account: successor,
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	if err := next.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the successor's retry: %v", err)
	}
	if got := rig.accountant.total() + successor.total(); got != 1000 {
		t.Fatalf("charged %d tokens across two nodes, want the run's 1000 once", got)
	}
}

// onlyTheClaim is a coordination store that answers the claim and its release
// and refuses every other write a tail makes, the shape of a store under a
// blip that lets some compare-and-swaps through and not others.
type onlyTheClaim struct{ PendingStore }

var errUnanswered = errors.New("the coordination store did not answer")

func (onlyTheClaim) MarkBoxPaused(context.Context, string, string, time.Time) error {
	return errUnanswered
}
func (onlyTheClaim) MarkAwaiting(context.Context, string, Clarification) error {
	return errUnanswered
}
func (onlyTheClaim) SetStatus(context.Context, string, string, Fence) error { return errUnanswered }
func (onlyTheClaim) ReleaseBox(context.Context, string) error               { return errUnanswered }

// THE RECORD NEEDS NO WRITE OF ITS OWN. Kept in one, a store that refused it
// and then accepted the release reopened the run with no record, and the
// retry charged the same job again. Riding on the release, the run is handed
// back with its record or not at all.
func TestAChargeIsRecordedByTheWriteThatHandsTheClaimBack(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "done", InputTokens: 900, OutputTokens: 100})
	resumer := &resumeSpy{err: fmt.Errorf("%w: the seat moved", ErrResumeUnavailable)}
	coordinator, err := NewCoordinator(CoordinatorOptions{
		Fleet:    fleetOf(func() time.Time { return rig.now }),
		Now:      func() time.Time { return rig.now },
		Pushes:   &pushSpy{},
		Answers:  rigAnswers(),
		Lease:    leased(rigLease),
		Audience: &audienceSpy{},
		Queue:    rig.queue, Pending: onlyTheClaim{rig.pending}, Manager: rig.manager,
		Resume: resumer, Account: rig.accountant, After: rig.retries.after,
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}

	payload, ev := rig.completion("t1")
	for range 2 {
		rig.pastItsWait()
		spentByAFailedResume(t, coordinator.OnCompleted(t.Context(), payload, ev))
	}
	resumer.failWith(nil)
	rig.pastItsWait()
	if err := coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the retry that resumes: %v", err)
	}
	if got := len(resumer.calls()); got != 1 {
		t.Fatalf("resumed %d times, want the last retry to resume once", got)
	}
	if got := rig.accountant.total(); got != 1000 {
		t.Fatalf("charged %d tokens over three deliveries of one run, want its 1000 once", got)
	}
}

// A duplicate completion of a run that parked on a question is the other way
// one job reaches the charge twice.
func TestADuplicateCompletionOfAParkedRunChargesItOnce(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?")})
	rig.runner.Finish(Result{InputTokens: 700, OutputTokens: 300})

	payload, ev := rig.completion("t1")
	for range 2 {
		if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
			t.Fatalf("OnCompleted: %v", err)
		}
	}
	if got := rig.accountant.total(); got != 1000 {
		t.Fatalf("charged %d tokens for one parked run, want its 1000 once", got)
	}
}

// A SECOND RUN IN ONE TURN IS A SECOND SPEND. The record is the launch's, so a
// resumed turn that relaunches its executor is charged for that job too,
// even when the first job's completion was retried and its row carries the
// first job's record into the relaunch.
func TestASecondRunInOneTurnIsChargedToo(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.resumer.during = func(ctx context.Context, r PendingRun) {
		req := launchReq(r.TurnID)
		if _, err := rig.launchVia(ctx, rig.manager, req); err != nil {
			t.Errorf("relaunch: %v", err)
		}
	}
	rig.runner.Finish(Result{Success: true, Text: "first pass", InputTokens: 400, OutputTokens: 100})
	rig.resumer.failWith(fmt.Errorf("%w: the seat moved", ErrResumeUnavailable))
	payload, ev := rig.completion("t1")
	spentByAFailedResume(t, rig.coordinator.OnCompleted(t.Context(), payload, ev))
	rig.resumer.failWith(nil)
	rig.pastItsWait()
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the first run's completion: %v", err)
	}

	rig.resumer.mu.Lock()
	rig.resumer.during = nil
	rig.resumer.mu.Unlock()
	rig.suspend("t1")
	rig.runner.Finish(Result{Success: true, Text: "second pass", InputTokens: 200, OutputTokens: 300})
	payload, ev = rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the second run's completion: %v", err)
	}
	if got := rig.accountant.total(); got != 1000 {
		t.Fatalf("charged %d tokens for two runs of 500, want both", got)
	}
}

// ONLY A CHARGE THAT MOVED THE COUNTER IS RECORDED. A counter that never
// answered left it where it was, so the retry offers the spend again rather
// than inheriting an answer about a counter that may be reachable by then.
func TestAnUnrecordedChargeIsOfferedAgainOnTheRetry(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "done", InputTokens: 900, OutputTokens: 100})
	rig.accountant.set(false, errors.New("counter unreachable"))
	rig.resumer.failWith(fmt.Errorf("%w: the seat moved", ErrResumeUnavailable))

	payload, ev := rig.completion("t1")
	spentByAFailedResume(t, rig.coordinator.OnCompleted(t.Context(), payload, ev))
	rig.accountant.set(false, nil)
	rig.resumer.failWith(nil)
	rig.pastItsWait()
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if got := rig.accountant.total(); got != 1000 {
		t.Fatalf("charged %d, want the retry to count the spend the first pass did not", got)
	}
}

// A RUN THAT WENT OVER A CAP IS STILL CHARGED ONCE.
//
// The post-charge records the spend whatever the caps say, so the boolean it
// answers with says the run took a counter PAST its cap — not that nothing was
// recorded. Read the second way, an over-cap run is charged again on every
// completion retry, which is the double-charge the run's own record exists to
// stop, reintroduced for exactly the companies a cap is binding on.
func TestARunThatWentOverItsCapIsChargedOnceAcrossARetry(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "done", InputTokens: 900, OutputTokens: 100})
	rig.accountant.set(true, nil)
	rig.resumer.failWith(fmt.Errorf("%w: the seat moved", ErrResumeUnavailable))

	payload, ev := rig.completion("t1")
	spentByAFailedResume(t, rig.coordinator.OnCompleted(t.Context(), payload, ev))
	rig.resumer.failWith(nil)
	rig.pastItsWait()
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if got := rig.accountant.total(); got != 1000 {
		t.Fatalf("charged %d tokens for one run of 1000: an over-cap charge was "+
			"read as unrecorded and offered again", got)
	}
}

// A CHARGE THAT REACHED THE COMPANY AND NOT THE SEAT IS FINISHED, NOT REPEATED.
//
// The counter keeps the company's share of a post-charge whose seat write
// failed, and names the partial. The compensation this replaced took the
// company's share back, and a resume that then succeeded left the run on
// neither counter, since only a failed resume brings a collected run back. Now
// the partial rides the release, and the retry a failed resume brings records
// the seat's share alone: the company is counted once and the seat once.
func TestAChargeThatReachedOnlyTheCompanyIsFinishedOnTheRetry(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "done", InputTokens: 900, OutputTokens: 100})
	rig.accountant.partial = true
	rig.resumer.failWith(fmt.Errorf("%w: the seat moved", ErrResumeUnavailable))

	payload, ev := rig.completion("t1")
	spentByAFailedResume(t, rig.coordinator.OnCompleted(t.Context(), payload, ev))
	run, found, err := rig.pending.Get(t.Context(), "t1")
	if err != nil || !found || run.Charge.Seat != 0 || run.Charge.Company != 1000 {
		t.Fatalf("the released row = (%+v, %v, %v), want the company's share recorded and "+
			"the run not wholly charged", run, found, err)
	}
	rig.resumer.failWith(nil)
	rig.pastItsWait()
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the retry that resumes: %v", err)
	}
	if got := rig.accountant.total(); got != 1000 {
		t.Errorf("the company was charged %d for one run of 1000: the retry counted it again", got)
	}
	if got := rig.accountant.seatTotal(); got != 1000 {
		t.Errorf("the seat was charged %d for one run of 1000: the retry did not finish its share", got)
	}
	if got := rig.accountant.seatOnlyHanded(); !slices.Equal(got, []bool{false, true}) {
		t.Errorf("the charges were handed seat-only %v, want the retry told the company "+
			"already holds the run", got)
	}
}

// A NEW LAUNCH OWES ITS OWN SPEND WHOLE. The company's share of the previous
// job is that job's record, and carried into the next one it would tell that
// job's completion the company already holds it, so the company would never
// be charged for the second job at all.
func TestANewLaunchClearsThePreviousJobsCompanyCharge(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "done", InputTokens: 900, OutputTokens: 100})
	rig.accountant.partial = true
	rig.resumer.failWith(fmt.Errorf("%w: the seat moved", ErrResumeUnavailable))
	payload, ev := rig.completion("t1")
	spentByAFailedResume(t, rig.coordinator.OnCompleted(t.Context(), payload, ev))
	if rig.get("t1").Charge.Company == 0 {
		t.Fatal("setup: the partial charge was not recorded on the row")
	}

	if _, err := rig.pending.BeginLaunch(t.Context(), rig.get("t1"), Fence{}); err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if run := rig.get("t1"); run.Charge.Seat != 0 || run.Charge.Company != 0 || len(run.Charge.In) != 0 {
		t.Fatalf("the relaunched row carries the previous job's charge: %+v", run.Charge)
	}
}

// A PARTIAL WHOSE RESUME SUCCEEDS LEAVES ONLY THE SEAT SHORT. Nothing brings a
// resumed run back to be charged, so the company's share is the one record
// the run gets — which is why it is kept rather than taken back.
func TestAChargeThatReachedOnlyTheCompanyKeepsItWhenTheResumeSucceeds(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "done", InputTokens: 900, OutputTokens: 100})
	rig.accountant.partial = true

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if len(rig.resumer.calls()) != 1 {
		t.Fatal("a partial charge cost the turn its resume")
	}
	if got, seat := rig.accountant.total(), rig.accountant.seatTotal(); got != 1000 || seat != 0 {
		t.Errorf("company = %d and seat = %d, want the company's 1000 kept and the seat short", got, seat)
	}
}

// Accounting is a store call that can fail on its own, and its failing is not
// a reason to lose the turn.
func TestAFailedChargeDoesNotAbortTheResume(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.accountant.err = errors.New("counter unreachable")
	rig.runner.Finish(Result{Success: true, Text: "done", InputTokens: 100})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if len(rig.resumer.calls()) != 1 {
		t.Fatal("an unreachable counter cost the turn")
	}
}

// ---------------------------------------------------------------------
// the clarification round trip
// ---------------------------------------------------------------------

// answerOnTheDM is the person's reply to the question this rig's run parked
// on: the same DM line, in the thread the run's own trigger arrived in.
//
// THE TWO VALUES DIFFER, because the rig's row is a direct message's — so a
// case that hands this to the coordinator is exercising a real pair rather
// than one string written twice.
var answerOnTheDM = ConversationRef{Identity: "chat:D1", Partition: "chat:D1:root-1"}

func TestTheAnswerToAParkedQuestionResumesTheSameTurn(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?"), Branch: "wip/t1"})
	rig.runner.Finish(Result{})
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}

	disposition, err := rig.coordinator.TryResumeFromAnswer(
		t.Context(), "swe", chatReply(answerOnTheDM, "use main", nil))
	if err != nil {
		t.Fatalf("TryResumeFromAnswer: %v", err)
	}
	if disposition != AnswerConsumed {
		t.Fatalf("disposition = %q, want %q: the answer was not matched to the "+
			"run that asked", disposition, AnswerConsumed)
	}
	calls := rig.resumer.calls()
	if len(calls) != 1 {
		t.Fatalf("resumed %d times, want 1", len(calls))
	}
	if calls[0].Run.TurnID != "t1" {
		t.Fatalf("resumed turn %q, want the one that asked", calls[0].Run.TurnID)
	}
	asked := askedOf(calls[0])
	if asked.Answer != "use main" {
		t.Fatalf("the answer did not reach the turn: %+v", asked)
	}
	if asked.Question != "which branch?" {
		t.Fatalf("the turn is not told what the run asked: %+v", asked)
	}
	// AND IT IS NO REPORT: the run is not over, and the turn carries it on.
	if calls[0].Answer != "" {
		t.Fatalf("the answer is filed as the run's report: %q", calls[0].Answer)
	}
}

// AND THE ANSWER NEED NOT ARRIVE IN THE BATCH THE QUESTION WAS ASKED IN.
//
// The engine's own chat prompt tells a seat to reply to a top-level direct
// message AS A THREAD, so the two halves of a DM's clarification routinely sit
// in different partitions: the question parked under one, the person's answer
// arriving in another. Matched on the partition this resume never fires at
// all — the box waits out its pause TTL while the answer sits in the seat's
// inbox — and a DM is one conversation however it is threaded, which is what
// the match runs on now.
func TestAnAnswerOutsideTheQuestionsPartitionStillResumesTheRun(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	// Parked from a thread on the DM line: conversation chat:D1, partition
	// chat:D1:root-1.
	rig.launch("t1")
	rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?"), Branch: "wip/t1"})
	rig.runner.Finish(Result{})
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}

	// A TOP-LEVEL reply on the same DM line: same conversation, different
	// batch — which is exactly the shape the row's own partition cannot
	// match.
	disposition, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe",
		chatReply(ConversationRef{Identity: "chat:D1", Partition: "chat:D1"}, "use main", nil))
	if err != nil {
		t.Fatalf("TryResumeFromAnswer: %v", err)
	}
	if disposition != AnswerConsumed {
		t.Fatalf("an answer arriving outside the question's own partition reached "+
			"nobody (disposition %q): the parked run waits for a reply it can "+
			"never be given", disposition)
	}
	calls := rig.resumer.calls()
	if len(calls) != 1 || calls[0].Run.TurnID != "t1" {
		t.Fatalf("resumed %+v, want the one run that asked", calls)
	}
}

// AND THE LINE THAT RECORDS IT NAMES BOTH ENDS OF THE MATCH.
//
// The match has two keys on each side, and which one decided is the whole
// diagnosis: a row whose conversation equals the delivery's was admitted on
// the identity, and two questions parked on one direct-message line are told
// apart by the partitions alone. Logging the identity by itself — which is
// what this line did once the match moved onto it — left the two
// indistinguishable, on the exact path where the two values differ and an
// operator is asking why THIS run woke.
//
// Not parallel: it captures the process-wide logger ([captureLogs]).
func TestTheAnsweredLineNamesBothKeysOfBothEnds(t *testing.T) {
	logs := captureLogs(t)
	rig := newCoordRig(t)
	// Parked from a thread on the DM line: conversation chat:D1, partition
	// chat:D1:root-1.
	rig.launch("t1")
	rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?")})
	rig.runner.Finish(Result{})
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}

	// A TOP-LEVEL reply on the same line: same conversation, different
	// batch, so the identity is what admitted this row.
	if _, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe",
		chatReply(ConversationRef{Identity: "chat:D1", Partition: "chat:D1"}, "use main", nil)); err != nil {
		t.Fatalf("TryResumeFromAnswer: %v", err)
	}

	line := logs.String()
	if !strings.Contains(line, "sandbox_clarification_answered") {
		t.Fatalf("nothing recorded the resume: %q", line)
	}
	for _, want := range []string{
		`conversation=chat:D1`,
		`partition=chat:D1`,
		`run_conversation=chat:D1`,
		`run_partition=chat:D1:root-1`,
	} {
		if !strings.Contains(line, want) {
			t.Errorf("the line does not carry %s, so a reader cannot tell "+
				"which row won or why: %q", want, line)
		}
	}
}

// blindStore is a PendingStore whose conversation lookup cannot be reached.
//
// Everything else is the real one: the failure this covers is a read that
// could not be made, not a store that is absent.
type blindStore struct {
	PendingStore
	err error
}

func (s blindStore) ListActiveForSeat(context.Context, string) ([]PendingRun, error) {
	return nil, s.err
}

// AND SO DOES THE LINE FOR A LOOKUP THAT COULD NOT BE MADE.
//
// This one FAILS OPEN — an unreadable store must not swallow an ordinary
// message — so the delivery goes on to be handled as a normal inbound and
// the only trace that a parked run may have just missed its answer is this
// line. With one key on it an operator cannot tell which read was attempted
// against what, which on a direct message is two different values.
//
// Not parallel: it captures the process-wide logger ([captureLogs]).
func TestTheLookupFailureNamesBothKeysOfTheDelivery(t *testing.T) {
	logs := captureLogs(t)
	rig := newCoordRig(t)
	rig.coordinator.pending = blindStore{
		PendingStore: rig.pending,
		err:          errors.New("the coordination store is unreachable"),
	}

	disposition, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe",
		chatReply(ConversationRef{Identity: "chat:D1", Partition: "chat:D1:root-1"}, "use main", nil))
	if err != nil {
		t.Fatalf("a lookup failure must not fail the delivery: %v", err)
	}
	if disposition != AnswerNotMine {
		t.Fatalf("disposition = %q, want %q: nothing was matched, so nothing is "+
			"owed this delivery and it must be handled as the ordinary message "+
			"it looks like", disposition, AnswerNotMine)
	}

	line := logs.String()
	if !strings.Contains(line, "sandbox_answer_lookup_failed") {
		t.Fatalf("nothing recorded the failed lookup: %q", line)
	}
	for _, want := range []string{`conversation=chat:D1`, `partition=chat:D1:root-1`} {
		if !strings.Contains(line, want) {
			t.Errorf("the line does not carry %s: %q", want, line)
		}
	}
}

// A RESUME THAT BROKE LEAVES THE ANSWER OWED, not the seat held — and not the
// question open.
//
// The claim takes an answered run out of [StatusAnswered] and gives its seat
// back to the resume; a resume that fails puts the ROW back where it was —
// still owing that answer's resume — so the counts have to go back there too.
// Counted onto the seat instead, every delivery from then on was parked behind
// a run the coordinator alone retries; counted as an open question instead,
// the person's NEXT message would be taken as the answer the run already has.
func TestAFailedResumeLeavesTheAnswerOwedRatherThanTheSeatHeld(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?")})
	rig.runner.Finish(Result{})
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}

	rig.resumer.err = errors.New("the model never answered")
	if d, err := rig.coordinator.TryResumeFromAnswer(
		t.Context(), "swe", chatReply(answerOnTheDM, "use main", nil)); err != nil || d != AnswerConsumed {
		t.Fatalf("TryResumeFromAnswer = %q, %v, want the answer recorded", d, err)
	}
	if got := rig.get("t1"); got.Status != StatusAnswered {
		t.Fatalf("status = %q, want the row back where the claim found it", got.Status)
	}
	held, awaits := rig.coordinator.SeatRuns("swe")
	if held || awaits {
		t.Fatalf("SeatRuns = held %v / awaiting %v, want neither: the run owes a "+
			"resume the coordinator retries, which holds no seat and waits on nobody",
			held, awaits)
	}
}

// ---------------------------------------------------------------------
// what the offer tells the dispatcher to do with the delivery
// ---------------------------------------------------------------------

// parkOnAQuestion drives one run to the state every case below starts from:
// the job asked a person something, the run is [StatusAwaiting], and the seat
// is free with a question open on it.
func parkOnAQuestion(t *testing.T, rig *coordRig) {
	t.Helper()
	rig.launch("t1")
	rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?"), Branch: "wip/t1"})
	rig.runner.Finish(Result{})
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if got := rig.get("t1"); got.Status != StatusAwaiting {
		t.Fatalf("status = %q, want the run parked on its question", got.Status)
	}
}

// answerFrom is one delivery carrying a person's reply, with an id of its own
// so the requeue budget can tell two messages apart.
func answerFrom(text string) *events.Event {
	ev := events.New(types.ExternalNotification{
		NotificationSource: "slack", SourceEventType: "message",
		Sender: "ana", Body: text,
	}, events.TraceContext{})
	// Delivered, so carrying the instant the queue stamped at its publish.
	ev.Timestamp = time.Now().UTC()
	return ev
}

// answerBudgetsFor is how many deliveries of one run this node holds a budget
// for.
func (c *Coordinator) answerBudgetsFor(handle, turnID string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.attempts[answerKey{handle: handle, turnID: turnID}])
}

// answerAttemptsFor is the failed-handoff count this node holds across every
// delivery of one run.
func (c *Coordinator) answerAttemptsFor(handle, turnID string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	total := 0
	for _, budget := range c.attempts[answerKey{handle: handle, turnID: turnID}] {
		total += budget.failures
	}
	return total
}

// A DELIVERY ANOTHER INBOUND ALREADY CLAIMED IS SPENT, NOT RUN.
//
// Two replies arriving together on one conversation both match the one parked
// run, and only one can claim it. The loser must not be handed back to the
// ordinary route: the run IS being resumed, by the winner, and a turn on this
// copy would answer a question that is already being answered.
func TestAnAnswerAnotherInboundAlreadyClaimedIsSpent(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	parkOnAQuestion(t, rig)
	// THE RACE ITSELF: the lookup finds the run awaiting and the claim
	// then loses the flip, which is what the winner taking it between the
	// two reads looks like from here.
	rig.coordinator.pending = lostClaimStore{PendingStore: rig.pending}

	disposition, err := rig.coordinator.TryResumeFromAnswer(
		t.Context(), "swe", chatReply(answerOnTheDM, "use main", answerFrom("use main")))
	if err != nil {
		t.Fatalf("TryResumeFromAnswer: %v", err)
	}
	if disposition != AnswerConsumed {
		t.Fatalf("disposition = %q, want %q: the run this delivery answers is "+
			"already being resumed by the inbound that won the claim",
			disposition, AnswerConsumed)
	}
}

// lostClaimStore answers every claim with "somebody else won it", while its
// lookup still matches: the race the at-most-once gate exists for.
type lostClaimStore struct{ PendingStore }

func (lostClaimStore) ClaimForResume(context.Context, string, Tail, Fence) (PendingRun, bool, error) {
	return PendingRun{}, false, nil
}

// A RECORD THE STORE COULD NOT WRITE HANDS THE ANSWER BACK.
//
// The ambiguous one, and the reason the ambiguity is resolved towards the run:
// a store that could not say whether the record landed is not a store that
// said no. Reported as "not the answer" — which is what an error used to mean
// at the dispatcher — the person's reply went on to be consumed as an
// unrelated turn while the run it was written for waited for a further
// message.
func TestARecordTheStoreCouldNotWriteHandsTheAnswerBack(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	parkOnAQuestion(t, rig)
	refuseTheRecord(rig)

	disposition, err := rig.coordinator.TryResumeFromAnswer(
		t.Context(), "swe", chatReply(answerOnTheDM, "use main", answerFrom("use main")))
	if err == nil {
		t.Fatal("a record that could not be written reported success")
	}
	if disposition != AnswerDeferred {
		t.Fatalf("disposition = %q, want %q: the record may or may not have "+
			"landed, and an answer that arrives twice is recoverable where one "+
			"that is spent is not", disposition, AnswerDeferred)
	}
	if got := rig.get("t1"); got.Status != StatusAwaiting {
		t.Fatalf("status = %q, want the run still waiting for this answer", got.Status)
	}
}

// A CLAIM THE STORE COULD NOT WRITE IS THE COORDINATOR'S TO RETRY.
//
// Past the record the delivery is spent: the answer is on the run, and a
// resume whose claim could not be written is one failed attempt of the series
// the coordinator retries on its own schedule — never a reason to hand the
// person's message back.
func TestAClaimTheStoreCouldNotWriteIsRetriedByTheCoordinator(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	parkOnAQuestion(t, rig)
	refusing := &refusingStore{inner: rig.pending, refuse: []string{"ClaimForResume"}}
	rig.coordinator.pending = refusing

	disposition, err := rig.coordinator.TryResumeFromAnswer(
		t.Context(), "swe", chatReply(answerOnTheDM, "use main", answerFrom("use main")))
	if err != nil || disposition != AnswerConsumed {
		t.Fatalf("disposition = %q, %v, want %q", disposition, err, AnswerConsumed)
	}
	if got := rig.get("t1"); got.Status != StatusAnswered {
		t.Fatalf("status = %q, want the answer recorded and its resume owed", got.Status)
	}
	if delays := rig.retries.delays(); !slices.Equal(delays, []time.Duration{answerRetrySeed}) {
		t.Fatalf("scheduled %v, want one retry after %s", delays, answerRetrySeed)
	}
	rig.coordinator.pending = rig.pending
	rig.fireRetries()
	if got := len(rig.resumer.calls()); got != 1 {
		t.Fatalf("resumed %d times once the claim could be written, want 1", got)
	}
}

// A RUN THAT IS TERMINALLY GONE HANDS ITS ANSWER BACK THROUGH ITS ROW, even on
// the inline attempt that still holds the delivery.
//
// The other half of the classification, and the half a requeue would turn into
// a loop with no end: these runs have been settled, announced and deleted, so
// nothing is coming back for the delivery. The reply is not swallowed with
// them: the ending lets it go before it deletes the row, and its copy reaches
// the seat as the ordinary message it is, once. The delivery itself is spent —
// it used to be handed on as the ordinary message instead, which needed the
// store to delete a row still holding the reply on the caller's word, and an
// ending that could not land left the reply both on the row and handed on.
func TestAnAnswerForATerminallyGoneRunGoesBackThroughItsRow(t *testing.T) {
	t.Parallel()
	for name, arrange := range map[string]func(*coordRig){
		// The claim was taken and could NOT be given back, so the run was
		// settled in its place rather than stranded in the claim.
		"a claim that could not be given back": func(rig *coordRig) {
			rig.resumer.err = errors.New("the model never answered")
			rig.coordinator.pending = &refusingStore{
				inner: rig.pending, refuse: []string{"ReleaseClaim"},
			}
		},
		// A row the launch path did not write: claimable, with nothing to
		// resume into, so the run is failed.
		"a row with no suspended conversation": func(rig *coordRig) {
			rig.coordinator.pending = statelessStore{PendingStore: rig.pending}
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newCoordRig(t)
			holds := rig.withHold()
			parkOnAQuestion(t, rig)
			arrange(rig)

			reply := answerFrom("use main")
			disposition, err := rig.coordinator.TryResumeFromAnswer(
				t.Context(), "swe", chatReply(answerOnTheDM, "use main", reply))
			if err != nil || disposition != AnswerConsumed {
				t.Fatalf("TryResumeFromAnswer = %q, %v, want %q: the answer is the run's, "+
					"and its ending carries the reply back", disposition, err, AnswerConsumed)
			}
			if got := rig.handedBack(); !slices.Equal(got, []string{declinedCopyID(reply.ID).String()}) {
				t.Fatalf("handed back %v, want the reply's copy exactly once", got)
			}
			rig.finished("t1")
			if failed := rig.failures(); len(failed) != 1 ||
				!strings.Contains(failed[0].Detail, "goes back to the seat") {
				t.Fatalf("announced %+v, want the one lost turn, saying its reply went back", failed)
			}
			if spent := rig.spentDeliveries(); len(spent) != 1 || spent[0].id != reply.ID.String() ||
				spent[0].publishedBefore != 0 {
				t.Fatalf("spent %+v, want the reply's own delivery spent before its copy went out", spent)
			}
			if holds.holding("swe") {
				t.Fatalf("the seat's inbox is held after the reply went back: %v", holds.log)
			}
		})
	}
}

// statelessStore hands back a claimed run with no suspended conversation on
// it, which is what a row this build's launch path did not write looks like:
// the resume has nothing to re-enter, and the run is failed as
// no_execute_state.
type statelessStore struct{ PendingStore }

func (s statelessStore) ClaimForResume(ctx context.Context, turnID string, tail Tail, fence Fence,
) (PendingRun, bool, error) {
	run, won, err := s.PendingStore.ClaimForResume(ctx, turnID, tail, fence)
	run.ExecuteState = nil
	return run, won, err
}

// THE HAND-BACK IS BOUNDED, and then the message is let go.
//
// Nothing outside this package bounds the loop: a run parked on a question
// stays matchable for ever, since the pause reaper only moves it to reseed, so
// a record that fails the same way every time would circle the seat's inbox
// for the life of the process. The budget is [MaxAnswerAttempts], and what
// happens at the end of it is the ordinary route: the run is left parked
// rather than destroyed, because every failure that gets here is a statement
// about THIS node. (The resume of an answer that WAS recorded has its own
// series under the same bound — see
// TestAnAnswerThatCannotBeResumedIsHandedBackAfterItsAttempts.)
func TestTheRequeueOfAnAnswerIsBounded(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	parkOnAQuestion(t, rig)
	refuseTheRecord(rig)
	delivery := answerFrom("use main")

	// Every attempt but the LAST asks for the delivery back.
	for attempt := 1; attempt < MaxAnswerAttempts; attempt++ {
		disposition, err := rig.coordinator.TryResumeFromAnswer(
			t.Context(), "swe", chatReply(answerOnTheDM, "use main", delivery))
		if err == nil {
			t.Fatalf("attempt %d: the record reported success", attempt)
		}
		if disposition != AnswerDeferred {
			t.Fatalf("attempt %d of %d: disposition = %q, want %q — the run is "+
				"still owed this answer", attempt, MaxAnswerAttempts,
				disposition, AnswerDeferred)
		}
	}

	disposition, _ := rig.coordinator.TryResumeFromAnswer(
		t.Context(), "swe", chatReply(answerOnTheDM, "use main", delivery))
	if disposition != AnswerNotMine {
		t.Fatalf("disposition = %q on attempt %d, want %q: a record that fails "+
			"for ever must not requeue for ever",
			disposition, MaxAnswerAttempts, AnswerNotMine)
	}
	if got := rig.get("t1"); got.Status != StatusAwaiting {
		t.Fatalf("status = %q, want the run still parked: a spent budget is this "+
			"node giving up on one message, not the turn being destroyed", got.Status)
	}
}

// AND EVERY MESSAGE GETS ITS OWN BUDGET.
//
// The count is per DELIVERY, not per run, because a person sending a second
// reply is a fresh attempt at the same question rather than another go at the
// same answer. Carried over, the last message's failures would spend the next
// one's chances — and a run whose node was briefly unable to resume it would
// answer nobody ever again.
func TestASecondMessageGetsItsOwnRequeueBudget(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	parkOnAQuestion(t, rig)
	refuseTheRecord(rig)

	first := answerFrom("use main")
	var last AnswerDisposition
	for attempt := 1; attempt <= MaxAnswerAttempts; attempt++ {
		last, _ = rig.coordinator.TryResumeFromAnswer(
			t.Context(), "swe", chatReply(answerOnTheDM, "use main", first))
	}
	if last != AnswerNotMine {
		t.Fatalf("the first message's budget did not run out (%q)", last)
	}
	// AND STAYS SPENT: a second copy of the same message does not buy the
	// same delivery a second budget.
	if disposition, _ := rig.coordinator.TryResumeFromAnswer(
		t.Context(), "swe", chatReply(answerOnTheDM, "use main", first)); disposition != AnswerNotMine {
		t.Fatalf("a further copy of a spent message was requeued again (%q)", disposition)
	}

	disposition, _ := rig.coordinator.TryResumeFromAnswer(
		t.Context(), "swe", chatReply(answerOnTheDM, "or the release branch", answerFrom("or the release branch")))
	if disposition != AnswerDeferred {
		t.Fatalf("disposition = %q, want %q: a different message is a new attempt "+
			"at the question and starts its own budget", disposition, AnswerDeferred)
	}
}

// AND TWO MESSAGES CIRCLING ONE RUN DO NOT RESET EACH OTHER.
//
// THE CASE THAT PROVES THE BOUND EXISTS. A budget per RUN — one slot holding
// the delivery it was counting — reset itself the moment a different message
// arrived, so two replies alternating on one parked run replaced each other's
// slot on every pass and neither ever reached [MaxAnswerAttempts]: both kept
// answering deferred, both kept coming back, and the loop the bound exists to
// end was reachable with two messages. A budget per (run, delivery) is the
// only shape that counts what the doc always claimed it counted.
func TestTwoMessagesCirclingOneRunBothRunOutOfBudget(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	parkOnAQuestion(t, rig)
	refuseTheRecord(rig)

	first, second := answerFrom("use main"), answerFrom("or the release branch")
	offer := func(delivery *events.Event) AnswerDisposition {
		t.Helper()
		disposition, _ := rig.coordinator.TryResumeFromAnswer(
			t.Context(), "swe", chatReply(answerOnTheDM, "use main", delivery))
		return disposition
	}

	// INTERLEAVED, which is how they arrive: each message is offered, fails,
	// is handed back and meets the other one on its way round.
	for attempt := 1; attempt < MaxAnswerAttempts; attempt++ {
		for name, delivery := range map[string]*events.Event{
			"first": first, "second": second,
		} {
			if got := offer(delivery); got != AnswerDeferred {
				t.Fatalf("the %s message on attempt %d of %d: disposition = %q, "+
					"want %q — its own budget is not spent yet",
					name, attempt, MaxAnswerAttempts, got, AnswerDeferred)
			}
		}
	}
	for name, delivery := range map[string]*events.Event{
		"first": first, "second": second,
	} {
		if got := offer(delivery); got != AnswerNotMine {
			t.Fatalf("the %s message on attempt %d: disposition = %q, want %q — "+
				"a second message must not buy the first one a fresh budget",
				name, MaxAnswerAttempts, got, AnswerNotMine)
		}
	}
}

// AND ONE RUN HOLDS ONLY SO MANY BUDGETS AT ONCE.
//
// The other half of "per (run, delivery)": a budget each means a table that
// grows with the messages a conversation carries, for as long as the run
// lives. [maxAnswerDeliveries] bounds it — and bounds it by REFUSING a new
// budget rather than by evicting a live one, because budgets evicting each
// other is the same unreachable bound the per-run slot had, at N messages
// instead of two. A SPENT budget is different and does make room: its delivery
// has already been let go to the ordinary route.
func TestOneRunHoldsABoundedNumberOfAnswerBudgets(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	parkOnAQuestion(t, rig)
	refuseTheRecord(rig)
	offer := func(delivery *events.Event) AnswerDisposition {
		t.Helper()
		disposition, _ := rig.coordinator.TryResumeFromAnswer(
			t.Context(), "swe", chatReply(answerOnTheDM, "use main", delivery))
		return disposition
	}

	live := make([]*events.Event, maxAnswerDeliveries)
	for i := range live {
		live[i] = answerFrom(fmt.Sprintf("reply %d", i))
		if got := offer(live[i]); got != AnswerDeferred {
			t.Fatalf("message %d of the run's %d budgets: disposition = %q, want %q",
				i, maxAnswerDeliveries, got, AnswerDeferred)
		}
	}

	// EVERY SLOT HOLDS A LIVE BUDGET, so this one is handled as the ordinary
	// message it looks like rather than given a budget that would have to
	// come out of somebody else's.
	crowd := answerFrom("and another thing")
	if got := offer(crowd); got != AnswerNotMine {
		t.Fatalf("disposition = %q, want %q: a run with %d messages already in "+
			"hand-back must not open an unbounded number more",
			got, AnswerNotMine, maxAnswerDeliveries)
	}
	if held := rig.coordinator.answerBudgetsFor("swe", "t1"); held != maxAnswerDeliveries {
		t.Fatalf("the run holds %d budgets, want at most %d", held, maxAnswerDeliveries)
	}

	// AND A SPENT ONE MAKES ROOM: the first message runs out its attempts,
	// which frees the slot the next one takes.
	for attempt := 1; attempt < MaxAnswerAttempts; attempt++ {
		offer(live[0])
	}
	if got := offer(live[0]); got != AnswerNotMine {
		t.Fatalf("the first message's own budget did not run out (%q)", got)
	}
	if got := offer(crowd); got != AnswerDeferred {
		t.Fatalf("disposition = %q, want %q: a spent budget leaves a slot for a "+
			"message that has not had one", got, AnswerDeferred)
	}
}

// AND THE BOUND IS A TOLERANCE, NOT ONLY A COUNT.
//
// The second clause: this node hands a message back for at most the run's own
// awaiting window — pause_ttl_seconds, the same number the pause reaper
// enforces on its box. A count on its own said nothing about how long the
// attempts covered, which is exactly what was wrong with spending 25 of them
// in milliseconds. Here the attempts are spread by the queue's own backoff
// (see [Dispatcher.answered]) and the window is what ends them: the ceiling is
// nowhere near reached and the message is let go all the same, because the
// engine has stopped being willing to wait for it.
func TestTheHandBackOfAnAnswerStopsAtTheRunsAwaitingWindow(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	parkOnAQuestion(t, rig)
	refuseTheRecord(rig)
	delivery := answerFrom("use main")

	if disposition, _ := rig.coordinator.TryResumeFromAnswer(
		t.Context(), "swe", chatReply(answerOnTheDM, "use main", delivery),
	); disposition != AnswerDeferred {
		t.Fatalf("the first attempt answered %q, want %q", disposition, AnswerDeferred)
	}

	// The attempts are spaced, so time passes between them — and this run's
	// window is DefaultPauseTTL, which is what the rig's box was attached
	// with.
	rig.now = rig.now.Add(DefaultPauseTTL + time.Second)

	disposition, _ := rig.coordinator.TryResumeFromAnswer(
		t.Context(), "swe", chatReply(answerOnTheDM, "use main", delivery))
	if disposition != AnswerNotMine {
		t.Fatalf("disposition = %q after the run's whole awaiting window, want "+
			"%q: %d of its %d attempts were still unspent, and a count is not "+
			"a tolerance", disposition, AnswerNotMine, MaxAnswerAttempts-2,
			MaxAnswerAttempts)
	}
}

// AND A HELD SEAT'S HAND-BACK IS COUNTED LIKE ANY OTHER.
//
// It once was not: a held seat PARKED a delivery it did not consume — an
// immediate republish, at a rate nothing bounds — so a charge there spent the
// whole budget inside one held run's park loop. An answer still owed is never
// parked now, because a republish lands at the tail of the inbox, behind the
// person's next message; it is handed back by deferral wherever the seat
// stands, spaced by the seat host's renew, and the bound that ends it there
// has to end it here too.
func TestAHeldSeatsHandBackIsCountedLikeAnyOther(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	parkOnAQuestion(t, rig)
	// A SECOND RUN OF THE SAME SEAT, holding it while the first waits for a
	// person: the one shape where both counts are non-zero at once.
	rig.launch("t2")
	if err := rig.coordinator.OnStarted(t.Context(), types.ExecutorLaunched{
		Agent: sweID, AgentHandle: "swe", TurnID: "t2",
	}); err != nil {
		t.Fatalf("OnStarted: %v", err)
	}
	if held, awaits := rig.coordinator.SeatRuns("swe"); !held || !awaits {
		t.Fatalf("SeatRuns = %v, %v, want a seat both held and awaiting", held, awaits)
	}
	refuseTheRecord(rig)

	delivery := answerFrom("use main")
	for attempt := 1; attempt < MaxAnswerAttempts; attempt++ {
		disposition, _ := rig.coordinator.TryResumeFromAnswer(
			t.Context(), "swe", chatReply(answerOnTheDM, "use main", delivery))
		if disposition != AnswerDeferred {
			t.Fatalf("pass %d: disposition = %q, want %q", attempt, disposition, AnswerDeferred)
		}
	}
	if disposition, _ := rig.coordinator.TryResumeFromAnswer(
		t.Context(), "swe", chatReply(answerOnTheDM, "use main", delivery)); disposition != AnswerNotMine {
		t.Fatalf("disposition = %q on attempt %d, want %q: the held seat's hand-back is "+
			"bounded like every other", disposition, MaxAnswerAttempts, AnswerNotMine)
	}
}

// AND A COUNT NEVER OUTLIVES THE RUN IT IS ABOUT.
//
// The count is this process's own memory, so the one thing it must not do is
// outlive its run: an entry per parked run this node ever failed to resume,
// kept for the life of the process, is a leak. It goes at the two moments no
// further delivery can be offered to that run here — the record being deleted,
// which is the one place a run ends, and the seat being handed on, after which
// the successor gets a clean set of attempts. Neither moment goes back through
// the offer, so neither is covered by what the offer itself clears.
func TestAFinishedRunDropsItsRequeueCount(t *testing.T) {
	t.Parallel()
	for name, finish := range map[string]func(*testing.T, *coordRig){
		// THE RUN ENDS somewhere else entirely: the seat leaves the
		// company while its run is still parked on a question, and the
		// retirement deletes every record it had — which is the one
		// place a run ends and the one place the count can be dropped
		// with it.
		"a run whose record is deleted": func(t *testing.T, rig *coordRig) {
			t.Helper()
			if _, err := rig.coordinator.RetireSeat(t.Context(), sweSeat(), "swe", "node-a:1", 3); err != nil {
				t.Fatalf("RetireSeat: %v", err)
			}
		},
		"a seat handed on": func(_ *testing.T, rig *coordRig) {
			rig.coordinator.ReleaseSeat("swe")
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newCoordRig(t)
			parkOnAQuestion(t, rig)
			refuseTheRecord(rig)
			if _, err := rig.coordinator.TryResumeFromAnswer(
				t.Context(), "swe", chatReply(answerOnTheDM, "use main", answerFrom("use main"))); err == nil {
				t.Fatal("the record reported success")
			}
			if counted := rig.coordinator.answerAttemptsFor("swe", "t1"); counted != 1 {
				t.Fatalf("the failed handoff was counted %d times, want once", counted)
			}

			finish(t, rig)

			if counted := rig.coordinator.answerAttemptsFor("swe", "t1"); counted != 0 {
				t.Fatalf("%d counted failures were left behind for a run nothing "+
					"will ever offer a delivery to again", counted)
			}
		})
	}
}

// A run whose box was reclaimed must not be read as one that can continue in a
// working tree that is gone — git is the durable state and the answer's text
// has to say so.
func TestAnAnswerAfterTheBoxWasReclaimedSaysToReseedFromGit(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?"), Branch: "wip/t1"})
	rig.runner.Finish(Result{})
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	// The reaper expires the pause while the question waits.
	rig.now = rig.now.Add(DefaultPauseTTL + time.Second)
	rig.tick()

	if _, err := rig.coordinator.TryResumeFromAnswer(
		t.Context(), "swe", chatReply(answerOnTheDM, "use main", nil)); err != nil {
		t.Fatalf("TryResumeFromAnswer: %v", err)
	}
	calls := rig.resumer.calls()
	if len(calls) != 1 {
		t.Fatalf("resumed %d times, want 1", len(calls))
	}
	if asked := askedOf(calls[0]); asked.BoxKept {
		t.Fatalf("the answer promises a box that no longer exists: %+v", asked)
	} else if asked.Branch != "wip/t1" {
		t.Fatalf("the answer does not name the branch holding the work: %+v", asked)
	}
}

// A PARKED RUN'S BRANCH IS A BRANCH. It is what a re-seeded run is told to
// check out, and it was taken from the run's first delivered ref — which is a
// pull request's URL whenever the run opened one, so the brief said "check
// out the existing branch `https://…/pull/42`", which git cannot. It is the
// branch the ask recorded, and nothing the run delivered stands in for it. A
// branch git would refuse never reaches the row: the ask is refused to the run
// that named it ([TestAnAskIsRefusedWithEveryFaultAtOnce]).
func TestAParkedRunsBranchIsNeverAPullRequestURL(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		recorded, want string
	}{
		"the ask recorded one":  {recorded: "wip/t1", want: "wip/t1"},
		"the ask recorded none": {recorded: "", want: ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			rig.launch("t1")
			rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?"), Branch: tc.recorded})
			rig.runner.Finish(Result{
				DeliveredRefs: []string{"https://github.com/acme/api/pull/42"},
			})
			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			if got := rig.get("t1").Branch; got != tc.want {
				t.Fatalf("the parked branch is %q, want %q", got, tc.want)
			}

			// And what the re-seed is told once the box is gone.
			rig.now = rig.now.Add(DefaultPauseTTL + time.Second)
			rig.tick()
			if _, err := rig.coordinator.TryResumeFromAnswer(
				t.Context(), "swe", chatReply(answerOnTheDM, "use main", nil)); err != nil {
				t.Fatalf("TryResumeFromAnswer: %v", err)
			}
			calls := rig.resumer.calls()
			if len(calls) != 1 {
				t.Fatalf("resumed %d times, want 1", len(calls))
			}
			if branch := askedOf(calls[0]).Branch; branch != tc.want {
				t.Errorf("the re-seed is pointed at branch %q, want %q", branch, tc.want)
			}
		})
	}
}

// A zero TTL means "never hold a blocked box": tear it down the moment the run
// blocks, and re-seed from the branch when the answer comes.
func TestAZeroPauseTtlTearsTheBoxDownTheMomentTheRunBlocks(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")
	if err := rig.pending.AttachSandbox(t.Context(), "t1", BoxRef{
		SandboxID: run.SandboxID, Harness: "claude-code", PauseTTLSec: 0,
	}, Fence{}); err != nil {
		t.Fatalf("AttachSandbox: %v", err)
	}
	rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?")})
	rig.runner.Finish(Result{})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if killed := rig.provider.KilledIDs(); len(killed) != 1 {
		t.Fatalf("killed %v, want the box reclaimed immediately", killed)
	}
	if got := rig.get("t1"); got.Status != StatusReseed {
		t.Fatalf("status = %q, want %q", got.Status, StatusReseed)
	}
}

// The question reaches the engine's audited announcement path; the sandbox
// never posts anything itself.
func TestAParkedQuestionIsAnnounced(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.ask("t1", Ask{Question: "which branch?", To: AskToTeam, Decision: choosing("which branch?")})
	rig.runner.Finish(Result{})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	rig.queue.mu.Lock()
	defer rig.queue.mu.Unlock()
	var found *types.ExecutorAsked
	for _, p := range rig.queue.published {
		if ask, ok := p.event.Data.(*types.ExecutorAsked); ok {
			found = ask
		}
	}
	if found == nil {
		t.Fatal("no clarification was announced")
	}
	if found.Question != "which branch?" || found.Audience != "team" {
		t.Fatalf("announcement = %+v", found)
	}
	// THE ANNOUNCEMENT NAMES THE CONVERSATION — the same value the answer
	// is matched on, and the same one the resume reports back through.
	// This event is read for display, and the durable thread is what a
	// person reading the feed means by the run's conversation; the
	// partition it was launched from is the row's business, not theirs.
	if found.ConversationKey != "chat:D1" {
		t.Fatalf("the announcement names %q, want the conversation the run reports to",
			found.ConversationKey)
	}
}

// A question with a credential in it becomes an announcement anyone can read.
func TestAnAnnouncedQuestionIsRedacted(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	secret := "glpat-" + strings.Repeat("e", 20)
	rig.ask("t1", Ask{Question: "is " + secret + " the right token?", To: AskToRequester, Decision: choosing("is " + secret + " the right token?")})
	rig.runner.Finish(Result{})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	rig.queue.mu.Lock()
	defer rig.queue.mu.Unlock()
	for _, p := range rig.queue.published {
		if ask, ok := p.event.Data.(*types.ExecutorAsked); ok {
			if strings.Contains(ask.Question, secret) {
				t.Fatalf("a credential was announced: %q", ask.Question)
			}
			return
		}
	}
	t.Fatal("no clarification was announced")
}

// The findings become a tool message published as a phase record.
func TestTheResumeAnswerIsRedacted(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	secret := "ghp_" + strings.Repeat("b", 36)
	rig.runner.Finish(Result{Success: true, Text: "cloned with " + secret})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	calls := rig.resumer.calls()
	if len(calls) != 1 {
		t.Fatalf("resumed %d times", len(calls))
	}
	if strings.Contains(calls[0].Answer, secret) {
		t.Fatalf("a credential reached the resumed conversation: %q", calls[0].Answer)
	}
}

// An unreadable store must not swallow an ordinary message — ON A SEAT WITH
// NOTHING AWAITING AN ANSWER, which is the half of that rule that survived.
//
// The fail-open is conditional now, and this is the condition: nothing here is
// owed the delivery, so there would be nothing for a hand-back to come back
// to, and on a company with no parked runs at all that is every message a seat
// receives. The other half — an awaiting run the store could not name — is
// deferred instead; see [Coordinator.answerLookupFailed] and the dispatcher
// case that drives both.
func TestAnUnreadableAnswerLookupFallsThroughToNormalHandling(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	coordinator, err := NewCoordinator(CoordinatorOptions{
		Fleet:    fleetOf(nil),
		Pushes:   &pushSpy{},
		Answers:  rigAnswers(),
		Lease:    leased(rigLease),
		Audience: &audienceSpy{},
		Queue:    rig.queue, Pending: brokenStore{}, Manager: rig.manager, Resume: rig.resumer,
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	if _, awaits := coordinator.SeatRuns("swe"); awaits {
		t.Fatal("the seat reports a run awaiting an answer, which is the other half")
	}
	disposition, err := coordinator.TryResumeFromAnswer(t.Context(), "swe", chatReply(answerOnTheDM, "hello", nil))
	if err != nil {
		t.Fatalf("TryResumeFromAnswer: %v", err)
	}
	if disposition != AnswerNotMine {
		t.Fatalf("an unreadable store answered %q rather than %q, and swallowed "+
			"an ordinary message", disposition, AnswerNotMine)
	}
}

// AND A SEAT THAT IS OWED ONE HANDS THE MESSAGE BACK INSTEAD.
//
// The budget is the matched run's, under a key naming the SEAT, because the
// run is the thing this path could not read: the count is what stops a store
// that is down for good holding a person's reply for ever, and the message is
// let go to the ordinary route at the end of it exactly as a matched run's is.
func TestAnUnreadableLookupOnAnAwaitingSeatIsBounded(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	parkOnAQuestion(t, rig)
	rig.coordinator.pending = &refusingStore{
		inner: rig.pending, refuse: []string{"ListActiveForSeat"},
	}
	delivery := answerFrom("use main")

	for attempt := 1; attempt < MaxAnswerAttempts; attempt++ {
		disposition, err := rig.coordinator.TryResumeFromAnswer(
			t.Context(), "swe", chatReply(answerOnTheDM, "use main", delivery))
		if disposition != AnswerDeferred {
			t.Fatalf("attempt %d of %d: disposition = %q, want %q — a run on "+
				"this seat is awaiting an answer and only the row could not be "+
				"read", attempt, MaxAnswerAttempts, disposition, AnswerDeferred)
		}
		if err == nil {
			t.Fatalf("attempt %d reported no error: the hand-back is a nak, and "+
				"a nak with no cause says nothing at all", attempt)
		}
	}
	if disposition, _ := rig.coordinator.TryResumeFromAnswer(
		t.Context(), "swe", chatReply(answerOnTheDM, "use main", delivery),
	); disposition != AnswerNotMine {
		t.Fatalf("disposition = %q on attempt %d, want %q: a store that never "+
			"answers must not hold a person's reply for ever",
			disposition, MaxAnswerAttempts, AnswerNotMine)
	}
}

// brokenStore fails every read. Embedded so it satisfies the interface while
// overriding only what the test exercises.
type brokenStore struct{ PendingStore }

func (brokenStore) ListActiveForSeat(context.Context, string) ([]PendingRun, error) {
	return nil, fmt.Errorf("store unreachable")
}

// ---------------------------------------------------------------------
// restart recovery
// ---------------------------------------------------------------------

// The waiter then drives the recovered job to completion.
func TestClaimingASeatReParksItsRunningJobs(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")

	if err := rig.recoverSeat(t.Context(), "node-a:1", 7); err != nil {
		t.Fatalf("RecoverSeat: %v", err)
	}
	if !rig.coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("a running job did not re-park its seat")
	}
	if got := rig.get("t1"); got.Owner != "node-a:1" || got.OwnerEpoch != 7 {
		t.Fatalf("ownership = %q/%d, want the claiming node's", got.Owner, got.OwnerEpoch)
	}
}

// Nothing will ever pick up a resumed row — the at-most-once claim already
// flipped, so a redelivered completion is refused — and its box sits paused.
func TestClaimingASeatReapsATailTheDeadOwnerAbandoned(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")
	if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1", CompletionTail(run.LaunchID), rigLease); err != nil || !won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}

	if err := rig.recoverSeat(t.Context(), "node-b:1", 9); err != nil {
		t.Fatalf("RecoverSeat: %v", err)
	}
	rig.finished("t1")
	if killed := rig.provider.KilledIDs(); len(killed) != 1 || killed[0] != run.SandboxID {
		t.Fatalf("killed %v, want the abandoned box reclaimed", killed)
	}
	if rig.coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("the seat was parked on a tail nothing will ever finish")
	}
}

// A person's answer can arrive days later; the run waits for it.
func TestClaimingASeatLeavesAParkedRunForItsAnswer(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.ask("t1", whichBranch())
	if err := rig.pending.MarkAwaiting(t.Context(), "t1", Clarification{AskedAt: rig.now}); err != nil {
		t.Fatalf("MarkAwaiting: %v", err)
	}

	if err := rig.recoverSeat(t.Context(), "node-a:1", 1); err != nil {
		t.Fatalf("RecoverSeat: %v", err)
	}
	if got := rig.get("t1"); got.Status != StatusAwaiting {
		t.Fatalf("status = %q, want it left waiting", got.Status)
	}
	held, awaits := rig.coordinator.SeatRuns("swe")
	if held {
		t.Fatal("a seat waiting on a person cannot receive their answer while parked")
	}
	// AND THE NEW OWNER INHERITS THE OPEN QUESTION. The count went with the
	// node that parked the run; this is the only place the successor can
	// learn of it, and without it the answer lands on a seat that believes
	// nothing is waiting and is run as an unrelated turn.
	if !awaits {
		t.Fatal("the seat's new owner did not inherit the question the run is waiting on")
	}
	if killed := rig.provider.KilledIDs(); len(killed) != 0 {
		t.Fatalf("recovery killed %v out from under a waiting run", killed)
	}
}

// A detached run belongs to its row, not to this process. Reaping the box on
// release would destroy work the successor is about to resume.
func TestReleasingASeatTearsNothingDown(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)

	rig.coordinator.ReleaseSeat("swe")

	if rig.coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("a released seat is still tracked here")
	}
	if killed := rig.provider.KilledIDs(); len(killed) != 0 {
		t.Fatalf("releasing a seat killed %v", killed)
	}
	if got := rig.get("t1"); got.Status != StatusRunning || got.SandboxID != run.SandboxID {
		t.Fatalf("the row was disturbed: %+v", got)
	}
}

// EVERY COLLABORATOR IS REQUIRED, and a missing one is refused by name. The
// resumer is among them: every node that builds a coordinator runs the engine a
// completion resumes into, and "not on this node" is the resumer's answer. And
// a taker lease comes with its holder, held to what a run's row carries of one:
// a holder named on a capture with no lease behind it reads as a taker gone,
// and one past its bound has every capture refused at its stamp and never
// kept.
//
// Mutation: drop a name from the refusal, build a coordinator with a holder and
// no lease store or a lease store and no holder, or one whose incarnation is
// past its bound, and a check below goes red.
func TestACoordinatorNeedsItsCollaborators(t *testing.T) {
	t.Parallel()
	_, err := NewCoordinator(CoordinatorOptions{})
	if err == nil {
		t.Fatal("a coordinator with no queue, store, manager or resumer was accepted")
	}
	for _, field := range []string{"Queue", "Pending", "Manager", "Resume", "Audience", "Pushes", "Answers",
		"Fleet"} {
		if !strings.Contains(err.Error(), "CoordinatorOptions."+field) {
			t.Errorf("the refusal does not name CoordinatorOptions.%s: %v", field, err)
		}
	}

	rig := newCoordRig(t)
	if _, err := NewCoordinator(CoordinatorOptions{
		Fleet:    fleetOf(nil),
		Pushes:   &pushSpy{},
		Audience: &audienceSpy{}, Answers: rigAnswers(),
		Queue: rig.queue, Pending: rig.pending, Manager: rig.manager,
	}); err == nil || !strings.Contains(err.Error(), "CoordinatorOptions.Resume") ||
		strings.Contains(err.Error(), "CoordinatorOptions.Answers") {
		t.Fatalf("a coordinator with no resumer = %v, want it refused naming Resume", err)
	}
	// AND ONE THAT CANNOT READ WHAT A RUN PUSHED: it would hand every run
	// given a repository back saying nothing of its pushes, which its report
	// reads as none.
	if _, err := NewCoordinator(CoordinatorOptions{
		Fleet:    fleetOf(nil),
		Audience: &audienceSpy{}, Resume: &resumeSpy{}, Answers: rigAnswers(),
		Queue: rig.queue, Pending: rig.pending, Manager: rig.manager,
	}); err == nil || !strings.Contains(err.Error(), "CoordinatorOptions.Pushes") {
		t.Fatalf("a coordinator with no reader of a run's pushes = %v, want it refused naming Pushes", err)
	}
	// AND A TAKER LEASE WITH NO HOLDER, OR A HOLDER PAST WHAT A ROW CARRIES: a
	// lease is held under the process's incarnation. A holder with no lease
	// store is built, and names the clock of what it stamps (rowclock.go).
	for _, c := range []struct {
		name        string
		incarnation string
		takers      TakerLeases
	}{
		{name: "a lease store with no holder", takers: memory.New()},
		{name: "a holder past what a row carries of one", takers: memory.New(),
			incarnation: "node-a:" + strings.Repeat("9", maxIncarnationBytes)},
	} {
		if _, err := NewCoordinator(CoordinatorOptions{
			Fleet:  fleetOf(nil),
			Pushes: &pushSpy{}, Audience: &audienceSpy{}, Resume: &resumeSpy{}, Answers: rigAnswers(),
			Queue: rig.queue, Pending: rig.pending, Manager: rig.manager,
			Incarnation: c.incarnation, Takers: c.takers,
		}); err == nil || !strings.Contains(err.Error(), "CoordinatorOptions.Incarnation") {
			t.Errorf("a coordinator built with %s = %v, want it refused naming Incarnation", c.name, err)
		}
	}
	for _, incarnation := range []string{"node-a:1", ""} {
		c, err := NewCoordinator(CoordinatorOptions{
			Fleet:  fleetOf(nil),
			Pushes: &pushSpy{}, Audience: &audienceSpy{}, Resume: &resumeSpy{}, Answers: rigAnswers(),
			Queue: rig.queue, Pending: rig.pending, Manager: rig.manager, Incarnation: incarnation,
		})
		if err == nil {
			t.Cleanup(c.Stop)
		}
		switch {
		case err != nil:
			t.Errorf("a coordinator built with holder %q and no lease store = %v, want it built", incarnation, err)
		case c.incarnation == "" || (incarnation != "" && c.incarnation != incarnation):
			t.Errorf("a coordinator built with holder %q names its clock %q, want the holder, or one of its "+
				"own: an empty clock is nobody's (rowclock.go)", incarnation, c.incarnation)
		}
	}
}

// A BOX IS RECLAIMED EVEN WHEN THE CALLER'S CONTEXT IS ALREADY DEAD.
//
// teardown is reached from settleFailed and resumeAndSettle — right after a
// failure — and from the queue handler a drain cancels, so the context that
// got here is very often the cancellation being undone. Inheriting it makes
// both calls no-ops: the box is held with the row's record of it already
// cleared, and Kill's wait for the process group is what stops removeBox
// racing the dying wrapper's writes.
//
// The two siblings — abandon() and Manager.discard() — already detach, with
// comments saying why. This one did not.
func TestAFailedRunsBoxIsReclaimedOnADeadContext(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")
	if run.SandboxID == "" {
		t.Fatal("the fixture launched no box to reclaim")
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	rig.coordinator.settleFailed(ctx, run, types.ExecutorFailureCollect,
		"the box could not be read back")

	if killed := rig.provider.KilledIDs(); !slices.Contains(killed, run.SandboxID) {
		t.Fatalf("killed %v, want the failed run's box %q: it will run to its "+
			"TTL with nothing left to collect it", killed, run.SandboxID)
	}
	// And the run's record is gone, so nothing later thinks there is still a
	// box to talk to. The delete ran on the same detached context as the
	// kill: on the dead one it would have been a no-op.
	rig.finished("t1")
}

// ---------------------------------------------------------------------
// ending a run
// ---------------------------------------------------------------------

// A SUSPENSION WITH NOWHERE TO GO IS SETTLED, NOT MARKED. The job is already
// executing in its box, and a record merely marked failed is read by no
// recovery pass and polled by no waiter: the box ran on, held, with nothing
// left to reclaim it.
func TestFailingARunThatCouldNotSuspendReclaimsItsBox(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launching("t1")
	rig.coordinator.countRun("swe", StatusRunning)

	if _, err := rig.coordinator.FailRun(t.Context(), "swe", "t1", rig.get("t1").LaunchID, Fence{}, time.Time{},
		types.ExecutorFailureSuspensionUnrecorded, "the conversation could not be written"); err != nil {
		t.Fatalf("FailRun: %v", err)
	}
	if killed := rig.provider.KilledIDs(); len(killed) != 1 || killed[0] != run.SandboxID {
		t.Fatalf("killed %v, want the running job's box %q reclaimed", killed, run.SandboxID)
	}
	rig.finished("t1")
	if rig.coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("the seat stayed parked on a run that never suspended")
	}
	failed := rig.failures()
	if len(failed) != 1 || failed[0].Reason != types.ExecutorFailureSuspensionUnrecorded {
		t.Fatalf("failures = %+v, want one %q", failed, types.ExecutorFailureSuspensionUnrecorded)
	}
}

// A SUSPENSION REPORTED AS UNWRITTEN CAN HAVE LANDED. A store write that
// times out after it committed leaves the run running with its conversation on
// the record, which is an ordinary suspended run the completion poll resumes.
// Only a run still launching is one nothing else will act on, so only that one
// is settled; settling this one would destroy a turn that is fine.
func TestFailingARunWhoseSuspensionLandedLeavesItAlone(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")

	if _, err := rig.coordinator.FailRun(t.Context(), "swe", "t1", rig.get("t1").LaunchID, Fence{}, time.Time{},
		types.ExecutorFailureSuspensionUnrecorded, "the write timed out"); err != nil {
		t.Fatalf("FailRun: %v", err)
	}
	if got := rig.get("t1"); got.Status != StatusRunning || got.SandboxID != run.SandboxID {
		t.Fatalf("the suspended run was disturbed: %+v", got)
	}
	if killed := rig.provider.KilledIDs(); len(killed) != 0 {
		t.Fatalf("killed %v: a suspended run's box was reclaimed", killed)
	}
	if failed := rig.failures(); len(failed) != 0 {
		t.Fatalf("announced %+v for a run that is still resumable", failed)
	}
}

// staleRead answers the run as it was read before it ended.
type staleRead struct {
	PendingStore
	run PendingRun
}

func (s staleRead) Get(context.Context, string) (PendingRun, bool, error) { return s.run, true, nil }

// A RUN ENDED BETWEEN ITS READ AND ITS ENDING GOES BY THE SEAT AS WELL: where the seat went
// meanwhile, its next holder ended it, and the caller hands the turn's messages on.
//
// Mutation: judge the seat only as the run is read.
func TestFailingARunTheNextHolderEndsMeanwhileSaysTheSeatIsLost(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]bool{"the seat held": true, "the seat lost": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			rig.launching("t1")
			run := rig.get("t1")
			fail := func() (bool, error) {
				return rig.coordinator.FailRun(t.Context(), "swe", "t1", run.LaunchID, Fence{}, time.Time{},
					types.ExecutorFailureSuspensionUnrecorded, "too long")
			}
			if ours, err := fail(); err != nil || !ours {
				t.Fatalf("the premise: FailRun = %v, %v", ours, err)
			}
			rig.coordinator.pending = staleRead{rig.pending, run}
			asked := 0
			rig.coordinator.lease = func(string) (Fence, bool) { asked++; return Fence{}, held || asked == 1 }
			if ours, err := fail(); ours || errors.Is(err, ErrSeatNotHeld) == held {
				t.Errorf("FailRun = %v, %v; want a run somebody else ended, and the seat lost %v", ours, err, !held)
			}
		})
	}
}

// A run that is already gone was settled by somebody else, who reclaimed its
// box and said so.
func TestFailingARunThatIsAlreadyGoneDoesNothing(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	if ours, err := rig.coordinator.FailRun(t.Context(), "swe", "never-launched", "the job before", Fence{}, time.Time{},
		types.ExecutorFailureSuspensionUnrecorded, "gone"); err != nil || ours {
		t.Fatalf("FailRun of a missing run = %v, %v; want it somebody else's", ours, err)
	}
	if killed := rig.provider.KilledIDs(); len(killed) != 0 {
		t.Fatalf("killed %v for a run that does not exist", killed)
	}
	if failed := rig.failures(); len(failed) != 0 {
		t.Fatalf("announced %+v for a run that does not exist", failed)
	}
}

// THE REMOVED SEAT'S RUNS END WITH ITS MAILBOX. Every one of them, whatever
// it was doing: a resume needs the seat in the company, an answer arrives on
// an inbox that is being deleted, and a completion is routed to a control
// topic that goes with it. Left alone they stayed in the ageless bucket for
// good, a running job's box kept alive by the waiter on every tick.
func TestRetiringASeatEndsEveryRunItHeld(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	running := rig.launch("running")
	launching := rig.launching("launching")
	parked := rig.launch("parked")
	rig.ask("parked", whichBranch())
	if err := rig.pending.MarkAwaiting(t.Context(), "parked", Clarification{AskedAt: rig.now}); err != nil {
		t.Fatalf("MarkAwaiting: %v", err)
	}
	if err := rig.pending.MarkBoxPaused(t.Context(), "parked", parked.LaunchID, rig.now); err != nil {
		t.Fatalf("MarkBoxPaused: %v", err)
	}
	claimed := rig.launch("claimed")
	if _, won, err := rig.pending.ClaimForResume(t.Context(), "claimed",
		CompletionTail(claimed.LaunchID), rigLease); err != nil || !won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	rig.launch("reseed")
	rig.ask("reseed", Ask{Question: "still?", To: AskToRequester, Decision: choosing("still?")})
	if err := rig.pending.MarkAwaiting(t.Context(), "reseed", Clarification{AskedAt: rig.now}); err != nil {
		t.Fatalf("MarkAwaiting: %v", err)
	}
	if won, err := rig.pending.ExpirePause(t.Context(), "reseed"); err != nil || !won {
		t.Fatalf("ExpirePause = %v, %v", won, err)
	}
	// A colleague's run on another seat is none of this retirement's.
	otherBox, err := rig.provider.Create(t.Context(), Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := rig.pending.BeginLaunch(t.Context(), PendingRun{
		TurnID: "colleague", AgentHandle: "pm", CreatedAt: rig.now,
	}, Fence{}); err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if err := rig.pending.AttachSandbox(t.Context(), "colleague",
		BoxRef{SandboxID: otherBox.ID()}, Fence{}); err != nil {
		t.Fatalf("AttachSandbox: %v", err)
	}
	rig.coordinator.countRun("swe", StatusRunning)

	if _, err := rig.coordinator.RetireSeat(t.Context(), sweSeat(), "swe", "retirement:1", 12); err != nil {
		t.Fatalf("RetireSeat: %v", err)
	}
	for _, id := range []string{"running", "launching", "parked", "claimed", "reseed"} {
		rig.finished(id)
	}
	killed := rig.provider.KilledIDs()
	for _, box := range []string{running.SandboxID, launching.SandboxID, parked.SandboxID, claimed.SandboxID} {
		if !slices.Contains(killed, box) {
			t.Errorf("killed %v, missing box %q", killed, box)
		}
	}
	if slices.Contains(killed, otherBox.ID()) {
		t.Fatalf("retiring one seat killed another seat's box %q", otherBox.ID())
	}
	if got := rig.get("colleague"); got.AgentHandle != "pm" {
		t.Fatalf("another seat's run was disturbed: %+v", got)
	}
	failed := rig.failures()
	if len(failed) != 5 {
		t.Fatalf("announced %d lost runs, want one for each of the seat's five", len(failed))
	}
	for _, f := range failed {
		if f.Reason != types.ExecutorFailureSeatRemoved || f.AgentHandle != "swe" {
			t.Errorf("announcement %+v, want reason %q for seat swe", f, types.ExecutorFailureSeatRemoved)
		}
	}
	if rig.coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("the retired seat is still tracked as busy")
	}
}

// A RETIREMENT ENDS THE RUNS OF THE SEAT IT NAMES BY ID, AND NO OTHER'S. The
// mailbox it retires may have been found on the broker alone, with no handle
// recorded, and a retirement that selected by the handle it held found none of
// the seat's runs and let their subscriptions go from under them. Nor is a
// handle what a seat is: the same one under a renamed organisation is another
// seat, whose runs are not this retirement's to end. The handle the runs carry
// is what the announcement and this node's own bookkeeping name.
func TestRetiringASeatByItsIDEndsItsRunsAndNoNamesakes(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	running := rig.launch("running")
	namesakeBox, err := rig.provider.Create(t.Context(), Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := rig.pending.BeginLaunch(t.Context(), PendingRun{
		TurnID: "namesake", AgentHandle: "swe", AgentID: uuid.NewString(), CreatedAt: rig.now,
	}, Fence{}); err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if err := rig.pending.AttachSandbox(t.Context(), "namesake",
		BoxRef{SandboxID: namesakeBox.ID()}, Fence{}); err != nil {
		t.Fatalf("AttachSandbox: %v", err)
	}
	rig.coordinator.countRun("swe", StatusRunning)

	if _, err := rig.coordinator.RetireSeat(t.Context(), sweSeat(), "", "retirement:1", 12); err != nil {
		t.Fatalf("RetireSeat: %v", err)
	}
	rig.finished("running")
	killed := rig.provider.KilledIDs()
	if !slices.Contains(killed, running.SandboxID) {
		t.Fatalf("killed %v: the retired seat's box %q is still held", killed, running.SandboxID)
	}
	if slices.Contains(killed, namesakeBox.ID()) {
		t.Fatalf("retiring a seat by its id killed box %q of another seat with the same handle",
			namesakeBox.ID())
	}
	if got := rig.get("namesake"); got.Status != StatusLaunching {
		t.Fatalf("another seat with the same handle had its run disturbed: %+v", got)
	}
	failed := rig.failures()
	if len(failed) != 1 || failed[0].Reason != types.ExecutorFailureSeatRemoved || failed[0].AgentHandle != "swe" {
		t.Fatalf("announced %+v, want the one run lost as %q under the handle it ran as",
			failed, types.ExecutorFailureSeatRemoved)
	}
	if rig.coordinator.SeatHeldBySandbox("swe") {
		t.Fatal("the retired seat is still tracked as busy under the handle its runs carried")
	}
}

// The retirement holds the seat's lease for a budget, and the lease is the
// only thing keeping a returning seat's owner off these records. Work its
// context no longer covers is reported rather than done, so the retirement is
// retried instead of deleting records outside the lease that protects them.
func TestRetiringASeatStopsWhenItsBudgetEnds(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := rig.coordinator.RetireSeat(ctx, sweSeat(), "swe", "retirement:1", 12); err == nil {
		t.Fatal("a retirement past its budget reported every run ended")
	}
	if got := rig.get("t1"); got.Status != StatusRunning {
		t.Fatalf("status = %q: a run was ended outside the retirement's lease", got.Status)
	}
	if killed := rig.provider.KilledIDs(); len(killed) != 0 {
		t.Fatalf("killed %v outside the retirement's lease", killed)
	}
}

// A run a newer lease has claimed belongs to that lease's holder, and neither
// a recovery nor a retirement under an older one may kill its box.
func TestEndingARunNeverReachesANewerLeasesBox(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launching("t1")
	if won, err := rig.pending.ClaimOwnership(t.Context(), "t1", "node-c:1", 20); err != nil || !won {
		t.Fatalf("ClaimOwnership = %v, %v", won, err)
	}

	if err := rig.recoverSeat(t.Context(), "node-b:1", 9); err != nil {
		t.Fatalf("RecoverSeat: %v", err)
	}
	if _, err := rig.coordinator.RetireSeat(t.Context(), sweSeat(), "swe", "retirement:1", 12); err == nil {
		t.Fatal("a retirement under an older lease reported the newer lease's run ended")
	}
	if killed := rig.provider.KilledIDs(); slices.Contains(killed, run.SandboxID) {
		t.Fatalf("killed %v: an older lease reclaimed the box of a run a newer one owns", killed)
	}
	if got := rig.get("t1"); got.Owner != "node-c:1" {
		t.Fatalf("the newer lease's run was disturbed: %+v", got)
	}
	// Nor is it announced as lost: the newer owner is continuing it, and a
	// executor_failed naming an abandoned tail would tell the board and
	// the seat a turn died that did not.
	if failed := rig.failures(); len(failed) != 0 {
		t.Fatalf("announced %+v for a run a newer lease owns", failed)
	}
}

// A BOX THAT COULD NOT BE RECLAIMED KEEPS ITS RECORD. The retirement is
// retried on the next tick, and only the record tells that retry the box
// exists: deleted anyway, the box would be held with nothing naming it. The
// retry that can reach the provider then ends the run once.
func TestRetiringASeatKeepsARunWhoseBoxCouldNotBeReclaimed(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")
	rig.provider.KillErr = errors.New("the provider is unreachable")

	if _, err := rig.coordinator.RetireSeat(t.Context(), sweSeat(), "swe", "retirement:1", 12); err == nil {
		t.Fatal("a retirement that could not reclaim a box reported the run ended")
	}
	if got := rig.get("t1"); got.SandboxID != run.SandboxID {
		t.Fatalf("the record no longer names box %q: %+v", run.SandboxID, got)
	}
	if failed := rig.failures(); len(failed) != 0 {
		t.Fatalf("announced %+v for a run that was not ended", failed)
	}

	rig.provider.KillErr = nil
	if _, err := rig.coordinator.RetireSeat(t.Context(), sweSeat(), "swe", "retirement:1", 12); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	rig.finished("t1")
	if failed := rig.failures(); len(failed) != 1 || failed[0].Reason != types.ExecutorFailureSeatRemoved {
		t.Fatalf("failures = %+v, want the run announced once as %q", failed, types.ExecutorFailureSeatRemoved)
	}
}

// A BOX NO RETRY REACHES HOLDS UP NO RETIREMENT: its container is in a runtime this
// node does not run now, so the run ends and gives its room back, and the box stays to
// be said.
//
// Mutations, each red: keep the run for the next tick, as for a kill that failed; keep
// its room.
func TestRetiringASeatEndsARunWhoseBoxIsInAnotherRuntime(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")
	rig.coordinator.leftUnfit(run.SandboxID)
	rig.provider.KillErr = fmt.Errorf("%w: box %s", errRuntimeElsewhere, run.SandboxID)

	if _, err := rig.coordinator.RetireSeat(t.Context(), sweSeat(), "swe", "retirement:1", 12); err != nil {
		t.Fatalf("RetireSeat: %v", err)
	}
	rig.finished("t1")
	if failed := rig.failures(); len(failed) != 1 || failed[0].Reason != types.ExecutorFailureSeatRemoved {
		t.Errorf("failures = %+v, want the run announced once as %q", failed, types.ExecutorFailureSeatRemoved)
	}
	if rig.coordinator.unfitBox(run.SandboxID) {
		t.Error("the coordinator still holds the box and its room")
	}
}

// THE BOX GOES BEFORE THE RECORD. A record that outlives its box is reaped by
// the seat's next recovery, and a kill of a box that is gone costs nothing; a
// box that outlives its record is named by nothing and held until its host's
// sweep finds it. So every ending kills first and deletes second, which only
// the store can observe at the moment of the delete.
func TestARunsBoxIsReclaimedBeforeItsRecordIsDeleted(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")
	witness := &finishWitness{PendingStore: rig.pending, provider: rig.provider, box: run.SandboxID}
	coordinator, err := NewCoordinator(CoordinatorOptions{
		Fleet:    fleetOf(nil),
		Pushes:   &pushSpy{},
		Answers:  rigAnswers(),
		Lease:    leased(rigLease),
		Audience: &audienceSpy{},
		Queue:    rig.queue, Pending: witness, Manager: rig.manager, Resume: rig.resumer,
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	rig.runner.Finish(Result{Success: true, Text: "done"})

	payload, ev := rig.completion("t1")
	if err := coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if !witness.finished {
		t.Fatal("the settled run was never finished")
	}
	if !witness.killedFirst {
		t.Fatal("the run's record was deleted while its box was still running: a crash there " +
			"leaves a box nothing names")
	}
}

// finishWitness records whether a run's box had been killed by the time its
// record was deleted.
type finishWitness struct {
	PendingStore
	provider              *FakeProvider
	box                   string
	finished, killedFirst bool
}

func (w *finishWitness) Finish(ctx context.Context, turnID, ending string) (PendingRun, bool, error) {
	w.finished = true
	w.killedFirst = slices.Contains(w.provider.KilledIDs(), w.box)
	return w.PendingStore.Finish(ctx, turnID, ending)
}

// EVERY ANNOUNCEMENT CARRIES THE UNIT OF WORK the row was launched for.
//
// An executor runs detached: the row is read minutes or days later, possibly
// on another node, with no trigger left to re-derive the key from, so the
// row's WorkKey is the only place it survives. The completion, the question
// and the failure are the three gestures a resumed turn's identity travels
// on, and an announcement that dropped it — or carried the turn id, which
// names one run rather than the unit of work — files its writes against the
// wrong identity.
func TestAnAnnouncementCarriesTheRunsUnitOfWork(t *testing.T) {
	t.Parallel()
	const turnID = "turn-1"

	t.Run("clarification", func(t *testing.T) {
		rig := newCoordRig(t)
		rig.launch(turnID)
		rig.coordinator.countRun("swe", StatusRunning)
		rig.ask(turnID, whichBranch())
		rig.runner.Finish(Result{})
		payload, ev := rig.completion(turnID)
		if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
			t.Fatalf("OnCompleted: %v", err)
		}
		asked := rig.questions()
		if len(asked) != 1 {
			t.Fatalf("%d questions announced, want one", len(asked))
		}
		if asked[0].WorkKey != rigWorkKey {
			t.Errorf("WorkKey = %q, want the run's unit of work %q", asked[0].WorkKey, rigWorkKey)
		}
	})

	t.Run("failure", func(t *testing.T) {
		rig := newCoordRig(t)
		rig.launching(turnID)
		if err := rig.recoverSeat(t.Context(), "node-2", 7); err != nil {
			t.Fatalf("RecoverSeat: %v", err)
		}
		failed := rig.failures()
		if len(failed) != 1 {
			t.Fatalf("%d failures announced, want one", len(failed))
		}
		if failed[0].WorkKey != rigWorkKey {
			t.Errorf("WorkKey = %q, want the run's unit of work %q", failed[0].WorkKey, rigWorkKey)
		}
	})
}

// refuseTheRecord makes the rig's store refuse every answer record, which is
// the one failure that still hands a person's reply back to the inbox.
func refuseTheRecord(rig *coordRig) {
	rig.coordinator.pending = &refusingStore{inner: rig.pending, refuse: []string{"RecordAnswer"}}
}

// A RESUMED TURN SAYS ON ITS RUN WHAT IT DOES WITH THE ROUND, FOR AS LONG AS IT
// RUNS, AND HANDS IT BACK WITH ITS CLAIM. The turn resuming from a collected job
// begins by saying what it does with the job's round — collects it, here — and
// the coordinator records it on the claimed run, so a reader of the run knows,
// for the whole turn, what a relaunch of the round would continue. A claim
// handed back takes it with it: the next claim's turn says it again.
//
// Mutation: drop the record from the turn's commit, or keep it through the
// release that hands the claim back, and a case goes red.
func TestAResumedTurnSaysOnItsRunWhatItDoesWithTheRound(t *testing.T) {
	t.Parallel()
	for name, handsBack := range map[string]bool{"a turn that runs": false, "a turn that hands its claim back": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			rig.launch("t1")
			var said ResumeCarry
			rig.resumer.mu.Lock()
			rig.resumer.during = func(ctx context.Context, _ PendingRun) {
				said = rig.getIn(ctx, "t1").Launch.ResumeCarry
			}
			if handsBack {
				rig.resumer.err, rig.resumer.failsInTurn = errors.New("the turn gave its claim back"), true
			}
			rig.resumer.mu.Unlock()
			payload, ev := rig.completion("t1")
			err := rig.coordinator.OnCompleted(t.Context(), payload, ev)
			if said != ResumeCollects {
				t.Fatalf("while the turn ran its run said %q, want %q", said, ResumeCollects)
			}
			if !handsBack {
				if err != nil {
					t.Fatalf("OnCompleted: %v", err)
				}
				return
			}
			spentByAFailedResume(t, err)
			if got := rig.get("t1"); got.Status == StatusResumed || got.Launch.ResumeCarry != "" {
				t.Fatalf("the claim handed back left the run %s saying %q, want it released, saying nothing",
					got.Status, got.Launch.ResumeCarry)
			}
		})
	}
}
