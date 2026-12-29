package module

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/words"
)

// Request is one call to the vendor, which the engine sends.
type Request struct {
	Method string
	URL    Template

	// As names the [Auth] the request goes out as.
	As string

	Headers []Field
	Query   []Field

	// JSON, Form and Text are the body, at most one of them.
	JSON *JSON
	Form []Field
	Text Template

	// Writes is whether it changes something at the vendor: true of every
	// method but GET and HEAD, unless the definition says otherwise.
	Writes bool

	writes *bool

	// line is where the address stands.
	line int
}

// Places is every place the request names, a repeat included.
func (r *Request) Places() []string {
	out := r.URL.Places()
	for _, fields := range [][]Field{r.Headers, r.Query, r.Form} {
		out = append(out, placesOf(fields)...)
	}
	if r.JSON != nil {
		out = append(out, r.JSON.places()...)
	}
	return append(out, r.Text.Places()...)
}

func placesOf(fields []Field) []string {
	var out []string
	for _, f := range fields {
		out = append(out, f.Value.Places()...)
	}
	return out
}

// Field is a header, a query value, a form field, or another name with a
// value. One whose whole value is a place with nothing in it is left out.
type Field struct {
	Name  string
	Value Template
}

// Auth is one way a request is signed: what the engine adds to it on the way
// out. It is the only place beside a webhook's proof and a box where a secret
// may stand, so what a module does with one is read in one place, and a
// request without it can be logged as it is. ONE THAT WORKS ONCE STANDS IN THE
// REQUEST THAT USES IT UP ([Issued.Next]), and not here: a program may sign any
// request as any auth, and would use it up with its first.
//
// WHERE IS WHAT A PROGRAM SAYS OF EACH REQUEST that the signature has to name, such as the
// project whose files it lists ({request.project}). The file says what may stand there, as
// it does of a [Host], and nothing but a program's request goes out as such an auth: nobody
// else could choose. The words are no secrets, so whoever allows a request reads them.
type Auth struct {
	Name    string
	Where   []Label
	Headers []Field
	Query   []Field
	Basic   *Basic

	// Form and JSON are added to the request's own body of that kind, for a
	// vendor that takes a credential there: a client secret traded for a
	// token, or a proof beside each call.
	Form []Field
	JSON []Field

	// JWT and HMAC are made for each request. Any of the above names them, as
	// {jwt} and {hmac}.
	JWT  *JWT
	HMAC *HMAC

	// SigV4 signs all that is sent, after everything else is in it. Headers and a
	// query may stand beside it.
	SigV4 *SigV4
}

// The places of an auth that hold what the engine makes for a request.
const (
	placeJWT  = "jwt"
	placeHMAC = "hmac"
)

// requestWord is the scope of a word that a program chooses for each request
// ([Auth.Where]).
const requestWord = "request"

// maxWord is the most characters of one.
const maxWord = 256

// Chosen are the words a program's request brings for a, held to the file: every one, and
// no other. The error says what is wrong with them, by name.
func (a *Auth) Chosen(brings map[string]string) error {
	for _, l := range a.Where {
		switch word, there := brings[l.Name]; {
		case !there:
			return fmt.Errorf("says nothing under where of the %s that %q signs for", l.Name, a.Name)
		case word == "" || len(word) > maxWord || strings.ContainsFunc(word, unicode.IsControl) || !l.takes(word):
			return fmt.Errorf("has %q under where as the %s, which is not what %q takes", textcut.Within(word, maxLabel), l.Name, a.Name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(brings)) {
		if !slices.ContainsFunc(a.Where, func(l Label) bool { return l.Name == name }) {
			return fmt.Errorf("has %q under where, and %q signs for nothing of that name", textcut.Within(name, maxLabel), a.Name)
		}
	}
	return nil
}

// With is values for a request that brings these words.
func With(brings map[string]string, values Values) Values {
	return func(place string) (any, bool, error) {
		if name, ok := strings.CutPrefix(place, requestWord+"."); ok {
			word, there := brings[name]
			return word, there, nil
		}
		return values(place)
	}
}

// ForAgent reports whether it signs with an agent's own.
func (a *Auth) ForAgent() bool {
	return slices.ContainsFunc(a.Places(), func(place string) bool { return strings.HasPrefix(place, "agent.") })
}

// Places is every place the auth names, a repeat included, but for what each request fills
// itself: {jwt}, {hmac}, a label of its host and a word its program chooses.
func (a *Auth) Places() []string {
	out := placesOf(slices.Concat(a.Headers, a.Query, a.Form, a.JSON))
	var more []Template
	if a.Basic != nil {
		more = append(more, a.Basic.User, a.Basic.Password)
	}
	if j := a.JWT; j != nil {
		more = append(more, j.Key, j.KeyID, j.Issuer, j.Subject, j.Audience)
		out = append(out, placesOf(j.Claims)...)
	}
	if h := a.HMAC; h != nil {
		more = append(more, h.Signs, h.Secret)
	}
	if s := a.SigV4; s != nil {
		more = append(more, s.Region, s.KeyID, s.Secret, s.Token)
		if c := s.Certificate; c != nil {
			more = append(more, c.By, c.Name)
		}
	}
	for _, t := range more {
		out = append(out, t.Places()...)
	}
	return slices.DeleteFunc(out, func(place string) bool {
		return place == placeJWT || place == placeHMAC || strings.HasPrefix(place, hostLabel+".") || strings.HasPrefix(place, requestWord+".")
	})
}

// HostLabels are the labels of a request's host that it is signed for, by name.
func (a *Auth) HostLabels() []string {
	if a.SigV4 == nil {
		return nil
	}
	var out []string
	for _, t := range []Template{a.SigV4.Service, a.SigV4.Region} {
		for _, place := range t.Places() {
			if name, ok := strings.CutPrefix(place, hostLabel+"."); ok && !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}

// Bound reports whether what signs a request says which one it is for, so that it is no
// good at another address.
func (a *Auth) Bound() bool { return a.SigV4 != nil || a.JWT != nil && a.JWT.Request != nil }

// Writes are the headers a request has of the auth: those the file names, and those
// that basic and sigv4 are.
func (a *Auth) Writes() []string {
	out, _ := a.signature()
	for _, f := range a.Headers {
		out = append(out, f.Name)
	}
	return out
}

// signature are the headers that a way to sign writes itself, and the key it is
// written under in the file.
func (a *Auth) signature() (headers []string, key string) {
	switch {
	case a.SigV4 != nil && a.SigV4.S3():
		return []string{"Authorization", "X-Amz-Date", "X-Amz-Security-Token", "X-Amz-Content-Sha256"}, "sigv4"
	case a.SigV4 != nil && a.SigV4.Certificate != nil:
		return []string{"Authorization", "X-Amz-Date", "X-Amz-X509"}, "sigv4"
	case a.SigV4 != nil:
		return []string{"Authorization", "X-Amz-Date", "X-Amz-Security-Token"}, "sigv4"
	case a.Basic != nil:
		return []string{"Authorization"}, "basic"
	}
	return nil, ""
}

// Basic is a user and a password in the Authorization header. A vendor that
// takes a key as the user has no password.
type Basic struct{ User, Password Template }

// JWT is a token the engine signs for each request.
type JWT struct {
	Algorithm Algorithm
	Key       Template
	KeyID     Template
	Issuer    Template
	Subject   Template
	Audience  Template
	Claims    []Field
	Lasts     time.Duration

	// Request is nil for a token that is good for any request.
	Request *RequestClaim
}

// engineClaims are the claims of a [JWT] that stand under keys of their own.
var engineClaims = []string{"iat", "exp", "iss", "sub", "aud"}

// RequestClaim says which one request a token is for, so that a token somebody got
// hold of makes no other.
type RequestClaim struct {
	Name string

	// Without are the query's parameters that the vendor leaves out of it.
	Without []string
}

// Of is the claim's one text: the method, the path and the query's parameters in the
// order of their names, none of it escaped (`GET /v1/builds?filter[app]=1 2&page=3`).
func (r *RequestClaim) Of(method, path string, query url.Values) string {
	var says []string
	for _, name := range slices.Sorted(maps.Keys(query)) {
		if slices.Contains(r.Without, name) {
			continue
		}
		for _, v := range query[name] {
			says = append(says, name+"="+v)
		}
	}
	out := method + " " + cmp.Or(path, "/")
	if len(says) > 0 {
		out += "?" + strings.Join(says, "&")
	}
	return out
}

// SigV4 is AWS's Signature Version 4, which other vendors' object storage takes too:
// a signature over the whole request, under a secret that never goes out.
type SigV4 struct {
	// Service and Region are what the signature is good for, by the vendor's own
	// names.
	//
	// ONE AUTH SIGNS FOR ALL THE HOSTS OF A CLOUD where the two are labels of the host the
	// request goes to (`{host.service}`, `{host.region}`), which only a program chooses.
	Service Template
	Region  Template

	// KeyID says whose the Secret is. Token goes out beside them where the vendor
	// gave the three together, for some hours.
	KeyID  Template
	Secret Template
	Token  Template

	// Certificate signs in place of the three, nil where a key does. This is how one
	// signs in with IAM Roles Anywhere, whose answer is such three.
	Certificate *Certificate
}

// Certificate is one that the engine makes for each request, of a company's own authority
// ([MakeAuthority]), with a fresh key that signs the request.
//
// NAME IS WHO SIGNS IN: the vendor holds each of its roles to one. So only the definition,
// the company's settings and an agent's own handle make it up, and never a program or a
// vendor's answer, which could so be any agent.
type Certificate struct {
	By    Template
	Name  Template
	Lasts time.Duration
}

// S3 reports whether the request is one of S3's, which signs a path another way, knows
// one slash only, a place's own included, and is sent the hash of the body.
func (s *SigV4) S3() bool { return s.Service.String() == "s3" }

// Algorithm is how a [JWT] is signed.
type Algorithm string

// The algorithms today's integrations sign with.
const (
	RS256 Algorithm = "RS256"
	ES256 Algorithm = "ES256"
	HS256 Algorithm = "HS256"
)

// Algorithms is every one.
var Algorithms = []Algorithm{RS256, ES256, HS256}

// Valid reports whether g is an algorithm this build knows.
func (g Algorithm) Valid() bool { return slices.Contains(Algorithms, g) }

// Nobody is the [Request.As] of a request that carries no credential.
const Nobody = "nobody"

// JSON is a body as the file wrote it, its strings templates.
type JSON struct {
	text    *Template
	plain   any
	members []member
	items   []JSON
	kind    jsonKind
}

type jsonKind int

const (
	jsonPlain jsonKind = iota
	jsonText
	jsonObject
	jsonList
)

type member struct {
	name  string
	value JSON
}

// Fill is the body with its places filled. A key whose whole value is a place
// with nothing in it is left out, which is how an optional argument is not
// sent, and such a place keeps its value's own type.
func (j JSON) Fill(values Values) (any, error) {
	v, _, err := j.fill(values)
	return v, err
}

func (j JSON) places() []string {
	var out []string
	if j.text != nil {
		out = j.text.Places()
	}
	for _, m := range j.members {
		out = append(out, m.value.places()...)
	}
	for _, item := range j.items {
		out = append(out, item.places()...)
	}
	return out
}

func (j JSON) fill(values Values) (any, bool, error) {
	switch j.kind {
	case jsonObject:
		out := make(map[string]any, len(j.members))
		for _, m := range j.members {
			v, ok, err := m.value.fill(values)
			if err != nil {
				return nil, false, fmt.Errorf("%s: %w", m.name, err)
			}
			if ok {
				out[m.name] = v
			}
		}
		return out, true, nil
	case jsonList:
		out := make([]any, 0, len(j.items))
		for i, item := range j.items {
			v, ok, err := item.fill(values)
			if err != nil {
				return nil, false, fmt.Errorf("[%d]: %w", i, err)
			}
			if ok {
				out = append(out, v)
			}
		}
		return out, true, nil
	case jsonText:
		if place, only := j.text.Only(); only {
			return values(place)
		}
		return j.text.Text(values)
	}
	return j.plain, true, nil
}

const (
	maxURL    = 1000
	maxFields = 40
	maxDepth  = 12
	maxText   = 4000
)

// methods are the keys that hold a request's address, each its method.
var methods = []string{"get", "head", "post", "put", "patch", "delete"}

// requestKeys read a request into r, whose places are s's.
func (a at) requestKeys(r *Request, s spot) keys {
	several, whole, header := s, s, s
	several.many, whole.alone, header.header = true, true, true
	s.spends = nil // no secret stands in an address, which is logged
	known := keys{
		"as":      func(v at) { r.As = v.phrase(MaxName) },
		"headers": func(v at) { r.Headers = v.fields(header) },
		"query":   func(v at) { r.Query = v.fields(several) },
		"json":    func(v at) { j := v.json(several, 0); r.JSON = &j },
		"form":    func(v at) { r.Form = v.fields(several) },
		"text":    func(v at) { r.Text = v.template(maxText, whole) },
		"writes":  func(v at) { b := v.flag(); r.writes = &b },
	}
	for _, m := range methods {
		known[m] = func(v at) {
			if r.Method != "" {
				v.fail("is a second address: a request has one")
				return
			}
			r.Method = strings.ToUpper(m)
			r.URL, r.line = v.address(s), v.node.Line
		}
	}
	return known
}

// written reports whether the file says what r sends, or as whom.
func (r *Request) written() bool {
	return r.Method != "" || r.As != "" || r.JSON != nil || !r.Text.IsZero() || len(r.Headers)+len(r.Query)+len(r.Form) > 0
}

// request holds what [at.requestKeys] read to the rules of one request.
func (a at) request(r *Request, half half) {
	if a.node.Kind != yaml.MappingNode {
		return
	}
	bodies := 0
	for _, has := range []bool{r.JSON != nil, r.Form != nil, !r.Text.IsZero()} {
		if has {
			bodies++
		}
	}
	reads := r.Method == "GET" || r.Method == "HEAD"
	switch {
	case r.Method == "":
		a.fail("needs an address under its method: %s", words.Or(methods))
	case bodies > 1:
		a.fail("has more than one body: json, form and text are one each")
	case bodies > 0 && reads:
		a.fail("is a %s, which has no body", r.Method)
	}
	r.Writes = !reads
	if r.writes != nil {
		r.Writes = *r.writes
	}
	if r.As == "" {
		r.As = half.String()
	}
	a.r.outgoing = append(a.r.outgoing, outgoing{at: a, to: a.onLine(r.line), half: half, as: r.As, host: hostOf(r.URL), request: r})
}

// address reads a URL: https, and a host the definition lists.
func (a at) address(s spot) Template {
	t := a.template(maxURL, s)
	switch {
	case t.IsZero():
	case hostOf(t) == "":
		a.fail("must begin with https:// and a host, or with a url setting such as {company.url}")
		return Template{}
	case strings.Contains(t.String(), "#"):
		a.fail("has a #, and what follows one is never sent")
	}
	return t
}

// hostOf is the host of a URL as the file wrote it, places and all, and empty
// for an address that has none. It is compared as text with the definition's
// list, so a host is never decided by what fills a place.
func hostOf(t Template) string {
	rest, https := strings.CutPrefix(t.String(), "https://")
	if !https {
		if place := t.Places(); len(place) > 0 && strings.HasPrefix(rest, "{"+place[0]+"}") {
			after := strings.TrimPrefix(rest, "{"+place[0]+"}")
			if after == "" || after[0] == '/' || after[0] == '?' {
				return "{" + place[0] + "}"
			}
		}
		return ""
	}
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		rest = rest[:end]
	}
	if strings.ContainsAny(rest, "@\\ ") {
		return ""
	}
	return rest
}

// ownHeaders are the headers a request's sender writes itself, from the body
// and the address. One a definition wrote would be dropped on the way out.
var ownHeaders = []string{
	"Host", "Content-Length", "Transfer-Encoding", "Connection", "Keep-Alive", "Te", "Trailer", "Upgrade",
	"Proxy-Authorization", "User-Agent", "Accept-Encoding",
}

// HeaderFault is why a request may have no header of that name, empty where it may.
func HeaderFault(name string) string {
	if fault := nameFault(name); fault != "" {
		return fault
	}
	if slices.ContainsFunc(ownHeaders, func(own string) bool { return strings.EqualFold(own, name) }) {
		return "is a header the engine writes itself"
	}
	return ""
}

func nameFault(name string) string {
	if name == "" || strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' || r > '~' || r == ':' }) {
		return "is no name for a header or a field"
	}
	return ""
}

// fields read names with a value each. One whose whole value is a place with
// nothing in it is left out of what is sent.
func (a at) fields(s spot) []Field {
	s.alone = true
	var out []Field
	pairs := a.pairs()
	if len(pairs) > maxFields {
		a.fail("has %d entries, and %d is the most", len(pairs), maxFields)
		return nil
	}
	for _, p := range pairs {
		if fault := nameFault(p.key); fault != "" {
			p.name.fail("%s", fault)
			continue
		}
		if fault := HeaderFault(p.key); s.header && fault != "" {
			p.name.fail("%s", fault)
			continue
		}
		out = append(out, Field{Name: p.key, Value: p.value.template(maxText, s)})
	}
	return out
}

func (a at) json(s spot, depth int) JSON {
	if depth > maxDepth {
		a.fail("is more than %d levels deep", maxDepth)
		return JSON{}
	}
	if place, lost := a.lostQuotes(); lost {
		a.fail("is an object to YAML, with a key called %s: write \"{%s}\", in quotes, for what stands at that place", place, place)
		return JSON{}
	}
	switch a.node.Kind {
	case yaml.MappingNode:
		j := JSON{kind: jsonObject}
		for _, p := range a.pairs() {
			j.members = append(j.members, member{name: p.key, value: p.value.json(s, depth+1)})
		}
		return j
	case yaml.SequenceNode:
		j := JSON{kind: jsonList}
		for i, n := range a.node.Content {
			j.items = append(j.items, at{r: a.r, node: n, path: fmt.Sprintf("%s[%d]", a.path, i)}.json(s, depth+1))
		}
		return j
	}
	switch a.node.Tag {
	case "!!null":
		return JSON{}
	case "!!bool":
		return JSON{plain: a.flag()}
	case "!!int", "!!float":
		f, err := strconv.ParseFloat(a.node.Value, 64)
		if err != nil || math.IsInf(f, 0) || math.IsNaN(f) || !json.Valid([]byte(a.node.Value)) {
			a.fail("is no JSON number: write it in quotes if it is text")
			return JSON{}
		}
		return JSON{plain: json.Number(a.node.Value)}
	}
	if a.node.Kind == yaml.ScalarNode && a.node.Value == "" {
		// AS IT STANDS, since a vendor may take it for something else than a key that is
		// not there: a status is cleared by an empty one.
		return JSON{plain: ""}
	}
	s.alone, s.body = true, true
	t := a.template(maxText, s)
	return JSON{kind: jsonText, text: &t}
}

func (a at) auth(name string) Auth {
	auth := Auth{Name: name}
	s := spot{half: agentHalf, secrets: true, own: []string{placeJWT, placeHMAC}, auth: name}
	plain, header := s, s
	plain.own, header.header = nil, true
	left := plain
	left.alone = true
	a.object(keys{
		"where": func(v at) {
			v.named(maxLabels, func(name string, v at) {
				if l := v.label(name, false); l.Pattern != nil || len(l.OneOf) > 0 {
					auth.Where = append(auth.Where, l)
				}
				v.r.words = append(v.r.words, requestPlace{at: v, auth: auth.Name, name: name})
			})
		},
		"headers": func(v at) { auth.Headers = v.fields(header) },
		"query":   func(v at) { auth.Query = v.fields(s) },
		"form":    func(v at) { auth.Form = v.fields(s) },
		"json":    func(v at) { auth.JSON = v.fields(s) },
		"basic": func(v at) {
			auth.Basic = &Basic{}
			v.object(keys{
				"user":     func(v at) { auth.Basic.User = v.template(maxText, plain) },
				"password": func(v at) { auth.Basic.Password = v.template(maxText, left) },
			}, "user")
		},
		"jwt":   func(v at) { auth.JWT = v.jwt(plain) },
		"hmac":  func(v at) { auth.HMAC = v.hmac(plain) },
		"sigv4": func(v at) { auth.SigV4 = v.sigv4(plain) },
	})
	added := slices.Concat(auth.Headers, auth.Query, auth.Form, auth.JSON)
	names := func(place string, in []Field) bool { return slices.Contains(placesOf(in), place) }
	own, by := auth.signature()
	twice := slices.IndexFunc(own, func(h string) bool {
		return slices.ContainsFunc(auth.Headers, func(f Field) bool { return strings.EqualFold(h, f.Name) })
	})
	switch {
	case name == Nobody:
		a.fail("is what a request without a credential goes out as: choose another name")
	case auth.SigV4 != nil && (auth.Basic != nil || auth.JWT != nil || auth.HMAC != nil || len(auth.Form)+len(auth.JSON) > 0):
		a.fail("has sigv4, which signs all that is sent: only headers and query may stand beside it")
	case twice >= 0:
		a.fail("writes the %s header twice: %s is one", own[twice], by)
	case len(added) == 0 && by == "":
		a.fail("adds nothing to a request: it needs headers, query, basic, form, json or sigv4")
	case (auth.JWT != nil) != names(placeJWT, added):
		a.fail("needs both jwt and a value that holds {jwt}")
	case (auth.HMAC != nil) != names(placeHMAC, added):
		a.fail("needs both hmac and a value that holds {hmac}")
	case auth.JWT != nil && auth.JWT.Request != nil && names(placeJWT, auth.Query):
		a.fail("has {jwt} in the query, and by jwt.request the token says what the query holds: send it in a header")
	}
	return auth
}

// sigv4 reads whose key signs a request whole, and what for.
func (a at) sigv4(s spot) *SigV4 {
	var out SigV4
	open, left := s, s
	open.secrets, open.hosted, open.rests, left.alone = false, true, true, true
	a.object(keys{
		"service": func(v at) {
			out.Service = v.template(maxLabel, spot{half: s.half, hosted: true})
			if place, only := out.Service.Only(); only && strings.HasPrefix(place, hostLabel+".") {
				v.r.services = append(v.r.services, service{at: v, label: strings.TrimPrefix(place, hostLabel+".")})
				return
			}
			if name := out.Service.String(); len(name) > MaxName || strings.ContainsFunc(name, func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' }) {
				v.fail("is no name that a signature gives a service: small letters, digits and dashes, such as s3, or {host.<label>}")
			}
		},
		"region":      func(v at) { out.Region = v.template(maxLabel, open) },
		"key_id":      func(v at) { out.KeyID = v.template(maxText, s) },
		"secret":      func(v at) { out.Secret = v.signingSecret(s) },
		"token":       func(v at) { out.Token = v.template(maxText, left) },
		"certificate": func(v at) { out.Certificate = v.certificate(s) },
	}, "service", "region")
	switch keyed := !out.KeyID.IsZero() || !out.Secret.IsZero(); {
	case out.Certificate == nil && (out.KeyID.IsZero() || out.Secret.IsZero()):
		a.fail("needs key_id and secret, or a certificate")
	case out.Certificate != nil && (keyed || !out.Token.IsZero()):
		a.fail("signs with a certificate or with a key, not both: leave out key_id, secret and token")
	case out.Certificate != nil && out.S3():
		a.fail("signs with a certificate, which is how one signs in with rolesanywhere: s3 takes the key that brings")
	}
	return &out
}

func (a at) certificate(s spot) *Certificate {
	var c Certificate
	by, name := s, s
	by.signer = MakeAuthority
	name.secrets, name.identity = false, true
	a.object(keys{
		"by":    func(v at) { c.By = v.signingSecret(by) },
		"name":  func(v at) { c.Name = v.template(maxText, name) },
		"lasts": func(v at) { c.Lasts = v.span(time.Minute, time.Hour) },
	}, "by", "name", "lasts")
	return &c
}

func (a at) jwt(s spot) *JWT {
	var j JWT
	open := s
	open.secrets, open.alone = false, true
	var key *at
	a.object(keys{
		"algorithm": func(v at) { j.Algorithm = oneOf(v, Algorithms) },
		"key":       func(v at) { key = &v },
		"key_id":    func(v at) { j.KeyID = v.template(maxText, open) },
		"issuer":    func(v at) { j.Issuer = v.template(maxText, open) },
		"subject":   func(v at) { j.Subject = v.template(maxText, open) },
		"audience":  func(v at) { j.Audience = v.template(maxText, open) },
		"claims":    func(v at) { j.Claims = v.fields(open) },
		"lasts":     func(v at) { j.Lasts = v.span(time.Minute, time.Hour) },
		"request":   func(v at) { j.Request = v.requestClaim() },
	}, "algorithm", "key", "lasts")
	if key != nil {
		if j.Algorithm == ES256 {
			s.signer = MakeES256
		}
		j.Key = key.template(maxText, s)
	}
	switch r := j.Request; {
	case r == nil:
	case slices.Contains(engineClaims, r.Name):
		a.fail("has %s say which request the token is for, and the engine writes that claim itself: name another", r.Name)
	case slices.ContainsFunc(j.Claims, func(f Field) bool { return f.Name == r.Name }):
		a.fail("has %s under claims too, and jwt.request says it: write it in one of the two", r.Name)
	}
	return &j
}

func (a at) requestClaim() *RequestClaim {
	var r RequestClaim
	a.object(keys{
		"claim": func(v at) { r.Name = v.phrase(maxLabel) },
		"without": func(v at) {
			v.list(maxFields, func(v at) {
				name := v.phrase(maxLabel)
				if name != "" && slices.Contains(r.Without, name) {
					v.fail("is here twice")
				}
				r.Without = append(r.Without, name)
			})
		},
	}, "claim")
	return &r
}
