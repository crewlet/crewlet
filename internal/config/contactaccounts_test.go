package config_test

import (
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/org"
)

// peopled is Stripe with a way to know a person: an account of this shape, whatever
// its case.
func peopled(shape string) *module.Definition {
	d := stripeDefinition()
	d.People = &module.People{Label: "Stripe user ID", IgnoreCase: true,
		Shape: &module.Shape{Pattern: regexp.MustCompile(`(?i)\A(?:` + shape + `)\z`), Says: "begins with u-"}}
	return d
}

// staff is a company with two connections to the module d, and one person for each
// contact, which is YAML.
func staff(t *testing.T, d *module.Definition, contacts ...string) *config.Company {
	t.Helper()
	const answers = `settings: {account: acme, secret_key: "${STRIPE_KEY}", live: true}`
	doc := stripe + "integrations:\n  stripe: {" + answers + "}\n  stripe_eu: {module: stripe, " + answers + "}\nroles:\n"
	for i, contact := range contacts {
		doc += "  - {name: " + []string{"Jane", "Sam", "Kim"}[i] + ", kind: human, contact: " + contact + "}\n"
	}
	c := withModules(t, doc)
	if err := c.AttachModules(t.Context(), packages{stripeDigest: d}); err != nil {
		t.Fatal(err)
	}
	return c
}

const at0, at1, at2 = "roles[0].contact.accounts.stripe", "roles[1].contact.accounts.stripe", "roles[2].contact.accounts.stripe"

// AN ACCOUNT IS HELD TO WHAT ITS APP SAYS OF ONE where somebody writes it, and is one
// person's.
func TestAPersonsAccountIsHeldToItsApp(t *testing.T) {
	t.Parallel()
	nobody := []string{"{}", "{}"}
	for name, tc := range map[string]struct {
		app  *module.Definition
		now  []string
		at   []string
		says string
	}{
		"one of the app's":        {peopled("u-[a-z]+"), []string{"{accounts: {stripe: u-jane}}", "{}"}, nil, ""},
		"in another case":         {peopled("u-[a-z]+"), []string{"{accounts: {stripe: U-Jane}}", "{}"}, nil, ""},
		"a reference":             {peopled("u-[a-z]+"), []string{`{accounts: {stripe: "${JANE}"}}`, "{}"}, nil, ""},
		"nothing":                 {peopled("u-[a-z]+"), []string{`{accounts: {stripe: ""}}`, "{}"}, nil, ""},
		"the same at another one": {peopled("u-[a-z]+"), []string{"{accounts: {stripe: u-a}}", "{accounts: {stripe_eu: u-a}}"}, nil, ""},
		"no account of the app's": {peopled("u-[a-z]+"), []string{"{accounts: {stripe: jane}}", "{}"}, []string{at0},
			`"jane" is no Stripe user ID: begins with u-`},
		"somebody else's": {peopled("u-[a-z]+"), []string{"{accounts: {stripe: u-a}}", "{accounts: {stripe: U-A}}"},
			[]string{at0, at1}, `"u-a" at stripe is given to Jane and Sam`},
		"no connection": {peopled("u-[a-z]+"), []string{"{accounts: {desk: u-a}}", "{}"},
			[]string{"roles[0].contact.accounts.desk"}, "desk is no connection to an installed module"},
		"the engine's own integration": {peopled("u-[a-z]+"), []string{"{accounts: {slack: jane}}", "{}"},
			[]string{"roles[0].contact.accounts.slack"}, "slack is no connection to an installed module"},
		"an app that knows nobody": {stripeDefinition(), []string{"{accounts: {stripe: u-a}}", "{}"}, []string{at0},
			"Stripe knows nobody by an account"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			next := staff(t, tc.app, tc.now...)
			err := next.ValidateChange(staff(t, tc.app, nobody...))
			if got := moduleFaults(err); !slices.Equal(got, tc.at) {
				t.Fatalf("refused at %q (%v), want %q", got, err, tc.at)
			}
			if tc.says != "" && !strings.Contains(err.Error(), tc.says) {
				t.Errorf("it says %q, want %q", err, tc.says)
			}
			if err := next.Validate(); err != nil {
				t.Errorf("a document with no revision before it is refused: %v", err)
			}
			var warned []string
			for _, w := range next.AdmissionWarnings() {
				if w.Seat == "" {
					t.Errorf("the warning %+v is about nobody", w)
				}
				warned = append(warned, w.Path)
			}
			if !slices.Equal(warned, tc.at) {
				t.Errorf("a stored one is warned about at %q, want %q", warned, tc.at)
			}
		})
	}
}

// AN ACCOUNT THAT STOOD REFUSES NO WRITE, whatever became of its app: a disconnect,
// an update and the write after either of something else go through.
func TestAnAccountThatStoodRefusesNoWrite(t *testing.T) {
	t.Parallel()
	jane, both := []string{"{accounts: {stripe: u-jane}}", "{}"}, []string{"{accounts: {stripe: u-a}}", "{accounts: {stripe: u-a}}"}
	disconnected := func(c *config.Company) { delete(c.Integrations.Connections, "stripe") }
	for name, tc := range map[string]struct {
		was, now       []string
		app            *module.Definition
		then           func(*config.Company)
		refused, warns []string
	}{
		"its app is disconnected":        {jane, jane, peopled("u-[a-z]+"), disconnected, nil, []string{at0}},
		"its app takes another shape":    {jane, jane, peopled("[0-9]+"), nil, nil, []string{at0}},
		"its app knows people no more":   {jane, jane, stripeDefinition(), nil, nil, []string{at0}},
		"two had it":                     {both, both, peopled("u-[a-z]+"), nil, nil, []string{at0, at1}},
		"two had it and a third gets it": {append(slices.Clone(both), "{}"), append(slices.Clone(both), both[0]), peopled("u-[a-z]+"), nil, []string{at0, at1, at2}, []string{at0, at1, at2}},
		"the seats change places":        {jane, []string{jane[1], jane[0]}, peopled("[0-9]+"), nil, nil, []string{at1}},
		"a wrong one becomes another":    {jane, []string{"{accounts: {stripe: u-j}}", "{}"}, peopled("[0-9]+"), nil, []string{at0}, []string{at0}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			prior, next := staff(t, peopled("u-[a-z]+"), tc.was...), staff(t, tc.app, tc.now...)
			if tc.then != nil {
				tc.then(next)
			}
			if got := moduleFaults(next.ValidateChange(prior)); !slices.Equal(got, tc.refused) {
				t.Errorf("the write is refused at %q, want %q", got, tc.refused)
			}
			if err := next.ValidateChange(nil); err != nil {
				t.Errorf("the same document with none before it is refused: %v", err)
			}
			var warned []string
			for _, w := range next.ChangeWarnings() {
				warned = append(warned, w.Path)
			}
			if !slices.Equal(warned, tc.warns) {
				t.Errorf("it is warned about at %q, want %q", warned, tc.warns)
			}
		})
	}
}

// THE RUNNING COMPANY KNOWS ITS PEOPLE BY THE MODULES' WORDS, each connection by the
// name people read, and by nothing where the module says nothing of people.
func TestTheRunningCompanyKnowsItsPeopleAtTheirApps(t *testing.T) {
	t.Parallel()
	c := staff(t, peopled("u-[a-z]+"), "{accounts: {stripe: U-Jane, stripe_eu: u-j, desk: x}}")
	o, err := c.Organization()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, id := range o.Role("jane").Contact.Identities() {
		got = append(got, string(id.Transport)+" "+id.ExternalID+" "+id.Title)
	}
	if want := []string{"stripe u-jane Stripe", "stripe_eu u-j Stripe (stripe_eu)"}; !slices.Equal(got, want) {
		t.Errorf("Jane is known as %q, want %q", got, want)
	}
	if o, err = staff(t, stripeDefinition(), "{accounts: {stripe: u-jane}}").Organization(); err != nil {
		t.Fatal(err)
	}
	if ids := o.Role("jane").Contact.Identities(); len(ids) != 0 || len(o.PeopleApps) != 0 {
		t.Errorf("at an app that knows nobody Jane is %+v", ids)
	}
}

// AN ACCOUNT READS THE SAME IN BOTH ENCODINGS, a number written without quotes too,
// and a change of one is told as a change of the person's contact.
func TestAPersonsAccountsAreStoredAndCompared(t *testing.T) {
	t.Parallel()
	c := staff(t, peopled("[0-9]+"), "{accounts: {stripe: 1042}}")
	if got := c.Roles[0].Contact.Accounts; !reflect.DeepEqual(got, map[string]string{"stripe": "1042"}) {
		t.Errorf("the account is read as %q", got)
	}
	if c.Roles[0].Contact.Has(org.AccountKey("stripe_eu")) || !c.Roles[0].Contact.Has(org.AccountKey("stripe")) {
		t.Error("the contact does not say where Jane has an account")
	}
}

// A PERSON WITH AN ACCOUNT ON THE CHAT THE COMPANY IS ON IS REACHED THERE, whichever that
// is, and one without it is told of, with what to fill in. An account at any other app is
// nothing to go by.
//
// Mutation: judge a person by the first chat a company declares, though it is on none.
func TestAPersonIsReachedOnTheCompanysChat(t *testing.T) {
	t.Parallel()
	const connectedTo = "integrations: {lounge: {}}\n"
	lounge := []string{"Acme Lounge", "`accounts.lounge`"}
	for name, tc := range map[string]struct {
		file, rest string
		contact    string
		says       []string
	}{
		"an account there":              {moduletest.Lounge, connectedTo, "{accounts: {lounge: u-jane}}", nil},
		"one by reference":              {moduletest.Lounge, connectedTo, `{accounts: {lounge: "${JANE}"}}`, nil},
		"none anywhere":                 {moduletest.Lounge, connectedTo, "{}", lounge},
		"one on another chat":           {moduletest.Lounge, connectedTo, "{slack_user_id: U0JANE}", lounge},
		"one there, and Slack is it":    {moduletest.Desk, "integrations: {slack: {}}\n", "{atlassian_account_id: jane}", []string{"Slack", "`slack_user_id`"}},
		"a chat that names nobody":      {strings.Replace(moduletest.Lounge, `  mention: "<@{id}>"`+"\n", "", 1), connectedTo, "{}", nil},
		"a company that is on no chat":  {moduletest.Lounge, "chat: {backend: none}\n" + connectedTo, "{}", nil},
		"a chat that nobody connected":  {moduletest.Lounge, "", "{}", nil},
		"an app that people are not on": {moduletest.Desk, connectedTo, "{}", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := lounging(t, tc.file, tc.rest+"roles:\n  - {name: Jane, kind: human, contact: "+tc.contact+"}\n")
			var said string
			for _, w := range c.AdvisoryWarnings() {
				if w.Seat == "jane" {
					said += w.Message
				}
			}
			if (said == "") != (tc.says == nil) || strings.Contains(said, "Slack") && !slices.Contains(tc.says, "Slack") {
				t.Fatalf("Jane is told of as %q, want %q in it", said, tc.says)
			}
			for _, want := range tc.says {
				if !strings.Contains(said, want) {
					t.Errorf("%q does not say %q", said, want)
				}
			}
		})
	}
}
