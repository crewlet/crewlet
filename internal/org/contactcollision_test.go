package org_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/org"
)

// TWO SEATS MAY NOT CLAIM ONE ACCOUNT.
//
// A walk of the chart answers the FIRST match while notification registration
// registers an id two seats declare for NEITHER, so a duplicate does not
// collide loudly — it sends that person's wakes to one seat while an inbound
// message from them resolves to nobody, with both entries looking perfectly
// ordinary. It is refused where every other chart-wide collision is refused: at
// validation.
func TestTwoSeatsMayNotClaimOneExternalAccount(t *testing.T) {
	o := &org.Organization{
		Name: "Nimbus",
		Roles: []*org.Role{
			{Name: "Ada Okonkwo", Kind: org.KindHuman,
				Contact: &org.HumanContact{AtlassianAccountID: "acc-ada"}},
			{Name: "Rui Santos", Kind: org.KindHuman,
				Contact: &org.HumanContact{AtlassianAccountID: "acc-ada"}},
		},
	}
	o.Normalize()

	err := o.Validate()
	if !errors.Is(err, org.ErrDuplicateIdentity) {
		t.Fatalf("two seats claiming one account validated as %v", err)
	}
	if !strings.Contains(err.Error(), "Ada Okonkwo") ||
		!strings.Contains(err.Error(), "Rui Santos") {
		t.Errorf("the refusal %q names neither pair of seats, so nobody can "+
			"tell which two lines to edit", err)
	}

	two := func(a, b *org.HumanContact) error {
		o := &org.Organization{Name: "Nimbus", Roles: []*org.Role{
			{Name: "A", Kind: org.KindHuman, Contact: a},
			{Name: "B", Kind: org.KindHuman, Contact: b},
		}, PeopleApps: map[string]org.PeopleApp{"lounge": {Title: "Acme Lounge"}}}
		o.Normalize()
		return o.Validate()
	}
	atLounge := func(account string) *org.HumanContact {
		return &org.HumanContact{Accounts: map[string]string{"lounge": account}}
	}
	// AN ACCOUNT AT A CONNECTED APP IS JUDGED WHERE IT IS WRITTEN, never here: the
	// app changes under a stored one, and no company is refused for what it kept.
	if err := two(atLounge("u-ada"), atLounge("u-ada")); errors.Is(err, org.ErrDuplicateIdentity) {
		t.Errorf("a stored company was refused for an account two seats share at a connected app: %v", err)
	}

	// AND TWO DIFFERENT ACCOUNTS ARE NOT A COLLISION, or the rule would be
	// "a company may have one contactable person".
	if err := two(
		&org.HumanContact{AtlassianAccountID: "acc-founder"},
		&org.HumanContact{AtlassianAccountID: "acc-colleague"},
	); errors.Is(err, org.ErrDuplicateIdentity) {
		t.Errorf("two distinct accounts were refused as a duplicate: %v", err)
	}

	// CASE COUNTS. An Atlassian account id is opaque, and two that differ in case
	// are two accounts as far as anything here knows.
	if err := two(
		&org.HumanContact{AtlassianAccountID: "5b10ac8d82e05b22cc7d4ef5"},
		&org.HumanContact{AtlassianAccountID: "5B10AC8D82E05B22CC7D4EF5"},
	); errors.Is(err, org.ErrDuplicateIdentity) {
		t.Errorf("an account spelled in two cases was refused as a duplicate: %v", err)
	}

	// NOR IS ONE VALUE IN TWO DIFFERENT PLACES. An Atlassian account and an
	// account at the lounge are different namespaces, whatever each holds.
	if err := two(&org.HumanContact{AtlassianAccountID: "ada"}, atLounge("ada")); errors.Is(err, org.ErrDuplicateIdentity) {
		t.Errorf("one name in two namespaces was refused as a duplicate: %v", err)
	}
}
