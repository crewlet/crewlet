package call

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/crewlet/crewlet/internal/es256"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/plainjson"
)

const (
	userAgent = "crewlet-engine"

	// leastSecret is the shortest value taken out of an answer. Every
	// vendor's keys are longer, and a shorter one stands inside plain words.
	leastSecret = 6

	// backdate is how far a token's time of issue is set back, so a machine
	// whose clock is a little fast does not sign tokens from the future.
	backdate = time.Minute
)

// prepared is a request filled and signed, ready to go out.
type prepared struct {
	method string
	to     *url.URL
	header http.Header
	body   []byte

	// shown is the address as a person may read it, and quiet what whoever wrote the
	// request keeps out of that ([Passed.Quiet]).
	shown string
	quiet func(address string) string

	// bound says that what signs it is good for its one address ([module.Auth.Bound]).
	bound bool

	// given says that a person of the company gave the address, where the
	// definition names every other one.
	given bool

	writes  bool
	account string
	spends  string // [For.spends]

	// timed says that what signs it holds this server's time, which its vendor compares
	// with its own ([Caller.compare]).
	timed bool

	// ofBase says that all of what proves who asks is the credential of the connection
	// that this one rests on, so a no to that is one to theirs ([Error.OfBase]).
	ofBase bool

	// passed says that a program reads the answer itself, and room is asked for that
	// as it comes in ([Passed.Room]).
	passed bool
	room   func(bytes int) error

	// secrets are what it carries that must not come back, and fetched the
	// credentials in it that the engine had fetched, by the place of each and the
	// caller whose place that is: a product's request may carry its base's.
	secrets []string
	fetched map[fetchedAt]fetch

	// tokens are those of a person's sign-in in it, by whose that is.
	tokens map[*Caller]signed
}

type fetchedAt struct {
	by    *Caller
	place string
}

// forget drops what p went out with and its vendor refused, where that is still held, and
// reports whether there may be another for the next try.
func (p *prepared) forget(ctx context.Context) bool {
	another := len(p.fetched) > 0
	for at, f := range p.fetched {
		at.by.fetches.drop(f)
	}
	for _, t := range p.tokens {
		if t.refused != nil {
			t.refused(ctx, t.text)
			another = true
		}
	}
	return another
}

// secret marks v, and the form a query gives it, as not to come back.
func (p *prepared) secret(v string) {
	if len(v) < leastSecret {
		return
	}
	p.secrets = append(p.secrets, v)
	if escaped := url.QueryEscape(v); escaped != v {
		p.secrets = append(p.secrets, escaped)
	}
}

// ask adds query to the address.
func (p *prepared) ask(query url.Values) {
	if len(query) == 0 {
		return
	}
	if p.to.RawQuery != "" {
		p.to.RawQuery += "&"
	}
	p.to.RawQuery += query.Encode()
}

// Drawn is a request before it goes out, for a person to read. What signs it is left
// out, and only there may a secret stand.
type Drawn struct {
	Method  string
	Address string

	// As names the auth that signs it, and Own is that it goes out in the agent's own
	// name: with a credential of theirs, or with a token the company signs for them.
	As  string
	Own bool

	// Where are the words that a program chose for what signs it, such as whose project
	// it is for, by name.
	Where map[string]string

	// Header is what the definition or its program writes itself, by name.
	Header map[string]string

	// Body has each of the Files in words, where its bytes go. That one of them is there,
	// and not only words like those, is for Files to say.
	Body  string
	Files []Placed `json:",omitempty"`

	// Blanks are the ids in it that an earlier request brings, which stand in the address and
	// the body as their names in braces.
	Blanks []Blank `json:",omitempty"`
}

// Draw fills r as [Caller.Send] does, and sends nothing.
func (c *Caller) Draw(ctx context.Context, r *module.Request, to For) (*Drawn, error) {
	p, err := c.fill(ctx, r, to, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.connection, err)
	}
	if a := c.auths[r.As]; a != nil {
		if err := wire(a, p.to); err != nil {
			return nil, fmt.Errorf("%s: %w", c.connection, err)
		}
	}
	d := &Drawn{Method: p.method, Address: p.to.String(), As: r.As, Own: c.SignsForAgent(r.As),
		Header: map[string]string{}, Body: string(p.body)}
	for _, f := range r.Headers {
		if v := p.header.Get(f.Name); v != "" {
			d.Header[f.Name] = v
		}
	}
	return d, nil
}

// prepare fills r and signs it.
func (c *Caller) prepare(ctx context.Context, r *module.Request, to For) (*prepared, error) {
	return c.fill(ctx, r, to, c.auths[r.As])
}

// fill fills r, and signs it with as where that is there.
func (c *Caller) fill(ctx context.Context, r *module.Request, to For, as *module.Auth) (*prepared, error) {
	p := &prepared{
		method: r.Method, writes: r.Writes, account: c.account(r.As, to.Agent), spends: to.spends, header: http.Header{},
	}
	values := c.values(ctx, p, to)
	address, err := r.URL.Address(values)
	if err != nil {
		return nil, fmt.Errorf("the address: %w", err)
	}
	if p.to, err = url.Parse(address); err != nil {
		return nil, fmt.Errorf("the address: %w", bare(err))
	}
	if p.given, err = c.def.Theirs(r.URL, values); err != nil {
		return nil, fmt.Errorf("the address: %w", err)
	}

	query, form := url.Values{}, url.Values{}
	for _, f := range r.Headers {
		s, ok, bad := f.Value.Text(values)
		if bad != nil {
			return nil, fmt.Errorf("the header %s: %w", f.Name, bad)
		}
		if ok {
			p.header.Set(f.Name, s)
		}
	}
	for _, part := range []struct {
		what   string
		fields []module.Field
		into   url.Values
	}{{"query", r.Query, query}, {"form", r.Form, form}} {
		for _, f := range part.fields {
			all, bad := f.All(values)
			if bad != nil {
				return nil, fmt.Errorf("the %s's %s: %w", part.what, f.Name, bad)
			}
			part.into[f.Name] = append(part.into[f.Name], all...)
		}
	}
	var body any
	if r.JSON != nil {
		if body, err = r.JSON.Fill(values); err != nil {
			return nil, fmt.Errorf("the body: %w", err)
		}
	}
	if as == nil {
		p.ask(query)
	} else if body, err = c.sign(as, p, values, query, form, body); err != nil {
		return nil, fmt.Errorf("signing it as %s: %w", as.Name, err)
	}

	kind := ""
	switch {
	case body != nil:
		if p.body, err = encoded(body); err != nil {
			return nil, err
		}
		kind = "application/json"
	case len(form) > 0:
		p.body, kind = []byte(form.Encode()), "application/x-www-form-urlencoded"
	case !r.Text.IsZero():
		s, _, bad := r.Text.Text(values)
		if bad != nil {
			return nil, fmt.Errorf("the body: %w", bad)
		}
		p.body, kind = []byte(s), "text/plain; charset=utf-8"
	}
	for name, usual := range map[string]string{"Content-Type": kind, "Accept": "application/json"} {
		if p.header.Get(name) == "" && usual != "" {
			p.header.Set(name, usual)
		}
	}
	return c.finish(as, p, values)
}

// finish writes what is the engine's own, and the signature over the whole where a is
// one. Nothing of p may change after it.
func (c *Caller) finish(a *module.Auth, p *prepared, values module.Values) (*prepared, error) {
	p.shown = shown(p.to, p.quiet)
	p.header.Set("User-Agent", userAgent)
	if a != nil && a.SigV4 != nil {
		if err := c.signWhole(a.SigV4, p, values); err != nil {
			return nil, fmt.Errorf("signing it as %s: %w", a.Name, err)
		}
	}
	for name, all := range p.header {
		if slices.ContainsFunc(all, unprintable) {
			return nil, fmt.Errorf("the header %s: its value holds a line break or another control character", name)
		}
	}
	return p, nil
}

// shown is an address as it may be logged and told: without its query, and without what
// quiet takes out of it.
func shown(u *url.URL, quiet func(address string) string) string {
	address, _, _ := strings.Cut(u.String(), "?")
	if quiet != nil {
		address = quiet(address)
	}
	return address
}

// encoded is a JSON body as it is sent.
func encoded(body any) ([]byte, error) {
	text, err := plainjson.Marshal(body, "")
	if err != nil {
		return nil, fmt.Errorf("the body: %w", err)
	}
	return text, nil
}

// unprintable reports a value that would end its header, or that no person sees.
func unprintable(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f })
}

// values are what stands in the places of a request for to ([Caller.value]).
func (c *Caller) values(ctx context.Context, p *prepared, to For) module.Values {
	return func(place string) (any, bool, error) { return c.value(ctx, p, to, place) }
}

// value is what stands in a place of a request, and marks a secret on p, which
// is nil where nothing is sent.
func (c *Caller) value(ctx context.Context, p *prepared, to For, place string) (any, bool, error) {
	scope, name, _ := strings.Cut(place, ".")
	agent := to.Agent
	switch scope {
	case "base":
		v, ok, err := c.base.value(ctx, p, For{}, "company."+name)
		return v, ok, ofBase(err)
	case "args":
		v, ok := to.Args[name]
		return v, ok && v != nil, nil
	case "company":
		agent = ""
	}
	if p == nil {
		p = &prepared{}
	}
	if c.signsIn(place) {
		token, ok, err := c.signedIn(ctx, p, place)
		return token, ok, err
	}
	if i, all, part := c.def.Issued(place); i != nil {
		text, err := c.credential(ctx, p, For{Agent: agent, brought: to.brought}, all, i)
		if err != nil {
			return nil, false, err
		}
		v, ok := i.Part(text, part)
		p.secret(v)
		return v, ok, nil
	}
	v, ok, err := c.def.Value(place, func(place string) (any, bool, error) {
		if to.brought != nil {
			if v, ok := to.brought(place); ok {
				return v, true, nil
			}
		}
		return c.stored(ctx, agent, place)
	})
	if s, isText := v.(string); ok && isText && c.def.Secret(place) {
		p.secret(s)
	}
	// WHAT AN AGENT WAS NOT GIVEN IS NEVER LEFT TO THE VENDOR: a request that names no
	// permission, or none of what it has to be narrowed to, is one for all there are.
	if ok && err == nil && c.def.IsGiven(place) && reflect.ValueOf(v).Len() == 0 {
		return nil, false, &module.Missing{Place: place}
	}
	return v, ok, err
}

// ofBase is err, why the connection this one rests on has nothing for a place, as this one
// tells it: the place as its own definition calls it, and a no as one to the other's
// credential.
func ofBase(err error) error {
	if missing, ok := errors.AsType[*module.Missing](err); ok {
		_, name, _ := strings.Cut(missing.Place, ".")
		return &module.Missing{Place: "base." + name}
	}
	if no, ok := errors.AsType[*Error](err); ok {
		of := *no // everybody waiting for the credential has the same one
		of.OfBase = true
		return &of
	}
	return err
}

// signsAsBase reports whether every secret in a is the base's. A name or an address of this
// connection's own beside them proves nothing.
func (c *Caller) signsAsBase(a *module.Auth) bool {
	of := false
	for _, place := range a.Places() {
		switch {
		case !c.def.Secret(place):
		case !strings.HasPrefix(place, "base."):
			return false
		default:
			of = true
		}
	}
	return of
}

// credential is all of what i brings for a place of p's request, AND THE SAME FOR
// EVERY PLACE THAT NAMES ITS PARTS: another fetch may be done between two of them.
func (c *Caller) credential(ctx context.Context, p *prepared, to For, place string, i *module.Issued) (string, error) {
	at := fetchedAt{by: c, place: place}
	if of, ok := p.fetched[at]; ok {
		return of.text, nil
	}
	held, key, err := c.fetch(ctx, to, place, i, use{needs: aRequest})
	if err != nil {
		return "", err
	}
	if p.fetched == nil {
		p.fetched = map[fetchedAt]fetch{}
	}
	p.fetched[at] = fetch{key: key, text: held.Text}
	return held.Text, nil
}

// sign adds what a says to the request, and query to its address, and answers its JSON
// body. A signature over the whole comes after everything else ([Caller.finish]).
func (c *Caller) sign(a *module.Auth, p *prepared, values module.Values, query, form url.Values, body any) (any, error) {
	p.ofBase = c.signsAsBase(a)
	made := map[string]string{}
	signed := module.Values(func(place string) (any, bool, error) {
		if made[place] == "" {
			var err error
			switch place {
			case "jwt":
				made[place], err = c.token(a.JWT, p, values)
			case "hmac":
				made[place], err = c.hash(a.HMAC, p, values)
			default:
				return values(place)
			}
			if err != nil {
				return nil, false, err
			}
			p.secret(made[place])
		}
		return made[place], true, nil
	})
	add := func(fields []module.Field, set func(name, value string)) error {
		for _, f := range fields {
			s, ok, err := f.Value.Text(signed)
			if err == nil && !ok {
				err = c.absent(f.Value, values)
			}
			if err != nil {
				return fmt.Errorf("%s: %w", f.Name, err)
			}
			if ok {
				set(f.Name, s)
			}
		}
		return nil
	}
	// THE ADDRESS IS AS IT GOES OUT BEFORE ANYTHING ELSE IS MADE: a token may say which
	// request it is for.
	if err := add(a.Query, query.Set); err != nil {
		return nil, err
	}
	p.ask(query)
	if err := wire(a, p.to); err != nil {
		return nil, err
	}
	p.bound = a.Bound()
	if a.Basic != nil {
		user, err := needed(a.Basic.User, signed)
		if err != nil {
			return nil, err
		}
		password, ok, err := a.Basic.Password.Text(signed)
		if err == nil && !ok && !a.Basic.Password.IsZero() {
			err = c.absent(a.Basic.Password, values)
		}
		if err != nil {
			return nil, err
		}
		both := base64.StdEncoding.EncodeToString([]byte(user + ":" + password))
		p.secret(both)
		p.header.Set("Authorization", "Basic "+both)
	}
	object, _ := body.(map[string]any)
	if object == nil && len(a.JSON) > 0 {
		object = map[string]any{}
	}
	if err := errors.Join(
		add(a.Headers, p.header.Set),
		add(a.Form, form.Set),
		add(a.JSON, func(name, value string) { object[name] = value }),
	); err != nil {
		return nil, err
	}
	if len(a.JSON) > 0 {
		return object, nil
	}
	return body, nil
}

// absent is nil where the definition says that t's value may be missing: a
// person may leave it out, no answer asks for it, or it is a part that the
// text they gave has none of. Any other stops the
// request: one sent unsigned is not the one that was asked for.
func (c *Caller) absent(t module.Template, values module.Values) error {
	place, _ := t.Only()
	return c.absentAt(place, values)
}

// absentAt is [Caller.absent] for one place.
func (c *Caller) absentAt(place string, values module.Values) error {
	s, _ := c.def.Find(place)
	if s != nil && s.Optional {
		return nil
	}
	if asked, err := c.def.Asked(place, values); err != nil || !asked {
		return err
	}
	if of, part := cutPart(place); s != nil && s.MayLack(part) {
		// The text itself may not be missing, or a request goes out as if it had said so.
		if _, there, err := values(of); err != nil || there {
			return err
		}
	}
	return &module.Missing{Place: place}
}

// cutPart is a place's value and what follows it: `company.anchor` and `profile`.
func cutPart(place string) (value, part string) {
	if i := strings.LastIndexByte(place, '.'); strings.Count(place, ".") > 1 {
		return place[:i], place[i+1:]
	}
	return place, ""
}

// needed is t filled, for what nothing can be signed without.
func needed(t module.Template, values module.Values) (string, error) {
	s, _, err := t.Text(values)
	if err == nil && s == "" {
		place, _ := t.Only()
		err = &module.Missing{Place: place}
	}
	return s, err
}

// hash is one value's hash under another, as h has it written.
func (c *Caller) hash(h *module.HMAC, p *prepared, values module.Values) (string, error) {
	signs, err := needed(h.Signs, values)
	if err != nil {
		return "", err
	}
	secret, err := needed(h.Secret, values)
	if err != nil {
		return "", err
	}
	sum := h.Hash.Under(secret, signs)
	return h.Value.Fill(func(as string) (string, error) {
		text := hex.EncodeToString(sum)
		if as == "base64" {
			text = base64.StdEncoding.EncodeToString(sum)
		}
		p.secret(text)
		return text, nil
	})
}

// token signs one request's own token.
func (c *Caller) token(j *module.JWT, p *prepared, values module.Values) (string, error) {
	p.timed = true
	from := c.now().Add(-min(backdate, j.Lasts/4))
	claims := jwt.MapClaims{"iat": from.Unix(), "exp": from.Add(j.Lasts).Unix()}
	kid := ""
	for _, t := range []struct {
		from module.Template
		set  func(string)
	}{
		{j.KeyID, func(s string) { kid = s }},
		{j.Issuer, func(s string) { claims["iss"] = s }},
		{j.Subject, func(s string) { claims["sub"] = s }},
		{j.Audience, func(s string) { claims["aud"] = s }},
	} {
		s, ok, err := t.from.Text(values)
		if err != nil {
			return "", err
		}
		if ok && !t.from.IsZero() {
			t.set(s)
		}
	}
	for _, f := range j.Claims {
		s, ok, err := f.Value.Text(values)
		if err != nil {
			return "", fmt.Errorf("%s: %w", f.Name, err)
		}
		if ok {
			claims[f.Name] = s
		}
	}
	if r := j.Request; r != nil {
		claims[r.Name] = []string{r.Of(p.method, p.to.Path, p.to.Query())}
	}
	secret, err := needed(j.Key, values)
	if err != nil {
		return "", err
	}
	method, key, err := signer(j.Algorithm, secret)
	if err != nil {
		return "", fmt.Errorf("its key: %w", err)
	}
	t := jwt.NewWithClaims(method, claims)
	if kid != "" {
		t.Header["kid"] = kid
	}
	return t.SignedString(key)
}

// signer is the key as its algorithm takes it. A pasted key may have lost its
// line breaks to a one-line box, or hold them as two characters, which is how a
// vendor's JSON file writes them.
func signer(g module.Algorithm, secret string) (jwt.SigningMethod, any, error) {
	pasted := es256.NormalisePEM(strings.ReplaceAll(secret, `\n`, "\n"))
	switch g {
	case module.RS256:
		key, err := jwt.ParseRSAPrivateKeyFromPEM([]byte(pasted))
		return jwt.SigningMethodRS256, key, err
	case module.ES256:
		key, err := es256.ParseKey(pasted)
		return jwt.SigningMethodES256, key, err
	case module.HS256:
		return jwt.SigningMethodHS256, []byte(secret), nil
	}
	return nil, nil, fmt.Errorf("no signer for %q", g)
}
