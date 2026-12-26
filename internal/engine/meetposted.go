package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/named"
	"github.com/crewlet/crewlet/internal/tools"
)

// outcomePostedBudget bounds recording where a meet's outcome was posted, which
// the posting call's answer waits for: a read of the run's row, a listing of
// the meets and one write, milliseconds each on the store that just took the
// call's record.
const outcomePostedBudget = 5 * time.Second

// outcomePosted records that turnID's post may be a meet's outcome, on each
// meet with one to post its words cite ([meet.CitationsIn]) and its seat is the one to
// post for ([meet.Meet.PostOutcome]): what the meet's page says the outcome was
// posted on. The engine posts none itself and holds nobody to citing one: an
// outcome that cites no meet is posted all the same, and the page says nothing
// of it. Best effort, for the same reason.
func (e *Engine) outcomePosted(ctx context.Context, turnID string, post tools.Posted) {
	cited := meet.CitationsIn(post.Words)
	if len(cited) == 0 || e.meets == nil || e.runSteers == nil || e.runSteers.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, outcomePostedBudget)
	defer cancel()
	if err := e.recordPosted(ctx, turnID, post.On, cited); err != nil {
		log.WarnContext(ctx, "meet_outcome_posted_unrecorded", "turn_id", turnID, "on", post.On.ID,
			"error", err.Error(), "detail", "the post stands; the page of the meet it cites does not say the "+
				"outcome was posted there")
	}
}

// recordPosted is [Engine.outcomePosted]'s write to every meet cited, each
// apart: one that fails leaves the others.
func (e *Engine) recordPosted(ctx context.Context, turnID string, on named.Ref, cited meet.Citations) error {
	run, found, err := e.runSteers.store.Get(ctx, turnID)
	if err != nil || !found {
		return err
	}
	meets, err := e.meets.AllMeets(ctx)
	if err != nil {
		return err
	}
	var failed []error
	for _, m := range meets {
		if !cited.Of(m.ID) {
			continue
		}
		var row types.MeetOutcomePosted
		_, err := e.meets.Update(ctx, m.ID, func(cur meet.Meet) (meet.Meet, error) {
			next, r, err := cur.PostOutcome(run.AgentHandle, on)
			row = r
			return next, err
		})
		switch {
		case err == nil:
			e.publishMeetRow(ctx, meetWriterOf(run), &row)
		case errors.Is(err, meet.ErrNoChange), errors.Is(err, meet.ErrNoOutcome), errors.Is(err, meet.ErrNoMeet):
			// Another seat's to post, posted already, open with no outcome yet, or
			// purged since the listing: words that name a meet, as any may.
		default:
			failed = append(failed, fmt.Errorf("engine: where meet %s's outcome was posted: %w", m.ID, err))
		}
	}
	return errors.Join(failed...)
}
