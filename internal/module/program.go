package module

import (
	"encoding/json/jsontext"
	"errors"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/crewlet/crewlet/internal/module/host/protocol"
)

// Program is what the definition says of the program in the module's package: the
// protocol it speaks, and which of its requests only read.
//
// WHAT IT IS ASKED STANDS WHERE THAT IS NEEDED, as `by: program` in place of a
// request, and the engine asks it nothing else. So whoever reads a definition sees
// each thing a program does for it.
type Program struct {
	// Protocol is the version of internal/module/host/protocol it speaks.
	Protocol int

	// Reads are its requests that change nothing at the vendor though they are
	// no GET.
	Reads []Reading

	// AsAgents says that what it looks at for the atlas, for a check, for what an agent can
	// be given and for the accounts to spend in it sees with the accounts of the company's
	// agents, at a vendor where the company has none of its own.
	// Each of those questions then says which agents are on, and is signed as any of them.
	AsAgents bool

	// SHA256 is the digest of the program's file, in lower-case hex. No definition
	// says it: whoever reads the package it is in fills it in
	// (internal/module/pack.Open).
	SHA256 string
}

// Reading is one kind of request that only reads, whatever its method.
type Reading struct {
	Method string

	// URL has no query. A part of its path that is a * stands for any one, and one that
	// is a * with a verb behind it, such as *:search, for any with that verb.
	URL Template

	// When is what the request has to say: `query.<name>`, `form.<name>` or
	// `json.<path>`, each held to its values. Empty is any request there.
	When Condition

	// Body is all that the request sends, to the letter, and "" is anything: a write that
	// its vendor refuses as it is sent proves that the credential may write, and one that
	// says more might be done.
	Body string
}

// By says who does what a part of a definition is for, where that is not the
// request written there.
type By string

// ByProgram is the module's own program.
const ByProgram By = "program"

// Bys is every one.
var Bys = []By{ByProgram}

// Valid reports whether b is one this build knows.
func (b By) Valid() bool { return slices.Contains(Bys, b) }

// asked is one place that asks the program something, and the halves of the
// definition whose kept values it may bring there: a secret too, but where open says that
// it is never one.
type asked struct {
	at     at
	brings []half
	open   bool
}

// brought is one kept value that the program brings.
type brought struct {
	at     at
	half   half
	secret bool
}

// maxReads is how many kinds of reading a file lists. Google Ads has the most of the APIs looked at so
// far: 42 of its 177 methods read and are no GET.
const maxReads = 64

// asAgents is whom a program can look as, in place of the company.
const asAgents = "agents"

// asks holds that the program is asked something here, until the program is known,
// and what that may bring: nothing where it only looks, or answers an agent.
func (a at) asks(brings ...half) { a.r.asked = append(a.r.asked, asked{at: a, brings: brings}) }

func (a at) program() *Program {
	p := &Program{}
	a.r.program = a
	known := keys{
		"reads": func(v at) { v.list(maxReads, func(v at) { p.Reads = append(p.Reads, v.reading()) }) },
		"looks_as": func(v at) {
			p.AsAgents = oneOf(v, []string{asAgents}) != ""
			a.r.looksAs = v
		},
	}
	if a.r.base != nil {
		a.object(known) // the package has one program, whose protocol the module's own file says
		return p
	}
	maps.Copy(known, keys{
		"protocol": func(v at) {
			s, ok := v.scalar()
			if !ok {
				return
			}
			switch n, err := strconv.Atoi(s); {
			case err != nil || n < 1:
				v.fail("must be the protocol's number, %d", protocol.Version)
			case n != protocol.Version:
				v.fail("is %d, and this engine speaks %d: a newer engine speaks a newer protocol", n, protocol.Version)
			default:
				p.Protocol = n
			}
		},
	})
	a.object(known, "protocol")
	return p
}

func (a at) reading() Reading {
	var r Reading
	known := keys{
		"when": func(v at) { r.When = v.requestTelling() },
		"body": func(v at) { r.Body = v.phrase(maxValue) },
	}
	for _, m := range methods {
		known[m] = func(v at) {
			switch {
			case r.Method != "":
				v.fail("is a second address: a request has one")
				return
			case m == "get", m == "head":
				v.fail("only reads already: list the requests that are no get and read all the same")
			}
			r.Method, r.URL = strings.ToUpper(m), v.address(spot{half: companyHalf})
			if strings.Contains(r.URL.String(), "?") {
				v.fail("has a query: write what has to stand in it under when, as query.<name>")
			}
			if slices.ContainsFunc(strings.Split(r.URL.String(), "/"), func(s string) bool {
				_, starred := verbOf(s)
				return strings.Contains(s, "*") && !starred
			}) {
				v.fail("has a * beside other characters: it stands for a whole part of the path, or for all of one before its verb, as in *:search")
			}
		}
	}
	a.object(known)
	if r.Method == "" {
		a.fail("needs an address under its method, such as post: https://api.example.com/graphql")
		return r
	}
	if r.Body != "" && r.When != nil {
		a.fail("has both body, all that is sent, and when, a part of it")
	}
	a.r.outgoing = append(a.r.outgoing, outgoing{at: a, half: companyHalf, as: Nobody, host: hostOf(r.URL)})
	return r
}

// requestTelling reads a condition on a request of the program's.
//
// EVERY TEST NAMES THE VALUES THAT PASS. One that passes what is absent would take
// a request for a read because it says something nobody thought of.
func (a at) requestTelling() Condition {
	c := a.condition()
	for _, t := range c {
		switch at := t.Path.steps; {
		case t.Path.root != inQuery && (t.Path.root != inBody || len(at) < 2 || at[0].key != "form" && at[0].key != "json"):
			a.fail("has %s, which is no place in a request: begin with query., form. or json.", t.Path)
		case len(t.Is) == 0:
			a.fail("holds %s to something else than its values, which is all that tells a request that reads", t.Path)
		case slices.Contains(t.Is, ""):
			a.fail("holds %s to an empty text, which passes a request that says nothing of it", t.Path)
		}
	}
	return c
}

// settleProgram holds the program, and each thing it is asked, to one another.
func (r *reader) settleProgram(d *Definition) {
	if d.Program == nil {
		none := "is done by the module's program, and the file has none: add program, with its protocol"
		if r.base != nil {
			none = "is done by the module's program, and it has none: add program to module.yaml, with its protocol"
		}
		for _, a := range r.asked {
			a.at.fail("%s", none)
		}
		for _, k := range r.brought {
			k.at.fail("%s", none)
		}
		return
	}
	if len(r.asked) == 0 && !r.askedToo {
		r.program.fail("is asked nothing: write by: %s where it does something", ByProgram)
		return
	}
	if d.Program.AsAgents {
		switch {
		case d.Agent == nil:
			r.looksAs.fail("is with accounts that nobody has: the file says nothing of an agent")
		case !d.looks():
			r.looksAs.fail("is how it looks at things for the atlas, for a check, for what an agent can be given, for the accounts to spend in, " +
				"for a tracker's projects and for the company's pages, and it does none of these")
		case d.ListsLevels():
			r.looksAs.fail("can't be agents where the program lists the levels: the first agent needs one before anybody is on. Write them in the file")
		}
	}
	for _, k := range r.brought {
		if !slices.ContainsFunc(r.asked, func(a asked) bool { return slices.Contains(a.brings, k.half) && (!k.secret || !a.open) }) {
			k.at.fail("is brought by the program, and nothing it is asked keeps a %s of %s",
				map[bool]string{false: "value", true: "secret"}[k.secret],
				map[half]string{companyHalf: "the company's", agentHalf: "an agent's"}[k.half])
		}
	}
}

// looks reports whether the program is asked anything that it looks with the company's
// credential for, or with the agents' ([Program.AsAgents]).
func (d *Definition) looks() bool {
	return len(d.Atlas.Parts) > 0 || d.Offers() || d.Spend != nil || d.Jobs.Knowledge != nil ||
		d.Jobs.Tracker != nil && d.Jobs.Tracker.Projects ||
		slices.ContainsFunc(d.Checks, func(c Probe) bool { return c.By == ByProgram })
}

// Sent is a request of the program's, as far as the definition judges one.
type Sent struct {
	Method string
	URL    *url.URL
	Body   []byte
}

// Writes reports whether s may change something at the vendor. EVERY REQUEST MAY
// that is no GET and no HEAD, but for those the definition says only read: one
// nobody thought of is taken for a write.
func (d *Definition) Writes(s Sent, values Values) bool {
	if s.Method == "GET" || s.Method == "HEAD" {
		return false
	}
	return d.Program == nil || !slices.ContainsFunc(d.Program.Reads, func(r Reading) bool {
		return r.Method == s.Method && r.stands(s.URL, values) && r.When.Holds(s.doc()) && (r.Body == "" || r.Body == string(s.Body))
	})
}

// stands reports whether u is where r goes, with the company's answers in it.
func (r Reading) stands(u *url.URL, values Values) bool {
	address, err := r.URL.Address(values)
	if err != nil {
		return false // no request goes there before that is answered
	}
	at, err := url.Parse(address)
	if err != nil || originOf(at) != originOf(u) {
		return false
	}
	want, got := strings.Split(at.EscapedPath(), "/"), strings.Split(u.EscapedPath(), "/")
	return slices.EqualFunc(want, got, func(want, got string) bool {
		if want == got {
			return true
		}
		verb, starred := verbOf(want)
		name, ends := strings.CutSuffix(got, verb)
		return starred && ends && name != "" && (verb == "" || !strings.Contains(name, ":"))
	})
}

// verbOf is the verb behind the * of a part of a path, with its colon, as Google's APIs
// have one there, and "" for a * alone. It is false for a part that is neither.
func verbOf(part string) (string, bool) {
	verb, starred := strings.CutPrefix(part, "*")
	word, said := strings.CutPrefix(verb, ":")
	return verb, starred && (verb == "" || said && word != "" && !strings.ContainsFunc(word, func(r rune) bool { return !unicode.IsLetter(r) }))
}

// doc is what a [Reading.When] reads. A field that is there twice has no value: the
// vendor decides which one counts, so none is judged by.
func (s Sent) doc() Doc {
	query, form := s.URL.Query(), map[string]any{}
	if fields, err := url.ParseQuery(string(s.Body)); err == nil {
		for name, all := range fields {
			if len(all) == 1 {
				form[name] = all[0]
			}
		}
	}
	inside := map[string]any{"form": form}
	if jsontext.Value(s.Body).IsValid() { // a name that is there twice is not
		inside["json"] = Decode(string(s.Body))
	}
	return Doc{Body: inside, Query: func(name string) (string, bool) {
		all := query[name]
		return strings.Join(all, ""), len(all) == 1
	}}
}

// origin is what of an address decides where it goes.
type origin struct{ scheme, host string }

func originOf(u *url.URL) origin {
	usual := map[string]string{"https": ":443", "http": ":80"}[u.Scheme]
	return origin{u.Scheme, strings.TrimSuffix(strings.ToLower(u.Host), usual)}
}

// Reaches reports whether a request of the program's may go to u: to one of
// [Definition.Hosts], with the company's answers in it. given says that a person of
// the company gave that address ([Definition.Theirs]).
func (d *Definition) Reaches(u *url.URL, values Values) (reaches, given bool, err error) {
	at, _, err := among(d.Hosts, u, values)
	if err != nil || at == nil {
		return false, false, err
	}
	given, err = d.Theirs(at.Template, values)
	return err == nil, given, err
}

// AtHost is values for a request to u, and what stands at each label of its host that a
// program chose ([Host]).
func (d *Definition) AtHost(u *url.URL, values Values) (Values, error) {
	_, labels, err := among(d.Hosts, u, values)
	return func(place string) (any, bool, error) {
		if name, ok := strings.CutPrefix(place, hostLabel+"."); ok {
			v, there := labels[name]
			return v, there, nil
		}
		return values(place)
	}, err
}

// among is the one of hosts that u is at, with what stands at its labels, and nil where it
// is at none.
func among(hosts []Host, u *url.URL, values Values) (at *Host, labels map[string]string, err error) {
	for i := range hosts {
		labels, is, err := hosts[i].at(u, values)
		if _, unanswered := errors.AsType[*Missing](err); unanswered {
			continue // nothing goes there yet
		}
		if err != nil {
			return nil, nil, err
		}
		if is {
			return &hosts[i], labels, nil
		}
	}
	return nil, nil, nil
}
