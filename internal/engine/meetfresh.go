package engine

import (
	"context"
	"errors"
	"slices"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/toolname"
)

// sayFreshSession tells each open meet the run of turnID is joined in that it
// goes on in a fresh session, which does not hold the meet's earlier words
// ([meetFreshSessionWord]): where launch, a relaunch of the turn, continued no
// session of the run's (its own verdict, fellBack false), or where its box
// started one of its own in place of the one it continued (fellBack). Once per
// launch: the launch that decided it and the write recording the box's start
// each tell it once. A first launch says nothing, since its run met nobody yet,
// and a fallback beside a launch that already said so says nothing again.
// Best effort until the record owes the word ([meet.Meet.FreshSessionSaid]).
func (e *Engine) sayFreshSession(ctx context.Context, turnID, launch string, fellBack bool) {
	if e.meets == nil || e.runSteers == nil || e.runSteers.store == nil {
		return
	}
	run, found, err := e.runSteers.store.Get(ctx, turnID)
	switch {
	case err != nil:
		log.WarnContext(ctx, "meet_fresh_session_unsaid", "turn_id", turnID, "launch_id", launch,
			"error", err.Error(), "detail", "the run goes on in a fresh session and its meets are not "+
				"told; "+toolname.ReadMeet+" still has their words for it")
		return
	case !found, run.LaunchID != launch, run.LaunchSeq < 2, len(run.Meets) == 0:
		return
	case fellBack && run.Launch.NotContinued != nil:
		return
	}
	for _, id := range run.Meets {
		m, err := e.meets.Get(ctx, id)
		if err != nil {
			log.WarnContext(ctx, "meet_fresh_session_unsaid", "turn_id", turnID, "meet", id.String(),
				"error", err.Error(), "detail", "the meet is not told the run goes on in a fresh session")
			continue
		}
		key := meetSpeaker(m, run)
		if p, in := m.Participant(key); !in || p.State != meet.StateJoined || !m.Open() ||
			!runInMeet(run, m, key) {
			continue
		}
		at := e.runSteers.now().UTC()
		m, err = e.changeMeet(ctx, id, func(cur meet.Meet) (meet.Meet, error) {
			return cur.FreshSessionSaid(key, at)
		}, func(cur meet.Meet) bool {
			return slices.ContainsFunc(cur.Unsent, func(w meet.Word) bool { return w.About == key && w.At.Equal(at) })
		})
		e.sayOwed(ctx, m, wordSaid{})
		if err != nil && !errors.Is(err, meet.ErrClosed) && !errors.Is(err, meet.ErrNotParticipant) {
			log.WarnContext(ctx, "meet_fresh_session_unsaid", "turn_id", turnID, "meet", id.String(),
				"error", err.Error(), "detail", "the meet is not told the run goes on in a fresh session")
		}
	}
}

// sayRelaunched is [Engine.sayFreshSession] for a launch that continued no
// session of its run's ([sandbox.CoordinatorOptions.FreshSession]).
func (e *Engine) sayRelaunched(ctx context.Context, turnID, launch string) {
	e.sayFreshSession(ctx, turnID, launch, false)
}

// sayFellBack is [Engine.sayFreshSession] for a job whose box started a
// session of its own ([bridgeLedger.fellBack]).
func (e *Engine) sayFellBack(ctx context.Context, turnID, launch string) {
	e.sayFreshSession(ctx, turnID, launch, true)
}

// meetFreshSessionWord is the engine's word to a meet that the participant key
// names goes on in a fresh session: the others learn why it may ask again what
// was said, and it, reading the meet's messages, where the words are.
func meetFreshSessionWord(key string) string {
	return key + " continues in a fresh session and does not hold this meet's earlier words; `" +
		toolname.ReadMeet + "` has them."
}

// meetsNow is wakes with each meet's message saying how its meet stands for run by
// now ([steer.Wake.MeetNow]): a brief tells it after the job it was sent to, and
// the meet may have closed, or the run left it, since.
func (e *Engine) meetsNow(ctx context.Context, run sandbox.PendingRun, wakes []runner.HeldWake) []runner.HeldWake {
	stands := map[string]steer.MeetNow{}
	for i := range wakes {
		w := &wakes[i].Wake
		if !w.InAMeet() {
			continue
		}
		now, read := stands[w.Meet]
		if !read {
			now = e.meetNow(ctx, run, w.Meet)
			stands[w.Meet] = now
		}
		w.MeetNow = now
	}
	return wakes
}

// meetNow is how the meet id names stands for run: UNKNOWN IS SAID, never taken
// for open or closed, and never a retry, since `read_meet` answers it in the run.
func (e *Engine) meetNow(ctx context.Context, run sandbox.PendingRun, id string) steer.MeetNow {
	parsed, err := uuid.Parse(id)
	if err != nil || e.meets == nil {
		return steer.MeetUnknown
	}
	m, err := e.meets.Get(ctx, parsed)
	switch {
	case errors.Is(err, meet.ErrNoMeet):
		return steer.MeetClosed
	case err != nil:
		log.WarnContext(ctx, "meet_standing_unread", "turn_id", run.TurnID, "meet", id, "error", err.Error(),
			"detail", "the run's next brief tells the meet's messages and says that whether it is still "+
				"open could not be read")
		return steer.MeetUnknown
	case !m.Open():
		return steer.MeetClosed
	}
	key := meetSpeaker(m, run)
	if p, in := m.Participant(key); !in || p.State == meet.StateLeft || !runInMeet(run, m, key) {
		return steer.MeetLeft
	}
	return steer.MeetOpen
}
