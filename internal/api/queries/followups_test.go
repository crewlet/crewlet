package queries_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// stubFollowUps answers every seat's follow-ups from rows, recording the seat
// it was asked about.
type stubFollowUps struct {
	rows   []executordomain.FollowUp
	next   string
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

// FollowUpsWorkingFor answers, as the store does, every row whose carrier
// names seat, recording the seat it was asked about.
func (s *stubFollowUps) FollowUpsWorkingFor(_ context.Context, seat, _ string,
	_ statelog.Freshness) (executordomain.FollowUpsPage, error) {
	s.asked, s.handle = true, seat
	out := executordomain.FollowUpsPage{Next: s.next}
	for _, f := range s.rows {
		if w := f.WorkingFor; w != nil && w.Kind == types.WorkingForSeat && w.Seat == seat {
			out.FollowUps = append(out.FollowUps, f)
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
// words, so the seat, its lead and an admin read them all, the person one
// works for that one alone, and nobody else any. A one-shot says its instant,
// a recurrence its cron, each who scheduled it and whom that turn worked for.
// Mutation: register it for everybody, or answer a refused person every row,
// and the caller leading nobody reads bo's.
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
	got, err = askHolding(t, followUpSources(t, &stubFollowUps{rows: rows}), "ana", "seat_followups",
		map[string]any{"handle": "bo"}, slices.Clone(iam.Apps)...)
	if mine, ok := got.(queries.FollowUpsAnswer); err != nil || !ok || len(mine.FollowUps) != 1 ||
		mine.FollowUps[0].ID != once.ID.String() {
		t.Errorf("the person one follow-up works for read bo's as %+v (%v), want that one alone", got, err)
	}
	_, err = askHolding(t, followUpSources(t, &stubFollowUps{rows: rows}), "cy", "seat_followups",
		map[string]any{"handle": "bo"}, slices.Clone(iam.Apps)...)
	var refusal *queries.Refusal
	if !errors.As(err, &refusal) {
		t.Errorf("a caller leading nobody and worked for by none read bo's: %v", err)
	}
}

// THE FOLLOW-UPS SCREEN READS WHAT THE ANSWER SENDS. `contract/followups.ts`
// types a seat's follow-ups and a page of a person's own; every member it
// declares is a key some row sends (a required one on every row) and every
// key sent is declared. Fixtures cover a one-shot working for a seat within
// its grants, a recurrence in a zone that has fired and works for nobody, one
// working for a credential, a person's pages with and without one after, and a
// task out of an email that the person it works for may not read;
// the two unions are the engine's closed sets, and the scope a fire is
// recorded under the engine's.
//
// Mutation: rename a JSON key on either side, add one on one side, add a kind
// to one union alone, or respell the scope, and this names it.
func TestTheFollowUpsScreenReadsWhatTheAnswerSends(t *testing.T) {
	t.Parallel()
	at := time.Date(2031, 4, 7, 9, 0, 0, 0, time.UTC)
	rows := []executordomain.FollowUp{
		{ID: uuid.New(), Handle: "bo", Turn: uuid.NewString(), ConversationKey: "chat:room",
			Task: "Check the deploy.", At: at, Until: at, Next: at,
			WorkingFor: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ana",
				Grants: &[]iam.Grant{iam.GrantWorklet}},
			ByKind: string(iam.ActorAgent), By: "bo", ScheduledAt: at.Add(-time.Hour)},
		{ID: uuid.New(), Handle: "bo", Turn: uuid.NewString(), Task: "Read the alerts.",
			Cron: "0 9 * * *", Timezone: "Europe/Berlin", Until: at.Add(240 * time.Hour), Next: at,
			LastFire: at.Add(-24 * time.Hour), WorkingFor: &types.WorkingFor{Kind: types.WorkingForNobody,
				WordsOf: types.EmailConversation(uuid.New())},
			ByKind: string(iam.ActorAgent), By: "bo", ScheduledAt: at},
		{ID: uuid.New(), Handle: "bo", Turn: uuid.NewString(), Task: "Post the digest.", At: at,
			Until: at, Next: at, WorkingFor: &types.WorkingFor{Kind: types.WorkingForCredential,
				Login: "ci-bot", Apps: []iam.Grant{iam.GrantWorklet}},
			ByKind: string(iam.ActorAgent), By: "bo", ScheduledAt: at},
		{ID: uuid.New(), Handle: "bo", Turn: uuid.NewString(), Task: "Answer Tom.", At: at, Until: at, Next: at,
			WorkingFor: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ana"}, Emails: executorkeep.EmailWritten,
			ByKind: string(iam.ActorAgent), By: "bo", ScheduledAt: at},
	}
	got, err := askHolding(t, followUpSources(t, &stubFollowUps{rows: rows}), "pat", "seat_followups",
		map[string]any{"handle": "bo"}, iam.GrantAdmin)
	if err != nil {
		t.Fatal(err)
	}
	answer := asMap(t, got)
	got, err = askHolding(t, followUpSources(t, &stubFollowUps{rows: rows}), "ana", "seat_followups",
		map[string]any{"handle": "bo"})
	if err != nil {
		t.Fatal(err)
	}
	holdShape(t, "FollowUpsAnswer", []map[string]any{answer, asMap(t, got)}, false)
	sent := rowsOf(t, answer["followups"])
	holdShape(t, "FollowUpRow", sent, false)
	var workingFor []map[string]any
	for _, row := range sent {
		if w, ok := row["working_for"].(map[string]any); ok {
			workingFor = append(workingFor, w)
		}
	}
	holdShape(t, "FollowUpWorkingFor", workingFor, false)
	// THE ONE READ OF A PERSON'S OWN, a page with a page after it and the last.
	var pages []map[string]any
	for _, next := range []string{"bo/" + rows[0].ID.String(), ""} {
		got, err = askHolding(t, followUpSources(t, &stubFollowUps{rows: rows, next: next}), "ana",
			"followups_for_me", nil)
		if err != nil {
			t.Fatal(err)
		}
		pages = append(pages, asMap(t, got))
	}
	holdShape(t, "FollowUpsForMeAnswer", pages, false)
	for name, engine := range map[string][]string{
		"FollowUpWorkingForKind":  stringsOf(types.WorkingForKinds),
		"FollowUpScheduledByKind": stringsOf(iam.ActorKinds),
	} {
		declared, err := clientsource.Union(clientsource.Tree(t), name)
		if err != nil {
			t.Fatalf("%v — this gate cannot run without the client's declaration", err)
		}
		if want := slices.Sorted(slices.Values(engine)); !slices.Equal(slices.Sorted(slices.Values(declared)), want) {
			t.Errorf("the dashboard's %s is %v; the engine sends %v", name, declared, want)
		}
	}
	scope, err := clientsource.Scalar(clientsource.Tree(t), "FOLLOWUP_SCOPE")
	if err != nil {
		t.Fatalf("%v — this gate cannot run without the client's declaration", err)
	}
	if scope != string(types.ScheduleScopeFollowUp) {
		t.Errorf("the dashboard knows a follow-up's fire by scope %q; the engine records it under %q", scope,
			types.ScheduleScopeFollowUp)
	}
}

// A PERSON READS THE FOLLOW-UPS WORKING FOR THEM IN ONE READ, every agent
// seat's (ADR-0212): only their own seat's are asked for, whatever the call
// names, and each row names the seat whose turns it fires. An agent seat, and
// a credential bound to no seat, are refused and read nothing.
// Mutation: ask the store for a seat the call names, register it for
// everybody, or let an agent take it, and a row of somebody else's is read.
func TestAPersonReadsTheFollowUpsWorkingForThemInOneRead(t *testing.T) {
	t.Parallel()
	at := time.Date(2031, 4, 7, 9, 0, 0, 0, time.UTC)
	working := func(handle, seat string) executordomain.FollowUp {
		return executordomain.FollowUp{ID: uuid.New(), Handle: handle, Turn: uuid.NewString(),
			Task: "Check the deploy.", At: at, Until: at, Next: at,
			WorkingFor: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: seat, Grants: &[]iam.Grant{}},
			ByKind:     string(iam.ActorAgent), By: handle, ScheduledAt: at}
	}
	rows := []executordomain.FollowUp{working("bo", "ana"), working("cy", "ana"), working("bo", "cy")}

	reads := &stubFollowUps{rows: rows}
	got, err := askHolding(t, followUpSources(t, reads), "ana", "followups_for_me",
		map[string]any{"seat": "cy", "handle": "cy"})
	if err != nil || reads.handle != "ana" {
		t.Fatalf("ana's own follow-ups: %v (read %q)", err, reads.handle)
	}
	answer := got.(queries.FollowUpsForMeAnswer)
	var held []string
	for _, row := range answer.FollowUps {
		if row.WorkingFor == nil || row.WorkingFor.Seat != "ana" {
			t.Errorf("ana read %s's follow-up %s working for %+v", row.Handle, row.ID, row.WorkingFor)
		}
		held = append(held, row.Handle)
	}
	if !slices.Equal(held, []string{"bo", "cy"}) || answer.Next != "" {
		t.Errorf("ana read the follow-ups of %v (next %q); want bo's and cy's", held, answer.Next)
	}

	for name, ctx := range map[string]context.Context{
		"an agent seat": iam.WithPrincipal(t.Context(), iam.Principal{ID: uuid.New(), Login: "cy",
			Kind: iam.KindSeat, Seat: "cy", Stage: iam.StageActive}),
		"a credential bound to no seat": asGrants(t, "ci", iam.GrantAdmin),
	} {
		reads := &stubFollowUps{rows: rows}
		r := queries.NewRegistry()
		queries.Register(r, followUpSources(t, reads))
		got, err := r.Answer(ctx, "followups_for_me", nil)
		var refusal *queries.Refusal
		if !errors.As(err, &refusal) || reads.asked {
			t.Errorf("%s asked for its follow-ups: %+v, %v (the store asked: %v)", name, got, err, reads.asked)
		}
	}
}
