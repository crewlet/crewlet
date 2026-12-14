package control

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/provenance"
)

var (
	errNoLaunch   = errors.New("control: a job's control follows one launch's lease, and its options name no launch")
	errNoBoundary = errors.New("control: a job's control names its holder under the job's session fence, and its " +
		"options carry no valid Boundary")
)

// JobOptions are the job a control follows the lease of.
type JobOptions struct {
	// Launch is the job's launch, whose lease the control follows. Required.
	Launch uuid.UUID
	// Turn and Seat name the job's run and seat for the operator's log.
	Turn, Seat string
	// Boundary is the token the job's session fences its tools' answers
	// under, which the words neutralise a holder's name under. Required.
	Boundary provenance.Boundary
}

// check refuses options naming no launch or no valid boundary.
func (o JobOptions) check() error {
	switch {
	case o.Launch == uuid.Nil:
		return errNoLaunch
	case !o.Boundary.Valid():
		return errNoBoundary
	}
	return nil
}

// Poll is what a poll's answer carries of a person's control, as a job's
// control states it: the hold the box is to keep, nil for none, ended, lapsed
// or unread; the commands queued for the box past the poll's after that fit,
// with the cursor that passes them (the package doc's "The commands"); and
// Fast, whether its box is asked for browser.ControlFPS frames a second, while
// the hold is stated, the box plays batch and its relay named that rate (the
// package doc's "How fast a person's input showed"). Each is the caller's own:
// Commands is a list apart from the queue, never nil.
type Poll struct {
	Hold     *browser.Hold
	Cursor   int64
	Commands []browser.Command
	Fast     bool
}

// holdTTL is a stated hold's ttl_ms, how long past a poll's answer its box
// keeps the hold unless restated: a lease's lifetime, so a box cut off from
// its hub keeps the agent off no longer than the store keeps a lease nobody
// renews, while held polls, each answered within ten seconds, restate it well
// inside that, a lost answer included. Never the lease's deadline less this
// node's now: that deadline is on the store's clock, not this node's.
const holdTTL = coord.BrowserControlTTL

// Job is one job's control of its browser, for one hub, which asks it what
// each poll's answer carries of a person's hold and hands it what the box
// says of it (internal/browser/screen's JobControl; the package doc). Built
// by [Controls.Open]; safe for concurrent use. It calls its hub only through
// the wake [Job.Attach] hands it, from its own goroutines and timers, holding
// no lock of its own, and never inside a call the hub made.
type Job struct {
	controls   *Controls
	launch     uuid.UUID
	launchID   string
	turn, seat string
	boundary   provenance.Boundary
	life       context.Context
	end        context.CancelFunc

	mu     sync.Mutex
	closed bool
	wake   func()
	// reading is a read in flight, and again when one was asked meanwhile,
	// to follow it; failures counts the reads failed in a row, which pace
	// retry, the next one.
	reading  bool
	again    time.Time
	failures int
	retry    *time.Timer
	// read is whether a read has landed, live the tenure the last one found
	// live (nil for none) and asked when that read was asked; unread is that
	// tenure a TTL past it with no read landed since, which trust turns it at.
	read   bool
	live   *coord.BrowserControlTenure
	asked  time.Time
	unread bool
	trust  *time.Timer
	// wanted is when the job came to want a read that none landed since met,
	// zero for none, and unreadable that want a TTL old, which overdue turns
	// it at and the operator's log says once.
	wanted     time.Time
	unreadable bool
	overdue    *time.Timer
	// plays is every part of a person's control the box named in a
	// check-in and rates every frame rate its relay did, each kept for the
	// job's life (view.go), helperIn whether one of its helper's has come,
	// its supervisor answering, before which what it plays is unknown, and
	// boxHeld the epoch the newest state says the box holds, 0 for none.
	plays    []browser.Play
	rates    []int
	helperIn bool
	boxHeld  int64
	// heldEpoch is the epoch the box last said it holds, heldSince when it
	// first said so by this node's clock, idleFrom when idle counts from,
	// then or the newest batch queued since, and idleEpoch the one idle
	// counts for, ended at idle.
	heldEpoch int64
	heldSince time.Time
	idleFrom  time.Time
	idleEpoch int64
	idleFails int
	idle      *time.Timer
	// commands is what the job queued for its box (commands.go).
	commands commandQueue
	// checkedIn is whether the job has taken a check-in, connected whether
	// the newest says the job's model connection holds the browser,
	// answering whether it says the box's supervisor answers, and heldOff
	// whether every check-in it took said so throughout the tenure tallied
	// since the job first read it live; traces is each ended tenure's trace
	// waiting for its box's report, early the reports of the live tenure
	// taken before its end was read, and boxKeeps the epoch the newest state
	// says the box keeps a hold of, arming or held, 0 for none (report.go).
	checkedIn bool
	connected bool
	answering bool
	heldOff   bool
	tallied   int64
	traces    map[int64]*unreported
	early     *reported
	boxKeeps  int64
	// recordedEnd is the newest epoch whose end the job handed the run's
	// record, 0 for none ([Job.recordEndsLocked]).
	recordedEnd int64
	// newest is the newest epoch the job's reads have found, handing the
	// epoch whose hand-back the job is writing, 0 for none, and handed the
	// tenure its own hand-back last ended (handback.go).
	newest  int64
	handing int64
	handed  handedBack
	// untold is each end the job queued words for that no wait has answered,
	// the newest coord.MaxBrowserControlEnds, a hand-back's note kept with it
	// until one does, and waits closed and replaced at each move of them or
	// the job's close, which every wait watches (wait.go).
	untold []untoldEnd
	waits  chan struct{}
	// batches is every batch of a person's the job queued, by epoch and seq,
	// until its epoch's end is traced, or read untraced, or the job closes, and
	// next the read the batches waiting for a fresh word on their tenure wait
	// for, nil for none (batch.go).
	batches map[int64]map[int64]*batchRecord
	next    *landing
	// latency is how fast each epoch's batches showed, kept and let go with
	// its batches (latency.go).
	latency map[int64]*holdLatency
}

// said is what a job's poll answer says, compared before and after a change:
// whether it waits for the first read, the hold it states, the newest command
// it queued, and whether it asks the control rate.
type said struct {
	notRead bool
	holds   bool
	hold    browser.Hold
	queued  int64
	fast    bool
}

// Attach hands the job its hub's wake, which raises the hub's level and
// answers its held poll. A move before it wakes nothing: no poll is held
// before the hub's opening is filed, which follows the hub's building.
func (j *Job) Attach(wake func()) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.closed {
		j.wake = wake
	}
}

// Poll is what the hub's poll answer carries now: [browser.ErrHoldUnread]
// until the job's first read of its lease lands, then the live tenure that
// read found, restated on every answer while its word holds, and no hold once
// it is none, ended, lapsed or unread; the commands queued past after, the
// cursor the poll names, which passes those up to it, as many as fit room,
// the bytes the answer's bound leaves beside the hub's own fields; and the
// control rate while that hold is stated, its box plays batch and its relay
// named that rate.
func (j *Job) Poll(after int64, room int) (Poll, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	p, err := j.answerLocked()
	if err != nil {
		return Poll{}, err
	}
	j.commands.pass(after)
	p.Cursor, p.Commands = j.commands.fit(room, p.Hold)
	return p, nil
}

// answerLocked is [Job.Poll]'s answer; under mu. A closed job states no hold.
func (j *Job) answerLocked() (Poll, error) {
	switch {
	case j.closed:
		return Poll{}, nil
	case !j.read:
		return Poll{}, browser.ErrHoldUnread
	case j.unread || j.live == nil:
		return Poll{}, nil
	}
	t := j.live
	return Poll{Hold: &browser.Hold{Job: j.launchID, Epoch: t.Epoch, TTLMS: holdTTL.Milliseconds(),
		Refusal: refusalWords(j.boundary, t.Holder.Seat, t.TakenAt),
		Cut:     cutWords(j.boundary, t.Holder.Seat, t.TakenAt),
		Lost:    lostWords(j.boundary, t.Holder.Seat, t.TakenAt)},
		Fast: slices.Contains(j.plays, browser.PlayBatch) && slices.Contains(j.rates, browser.ControlFPS)}, nil
}

// saidLocked is what the poll answer says now; under mu.
func (j *Job) saidLocked() said {
	p, err := j.answerLocked()
	s := said{notRead: err != nil, holds: p.Hold != nil, queued: j.commands.seq, fast: p.Fast}
	if s.holds {
		s.hold = *p.Hold
	}
	return s
}

// movedLocked is the wake to call once mu is let go, where what the poll's
// answer says moved since before, or nil: a renewal, which moves nothing a
// poll reads, raises no level. Under mu.
func (j *Job) movedLocked(before said) func() {
	if j.wake == nil || j.saidLocked() == before {
		return nil
	}
	return j.wake
}

// Box takes the box's word on its hold, from a state the hub took: the epoch
// of the job's launch it keeps a hold of, whose report a trace of that
// tenure waits for; only a hold saying held counts beside, the newest
// state's for the view's phase, and idle counts from the first time the box
// said it held an epoch, by this node's clock, once the job has read that
// epoch live. It never wakes the hub, whose call it is.
func (j *Job) Box(hold *browser.StateHold) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return
	}
	j.boxKeeps, j.boxHeld = 0, 0
	if hold == nil || hold.Job != j.launchID {
		return
	}
	j.boxKeeps = hold.Epoch
	if hold.Phase != browser.HoldHeld {
		return
	}
	j.boxHeld = hold.Epoch
	if hold.Epoch != j.heldEpoch {
		j.heldEpoch, j.heldSince = hold.Epoch, time.Now()
		j.idleFrom = j.heldSince
	}
	j.idleLocked()
}

// Close ends the job's control with its hub, never waiting on the store: its
// read in flight and its idle end are cancelled, its timers stopped, each
// trace waiting for its box's report published without it, and every wait
// answered, a batch's pending. Where runOver, the run under it over, the
// tenure its last read found live is handed to the node to end as job_ended,
// then complete on the run's record and trace at once, which outlives the
// job; otherwise, its seat gone to another node or opened again here, the
// lease, its record and its trace are left to the job that serves it next.
// Safe to call more than once.
func (j *Job) Close(runOver bool) {
	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		return
	}
	j.closed, j.wake = true, nil
	stopTimer(&j.retry)
	stopTimer(&j.trust)
	stopTimer(&j.overdue)
	stopTimer(&j.idle)
	j.closeTracesLocked()
	live := j.live
	var held Held
	if live != nil {
		held = j.heldLocked(*live)
		held.Latency = j.latency[live.Epoch].latency()
	}
	for epoch := range j.batches {
		j.dropBatchesLocked(epoch)
	}
	j.settleLocked(false)
	j.movedWaitsLocked()
	j.mu.Unlock()
	j.end()
	j.controls.forget(j)
	if runOver && live != nil {
		ending := *live
		j.controls.outlive(func(ctx context.Context) {
			held.Tenure = j.controls.endRun(ctx, j.launch, ending, j.turn, j.seat)
			var recording sync.WaitGroup
			recording.Go(func() { j.controls.record(ctx, held) })
			j.controls.publish(ctx, held)
			recording.Wait()
		})
	}
}

// readAgain asks a read of the job's lease, now or once the read in flight
// lands.
func (j *Job) readAgain() {
	j.mu.Lock()
	before := j.saidLocked()
	j.askLocked(time.Now())
	wake := j.movedLocked(before)
	j.mu.Unlock()
	if wake != nil {
		wake()
	}
}

// askLocked asks a read at now, or once the read in flight lands, so a job
// has at most one; under mu. The job wants a read from now, unless it already
// wanted one that none landed since met.
func (j *Job) askLocked(now time.Time) {
	if j.closed {
		return
	}
	if j.wanted.IsZero() {
		j.wantLocked(now)
	}
	if j.reading {
		if j.again.IsZero() {
			j.again = now
		}
		return
	}
	stopTimer(&j.retry)
	j.reading, j.again = true, time.Time{}
	go j.readLease(now)
}

// wantLocked has the job want a read from at, none for the zero time, and
// arms overdue a TTL past it; under mu.
func (j *Job) wantLocked(at time.Time) {
	stopTimer(&j.overdue)
	j.wanted = at
	if !at.IsZero() {
		j.overdue = time.AfterFunc(time.Until(at.Add(coord.BrowserControlTTL)), j.overdueEnded)
	}
}

// readLease reads the job's lease, asked at asked, for at most one TTL: an
// answer later than that could keep no hold, its word spent as it came.
func (j *Job) readLease(asked time.Time) {
	ctx, cancel := context.WithTimeout(j.life, coord.BrowserControlTTL)
	control, found, err := j.controls.class.BrowserControl(ctx, j.launch)
	cancel()
	j.landed(asked, control, found, err)
}

// landed takes a read of the lease asked at asked: one that failed, or found
// live a tenure the job's own hand-back ended, is asked again at the pace,
// saying nothing, still wanted; one that answered is the store's word as of
// asked, whatever came of the reads before it, and meets every want but one a
// read asked meanwhile carries past it.
func (j *Job) landed(asked time.Time, control coord.BrowserControl, found bool, err error) {
	j.mu.Lock()
	j.reading = false
	// A READ LANDING WHILE THE JOB'S HAND-BACK IS BEING WRITTEN is left to the
	// one the hand-back asks once its write answers, so the end of its epoch
	// is told once, with the person's note or without it.
	if j.closed || j.handing != 0 {
		j.settleLocked(false)
		j.mu.Unlock()
		return
	}
	if err == nil && j.handedLive(control, found) {
		err = errStale
	}
	before := j.saidLocked()
	now := time.Now()
	if err != nil {
		j.failures++
		log.DebugContext(j.life, "executor_browser_control_read_failed",
			j.attrs("failures", j.failures, "error", err.Error())...)
		if !j.again.IsZero() {
			j.askLocked(now)
		} else {
			j.retry = time.AfterFunc(paceAfter(j.failures), j.readAgain)
		}
	} else {
		if j.unreadable {
			log.InfoContext(j.life, "executor_browser_control_read", j.attrs()...)
		}
		was := j.live
		j.read, j.unread, j.unreadable, j.asked, j.failures, j.live = true, false, false, asked, 0, nil
		j.newest = max(j.newest, newestOf(control, found))
		if t, ok := control.Held(); found && ok {
			j.live = &t
		}
		if was != nil && (j.live == nil || j.live.Epoch != was.Epoch) {
			j.endedLocked(was.Epoch, control, found)
		}
		j.recordEndsLocked(control, found)
		if j.live != nil && (was == nil || was.Epoch != j.live.Epoch) {
			j.tallyLocked()
			j.controls.recorded(j.heldLocked(*j.live))
		}
		j.wantLocked(j.again)
		j.trustLocked(now)
		j.idleLocked()
		if !j.again.IsZero() {
			j.askLocked(now)
		}
	}
	j.settleLocked(err != nil)
	wake := j.movedLocked(before)
	j.mu.Unlock()
	if wake != nil {
		wake()
	}
}

// endedLocked queues the engine's words for how the tenure at epoch ended, a
// tenure the job read live and a read, or its own hand-back, now finds no
// longer live: in the move that drops its hold, unless the lease turned unread
// first, which dropped it with no words (the package doc's "The commands");
// keeps the end untold until a wait answers it; and traces it, which readies
// it for a wait. Once an epoch, since no later read finds it live again. A
// lease record that no longer carries the epoch says nothing of its end, which
// goes untold and untraced; a run's end has no words. Under mu.
func (j *Job) endedLocked(epoch int64, control coord.BrowserControl, found bool) {
	t, ok := control.Of(epoch)
	if !found || !ok || !t.Ended() {
		j.dropBatchesLocked(epoch)
		return
	}
	words := endWords(j.boundary, t)
	if h := j.handedOf(t); h != nil {
		words = handedWords(j.boundary, j.seat, t, h.result, h.note)
	}
	if words != "" {
		j.commands.ended(epoch, words)
		j.untoldLocked(j.heldLocked(t))
	}
	j.traceLocked(t)
}

// recordEndsLocked hands the run's record every ended tenure control carries
// past the newest end the job handed it: one it read live, and ONE IT NEVER
// DID, ended before its first read (a seat's move, or a node of an older build
// holding the seat meanwhile) or between two reads, which the record would
// otherwise keep open, read by the review as lasting until the job ended. The
// record places each by its start, and a write that changes nothing writes
// nothing. Under mu.
func (j *Job) recordEndsLocked(control coord.BrowserControl, found bool) {
	if !found {
		return
	}
	tenures := control.Earlier
	if control.Current != nil {
		tenures = append(slices.Clone(tenures), *control.Current)
	}
	newest := j.recordedEnd
	for _, t := range tenures {
		if t.Ended() && t.Epoch > j.recordedEnd {
			newest = max(newest, t.Epoch)
			j.controls.recorded(j.heldLocked(t))
		}
	}
	j.recordedEnd = newest
}

// trustLocked arms the instant the tenure the last read found live turns
// unread, one TTL past when that read was asked; past that instant already,
// it is unread now. A read that found nothing live needs none: a lease coming
// alive is a write the watch hears. Under mu.
func (j *Job) trustLocked(now time.Time) {
	stopTimer(&j.trust)
	if j.live == nil || j.unread {
		return
	}
	due := j.asked.Add(coord.BrowserControlTTL)
	if !now.Before(due) {
		j.unreadLocked(now)
		return
	}
	j.trust = time.AfterFunc(due.Sub(now), j.trustEnded)
}

// trustEnded turns the lease unread a TTL past the read that found it live,
// whether the reads since failed, are still in flight or none was wanted.
func (j *Job) trustEnded() {
	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		return
	}
	before := j.saidLocked()
	now := time.Now()
	if j.live != nil && !j.unread && !now.Before(j.asked.Add(coord.BrowserControlTTL)) {
		j.unreadLocked(now)
	}
	wake := j.movedLocked(before)
	j.mu.Unlock()
	if wake != nil {
		wake()
	}
}

// unreadLocked turns the lease unread, its live tenure's word spent: the job
// states no hold and ends nothing until a read lands, and asks the read that
// finds whether it lapsed, a lapse being no write. That read is due, not a
// failure; overdue says when one is. Under mu.
func (j *Job) unreadLocked(now time.Time) {
	j.unread = true
	j.askLocked(now)
}

// overdueEnded marks the store unreadable for the job, a TTL past when it
// came to want a read with none landed, and says so once until one does.
func (j *Job) overdueEnded() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed || j.unreadable || j.wanted.IsZero() || time.Now().Before(j.wanted.Add(coord.BrowserControlTTL)) {
		return
	}
	j.unreadable = true
	log.WarnContext(j.life, "executor_browser_control_unreadable", j.attrs("detail", "the store has answered "+
		"none of the job's reads of who controls its browser for a lease's lifetime; no hold is stated for it, "+
		"nor its screen served if it has never read, until one lands")...)
}

// idleLocked counts idle for the tenure read live, where the box says it
// holds that epoch, from idleFrom, the first time it said so or the newest
// batch queued since; a tenure no longer read live stops the count. Unread, a
// count begun goes on, its end a compare-and-set the store judges. Under mu.
func (j *Job) idleLocked() {
	t := j.live
	if t == nil || t.Epoch != j.idleEpoch {
		stopTimer(&j.idle)
		j.idleEpoch, j.idleFails = 0, 0
	}
	if t == nil || j.unread || j.idleEpoch == t.Epoch || t.Epoch != j.heldEpoch {
		return
	}
	j.idleEpoch = t.Epoch
	owner, epoch := t.Owner, t.Epoch
	j.idle = time.AfterFunc(time.Until(j.idleFrom.Add(browser.IdleLimit)), func() { j.idled(owner, epoch) })
}

// idled ends owner's tenure at epoch as idle, then reads the lease as the
// store left it, asking again at the pace while the store does not answer and
// the job still counts that epoch.
func (j *Job) idled(owner coord.BrowserControlOwner, epoch int64) {
	j.mu.Lock()
	counts := !j.closed && j.idleEpoch == epoch
	j.mu.Unlock()
	if !counts {
		return
	}
	ctx, cancel := context.WithTimeout(j.life, coord.BrowserControlTTL)
	_, ended, err := j.controls.class.EndBrowserControl(ctx, j.launch, owner, epoch, coord.ControlIdle)
	cancel()
	if err != nil {
		j.mu.Lock()
		if !j.closed && j.idleEpoch == epoch {
			j.idleFails++
			j.idle = time.AfterFunc(paceAfter(j.idleFails), func() { j.idled(owner, epoch) })
		}
		j.mu.Unlock()
		log.DebugContext(j.life, "executor_browser_control_idle_unended", j.attrs("epoch", epoch,
			"error", err.Error())...)
		return
	}
	if ended {
		log.InfoContext(j.life, "executor_browser_control_ended",
			j.attrs("epoch", epoch, "ended_by", string(coord.ControlIdle))...)
	}
	j.readAgain()
}

// attrs is the job's names for a log line, then more.
func (j *Job) attrs(more ...any) []any {
	return append([]any{"turn_id", j.turn, "launch_id", j.launchID, "seat", j.seat}, more...)
}

// stopTimer stops the timer t holds, if any, and forgets it. A timer that
// fired already runs on: each one's work reads the job's state before it acts.
func stopTimer(t **time.Timer) {
	if *t != nil {
		(*t).Stop()
		*t = nil
	}
}
