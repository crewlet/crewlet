package runner

import (
	"context"
	"slices"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/toolname"
)

// runsAround is the runs in flight around this turn's run as its launch reads
// them ([Config.Runs], ADR-0176): none where it reads none, or where the read
// fails, which is said; the run then launches alone, told of none and offered
// no tool to wait for them, as a seat with one run is.
func (r *Runner) runsAround(ctx context.Context) []prompts.RunAround {
	if r.cfg.Runs == nil || r.cfg.Turn.RunID == "" {
		return nil
	}
	around, err := r.cfg.Runs.Around(ctx, r.cfg.Turn.Context)
	if err != nil {
		log.WarnContext(ctx, "executor_runs_around_unread", "turn_id", r.cfg.Turn.RunID, "error", err.Error(),
			"detail", "the runs in flight around this run could not be read, so its brief lists none and it "+
				"is offered no tool to wait for them")
		return nil
	}
	return around
}

// runTools is the names of the tools the run is offered for around: every
// one of [RunsAround.Tools] where around holds a run; `list_runs` alone where it
// holds none and colleagues says the turn may call others into a meet, which that
// tool lists the sessions of; else none.
func (r *Runner) runTools(around []prompts.RunAround, colleagues bool) []string {
	if r.cfg.Runs == nil {
		return nil
	}
	var names []string
	for _, tool := range r.cfg.Runs.Tools() {
		if len(around) > 0 || colleagues && tool.Name() == toolname.ListRuns {
			names = append(names, tool.Name())
		}
	}
	return names
}

// besideWork is what a launch's briefs tell of the seat's work beside this
// run's: the runs in flight around it and, on a relaunch, the seat's turns that
// ended meanwhile (ADR-0176), told two ways for the sessions a launch may
// continue: since the turn began, to one that may lack the run's last brief,
// and since that brief, to one that holds it.
type besideWork struct {
	runs                  string
	sinceTurn, sinceBrief string

	// through is the position the run's next brief begins after
	// ([execstate.State.EndedThrough]).
	through int64
}

// besideWork reads [besideWork] for a launch whose list of runs is around and
// which meet reaches. A read that fails is said and tells nothing, and leaves the
// position where it was, so the next brief tells what this one could not.
func (r *Runner) besideWork(ctx context.Context, around []prompts.RunAround, meet prompts.RunsMeet) besideWork {

	fence := r.cfg.Turn.Context.FenceBoundary()
	out := besideWork{runs: prompts.RunsAround(around, fence, meet)}
	if r.cfg.Runs == nil || r.cfg.Resume == nil || r.cfg.Turn.RunID == "" {
		return out
	}
	out.through = r.cfg.Resume.State.EndedThrough
	m, err := r.cfg.Runs.Meanwhile(ctx, r.cfg.Turn.RunID, out.through)
	if err != nil {
		log.WarnContext(ctx, "executor_seat_turns_unread", "turn_id", r.cfg.Turn.RunID, "error", err.Error(),
			"detail", "the seat's turns that ended while this run waited could not be read, so its brief tells "+
				"none; its next one does")
		return out
	}
	// FOR EVERY RECORD FROM HERE ON, the brief's own first, which has these turns' words.
	r.cfg.Turn.Emails = r.cfg.Turn.Emails.With(m.Emails)
	seat := r.cfg.Turn.Context.Handle()
	out.sinceTurn = prompts.SeatMeanwhile(m, seat, fence)
	out.sinceBrief = prompts.SeatMeanwhile(m.SinceBrief(), seat, fence)
	out.through = max(out.through, m.Through)
	return out
}

// then is brief with the sections after it, as a run that starts a session of
// its own on it, or continues one of an earlier turn's, is told them.
func (b besideWork) then(brief prompts.Prompt) prompts.Prompt {
	return brief.Then(prompts.KeyMeanwhile, b.sinceTurn).Then(prompts.KeyRunsAround, b.runs)
}

// after is after opened by the sections, for a continued session: holds says
// it holds the run's last brief.
func (b besideWork) after(holds bool, after []string) []string {
	told := b.sinceTurn
	if holds {
		told = b.sinceBrief
	}
	parts := slices.DeleteFunc([]string{told, b.runs}, func(p string) bool { return p == "" })
	return slices.Concat(parts, after)
}

// beside is t with b told in each telling. A SESSION HOLDS THE RUN'S LAST BRIEF
// only where it holds its job's ([sessionHolds.lacks]) and that job is the last
// the turn launched: one restored from an earlier job's capture never read it.
func (t keptTellings) beside(b besideWork, basis SessionBasis, resume *Resume) keptTellings {
	last := resume != nil && basis.LaunchSeq > 0 && basis.LaunchSeq == resume.Run.LaunchSeq
	add := func(k *keptBrief, holds bool) {
		if k == nil {
			return
		}
		k.after = b.after(holds, k.after)
		if k.unheld != nil {
			k.unheld = b.after(false, k.unheld)
		}
	}
	add(t.held, last && !t.holds.lacks())
	add(t.exact, last && !t.holds.lacks())
	add(t.summed, false)
	return t
}

// beside is t with b told in each telling: the copy in the job's box is the
// last job's own.
func (t inPlaceTellings) beside(b besideWork) inPlaceTellings {
	if t.held != nil {
		t.held.after = b.after(!t.holds.lacks(), t.held.after)
	}
	if t.summed != nil {
		t.summed.after = b.after(false, t.summed.after)
	}
	return t
}
