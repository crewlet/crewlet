package org

import (
	"errors"
	"reflect"
	"slices"
	"testing"
)

// appCompany is a company with one person, whose accounts these are, connected to an
// app that ignores case and has a mention, and to one that does neither.
func appCompany(accounts map[string]string) (*Organization, *HumanContact) {
	contact := &HumanContact{AtlassianAccountID: "acc-human", Accounts: accounts}
	o := &Organization{Name: "Nimbus", Roles: []*Role{human(func(r *Role) { r.Contact = contact })},
		PeopleApps: map[string]PeopleApp{
			"acme_tracker": {Title: "Acme Tracker", IgnoreCase: true, Mention: []string{"@[", "]"}},
			"desk":         {Title: "Desk"},
		}}
	o.Normalize()
	return o, contact
}

// A PERSON IS KNOWN AT A CONNECTED APP AS AT A TYPED SURFACE: by the connection's
// name, in the one spelling the app has for an account, a reference resolved first,
// and with how an agent names them there.
func TestAPersonIsKnownAtAConnectedApp(t *testing.T) {
	t.Parallel()
	_, c := appCompany(map[string]string{"desk": " D-Sarah ", "acme_tracker": "${SARAH_AT_ACME}"})
	got := c.ResolvedIdentities(lookupFrom(map[string]string{"SARAH_AT_ACME": " U-Sarah "}))
	want := []Identity{
		{Transport: TransportJira, ExternalID: "acc-human", Key: "atlassian_account_id", Title: "Jira"},
		{Transport: TransportConfluence, ExternalID: "acc-human", Key: "atlassian_account_id", Title: "Confluence"},
		{Transport: "acme_tracker", ExternalID: "u-sarah", Key: "accounts.acme_tracker", Title: "Acme Tracker",
			Mention: "@[u-sarah]"},
		{Transport: "desk", ExternalID: "D-Sarah", Key: "accounts.desk", Title: "Desk"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Sarah is\n%+v\nwant\n%+v", got, want)
	}
	for i, mentionable := range []bool{true, true, true, false} {
		if got[i].Mentionable() != mentionable {
			t.Errorf("an agent can name Sarah on %s: %v, want %v", got[i].Title, !mentionable, mentionable)
		}
	}
	if unset := c.ResolvedIdentities(lookupFrom(nil)); len(unset) != 3 || len(c.Identities()) != 4 {
		t.Errorf("with the variable unset Sarah is %+v, and %+v as written", unset, c.Identities())
	}
}

// AN ACCOUNT IS STORED IN THE ONE SPELLING ITS APP HAS, so that two seats cannot
// hold one account in two of them. A reference is a name and keeps its case.
func TestAnAccountIsStoredAsItsAppSpellsIt(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ in, want map[string]string }{
		"an app that ignores case": {map[string]string{"acme_tracker": " U-Sarah "}, map[string]string{"acme_tracker": "u-sarah"}},
		"one that does not":        {map[string]string{"desk": " D-Sarah "}, map[string]string{"desk": "D-Sarah"}},
		"a reference":              {map[string]string{"acme_tracker": " ${SARAH} "}, map[string]string{"acme_tracker": "${SARAH}"}},
	} {
		if _, contact := appCompany(c.in); !reflect.DeepEqual(contact.Accounts, c.want) {
			t.Errorf("%s: it is stored as %q, want %q", name, contact.Accounts, c.want)
		}
	}
}

// AN ACCOUNT NOBODY CAN SAY ANYTHING OF IS KEPT AND STANDS FOR NOBODY: at a
// connection that is gone, or whose module was not read, a person is not known by
// it, and it is there when the connection is.
func TestAnAccountAtAnUnknownConnectionIsKept(t *testing.T) {
	t.Parallel()
	o, c := appCompany(map[string]string{"gone": "Sarah.C"})
	if ids := c.ResolvedIdentities(lookupFrom(nil)); len(ids) != 2 || len(c.Identities()) != 2 {
		t.Errorf("Sarah is known by %+v", ids)
	}
	if c.Accounts["gone"] != "Sarah.C" || !c.Has(AccountKey("gone")) || c.Has(AccountKey("desk")) {
		t.Errorf("the contact keeps %q", c.Accounts)
	}
	o.PeopleApps = map[string]PeopleApp{"gone": {Title: "Back"}}
	o.Normalize()
	if ids := c.Identities(); len(ids) != 3 || ids[2].ExternalID != "Sarah.C" {
		t.Errorf("once it is connected again Sarah is known by %+v", ids)
	}
}

// AN ACCOUNT IS ONE WHOLE REFERENCE OR NONE, as a typed one is, and the refusal
// names its place.
func TestAnAccountWithAReferenceInsideIsRefused(t *testing.T) {
	t.Parallel()
	for connection := range map[string]bool{"acme_tracker": true, "gone": true} {
		o, _ := appCompany(map[string]string{connection: "u-${SARAH}"})
		var at *SeatError
		if err := o.Validate(); !errors.Is(err, ErrEmbeddedEnvRef) || !errors.As(err, &at) {
			t.Fatalf("%s: Validate() = %v, want ErrEmbeddedEnvRef on a seat", connection, err)
		}
		if want := []any{"contact", "accounts", connection}; !slices.Equal(at.Field, want) {
			t.Errorf("it is refused at %v, want %v", at.Field, want)
		}
	}
}

// A CLONE'S ACCOUNTS ARE ITS OWN: normalising the running company must not write
// into the stored document it was built from.
func TestAClonedContactSharesNoAccounts(t *testing.T) {
	t.Parallel()
	c := &HumanContact{Accounts: map[string]string{"desk": " D-1 "}}
	c.Clone().Normalize()
	if c.Accounts["desk"] != " D-1 " {
		t.Errorf("normalising a clone rewrote the original to %q", c.Accounts["desk"])
	}
}
