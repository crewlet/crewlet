package call

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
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

	// Base sends the requests of the connection this one rests on, where the definition is
	// a product's. What that keeps is so fetched and held once for all that rest on it.
	Base *Caller

	// SignIn is how the company's sign-in stands, where a person of it signs in at the
	// vendor ([module.Definition.SignIn]). It is asked for every request, and answers nil
	// where nobody did. Nil itself is for a caller that nobody can sign in for.
	SignIn func(ctx context.Context) (*SignIn, error)

	// NotYet reports whether a vendor's no to a credential for agent says nothing yet:
	// a change of what it may do is still being applied there, or it never got in. Nil
	// where nobody can tell, and a no is then a no.
	NotYet func(ctx context.Context, agent string) (bool, error)

	// Keeper keeps what is fetched with a value that works once ([module.Issued.Next]). Nil
	// is for a caller that only looks, perhaps with what nobody saved: it uses none up.
	Keeper Keeper

	// HTTP takes the place of the engine's own clients, for a test that
	// brings its vendor.
	HTTP *http.Client
}

// Caller sends one connection's requests. It is safe for concurrent use.
type Caller struct {
	def        *module.Definition
	connection string
	stored     func(ctx context.Context, agent, place string) (any, bool, error)
	base       *Caller // nil for a module's own
	signIn     func(ctx context.Context) (*SignIn, error)
	notYet     func(ctx context.Context, agent string) (bool, error)
	keeper     Keeper
	auths      map[string]*module.Auth

	// public reaches public addresses alone, for a host the definition
	// names, and given whatever a person of the company gave.
	public, given *http.Client

	limit httpx.RateLimit
	now   func() time.Time
	pause func(context.Context, time.Duration) error

	fetches fetches

	mu     sync.Mutex
	held   map[string]time.Time // an account, and until when its vendor asked it to wait
	unkept map[string]*unkept   // by the name it is to be kept under
	clock  Clock
}

// New makes a caller.
func New(o Options) (*Caller, error) {
	if o.Definition == nil || o.Connection == "" || o.Stored == nil {
		return nil, errors.New("call: a caller needs a definition, the connection's name and what is stored for it")
	}
	if (o.Definition.Base != nil) != (o.Base != nil) {
		return nil, errors.New("call: a product's caller needs that of the connection it rests on, and no other has one")
	}
	c := &Caller{
		def: o.Definition, connection: o.Connection, stored: o.Stored, base: o.Base,
		signIn: o.SignIn, notYet: o.NotYet, keeper: o.Keeper, auths: map[string]*module.Auth{},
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

	// brought is what stands before the stored value in a place
	// ([Passed.Brought]).
	brought func(place string) (string, bool)

	// spends is the company's setting that the request uses up ([Error.Spent]).
	spends string
}

// Signing is f with values standing in their places (`agent.token`) before what is stored
// there: what somebody signed in with before.
func (f For) Signing(values map[string]string) For {
	before := f.brought
	f.brought = func(place string) (string, bool) {
		v, there := values[place]
		if !there && before != nil {
			return before(place)
		}
		return v, there
	}
	return f
}

// Send sends r and answers a yes. Anything else is an [Error], or, where a
// value the request needs is not there, a [module.Missing] and nothing sent.
func (c *Caller) Send(ctx context.Context, r *module.Request, to For) (*Answer, error) {
	// The address as the file wrote it: until it is prepared nothing is filled in.
	o := outgoing{method: r.Method, shown: r.URL.String(), account: c.account(r.As, to.Agent), writes: r.Writes}
	answer, err := c.send(ctx, o, func() (*prepared, error) { return c.prepare(ctx, r, to) })
	if err != nil {
		return nil, err
	}
	return answer, nil
}

// outgoing is a request before it is prepared.
type outgoing struct {
	method, shown, account string
	writes                 bool
}

// send sends what prepare makes, which it asks for each try: what signs a request
// may be another by the next. The answer is there where the vendor gave one, though
// the error says that it is no yes.
func (c *Caller) send(ctx context.Context, o outgoing, prepare func() (*prepared, error)) (*Answer, error) {
	waits, again, renewed := 0, 0, false
	for {
		if err := c.clear(ctx, o); err != nil {
			return nil, err
		}
		p, err := prepare()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", c.connection, err)
		}
		answer, failed := c.once(ctx, p)
		if failed == nil {
			return answer, nil
		}
		switch {
		case failed.Outcome == module.Refused && !renewed && p.forget(ctx):
			renewed = true
			continue
		case failed.Outcome == module.Busy:
			c.hold(o.account, failed.Wait)
			if c.limit.WaitOut(ctx, waits, failed.Wait) == nil {
				waits++
				continue
			}
		case failed.Outcome == module.Down && !o.writes && again < len(pauses):
			if c.pause(ctx, pauses[again]) == nil {
				again++
				continue
			}
		}
		return answer, failed
	}
}

// account is who the vendor sees asking: an auth, and the agent it signs for
// where it signs with an agent's own.
func (c *Caller) account(as, agent string) string {
	if c.SignsForAgent(as) {
		return as + " " + agent
	}
	return as
}

// SignsForAgent reports whether an auth signs with an agent's own.
func (c *Caller) SignsForAgent(as string) bool {
	a := c.auths[as]
	return a != nil && a.ForAgent()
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

// clear waits until the vendor lets the request's account ask, or says that this
// call cannot.
func (c *Caller) clear(ctx context.Context, o outgoing) error {
	for n := 0; ; n++ {
		c.mu.Lock()
		wait := c.held[o.account].Sub(c.now())
		c.mu.Unlock()
		if wait <= 0 {
			return nil
		}
		if err := c.limit.WaitOut(ctx, n, wait); err != nil {
			return &Error{Method: o.method, Address: o.shown, Outcome: module.Busy, Wait: wait, Err: err}
		}
	}
}

// once is one try. It has an answer where the vendor gave one, whatever that says.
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
	failed := &Error{Method: p.method, Address: p.shown, Outcome: module.Down, Spent: p.spends, SignIn: len(p.tokens) > 0}
	resp, sent, err := c.deliver(ctx, p)
	came := c.now()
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
	return c.weigh(p, resp, came, failed)
}

// SendRecorded is what [Caller.Send] would make of resp, had the vendor given it to r. It
// signs and sends nothing, and asks nobody for a credential.
func (c *Caller) SendRecorded(ctx context.Context, r *module.Request, to For, resp *http.Response) (*Answer, error) {
	p, err := c.fill(ctx, r, to, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.connection, err)
	}
	answer, failed := c.weigh(p, resp, c.now(), &Error{Method: p.method, Address: p.shown, Outcome: module.Down, Spent: p.spends})
	if failed != nil {
		return nil, failed
	}
	return answer, nil
}

// weigh reads the vendor's answer to p, which came at came, and says by the definition what
// it is. failed is what is known of a no so far.
func (c *Caller) weigh(p *prepared, resp *http.Response, came time.Time, failed *Error) (*Answer, *Error) {
	failed.Status = resp.StatusCode
	raw, err := io.ReadAll(io.LimitReader(&roomed{from: resp.Body, room: p.room}, maxAnswer+1))
	full, isFull := errors.AsType[*noRoom](err)
	switch {
	case isFull:
		// No fault of the vendor's, and it would be as long again.
		failed.Outcome, failed.Unsure, failed.Err = module.Wrong, p.writes, full.why
		return nil, failed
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
	doc := module.Doc{Header: func(name string) (string, bool) {
		all := resp.Header.Values(name)
		return strings.Join(all, ", "), len(all) > 0
	}}
	if !p.passed || c.def.Answers.ReadsBody() {
		doc.Body = module.DecodeAnswer(text)
	}
	answer := &Answer{Status: resp.StatusCode, Doc: doc, Body: text, Header: p.withholdHeader(resp.Header),
		Outcome: c.def.Answers.Read(resp.StatusCode, doc)}
	c.compare(p, resp.Header, came, answer.Outcome)
	if answer.Outcome == module.Yes {
		return answer, nil
	}
	failed.Outcome, failed.Says = answer.Outcome, c.says(resp, doc, text)
	// What it may do is the product's to ask for, and whether it is taken the base's.
	failed.OfBase = p.ofBase && failed.Outcome == module.Refused
	failed.page = httpx.IsPage(resp.Header.Get("Content-Type"), text)
	if len(text) <= maxNo {
		failed.answer = answer
	}
	switch failed.Outcome {
	case module.Down:
		failed.Unsure = p.writes
	case module.Busy:
		wait, said := c.def.Answers.Wait(doc, c.now())
		if !said {
			wait = httpx.DefaultRetryAfter
		}
		failed.Wait, answer.Wait = wait, wait
	}
	return answer, failed
}

// roomed reads an answer for as long as there is room to hold it, nil being any.
type roomed struct {
	from io.Reader
	room func(bytes int) error
	read int
}

type noRoom struct{ why error }

func (n *noRoom) Error() string { return n.why.Error() }

func (r *roomed) Read(p []byte) (int, error) {
	n, err := r.from.Read(p)
	if r.read += n; n > 0 && r.room != nil {
		if why := r.room(r.read); why != nil {
			return n, &noRoom{why}
		}
	}
	return n, err
}

// says is the vendor's sentence about its answer, from where the definition
// says it stands, or whatever of the answer reads as one.
func (c *Caller) says(resp *http.Response, doc module.Doc, text string) string {
	if said, ok := c.def.Answers.Says.Read(doc); ok {
		return httpx.Refusal("text/plain", []byte(said))
	}
	return httpx.Refusal(resp.Header.Get("Content-Type"), []byte(text))
}

// deliver sends p and follows what may be followed. sent says that some of it
// went out, after which nobody can say that it was not done.
func (c *Caller) deliver(ctx context.Context, p *prepared) (resp *http.Response, sent bool, err error) {
	var wrote atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteHeaders: func() { wrote.Store(true) }})
	req, err := http.NewRequestWithContext(ctx, p.method, p.to.String(), bytes.NewReader(p.body))
	if err != nil {
		return nil, false, err
	}
	req.Header = p.header
	client := c.public
	if p.given {
		client = c.given
	}
	for hops := 0; ; hops++ {
		resp, err = patient(client, len(p.body)).Do(req)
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
		if p.bound { // what signs it is good for its own address alone
			return nil, false, nil
		}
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

// withholdHeader is an answer's headers without the secrets the request carried.
func (p *prepared) withholdHeader(h http.Header) http.Header {
	out := make(http.Header, len(h))
	for name, all := range h {
		for _, v := range all {
			out.Add(name, p.withhold([]byte(v)))
		}
	}
	return out
}

// Withheld stands in an answer for a secret the engine holds.
const Withheld = "[withheld]"

// withhold is an answer without the secrets the request carried.
func (p *prepared) withhold(raw []byte) string {
	known := redact.NewKnown(p.secrets, len(raw))
	if !known.Within(raw) {
		return string(raw)
	}
	return known.Replace(string(raw), Withheld)
}
