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
				Contact: &org.HumanContact{SlackUserID: "U0ADA"}},
			{Name: "Rui Santos", Kind: org.KindHuman,
				Contact: &org.HumanContact{SlackUserID: "U0ADA"}},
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

	// EVERY IDENTITY FIELD, not the first one alone.
	two := func(a, b *org.HumanContact) error {
		o := &org.Organization{Name: "Nimbus", Roles: []*org.Role{
			{Name: "A", Kind: org.KindHuman, Contact: a},
			{Name: "B", Kind: org.KindHuman, Contact: b},
		}}
		o.Normalize()
		return o.Validate()
	}
	if err := two(
		&org.HumanContact{AtlassianAccountID: "5b10ac8d82e05b22cc7d4ef5"},
		&org.HumanContact{AtlassianAccountID: "5b10ac8d82e05b22cc7d4ef5"},
	); !errors.Is(err, org.ErrDuplicateIdentity) {
		t.Errorf("two seats sharing an Atlassian account validated as %v", err)
	}

	// AND TWO DIFFERENT ACCOUNTS ARE NOT A COLLISION, or the rule would be
	// "a company may have one contactable person".
	if err := two(
		&org.HumanContact{SlackUserID: "U0FOUNDER"},
		&org.HumanContact{SlackUserID: "U0COLLEAGUE"},
	); errors.Is(err, org.ErrDuplicateIdentity) {
		t.Errorf("two distinct Slack ids were refused as a duplicate: %v", err)
	}

	// CASE COUNTS. A Slack member id and an Atlassian account id are opaque, and two
	// that differ in case are two accounts as far as anything here knows. Where a
	// connected app's module says that case does not count, the company document is
	// refused where it is written.
	for _, tc := range []struct {
		field string
		a, b  *org.HumanContact
	}{
		{"slack_user_id", &org.HumanContact{SlackUserID: "U0ABC"},
			&org.HumanContact{SlackUserID: "u0abc"}},
		{"atlassian_account_id", &org.HumanContact{AtlassianAccountID: "5b10ac8d82e05b22cc7d4ef5"},
			&org.HumanContact{AtlassianAccountID: "5B10AC8D82E05B22CC7D4EF5"}},
	} {
		if err := two(tc.a, tc.b); errors.Is(err, org.ErrDuplicateIdentity) {
			t.Errorf("%s spelled in two cases was refused as a duplicate: %v", tc.field, err)
		}
	}

	// NOR IS ONE VALUE IN TWO DIFFERENT FIELDS. An Atlassian account and a
	// Slack member id are different namespaces, whatever each holds.
	if err := two(
		&org.HumanContact{AtlassianAccountID: "ada"},
		&org.HumanContact{SlackUserID: "ada"},
	); errors.Is(err, org.ErrDuplicateIdentity) {
		t.Errorf("one name in two namespaces was refused as a duplicate: %v", err)
	}
}
