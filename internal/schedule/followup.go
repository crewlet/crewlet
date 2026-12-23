package schedule

import (
	"context"
	"fmt"
	"slices"
	"strings"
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
// THE RECORD, NOT THE CLAIM, ends a fire, and only once its publish is
// confirmed: a claim is remembered for the ledger's retention, and one held
// with no fire recorded is sent again. Every send of one fire carries one
// event id ([FollowUpEventID]), so the completion ledger runs its turn once.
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

// followUpFireSpace is the namespace a follow-up fire's event id is derived
// in ([FollowUpEventID]).
var followUpFireSpace = uuid.MustParse("6f1c2b0e-8a4d-5e7f-9b3c-2d1e0f4a5b6c")

// FollowUpEventID is the event id every send of the fire under key carries:
// derived from the key, so a fire sent again (a publish that failed, a node
// lost between its claim and its publish, two duties) is one unit of work to
// the completion ledger, which runs its turn once (ADR-0212). A mailbox
// collapses no repeated id, so the ledger is the guard, not the broker.
func FollowUpEventID(key FireKey) uuid.UUID {
	return uuid.NewSHA1(followUpFireSpace, []byte(strings.Join([]string{string(key.Scope), key.ScopeID,
		key.ScheduleName, key.FireLabel, key.TargetHandle}, "\x00")))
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
		eventID:      FollowUpEventID(key),
		partition:    notify.FollowUpPartition(id),
		conversation: notify.FollowUpConversation(f.Handle, id, f.ConversationKey),
		task: types.TaskAssigned{
			ScopeType: types.ScheduleScopeFollowUp, ScopeID: id,
			TimeoutSeconds: int(org.DefaultScheduleTimeout / time.Second),
			FollowUp: &types.FollowUpFire{ID: id, Seat: f.Handle, Turn: f.Turn, SetAt: f.ScheduledAt,
				Task: f.Task, Cron: f.Cron, WorkingFor: f.WorkingFor, WorkItem: f.WorkItem},
		}}
}

// fireFollowUps fires every follow-up due by at, reading every page, and returns
// how many were published. One whose fire cannot be sent yet (a mailbox not
// confirmed, a claim or a publish unanswered) stays due for the next tick.
//
// WITHIN A BUDGET OF THEIR OWN, so no schedule's fire takes it, and those of a
// seat that had to wait last, as its schedules' fires are ([Scheduler.order]).
func (s *Scheduler) fireFollowUps(ctx context.Context, company *org.Organization, at time.Time) int {
	if s.followUps == nil {
		return 0
	}
	asking, cancel := context.WithTimeout(ctx, claimBudget)
	defer cancel()
	fired := 0
	send := func(f executordomain.FollowUp) {
		if s.note(f.Handle, at, s.fireFollowUp(asking, company, f, at)) == fireSent {
			fired++
		}
	}
	var last []executordomain.FollowUp
	var after executordomain.FollowUpCursor
	for asking.Err() == nil {
		page, err := s.followUps.DueFollowUps(ctx, at, after)
		if err != nil {
			log.ErrorContext(ctx, "followup_due_read_failed", "error", err,
				"detail", "the due follow-ups could not be read; the next tick reads them again")
			break
		}
		if len(page) == 0 {
			break
		}
		for _, f := range page {
			if _, waited := s.behind[f.Handle]; waited {
				last = append(last, f)
			} else if asking.Err() == nil {
				send(f)
			}
		}
		after = page[len(page)-1].Cursor()
	}
	slices.SortStableFunc(last, func(a, b executordomain.FollowUp) int { return s.order(a.Handle, b.Handle) })
	for _, f := range last {
		if asking.Err() == nil {
			send(f)
		}
	}
	return fired
}

// fireFollowUp sends one due follow-up through the tick's own checks and
// dispatch, and records the fire only once a publish of it is confirmed: a
// one-shot is a promise its seat made, so a fire not sent stays due. A paused
// seat or a held company spends no claim and leaves it due, read again each
// tick; a recurrence then fires its latest tick once ([followUpFire]). A
// claim already held with no fire recorded (a publish that failed, a node lost
// between its claim and its publish, a peer's duty mid-send) is sent again
// under the same event id ([FollowUpEventID]).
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
	// A FOLLOW-UP ALWAYS NAMES WHOM IT WORKS FOR, and a seat's grants: one
	// that does not is never sent, and stays for a person to cancel.
	if w := f.WorkingFor; w == nil || w.Kind == types.WorkingForSeat && w.Grants == nil {
		log.ErrorContext(ctx, "followup_carrier_missing", "handle", f.Handle, "followup", f.ID.String(),
			"detail", "the follow-up does not say whom it works for, so it is not sent")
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
	if companyHeld(ctx, s.held, name, f.Handle) || s.pausedSeat(ctx, agentID, f.Handle, name) {
		log.DebugContext(ctx, "followup_waits", "handle", f.Handle, "followup", f.ID.String(),
			"fire_label", label, "detail", "the seat is paused or the company held; it stays due")
		return fireNotSent
	}
	// THE MAILBOX BEFORE THE CLAIM: see [Options.Mailboxes]. The row stays
	// due, so the next tick tries it again with no window to hold open.
	if s.confirmMailbox(ctx, agentID, f.Handle) != nil {
		return fireWaits
	}
	d := s.dispatcher()
	wake := followUpDispatch(f, seat, agentID, key, fire)
	wake.trace = d.trace(ctx)
	sent := d.dispatch(ctx, wake)
	if sent.status == dispatchHeld {
		sent = d.send(ctx, wake)
	}
	if sent.status != dispatchSent {
		return fireWaits
	}
	s.recordFollowUpFired(ctx, f, fire, label)
	return fireSent
}

// recordFollowUpFired records f's fire; a failure leaves the row due, and the
// next tick finds the claim held and sends it again under its event id, which
// the completion ledger runs once.
func (s *Scheduler) recordFollowUpFired(ctx context.Context, f executordomain.FollowUp, fire time.Time,
	label string) {
	if err := s.followUps.FollowUpFired(ctx, f, fire, label); err != nil {
		log.ErrorContext(ctx, "followup_fire_record_failed", "handle", f.Handle, "followup", f.ID.String(),
			"fire_label", label, "error", err,
			"detail", "the next tick sends the fire again under its event id and records it then")
	}
}
