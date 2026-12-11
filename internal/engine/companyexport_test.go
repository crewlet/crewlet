package engine_test

import (
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/companyexport"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// enrolHolding creates an active person with an address on a human seat,
// holding grants, through the node's own admin writer.
func enrolHolding(t *testing.T, e *engine.Engine, login, email, seat string, grants ...iam.Grant) string {
	t.Helper()
	key := statelog.NewOpID(time.Now(), "")
	id, err := iamdomain.CreatedPersonID(key)
	if err != nil {
		t.Fatalf("derive the created person: %v", err)
	}
	if _, err := e.IAMWriter().Create(t.Context(), iamdomain.Creation{
		PersonID: id, Kind: iam.KindPerson, Stage: iam.StageActive,
		Name: login, Email: email, Login: login, Seat: seat, Grants: grants,
		LinkExpiresAt: fleettime.StoredDeadline(time.Now().Add(credential.EnrolmentLinkLifetime)),
		OpID:          key, Reason: "a person an export may name",
	}); err != nil {
		t.Fatalf("enrol %s: %v", login, err)
	}
	return id
}

// AN EXPORT'S RECIPIENT IS FOUND AND MAILED AS THE DIRECTORY HOLDS THEM: an
// address matches through the directory's own blind (case and a +tag folded,
// as sign-in matches), with no credential handed out, and the link goes to
// the address as the directory holds it while the person is an active
// administrator; a member, or nobody, may not be sent it.
//
// Mutation: compare the address as typed instead of through the blind, and
// the tagged spelling finds nobody; skip the admin check, and the member is
// handed an address.
func TestAnExportsRecipientIsFoundAndMailedAsTheDirectoryHoldsThem(t *testing.T) {
	t.Parallel()
	e, _ := identityEngine(t)
	ada := enrolHolding(t, e, "ada.lovelace", "Ada@Example.com", "ada-lovelace", iam.GrantAdmin)
	grace := enrolHolding(t, e, "grace.hopper", "grace@example.com", "grace-hopper")

	found, err := e.PersonByAddress(t.Context(), "ada+exports@EXAMPLE.com")
	if err != nil || found.ID != ada || found.Kind != iam.KindPerson || found.Stage != iam.StageActive {
		t.Fatalf("the administrator by a folded spelling = %+v, %v; want %s", found, err, ada)
	}
	if found.Credentials != nil {
		t.Errorf("the lookup handed out credentials: %+v", found.Credentials)
	}
	if nobody, err := e.PersonByAddress(t.Context(), "nobody@example.com"); err != nil || nobody.ID != "" {
		t.Errorf("an address nobody holds = %+v, %v; want nobody", nobody, err)
	}

	if address, err := e.ExportRecipient(t.Context(), ada); err != nil || address != "Ada@Example.com" {
		t.Errorf("the administrator's link goes to %q, %v; want the address the directory holds", address, err)
	}
	for name, person := range map[string]string{"a member": grace, "nobody": "0193a2c8-0000-7000-8000-000000000bad"} {
		if address, err := e.ExportRecipient(t.Context(), person); !errors.Is(err, companyexport.ErrNotRecipient) {
			t.Errorf("%s's link goes to %q, %v; want ErrNotRecipient", name, address, err)
		}
	}
}
