package sandbox

import (
	"context"
	"errors"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// pollsPasses reports whether run's job is one whose harness's own passes after
// its turn this waiter drives to OVER ([RunPasses]): in a box its node launched,
// not yet collected, and either no ending decided or its ending waiting on them
// in [StatusFinishing]. Any other ending's own read cuts them (ADR-2865).
func (w *Waiter) pollsPasses(run PendingRun) bool {
	return w.drivesRun(run) && run.passesRunning() && run.SandboxID != "" &&
		(run.Ending == nil || run.Status == StatusFinishing)
}

// announcesOver reports whether run's announcement is its passes' end rather
// than its turn's answer: its ending waits on them, and the row records them
// over.
func (r PendingRun) announcesOver() bool {
	p := r.JobPasses()
	return r.Status == StatusFinishing && p != nil && p.Over != ""
}

// pollPasses is one task for a job in its passes: it records their end on the
// row where this poll finds it (THE ROW'S VERDICT IS THE AUTHORITY; an
// announcement only routes it), then announces what is due. The turn's answer
// while the job's row still runs, unclaimed; OVER while its ending waits on
// them; nothing for a turn that resumed, whose frame reads the row
// ([Coordinator.awaitPasses]). A verdict the job did not reach by itself has it
// asked to end first ([Waiter.askPassesEnd]). Reports whether it announced.
func (w *Waiter) pollPasses(ctx, taskCtx context.Context, manager *Manager, run PendingRun, read time.Time) bool {
	if p := run.JobPasses(); p.Over == "" {
		outcome, why := w.passesState(taskCtx, manager, run, *p)
		if outcome != "" {
			won, err := w.pending.EndPasses(ctx, run.TurnID, run.LaunchID, outcome, why)
			if err != nil || !won {
				// Unwritten or written by another (a stop, a loss): the
				// next pass reads the row as it stands.
				if err != nil {
					log.WarnContext(ctx, "sandbox_passes_end_unrecorded", "turn_id", run.TurnID,
						"launch_id", run.LaunchID, "over", string(outcome), "error", err.Error())
				}
				return false
			}
			log.InfoContext(ctx, "sandbox_passes_over", "turn_id", run.TurnID, "launch_id", run.LaunchID,
				"over", string(outcome), "why", why)
			ended := *p
			ended.Over, ended.Why = outcome, why
			run.Passes = &ended
		} else {
			w.hastenForRoom(ctx, run, *p)
		}
	}
	// ITS ROOM GOES BACK HERE, as a job's does on its poll's verdict
	// ([Waiter.pollBounded]).
	if over := run.JobPasses().Over; over != "" {
		w.budget().JobOver(run.SandboxID, run.LaunchID)
		if over == PassCut || over == PassStopped {
			w.askPassesEnd(taskCtx, manager, run)
		}
	}
	switch {
	case run.Status == StatusRunning && run.Ending == nil:
		return w.announce(ctx, run, read)
	case run.announcesOver():
		return w.announce(ctx, run, read)
	}
	return false
}

// hastenForRoom brings the passes p of run's job forward where they may be what its
// own answer waits for. A LAUNCH WAITING FOR ROOM HOLDS its turn's slot and its
// seat's control topic, and the answer needs both to be claimed: with these passes
// holding the room, each waits for the other until the passes' bound. So asked at
// every poll, for a launch may start to wait long after the answer went out.
//
// NEVER WITHIN A POLL'S INTERVAL of the passes' start, a nudge polling again within
// seconds: an answer claimed in time keeps its passes whole, or a full node would
// never let a seat finish writing down what it learned.
func (w *Waiter) hastenForRoom(ctx context.Context, run PendingRun, p RunPasses) {
	budget := w.budget()
	if !HasteForRoom.hastens(&run) || run.Held(w.fleet()) || p.Hastened != "" ||
		budget.Short() == (BoxRoom{}) || budget.Holds(run.SandboxID) == (BoxRoom{}) {
		return
	}
	if now, err := w.pending.RunsNow(ctx); err != nil || !p.Since.StoodFor(now, w.interval) {
		return
	}
	won, err := w.pending.HastenPasses(ctx, run.TurnID, run.LaunchID, HasteForRoom, PassesRoomWait)
	switch {
	case err != nil:
		log.WarnContext(ctx, "sandbox_passes_unhastened", "turn_id", run.TurnID, "launch_id", run.LaunchID,
			"error", err.Error())
	case won:
		log.InfoContext(ctx, "sandbox_passes_hastened", "turn_id", run.TurnID, "launch_id", run.LaunchID,
			"why", passesForRoom, "within", PassesRoomWait.String(),
			"detail", "the turn's answer is held up while a launch waits for the room its harness's own "+
				"passes hold; they are cut then, unless they end sooner")
	}
}

// askPassesEnd asks run's job to end, its passes cut or stopped on the row while
// it runs on, once per job: no collection may come for as long as the turn that
// resumed works on, and the harness would go on spending meanwhile. BEST EFFORT:
// one that fails is asked again by the next poll, one that cannot be asked or
// does not end is killed by the collection ([Coordinator.endJob]).
func (w *Waiter) askPassesEnd(ctx context.Context, manager *Manager, run PendingRun) {
	w.mu.Lock()
	seen := w.closings[run.TurnID]
	w.mu.Unlock()
	if seen.launch == run.LaunchID && !seen.asked.IsZero() {
		return
	}
	provider, err := manager.Provider(Placement(run.Placement))
	if err != nil {
		return
	}
	runner, err := manager.RunnerFor(run.Harness)
	if err != nil {
		return
	}
	box, _, err := w.reach(ctx, provider, run)
	if box == nil && err == nil {
		return
	}
	heard := false
	if err == nil {
		heard, err = w.askClosing(ctx, run, box, runner)
	}
	if err != nil {
		log.DebugContext(ctx, "sandbox_passes_end_unasked", "turn_id", run.TurnID, "launch_id", run.LaunchID,
			"error", err.Error())
		return
	}
	now := w.now()
	w.mu.Lock()
	w.closings[run.TurnID] = closingSince{launch: run.LaunchID, since: now, asked: now}
	w.mu.Unlock()
	log.InfoContext(ctx, "sandbox_passes_asked_to_end", "turn_id", run.TurnID, "launch_id", run.LaunchID,
		"sandbox_id", run.SandboxID, "over", string(run.JobPasses().Over), "heard", heard)
}

// enterFinishing is a poll that found run's job FINISHING ([JobFinishing]): its
// agent done, its harness's own passes alone running. It records them on the
// row from the box's marker ([PendingStore.MarkFinishing]), bound at the
// runner's, and answers the turn's answer due, which the claim reads while
// they run ([BoxReadAnswer]). A marker not read or not recorded leaves the job
// to the next poll, offered for no save: a save pauses a harness at work.
func (w *Waiter) enterFinishing(ctx context.Context, run PendingRun, box Sandbox, runner Runner) pollState {
	passer, ok := runner.(PassRunner)
	if !ok {
		return pollRunning
	}
	mark, ok, err := passer.PassMark(ctx, box, run.Handle())
	if err != nil {
		log.WarnContext(ctx, "sandbox_finishing_marker_unread", "turn_id", run.TurnID, "error", err.Error())
	}
	passes, bound := NamedPasses(mark.Passes), min(mark.Bound, passer.PassBound())
	if !ok || len(passes) == 0 || bound <= 0 {
		return pollRunning
	}
	_, won, err := w.pending.MarkFinishing(ctx, run.TurnID, run.LaunchID, passes, bound)
	if err != nil {
		log.WarnContext(ctx, "sandbox_passes_unrecorded", "turn_id", run.TurnID,
			"launch_id", run.LaunchID, "error", err.Error())
		return pollRunning
	}
	if !won {
		// Marked already, or the run moved on: the next pass reads the row
		// as it stands, and a job marked in its passes is theirs to announce.
		return pollRunning
	}
	return pollAnswered
}

// passesState is how this poll finds a job's passes: over (done, lost, or cut at
// their bound or the turn's cap) with why, or "" while they run. A box this node
// cannot reach for the give-up window has lost them, as a running job's poll
// gives it up.
func (w *Waiter) passesState(ctx context.Context, manager *Manager, run PendingRun, p RunPasses) (PassOutcome, string) {
	provider, err := manager.Provider(Placement(run.Placement))
	if err != nil {
		return PassLost, "no box backend serves the run's placement " + run.Placement
	}
	box, _, err := w.reach(ctx, provider, run)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return "", ""
		}
		if _, giveUp := w.fail(run.TurnID, err); giveUp {
			return PassLost, "its box could not be reached: " + err.Error()
		}
		return "", ""
	}
	if box == nil {
		return "", ""
	}
	w.succeed(run.TurnID)
	if touchErr := box.Touch(ctx); touchErr != nil {
		log.DebugContext(ctx, "sandbox_keepalive_failed", "turn_id", run.TurnID, "error", touchErr.Error())
	}
	runner, err := manager.RunnerFor(run.Harness)
	if err != nil {
		return PassLost, "no runner serves its harness " + run.Harness
	}
	state, err := runner.Poll(ctx, box, run.Handle())
	switch {
	case err == nil && state == JobEnded:
		return PassDone, ""
	case err == nil && state == JobLost:
		return PassLost, "its job was killed with its engine"
	}
	// RUNNING, CLOSING OR UNANSWERED: timed by the row, on the store's clock,
	// so a restarted node or another times them as the first did.
	now, nowErr := w.pending.RunsNow(ctx)
	switch {
	case nowErr != nil:
		return "", ""
	case p.Until.StoodFor(now, 0):
		return PassCut, p.pastBound()
	case run.PastDeadline(w.fleet()):
		return PassCut, "past the turn's wall-clock cap"
	}
	return "", ""
}

// publishOver announces the end of a job's passes ([types.ExecutorPassesOver]):
// once to the event store, as [Waiter.publishCompletion] announces a turn's
// answer, and every time to the seat's control topic.
func (w *Waiter) publishOver(ctx context.Context, run PendingRun, public bool, read time.Time) error {
	over := types.ExecutorPassesOver{
		Agent: run.AgentID, AgentHandle: run.AgentHandle, RoleName: run.Role, TurnID: run.TurnID,
		LaunchID: run.LaunchID, WorkKey: run.WorkKey, SandboxID: run.SandboxID, Harness: run.Harness,
		Over: string(run.JobPasses().Over),
	}
	announcement := events.New(over, events.TraceContext{TraceID: run.TraceID, ParentSpanID: run.SpanID})
	announcement.Source, announcement.Timestamp = run.Role, instant(w.mint)
	askedRow(announcement, read)
	if public {
		if err := w.queue.Publish(ctx, topics.Event(over.EventType()), announcement); err != nil {
			return err
		}
	}
	control := controlSubject(run.AgentID)
	if control == "" {
		log.WarnContext(ctx, "sandbox_completion_unroutable", "turn_id", run.TurnID, "agent", run.AgentHandle)
		return nil
	}
	return w.queue.Publish(ctx, control, announcement)
}
