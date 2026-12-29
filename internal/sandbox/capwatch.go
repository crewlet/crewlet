package sandbox

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
)

// # The turn cap's watch
//
// The node that launched a capped run counts its model requests WHILE IT RUNS
// ([Runner.Count]): off its event stream through the node's reading of the
// run ([LiveFeeds.Count]), the decoder its collection goes on from, never a
// second one, and ends its job once the count already makes that
// collection fail it as past its cap ([RequestCount.PastCap]): recorded on the
// job's record ([LaunchRecord.EndedAtTurnCap]), then announced as a passed
// deadline is, and its collection ends the job before it reads it. Without it,
// a run whose in-box enforcer died made requests until its job ended. See
// docs/concepts/code-sandbox.md, "What ends a run".

// capWatchTick is how often the watch reads each capped running run's count:
// livefeed's cadence and callsDrainTick's. A run whose cap nothing in its box
// holds (a Claude Code workflow's agents) passes cap+InFlight by what each of
// its agents at work finishes in a tick, the count's read ([LiveFeeds.Count]
// queues none per read) and the end's own time: about one request each, as a
// model's request of an agent's turn takes seconds (an instant stand-in made 31
// in 2 s). A shorter tick saves at most that one request an agent, and costs
// every capped run a box read a tick. A TIMER: no box signals that a record grew.
const capWatchTick = 2 * time.Second

// capWatchReads is how many runs' counts are read at once, [MaxConcurrentPolls]
// for its reason, in slots of the watch's own: a slow read holds up no poll,
// and no stuck poll holds up the watch.
const capWatchReads = MaxConcurrentPolls

// RequestCount is what a job's stream shows of its model requests so far
// ([Decoder.Requests] and its two allowances, in internal/sandbox/executor):
// the requests counted, those its runner's enforcer cannot stop once it fires,
// and the skipped lines that may each hide one.
type RequestCount struct {
	Requests, InFlight, Undecided int

	// Straggling is how many more a run's sub-agents may make once its own agent
	// asks nothing more, which are no overrun ([RunHold.Straggling]).
	Straggling int

	// Unread is the requests this read alone may hide in what it left to the
	// next read (a live count's records past one read's reads): judged as
	// Undecided is, and never held past the read, as the next read counts what
	// they hold. 0 at a collection, which reads everything.
	Unread int

	// Unjudgeable is whether this read alone could judge nothing of what it
	// left to the next read, which may hide any number of requests: past any
	// cap ([RequestCount.Unjudged]). Never held past the read, as Unread.
	Unjudgeable bool

	// Main is the main agent's own among Requests, where a stream tells them
	// from its sub-agents' or its summaries' and the count goes on to another
	// record of either; 0 elsewhere.
	Main int
}

// Within reports whether the count is within turnCap, a run whose agent asks nothing
// more judged as it left it ([RequestCount.Straggling]). Zero turnCap is no cap.
func (c RequestCount) Within(turnCap int) bool {
	return turnCap <= 0 || c.Requests <= turnCap+c.Straggling
}

// Exceeds reports whether the count is past turnCap by more than the requests
// in flight as an enforcer stops: a collection judges such a run past its cap
// whatever its stream says of a stop. Zero turnCap is no cap.
func (c RequestCount) Exceeds(turnCap int) bool {
	return turnCap > 0 && !c.Within(turnCap+max(c.InFlight, 0))
}

// Unjudged reports whether lines the count could not read, or what the read
// left unread, may hide requests that take it past turnCap, which a collection
// fails as a cap it could not judge: each hides one request at most, and an
// unjudgeable read any number.
func (c RequestCount) Unjudged(turnCap int) bool {
	hidden := c.Undecided + c.Unread
	return turnCap > 0 && (c.Unjudgeable || hidden > 0 && c.Requests+hidden > turnCap+c.Straggling)
}

// PastCap reports whether the count already makes the job's collection fail it
// at turnCap, whatever lines follow: the two verdicts the collection gives
// ([RequestCount.Exceeds], [RequestCount.Unjudged]), so the watch and the
// verdict never drift. Past turnCap by no more than the requests in flight is
// not past it here: the harness's own stop ends such a run, and ending it
// first would erase that stop from its stream.
func (c RequestCount) PastCap(turnCap int) bool { return c.Exceeds(turnCap) || c.Unjudged(turnCap) }

// Counter is a LIVE COUNT of the model requests one running job shows
// ([Runner.Count]): its event stream's, as the node's reading of the run
// counted it, where Sources says streamed, and what Read reads of the box
// beside it (a record, a store), from a box attached for the purpose
// ([Provider.Attach]) where it says boxed, else a nil box. A part read off the
// box takes only what it grew by and never goes down. A Read that fails still
// returns what could be read, never more than the job shows, and the watch
// judges it. Not safe for concurrent use: one count, one reader.
type Counter interface {
	Sources() (streamed, boxed bool)
	Read(ctx context.Context, box Sandbox, stream RequestCount) (RequestCount, error)
}

// LiveCount is what a reading's event-stream decoder has counted
// ([LiveReading.Count]): nothing Counted where it has begun no event stream;
// else the version of the stream counted (File), how far into it (At), and
// how much of it the last read left unread (Behind).
type LiveCount struct {
	RequestCount
	Counted    bool
	File       FileIdentity
	At, Behind int64
}

// Reaches reports whether c has counted as far as o in the same version of
// the stream.
func (c LiveCount) Reaches(o LiveCount) bool {
	return c.Counted && o.Counted && c.File.SameFile(o.File) && c.At >= o.At
}

// KeptCount is a reading the node's budget let go of while the watch counts
// its run, DEMOTED to its count ([LiveReading.Demote]): its decoder and its
// place in the stream, read on from there, nothing shown or redacted, so the
// count never reads its stream again from the first byte. Held is what it
// holds between reads, measured, which [LiveFeeds] charges it.
type KeptCount interface {
	Read(ctx context.Context, box Sandbox) (LiveCount, error)
	Held() int64
}

// capWatch is one capped running run the watch counts, for the life of its
// job on this node: dropped once a listing shows it no longer running, and
// begun again from the stream's start for a new job or after a restart.
type capWatch struct {
	run PendingRun
	// listed is when the store was asked for the row run was read from, which
	// an announcement made from it says ([rowAskedField]); since is the
	// listing ([Waiter.listings]) current when it was watched.
	listed time.Time
	since  uint64
	// counter is the job's count, begun at the first read; uncounted is a
	// runner whose stream shows its requests only once its harness exits.
	counter   Counter
	uncounted bool
	busy      bool
	// most is the most each figure of any read came to, so neither a stream
	// rewritten shorter nor a reading begun again lowers the count; but Unread
	// and Unjudgeable, the latest read's alone ([RequestCount.Unread]).
	most RequestCount
}

// watchable reports whether run is one the watch counts: a job of this node's
// with a turn cap, running with its end decided by nothing yet and its resume
// held back by nothing on fleet, the pass's one reading, or in its harness's
// passes after the turn with no verdict on them yet, whatever its turn did
// since. THE CAP HOLDS THE PASSES TOO: their requests are the job's, and a
// marker its agent wrote must not take a working job out of the watch
// (ADR-2865).
func (w *Waiter) watchable(run PendingRun, fleet fleettime.Clock) bool {
	if !w.drivesRun(run) || run.SandboxID == "" || run.Launch.TurnCap <= 0 {
		return false
	}
	if p := run.JobPasses(); p != nil {
		return !p.Collected && p.Over == "" &&
			(run.Status == StatusRunning || run.Status == StatusResumed || run.Status == StatusFinishing)
	}
	return run.Status == StatusRunning && run.Ending == nil && !run.beingEnded() && !run.Held(fleet)
}

// listing begins a listing of the runs and answers its number, which
// [Waiter.track] is handed once the listing is read.
func (w *Waiter) listing() uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.listings++
	return w.listings
}

// track makes the watch count every watchable run of a listing asked at
// listed, numbered gen, and stop counting every other run, but for one watched
// after that listing began ([Waiter.Watch]), which the listing may predate.
func (w *Waiter) track(runs []PendingRun, listed time.Time, gen uint64) {
	fleet := w.fleet().Pinned()
	w.mu.Lock()
	defer w.mu.Unlock()
	seen := make(map[string]bool, len(runs))
	for _, run := range runs {
		if w.watchable(run, fleet) {
			seen[run.TurnID] = true
			w.watchLocked(run, listed)
		}
	}
	for turnID, c := range w.watched {
		if !seen[turnID] && c.since < gen {
			delete(w.watched, turnID)
			w.readings.Uncount(c.run.TurnID, c.run.LaunchID)
		}
	}
}

// watchLocked counts run, as of a row read at listed, keeping the count of its
// job where it is watched already. w.mu is held.
func (w *Waiter) watchLocked(run PendingRun, listed time.Time) {
	if c, ok := w.watched[run.TurnID]; ok && c.run.LaunchID == run.LaunchID {
		c.run, c.listed, c.since = run, listed, w.listings
		return
	} else if ok {
		w.readings.Uncount(c.run.TurnID, c.run.LaunchID)
	}
	w.watched[run.TurnID] = &capWatch{run: run, listed: listed, since: w.listings}
}

// Watch tells this waiter that this node has just opened turnID's run to its
// poll, so a run with a turn cap is counted from the watch's next tick rather
// than from its next pass's listing, up to an interval later: one read of the
// run's row, made before it returns, so the run is watched once it has. A row
// the store did not answer for is left to the next pass's listing.
func (w *Waiter) Watch(ctx context.Context, turnID string) {
	listed := w.now()
	run, found, err := w.pending.Get(ctx, turnID)
	if err != nil {
		log.DebugContext(ctx, "sandbox_cap_watch_unread", "turn_id", turnID, "error", err.Error())
		return
	}
	if !found || !w.watchable(run, w.fleet()) {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.watchLocked(run, listed)
}

// watchLoop reads every watched run's count each [capWatchTick] until ctx ends.
// A round does not wait for its reads: a run whose read is still going is
// passed over by the next ([capWatch.busy]).
func (w *Waiter) watchLoop(ctx context.Context) {
	defer close(w.watchEnded)
	ticker := time.NewTicker(capWatchTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		w.watchRound(ctx)
	}
}

// WatchTick runs one round of the cap watch TO ITS END, every watched run's
// count read once, and returns how many runs it ended. The loop runs the same
// round on [capWatchTick] without waiting for it; exported so a test drives
// one round deterministically.
func (w *Waiter) WatchTick(ctx context.Context) int {
	r := w.watchRound(ctx)
	r.tasks.Wait()
	return int(r.fired.Load())
}

// watchRound starts a read of every watched run's count not being read now, in
// [capWatchReads] slots, and returns as soon as the reads are handed out.
func (w *Waiter) watchRound(ctx context.Context) *round {
	r := &round{}
	manager := w.manager()
	if manager == nil {
		return r
	}
	w.mu.Lock()
	var due []*capWatch
	for _, c := range w.watched {
		if !c.busy && !c.uncounted {
			c.busy = true
			due = append(due, c)
		}
	}
	w.mu.Unlock()
	w.spawnRead(r, func() {
		for i, c := range due {
			select {
			case w.watchSlots <- struct{}{}:
			case <-ctx.Done():
				w.unbusy(due[i:]...)
				return
			}
			w.spawnRead(r, func() {
				defer func() { <-w.watchSlots }()
				defer w.unbusy(c)
				taskCtx, stop := context.WithTimeout(ctx, w.pollBound)
				defer stop()
				if w.countOne(ctx, taskCtx, manager, c) {
					r.fired.Add(1)
				}
			})
		}
	})
	return r
}

// spawnRead runs f as one of a watch round's tasks, which the round's caller
// and the waiter's stop wait for ([Waiter.watchReads]).
func (w *Waiter) spawnRead(r *round, f func()) {
	r.tasks.Add(1)
	w.watchReads.Add(1)
	go func() {
		defer w.watchReads.Done()
		defer r.tasks.Done()
		f()
	}()
}

// unbusy releases each run a round took for a read.
func (w *Waiter) unbusy(watched ...*capWatch) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range watched {
		c.busy = false
	}
}

// countOne reads one watched run's count within taskCtx and ends its job where
// the count is past its cap ([Waiter.endAtTurnCap]), reporting whether it did.
// A box not reached is the poll's to judge, never the watch's. A count read with
// an error is judged on what could be read ([Counter]): one sub-agent's record
// out of reach leaves the run's own requests held to its cap.
func (w *Waiter) countOne(ctx, taskCtx context.Context, manager *Manager, c *capWatch) bool {
	w.mu.Lock()
	run, listed, counter := c.run, c.listed, c.counter
	w.mu.Unlock()
	if counter == nil {
		runner, err := manager.RunnerFor(run.Harness)
		if err != nil {
			return false
		}
		counter = runner.Count(run.Handle())
		w.mu.Lock()
		c.counter, c.uncounted = counter, counter == nil
		w.mu.Unlock()
		if counter == nil {
			return false
		}
	}
	streamed, boxed := counter.Sources()
	var stream RequestCount
	if streamed {
		// OFF THE RUN'S READING, the decoder its collection goes on from.
		read, err := w.readings.Count(taskCtx, run)
		if err != nil {
			log.DebugContext(ctx, "sandbox_cap_watch_unread", "turn_id", run.TurnID, "error", err.Error())
			return false
		}
		stream = read
	}
	var box Sandbox
	if boxed {
		attached, _, err := manager.Attach(taskCtx, Placement(run.Placement), run.SandboxID, run.Harness)
		if err != nil {
			log.DebugContext(ctx, "sandbox_cap_watch_unreached", "turn_id", run.TurnID, "error", err.Error())
			return false
		}
		box = attached
	}
	read, err := counter.Read(taskCtx, box, stream)
	if err != nil {
		log.DebugContext(ctx, "sandbox_cap_watch_unread", "turn_id", run.TurnID, "error", err.Error())
	}
	w.mu.Lock()
	c.most = RequestCount{Requests: max(c.most.Requests, read.Requests),
		InFlight: max(c.most.InFlight, read.InFlight), Undecided: max(c.most.Undecided, read.Undecided),
		Unread: read.Unread, Unjudgeable: read.Unjudgeable}
	count := c.most
	w.mu.Unlock()
	if !count.PastCap(run.Launch.TurnCap) {
		return false
	}
	// THE ROW AS IT STANDS decides how: a job found in its passes since its
	// listing has them cut, its turn's answer read already or due.
	row, cancel := w.rowContext(taskCtx)
	current, found, err := w.pending.Get(row, run.TurnID)
	cancel()
	switch {
	case err != nil:
		log.DebugContext(ctx, "sandbox_cap_watch_unread", "turn_id", run.TurnID, "error", err.Error())
		return false
	case !found || current.LaunchID != run.LaunchID:
		return false
	case current.JobPasses() != nil:
		return w.cutAtTurnCap(ctx, taskCtx, current, count)
	}
	// ONE WHOSE AGENT ASKS NOTHING MORE is past it only by more than its row lets through.
	if count.Straggling = current.JobHold().Straggling(); !count.PastCap(run.Launch.TurnCap) {
		return false
	}
	return w.endAtTurnCap(ctx, taskCtx, run, listed, count)
}

// passesPastTurnCap is the engine's sentence for passes cut at the turn's cap.
const passesPastTurnCap = "past the turn's cap"

// cutAtTurnCap ends run's job's passes at its turn cap, cut
// ([PendingStore.EndPasses]): THE ROW'S VERDICT, which their poll announces
// ([Waiter.pollPasses]), asking the job to end, and their collection reads. A verdict
// that does not land is asked for again by the next tick.
func (w *Waiter) cutAtTurnCap(ctx, taskCtx context.Context, run PendingRun, count RequestCount) bool {
	row, cancel := w.rowContext(taskCtx)
	won, err := w.pending.EndPasses(row, run.TurnID, run.LaunchID, PassCut, passesPastTurnCap)
	cancel()
	if err != nil {
		log.WarnContext(ctx, "sandbox_passes_end_unrecorded", "turn_id", run.TurnID,
			"launch_id", run.LaunchID, "over", string(PassCut), "error", err.Error())
		return false
	}
	w.unwatch(run)
	if won {
		log.InfoContext(ctx, "sandbox_passes_past_turn_cap", "turn_id", run.TurnID, "launch_id", run.LaunchID,
			"agent", run.AgentHandle, "turn_cap", run.Launch.TurnCap, "requests", count.Requests)
	}
	return won
}

// endAtTurnCap marks run's job as ended at its turn cap, the count of the
// run's record having shown it past the cap while it ran
// ([PendingStore.MarkEndedAtTurnCap]), before anything is asked of the job, and
// announces its completion as a poll past a deadline does: its collection then
// ends the job and fails the run at its cap ([Coordinator.readBox]). A mark
// that does not land is asked for again by the next tick; a row that moved on
// is the poll's.
func (w *Waiter) endAtTurnCap(ctx, taskCtx context.Context, run PendingRun, listed time.Time,
	count RequestCount) bool {

	row, cancel := w.rowContext(taskCtx)
	marked, err := w.pending.MarkEndedAtTurnCap(row, run.TurnID, run.LaunchID)
	cancel()
	if err != nil {
		log.WarnContext(ctx, "sandbox_turn_cap_end_unrecorded", "turn_id", run.TurnID,
			"launch_id", run.LaunchID, "error", err.Error(),
			"detail", "the run's stream shows it past its turn cap, and its record could not say so; "+
				"the next tick of the watch asks again before its job is ended")
		return false
	}
	w.unwatch(run)
	if !marked {
		return false
	}
	log.InfoContext(ctx, "sandbox_run_past_turn_cap", "turn_id", run.TurnID, "launch_id", run.LaunchID,
		"agent", run.AgentHandle, "turn_cap", run.Launch.TurnCap, "requests", count.Requests,
		"undecided", count.Undecided, "unread", count.Unread, "unjudgeable", count.Unjudgeable,
		"detail", "the run's stream shows it past its turn cap while it works; the run is ended and "+
			"its turn resumed with what it did")
	// ITS ROOM GOES BACK AS ITS END IS ANNOUNCED, as on a poll's verdict
	// ([Waiter.pollBounded]).
	w.budget().JobOver(run.SandboxID, run.LaunchID)
	return w.announce(ctx, run, listed)
}

// unwatch stops counting run's job.
func (w *Waiter) unwatch(run PendingRun) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if c, ok := w.watched[run.TurnID]; ok && c.run.LaunchID == run.LaunchID {
		delete(w.watched, run.TurnID)
		w.readings.Uncount(run.TurnID, run.LaunchID)
	}
}
