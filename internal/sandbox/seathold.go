package sandbox

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/queue"
)

// The seat's inbox is held while its runs hold every slot of its cap, its mail
// set aside fills what the inbox keeps, its runs cannot be read (unread.go), or an
// answer is owed: a pause hold under one reason ([SeatHold]), lifted the moment
// none holds, at the transition itself. Held, the mail waits in order at no cost, on the broker but for what
// this node had in hand ([queue.EventQueue.PauseTopic]), read by the engine's
// router of the seat without being consumed (ADR-3065); a delivery that reaches a
// held seat anyway is deferred. Below the cap a delivery waiting
// on one of the runs waits aside, readmitted as the run leaves (seatcap.go). An
// answer by turn travels on the control topic and its resume waits ([SeatFull],
// [ConversationBusy]). This node's alone; each hold names its inbox attachment
// ([queue.Attachment]). See the package doc, "The seat's inbox hold".

// SeatHold takes and lifts the hold on a seat's inbox (see the package doc,
// "The seat's inbox hold", for when). Declared here and implemented by the
// engine, which owns the inbox and the hold's name. Hold is called when a seat
// starts to need it and Release when it stops, once each, since holds are keyed
// by reason. Called with the seat's handle and implemented on its id, a pure
// function of the handle (ADR-0013). Each names the attachment the hold is for:
// Hold refuses an ended one with [queue.ErrAttachmentGone], and Release under
// one lifts nothing. Readmit hands back the inbox's mail set aside under key, but except,
// freed by turn's run leaving [Holding] ([Coordinator.readmitFreed]), turn empty
// where no run's leaving did ([Coordinator.HandBack]), and answers how many.
type SeatHold interface {
	Hold(ctx context.Context, handle string, inbox queue.Attachment) error
	Release(ctx context.Context, handle string, inbox queue.Attachment) error
	Readmit(ctx context.Context, handle, key, turn string, except ...uuid.UUID) (int, error)
}

// wantsHoldLocked reports whether a seat's inbox must be held: its runs hold
// every slot of its cap, its mail set aside fills what the inbox keeps
// ([Coordinator.HoldForAside]), its mail waits for its runs to be read
// ([Coordinator.AwaitRuns]), or the seat owes one of its runs an answer's
// resume. The caller holds c.mu.
func (c *Coordinator) wantsHoldLocked(handle string) bool {
	return c.runs[handle].holding >= c.capOf(handle) || c.asideFull[handle] ||
		c.awaitsRunsLocked(handle) || len(c.owed[handle]) > 0
}

// HoldSeat brings a seat's inbox hold into line with what the seat needs, for
// a delivery that reached a seat this node counts as held: one that raced the
// hold, or one the queue let through because the hold was refused. Asking
// again is the retry a refused hold gets, at the spacing a deferral imposes.
func (c *Coordinator) HoldSeat(ctx context.Context, handle string) {
	c.reconcileHold(ctx, handle)
}

// reconcileHold brings a seat's inbox hold into line with what it needs.
//
// ONE RECONCILER PER SEAT AT A TIME, and it loops until what it applied is
// still what is wanted. The queue call cannot be made under the lock — the
// in-memory twin's release drains the inbox synchronously into handlers that
// come straight back here — and two callers each applying their own decision
// outside it could land in either order, leaving a seat held with nothing to
// hold it for or needing a hold it does not have. So a caller that finds a
// reconcile in progress marks the seat dirty and leaves, and the one in
// progress goes round again.
func (c *Coordinator) reconcileHold(ctx context.Context, handle string) {
	// WHAT MOVES A SEAT'S HOLD moves its place in line for room too (roomline.go).
	c.kickRoomLine()
	if c.hold == nil || handle == "" {
		return
	}
	// A hold is the seat's, not the request's: one taken or lifted on a
	// context a drain is cancelling would do nothing at all.
	ctx, release := detach(ctx)
	defer release()
	for {
		c.mu.Lock()
		if c.holdBusy[handle] {
			c.holdDirty[handle] = true
			c.mu.Unlock()
			return
		}
		want := c.wantsHoldLocked(handle)
		if want == c.held[handle] {
			c.mu.Unlock()
			return
		}
		c.holdBusy[handle] = true
		gen := c.holdGen[handle]
		// THE ATTACHMENT THIS DECISION IS FOR, read with it: a release that
		// lands before the queue call ends it, and the queue then refuses
		// the hold rather than carry it onto the next attachment.
		inbox := c.inboxes[handle]
		c.mu.Unlock()

		var err error
		if want {
			err = c.hold.Hold(ctx, handle, inbox)
		} else {
			err = c.hold.Release(ctx, handle, inbox)
		}

		c.mu.Lock()
		delete(c.holdBusy, handle)
		dirty := c.holdDirty[handle]
		delete(c.holdDirty, handle)
		// A SEAT FORGOTTEN WHILE THE CALL WAS OUT ([Coordinator.forgetHold])
		// was detached under it, so what the call did describes an
		// attachment that is gone: nothing is recorded, and the loop
		// decides again from "not held".
		forgotten := c.holdGen[handle] != gen
		dirty = dirty || forgotten
		if err == nil && !forgotten {
			if want {
				c.held[handle] = true
			} else {
				delete(c.held, handle)
			}
		}
		c.mu.Unlock()
		if errors.Is(err, queue.ErrAttachmentGone) {
			// THE ATTACHMENT HAS ENDED: the seat's release detached it, or
			// this node holds no attachment of the seat yet. Nothing is
			// held, and nothing needs to be: the detach dropped every hold,
			// and the seat's next recovery takes the hold its own attachment
			// needs. Decided again if the seat was forgotten meanwhile.
			log.DebugContext(ctx, "sandbox_seat_hold_attachment_ended", "agent", handle,
				"attachment", uint64(inbox))
			if !dirty {
				return
			}
			continue
		}
		if err != nil {
			// Logged and left: a hold that could not be taken lets the
			// seat's mail reach the screening, which defers it and asks
			// for the hold again (see [Coordinator.HoldSeat]); one that
			// could not be lifted is lifted by the seat's next detach,
			// which releases every hold its inbox carries. Retrying a
			// queue call that just refused, from a loop that may be
			// holding a delivery, is worse than either.
			log.WarnContext(ctx, "sandbox_seat_hold_failed", "agent", handle,
				"hold", want, "error", err.Error())
			if !dirty {
				return
			}
		}
	}
}

// forgetHold drops what this node believes about a seat's hold, and the
// attachment it was taken for, for a seat it has released: the release
// DETACHED the inbox, and a detach drops every hold the attachment carried, so
// there is nothing to lift.
//
// A GENERATION, because a reconcile may be out at the queue as this runs: left
// to finish, it would record a hold on an attachment that no longer exists,
// and a seat re-acquired here would then be believed held and never be. What
// that reconcile asked of the queue was for the ended attachment, so the queue
// refused it and it gates nothing.
func (c *Coordinator) forgetHold(handle string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.held, handle)
	delete(c.inboxes, handle)
	c.holdGen[handle]++
}

// attachInbox records the attachment of a seat's inbox this node is taking the
// seat under, which every hold of it is taken for from here
// ([Coordinator.RecoverSeat]).
func (c *Coordinator) attachInbox(handle string, inbox queue.Attachment) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.inboxes[handle] = inbox
}
