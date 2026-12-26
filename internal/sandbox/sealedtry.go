package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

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

// SealedWaitError is [ErrSealedWaits] of one box, with what is looked at until a launch is
// worth another try: Turn left the box ([Coordinator.SealedAway]), ended at Ended and named
// KeptOn as the node keeping it, "" for none; By is the turn whose launch ended.
type SealedWaitError struct {
	Turn, KeptOn, By string
	Ended            time.Time
	Err              error
}

func (e *SealedWaitError) Error() string { return e.Err.Error() }
func (e *SealedWaitError) Unwrap() error { return e.Err }

// waitingFor is err, of run's launch, where it says that its message waits for the box
// run's base left, with what that turn's end says of the box.
func waitingFor(err error, run PendingRun) error {
	box, waits := errors.AsType[*SealedWaitError](err)
	if waits && run.Base != nil && run.Base.Session != nil && run.Base.Session.Turn == box.Turn {
		box.By, box.KeptOn, box.Ended = run.TurnID, run.Base.Session.KeptOn, run.Base.Session.EndedAt
	}
	return err
}

// sealedAwayAsk bounds [Coordinator.SealedAway]: a store that breaks a read off takes most
// of a minute to say so.
const sealedAwayAsk = time.Minute

// SealedAway is why a launch could not restore the sealed box turn of handle left yet, asked
// for one that waits for it, and nil once it is worth a try: what every restore needs
// answers, up to the object's first byte, or the box is gone or past its age, which a launch
// says. A TRY IS A WHOLE TURN, so an outage of any of them costs its conversation one, not
// one at each wait. Nor is one while another turn restores the box. What only a launch meets
// (a download its setup makes, the node's restores all busy) is left to it, and so is a seat
// of another node's. [ErrNoBoxArchive] is a log that names none: whether one can be is the
// node's to say that keeps the box.
func (c *Coordinator) SealedAway(ctx context.Context, handle, turn string) error {
	if _, held := c.leaseOf(handle); !held || c.kept.archives == nil {
		return nil
	}
	ctx, done := context.WithTimeout(ctx, sealedAwayAsk)
	defer done()
	_, off, err := c.kept.archives.Sealing(ctx)
	if err != nil {
		return fmt.Errorf("reading whether the company restores sealed boxes: %w", err)
	}
	if kept, found, unread := c.keptOf(ctx, turn); off == "" && unread == nil && found && kept.naming() {
		if _, here, open := c.nameSettled(ctx, kept); open != nil || here {
			return open
		}
	}
	row, err := c.kept.archives.Read(ctx, handle, turn)
	switch {
	case errors.Is(err, ErrNoBoxArchive) && off != "":
		return nil
	case err != nil:
		return fmt.Errorf("reading what the log names of it: %w", err)
	}
	switch hold, holdErr := c.sealedHeld(ctx, row, ""); {
	case holdErr != nil:
		return fmt.Errorf("reading whether the turn that took it is still at work: %w", holdErr)
	case hold == heldRestoring:
		return fmt.Errorf("waiting for turn %s: %w", row.TakenBy, ErrBoxArchiveTaken)
	}
	now, err := c.pending.RunsNow(ctx)
	switch {
	case err != nil:
		return fmt.Errorf("reading its age: %w", err)
	case sealedAged(row, now):
		return nil
	}
	archive, err := c.kept.archives.Open(ctx, row)
	if err == nil {
		_, err = io.ReadFull(archive, make([]byte, 1))
		_ = archive.Close()
	}
	if errors.Is(err, ErrBoxArchiveUnanswered) || ctx.Err() != nil {
		return fmt.Errorf("reading its archive: %w", cmp.Or(err, ctx.Err()))
	}
	return nil
}

// sealedUnread ends a launch that took nothing yet, for err: NOT KNOWN IS NOT LOST, and a
// new box would end the turn past the work in the sealed one.
func (c *Coordinator) sealedUnread(ctx context.Context, req LaunchRequest, base string, err error) keptTake {
	log.WarnContext(ctx, "sandbox_sealed_unread", "turn_id", req.Turn.TurnID, "sealed_turn", base,
		"error", err.Error(), "detail", "the turn waits, and the sealed box is tried again later")
	return keptTake{err: fmt.Errorf("sandbox: restoring the box the conversation's last turn left: %w", err),
		waits: &keptWait{asks: c.stillAsked(ctx, req), turn: base}}
}

// restoreAsked is [Coordinator.restoreSealed], tried again while what it needs does not answer
// where req's messages cannot wait for the box ([LaunchRequest.MustStart]); then a new one.
func (c *Coordinator) restoreAsked(ctx context.Context, m *Manager, req LaunchRequest, keeper boxKeeper,
	base string, setup sealedSetup) (took keptTake, tried bool) {

	if !req.MustStart {
		return c.restoreSealed(ctx, m, req, keeper, base, setup)
	}
	waiting, end := c.whileWaiting(ctx, req)
	defer end()
	if req.Held.Until(waiting, func() bool {
		took, tried = c.restoreSealed(ctx, m, req, keeper, base, setup)
		return took.waits == nil || !took.waits.asks
	}) || !c.stillAsked(ctx, req) {
		return took, tried
	}
	log.WarnContext(ctx, "sandbox_sealed_unanswered", "turn_id", req.Turn.TurnID, "sealed_turn", base,
		"error", took.err.Error(), "detail", "the turn's messages cannot wait for its box, so it starts in a new one")
	return keptTake{reason: executorkeep.BoxUnanswered}, true
}

// stillAsked reports whether req's launch would go on but for what failed it.
func (c *Coordinator) stillAsked(ctx context.Context, req LaunchRequest) bool {
	return ctx.Err() == nil && c.launchOver(ctx, req) == nil
}

// sealedHold is what the turn the log has restoring a sealed box is doing with it.
type sealedHold string

const (
	// heldOver is nobody, the asking turn, or a turn with no run row left: over, whatever
	// the log heard of it, so the box is the next turn's to take.
	heldOver sealedHold = ""
	// heldRestoring is a turn whose launch may still give it back or start its job in it.
	heldRestoring sealedHold = "restoring"
	// heldRestored is a turn that works in the box made of it.
	heldRestored sealedHold = "restored"
	// heldAside is a turn at work in another box, whose return the log never heard: the
	// sealed one is that turn's to take again.
	heldAside sealedHold = "aside"
)

// sealedHeld judges row's holder for turn by the holder's RUN ROW, never by which of the two
// is the earlier: a turn parked on a question gives its seat up, so a conversation's next one
// may run beside it, and a box restored twice would be two copies of one work. The row is
// opened before a launch takes a box and goes only once the turn is over, on a node cut off
// from the store after the host grace.
func (c *Coordinator) sealedHeld(ctx context.Context, row executorkeep.BoxArchiveRow, turn string) (sealedHold, error) {
	if row.TakenBy == "" || row.TakenBy == turn {
		return heldOver, nil
	}
	run, found, err := c.pending.Get(ctx, row.TakenBy)
	switch {
	case err != nil:
		return "", fmt.Errorf("turn %s's run: %w", row.TakenBy, err)
	case !found:
		return heldOver, nil
	case run.Status == StatusLaunching:
		return heldRestoring, nil
	// THE ROW'S OWN DATE, which only a box restored from it carries: a new one of that turn
	// is dated at the turn's launch, long after the sealed box's first.
	case run.BoxSince.Equal(sealedSince(row)):
		return heldRestored, nil
	case run.Status == StatusResumed || run.Status == StatusReseed: // MAY BE LAUNCHING AGAIN
		return heldRestoring, nil
	}
	return heldAside, nil
}

// notTheBox reports whether err, of a launch with a sealed box, says nothing of that box.
func notTheBox(ctx context.Context, err error) bool {
	why, _ := WhyOf(err)
	return unasked(ctx, err) || why == WhySetupUnavailable || notHanded(err) || errors.Is(err, ErrBoxArchiveUnanswered)
}

// sealedFailed gives row, taken for req's turn, back for the conversation's next launch,
// the launch having failed for err: counted where the box may be what failed it, fault
// saying that something in it did. It answers what the launch's error says, and whether
// the box is now tried as often as one is. row says who holds it from then on.
func (c *Coordinator) sealedFailed(ctx context.Context, req LaunchRequest, row *executorkeep.BoxArchiveRow,
	fault bool, err error) (waits *keptWait, spent bool) {

	asked, spared := c.stillAsked(ctx, req), notTheBox(ctx, err)
	tries := row.Tries
	waits = &keptWait{asks: asked && spared, turn: row.Turn}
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
// that turn's, which its next launch takes again, or the conversation's next turn.
func (c *Coordinator) returnSealed(ctx context.Context, req LaunchRequest, row *executorkeep.BoxArchiveRow, tries int) {
	writing, done := detached(ctx)
	defer done()
	if err := c.kept.archives.Return(writing, *row, req.Turn.TurnID, tries); err != nil {
		log.WarnContext(ctx, "sandbox_sealed_not_given_back", "turn_id", req.Turn.TurnID, "sealed_turn", row.Turn,
			"tries", tries, "error", err.Error(), "detail", "the sealed box stays this turn's, its try "+
				"counted, until its next launch or the conversation's next turn takes it")
		return
	}
	row.TakenBy = ""
}

// takeSealed takes row for turn ([BoxArchives.Take]), which holds it from then on. ONE WHOSE
// ANSWER WAS LOST IS READ BACK: landed, it counts as a try, so a log slow to answer would have
// the box given up after three launches that never restored it once.
func (c *Coordinator) takeSealed(ctx context.Context, row *executorkeep.BoxArchiveRow, turn string) error {
	err := c.kept.archives.Take(ctx, *row, turn)
	if err != nil && !errors.Is(err, ErrNoBoxArchive) && !errors.Is(err, ErrBoxArchiveTaken) {
		if now, unread := c.kept.archives.Read(ctx, row.Handle, row.Turn); unread == nil && now.TakenBy == turn {
			log.InfoContext(ctx, "sandbox_sealed_take_read_back", "turn_id", turn, "sealed_turn", row.Turn,
				"error", err.Error(), "detail", "the take's answer was lost, and the log holds it")
			err = nil
		}
	}
	if err == nil {
		row.TakenBy = turn
	}
	return err
}

// besideSealed starts a new box beside row, tried as often as a box is. One the log still has
// a turn that is over holding is taken from it first and given straight back. tried is false
// where the row is gone.
func (c *Coordinator) besideSealed(ctx context.Context, req LaunchRequest,
	row executorkeep.BoxArchiveRow) (took keptTake, tried bool) {

	if row.TakenBy != "" {
		switch err := c.takeSealed(ctx, &row, req.Turn.TurnID); {
		case errors.Is(err, ErrNoBoxArchive):
			return keptTake{}, false
		case err != nil:
			return c.sealedUnread(ctx, req, row.Turn, fmt.Errorf("recording that this turn takes it: %w", err)), true
		}
		c.returnSealed(ctx, req, &row, maxKeptCuts)
	}
	return keptTake{reason: executorkeep.BoxUnstartable, besideSealed: &row}, true
}

// returnSealed gives the sealed box the launch restored back, the launch over for cause
// ([Coordinator.sealedFailed]): its new box is killed, and the archive makes another.
func (o *launchOpening) returnSealed(ctx context.Context, cause error) {
	if o.sealed == nil || o.begun {
		return // BEGUN, it was released: the row names the box made of it
	}
	o.waits, _ = o.c.sealedFailed(ctx, o.req, o.sealed, o.fault, cause)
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
	// AS THE LOG HOLDS IT NOW: a return moves the count only of the row it read, and this
	// launch may have taken the box and given it back since.
	row, err := o.c.kept.archives.Read(ctx, o.req.Turn.AgentHandle, o.besideSealed.Turn)
	if err != nil {
		log.WarnContext(ctx, "sandbox_sealed_not_given_back", "turn_id", o.req.Turn.TurnID, "sealed_turn",
			o.besideSealed.Turn, "tries", maxKeptCuts-1, "error", err.Error(), "detail", "the sealed box "+
				"keeps its count, so the next launch makes a new box beside it again")
		return
	}
	o.c.returnSealed(ctx, o.req, &row, maxKeptCuts-1)
}
