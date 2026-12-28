package module_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/vendortext"
)

// club is the made-up module that a person signs in for, with each pair of edits made to
// its file.
func club(t *testing.T, edits ...string) (*module.Definition, error) {
	t.Helper()
	file := moduletest.Club
	for i := 0; i < len(edits); i += 2 {
		if strings.Count(file, edits[i]) != 1 {
			t.Fatalf("the file has %q %d times", edits[i], strings.Count(file, edits[i]))
		}
		file = strings.Replace(file, edits[i], edits[i+1], 1)
	}
	return module.Parse([]byte(file))
}

// WHAT A MODULE SAYS OF ITS SIGN-IN IS ALL THE ENGINE KNOWS of the vendor's: where a person
// is sent, which app asks, and what for.
func TestASignInIsRead(t *testing.T) {
	t.Parallel()
	d, err := club(t)
	if err != nil {
		t.Fatal(err)
	}
	k := d.SignIn()
	if k == nil || k.Name != "token" || k.Label != "Sign in to the club" || !k.Secret {
		t.Fatalf("a person signs in for %+v", k)
	}
	s := k.SignIn
	if got := []string{s.Authorize.String(), s.Token.String(), s.Revoke.String()}; !slices.Equal(got,
		[]string{"{company.url}/oauth/authorize", "{company.url}/oauth/token", "{company.url}/oauth/revoke"}) {
		t.Errorf("the vendor's addresses are %q", got)
	}
	if want := (module.SignInClient{ID: "company.client_id", Secret: "company.client_secret"}); s.Client != want {
		t.Errorf("it asks as %+v, want %+v", s.Client, want)
	}
	if len(s.Query) != 2 || s.Query[0].Name != "access_type" || s.Separator != " " || s.Optional {
		t.Errorf("it asks with %+v, scopes apart by %q, optional %v", s.Query, s.Separator, s.Optional)
	}
	if !strings.HasPrefix(s.Hint.String(), "As somebody") || !strings.HasPrefix(s.Refused.String(), "The club ends") {
		t.Errorf("it says %q, and %q when refused", s.Hint, s.Refused)
	}
	if !slices.ContainsFunc(s.ByHand, func(p vendortext.Part) bool { return p.URL == "https://club.example.com/apps" }) {
		t.Errorf("by hand it is ended at %+v", s.ByHand)
	}

	if d, err = club(t, "in: header", "in: form", scopesOfAll, scopesOfAll+"        separator: \",\"\n"); err != nil {
		t.Fatal(err)
	}
	if s := d.SignIn().SignIn; !s.Client.InForm || s.Separator != "," {
		t.Errorf("it asks as %+v, scopes apart by %q", s.Client, s.Separator)
	}
	// Its secret is one thing an app need not have.
	if d, err = club(t, `client: {id: "{company.client_id}", secret: "{company.client_secret}", in: header}`,
		`client: {id: "{company.client_id}"}`, "    client_secret: {kind: secret, label: Client secret}\n", ""); err != nil {
		t.Fatal(err)
	}
	if want := (module.SignInClient{ID: "company.client_id"}); d.SignIn().SignIn.Client != want {
		t.Errorf("without a secret it asks as %+v", d.SignIn().SignIn.Client)
	}
}

// scopesOfAll is what everybody's sign-in to the club asks for.
const scopesOfAll = "        scopes: [members.read]\n"

// A SIGN-IN THAT MAY BE LEFT OUT IS THE PROGRAM'S ALONE TO USE: it can do without, and a
// request of the file's would go out unsigned.
func TestASignInMayBeLeftToThePerson(t *testing.T) {
	t.Parallel()
	optional := []string{scopesOfAll, scopesOfAll + "        optional: true\n"}
	d, err := club(t, append(optional, `auth:
  company: {headers: {Authorization: "Bearer {company.token}"}}`, `program: {protocol: 1}
auth:
  company: {headers: {X-Key: "{company.client_secret}"}}
  person: {headers: {Authorization: "Bearer {company.token}"}}`, `    as: company
    get: "{company.url}/api/members"
    answer: {members: "members[].name"}
`, `    by: program
    writes: false
`)...)
	if err != nil {
		t.Fatal(err)
	}
	if !d.SignIn().SignIn.Optional {
		t.Error("a person has to sign in")
	}
	const want = "names {company.token}, which may have no value, where one is needed"
	if _, err := club(t, optional...); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("signing the file's own requests it says %v, and not %q", err, want)
	}
}

// EACH AGENT'S LEVEL ADDS WHAT IT NEEDS to what everybody's sign-in is asked for, once.
func TestASignInAsksForWhatTheLevelsNeed(t *testing.T) {
	t.Parallel()
	d, err := club(t, "label: Read}", "label: Read, scopes: [members.read, seats.read]}")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ levels, want []string }{
		{nil, []string{"members.read"}},
		{[]string{"read"}, []string{"members.read", "seats.read"}},
		{[]string{"invite", "read", "read"}, []string{"members.read", "seats.read", "invitations.write"}},
		{[]string{"invite", "gone"}, []string{"members.read", "invitations.write"}},
	} {
		if got := d.Scopes(c.levels); !slices.Equal(got, c.want) {
			t.Errorf("for agents at %q it asks for %q, want %q", c.levels, got, c.want)
		}
	}
	if none, err := module.Parse([]byte(moduletest.Desk)); err != nil || none.SignIn() != nil || none.Scopes([]string{"read"}) != nil {
		t.Errorf("a module that nobody signs in for asks for one: %v", err)
	}
}

// A PERSON MAY UNTICK WHAT IS ASKED FOR, and most servers then say what is left. One that
// says nothing granted it all, and none has to name back what only tells it who signed in.
func TestWhatWasNotGrantedIsTold(t *testing.T) {
	t.Parallel()
	asked := []string{"openid", "email", "members.read", "invitations.write", "offline_access"}
	for _, c := range []struct{ granted, want []string }{
		{nil, nil},
		{[]string{"members.read", "invitations.write", "more.than.asked"}, nil},
		{[]string{"members.read"}, []string{"invitations.write"}},
		{[]string{"email"}, []string{"members.read", "invitations.write"}},
	} {
		if got := module.Lacking(asked, c.granted); !slices.Equal(got, c.want) {
			t.Errorf("of %q granted it lacks %q, want %q", c.granted, got, c.want)
		}
	}
}

// A SIGN-IN THAT COULD NOT WORK IS FOUND AS THE FILE IS READ, and one that would send a
// person, or what they signed in for, where nobody agreed to.
func TestAWrongSignInIsRefused(t *testing.T) {
	t.Parallel()
	const (
		authorize = `authorize: "{company.url}/oauth/authorize"`
		exchange  = `token: "{company.url}/oauth/token"`
		client    = `client: {id: "{company.client_id}", secret: "{company.client_secret}", in: header}`
		label     = "      label: Sign in to the club\n      secret: true\n"
		uses      = `auth:
  company: {headers: {Authorization: "Bearer {company.token}"}}`
	)
	for name, c := range map[string]struct {
		edits []string
		want  string
	}{
		"no label":                 {[]string{label, "      secret: true\n"}, "is a credential with a button of its own"},
		"no secret":                {[]string{label, "      label: Sign in\n"}, "is a credential with a button of its own"},
		"made as well":             {[]string{label, label + "      make: token\n"}, "so nothing else brings it"},
		"brought as well":          {[]string{label, label + "      by: program\n"}, "so nothing else brings it"},
		"found as well":            {[]string{"keeps: {club: name}", "keeps: {token: name}"}, "is made, issued or signed in for already"},
		"two of them":              {[]string{"    club: {label: Club}\n", "    other: {label: Other, secret: true, sign_in: {authorize: \"{company.url}/a\", token: \"{company.url}/t\", client: {id: \"{company.client_id}\"}}}\n", "    keeps: {club: name}\n", ""}, "is a second one"},
		"an agent's":               {[]string{"agent:\n", "agent:\n  keeps: {own: {label: Own, secret: true, sign_in: {}}}\n"}, "is the company's: a person is sent there for an agent by a trip"},
		"no way in":                {[]string{authorize, "revoke_not: x"}, `is not a key of the format here`},
		"another host for it":      {[]string{authorize, "authorize: https://login.example.com/oauth"}, "sends somebody to login.example.com, which hosts does not list and no page is at"},
		"another host for a token": {[]string{exchange, "token: https://login.example.com/token"}, "goes to login.example.com, which hosts does not list"},
		"a query in the address":   {[]string{authorize, `authorize: "{company.url}/oauth?prompt=consent"`}, "has a query: write what the vendor wants there under query"},
		"a key of OAuth's":         {[]string{"access_type: offline", "state: offline"}, "is OAuth's own, which the engine writes"},
		"a secret in the query":    {[]string{"access_type: offline", `key: "{company.client_secret}"`}, "a secret, where one may not stand"},
		"a client in words":        {[]string{client, "client: {id: crewlet}"}, "is not the place of one setting"},
		"a client nobody types":    {[]string{client, `client: {id: "{company.club}"}`}, "is no setting of the kind text"},
		"an address for a client":  {[]string{client, `client: {id: "{company.url}"}`}, "is no setting of the kind text"},
		"a secret that is none":    {[]string{client, `client: {id: "{company.client_id}", secret: "{company.url}", in: form}`}, "is no setting of the kind secret"},
		"a secret for nowhere":     {[]string{"in: header", "in: query"}, `is "query": choose "header" or "form"`},
		"a secret and no place":    {[]string{", in: header", ""}, "needs secret and in together"},
		"two scopes in one":        {[]string{"[members.read]", "[members.read seats.read]"}, "is no one scope"},
		"two scopes by a comma":    {[]string{"[members.read]", `["members.read,seats.read"]`}, "is no one scope"},
		"a scope twice":            {[]string{"[members.read]", "[members.read, members.read]"}, "which is here already"},
		"too many scopes":          {[]string{"[members.read]", scopes(30, "a"), "[invitations.write]", scopes(21, "b")}, "asks for 51 scopes with those of the levels, and 50 is the most"},
		"another separator":        {[]string{"scopes: [members.read]\n", "scopes: [members.read]\n        separator: \";\"\n"}, `must be ",", and is left out for a space`},
		"nothing goes out with it": {[]string{uses, `auth:
  company: {headers: {Authorization: "Basic {company.client_secret}"}}`}, "is signed in for, and nothing goes out with it"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := club(t, c.edits...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("it says\n%v\nand not %q", err, c.want)
			}
		})
	}
}

// scopes is a list of n, each beginning with this.
func scopes(n int, begins string) string {
	var out []string
	for i := range n {
		out = append(out, begins+strings.Repeat("x", i+1))
	}
	return "[" + strings.Join(out, ", ") + "]"
}

// A PRODUCT MAY GO OUT WITH ITS MODULE'S SIGN-IN, or have one of its own as the app the
// company registered once. Its agents' levels add to its own alone, for that is the one
// its page asks a person for.
func TestAProductSignsInWithItsModule(t *testing.T) {
	t.Parallel()
	const at = "https://api.suite.example.com"
	registered := [][3]string{
		{"", "    key: {kind: secret, label: Key}\n", "    key: {kind: secret, label: Key}\n    client_id: {kind: text, label: Client ID}\n    client_secret: {kind: secret, label: Client secret}\n"},
	}
	signIn := func(place, scope string) string {
		return `{label: Sign in, secret: true, sign_in: {authorize: "` + at + `/authorize", token: "` + at + `/token", client: {id: "{` +
			place + `.client_id}", secret: "{` + place + `.client_secret}", in: form}, scopes: [` + scope + `]}}`
	}
	asCompany := [3]string{"suite_ads", "    get: https://ads.suite.example.com/v1/costs/{args.month}", "    as: company\n    get: https://ads.suite.example.com/v1/costs/{args.month}"}

	d, err := suite(t, append(registered,
		[3]string{"", "  keeps:\n", "  keeps:\n    person: " + signIn("company", "all.read") + "\n"},
		[3]string{"suite_ads", "auth:\n", "auth:\n  company: {headers: {Authorization: \"Bearer {base.person}\"}}\n"}, asCompany)...)
	if err != nil {
		t.Fatal(err)
	}
	ads := d.Product("suite_ads")
	if _, k := ads.Find("base.person"); k == nil || k.SignIn == nil || ads.SignIn() != nil || d.SignIn() == nil {
		t.Errorf("a product signs with %+v, and has its own %v", k, ads.SignIn())
	}

	own := append(registered,
		[3]string{"suite_ads", "hosts: [ads.suite.example.com]\n", "hosts: [ads.suite.example.com, api.suite.example.com]\ncompany: {keeps: {person: " + signIn("base", "ads.read") + "}}\n"},
		[3]string{"suite_ads", "auth:\n", "auth:\n  company: {headers: {Authorization: \"Bearer {company.person}\"}}\n"}, asCompany)
	if d, err = suite(t, own...); err != nil {
		t.Fatal(err)
	}
	want := module.SignInClient{ID: "base.client_id", Secret: "base.client_secret", InForm: true}
	if s := d.Product("suite_ads").SignIn(); s == nil || s.SignIn.Client != want || d.SignIn() != nil {
		t.Errorf("a product's own sign-in is %+v", s)
	}

	levels := [3]string{"suite_mail", "- {value: send, label: Send}", "- {value: send, label: Send, scopes: [mail.send]}"}
	const none = "products/suite_mail.yaml: line 24: agent.access.levels[1].scopes are asked for as somebody signs in, and nobody does here"
	if _, err = suite(t, append(own, levels)...); err == nil || !strings.Contains(err.Error(), none) {
		t.Errorf("a level that needs more of a sign-in nobody has says %v, and not %q", err, none)
	}
}
