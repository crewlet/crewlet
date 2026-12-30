package engine

import (
	"context"
	"slices"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// HOW A MEET STANDS is what a run is told wherever it may wait in one, go on with its
// work or close it: whether the meet waits for its own word, and what each of the others
// is doing, read off their runs' rows. No run can see another's session, so a wait that
// ends with nothing heard would leave it guessing whether the rest are at work on what
// it asked, or will never speak.

// meetStanding is how an open meet stands for one participant: the number of the
// message that puts its outcome, 0 for none, whether it waits for that one's word on
// it, and every other participant in it with the people it asked who have not answered,
// both nil where nobody asked ([Engine.meetStands]). The zero value is a meet that is over.
type meetStanding struct {
	Outcome int
	Awaits  types.MeetAwaits
	Others  []builtin.MeetOther
	Asked   []builtin.MeetAsked
}

// meetStands is how m stands for its participant key, the others in it and the people it
// asked read only where others asks for them.
func (e *Engine) meetStands(ctx context.Context, m meet.Meet, key string, others bool) meetStanding {
	if m.ID == uuid.Nil || !m.Open() {
		return meetStanding{}
	}
	stands := meetStanding{Awaits: m.Awaits(key)}
	if m.Outcome != nil {
		stands.Outcome = m.Outcome.Seq
	}
	if !others {
		return stands
	}
	now := e.runSteers.now()
	for _, p := range m.Unanswered() {
		stands.Asked = append(stands.Asked, builtin.MeetAsked{Name: p.Name, Seq: p.Asked, Late: !now.Before(p.Due())})
	}
	for _, p := range m.Participants {
		if p.Key() == key || p.State != meet.StateJoined && p.State != meet.StateCalled {
			continue
		}
		doing := builtin.MeetDoingWaitHere
		if !p.Waits(now) {
			doing = e.memberDoing(ctx, m.ID, p)
		}
		stands.Others = append(stands.Others, builtin.MeetOther{Seat: p.Key(), Done: m.IsDone(p), Owes: p.Owes(),
			Doing: doing})
	}
	return stands
}

// memberDoing is what the run of p, in meet in, is doing, off its row: a turn the meet
// started with no row yet is starting, and a joined run whose row is gone has ended. A
// place naming no run, or a row this node could not read, is unknown.
func (e *Engine) memberDoing(ctx context.Context, in uuid.UUID, p meet.Participant) builtin.MeetDoing {
	switch {
	case p.State == meet.StateCalled:
		return builtin.MeetDoingStart
	case p.TurnID == "":
		return builtin.MeetDoingUnknown
	}
	run, found, err := e.runSteers.store.Get(ctx, p.TurnID)
	switch {
	case err != nil:
		return builtin.MeetDoingUnknown
	case !found && p.How == meet.HowStarted:
		return builtin.MeetDoingStart
	case !found, run.Ending != nil:
		return builtin.MeetDoingEnded
	case p.Unread > 0 && (run.MeetWait != nil && run.MeetWait.Meet == in || run.HearsBesideQuestion()),
		run.MeetBeside.Over(), run.Status == sandbox.StatusAnswered:
		return builtin.MeetDoingStart // CARRIED ON by what was said to it since it parked, or by its answer.
	case run.MeetWait != nil && run.MeetWait.Meet == in:
		return builtin.MeetDoingWaitHere
	case run.HearsBesideQuestion():
		return builtin.MeetDoingWaitPerson
	case run.MeetWait != nil, run.WaitsFor != nil, !slices.Contains(sandbox.Holding, run.Status):
		return builtin.MeetDoingWaitElsewhere
	}
	return builtin.MeetDoingWork
}

// meetWorks reports whether a seat joined in m works on and may still speak there: one
// done with its outcome has nothing left to say ([meet.Meet.Wait]).
func (e *Engine) meetWorks(ctx context.Context, m meet.Meet) bool {
	return slices.ContainsFunc(m.Participants, func(p meet.Participant) bool {
		return p.State == meet.StateJoined && !m.IsDone(p) && e.runSpeaks(ctx, uuid.Nil, p)
	})
}

// runSpeaks reports whether p's run may say something in its meet unasked: its row
// holds a slot of its seat and waits on nothing, neither a person, a run nor a meet, but
// for carried, a meet whose record says nothing keeps p waiting there, so what carries
// it on is written on its row or on its way to it. A run not known to be over or to wait
// may: nothing is refused or closed on a silence.
func (e *Engine) runSpeaks(ctx context.Context, carried uuid.UUID, p meet.Participant) bool {
	switch e.memberDoing(ctx, carried, p) {
	case builtin.MeetDoingEnded, builtin.MeetDoingWaitPerson, builtin.MeetDoingWaitElsewhere:
		return false
	}
	return true
}
