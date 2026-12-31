package connection_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/setup"
)

const (
	clubsInstalled = "modules:\n  club: {source: ghcr.io/acme/crewlet-club, version: 1.0.0, digest: \"" + moduletest.Digest + "\"}\n"

	theClub = `integrations:
  club: {settings: {client_id: crewlet, client_secret: "${SECRET}"}}
  club_bar: {base: club}
  club_shop: {base: club}
`
	memberAda = "roles:\n  - {name: Ada, integrations: {club: {enabled: true, level: invite}}}\n"
)

var appsSecret = variables{"SECRET": "sh-1"}

// clubOf is the connection of that name of a company with the made-up club.
func clubOf(t *testing.T, name, definition, document string) *connection.Connection {
	t.Helper()
	c, err := config.ParseCompanyDocument([]byte("name: Acme\n" + clubsInstalled + document))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: definition}); err != nil {
		t.Fatal(err)
	}
	of, err := connection.Of(c, name)
	if err != nil {
		t.Fatal(err)
	}
	return of
}

// visit is a look at one of the club's connections. signed holds who signed in at each of
// them, by its name.
type visit struct {
	*connection.Connection
	pass   connection.Pass
	signed map[string]*call.SignIn
	fails  error // reading that
	asked  []string
	answer http.HandlerFunc
}

func visitTo(t *testing.T, name, definition, document string) *visit {
	t.Helper()
	v := &visit{Connection: clubOf(t, name, definition, document), signed: map[string]*call.SignIn{}, answer: answers(http.StatusOK, `{"name": "Acme"}`)}
	vendor := httpxtest.InProcess(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.asked = append(v.asked, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		v.answer(w, r)
	}))
	sends := func(c *connection.Connection, base *call.Caller) *call.Caller {
		sender, err := call.New(call.Options{Definition: c.Module, Connection: c.Name, Stored: c.Stored(appsSecret.read), Base: base, HTTP: vendor,
			SignIn: func(ctx context.Context) (*call.SignIn, error) { return v.at(ctx, c.Name) }})
		if err != nil {
			t.Fatal(err)
		}
		return sender
	}
	var base *call.Caller
	if v.Base != nil {
		base = sends(v.Base, nil)
	}
	v.pass = connection.Pass{
		Read: appsSecret.read, Sender: sends(v.Connection, base), Seal: &kept{values: variables{}},
		PublicURL: "https://crewlet.example.com", PublicURLKey: "server.public_url", Now: time.Now().UTC(),
	}
	return v
}

// at is who signed in at the connection of that name ([connection.SignedIn]).
func (v *visit) at(_ context.Context, name string) (*call.SignIn, error) {
	return v.signed[name], v.fails
}

// found is what a look says, and what it asked the vendor meanwhile.
func (v *visit) found(t *testing.T) []integration.Finding {
	t.Helper()
	v.asked = nil
	findings, err := v.Converge(t.Context(), v.pass)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if f.Title == "" || f.Detail == "" || f.Remedy == "" || strings.HasSuffix(f.Remedy, ".") || strings.HasSuffix(f.Detail, ".") {
			t.Errorf("a finding says %+v", f)
		}
	}
	return findings
}

// somebody signed in as the club has it, with these scopes.
func somebody(scopes ...string) *call.SignIn {
	return &call.SignIn{ID: "first", Scopes: scopes, Token: func(context.Context) (string, error) { return "t-1", nil }}
}

func overFor(why call.Over, ends time.Time) *call.SignIn {
	in := somebody()
	in.Over, in.Ends = &why, ends
	return in
}

// titles is each finding's kind, what it is about and its title.
func titles(found []integration.Finding) []string {
	var out []string
	for _, f := range found {
		out = append(out, string(f.Kind)+" "+f.Subject+": "+f.Title)
	}
	return out
}

// NOTHING WORKS UNTIL SOMEBODY SIGNED IN, SO NOTHING IS ASKED BEFORE. What the vendor or the
// setup did to a sign-in since then is one finding with one thing to do about it.
func TestALookSaysHowTheSignInStands(t *testing.T) {
	t.Parallel()
	const at = "integrations.club.token: "
	soon := time.Now().UTC().AddDate(0, 0, 5)
	for name, c := range map[string]struct {
		in     *call.SignIn
		answer http.HandlerFunc
		want   []string
		detail string
		remedy string
		asked  int
	}{
		"nobody": {want: []string{"credential_missing " + at + "Nobody is signed in"},
			detail: "Acme Club does not work until somebody signs in there for the company", remedy: "Sign in"},
		"one that stands": {in: somebody("members.read", "invitations.write"), asked: 1},
		"another app since": {in: overFor(call.Over{Changed: true}, time.Time{}), want: []string{"credential_rejected " + at + "Sign-in out of date"},
			remedy: "Sign in again"},
		"the vendor ended it": {in: overFor(call.Over{Says: "revoked by its owner."}, time.Time{}), want: []string{"credential_rejected " + at + "Sign-in refused"},
			detail: "Acme Club does not take the company's sign-in any more. It said: revoked by its owner",
			remedy: "Sign in again. The club ends every sign-in when its owner leaves"},
		"it came to its end": {in: overFor(call.Over{}, time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)), want: []string{"credential_rejected " + at + "Sign-in ended"},
			detail: "The company's sign-in at Acme Club came to its end on 2026-03-01", remedy: "Sign in again"},
		"too little allowed": {in: somebody("members.read"), want: []string{"grant_short " + at + "Sign-in allows too little"},
			detail: "The company's sign-in at Acme Club lacks 1 permission that the module or a level of its agents needs", asked: 1},
		"too little allowed, so they may not": {in: somebody("members.read"), answer: answers(http.StatusForbidden, `{"error": "Owners only."}`),
			want: []string{"grant_short " + at + "Sign-in allows too little"}, remedy: "Sign in again and allow all that is asked for", asked: 1},
		"it ends soon": {in: &call.SignIn{ID: "first", Scopes: []string{"members.read", "invitations.write"}, Ends: soon,
			Token: func(context.Context) (string, error) { return "t-1", nil }},
			want: []string{"credential_expiring " + at + "Sign-in ends soon"}, remedy: "Sign in again", asked: 1},
		"the vendor says no to it": {in: somebody("members.read", "invitations.write"), answer: answers(http.StatusUnauthorized, `{"error": "Who?"}`),
			want: []string{"credential_rejected " + at + "Sign-in refused"}, detail: "Acme Club does not take the company's sign-in any more. It said: Who?", asked: 1},
		"they may not": {in: somebody("members.read", "invitations.write"), answer: answers(http.StatusForbidden, `{"error": "Owners only."}`),
			want:   []string{"credential_rejected " + at + "Sign-in may not do this"},
			remedy: "Sign in as somebody who may, and allow all that is asked for", asked: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := visitTo(t, "club", moduletest.Clubs(), theClub+memberAda)
			v.signed["club"] = c.in
			if c.answer != nil {
				v.answer = c.answer
			}
			found := v.found(t)
			if got := titles(found); !slices.Equal(got, c.want) || len(v.asked) != c.asked {
				t.Fatalf("it says %q after %q, want %q", got, v.asked, c.want)
			}
			if len(found) == 0 {
				return
			}
			if c.detail != "" && found[0].Detail != c.detail || c.remedy != "" && found[0].Remedy != c.remedy {
				t.Errorf("it says %q: %q, want %q: %q", found[0].Detail, found[0].Remedy, c.detail, c.remedy)
			}
			switch name {
			case "too little allowed":
				if !slices.Equal(found[0].Subjects, []string{"invitations.write"}) {
					t.Errorf("it lacks %q", found[0].Subjects)
				}
			case "it ends soon":
				if !found[0].ExpiresAt.Equal(soon) || !strings.Contains(found[0].Detail, soon.Format(time.DateOnly)) {
					t.Errorf("it ends %s: %q", found[0].ExpiresAt, found[0].Detail)
				}
			}
		})
	}
}

// THAT A SIGN-IN IS OVER IS THE ENGINE'S TO SAY, for every module and from the first look: a
// program whose requests were all refused has only a guess at why. One whose token ran out is
// not asked at all, and one that the vendor took back before its time is found out by asking.
// Where the vendor gave no answer nothing is known of the sign-in, so the program's word stands.
//
// Mutation: ask the program before a token, or take its word for a sign-in that is over.
func TestAProgramNeverSaysThatTheSignInIsOver(t *testing.T) {
	t.Parallel()
	const refused = "credential_rejected integrations.club.token: Sign-in refused"
	over := &call.Over{Says: "revoked by its owner"}
	for name, c := range map[string]struct {
		before, after error // of asking for a token, until the program was asked and from then on
		want          string
		asked         int
	}{
		"its token ran out, and there is no other": {before: over, after: over, want: refused},
		"it was taken back meanwhile":              {after: over, want: refused, asked: 1},
		"the vendor gave no answer": {before: errors.New("502"), after: errors.New("502"),
			want: "credential_rejected integrations.club: Setup refused", asked: 1},
		"it stands": {want: "credential_rejected integrations.club: Setup refused", asked: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := visitTo(t, "club", strings.Replace(optionalClub(t, false), "        optional: true\n", "", 1), theClub+memberAda)
			asked := 0
			program := asktest.Program{"company": func(context.Context, asktest.Question) (any, error) {
				asked++
				return map[string]any{"refused": map[string]string{"said": "The club does not know this agent."}}, nil
			}}
			var err error
			if v.pass.Asker, err = askerOf(program, v.Connection, v.pass.Sender, v.Stored(appsSecret.read)); err != nil {
				t.Fatal(err)
			}
			in := somebody("members.read", "invitations.write")
			in.Token = func(context.Context) (string, error) {
				if asked == 0 {
					return "t-1", c.before
				}
				return "t-1", c.after
			}
			v.signed["club"] = in
			if got := titles(v.found(t)); !slices.Equal(got, []string{c.want}) || asked != c.asked {
				t.Errorf("it says %q after asking the program %d times, want %q after %d", got, asked, c.want, c.asked)
			}
		})
	}
}

// AN END THAT THE CHECK TELLS OF IS THE SIGN-IN'S TOO: the finding leads to the form's own
// button, and asks nobody for a key.
func TestACheckThatSaysASignInEndsLeadsToIt(t *testing.T) {
	t.Parallel()
	const asks = "    get: \"{company.url}/api/club\"\n"
	v := visitTo(t, "club", strings.Replace(moduletest.Clubs(), asks, asks+"    expires: ends_at\n", 1), theClub+memberAda)
	v.signed["club"] = somebody("members.read", "invitations.write")
	v.answer = answers(http.StatusOK, `{"name": "Acme", "ends_at": "`+time.Now().UTC().AddDate(0, 0, 5).Format(time.RFC3339)+`"}`)
	found := v.found(t)
	if got := titles(found); !slices.Equal(got, []string{"credential_expiring integrations.club.token: Credential expires soon"}) || found[0].Remedy != "Sign in again" {
		t.Errorf("it says %+v", found)
	}
}

// A SIGN-IN THAT CANNOT BE READ IS NEITHER THERE NOR MISSING, so the look has no answer
// rather than a wrong one.
func TestASignInThatCannotBeReadIsNoFinding(t *testing.T) {
	t.Parallel()
	away := errors.New("the store is away")
	for _, name := range []string{"club", "club_bar", "club_shop"} {
		v := visitTo(t, name, moduletest.Clubs(), theClub)
		v.fails = away
		if found, err := v.Converge(t.Context(), v.pass); !errors.Is(err, away) || len(found) != 0 || len(v.asked) != 0 {
			t.Errorf("at %s a look says %+v and %v after %q", name, found, err, v.asked)
		}
	}
}

// optionalClub is the club with a program that does without anybody signed in, and whose
// client secret signs what goes out as the company where signs.
func optionalClub(t *testing.T, signs bool) string {
	t.Helper()
	company := "\n  company: {headers: {X-App: \"{company.client_id}\"}}"
	if signs {
		company = "\n  company: {headers: {X-App: \"{company.client_secret}\"}}"
	}
	file := moduletest.Club
	for _, edit := range [][2]string{
		{"\nhosts:", "\nprogram: {protocol: 1}\nhosts:"},
		{"        scopes: [members.read]\n", "        scopes: [members.read]\n        optional: true\n"},
		{"{label: Club}", "{label: Club, by: program}"},
		{"  check:\n    get: \"{company.url}/api/club\"\n    keeps: {club: name}\n", "  check: {by: program}\n"},
		{"\n  company: {headers: {Authorization: \"Bearer {company.token}\"}}",
			company + "\n  person: {headers: {Authorization: \"Bearer {company.token}\"}}"},
	} {
		if strings.Count(file, edit[0]) != 1 {
			t.Fatalf("the club has %q %d times", edit[0], strings.Count(file, edit[0]))
		}
		file = strings.Replace(file, edit[0], edit[1], 1)
	}
	return file
}

// ONE THAT SOME OF IT WORKS WITHOUT is nobody's to do where nobody did, and the rest is
// looked at all the same where it is over.
func TestAnOptionalSignInHoldsNothingBack(t *testing.T) {
	t.Parallel()
	v := visitTo(t, "club", optionalClub(t, true), theClub+memberAda)
	told := &toldOf{}
	var err error
	if v.pass.Asker, err = askerOf(told.program(), v.Connection, v.pass.Sender, v.Stored(appsSecret.read)); err != nil {
		t.Fatal(err)
	}
	if found := v.found(t); len(found) != 0 {
		t.Errorf("without anybody it says %+v", found)
	}
	v.signed["club"] = overFor(call.Over{Says: "gone"}, time.Time{})
	if got := titles(v.found(t)); !slices.Equal(got, []string{"credential_rejected integrations.club.token: Sign-in refused"}) {
		t.Errorf("with one that is over it says %q", got)
	}
	v.signed["club"] = somebody("members.read", "invitations.write")
	if found := v.found(t); len(found) != 0 {
		t.Errorf("with somebody it says %+v", found)
	}
	if want := []any{nil, nil, true}; !reflect.DeepEqual(told.token, want) {
		t.Errorf("the program was told of the sign-in %v, want %v", told.token, want)
	}
}

// toldOf is what the club's program was told of who signed in, each time it was asked.
type toldOf struct{ token []any }

func (o *toldOf) program() asktest.Program {
	return asktest.Program{"company": func(_ context.Context, q asktest.Question) (any, error) {
		var of struct{ Company map[string]any }
		if err := q.Into(&of); err != nil {
			return nil, err
		}
		o.token = append(o.token, of.Company["token"])
		return map[string]any{"keep": map[string]string{"club": "Acme"}}, nil
	}}
}

// WHAT IS LEFT TO DO AT THE CLUB IS SAID THERE: at its products there is one place to go to,
// whoever has to sign in, and nothing is asked of the vendor meanwhile.
func TestAProductPointsAtItsBasesSignIn(t *testing.T) {
	t.Parallel()
	const unfinished = "credential_missing integrations.club: Setup of Acme Club is not finished"
	stands := somebody("members.read", "invitations.write")
	gone := overFor(call.Over{Says: "gone"}, time.Time{})
	for name, c := range map[string]struct {
		at     string
		signed map[string]*call.SignIn
		want   []string
		asked  int
	}{
		"nobody at the club":         {at: "club_bar", want: []string{unfinished}},
		"nobody there, for the shop": {at: "club_shop", want: []string{unfinished}},
		"somebody there":             {at: "club_bar", signed: map[string]*call.SignIn{"club": stands}, asked: 1},
		"that one is over": {at: "club_bar", signed: map[string]*call.SignIn{"club": gone},
			want: []string{"credential_rejected integrations.club: Crewlet can't sign in to Acme Club"}},
		"nobody at the shop": {at: "club_shop", signed: map[string]*call.SignIn{"club": stands},
			want: []string{"credential_missing integrations.club_shop.session: Nobody is signed in"}},
		"the shop does without the club's": {at: "club_shop", signed: map[string]*call.SignIn{"club": gone, "club_shop": somebody("orders.read", "stock.read")}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := visitTo(t, c.at, moduletest.Clubs(), theClub)
			v.signed = c.signed
			if got := titles(v.found(t)); !slices.Equal(got, c.want) || len(v.asked) != c.asked {
				t.Errorf("it says %q after %q, want %q", got, v.asked, c.want)
			}
		})
	}
}

// NOBODY CAN SIGN IN BEFORE THE APP THEY DO IT AS IS THERE. Whoever looks at the connection
// or opens its form is told every part of it that is missing, by the form's own names for
// them, and is sent to the page that asks for them.
func TestASignInSaysWhatItWaitsFor(t *testing.T) {
	t.Parallel()
	optional := strings.NewReplacer("label: Client ID}", "label: Client ID, optional: true}",
		"label: Client secret}", "label: Client secret, optional: true}").Replace(moduletest.Clubs())
	clubWith := func(settings string) string {
		return strings.Replace(theClub, "{client_id: crewlet, client_secret: \"${SECRET}\"}", settings, 1)
	}
	const both, idAlone, secretAlone = "{}", "{client_id: crewlet}", `{client_secret: "${SECRET}"}`
	for name, c := range map[string]struct{ at, club, field, subject, before string }{
		"at the club, both":              {"club", both, "token", "integrations.club.token", "Fill in Client ID and Client secret and save them first"},
		"at the club, the secret":        {"club", idAlone, "token", "integrations.club.token", "Fill in Client secret and save it first"},
		"at its shop, both":              {"club_shop", both, "session", "integrations.club", "Give the Client ID and the Client secret on Acme Club's page first"},
		"at its shop, the ID":            {"club_shop", secretAlone, "session", "integrations.club", "Give the Client ID on Acme Club's page first"},
		"at its shop, an unset variable": {"club_shop", `{client_id: crewlet, client_secret: "${NOBODY_SET}"}`, "session", "integrations.club", "Give the Client secret on Acme Club's page first"},
		"at its shop, neither":           {"club_shop", `{client_id: crewlet, client_secret: "${SECRET}"}`, "session", "integrations.club_shop.session", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := visitTo(t, c.at, optional, clubWith(c.club))
			if c.at != "club" {
				v.signed["club"] = somebody("members.read", "invitations.write")
			}
			found := v.found(t)
			remedy := c.before
			if remedy == "" {
				remedy = "Sign in"
			}
			if len(found) != 1 || found[0].Title != "Nobody is signed in" || found[0].Subject != c.subject || found[0].Remedy != remedy {
				t.Errorf("a look says %+v, want %q about %s", found, remedy, c.subject)
			}
			for _, read := range []connection.Lookup{appsSecret.read, nil} {
				before := c.before
				if read == nil {
					before = "" // whoever can't tell whether a variable is set says nothing of it
				}
				at := slices.IndexFunc(v.Requirements("", read), func(r setup.Requirement) bool { return r.Field == c.field })
				if at < 0 {
					t.Fatal("the form has no sign-in")
				}
				if said := v.Requirements("", read)[at].Before; said != before {
					t.Errorf("its form says %q, want %q", said, before)
				}
			}
		})
	}
}

// THE SIGN-IN ASKS AS THE SETUP IS NOW: at the company's own address, as its app, and for
// what the levels of the agents that are on need.
func TestASignInIsMadeOfTheSetup(t *testing.T) {
	t.Parallel()
	own := strings.Replace(theClub, "client_id: crewlet", "url: \"${AT}\", client_id: crewlet", 1)
	read := variables{"SECRET": "sh-1", "AT": "https://club.acme.example/eu/"}.read
	in, err := clubOf(t, "club", moduletest.Clubs(), own+memberAda).SignIn(read)
	if err != nil {
		t.Fatal(err)
	}
	if want := (&connection.SignIn{
		Name: "token", Label: "Sign in to the club",
		Authorize: "https://club.acme.example/eu/oauth/authorize", Token: "https://club.acme.example/eu/oauth/token",
		Revoke: "https://club.acme.example/eu/oauth/revoke",
		Query:  url.Values{"access_type": {"offline"}, "club": {"https://club.acme.example/eu/"}}, Given: true,
		ClientID: "crewlet", ClientSecret: "sh-1", Scopes: []string{"members.read", "invitations.write"}, Separator: " ",
	}); !reflect.DeepEqual(in, want) {
		t.Errorf("a person signs in with\n%+v, want\n%+v", in, want)
	}

	off := strings.Replace(memberAda, "enabled: true", "enabled: false", 1)
	if in, err = clubOf(t, "club", moduletest.Clubs(), theClub+off).SignIn(appsSecret.read); err != nil || !slices.Equal(in.Scopes, []string{"members.read"}) {
		t.Errorf("for an agent that is off it asks for %+v (%v)", in, err)
	}
	// A PRODUCT'S OWN SIGN-IN IS AS ITS BASE'S APP.
	if in, err = clubOf(t, "club_shop", moduletest.Clubs(), theClub).SignIn(appsSecret.read); err != nil {
		t.Fatal(err)
	}
	if in.Name != "session" || in.Token != "https://club.example.com/oauth/token" || in.Revoke != "" || in.ClientID != "crewlet" ||
		in.ClientSecret != "sh-1" || !in.InForm || in.Given || in.Separator != "," || !slices.Equal(in.Scopes, []string{"orders.read", "stock.read"}) {
		t.Errorf("at the shop a person signs in with %+v", in)
	}
	// ONLY AN ADDRESS OF THE COMPANY'S OWN may be one that the internet does not reach.
	if in, err = clubOf(t, "club_shop", moduletest.Clubs(), own).SignIn(read); err != nil || !in.Given {
		t.Errorf("at the company's own address a person signs in at the shop with %+v (%v)", in, err)
	}
	elsewhere := strings.NewReplacer("category: sales\nhosts: [\"{base.url}\"]", "category: sales\nhosts: [\"{base.url}\", shop.example.com]",
		"{base.url}/oauth/", "https://shop.example.com/oauth/").Replace(moduletest.Clubs())
	if in, err = clubOf(t, "club_shop", elsewhere, theClub).SignIn(appsSecret.read); err != nil {
		t.Fatal(err)
	}
	if in.Token != "https://shop.example.com/oauth/token" || in.Given {
		t.Errorf("at an address that the module names a person signs in with %+v", in)
	}
	if in, err = clubOf(t, "club_bar", moduletest.Clubs(), theClub).SignIn(appsSecret.read); in != nil || err != nil {
		t.Errorf("at the bar nobody signs in, and it says %+v (%v)", in, err)
	}
	_, err = clubOf(t, "club", moduletest.Clubs(), theClub).SignIn(variables{}.read)
	if missing, ok := errors.AsType[*module.Missing](err); !ok || missing.Place != "company.client_secret" {
		t.Errorf("without its secret it says %v", err)
	}
}

// THE FORM SAYS WHERE THE VENDOR SENDS PEOPLE BACK TO before it asks for the app that has to
// know it, and has the button last: nobody can sign in with what is not saved yet.
func TestTheFormOfASignIn(t *testing.T) {
	t.Parallel()
	c := clubOf(t, "club", moduletest.Clubs(), theClub)
	reqs := c.Requirements("", appsSecret.read)
	var fields []string
	for _, r := range reqs {
		fields = append(fields, r.Field)
		if r.Checkable {
			t.Errorf("%s has a Test, which nothing can answer before somebody signed in", r.Field)
		}
	}
	if want := []string{connection.ModuleField, "url", connection.RedirectField, "client_id", "client_secret", "token"}; !slices.Equal(fields, want) &&
		!slices.Equal(fields, want[1:]) {
		t.Fatalf("the form asks for %q, want %q", fields, want)
	}
	by := map[string]setup.Requirement{}
	for _, r := range reqs {
		by[r.Field] = r
	}
	if r := by["token"]; r.Kind != setup.KindConsent || r.Label != "Sign in to the club" || !r.Required || !r.Connect || r.Blocks != "" ||
		r.Hint.String() != "As somebody who may invite members." {
		t.Errorf("its button is %+v", r)
	}
	if r := by[connection.RedirectField]; r.Kind != setup.KindRedirect || !r.Connect || r.Required ||
		r.Hint.String() != "Add it to the OAuth client that you make at Acme Club." {
		t.Errorf("where people come back to is %+v", r)
	}
	if r := by["client_secret"]; r.CheckNote != "Signing in proves it." {
		t.Errorf("the app's secret says %q", r.CheckNote)
	}

	// An app that a product alone signs in as says the same, and the product has its button.
	alone := strings.NewReplacer("{base.token}", "{base.key}", "    client_secret: {kind: secret, label: Client secret}\n",
		"    client_secret: {kind: secret, label: Client secret}\n    key: {kind: secret, label: Key}\n", "{company.token}", "{company.key}").Replace(moduletest.Clubs())
	from, to := strings.Index(alone, "    token:\n"), strings.Index(alone, "  check:\n")
	if from < 0 || to < from {
		t.Fatal("the club has another shape")
	}
	alone = strings.Replace(alone[:from]+alone[to:], ", scopes: [invitations.write]", "", 1)
	fields = nil
	for _, r := range clubOf(t, "club", alone, theClub).Requirements("", appsSecret.read) {
		fields = append(fields, r.Field)
	}
	if !slices.Contains(fields, connection.RedirectField) || slices.Contains(fields, "token") {
		t.Errorf("where a product alone signs in, the club's form asks for %q", fields)
	}
	fields = nil
	for _, r := range clubOf(t, "club_shop", alone, theClub).Requirements("", appsSecret.read) {
		fields = append(fields, r.Field)
	}
	if !slices.Contains(fields, "session") || slices.Contains(fields, connection.RedirectField) {
		t.Errorf("the shop's form asks for %q", fields)
	}
}

// A PROGRAM'S CHECK PROVES WHAT IT CAN SIGN WITH, which the app's own secret is only where the
// file says so.
func TestASecretOfTheAppHasATestOnlyWhereSomethingIsSignedWithIt(t *testing.T) {
	t.Parallel()
	for _, signs := range []bool{true, false} {
		for _, r := range clubOf(t, "club", optionalClub(t, signs), theClub).Requirements("", appsSecret.read) {
			switch r.Field {
			case "client_secret":
				if r.Checkable != signs || (r.CheckNote == "Signing in proves it.") == signs {
					t.Errorf("signing %v, the app's secret has a Test: %v, and says %q", signs, r.Checkable, r.CheckNote)
				}
			case "token":
				if r.Required || r.Connect {
					t.Errorf("a sign-in that may be left out is %+v", r)
				}
			}
		}
	}
}

// WHAT THE VENDOR GAVE THE COMPANY IS NEVER SENT TO WHAT SOMEBODY JUST TYPED, which may be
// another address or app. What is typed at a product is tried as its base stands.
func TestATestGoesOutWithTheBasesSignInAlone(t *testing.T) {
	t.Parallel()
	var asked []string
	by := connection.Means{SignedIn: func(_ context.Context, name string) (*call.SignIn, error) {
		asked = append(asked, name)
		return somebody("members.read"), nil
	}}
	told := &toldOf{}
	by.Asker = func(c *connection.Connection, sender *call.Caller, stored connection.Stored) (*ask.Asker, error) {
		return askerOf(told.program(), c, sender, stored)
	}
	alone := theClub[:strings.Index(theClub, "  club_bar")]
	typed := map[string]string{"client_id": "crewlet", "client_secret": "typed"}
	verdict, err := clubOf(t, "club", optionalClub(t, true), alone).Probe("", appsSecret.read, by)(t.Context(), setup.Check{
		Field: "client_secret", Value: func(name string) string { return typed[name] },
	})
	if err != nil || verdict.Outcome != setup.VerifyUnchecked || !reflect.DeepEqual(told.token, []any{nil}) || len(asked) != 0 {
		t.Errorf("the Test says %s (%v), its program was told of the sign-in %v, and it asked who signed in at %q",
			shown(verdict), err, told.token, asked)
	}

	var sent string
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = r.URL.Path + " " + r.Header.Get("Authorization")
		fmt.Fprint(w, `{}`)
	}))
	defer vendor.Close()
	till := strings.Replace(moduletest.Clubs(), "  check:\n    get: \"{base.url}/api/bar\"\n",
		"  settings: {till: {kind: text, label: Till}}\n  check: {get: \"{base.url}/api/bar/{company.till}\"}\n", 1)
	at := strings.NewReplacer("client_id: crewlet", "url: \""+vendor.URL+"\", client_id: crewlet", "{base: club}", "{base: club, settings: {till: one}}").
		Replace(theClub[:strings.Index(theClub, "  club_shop")])
	bar := clubOf(t, "club_bar", till, at)
	try := func() (setup.Verdict, error) {
		return bar.Probe("", appsSecret.read, by)(t.Context(), setup.Check{Field: "till", Value: func(string) string { return "two" }})
	}
	if verdict, err = try(); err != nil || verdict.Outcome != setup.VerifyWorks || sent != "/api/bar/two Bearer t-1" || !slices.Equal(asked, []string{"club"}) {
		t.Errorf("at the bar the Test says %s (%v) after %q, and asked who signed in at %q", shown(verdict), err, sent, asked)
	}
	by.SignedIn = func(context.Context, string) (*call.SignIn, error) {
		return overFor(call.Over{Says: "gone"}, time.Time{}), nil
	}
	if _, err = try(); err == nil || err.Error() != "Crewlet can't sign in to Acme Club just now. Check its setup first." {
		t.Errorf("with one that is over the Test says %v", err)
	}
}
