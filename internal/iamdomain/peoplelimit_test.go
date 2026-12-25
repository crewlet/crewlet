package iamdomain_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// limitedWriter is the node's writer held to a people limit of limit.
func limitedWriter(t *testing.T, rig *writeRig, limit int) *iamdomain.Writer {
	t.Helper()
	deps := rig.nodeDeps
	deps.PeopleLimit = func(context.Context) (int, bool, error) { return limit, true, nil }
	w, err := iamdomain.NewWriter(deps)
	if err != nil {
		t.Fatalf("build the limited writer: %v", err)
	}
	return w
}

// A PEOPLE LIMIT COUNTS PERSONS AND OPEN INVITATIONS TOGETHER: with one person
// and one open invitation against a limit of two, neither a create nor an
// invitation lands, a retry of the landed invitation is still answered, and
// redeeming the open invitation adds nobody it did not already count.
//
// Mutation: count persons alone, and the create past the invitation lands.
func TestAPeopleLimitHoldsInvitationsAndCreates(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	w := limitedWriter(t, rig, 2)
	expires := brokerAt.Add(168 * time.Hour)
	create := func(name, email, login, seat string) error {
		return rig.draining(func() error {
			_, err := w.Create(t.Context(), iamdomain.Creation{
				PersonID: uuid.Must(uuid.NewV7()).String(), Kind: iam.KindPerson,
				Stage: iam.StageActive, Name: name, Email: email, Login: login, Seat: seat,
				LinkExpiresAt: fleettime.StoredDeadline(expires), OpID: operationKey(), Reason: "a hire",
			})
			return err
		})
	}
	if err := create("Priya Shah", "priya@example.com", "priya.shah", rig.vacantSeat("priya")); err != nil {
		t.Fatalf("the first person was refused under a limit of two: %v", err)
	}
	rig.drain()
	invite := iamdomain.InviteMint{Email: "omar@example.com", Grants: []iam.Grant{iam.GrantWorklet},
		Seat: rig.vacantSeat("omar"), ExpiresAt: fleettime.StoredDeadline(expires), OpID: operationKey(), Reason: "a hire"}
	var issued iamdomain.InviteIssued
	if err := rig.draining(func() error {
		var err error
		issued, err = w.Invite(t.Context(), invite)
		return err
	}); err != nil {
		t.Fatalf("an invitation within the limit was refused: %v", err)
	}
	rig.drain()

	if err := create("Lena Park", "lena@example.com", "lena.park", rig.vacantSeat("lena")); !errors.Is(err, iamdomain.ErrPeopleLimit) {
		t.Fatalf("a create past a person and an open invitation answered %v, want ErrPeopleLimit", err)
	}
	past := iamdomain.InviteMint{Email: "kai@example.com", Grants: []iam.Grant{iam.GrantWorklet},
		Seat: rig.vacantSeat("kai"), ExpiresAt: fleettime.StoredDeadline(expires), OpID: operationKey(), Reason: "a hire"}
	if err := rig.draining(func() error {
		_, err := w.Invite(t.Context(), past)
		return err
	}); !errors.Is(err, iamdomain.ErrPeopleLimit) {
		t.Fatalf("an invitation past the limit answered %v, want ErrPeopleLimit", err)
	}
	if err := rig.draining(func() error {
		_, err := w.Invite(t.Context(), invite)
		return err
	}); err != nil {
		t.Fatalf("a retry of the landed invitation was refused: %v", err)
	}
	rig.drain()

	person := uuid.Must(uuid.NewV7()).String()
	if err := rig.draining(func() error {
		_, err := w.Redeem(t.Context(), iamdomain.Redemption{
			PersonID: person, Stage: iam.StageActive, Name: "Omar Haddad",
			Email: "omar@example.com", Login: "omar.haddad", Password: aPassword(person),
			Grants: []iam.Grant{iam.GrantWorklet}, Seat: invite.Seat,
			Invitation: issued.ID, InvitationSecret: issued.Secret,
			OpID: "op-redeem-" + person, Reason: "redeemed",
		})
		return err
	}); err != nil {
		t.Fatalf("redeeming a counted invitation was refused: %v", err)
	}
}

// createOn creates one person on a vacant seat of their own through w, with
// the rig's applier consuming alongside, and answers their id.
func createOn(t *testing.T, rig *writeRig, w *iamdomain.Writer, name string) (string, error) {
	t.Helper()
	person := uuid.Must(uuid.NewV7()).String()
	err := rig.draining(func() error {
		_, err := w.Create(t.Context(), iamdomain.Creation{
			PersonID: person, Kind: iam.KindPerson, Stage: iam.StageActive,
			Name: name, Email: name + "@example.com", Login: name + ".example",
			Seat: rig.vacantSeat(name), LinkExpiresAt: fleettime.StoredDeadline(brokerAt.Add(168 * time.Hour)),
			OpID: operationKey(), Reason: "a hire",
		})
		return err
	})
	return person, err
}

// A RETIRED PERSON STILL HOLDS THEIR PLACE: retiring somebody and adding
// another would otherwise let a reinstatement, a stage change nothing counts,
// put the company past its limit.
//
// Mutation: leave retired persons out of the count, and the second create
// lands beside the retired first.
func TestARetiredPersonStillCountsAgainstThePeopleLimit(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	w := limitedWriter(t, rig, 1)
	first, err := createOn(t, rig, w, "priya")
	if err != nil {
		t.Fatalf("the first person was refused under a limit of one: %v", err)
	}
	rig.drain()
	if err := rig.draining(func() error {
		_, err := w.SetStage(t.Context(), first, iam.StageRetired, operationKey(), "left")
		return err
	}); err != nil {
		t.Fatalf("retire the first person: %v", err)
	}
	rig.drain()
	if _, err := createOn(t, rig, w, "lena"); !errors.Is(err, iamdomain.ErrPeopleLimit) {
		t.Fatalf("a create beside a retired person under a limit of one answered %v, "+
			"want ErrPeopleLimit", err)
	}
}

// A LIMIT THIS NODE CANNOT READ REFUSES THE ADD, as unavailable, rather than
// letting it past: "no limit set" and "could not read it" are two facts.
//
// Mutation: read an error as no limit, and the create lands.
func TestAnUnreadablePeopleLimitRefusesTheAdd(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	deps := rig.nodeDeps
	deps.PeopleLimit = func(context.Context) (int, bool, error) {
		return 0, false, errors.New("the coordination store did not answer")
	}
	w, err := iamdomain.NewWriter(deps)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := createOn(t, rig, w, "priya"); !errors.Is(err, statelog.ErrUnavailable) {
		t.Errorf("a create under an unreadable limit answered %v, want unavailable", err)
	}
	err = rig.draining(func() error {
		_, err := w.Invite(t.Context(), iamdomain.InviteMint{Email: "omar@example.com",
			Grants: []iam.Grant{iam.GrantWorklet}, Seat: rig.vacantSeat("omar"),
			ExpiresAt: fleettime.StoredDeadline(brokerAt.Add(time.Hour)), OpID: operationKey(), Reason: "a hire"})
		return err
	})
	if !errors.Is(err, statelog.ErrUnavailable) {
		t.Errorf("an invitation under an unreadable limit answered %v, want unavailable", err)
	}
}

// ADDS RACING FOR THE LAST PLACE ARE DECIDED ONE AFTER THE OTHER: every add is
// a record on the directory subject, so the loser decides again over the
// winner's row and is refused, and the limit holds exactly.
//
// Mutation: publish a create on the person's own subject, and both land.
func TestAddsRacingForTheLastPlaceLeaveTheLimitExact(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	w := limitedWriter(t, rig, 1)
	names := []string{"priya", "lena", "omar", "kai"}
	seats := make([]string, len(names))
	for i, name := range names {
		seats[i] = rig.vacantSeat(name)
	}
	var (
		wg   sync.WaitGroup
		errs = make([]error, len(names))
	)
	start := make(chan struct{})
	if err := rig.during(func() error {
		for i, name := range names {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, errs[i] = w.Create(t.Context(), iamdomain.Creation{
					PersonID: uuid.Must(uuid.NewV7()).String(), Kind: iam.KindPerson,
					Stage: iam.StageActive, Name: name, Email: name + "@example.com",
					Login: name + ".example", Seat: seats[i],
					LinkExpiresAt: fleettime.StoredDeadline(brokerAt.Add(168 * time.Hour)), OpID: operationKey(),
					Reason: "a hire"})
			}()
		}
		close(start)
		wg.Wait()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	landed := 0
	for i, err := range errs {
		switch {
		case err == nil:
			landed++
		case errors.Is(err, iamdomain.ErrPeopleLimit):
		default:
			t.Errorf("create %d answered %v, want a landing or the limit", i, err)
		}
	}
	if landed != 1 {
		t.Fatalf("%d of %d racing creates landed under a limit of one, want exactly one",
			landed, len(names))
	}
	if held := rig.column(`SELECT id FROM iam_people WHERE kind = 'person'`); len(held) != 1 {
		t.Errorf("the directory holds %d people, want one", len(held))
	}
}
