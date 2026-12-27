package runner

import (
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/words"
)

// answeringJoined is decode held to every message that joined the run while it
// worked as well ([Config.Joined]), read at the submission: one the run was
// handed and left unanswered refuses it, naming the message, while the run can
// still answer. Each is held to what it adds to what the run owes already
// ([turn.Reply.With]), so the run is held to the answers its turn is held to once
// it has ended, and never to one twice. Every message missed is named at once, so
// one more call answers them all.
//
// NOT A HAND-OVER: the run named takes what the run read and left unanswered.
func (r *Runner) answeringJoined(decode func(context.Context, map[string]any) (workPayload, error),
	called func() []ledger.Call, surface func() turn.Surface,
) func(context.Context, map[string]any) (workPayload, error) {
	return func(ctx context.Context, args map[string]any) (workPayload, error) {
		w, err := decode(ctx, args)
		if err != nil || turn.Outcome(w.Outcome) == turn.OutcomeHandedOver {
			return w, err
		}
		owed := r.cfg.Reply
		var missed []error
		for _, m := range r.joined(ctx) {
			with := owed.With(turn.ParseReply(m.Owes))
			if with.Equal(owed) {
				continue
			}
			owed = with
			if err := r.answersJoined(ctx, w, m, called(), surface()); err != nil {
				missed = append(missed, err)
			}
		}
		if len(missed) > 0 {
			return workPayload{}, errors.Join(missed...)
		}
		return w, nil
	}
}

// joined is every message handed to the run while it worked that it has not
// handed back ([Config.Joined]). A READ THAT FAILS HOLDS NOBODY UP: it is logged,
// and the turn is still judged by those messages once the run has ended
// ([turn.Check]).
func (r *Runner) joined(ctx context.Context) []steer.Wake {
	if r.cfg.Joined == nil {
		return nil
	}
	joined, err := r.cfg.Joined(ctx)
	if err != nil {
		log.WarnContext(ctx, "joined_messages_unread", "turn_id", r.cfg.Turn.RunID, "error", err.Error(),
			"detail", "the messages that joined the run could not be read, so its submission is held "+
				"only to what its turn was asked; one left unanswered sends the round back")
		return nil
	}
	return joined
}

// answersJoined is nil where submission w answers m, a message that joined the
// run, by the rules the turn's own answers are held to ([typedPickup],
// [decodeWork]), and else why not, naming m by its writer and its id. A MEET'S
// MESSAGE is answered in its meet, and handed back to nobody.
func (r *Runner) answersJoined(ctx context.Context, w workPayload, m steer.Wake, calls []ledger.Call,
	s turn.Surface) error {

	owes, outcome := turn.ParseReply(m.Owes), turn.Outcome(w.Outcome)
	message := fmt.Sprintf("the message from %s (id `%s`), which joined this run while it worked,",
		prompts.WakeWriter(m, r.cfg.Turn.Context.FenceBoundary()), m.ID)
	orBack := ""
	if r.cfg.HandBack != nil {
		orBack = ", or hand the message back with `" + toolname.HandBack + "` where it is not this run's to answer"
	}
	switch {
	case outcome == turn.OutcomeNoAction && m.InAMeet():
		return fmt.Errorf("no_action is not available: %s waits for an answer. Give it in the meet while that is "+
			"open, with `%s`, or with `%s` where it puts an outcome to you, and report what this run did as "+
			"delivered", message, toolname.SpeakInMeet, toolname.AnswerMeetOutcome)
	case outcome == turn.OutcomeNoAction:
		return fmt.Errorf("no_action is not available: %s waits for an answer. Give it where the message came "+
			"from, even to decline, and report that as delivered%s", message, orBack)
	case owes.Item != "" && !r.pickupAnswer(ctx, owes).Accepted():
		return fmt.Errorf("%s hands this run an item: %s%s", message, turn.PickupUntyped, orBack)
	case outcome != turn.OutcomeDelivered:
		return nil
	}
	for _, one := range owes.Owed() {
		eligible, named := citable(w.Deliveries, one, calls, s)
		switch {
		case named:
		case len(eligible) == 0:
			return fmt.Errorf("%s is not answered yet: %w%s", message, undelivered(one, calls, s), orBack)
		default:
			return fmt.Errorf("%s waits for its own answer, and deliveries names no call that gave it: cite "+
				"one of %s as well, or answer the message first if none of them did%s", message,
				words.Or(eligible), orBack)
		}
	}
	return nil
}
