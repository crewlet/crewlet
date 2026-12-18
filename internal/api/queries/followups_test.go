package queries_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// stubFollowUps answers every seat's follow-ups from rows, recording the seat
// it was asked about.
type stubFollowUps struct {
	rows   []executordomain.FollowUp
	asked  bool
	handle string
}

func (s *stubFollowUps) FollowUps(_ context.Context, handle string,
	_ statelog.Freshness) ([]executordomain.FollowUp, error) {
	s.asked, s.handle = true, handle
	var out []executordomain.FollowUp
	for _, f := range s.rows {
		if f.Handle == handle {
			out = append(out, f)
		}
	}
	return out, nil
}

// followUpSources answers seat_followups over trailCompany's seats.
func followUpSources(t *testing.T, reads *stubFollowUps) queries.Sources {
	t.Helper()
	cfg, err := config.ParseCompany([]byte(trailCompany))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return queries.Sources{FleetTime: fleettime.New(nil, nil), Company: companySource(t, cfg), Chart: flatChart{},
		FollowUps: reads}
}

// A SEAT'S FOLLOW-UPS ARE ITS TRAIL (ADR-0212): each task is its model's
// words, so the seat, its lead and an admin read them and nobody else, and a
// refused caller's ask never reaches the reader. A one-shot says its instant,
// a recurrence its cron, each who scheduled it and whom that turn worked for.
// Mutation: register it for everybody, and the caller leading nobody reads
// bo's.
func TestASeatsFollowUpsAreItsTrail(t *testing.T) {
	t.Parallel()
	at := time.Date(2031, 4, 7, 9, 0, 0, 0, time.UTC)
	once := executordomain.FollowUp{ID: uuid.New(), Handle: "bo", Turn: uuid.NewString(),
		ConversationKey: "chat:room", Task: "Check the deploy.", At: at, Until: at, Next: at,
		WorkingFor: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ana"},
		ByKind:     string(iam.ActorAgent), By: "bo", ScheduledAt: at.Add(-time.Hour)}
	daily := executordomain.FollowUp{ID: uuid.New(), Handle: "bo", Turn: uuid.NewString(),
		Task: "Read the alerts.", Cron: "0 9 * * *", Until: at.Add(240 * time.Hour), Next: at,
		LastFire: at.Add(-24 * time.Hour), WorkingFor: &types.WorkingFor{Kind: types.WorkingForNobody},
		ByKind: string(iam.ActorAgent), By: "bo"}
	rows := []executordomain.FollowUp{once, daily}

	admin := &stubFollowUps{rows: rows}
	got, err := askHolding(t, followUpSources(t, admin), "pat", "seat_followups",
		map[string]any{"handle": "bo"}, iam.GrantAdmin)
	if err != nil || admin.handle != "bo" {
		t.Fatalf("an admin reading bo's: %v (read %q)", err, admin.handle)
	}
	answer := got.(queries.FollowUpsAnswer)
	if len(answer.FollowUps) != 2 {
		t.Fatalf("bo's follow-ups read %+v", answer)
	}
	first, second := answer.FollowUps[0], answer.FollowUps[1]
	if first.At == nil || !first.At.Equal(at) || first.LastFire != nil || first.WorkingFor == nil ||
		first.WorkingFor.Seat != "ana" || first.ScheduledBy != "bo" || first.Task != once.Task {
		t.Errorf("the one-shot reads %+v", first)
	}
	if second.At != nil || second.Cron != daily.Cron || second.LastFire == nil || second.WorkingFor == nil ||
		second.WorkingFor.Kind != types.WorkingForNobody {
		t.Errorf("the recurrence reads %+v", second)
	}

	own := &stubFollowUps{rows: rows}
	if _, err := askHolding(t, followUpSources(t, own), "bo", "seat_followups", nil); err != nil ||
		own.handle != "bo" {
		t.Errorf("the seat's own: %v (read %q)", err, own.handle)
	}
	refused := &stubFollowUps{rows: rows}
	_, err = askHolding(t, followUpSources(t, refused), "ana", "seat_followups",
		map[string]any{"handle": "bo"}, slices.Clone(iam.Apps)...)
	var refusal *queries.Refusal
	if !errors.As(err, &refusal) || refused.asked {
		t.Errorf("a caller leading nobody read bo's: %v (asked %v)", err, refused.asked)
	}
}
