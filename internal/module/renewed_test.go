package module

import (
	"strings"
	"testing"
)

const depotFile = "moduletest/depot.yaml"

// WHAT A REQUEST USES UP IS SAID ONCE, where the request is, and read back by who fills in a
// form and who sends it.
func TestARequestSaysWhatItUsesUp(t *testing.T) {
	d := mustParse(t, replaced(t, depotFile))
	i, _, _ := d.Issued("company.access")
	if i == nil || !i.Spends() || i.Next.Name != "refresh_token" || i.Next.From.String() != "refresh_token" {
		t.Fatalf("the token is fetched as %+v", i)
	}
	for name, spent := range map[string]bool{"refresh_token": true, "client_secret": false, "access": false, "": false} {
		if got := d.Company.Spent(name); got != spent {
			t.Errorf("%q is used up: %v, want %v", name, got, spent)
		}
	}
	if usual, _, _ := mustParse(t, replaced(t, "testdata/tracker.yaml")).Issued("agent.session"); usual == nil || usual.Spends() {
		t.Errorf("a credential like any other is fetched as %+v", usual)
	}
	const form = `        form: {refresh_token: "{company.refresh_token}", branch: "{company.branch}"}` + "\n"
	for name, replace := range map[string][]string{
		"a setting a person may leave out": {"label: Refresh token, hint: Shown once.", "label: Refresh token, hint: Shown once., optional: true"},
		"in the query":                     {form, "        query: {refresh_token: \"{company.refresh_token}\", branch: \"{company.branch}\"}\n"},
		"in the body, beside its words":    {form, "        json: {grant: \"refresh:{company.refresh_token}\", branch: \"{company.branch}\"}\n"},
		"in a header":                      {form, "        headers: {X-Refresh: \"{company.refresh_token}\"}\n        form: {branch: \"{company.branch}\"}\n"},
		"for several values": {"        value: token\n", "        parts: {text: token, team: team.id}\n",
			`  company: {headers: {Authorization: "Bearer {company.access}"}}`, `  company: {headers: {Authorization: "Bearer {company.access.text}"}}`,
			`agent: {headers: {Authorization: "Bearer {company.access}"`, `agent: {headers: {Authorization: "Bearer {company.access.text}"`},
		"by a get that changes something": {"        post: \"{company.url}/oauth/rotate\"\n", "        get: \"{company.url}/oauth/rotate\"\n        writes: true\n",
			form, "        query: {refresh_token: \"{company.refresh_token}\", branch: \"{company.branch}\"}\n"},
	} {
		if _, err := Parse(replaced(t, depotFile, replace...)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A CHECK SAYS WHETHER MAKING IT MAY USE SOMETHING UP, however far back that is: where it may,
// nobody tries with it what nobody saved.
func TestACheckSaysWhetherItUsesSomethingUp(t *testing.T) {
	const (
		check   = "  check:\n    get: \"{company.url}/api/depot\"\n"
		next    = "        next: {refresh_token: refresh_token}\n"
		session = next + "    session:\n      secret: true\n      issued:\n        post: \"{company.url}/oauth/session\"\n" +
			"        as: company\n        value: token\n        lasts: 1h\n"
		client = `  client: {headers: {X-Client: "{company.client_secret}"}}` + "\n"
		signed = client + `  session: {headers: {Authorization: "Bearer {company.session}"}}` + "\n"
	)
	for name, c := range map[string]struct {
		replace []string
		want    bool
	}{
		"signed with what is fetched so":      {nil, true},
		"signed with what that fetches":       {[]string{next, session, client, signed, check, check + "    as: session\n"}, true},
		"by a program, which signs as any":    {[]string{check, "  check: {by: program}\n", "category: work\n", "category: work\nprogram: {protocol: 1}\n"}, true},
		"signed with what a person pasted":    {[]string{check, check + "    as: client\n"}, false},
		"that is not there, so nobody's made": {[]string{check, ""}, false},
	} {
		if d := mustParse(t, replaced(t, depotFile, c.replace...)); d.UsesUp(d.Company.Check) != c.want {
			t.Errorf("a check %s may use something up: %v", name, !c.want)
		}
	}
	if d := mustParse(t, replaced(t, "moduletest/hub.yaml")); d.UsesUp(d.Company.Check) {
		t.Error("a program uses something up in a module without anything that works once")
	}

	yard := []byte("title: Acme Yard\nsummary: Parts outside.\ncategory: work\nhosts: [\"{base.url}\"]\nauth:\n" +
		"  yard: {headers: {Authorization: \"Bearer {base.session}\"}}\ncompany:\n  check: {get: \"{base.url}/api/yard\", as: yard}\n" +
		"tools:\n  heaps: {about: List the heaps., as: yard, get: \"{base.url}/api/heaps\"}\n")
	d, err := ParseAll(replaced(t, depotFile, "category: work\n", "category: work\nproducts: [depot_yard]\n", next, session),
		map[string][]byte{"depot_yard": yard})
	if err != nil {
		t.Fatal(err)
	}
	if yard := d.Product("depot_yard"); !yard.UsesUp(yard.Company.Check) {
		t.Error("a product's check uses nothing up, and its module fetches what it is signed with with what works once")
	}
}

// WHAT WORKS ONCE IS SENT BY THE ONE REQUEST THAT USES IT UP. Anything else that held it would
// use up what that request needs, or show it, and a request that is sent again when it fails
// would lose the answer to the first.
func TestWhatWorksOnceStandsInOneRequest(t *testing.T) {
	const (
		next   = "        next: {refresh_token: refresh_token}\n"
		spent  = `refresh_token: "{company.refresh_token}", `
		rotate = `post: "{company.url}/oauth/rotate"`
		badge  = "    badge: {kind: secret, label: Badge}\n"
		issues = "        value: token\n        expires: ends\n"
		once   = "holds {company.refresh_token}, which works once: only the request that uses it up holds it"
	)
	for name, c := range map[string]struct {
		replace []string
		want    string
	}{
		"what an agent has": {[]string{badge, badge + "  keeps:\n    pass:\n      secret: true\n      issued:\n        post: \"{company.url}/oauth/pass\"\n" +
			"        as: client\n        value: token\n        next: {badge: badge}\n"}, "next is for the company's half alone"},
		"nothing":                          {[]string{next, "        next: {}\n"}, "next names nothing"},
		"two":                              {[]string{next, "        next: {refresh_token: refresh_token, client_secret: secret}\n"}, "has 2 entries, and 1 is the most"},
		"one there is not":                 {[]string{next, "        next: {token: refresh_token}\n"}, `names "token", which is no secret setting of the company's`},
		"what the engine keeps":            {[]string{next, "        next: {access: refresh_token}\n"}, `names "access", which is no secret setting of the company's`},
		"what is no secret":                {[]string{next, "        next: {branch: refresh_token}\n"}, `names "branch", which is no secret setting of the company's`},
		"one the request goes out without": {[]string{spent, ""}, `names "refresh_token", and the request is not filled with it: write {company.refresh_token}`},
		"one that signs it":                {[]string{next, "        next: {client_secret: secret}\n"}, "holds {company.client_secret}, which works once"},
		"in its address":                   {[]string{rotate, `post: "{company.url}/oauth/{company.refresh_token}"`}, once + ", and not in its address"},
		"in another request":               {[]string{`json: {part: "{args.part}"}`, `json: {part: "{args.part}", token: "{company.refresh_token}"}`}, once},
		"in an auth":                       {[]string{`X-Client: "{company.client_secret}"`, `X-Client: "{company.client_secret}{company.refresh_token}"`}, once},
		"in what a person reads":           {[]string{"hint: Shown once.", `hint: "Shown once, as {company.refresh_token}."`}, once},
		"for a second credential": {[]string{issues + next, issues + next + "    other:\n      secret: true\n      issued:\n        post: \"{company.url}/oauth/other\"\n" +
			"        as: client\n        form: {refresh_token: \"{company.refresh_token}\"}\n" + issues + next}, `names "refresh_token", which another request uses up`},
		"by a request that only reads": {[]string{rotate, rotate + "\n        writes: false"}, `uses up "refresh_token", and a request that only reads is sent again when it fails`},
		"signed with what it brings":   {[]string{"        as: client\n", "        as: company\n"}, `goes out as "company", which needs it already: name another auth, or write as: nobody`},
		"signed as the company is":     {[]string{"        as: client\n", ""}, `goes out as "company", which needs it already`},
	} {
		if _, err := Parse(replaced(t, depotFile, c.replace...)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: refused with %v, want %q", name, err, c.want)
		}
	}
}

// A PRODUCT SIGNS WITH WHAT ITS MODULE FETCHED, and never with what that was fetched with.
func TestAProductNeverHoldsWhatItsModuleUsesUp(t *testing.T) {
	module := replaced(t, depotFile, "category: work\n", "category: work\nproducts: [depot_yard]\n")
	yard := func(place string) []byte {
		return []byte("title: Acme Yard\nsummary: Parts outside.\ncategory: work\nhosts: [\"{base.url}\"]\nauth:\n  company: {headers: {Authorization: \"Bearer {base." +
			place + "}\"}}\ncompany:\n  check: {get: \"{base.url}/api/yard\"}\ntools:\n  heaps: {about: List the heaps., as: company, get: \"{base.url}/api/heaps\"}\n")
	}
	if _, err := ParseAll(module, map[string][]byte{"depot_yard": yard("access")}); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseAll(module, map[string][]byte{"depot_yard": yard("refresh_token")}); err == nil ||
		!strings.Contains(err.Error(), "holds {base.refresh_token}, which works once") {
		t.Errorf("a product that signs with it: %v", err)
	}
}
