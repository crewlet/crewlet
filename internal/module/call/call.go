package call

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/redact"
)

var log = logging.Get("module.call")

const (
	// Timeout bounds one try, its answer read whole. An agent or a person
	// waits on it, and a vendor that has not answered in half a minute has
	// lost the request more often than it is still at it.
	Timeout = 30 * time.Second

	// maxAnswer bounds an answer. It is decoded without a shape, which holds
	// several times its size in memory, and no page a definition asks for
	// comes near it: a hundred issues with long descriptions are one or two.
	maxAnswer = 8 << 20

	// maxHops is how many redirects one try follows.
	maxHops = 5

	// maxHold bounds how long a vendor's wait keeps others from asking. The
	// windows vendors count in are an hour at most, so a longer one is a
	// header misread, and must not shut a connection for a year.
	maxHold = time.Hour
)

// errAstray is a redirect that is not followed.
var errAstray = errors.New("it was sent on where no request follows")

// pauses are what a read waits before each further try: long enough for one
// server's restart to be another's turn, short enough for a caller to wait out.
var pauses = []time.Duration{500 * time.Millisecond, 2 * time.Second}

// Options are what a [Caller] is made of.
type Options struct {
	Definition *module.Definition

	// Connection is the key under `integrations` whose requests these are.
	Connection string

	// Stored gives what a person filled in or the engine keeps for a place,
	// as it was stored: the agent's own, or the company's where agent is
	// empty. It is asked for every request, so a key replaced counts at once.
	Stored func(ctx context.Context, agent, place string) (any, bool, error)

	// HTTP takes the place of the engine's own clients, for a test that
	// brings its vendor.
	HTTP *http.Client
}

// Caller sends one connection's requests. It is safe for concurrent use.
type Caller struct {
	def        *module.Definition
	connection string
	stored     func(ctx context.Context, agent, place string) (any, bool, error)
	auths      map[string]*module.Auth

	// public reaches public addresses alone, for a host the definition
	// names, and given whatever a person of the company gave.
	public, given *http.Client

	limit httpx.RateLimit
	now   func() time.Time
	pause func(context.Context, time.Duration) error

	fetches fetches

	mu   sync.Mutex
	held map[string]time.Time // an account, and until when its vendor asked it to wait
}

// New makes a caller.
func New(o Options) (*Caller, error) {
	if o.Definition == nil || o.Connection == "" || o.Stored == nil {
		return nil, errors.New("call: a caller needs a definition, the connection's name and what is stored for it")
	}
	c := &Caller{
		def: o.Definition, connection: o.Connection, stored: o.Stored, auths: map[string]*module.Auth{},
		public: unfollowed(httpx.Guarded(Timeout)), given: unfollowed(httpx.Client(Timeout)),
		limit: httpx.VendorRateLimit(), now: time.Now, pause: httpx.Sleep,
		held: map[string]time.Time{},
	}
	if o.HTTP != nil {
		c.public, c.given = unfollowed(o.HTTP), unfollowed(o.HTTP)
	}
	for i := range o.Definition.Auths {
		c.auths[o.Definition.Auths[i].Name] = &o.Definition.Auths[i]
	}
	return c, nil
}

// unfollowed is client handing every redirect back, for [Caller.deliver] to
// judge: net/http's own following keeps the headers it does not know for keys.
func unfollowed(client *http.Client) *http.Client {
	own := *client
	own.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &own
}

// For is whose request it is, and what was asked.
type For struct {
	// Agent is the agent's handle, and empty for the company's own request.
	Agent string

	// Args are a tool's arguments, which its caller has held to the
	// definition's list.
	Args map[string]any
}

// Send sends r and answers a yes. Anything else is an [Error], or, where a
// value the request needs is not there, a [module.Missing] and nothing sent.
func (c *Caller) Send(ctx context.Context, r *module.Request, to For) (*Answer, error) {
	account := c.account(r, to)
	waits, again, renewed := 0, 0, false
	for {
		if err := c.clear(ctx, r, account); err != nil {
			return nil, err
		}
		p, err := c.prepare(ctx, r, to)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", c.connection, err)
		}
		answer, failed := c.once(ctx, p)
		if failed == nil {
			return answer, nil
		}
		switch {
		case ctx.Err() != nil:
			return nil, failed
		case failed.Outcome == module.Refused && len(p.fetched) > 0 && !renewed:
			c.fetches.drop(p.fetched)
			renewed = true
			continue
		case failed.Outcome == module.Busy:
			c.hold(account, failed.Wait)
			if c.limit.WaitOut(ctx, waits, failed.Wait) == nil {
				waits++
				continue
			}
		case failed.Outcome == module.Down && !r.Writes && again < len(pauses):
			if c.pause(ctx, pauses[again]) == nil {
				again++
				continue
			}
		}
		return nil, failed
	}
}

// account is who the vendor sees asking: an auth, and the agent it signs for
// where it signs with an agent's own.
func (c *Caller) account(r *module.Request, to For) string {
	if a := c.auths[r.As]; a != nil && slices.ContainsFunc(a.Places(), func(place string) bool { return strings.HasPrefix(place, "agent.") }) {
		return r.As + " " + to.Agent
	}
	return r.As
}

// hold keeps account from asking until wait is over.
func (c *Caller) hold(account string, wait time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	for a, until := range c.held {
		if !until.After(now) {
			delete(c.held, a)
		}
	}
	c.held[account] = now.Add(min(wait, maxHold))
}

// clear waits until the vendor lets account ask, or says that this call cannot.
func (c *Caller) clear(ctx context.Context, r *module.Request, account string) error {
	for n := 0; ; n++ {
		c.mu.Lock()
		wait := c.held[account].Sub(c.now())
		c.mu.Unlock()
		if wait <= 0 {
			return nil
		}
		if err := c.limit.WaitOut(ctx, n, wait); err != nil {
			// The address as the file wrote it: nothing is filled in yet.
			return &Error{Method: r.Method, Address: r.URL.String(), Outcome: module.Busy, Wait: wait, Err: err}
		}
	}
}

// once is one try.
func (c *Caller) once(ctx context.Context, p *prepared) (*Answer, *Error) {
	began := c.now()
	answer, failed := c.read(ctx, p)
	var status int
	outcome := module.Yes
	if failed != nil {
		status, outcome = failed.Status, failed.Outcome
	} else {
		status = answer.Status
	}
	log.DebugContext(ctx, "a module's request", "connection", c.connection, "method", p.method, "address", p.shown,
		"account", p.account, "status", status, "outcome", outcome, "took", c.now().Sub(began))
	return answer, failed
}

func (c *Caller) read(ctx context.Context, p *prepared) (*Answer, *Error) {
	failed := &Error{Method: p.method, Address: p.shown, Outcome: module.Down}
	resp, sent, err := c.deliver(ctx, p)
	switch {
	case errors.Is(err, errAstray), errors.Is(err, httpx.ErrNotPublic):
		// It leads there the next time too, and nothing was done.
		failed.Err, failed.Outcome = bare(err), module.Wrong
		return nil, failed
	case err != nil:
		failed.Err, failed.Unsure = bare(err), p.writes && sent
		return nil, failed
	}
	defer func() { _ = resp.Body.Close() }()
	failed.Status = resp.StatusCode
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	switch {
	case err != nil:
		failed.Err, failed.Unsure = fmt.Errorf("the answer broke off: %w", bare(err)), p.writes
		return nil, failed
	case len(raw) > maxAnswer:
		// Asked again it is as long again, so this is no fault of the moment.
		failed.Outcome, failed.Unsure = module.Wrong, p.writes
		failed.Err = fmt.Errorf("the answer is longer than the %d MB this build reads", maxAnswer>>20)
		return nil, failed
	}
	text := p.withhold(raw)
	doc := module.Doc{Body: decode(text), Header: func(name string) (string, bool) {
		all := resp.Header.Values(name)
		return strings.Join(all, ", "), len(all) > 0
	}}
	if failed.Outcome = c.def.Answers.Read(resp.StatusCode, doc); failed.Outcome == module.Yes {
		return &Answer{Status: resp.StatusCode, Doc: doc, Body: text}, nil
	}
	failed.Says = c.says(resp, doc, text)
	switch failed.Outcome {
	case module.Down:
		failed.Unsure = p.writes
	case module.Busy:
		wait, said := c.def.Answers.Wait(doc, c.now())
		if !said {
			wait = httpx.DefaultRetryAfter
		}
		failed.Wait = wait
	}
	return nil, failed
}

// says is the vendor's sentence about its answer, from where the definition
// says it stands, or whatever of the answer reads as one.
func (c *Caller) says(resp *http.Response, doc module.Doc, text string) string {
	if said, ok := c.def.Answers.Says.First(doc); ok && !c.def.Answers.Says.IsZero() {
		return httpx.Refusal("text/plain", []byte(said))
	}
	return httpx.Refusal(resp.Header.Get("Content-Type"), []byte(text))
}

// deliver sends p and follows what may be followed. sent says that some of it
// went out, after which nobody can say that it was not done.
func (c *Caller) deliver(ctx context.Context, p *prepared) (resp *http.Response, sent bool, err error) {
	var wrote atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteHeaders: func() { wrote.Store(true) }})
	req, err := http.NewRequestWithContext(ctx, p.method, p.address, bytes.NewReader(p.body))
	if err != nil {
		return nil, false, err
	}
	req.Header = p.header
	client := c.public
	if p.given {
		client = c.given
	}
	for hops := 0; ; hops++ {
		resp, err = client.Do(req)
		if err != nil {
			return nil, wrote.Load(), err
		}
		next, elsewhere, err := follow(resp, req, p)
		if err != nil || next == nil {
			if err != nil {
				_ = resp.Body.Close()
			}
			return resp, wrote.Load(), err
		}
		_ = resp.Body.Close()
		if hops == maxHops {
			return nil, true, fmt.Errorf("%w: more than %d times in a row", errAstray, maxHops)
		}
		if elsewhere {
			client = c.public
		}
		req = next
	}
}

// follow is the request a redirect asks for, nil where the answer stands as it
// is. elsewhere says that it goes to an address the vendor chose.
func follow(resp *http.Response, req *http.Request, p *prepared) (next *http.Request, elsewhere bool, err error) {
	keeps := resp.StatusCode == http.StatusTemporaryRedirect || resp.StatusCode == http.StatusPermanentRedirect
	moved := resp.StatusCode == http.StatusMovedPermanently || resp.StatusCode == http.StatusFound || resp.StatusCode == http.StatusSeeOther
	reads := req.Method == http.MethodGet || req.Method == http.MethodHead
	if !keeps && (!moved || !reads) {
		return nil, false, nil
	}
	to, err := resp.Location()
	if err != nil {
		return nil, false, nil //nolint:nilerr // An answer that names no address is read as it came.
	}
	if to.Scheme == req.URL.Scheme && to.Host == req.URL.Host {
		next, err = http.NewRequestWithContext(req.Context(), req.Method, to.String(), bytes.NewReader(p.body))
		if err == nil {
			next.Header = req.Header
		}
		return next, false, err
	}
	switch {
	case !reads:
		return nil, false, nil
	case to.Scheme != "https":
		return nil, false, fmt.Errorf("%w: to an address without TLS", errAstray)
	}
	next, err = http.NewRequestWithContext(req.Context(), req.Method, to.String(), nil)
	if err == nil {
		next.Header.Set("Accept", p.header.Get("Accept"))
		next.Header.Set("User-Agent", userAgent)
	}
	return next, true, err
}

// bare is a transport's error without the address net/http puts before it,
// whose query can hold a key.
func bare(err error) error {
	if wrapped, ok := errors.AsType[*url.Error](err); ok {
		return wrapped.Err
	}
	return err
}

// decode is text as JSON, and nil where it is none. A number keeps its digits:
// an id of eighteen is not the same id as a float.
func decode(text string) any {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return nil
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil
	}
	return v
}

// withhold is an answer without the secrets the request carried.
func (p *prepared) withhold(raw []byte) string {
	known := redact.NewKnown(p.secrets, len(raw))
	if !known.Within(raw) {
		return string(raw)
	}
	return known.Replace(string(raw), "[withheld]")
}
