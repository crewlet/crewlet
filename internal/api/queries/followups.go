package queries

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// FollowUps is the seats' follow-ups as this surface reads them, through the
// estate router so every node answers (estate.ExecutorReads): a seat's
// pending ones, at most executordomain.MaxPendingFollowUps (ADR-0212).
type FollowUps interface {
	FollowUps(ctx context.Context, handle string, fresh statelog.Freshness) ([]executordomain.FollowUp, error)
	FollowUpsWorkingFor(ctx context.Context, seat, cursor string,
		fresh statelog.Freshness) (executordomain.FollowUpsPage, error)
}

// FollowUpRow is one pending follow-up as a person reads it: what the seat
// asked of itself, when it fires, from which turn and whom that turn worked
// for.
type FollowUpRow struct {
	// Handle is the agent seat that scheduled it and whose turns it fires.
	Handle          string `json:"handle"`
	ID              string `json:"id"`
	Turn            string `json:"turn_id"`
	ConversationKey string `json:"conversation_key"`
	// Task is the seat's model's words, redacted where they were recorded, and
	// empty where they can repeat emails its reader may not read ([emailWords]).
	Task string `json:"task" untrusted:"fence"`
	// Emails is what the turn that scheduled it held of its agent's emails.
	Emails executorkeep.EmailHeld `json:"emails,omitempty"`
	// At is a one-shot's instant, null for a recurrence, which fires on Cron
	// in Timezone ("" is UTC) until Until.
	At       *time.Time `json:"at"`
	Cron     string     `json:"cron,omitempty"`
	Timezone string     `json:"timezone,omitempty"`
	Until    time.Time  `json:"until"`
	// NextFire is when it fires next, LastFire its last fire, null before
	// its first.
	NextFire time.Time  `json:"next_fire"`
	LastFire *time.Time `json:"last_fire"`
	// WorkingFor is whom the scheduling turn worked for, kind `nobody` where it
	// worked for nobody but the seat: a follow-up always names whom it works
	// for.
	WorkingFor *types.WorkingFor `json:"working_for"`
	// ScheduledBy is who scheduled it, the seat itself, and ScheduledAt when.
	ScheduledBy     string    `json:"scheduled_by" untrusted:"name"`
	ScheduledByKind string    `json:"scheduled_by_kind"`
	ScheduledAt     time.Time `json:"scheduled_at"`
}

// FollowUpsAnswer is a seat's pending follow-ups, by id, and where they were
// read.
type FollowUpsAnswer struct {
	Handle    string        `json:"handle"`
	FollowUps []FollowUpRow `json:"followups"`
	// EmailsWithheld says why a task is missing, absent where none is.
	EmailsWithheld string `json:"emails_withheld,omitempty"`
}

// FollowUpsForMeAnswer is one page of the follow-ups working for the caller,
// every agent seat's, by seat then id, and the cursor of the page after it,
// absent on the last.
type FollowUpsForMeAnswer struct {
	FollowUps []FollowUpRow `json:"followups"`
	Next      string        `json:"next_cursor,omitempty"`
	// EmailsWithheld says why a task is missing, absent where none is.
	EmailsWithheld string `json:"emails_withheld,omitempty"`
}

// followUpsForMe answers the pending follow-ups of every agent seat that work
// for the caller's own seat (ADR-0212): one read across the seats, so a
// person's view never asks each seat in turn, and never a follow-up working for
// anybody else. A person's alone ([authz.ActionFollowUpsForMe]).
func (s Sources) followUpsForMe(ctx context.Context, p Params) (any, error) {
	principal, err := caller(ctx, "follow-ups")
	if err != nil {
		return nil, err
	}
	if err = s.mayRead(ctx, principal, authz.ActionFollowUpsForMe, principal.Seat); err != nil {
		return nil, err
	}
	fresh, err := Freshness(p)
	if err != nil {
		return nil, err
	}
	page, err := s.FollowUps.FollowUpsWorkingFor(ctx, principal.Seat, strings.TrimSpace(p.String("cursor")), fresh)
	if err != nil {
		return nil, executorRefusal(err)
	}
	words := s.emailWords()
	return FollowUpsForMeAnswer{FollowUps: words.followUps(ctx, page.FollowUps), Next: page.Next,
		EmailsWithheld: words.note()}, nil
}

// seatFollowUps answers a seat's pending follow-ups: its trail, as its
// sessions are, since each task is its model's words ([Sources.trailSeat]),
// or to a person refused it, those that work for them
// ([Sources.followUpsFor]). An absent handle is the caller's own seat.
func (s Sources) seatFollowUps(ctx context.Context, p Params) (any, error) {
	asked := strings.TrimSpace(p.String("handle"))
	seat, err := s.trailSeat(ctx, asked)
	if refusal := (*Refusal)(nil); errors.As(err, &refusal) {
		return s.followUpsFor(ctx, asked, p, refusal)
	}
	if err != nil {
		return nil, err
	}
	fresh, err := Freshness(p)
	if err != nil {
		return nil, err
	}
	pending, err := s.FollowUps.FollowUps(ctx, seat.Handle, fresh)
	if err != nil {
		return nil, executorRefusal(err)
	}
	words := s.emailWords()
	rows := words.followUps(ctx, pending)
	return FollowUpsAnswer{Handle: seat.Handle, FollowUps: rows, EmailsWithheld: words.note()}, nil
}

// followUpsFor is the pending follow-ups of the agent seat asked that work
// for a person the trail refused (ADR-0212): each decided by the trail's verb
// on the seat, naming the seat requester it works for ([authz.Object.Named]).
// Where none admits them, the refusal itself, so a refused reader learns
// nothing they could not ask.
func (s Sources) followUpsFor(ctx context.Context, asked string, p Params, refused *Refusal) (any,
	error) {

	principal, err := caller(ctx, "follow-ups")
	if err != nil {
		return nil, err
	}
	seat, ok := agentSeat(s.organization(), strings.TrimPrefix(asked, "@"))
	if principal.Kind != iam.KindPerson || principal.Seat == "" || !ok {
		return nil, refused
	}
	fresh, err := Freshness(p)
	if err != nil {
		return nil, err
	}
	pending, err := s.FollowUps.FollowUps(ctx, seat.Handle, fresh)
	if err != nil {
		return nil, executorRefusal(err)
	}
	var theirs []executordomain.FollowUp
	for _, f := range pending {
		w := f.WorkingFor
		if w == nil || w.Kind != types.WorkingForSeat {
			continue
		}
		d := authz.Decide(ctx, principal, authz.ActionSeatTrailRead, authz.Object{Kind: authz.KindPerson,
			ID: seat.Handle, Owner: seat.Handle, Named: []string{w.Seat}}, s.Chart, s.FleetTime)
		if d.Allowed {
			theirs = append(theirs, f)
		}
	}
	if len(theirs) == 0 {
		return nil, refused
	}
	words := s.emailWords()
	rows := words.followUps(ctx, theirs)
	return FollowUpsAnswer{Handle: seat.Handle, FollowUps: rows, EmailsWithheld: words.note()}, nil
}

// followUps is a list of follow-ups as its reader is shown it.
func (w *emailWords) followUps(ctx context.Context, all []executordomain.FollowUp) []FollowUpRow {
	rows := make([]FollowUpRow, 0, len(all))
	for _, f := range all {
		row := followUpRowOf(f)
		if !w.shown(ctx, f.Handle, f.Emails) {
			row.Task = ""
		}
		rows = append(rows, row)
	}
	return rows
}

// followUpRowOf is f as this surface shows it.
func followUpRowOf(f executordomain.FollowUp) FollowUpRow {
	row := FollowUpRow{Handle: f.Handle, ID: f.ID.String(), Turn: f.Turn, ConversationKey: f.ConversationKey,
		Task: f.Task, Emails: f.Emails, Cron: f.Cron, Timezone: f.Timezone, Until: f.Until, NextFire: f.Next, WorkingFor: f.WorkingFor,
		ScheduledBy: f.By, ScheduledByKind: f.ByKind, ScheduledAt: f.ScheduledAt}
	if !f.Recurring() {
		at := f.At
		row.At = &at
	}
	if !f.LastFire.IsZero() {
		last := f.LastFire
		row.LastFire = &last
	}
	return row
}
