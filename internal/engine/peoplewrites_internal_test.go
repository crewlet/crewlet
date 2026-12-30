package engine

import (
	"cmp"
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/iamapi"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// writesNothing are the people pages' methods that make no record.
var writesNothing = []string{"MayConfer"}

// peopleWrites is every write the people pages make, by its method, in an order one
// directory can take them in.
func (d *directoryOfTwo) peopleWrites() (order []string, write map[string]func(iamapi.Writer) error) {
	ctx, invitation := d.t.Context(), ""
	login := "priya.s"
	write = map[string]func(iamapi.Writer) error{}
	add := func(name string, does func(w iamapi.Writer) error) {
		order, write[name] = append(order, name), does
	}
	result := func(_ statelog.Result, err error) error { return err }
	add("EditPerson", func(w iamapi.Writer) error {
		return result(w.EditPerson(ctx, iamdomain.PersonEdit{PersonID: d.colleague, OpID: caseOp(), Reason: "a case",
			Grants: iamdomain.GrantsEdit{Add: []iam.Grant{iam.GrantWorklet}}}))
	})
	add("SetIdentity", func(w iamapi.Writer) error {
		return result(w.SetIdentity(ctx, iamdomain.IdentityEdit{PersonID: d.colleague, Login: &login, OpID: caseOp(),
			Reason: "a case"}))
	})
	add("IssuePasswordLink", func(w iamapi.Writer) error {
		id := uuid.Must(uuid.NewV7()).String()
		return result(w.IssuePasswordLink(ctx, iamdomain.PasswordLinkIssue{PersonID: d.colleague, CredentialID: id,
			Verifier: credential.ResetVerifier(id, "secret"), ExpiresAt: d.node.FleetTime().DeadlineIn(time.Hour),
			OpID: caseOp(), Reason: "a case"}))
	})
	add("MintToken", func(w iamapi.Writer) error {
		_, err := w.MintToken(ctx, d.tokenOf(d.admin))
		return err
	})
	add("RevokeCredential", func(w iamapi.Writer) error {
		_, err := w.RevokeCredential(ctx, iamdomain.CredentialRevocation{PersonID: d.colleague, CredentialID: d.token,
			OpID: caseOp(), Reason: "a case"})
		return err
	})
	add("SetIssuerLink", func(w iamapi.Writer) error {
		return result(w.SetIssuerLink(ctx, iamdomain.IssuerLinkEdit{PersonID: d.colleague, OpID: caseOp(), Reason: "a case"}))
	})
	add("ResetSecondFactor", func(w iamapi.Writer) error {
		return result(w.ResetSecondFactor(ctx, iamdomain.SecondFactorReset{PersonID: d.colleague, OpID: caseOp(),
			Reason: "a case"}))
	})
	add("SetStage", func(w iamapi.Writer) error {
		return result(w.SetStage(ctx, d.colleague, iam.StageSuspended, caseOp(), "a case"))
	})
	add("Remove", func(w iamapi.Writer) error {
		return result(w.Remove(ctx, d.colleague, caseOp(), "a case"))
	})
	add("Invite", func(w iamapi.Writer) error {
		issued, err := w.Invite(ctx, d.invitee("lee.park@example.com", colleagueSeat))
		invitation = issued.ID
		return err
	})
	add("CancelInvitation", func(w iamapi.Writer) error {
		return result(w.CancelInvitation(ctx, cmp.Or(invitation, uuid.Must(uuid.NewV7()).String()), caseOp(), "a case"))
	})
	add("Create", func(w iamapi.Writer) error {
		_, err := w.Create(ctx, d.newcomer("sam.reed", colleagueSeat))
		return err
	})
	add("Revoke", func(w iamapi.Writer) error { return result(w.Revoke(ctx, d.admin, caseOp(), "a case")) })
	add("InvalidateAll", func(w iamapi.Writer) error {
		ended, err := w.InvalidateAll(ctx, caseOp(), "a case")
		return result(ended.Result, err)
	})
	return order, write
}

// EVERY WRITE THE PEOPLE PAGES MAKE IS ANOTHER NODE'S WHILE THIS COPY IS OUT OF SERVICE,
// OR REFUSED: with nobody to ask none is written here, though this node's own writer
// would take each, which the CONTROL shows with the copy in service. A new write is red by
// its name until it is on the list above and one of the two.
//
// Mutation: leave an override out, and its write lands on a copy out of service.
func TestNoWriteOfThePeoplePagesIsMadeOnACopyOutOfService(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	_, err := d.node.IAMWriter().SetIssuerLink(t.Context(), iamdomain.IssuerLinkEdit{PersonID: d.colleague, Issuer: "blind",
		OpID: caseOp(), Reason: "a case"})
	d.must("link the colleague's account", err)
	order, write := d.peopleWrites()
	for method := range reflect.TypeFor[iamapi.Writer]().Methods() {
		if write[method.Name] == nil && !slices.Contains(writesNothing, method.Name) {
			t.Errorf("iamapi.Writer's %s isn't tried here: say how it is asked, and in PeopleWriter "+
				"that another node makes it while this copy is out of service or that it is refused", method.Name)
		}
	}
	w := d.pages(true, nil)
	for _, name := range order {
		before := d.node.IAM().Through()
		err := write[name](w)
		if !errors.Is(err, iamdomain.ErrOwnCopyNeeded) && !errors.Is(err, statelog.ErrUnavailable) {
			t.Errorf("%s on a copy out of service = %v, want it refused or nobody to ask", name, err)
		}
		if now := d.node.IAM().Through(); now != before {
			t.Errorf("%s wrote on a copy out of service: the rows moved to %v from %v", name, now, before)
		}
	}
	w.out = func(context.Context) bool { return false }
	for _, name := range order {
		before := d.node.IAM().Through()
		if err := write[name](w); err != nil {
			t.Errorf("%s with the copy in service: %v", name, err)
		}
		if now := d.node.IAM().Through(); now == before {
			t.Errorf("%s with the copy in service wrote nothing", name)
		}
	}
}
