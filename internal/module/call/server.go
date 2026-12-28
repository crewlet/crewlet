package call

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/redact"
)

// Server is one agent's way to one of the vendor's own MCP servers: an
// [http.RoundTripper] that signs each request as the definition says, with what
// is stored as it is sent, and dials as the rest of the connection's requests.
//
// A COMPARABLE VALUE: two are equal while the same agent reaches the same
// address with the same stored credentials, so whoever holds a session knows
// when it is another's. A credential the engine fetches is renewed within one.
type Server struct {
	caller *Caller
	of     *module.Server
	agent  string

	address string
	from    [sha256.Size]byte
}

// ErrNotServed says that agents have a server only under another answer than the
// connection's, so none of theirs reaches it.
var ErrNotServed = errors.New("the module has this server for other connections")

// Server is agent's way to s. It fails with a [module.Missing] where the agent
// or the company has not filled in what s needs, or where the address is one
// that an answer of theirs has none of, and with [ErrNotServed].
func (c *Caller) Server(ctx context.Context, s *module.Server, agent string) (Server, error) {
	out := Server{caller: c, of: s, agent: agent}
	values := module.Values(func(place string) (any, bool, error) { return c.value(ctx, nil, For{Agent: agent}, place) })
	if served, err := c.def.Served(s, values); err != nil {
		return Server{}, fmt.Errorf("%s: whether it has %s: %w", c.connection, s.Name, err)
	} else if !served {
		return Server{}, ErrNotServed
	}
	address, err := s.URL.Address(values)
	if err != nil {
		return Server{}, fmt.Errorf("%s: the address of %s: %w", c.connection, s.Name, err)
	}
	out.address = address
	places := s.URL.Places()
	for _, f := range s.Meta {
		places = append(places, f.Value.Places()...)
	}
	out.from, err = c.digest(ctx, c.filledWith(places, s.As), values, func(place string) error { return c.absentAt(place, values) })
	if err != nil {
		return Server{}, fmt.Errorf("%s: signing in to %s: %w", c.connection, s.Name, err)
	}
	return out, nil
}

// Address is where the server is.
func (s Server) Address() string { return s.address }

// RoundTrip sends req signed. A credential the engine had fetched, and the
// vendor no longer takes, is fetched anew and the request sent once more, and so is
// the token of a person's sign-in: a
// server that refuses who asks has done nothing of what was asked.
//
// A redirect is handed back as it came, for the client to judge, and A REQUEST
// TO ANOTHER HOST IS REFUSED, however it came about: signed, it would hand the
// agent's credential to whoever the server named.
func (s Server) RoundTrip(req *http.Request) (*http.Response, error) {
	if at, err := url.Parse(s.address); err != nil || req.URL.Scheme != at.Scheme || req.URL.Host != at.Host {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, fmt.Errorf("%s: %s is not where %s is, so nothing is sent there", s.caller.connection, req.URL.Host, s.of.Name)
	}
	var body []byte
	if req.Body != nil {
		var err error
		body, err = io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
	}
	for renewed := false; ; renewed = true {
		out, p, err := s.signed(req.Context(), req, body)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", s.caller.connection, err)
		}
		client := s.caller.public
		if p.given {
			client = s.caller.given
		}
		resp, err := cmp.Or(client.Transport, httpx.Transport()).RoundTrip(out)
		if err != nil {
			return nil, err
		}
		s.caller.compare(p, resp.Header, s.caller.now(), s.caller.def.Answers.Read(resp.StatusCode, module.Doc{}))
		if resp.StatusCode == http.StatusUnauthorized && !renewed && p.forget(req.Context()) {
			_ = resp.Body.Close()
			continue
		}
		return p.withheld(resp), nil
	}
}

// signed is req with what the server's auth adds.
func (s Server) signed(ctx context.Context, req *http.Request, body []byte) (*http.Request, *prepared, error) {
	c, out := s.caller, req.Clone(ctx)
	body, err := s.about(ctx, body)
	if err != nil {
		return nil, nil, err
	}
	given, err := c.def.Theirs(s.of.URL, c.values(ctx, nil, For{Agent: s.agent}))
	if err != nil {
		return nil, nil, fmt.Errorf("the address: %w", err)
	}
	p := &prepared{method: out.Method, to: out.URL, header: out.Header, body: body, given: given}
	if a := c.auths[s.of.As]; a != nil {
		values, query := c.values(ctx, p, For{Agent: s.agent}), url.Values{}
		if len(a.Query) > 0 {
			// Among the client's own, whatever that says under the same name.
			query, out.URL.RawQuery = out.URL.Query(), ""
		}
		_, err := c.sign(a, p, values, query, url.Values{}, nil)
		if err == nil && a.SigV4 != nil {
			err = c.signWhole(a.SigV4, p, values)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("signing it as %s: %w", a.Name, err)
		}
	}
	out.Host = out.URL.Host // as it is signed
	out.Body, out.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	if len(body) == 0 {
		out.Body, out.GetBody = http.NoBody, nil
	}
	return out, p, nil
}

// about is body with the server's meta in each message that asks or tells something: one,
// or a list of them. Anything else goes out as it came.
func (s Server) about(ctx context.Context, body []byte) ([]byte, error) {
	if len(s.of.Meta) == 0 {
		return body, nil
	}
	meta := map[string]any{}
	values := s.caller.values(ctx, nil, For{Agent: s.agent})
	for _, f := range s.of.Meta {
		text, there, err := f.Value.Text(values)
		if err != nil {
			return nil, fmt.Errorf("the meta %s: %w", f.Name, err)
		}
		if there {
			meta[f.Name] = text
		}
	}
	decoded, changed := module.Decode(string(body)), false
	messages, many := decoded.([]any)
	if !many {
		messages = []any{decoded}
	}
	for _, m := range messages {
		if message, ok := m.(map[string]any); ok && message["method"] != nil {
			changed = addMeta(message, meta) || changed
		}
	}
	if !changed {
		return body, nil
	}
	return encoded(decoded)
}

// addMeta puts meta in message, but for what its client says itself.
func addMeta(message, meta map[string]any) (changed bool) {
	params, ok := message["params"].(map[string]any)
	if !ok {
		if message["params"] != nil {
			return false // a list, which has no place for it
		}
		params = map[string]any{}
	}
	own, ok := params["_meta"].(map[string]any)
	if !ok {
		own = map[string]any{}
	}
	for name, v := range meta {
		if _, said := own[name]; !said {
			own[name], changed = v, true
		}
	}
	if changed {
		params["_meta"], message["params"] = own, params
	}
	return changed
}

// withheld is resp without the secrets its request carried.
func (p *prepared) withheld(resp *http.Response) *http.Response {
	if len(p.secrets) == 0 || resp.Body == nil {
		return resp
	}
	resp.Header.Del("Content-Length")
	resp.ContentLength = -1
	resp.Body = &withholding{
		known: redact.NewKnown(p.secrets, maxAnswer), from: bufio.NewReader(resp.Body), body: resp.Body,
	}
	return resp
}

// withholding takes secrets out of an answer A LINE AT A TIME, for one that is
// a stream of events, each a line, has no end to wait for.
type withholding struct {
	known *redact.Known
	from  *bufio.Reader
	body  io.Closer
	line  []byte
	err   error
}

// Read implements [io.Reader].
func (w *withholding) Read(b []byte) (int, error) {
	for len(w.line) == 0 {
		if w.err != nil {
			return 0, w.err
		}
		w.next()
	}
	n := copy(b, w.line)
	w.line = w.line[n:]
	return n, nil
}

// next reads the next line.
func (w *withholding) next() {
	var line []byte
	for {
		part, err := w.from.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > maxAnswer {
			w.err = fmt.Errorf("the answer is longer than the %d MB this build reads", maxAnswer>>20)
			return
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			w.err = err
			break
		}
	}
	if w.known.Within(line) {
		line = []byte(w.known.Replace(string(line), Withheld))
	}
	w.line = line
}

// Close implements [io.Closer].
func (w *withholding) Close() error { return w.body.Close() }
