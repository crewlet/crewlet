package queries

import (
	"context"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// FollowUps is the seats' follow-ups as this surface reads them, through the
// estate router so every node answers (estate.ExecutorReads): a seat's
// pending ones, at most executordomain.MaxPendingFollowUps (ADR-0212).
type FollowUps interface {
	FollowUps(ctx context.Context, handle string, fresh statelog.Freshness) ([]executordomain.FollowUp, error)
}

// FollowUpRow is one pending follow-up as a person reads it: what the seat
// asked of itself, when it fires, from which turn and whom that turn worked
// for.
type FollowUpRow struct {
	ID              string `json:"id"`
	Turn            string `json:"turn_id"`
	ConversationKey string `json:"conversation_key"`
	// Task is the seat's model's words, redacted where they were recorded.
	Task string `json:"task" untrusted:"fence"`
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
}

// seatFollowUps answers a seat's pending follow-ups: its trail, as its
// sessions are, since each task is its model's words ([Sources.trailSeat]).
// An absent handle is the caller's own seat.
func (s Sources) seatFollowUps(ctx context.Context, p Params) (any, error) {
	seat, err := s.trailSeat(ctx, strings.TrimSpace(p.String("handle")))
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
	rows := make([]FollowUpRow, 0, len(pending))
	for _, f := range pending {
		rows = append(rows, followUpRowOf(f))
	}
	return FollowUpsAnswer{Handle: seat.Handle, FollowUps: rows}, nil
}

// followUpRowOf is f as this surface shows it.
func followUpRowOf(f executordomain.FollowUp) FollowUpRow {
	row := FollowUpRow{ID: f.ID.String(), Turn: f.Turn, ConversationKey: f.ConversationKey, Task: f.Task,
		Cron: f.Cron, Timezone: f.Timezone, Until: f.Until, NextFire: f.Next, WorkingFor: f.WorkingFor,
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
