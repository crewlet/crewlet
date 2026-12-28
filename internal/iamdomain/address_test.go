package iamdomain_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHO HAS AN ADDRESS IS PROVED, whoever it is: the row of whoever holds it, with how they
// stand now, nobody for one that nobody has, and no answer from rows that are behind the log,
// where they may have been suspended since.
//
// Mutation: prove only the absence, and an email is worked for somebody who was suspended.
func TestWhoHasAnAddressIsProved(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	reader := rig.reader(t)
	sarah := uuid.Must(uuid.NewV7()).String()
	if err := rig.enrol(iamdomain.Creation{
		PersonID: sarah, Kind: iam.KindPerson, Stage: iam.StageActive, Name: "Sarah Chen",
		Email: "sarah.chen@example.com", Login: "sarah.chen", Seat: rig.vacantSeat("sarah-chen"),
		LinkExpiresAt: firstLinkDeadline, OpID: "enrol-person", Reason: "the joiner",
	}); err != nil {
		t.Fatalf("enrol a person: %v", err)
	}
	rig.drain()
	at := func(address string) (iamdomain.PersonRow, error) {
		t.Helper()
		end, err := rig.end(t.Context())
		if err != nil {
			t.Fatalf("read the log's end: %v", err)
		}
		return reader.PersonAtAddress(t.Context(), blindOf(t, address), end)
	}
	got, err := at("sarah.chen@example.com")
	if err != nil || got.ID != sarah || got.Stage != iam.StageActive || got.Seat != "sarah-chen" || len(got.EmailSealed) == 0 {
		t.Errorf("her address leads to %+v (%v), want her row", got, err)
	}
	if got, err = at("somebody.else@example.com"); err != nil || got.ID != "" {
		t.Errorf("an address that nobody has leads to %+v (%v), want nobody", got, err)
	}
	if err := rig.draining(func() error {
		_, err := rig.writer.SetStage(t.Context(), sarah, iam.StageSuspended, operationKey(), "left")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rig.drain()
	if got, err = at("sarah.chen@example.com"); err != nil || got.ID != sarah || got.Stage != iam.StageSuspended {
		t.Errorf("once she is suspended her address leads to %+v (%v), want her as suspended", got, err)
	}
	end, err := rig.behind(t.Context())
	if err != nil {
		t.Fatalf("read the log's end: %v", err)
	}
	if got, err = reader.PersonAtAddress(t.Context(), "", 0); err == nil {
		t.Errorf("no address at all leads to %+v, want a refusal: whoever has none is kept under an empty one", got)
	}
	for _, address := range []string{"sarah.chen@example.com", "somebody.else@example.com"} {
		got, err := reader.PersonAtAddress(t.Context(), blindOf(t, address), end)
		if !errors.Is(err, statelog.ErrUnavailable) || !errors.Is(err, iamdomain.ErrNotCurrent) || got.ID != "" {
			t.Errorf("rows behind the log answered %+v (%v) for %s, want that they can't say", got, err, address)
		}
	}
}
