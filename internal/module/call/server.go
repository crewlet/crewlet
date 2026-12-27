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
	"slices"
	"strings"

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

// Server is agent's way to s. It fails with a [module.Missing] where the agent
// or the company has not filled in what s needs, or where the address is one
// that an answer of theirs has none of.
func (c *Caller) Server(ctx context.Context, s *module.Server, agent string) (Server, error) {
	out := Server{caller: c, of: s, agent: agent}
	values := module.Values(func(place string) (any, bool, error) { return c.value(ctx, nil, For{Agent: agent}, place) })
	address, err := s.URL.Address(values)
	if err != nil {
		return Server{}, fmt.Errorf("%s: the address of %s: %w", c.connection, s.Name, err)
	}
	out.address = address
	h := sha256.New()
	seen := map[string]bool{}
	var add func(places []string) error
	add = func(places []string) error {
		for _, place := range places {
			if seen[place] {
				continue
			}
			seen[place] = true
			// NOTHING IS FETCHED HERE: a credential the vendor issues is told
			// apart by what it is asked for with.
			if _, kept := c.def.Find(place); kept != nil && kept.Issued != nil {
				if err := add(c.filledWith(kept.Issued.Request.Places(), kept.Issued.Request.As)); err != nil {
					return err
				}
				continue
			}
			v, ok, err := values(place)
			if err == nil && !ok {
				err = c.absentAt(place, values)
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(h, "%q %t %q\n", place, ok, fmt.Sprint(v))
		}
		return nil
	}
	if err := add(c.filledWith(s.URL.Places(), s.As)); err != nil {
		return Server{}, fmt.Errorf("%s: signing in to %s: %w", c.connection, s.Name, err)
	}
	out.from = [sha256.Size]byte(h.Sum(nil))
	return out, nil
}

// Address is where the server is.
func (s Server) Address() string { return s.address }

// RoundTrip sends req signed. A credential the engine had fetched, and the
// vendor no longer takes, is fetched anew and the request sent once more: a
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
		if resp.StatusCode == http.StatusUnauthorized && len(p.fetched) > 0 && !renewed {
			_ = resp.Body.Close()
			s.caller.fetches.drop(p.fetched)
			continue
		}
		return p.withheld(resp), nil
	}
}

// signed is req with what the server's auth adds.
func (s Server) signed(ctx context.Context, req *http.Request, body []byte) (*http.Request, *prepared, error) {
	c, to := s.caller, For{Agent: s.agent}
	p := &prepared{header: http.Header{}, given: !strings.HasPrefix(s.of.URL.String(), "https://")}
	out := req.Clone(ctx)
	if a := c.auths[s.of.As]; a != nil {
		values := module.Values(func(place string) (any, bool, error) { return c.value(ctx, p, to, place) })
		query := url.Values{}
		if _, err := c.sign(a, p, values, query, url.Values{}, nil); err != nil {
			return nil, nil, fmt.Errorf("signing it as %s: %w", a.Name, err)
		}
		if len(query) > 0 {
			all := out.URL.Query()
			for name, of := range query {
				all[name] = of
			}
			out.URL.RawQuery = all.Encode()
		}
	}
	for name, all := range p.header {
		out.Header[name] = slices.Clone(all)
	}
	out.Body, out.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	if len(body) == 0 {
		out.Body, out.GetBody = http.NoBody, nil
	}
	return out, p, nil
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
		line = []byte(w.known.Replace(string(line), "[withheld]"))
	}
	w.line = line
}

// Close implements [io.Closer].
func (w *withholding) Close() error { return w.body.Close() }
