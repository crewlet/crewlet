package module

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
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
// request without it can be logged as it is.
type Auth struct {
	Name    string
	Headers []Field
	Query   []Field
	Basic   *Basic

	// Form and JSON are added to the request's own body of that kind, for a
	// vendor that takes a credential there: a client secret traded for a
	// token, or a proof beside each call.
	Form []Field
	JSON []Field

	// JWT is signed for each request. Any of the above names it as {jwt}.
	JWT *JWT
}

// Basic is a user and a password in the Authorization header.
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
}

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

// Fill is the body with its places filled. value gives a place's own value,
// and false where there is none. A key whose whole value is a place with
// nothing in it is left out, which is how an optional argument is not sent.
func (j JSON) Fill(value func(place string) (any, bool, error)) (any, error) {
	v, _, err := j.fill(value)
	return v, err
}

func (j JSON) fill(value func(string) (any, bool, error)) (any, bool, error) {
	switch j.kind {
	case jsonObject:
		out := make(map[string]any, len(j.members))
		for _, m := range j.members {
			v, ok, err := m.value.fill(value)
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
			v, ok, err := item.fill(value)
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
			return value(place)
		}
		s, err := j.text.Fill(func(place string) (string, error) {
			v, _, err := value(place)
			if err != nil || v == nil {
				return "", err
			}
			s, ok := scalarText(v)
			if !ok {
				return "", fmt.Errorf("a list or an object cannot stand inside other words")
			}
			return s, nil
		})
		return s, true, err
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
	known := keys{
		"as":      func(v at) { r.As = v.phrase(maxName) },
		"headers": func(v at) { r.Headers = v.fields(s) },
		"query":   func(v at) { r.Query = v.fields(s) },
		"json":    func(v at) { j := v.json(s, 0); r.JSON = &j },
		"form":    func(v at) { r.Form = v.fields(s) },
		"text":    func(v at) { r.Text = v.template(maxText, s) },
		"writes":  func(v at) { b := v.flag(); r.writes = &b },
	}
	for _, m := range methods {
		known[m] = func(v at) {
			if r.Method != "" {
				v.fail("is a second address: a request has one")
				return
			}
			r.Method = strings.ToUpper(m)
			r.URL = v.address(s)
		}
	}
	return known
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
		a.fail("needs an address under its method: one of %s", strings.Join(methods, ", "))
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
	a.r.outgoing = append(a.r.outgoing, outgoing{at: a, half: half, as: r.As, host: hostOf(r.URL), request: r})
}

// address reads a URL: https, and a host the definition lists.
func (a at) address(s spot) Template {
	t := a.template(maxURL, s)
	if !t.IsZero() && hostOf(t) == "" {
		a.fail("must begin with https:// and a host, or with a url setting such as {company.url}")
		return Template{}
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

func (a at) fields(s spot) []Field {
	var out []Field
	pairs := a.pairs()
	if len(pairs) > maxFields {
		a.fail("has %d entries, and %d is the most", len(pairs), maxFields)
		return nil
	}
	for _, p := range pairs {
		if p.key == "" || strings.ContainsFunc(p.key, func(r rune) bool { return r <= ' ' || r > '~' || r == ':' }) {
			p.name.fail("is no name for a header or a field")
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
	t := a.template(maxText, s)
	return JSON{kind: jsonText, text: &t}
}

func (a at) auth(name string) Auth {
	auth := Auth{Name: name}
	s := spot{half: agentHalf, secrets: true, own: []string{"jwt"}, auth: name}
	plain := s
	plain.own = nil
	a.object(keys{
		"headers": func(v at) { auth.Headers = v.fields(s) },
		"query":   func(v at) { auth.Query = v.fields(s) },
		"form":    func(v at) { auth.Form = v.fields(s) },
		"json":    func(v at) { auth.JSON = v.fields(s) },
		"basic": func(v at) {
			auth.Basic = &Basic{}
			v.object(keys{
				"user":     func(v at) { auth.Basic.User = v.template(maxText, plain) },
				"password": func(v at) { auth.Basic.Password = v.template(maxText, plain) },
			}, "user", "password")
		},
		"jwt": func(v at) { auth.JWT = v.jwt(plain) },
	})
	added := slices.Concat(auth.Headers, auth.Query, auth.Form, auth.JSON)
	named := slices.ContainsFunc(added, func(f Field) bool { return slices.Contains(f.Value.Places(), "jwt") })
	switch {
	case name == Nobody:
		a.fail("is what a request without a credential goes out as: choose another name")
	case len(added) == 0 && auth.Basic == nil:
		a.fail("adds nothing to a request: it needs headers, query, basic, form or json")
	case (auth.JWT != nil) != named:
		a.fail("needs both jwt and a value that holds {jwt}")
	}
	return auth
}

func (a at) jwt(s spot) *JWT {
	var j JWT
	open := s
	open.secrets = false
	a.object(keys{
		"algorithm": func(v at) { j.Algorithm = oneOf(v, Algorithms) },
		"key":       func(v at) { j.Key = v.template(maxText, s) },
		"key_id":    func(v at) { j.KeyID = v.template(maxText, open) },
		"issuer":    func(v at) { j.Issuer = v.template(maxText, open) },
		"subject":   func(v at) { j.Subject = v.template(maxText, open) },
		"audience":  func(v at) { j.Audience = v.template(maxText, open) },
		"claims":    func(v at) { j.Claims = v.fields(open) },
		"lasts":     func(v at) { j.Lasts = v.span(time.Minute, time.Hour) },
	}, "algorithm", "key", "lasts")
	return &j
}
