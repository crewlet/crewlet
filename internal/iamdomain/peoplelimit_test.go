package iamdomain_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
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
				LinkExpiresAt: expires, OpID: operationKey(), Reason: "a hire",
			})
			return err
		})
	}
	if err := create("Priya Shah", "priya@example.com", "priya.shah", rig.vacantSeat("priya")); err != nil {
		t.Fatalf("the first person was refused under a limit of two: %v", err)
	}
	rig.drain()
	invite := iamdomain.InviteMint{Email: "omar@example.com", Grants: []iam.Grant{iam.GrantWorklet},
		Seat: rig.vacantSeat("omar"), ExpiresAt: expires, OpID: operationKey(), Reason: "a hire"}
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
		Seat: rig.vacantSeat("kai"), ExpiresAt: expires, OpID: operationKey(), Reason: "a hire"}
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
			Email: "omar@example.com", Login: "omar.haddad", Password: aPassword(),
			Grants: []iam.Grant{iam.GrantWorklet}, Seat: invite.Seat,
			Invitation: issued.ID, InvitationSecret: issued.Secret,
			OpID: "op-redeem-" + person, Reason: "redeemed",
		})
		return err
	}); err != nil {
		t.Fatalf("redeeming a counted invitation was refused: %v", err)
	}
}
