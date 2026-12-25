package sandbox

import (
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A SEALED BOX IS TRIED AS A KEPT ONE IS ([maxKeptCuts], keptbeside.go): a launch that
// fails with it ends and gives it back, and after three in a row a new box is made beside
// it, which it is released for once a job starts there. Its row counts them
// ([executorkeep.BoxArchiveRow.Tries]), so whichever node launches next goes on from there.

// ErrSealedWaits marks a launch that ended because its conversation's box, sealed to move,
// could not be restored yet for nothing the box is at fault for: the log, the object store
// or the cell did not answer, a download its setup makes was down, or the node's restores
// stayed busy. The turn's message waits rather than spend its deliveries on it.
var ErrSealedWaits = errors.New("sandbox: the conversation's box could not be restored yet")

// sealedUnread ends a launch that took nothing yet, for err: NOT KNOWN IS NOT LOST, and a
// new box would end the turn past the work in the sealed one.
func (c *Coordinator) sealedUnread(ctx context.Context, req LaunchRequest, base string, err error) keptTake {
	log.WarnContext(ctx, "sandbox_sealed_unread", "turn_id", req.Turn.TurnID, "sealed_turn", base,
		"error", err.Error(), "detail", "the launch ends, and a later one tries the sealed box again")
	return keptTake{err: fmt.Errorf("sandbox: restoring the box the conversation's last turn left: %w", err),
		waits: &keptWait{asks: c.stillAsked(ctx, req)}}
}

// stillAsked reports whether req's launch would go on but for what failed it.
func (c *Coordinator) stillAsked(ctx context.Context, req LaunchRequest) bool {
	return ctx.Err() == nil && c.launchOver(ctx, req) == nil
}

// notTheBox reports whether err, of a launch with a sealed box, says nothing of that box.
func notTheBox(ctx context.Context, err error) bool {
	why, _ := WhyOf(err)
	return unasked(ctx, err) || why == WhySetupUnavailable || errors.Is(err, ErrBoxArchiveUnanswered)
}

// sealedFailed gives row, taken for req's turn, back for the conversation's next launch,
// the launch having failed for err: counted where the box may be what failed it, fault
// saying that something in it did. It answers what the launch's error says, and whether
// the box is now tried as often as one is.
func (c *Coordinator) sealedFailed(ctx context.Context, req LaunchRequest, row executorkeep.BoxArchiveRow,
	fault bool, err error) (waits *keptWait, spent bool) {

	asked, spared := c.stillAsked(ctx, req), notTheBox(ctx, err)
	tries := row.Tries
	waits = &keptWait{asks: asked && spared}
	if fault && asked && !spared {
		tries++
		waits.failed = tries
	}
	log.WarnContext(ctx, "sandbox_sealed_restore_failed", "turn_id", req.Turn.TurnID, "sealed_turn", row.Turn,
		"tries", tries, "counted", waits.failed > 0, "error", err.Error())
	c.returnSealed(ctx, req, row, tries)
	return waits, tries >= maxKeptCuts
}

// returnSealed gives row back from req's turn, tries counted. One that could not be stays
// that turn's, which its next launch takes again and any other once it has ended.
func (c *Coordinator) returnSealed(ctx context.Context, req LaunchRequest, row executorkeep.BoxArchiveRow, tries int) {
	writing, done := detached(ctx)
	defer done()
	if err := c.kept.archives.Return(writing, row, req.Turn.TurnID, tries); err != nil {
		log.WarnContext(ctx, "sandbox_sealed_not_given_back", "turn_id", req.Turn.TurnID, "sealed_turn", row.Turn,
			"tries", tries, "error", err.Error(), "detail", "the sealed box stays this turn's until it ends")
	}
}

// besideSealed starts a new box beside row, tried as often as a box is. One a turn still
// holds is taken first, which says whether that turn lives, and given straight back.
// tried is false where the row is gone.
func (c *Coordinator) besideSealed(ctx context.Context, req LaunchRequest,
	row executorkeep.BoxArchiveRow) (took keptTake, tried bool) {

	if row.TakenBy != "" {
		switch err := c.kept.archives.Take(ctx, row, req.Turn.TurnID); {
		case errors.Is(err, ErrBoxArchiveTaken):
			return keptTake{reason: executorkeep.BoxTaken}, true
		case errors.Is(err, ErrNoBoxArchive):
			return keptTake{}, false
		case err != nil:
			return c.sealedUnread(ctx, req, row.Turn, fmt.Errorf("recording that this turn takes it: %w", err)), true
		}
		c.returnSealed(ctx, req, row, maxKeptCuts)
	}
	return keptTake{reason: executorkeep.BoxUnstartable, besideSealed: &row}, true
}

// returnSealed gives the sealed box the launch restored back, the launch over for cause
// ([Coordinator.sealedFailed]): its new box is killed, and the archive makes another.
func (o *launchOpening) returnSealed(ctx context.Context, cause error) {
	if o.sealed == nil || o.begun {
		return // BEGUN, it was released: the row names the box made of it
	}
	o.waits, _ = o.c.sealedFailed(ctx, o.req, *o.sealed, o.fault, cause)
	o.sealed = nil
}

// retryBesideSealed gives the sealed box this launch made a new one beside one more try, as
// [launchOpening.retryBeside] does a kept one.
func (o *launchOpening) retryBesideSealed(ctx context.Context, cause error) {
	if o.besideSealed == nil {
		return
	}
	o.waits = &keptWait{failed: maxKeptCuts}
	if !o.fault || notTheBox(ctx, cause) || !o.c.stillAsked(ctx, o.req) {
		return
	}
	o.waits = &keptWait{both: true}
	o.c.returnSealed(ctx, o.req, *o.besideSealed, maxKeptCuts-1)
}
