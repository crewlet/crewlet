package sandbox

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/coord"
)

// Every collection waits for the calls its run's log holds in flight before it
// reads what the run did. A bridged call runs on its opening's own context,
// which nothing cancels, so it outlives its harness's wait, its job's session
// on the bridge (internal/api/mcpbridge) and its seat's move; a collection that
// read meanwhile would book a turn whose only change it made as no change. So a
// collection ENDS THE JOB'S SESSION TO NEW CALLS ([CoordinatorOptions.Ended]),
// waits until the log holds no entry of the run's round ([BridgeLog.InFlight]),
// then reads ([Coordinator.drainCalls]), on the log, which every node reads,
// never the bridge's registry, the memory of the node running the calls. An
// entry still in flight at the end is named at warning
// (`sandbox_calls_unfinished`, `sandbox_run_deleted_with_calls_in_flight`) and
// read as a call of unknown outcome (internal/agent/runner's UnfinishedNote).

// callsDrainTick is how often a collection waiting on a run's calls reads each
// call's runner's taker lease again: TWO SECONDS, the cadence a wait for a
// capture reads its taker's lease at (captureWaitTick), one coordination read a
// runner, so a crash is named within a pass of its lease lapsing, never by a
// clock. A wait ends at the FIRST of: the entry's update, read off a watch
// ([PendingStore.WatchLog]), never a poll, the log being a run's largest value;
// the turn's cap ([PendingRun.Deadline]), zero but for a scheduled fire; the
// call's own bound ([BridgeCall.Until]), which every entry carries so a refused
// update cannot hold a collection forever; its runner gone ([Coordinator.runnerGone]),
// so a crashed node's calls are given up within a lease TTL.
const callsDrainTick = 2 * time.Second

// callsRewatchBase and callsRewatchCeiling space the watches of a run's log a
// wait makes again after one broke: from a tenth of a second, doubling to five,
// jittered by a fifth ([callsRewatchJitter]) — the note watch's spacing
// (internal/engine's steerRewatchBase and steerRewatchCeiling), for the same
// case of a watch that stopped hearing. A watch that lasted the ceiling starts
// it over, as there, never the view each watch begins with: a store whose
// watches end as they begin would be asked for the log ten times a second.
const (
	callsRewatchBase    = 100 * time.Millisecond
	callsRewatchCeiling = 5 * time.Second
	callsRewatchJitter  = 0.2
)

// callDigestPrefix is how much of a call's digest a line naming it carries:
// eight hex digits, as the bridge ledger's lines name a call (internal/engine's
// nameDigestPrefix).
const callDigestPrefix = 8

// SeatRunsWaiting is what a seat's retirement left for its next tick
// ([Coordinator.RetireSeat]): the runs whose tool log holds a call a collection
// would still wait for, named by those calls. Zero means none waiting.
//
// NOT AN ERROR, so it is answered beside the retirement's error, never inside
// it: a running call is no fault of the retirement's or the store's, and the
// next tick ends the run once the call is recorded or its bounds pass. Folded
// in, a wait failed the mailbox duty's tick at warning every tick and hid a
// real failure. The retirement ends every run of the seat in one loop, then
// gives the seat up, so it leaves such a run to its next tick, as an ending on
// a frame somebody waits on hands it on ([Coordinator.drainEnding], [errAskAway]).
type SeatRunsWaiting struct {
	// Calls names each call still waited for, as the lines naming a call in
	// flight do — its tool, its place and the opening of its digest — with the
	// turn of the run it is a call of. Empty where no run waits.
	Calls []string
	// Until is the latest instant any of them is still waited for: for each,
	// the earlier of its turn's cap and its own bound, whichever is set
	// ([waitEnds]). Zero where no run waits, and where one of the calls has
	// neither, which only its update or its process's end stops a collection
	// waiting for — an entry the bridge writes always has its bound.
	Until time.Time
}

// seatWait gathers, run by run, what a retirement leaves waiting.
type seatWait struct {
	waiting SeatRunsWaiting
	// unbounded is whether a call it names has no bound at all, which makes
	// the whole wait's bound none.
	unbounded bool
}

// add names each of calls, run's calls a collection would still wait for, and
// takes its bound into the wait's.
func (w *seatWait) add(run PendingRun, calls []BridgeCall) {
	for _, call := range calls {
		w.waiting.Calls = append(w.waiting.Calls, fmt.Sprintf("%s, in turn %s", inFlightName(call), run.TurnID))
		switch ends := waitEnds(run, call); {
		case ends.IsZero():
			w.unbounded = true
		case ends.After(w.waiting.Until):
			w.waiting.Until = ends
		}
	}
}

// answer is the wait as the retirement answers it.
func (w *seatWait) answer() SeatRunsWaiting {
	if w.unbounded {
		return SeatRunsWaiting{Calls: w.waiting.Calls}
	}
	return w.waiting
}

// waitEnds is the instant past which no collection waits for call of run,
// whatever becomes of it ([Coordinator.stillWaited]): the earlier of the turn's
// cap and the call's own bound, whichever is set; zero where neither is, and
// only the call's update or its process's end stops the wait.
//
// SAID, NEVER JUDGED: it reaches only a log line (SeatRunsWaiting.Until), so
// the cap is Shown beside the call's bound, which its process stamped raw. The
// line can name the later of two that stand closer than their stampers'
// clocks stand from the fleet's (objstore.AssumedClockSkew each at most; the
// cap's 2·fleettime.WindowClockErr where measured); each wait ends at its own judge.
func waitEnds(run PendingRun, call BridgeCall) time.Time {
	deadline := run.Deadline.Shown()
	switch {
	case run.Deadline.IsZero():
		return call.Until
	case call.Until.IsZero() || deadline.Before(call.Until):
		return deadline
	default:
		return call.Until
	}
}

// unfinishedCall is an entry a wait stopped waiting for, and why.
type unfinishedCall struct {
	call BridgeCall
	why  string
}

// drainCalls ends job run's session on the bridge to new calls
// ([CoordinatorOptions.Ended]) and waits for every call of its round its log
// holds in flight ([Coordinator.awaitCalls]), naming each it stopped waiting for
// (`sandbox_calls_unfinished`). An error is the wait's: its context ended, which the collection
// judges as it judges every read its context ended; or the store could not be
// watched ([ErrStoreSilent]), which hands the collection back uncounted, since
// the store's silence is no failure of the box ([Coordinator.collectFailed]).
func (c *Coordinator) drainCalls(ctx context.Context, run PendingRun) error {
	if c.ended != nil {
		c.ended(run.TurnID)
	}
	began := c.now()
	left, held, err := c.awaitCalls(ctx, run)
	if err != nil {
		return err
	}
	if held > 0 {
		log.InfoContext(ctx, "sandbox_calls_drained", "turn_id", run.TurnID, "launch_id", run.LaunchID,
			"calls", held, "unfinished", len(left), "waited_s", c.now().Sub(began).Seconds())
	}
	c.nameUnfinished(ctx, run, left)
	return nil
}

// nameUnfinished names, at warning, each call a collection of run stopped
// waiting for while it was still in flight, with why.
func (c *Coordinator) nameUnfinished(ctx context.Context, run PendingRun, left []unfinishedCall) {
	for _, u := range left {
		log.WarnContext(ctx, "sandbox_calls_unfinished", "turn_id", run.TurnID, "launch_id", run.LaunchID,
			"call", inFlightName(u.call), "runner", u.call.Runner, "why", u.why,
			"detail", "the collection stopped waiting for a call still in flight and reads it as one "+
				"whose outcome is unknown: what it committed is in no outcome of the turn unless its "+
				"update lands before the turn's last collection reads the run's log")
	}
}

// awaitCalls waits until run's log holds no entry of its round in flight
// ([BridgeLog.InFlight]), or until each it still holds is one no collection
// waits for any longer (its own bound passed, the turn's cap passed, or its
// runner gone), answers those, and says how many entries it saw in flight. The
// watch is its own: one that stops hearing is watched again after a jittered
// pause, and the store's watch reads the log again as it begins
// ([PendingStore.WatchLog]). A watch that cannot be made is the store's silence
// ([ErrStoreSilent]), never the box's.
func (c *Coordinator) awaitCalls(ctx context.Context, run PendingRun) ([]unfinishedCall, int, error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	views, err := c.pending.WatchLog(ctx, run.TurnID)
	if err != nil {
		return nil, 0, storeSilent(ctx, fmt.Errorf("sandbox: watching the log of run %s for its calls in flight: %w",
			run.TurnID, err))
	}
	tick := time.NewTicker(callsDrainTick)
	defer tick.Stop()
	var (
		current []BridgeCall
		known   bool
		seen    = map[string]bool{}
		read    = map[string]bool{}
		gone    = map[string]bool{}
		// attempt counts the watches lost in a row, and began is when this one was made.
		attempt, began = 1, time.Now()
	)
	for {
		if known {
			waiting, left := c.stillWaited(current, run, gone)
			if len(waiting) == 0 {
				return left, len(seen), nil
			}
			c.endingGoesOn(run.TurnID) // A WAIT FOR A CALL, no failure, where it is an ending's.
		}
		timer := time.NewTimer(c.nextDue(current, run))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, len(seen), ctx.Err()
		case view, ok := <-views:
			timer.Stop()
			if !ok {
				if time.Since(began) >= callsRewatchCeiling {
					attempt = 1
				}
				if views, err = c.watchAgain(ctx, run.TurnID, attempt); err != nil {
					return nil, len(seen), err
				}
				attempt, began = attempt+1, time.Now()
				continue
			}
			current, known = callsOf(view, run), true
			for _, call := range current {
				seen[entryKey(call)] = true
			}
			// A RUNNER THE WAIT HAS NOT READ YET is read at once, so a call
			// whose process is already gone holds the wait no tick.
			var unread []string
			for _, runner := range runnersOf(current) {
				if !read[runner] {
					unread = append(unread, runner)
				}
			}
			c.readRunners(ctx, unread, read, gone)
		case <-tick.C:
			timer.Stop()
			c.readRunners(ctx, runnersOf(current), read, gone)
		case <-timer.C:
		}
	}
}

// watchAgain watches turnID's log again once its watch stopped hearing, after a
// pause doubling from [callsRewatchBase] to [callsRewatchCeiling] with each
// attempt in a row, jittered.
func (c *Coordinator) watchAgain(ctx context.Context, turnID string, attempt int) (<-chan LogView, error) {
	pause := time.NewTimer(backoff.Jitter(backoff.Doubling(attempt, callsRewatchBase, callsRewatchCeiling),
		callsRewatchJitter))
	select {
	case <-ctx.Done():
		pause.Stop()
		return nil, ctx.Err()
	case <-pause.C:
	}
	views, err := c.pending.WatchLog(ctx, turnID)
	if err != nil {
		return nil, storeSilent(ctx, fmt.Errorf("sandbox: watching the log of run %s again for its calls in "+
			"flight: %w", turnID, err))
	}
	return views, nil
}

// readRunners reads the taker lease of each of runners not already read gone,
// marking each it read in read and each whose process stopped in gone. A read
// that fails is UNKNOWN, never gone, and leaves the runner unread for the next
// pass to ask again.
func (c *Coordinator) readRunners(ctx context.Context, runners []string, read, gone map[string]bool) {
	for _, runner := range runners {
		if gone[runner] {
			continue
		}
		stopped, err := c.runnerGone(ctx, runner)
		if err != nil {
			continue
		}
		read[runner] = true
		if stopped {
			gone[runner] = true
		}
	}
}

// stillWaited splits the calls in flight into those a collection still waits
// for and those it stops waiting for, each with why, read as the clock stands
// now: the turn's cap passed, the call's own bound passed ([BridgeCall.until]),
// or its runner gone.
func (c *Coordinator) stillWaited(inFlight []BridgeCall, run PendingRun, gone map[string]bool,
) (waiting []BridgeCall, left []unfinishedCall) {
	now, fleet := c.now(), c.fleet().Pinned()
	for _, call := range inFlight {
		until := call.until(c.incarnation)
		switch {
		case run.PastDeadline(fleet):
			left = append(left, unfinishedCall{call: call, why: "the turn's cap passed"})
		case !until.IsZero() && !now.Before(until):
			left = append(left, unfinishedCall{call: call, why: "its own bound passed"})
		case call.Runner != "" && gone[call.Runner]:
			left = append(left, unfinishedCall{call: call, why: "its process stopped"})
		default:
			waiting = append(waiting, call)
		}
	}
	return waiting, left
}

// nextDue is how long a wait sleeps before it looks again unless the log
// changes or a lease is read first: until the earliest bound among the calls in
// flight — the turn's cap, or a call's own — and never past [callsDrainTick].
func (c *Coordinator) nextDue(inFlight []BridgeCall, run PendingRun) time.Duration {
	now := c.now()
	due := callsDrainTick
	at := func(t time.Time) {
		if !t.IsZero() {
			due = min(due, max(t.Sub(now), 0))
		}
	}
	if len(inFlight) > 0 && !run.Deadline.IsZero() {
		due = min(due, run.Deadline.Until(windowClock(c.fleet())))
	}
	for _, call := range inFlight {
		at(call.until(c.incarnation))
	}
	return due
}

// runnerGone reports whether the process running a call — the incarnation its
// entry names ([BridgeCall.Runner]) — has stopped: it holds its taker lease at
// no epoch. A lease that lapsed and was claimed again at a new epoch is the same
// process, still running its calls. One coordination read; an error is
// UNKNOWN, never gone, and a coordinator with no lease store knows nothing of
// it, so its wait ends at the call's bound or the turn's cap.
func (c *Coordinator) runnerGone(ctx context.Context, runner string) (bool, error) {
	if c.taker == nil || runner == "" {
		return false, nil
	}
	lease, err := c.taker.leases.Get(ctx, coord.TakerResource(runner))
	if err != nil {
		return false, err
	}
	return lease == nil || lease.Owner != runner, nil
}

// callsOf is the calls in flight a state of run's log holds of the run's round:
// none where there is no log, or where the log is on another round and another
// job — a log a later round opened afresh, whose calls are not this round's.
func callsOf(view LogView, run PendingRun) []BridgeCall {
	logged := view.Log
	if !view.Found || (logged.Launch != run.LaunchID && (run.Round == "" || logged.Round != run.Round)) {
		return nil
	}
	return slices.Clone(logged.InFlight)
}

// runnersOf is the distinct runners calls name, none for an entry naming none.
func runnersOf(calls []BridgeCall) []string {
	var out []string
	for _, call := range calls {
		if call.Runner != "" && !slices.Contains(out, call.Runner) {
			out = append(out, call.Runner)
		}
	}
	return out
}

// entryKey is a call's identity in flight, as a wait counts the calls it saw.
func entryKey(call BridgeCall) string {
	return fmt.Sprintf("%d|%s|%s", call.Seq, call.StartedAt.UTC().Format(time.RFC3339Nano), call.Name)
}

// inFlightName names a call in flight for a line about it: its tool, its place
// and the opening of its digest, or that its entry keeps none.
func inFlightName(call BridgeCall) string {
	identity := "no digest kept"
	if call.Digest != "" {
		identity = "digest " + call.Digest[:min(len(call.Digest), callDigestPrefix)]
	}
	return fmt.Sprintf("%s at place %d, %s", call.Name, call.Seq, identity)
}

// callsInFlight is run's calls of its round still in flight, as one read of its
// log finds them: what an ending that may not wait reads before it decides, and
// what the ending's delete names.
func (c *Coordinator) callsInFlight(ctx context.Context, run PendingRun) ([]BridgeCall, error) {
	readCtx, readDone := c.endingRead(ctx)
	defer readDone()
	logged, err := c.pending.TurnLog(readCtx, run)
	if err != nil {
		return nil, err
	}
	return callsOf(LogView{Log: logged, Found: true}, run), nil
}

// callsStillRunning ends job run's session on the bridge to new calls
// ([CoordinatorOptions.Ended]) and splits, off one read of its log and one read
// of the lease of each process running one of them, the calls of its round in
// flight into those a collection would still wait for ([Coordinator.stillWaited])
// and those it would not: what an ending reached where it may not wait asks
// before it decides the turn's end on the log, and a seat's retirement before it
// ends a run. An error is the log's read.
func (c *Coordinator) callsStillRunning(ctx context.Context, run PendingRun,
) ([]BridgeCall, []unfinishedCall, error) {
	if c.ended != nil {
		c.ended(run.TurnID)
	}
	held, err := c.callsInFlight(ctx, run)
	if err != nil {
		return nil, nil, err
	}
	gone := map[string]bool{}
	c.readRunners(ctx, runnersOf(held), map[string]bool{}, gone)
	waiting, left := c.stillWaited(held, run, gone)
	return waiting, left, nil
}

// drainEnding waits, for an ending about to decide its turn's end on run's log,
// for the calls the log holds in flight ([Coordinator.drainCalls]) where mayAsk
// says this attempt is the ending's own retry, which may wait; and where it may
// not, hands a run whose log holds a call still waited for to that retry
// ([errAskAway]), which waits, as an ending hands every step that waits on what
// is not its frame's own.
//
// A LOG THE STORE CANNOT READ is the decision's to read again: it hands the
// engine why the log was unread ([RunCalls.Unread]), as it did before any
// ending waited, and nothing here knows of a call to wait for.
func (c *Coordinator) drainEnding(ctx context.Context, run PendingRun, mayAsk bool) error {
	if mayAsk {
		if err := c.drainCalls(ctx, run); err != nil {
			return fmt.Errorf("sandbox: ending run %s, whose calls in flight could not be waited for: %w",
				run.TurnID, err)
		}
		return nil
	}
	waiting, left, err := c.callsStillRunning(ctx, run)
	if err == nil && len(waiting) > 0 {
		return errAskAway
	}
	if err == nil {
		c.nameUnfinished(ctx, run, left)
	}
	return nil
}

// nameDeletedInFlight names, at warning, every call of run's round its log
// still holds in flight as the ending deletes the run's record, which takes the
// log with it: such a call's update finds no record, and this line is what is
// left of the call that ran. A log the store cannot read names nothing, and
// costs the delete nothing.
func (c *Coordinator) nameDeletedInFlight(ctx context.Context, run PendingRun) {
	held, err := c.callsInFlight(ctx, run)
	if err != nil {
		return
	}
	for _, call := range held {
		log.WarnContext(ctx, "sandbox_run_deleted_with_calls_in_flight", "turn_id", run.TurnID,
			"launch_id", run.LaunchID, "call", inFlightName(call), "runner", call.Runner,
			"detail", "the run's ending deleted its record with this call still in flight: its outcome "+
				"is in no outcome of the turn, and its update finds no record of the run")
	}
}
