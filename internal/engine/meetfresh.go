package engine

import (
	"context"
	"errors"
	"slices"

	"github.com/crewlet/crewlet/internal/meet"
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
