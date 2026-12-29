package call

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/words"
)

// Passed is a request a module's program wrote, for the engine to sign and send.
type Passed struct {
	Method string

	// URL is whole, its query included.
	URL string

	// As names what signs it, and Agent whose own credential that is where it
	// signs with an agent's.
	As, Agent string

	// Where are the words it goes out for, by name, where what signs it takes any
	// ([module.Auth.Where]).
	Where map[string]string

	Header http.Header

	// Body is what is sent but for the files in it, each of which has its place there.
	Body  []byte
	Files []Placed

	// InURL and InBody are the blanks in both, in their order: ids that nobody knows yet. A
	// request goes out only once it has none ([Passed.Filled]).
	InURL, InBody []Blank

	// Writing is asked before a request leaves that may change something at the
	// vendor, and an error from it keeps the request here. Nil lets each leave.
	Writing func() error

	// Brought is what an earlier request of the same run brought for a place, nil
	// for none: it is sealed by then, and what is stored may not hold it yet.
	Brought func(place string) (string, bool)

	// Room is asked, as an answer comes in, whether that much of it may be held,
	// and its error ends the reading. The next try's answer begins at nothing.
	Room func(bytes int) error

	// Quiet is the address as it may be logged and told, nil where that is all of it but
	// the query.
	Quiet func(address string) string
}

// Unsent is a request of a program's that is not sent and never will be as it is.
type Unsent struct{ Why string }

// Error is why, for whoever wrote the program.
func (e *Unsent) Error() string { return e.Why }

func unsent(format string, args ...any) error { return &Unsent{Why: fmt.Sprintf(format, args...)} }

// Pass sends a program's request as [Caller.Send] sends a definition's: signed,
// held back while the vendor asks to wait, and made again where that is safe.
//
// IT ANSWERS WHATEVER THE VENDOR SAID, a no included: what a no means to the
// question is the program's to say. An error is a request that got no answer, a
// [module.Missing], an [Unsent], or the vendor's no to the credential that it was to be
// signed with ([Unissued]).
func (c *Caller) Pass(ctx context.Context, r Passed) (*Answer, error) {
	answer, err := c.pass(ctx, r, true)
	if answer != nil {
		return answer, nil
	}
	return nil, err
}

// Make sends a program's request that somebody allowed. THE ENGINE READS ITS ANSWER, so a
// no is an [Error], as [Caller.Send] has it. It is a write whatever program.reads says of its
// like, so one that got no answer is never sent again.
func (c *Caller) Make(ctx context.Context, r Passed) (*Answer, error) {
	answer, err := c.pass(ctx, r, false)
	if err != nil {
		return nil, err
	}
	return answer, nil
}

// pass sends r. passed is that the program reads the answer itself.
func (c *Caller) pass(ctx context.Context, r Passed, passed bool) (*Answer, error) {
	u, given, o, err := c.leaves(ctx, r, passed)
	if err != nil {
		return nil, err
	}
	done := func() {}
	defer func() { done() }()
	return c.send(ctx, o, func() (*prepared, error) {
		if len(r.Files) > 0 { // Read once: another try sends the same.
			body, sent, err := r.whole(ctx)
			if err != nil {
				return nil, err
			}
			r.Body, r.Files, done = body, nil, sent
		}
		return c.countersign(ctx, r, u, given, o, passed)
	})
}

// leaves is r once it may leave: a request this module may make at all, and one that its
// question lets change something where it does.
func (c *Caller) leaves(ctx context.Context, r Passed, passed bool) (u *url.URL, given bool, o outgoing, err error) {
	if u, given, err = c.judge(ctx, r); err != nil {
		return nil, false, outgoing{}, err
	}
	company := c.values(ctx, nil, For{Agent: r.Agent, brought: r.Brought})
	// A FILE IS GIVEN TO THE VENDOR, whatever the definition says of such a request.
	writes := !passed || len(r.Files) > 0 || c.def.Writes(module.Sent{Method: r.Method, URL: u, Body: r.Body}, company)
	if writes && r.Writing != nil {
		if err = r.Writing(); err != nil {
			return nil, false, outgoing{}, err
		}
	}
	return u, given, outgoing{method: r.Method, shown: shown(u, r.Quiet), account: c.account(r.As, r.Agent), writes: writes}, nil
}

// Recording gives the answer that somebody wrote down to a request, as [Caller.Show] draws it.
type Recording func(Drawn) (*http.Response, error)

// PassRecorded is what [Caller.Pass] would make of the vendor's answer to r, had it given the
// one of from. It signs and sends nothing, and asks nobody for a credential.
func (c *Caller) PassRecorded(ctx context.Context, r Passed, from Recording) (*Answer, error) {
	answer, err := c.recorded(ctx, r, true, from)
	if answer != nil {
		return answer, nil
	}
	return nil, err
}

// MakeRecorded is the same of [Caller.Make].
func (c *Caller) MakeRecorded(ctx context.Context, r Passed, from Recording) (*Answer, error) {
	answer, err := c.recorded(ctx, r, false, from)
	if err != nil {
		return nil, err
	}
	return answer, nil
}

func (c *Caller) recorded(ctx context.Context, r Passed, passed bool, from Recording) (*Answer, error) {
	u, given, o, err := c.leaves(ctx, r, passed)
	if err != nil {
		return nil, err
	}
	drawn, err := c.Show(ctx, r)
	if err != nil {
		return nil, err
	}
	resp, err := from(*drawn)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	p := &prepared{method: r.Method, to: u, given: given, shown: o.shown, writes: o.writes, account: o.account,
		room: r.Room, passed: passed, quiet: r.Quiet}
	answer, failed := c.weigh(p, resp, c.now(), &Error{Method: p.method, Address: p.shown, Outcome: module.Down})
	if failed != nil { // Never as it is: a nil one would be an error that is there.
		return answer, failed
	}
	return answer, nil
}

// Show is r as [Caller.Make] would send it, and sends nothing. Its error is a request that
// never would be.
func (c *Caller) Show(ctx context.Context, r Passed) (*Drawn, error) {
	marks := r.marks()
	u, _, err := c.judge(ctx, r.Filled(func(of string) string { return marks[of] }))
	if err != nil {
		return nil, err
	}
	if a := c.auths[r.As]; a != nil {
		if _, _, err = bodyFor(a, r.Filled(some).Body); err != nil {
			return nil, err
		}
	}
	address := u.String()
	for of, mark := range marks {
		address = strings.ReplaceAll(address, mark, Blank{Of: of}.words())
	}
	d := &Drawn{Method: r.Method, Address: address, As: r.As, Where: r.Where, Own: c.SignsForAgent(r.As), Header: map[string]string{},
		Body: r.drawn(), Files: r.Files, Blanks: slices.Concat(r.InURL, r.InBody)}
	for name := range r.Header {
		d.Header[name] = r.Header.Get(name)
	}
	return d, nil
}

// legible is a body as somebody reads it: one that is no text is told by its digest, which
// is another for every other body.
func legible(body []byte) string {
	if utf8.Valid(body) {
		return string(body)
	}
	return fmt.Sprintf("(%d bytes that are no text, SHA-256 %x)", len(body), sha256.Sum256(body))
}

// judge is where r goes, once it is a request this module may make at all.
func (c *Caller) judge(ctx context.Context, r Passed) (u *url.URL, given bool, err error) {
	a := c.auths[r.As]
	switch {
	case len(r.InURL)+len(r.InBody) > 0:
		return nil, false, unsent("the request needs {%s}, which nobody knows", r.Wants()[0])
	case a == nil && r.As != module.Nobody:
		return nil, false, unsent("the request goes out as %q, and may go out as %s", r.As,
			words.Or(append(slices.Sorted(maps.Keys(c.auths)), module.Nobody)))
	case a == nil && len(r.Where) > 0:
		return nil, false, unsent("the request goes out as %q and has words under where, which only an auth takes", r.As)
	case r.Agent == "" && c.SignsForAgent(r.As):
		return nil, false, unsent("the request goes out as %q, which signs with an agent's own, and names no agent", r.As)
	case a != nil && len(a.Form)+len(a.JSON) > 0 && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		return nil, false, unsent("the request goes out as %q, which adds to a body, and a %s has none", r.As, r.Method)
	case a != nil && len(a.Form)+len(a.JSON) > 0 && len(r.Files) > 0:
		return nil, false, unsent("the request goes out as %q, which adds to a body, and to none with a file in it", r.As)
	}
	var files int64
	for _, f := range r.Files {
		if files += f.Size; files > MaxFileBytes {
			return nil, false, unsent("the request has files of more than %d MiB together", MaxFileBytes>>20)
		}
	}
	for name, all := range r.Header {
		if fault := module.HeaderFault(name); fault != "" {
			return nil, false, unsent("the header %q %s", name, fault)
		}
		if slices.ContainsFunc(all, unprintable) {
			return nil, false, unsent("the header %s holds a line break or another control character", name)
		}
	}
	u, err = url.Parse(r.URL)
	switch {
	case err != nil:
		return nil, false, unsent("the address is none: %s", bare(err))
	case u.User != nil, u.Fragment != "", u.Host == "":
		return nil, false, unsent("the address must be a host, a path and a query, and nothing else")
	case module.Steps(u.Path):
		return nil, false, unsent("the address has a part of its path that is only dots")
	}
	reaches, given, err := c.def.Reaches(u, c.values(ctx, nil, For{}))
	switch {
	case err != nil:
		return nil, false, fmt.Errorf("%s: the hosts: %w", c.connection, err)
	case !reaches:
		return nil, false, unsent("the module may not send anything to %s://%s: its hosts don't list it", u.Scheme, u.Host)
	}
	if a != nil {
		if err = a.Chosen(r.Where); err != nil {
			return nil, false, unsent("the request %s", err)
		}
		if name := clash(a, r, u); name != "" {
			return nil, false, unsent("the request writes %q itself, which %q adds", name, a.Name)
		}
		if err = wire(a, u); err != nil {
			return nil, false, err
		}
		at, err := c.def.AtHost(u, c.values(ctx, nil, For{}))
		if err != nil {
			return nil, false, fmt.Errorf("%s: the hosts: %w", c.connection, err)
		}
		for _, name := range a.HostLabels() {
			if _, there, _ := at("host." + name); !there {
				return nil, false, unsent("the request goes out as %q, which signs for the %s in a host's name, and %s has none", a.Name, name, u.Host)
			}
		}
	}
	return u, given, nil
}

// clash is what a program's request and its auth both write, empty for nothing.
func clash(a *module.Auth, r Passed, u *url.URL) string {
	query := u.Query()
	for _, f := range a.Query {
		if query.Has(f.Name) {
			return f.Name
		}
	}
	for _, name := range a.Writes() {
		if len(r.Header.Values(name)) > 0 {
			return name
		}
	}
	return ""
}

// countersign is a program's request signed, ready to go out.
func (c *Caller) countersign(ctx context.Context, r Passed, u *url.URL, given bool, o outgoing, passed bool) (*prepared, error) {
	to := *u // which the next try begins with again
	p := &prepared{
		method: r.Method, to: &to, given: given, writes: o.writes, account: o.account,
		header: r.Header.Clone(), body: r.Body, room: r.Room, passed: passed, quiet: r.Quiet,
	}
	if p.header == nil {
		p.header = http.Header{}
	}
	values, a := c.values(ctx, p, For{Agent: r.Agent, brought: r.Brought}), c.auths[r.As]
	if a != nil {
		var err error
		if values, err = c.def.AtHost(u, module.With(r.Where, values)); err != nil {
			return nil, fmt.Errorf("the hosts: %w", err)
		}
		form, object, err := bodyFor(a, r.Body)
		if err != nil {
			return nil, err
		}
		body, err := c.sign(a, p, values, url.Values{}, form, object)
		if err != nil {
			return nil, fmt.Errorf("signing it as %s: %w", a.Name, err)
		}
		switch {
		case len(a.JSON) > 0:
			if p.body, err = encoded(body); err != nil {
				return nil, err
			}
		case len(a.Form) > 0:
			p.body = []byte(form.Encode())
		}
	}
	return c.finish(a, p, values)
}

// bodyFor is a program's body taken apart, for an auth that adds to it.
func bodyFor(a *module.Auth, body []byte) (form url.Values, object any, err error) {
	form = url.Values{}
	switch {
	case len(a.JSON) > 0:
		members := map[string]any{}
		if len(body) > 0 {
			var ok bool
			if members, ok = module.Decode(string(body)).(map[string]any); !ok {
				return nil, nil, unsent("the request goes out as %q, which adds to a JSON object, and its body is none", a.Name)
			}
		}
		for _, f := range a.JSON {
			if _, taken := members[f.Name]; taken {
				return nil, nil, unsent("the request writes %q itself, which %q adds", f.Name, a.Name)
			}
		}
		return form, members, nil
	case len(a.Form) > 0:
		if form, err = url.ParseQuery(string(body)); err != nil {
			return nil, nil, unsent("the request goes out as %q, which adds to a form, and its body is none", a.Name)
		}
		for _, f := range a.Form {
			if form.Has(f.Name) {
				return nil, nil, unsent("the request writes %q itself, which %q adds", f.Name, a.Name)
			}
		}
	}
	return form, nil, nil
}
