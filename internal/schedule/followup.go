package schedule

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/cron"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
)

// FollowUps is the seats' follow-ups as the tick fires them (ADR-0212): the
// due ones, a page at a time, and the durable record of one fire, which moves
// its follow-up past that fire on every node. The engine's reads them off the
// executor log.
//
// THE RECORD, NOT THE CLAIM, is what stops a re-fire: a claim is remembered
// for the ledger's retention, and a follow-up a fortnight overdue would fire
// again past it. The claim is what keeps two duties from both sending one
// fire before either record lands.
type FollowUps interface {
	DueFollowUps(ctx context.Context, at time.Time,
		after executordomain.FollowUpCursor) ([]executordomain.FollowUp, error)
	FollowUpFired(ctx context.Context, f executordomain.FollowUp, fire time.Time, label string) error
}

// FollowUpLabel is a follow-up's fire's label: the local minute of a
// recurrence's tick ([FireLabel]), and [executordomain.FollowUpOnceLabel] for
// a one-shot, which fires once whenever it fires.
func FollowUpLabel(f executordomain.FollowUp, fire time.Time, loc *time.Location) string {
	if !f.Recurring() {
		return executordomain.FollowUpOnceLabel
	}
	return FireLabel(fire, loc)
}

// followUpFire is the fire of f a tick at at sends: a one-shot's instant, or
// a recurrence's LATEST tick by then (by its until at most), so a seat back
// from a week down gets one fire, not seven. The row is due, so its next fire
// is at or before at, and the latest tick at or after it.
func followUpFire(f executordomain.FollowUp, at time.Time) (time.Time, *time.Location, error) {
	if !f.Recurring() {
		return f.Next, time.UTC, nil
	}
	loc, err := executordomain.FollowUpZone(f.Timezone)
	if err != nil {
		return time.Time{}, nil, err
	}
	expr, err := cron.Parse(f.Cron)
	if err != nil {
		return time.Time{}, nil, err
	}
	by := at
	if f.Until.Before(at) {
		by = f.Until
	}
	latest, ok := expr.Prev(by, loc)
	if !ok || latest.Before(f.Next) {
		return f.Next, loc, nil
	}
	return latest, loc, nil
}

// followUpKey is a follow-up's fire under label: the follow-up's id is its
// scope's id and its name, and its seat the one runner.
func followUpKey(f executordomain.FollowUp, label string) FireKey {
	id := f.ID.String()
	return FireKey{FireMinute: FireMinute{Scope: types.ScheduleScopeFollowUp, ScopeID: id, ScheduleName: id,
		FireLabel: label}, TargetHandle: f.Handle}
}

// followUpDispatch is f's fire under key to its seat, standing for at: the
// follow-up's own partition, the conversation its scheduling turn was on
// (notify.FollowUpConversation), and its task as the seat's own words beside
// whom that turn worked for. A schedule's wall-clock cap bounds it
// (org.DefaultScheduleTimeout), as it is the floor between its fires.
func followUpDispatch(f executordomain.FollowUp, seat *org.Role, agentID uuid.UUID, key FireKey,
	at time.Time) dispatch {
	id := f.ID.String()
	return dispatch{key: key, scopeName: f.Handle, seat: seat, agentID: agentID, at: at, outcome: OutcomeFired,
		partition:    notify.FollowUpPartition(id),
		conversation: notify.FollowUpConversation(f.Handle, id, f.ConversationKey),
		task: types.TaskAssigned{
			ScopeType: types.ScheduleScopeFollowUp, ScopeID: id,
			TimeoutSeconds: int(org.DefaultScheduleTimeout / time.Second),
			FollowUp: &types.FollowUpFire{ID: id, Seat: f.Handle, Turn: f.Turn, SetAt: f.ScheduledAt,
				Task: f.Task, Cron: f.Cron, WorkingFor: f.WorkingFor},
		}}
}

// fireFollowUps fires every follow-up due by at, reading every page: a page
// whose fires cannot be sent yet (a mailbox not confirmed, a claim unknown)
// stays due for the next tick and never hides the rest. Returns how many were
// published.
func (s *Scheduler) fireFollowUps(ctx context.Context, company *org.Organization, at time.Time) int {
	if s.followUps == nil {
		return 0
	}
	fired := 0
	var after executordomain.FollowUpCursor
	for {
		page, err := s.followUps.DueFollowUps(ctx, at, after)
		if err != nil {
			log.ErrorContext(ctx, "followup_due_read_failed", "error", err,
				"detail", "the due follow-ups could not be read; the next tick reads them again")
			return fired
		}
		if len(page) == 0 {
			return fired
		}
		for _, f := range page {
			if s.fireFollowUp(ctx, company, f, at) == fireSent {
				fired++
			}
		}
		after = page[len(page)-1].Cursor()
	}
}

// fireFollowUp sends one due follow-up through the tick's own checks and
// dispatch, and records the fire wherever its claim is spent: sent, held by a
// peer's duty, skipped held or paused, or a publish that failed after its
// claim. A fire neither claimed nor recorded stays due for the next tick.
func (s *Scheduler) fireFollowUp(ctx context.Context, company *org.Organization, f executordomain.FollowUp,
	at time.Time) fireOutcome {
	fire, loc, err := followUpFire(f, at)
	if err != nil {
		// The writer refused a cron or zone that does not parse, so this is
		// a build that reads them otherwise: left due, and said.
		log.ErrorContext(ctx, "followup_parse_failed", "handle", f.Handle, "followup", f.ID.String(),
			"cron", f.Cron, "timezone", f.Timezone, "error", err)
		return fireNotSent
	}
	// FROM THE ORG, as a schedule's runner: a follow-up of a seat this chart
	// does not hold is not claimed, and goes with the seat's retirement.
	seat := company.AgentSeatByHandle(f.Handle)
	if seat == nil {
		log.WarnContext(ctx, "followup_seat_not_found", "handle", f.Handle, "followup", f.ID.String())
		return fireNotSent
	}
	agentID, ok := company.AgentIDFor(seat)
	if !ok {
		log.WarnContext(ctx, "followup_seat_not_found", "handle", f.Handle, "followup", f.ID.String(),
			"reason", "the seat has no derivable agent id")
		return fireNotSent
	}
	label := FollowUpLabel(f, fire, loc)
	key := followUpKey(f, label)
	name := fmt.Sprintf("followup %s", f.ID)
	if companyHeld(ctx, s.held, name, f.Handle) {
		s.recordSkipped(ctx, key, fire, OutcomeSkippedHeld, "followup_skipped_held",
			"whatever runs this company holds it, so the fire was recorded and not sent")
		s.recordFollowUpFired(ctx, f, fire, label)
		return fireNotSent
	}
	if s.pausedSeat(ctx, agentID, f.Handle, name) {
		s.recordSkipped(ctx, key, fire, OutcomeSkippedPaused, "followup_skipped_paused",
			"a person has this seat paused, so the fire was recorded and not sent")
		s.recordFollowUpFired(ctx, f, fire, label)
		return fireNotSent
	}
	// THE MAILBOX BEFORE THE CLAIM: see [Options.Mailboxes]. The row stays
	// due, so the next tick tries it again with no window to hold open.
	if s.mailboxes != nil {
		if mailErr := s.mailboxes.ConfirmMailbox(ctx, agentID); mailErr != nil {
			log.WarnContext(ctx, "followup_fire_deferred", "handle", f.Handle, "followup", f.ID.String(),
				"fire_label", label, "error", mailErr)
			return fireDeferred
		}
	}
	status := s.dispatcher().dispatch(ctx, followUpDispatch(f, seat, agentID, key, fire)).status
	if status == dispatchClaimUnknown {
		return fireNotSent
	}
	s.recordFollowUpFired(ctx, f, fire, label)
	if status == dispatchSent {
		return fireSent
	}
	return fireNotSent
}

// recordFollowUpFired records f's fire; a failure leaves the row due, and the
// next tick finds the claim held and records it then.
func (s *Scheduler) recordFollowUpFired(ctx context.Context, f executordomain.FollowUp, fire time.Time,
	label string) {
	if err := s.followUps.FollowUpFired(ctx, f, fire, label); err != nil {
		log.ErrorContext(ctx, "followup_fire_record_failed", "handle", f.Handle, "followup", f.ID.String(),
			"fire_label", label, "error", err,
			"detail", "the next tick finds the fire claimed and records it again")
	}
}
