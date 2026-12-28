package module

import (
	"slices"
	"strings"
	"unicode"

	"github.com/crewlet/crewlet/internal/vendortext"
)

// SignIn is how a person signs in at the vendor for the company, with OAuth 2's
// authorization code and PKCE. The file says where the vendor has it and what to ask for,
// and the engine does the rest as it does for every vendor: it sends the person there,
// keeps what comes back, renews it and ends it (ADR-0178).
type SignIn struct {
	// Hint says who signs in, beside the button.
	Hint vendortext.Text

	// Authorize is where they do, and Query what the vendor is told there beside what
	// OAuth has.
	Authorize Template
	Query     []Field

	// Token is where the code is exchanged and what it gave is renewed. Revoke is where
	// that is ended, if the vendor has such a place (RFC 7009).
	Token, Revoke Template

	Client SignInClient

	// Scopes are what is asked for whatever the agents may do ([Level.Scopes]), and
	// Separator what stands between two of them.
	Scopes    []string
	Separator string

	// Optional says that the module does some of its work without.
	Optional bool

	// Refused is what else is said where the vendor no longer takes it, and ByHand how a
	// person ends it there.
	Refused, ByHand vendortext.Text
}

// SignInClient is the app that the company registered at the vendor for this.
type SignInClient struct {
	// ID and Secret are the places of the settings that hold them. Secret is empty for
	// an app that has none.
	ID, Secret string

	// InForm sends the two among the form's fields, and not in a header.
	InForm bool
}

// SignInHeader and SignInForm are where a vendor wants the client's secret.
const (
	SignInHeader = "header"
	SignInForm   = "form"
)

const (
	// maxScopes is how many scopes a file has in all, and maxScope how long one is: what
	// the record of a sign-in holds (internal/coord).
	maxScopes = 50
	maxScope  = 250
)

// oauthsOwn are the parameters that the engine writes at the vendor's page itself.
var oauthsOwn = []string{"response_type", "client_id", "redirect_uri", "state", "scope", "code_challenge",
	"code_challenge_method", "resource"}

// openIDs are the scopes OpenID Connect has. A server that grants one often does not name
// it back, since it decides what is told about the person and nothing that may be done.
var openIDs = []string{"openid", "profile", "email", "address", "phone", "offline_access"}

// SignIn is the company's value that a person signs in for, nil for a module without one.
func (d *Definition) SignIn() *Keep {
	if i := slices.IndexFunc(d.Company.Keeps, func(k Keep) bool { return k.SignIn != nil }); i >= 0 {
		return &d.Company.Keeps[i]
	}
	return nil
}

// Scopes are what a sign-in asks for, so that agents can have these levels. Each is there
// once.
func (d *Definition) Scopes(levels []string) []string {
	k := d.SignIn()
	if k == nil {
		return nil
	}
	out := slices.Clone(k.SignIn.Scopes)
	for _, l := range d.Levels() {
		if slices.Contains(levels, l.Value) {
			out = append(out, l.Scopes...)
		}
	}
	return onlyOnce(out)
}

func onlyOnce(all []string) []string {
	var out []string
	for _, s := range all {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// Lacking is what was asked for and not granted. AN ANSWER THAT NAMES NOTHING granted it
// all (RFC 6749, 5.1), and one that leaves out what is only told about the person is no no.
func Lacking(asked, granted []string) []string {
	if len(granted) == 0 {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(asked), func(s string) bool {
		return slices.Contains(granted, s) || slices.Contains(openIDs, s)
	})
}

// signing is a sign-in as the file has it, held until the hosts and settings are known.
type signing struct {
	at     at
	signIn *SignIn
	client at
}

func (a at) signIn() *SignIn {
	s := &SignIn{Separator: " "}
	held := signing{at: a, signIn: s}
	open := spot{half: companyHalf}
	goes := func(v at, person bool) Template {
		t := v.address(open)
		a.r.outgoing = append(a.r.outgoing, outgoing{at: v, half: companyHalf, as: Nobody, host: hostOf(t), person: person})
		return t
	}
	a.object(keys{
		"hint": func(v at) { s.Hint = v.words(maxHint, companyHalf) },
		"authorize": func(v at) {
			s.Authorize = goes(v, true)
			if strings.Contains(s.Authorize.String(), "?") {
				v.fail("has a query: write what the vendor wants there under query")
			}
		},
		"query": func(v at) {
			for _, p := range v.pairs() {
				if slices.Contains(oauthsOwn, p.key) {
					p.name.fail("is OAuth's own, which the engine writes")
				}
			}
			s.Query = v.fields(open)
		},
		"token":  func(v at) { s.Token = goes(v, false) },
		"revoke": func(v at) { s.Revoke = goes(v, false) },
		"client": func(v at) { held.client, s.Client = v, v.signInClient() },
		"scopes": func(v at) { s.Scopes = v.scopes() },
		"separator": func(v at) {
			if s.Separator, _ = v.scalar(); s.Separator != "," {
				v.fail(`must be ",", and is left out for a space`)
			}
		},
		"optional": func(v at) { s.Optional = v.flag() },
		"refused":  func(v at) { s.Refused = v.words(maxMore, noHalf) },
		"by_hand":  func(v at) { s.ByHand = v.words(maxMore, noHalf) },
	}, "authorize", "token", "client")
	a.r.signings = append(a.r.signings, held)
	return s
}

func (a at) signInClient() SignInClient {
	var c SignInClient
	var in string
	one := func(v at, secrets bool) string {
		t := v.template(maxLabel, spot{half: companyHalf, optional: true, secrets: secrets})
		place, only := t.Only()
		if !only && !t.IsZero() {
			v.fail("is not the place of one setting: write that alone, such as {company.client_id}")
		}
		return place
	}
	a.object(keys{
		"id":     func(v at) { c.ID = one(v, false) },
		"secret": func(v at) { c.Secret = one(v, true) },
		"in":     func(v at) { in = oneOf(v, []string{SignInHeader, SignInForm}) },
	}, "id")
	if c.InForm = in == SignInForm; (in == "") != (c.Secret == "") {
		a.fail("needs secret and in together: in says where the vendor wants the secret, %s or %s", SignInHeader, SignInForm)
	}
	return c
}

func (a at) scopes() []string {
	var out []string
	a.list(maxScopes, func(v at) {
		switch s := v.phrase(maxScope); {
		case strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == ',' }):
			v.fail("is no one scope: write each on its own")
		case slices.Contains(out, s):
			v.fail("is %q, which is here already", s)
		default:
			out = append(out, s)
		}
	})
	return out
}

// settleSignIn holds a module to one sign-in, and that to settings a person can fill in.
func (r *reader) settleSignIn(d *Definition) {
	if len(r.signings) == 0 {
		for _, v := range r.levelScopes {
			v.fail("are asked for as somebody signs in, and nobody does here: give a value under company.keeps a sign_in")
		}
		return
	}
	for i, s := range r.signings {
		if i > 0 {
			s.at.fail("is a second one, and a person signs in once for a connection")
		}
		for _, c := range []struct {
			place string
			kind  SettingKind
		}{{s.signIn.Client.ID, SettingText}, {s.signIn.Client.Secret, SettingSecret}} {
			if set, keep := d.Find(c.place); keep != nil || set != nil && set.Kind != c.kind {
				s.client.fail("names {%s}, which is no setting of the kind %s: a person fills it in from the app they "+
					"registered", c.place, c.kind)
			}
		}
	}
	var levels []string
	for _, l := range d.Levels() {
		levels = append(levels, l.Value)
	}
	if n := len(d.Scopes(levels)); n > maxScopes {
		r.signings[0].at.fail("asks for %d scopes with those of the levels, and %d is the most", n, maxScopes)
	}
}
