package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"go.opentelemetry.io/otel/trace"

	"github.com/crewlet/crewlet/internal/api/opkey"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/modelnote"
)

// HOW AN ASSISTANT TOOL CALL IS SENT: in process, through the very handler the
// API port serves (ADR-0050).

// Not a loopback call: a request to api.port would make the grant a network
// credential a local process or proxy log could capture, and would depend on
// the bind address, TLS and listener partition, which differ on exactly the
// hardened deployment binding loopback behind a proxy. In process, the request
// meets the same page policy, guard, cross-site check, drain gate, route and
// authority row as a click, and the grant never crosses a socket.

// The request carries the grant as its bearer, the in-process marker only this
// file sets, the JSON body, an approved write's operation key and the caller's
// trace span. NO cookie and NO Origin, so nothing ambient authenticates it. It
// is built on a fresh context holding only the caller's cancellation, deadline
// and span, so no value the turn's own request was resolved with (principal,
// session, Tier A marker) reaches a handler beside what the guard composes.

// ErrForeignGrant reports a grant these delegations did not mint. The
// orchestrator holds only [exec.Grant]; anything else it hands back is refused
// before a request is built.
var ErrForeignGrant = errors.New("auth: the grant was not minted by this node's assistant delegations")

// ErrUnbound reports an in-process sender no API handler has been bound to.
var ErrUnbound = errors.New("auth: the in-process sender is bound to no API handler")

// boundHandler is the API's own handler as an in-process sender holds it: bound
// once, from api.New, so the chain a request meets is the chain a click meets.
type boundHandler struct {
	mu      sync.RWMutex
	handler http.Handler
}

// bind installs h, once, for the sender whose names.
func (b *boundHandler) bind(whose string, h http.Handler) error {
	if h == nil {
		return fmt.Errorf("auth: %s was bound to no handler", whose)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.handler != nil {
		return fmt.Errorf("auth: %s is already bound to a handler", whose)
	}
	b.handler = h
	return nil
}

// bound is the handler installed, or [ErrUnbound].
func (b *boundHandler) bound() (http.Handler, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.handler == nil {
		return nil, ErrUnbound
	}
	return b.handler, nil
}

// Dispatcher serves an assistant tool call through the API's own handler, in
// process.
type Dispatcher struct {
	delegations *Delegations
	to          boundHandler
}

var _ exec.Dispatcher = (*Dispatcher)(nil)

// NewDispatcher builds the dispatcher for the grants d mints.
func NewDispatcher(d *Delegations) *Dispatcher { return &Dispatcher{delegations: d} }

// Bind installs the handler every call is served by: the API's own, once, from
// api.New, so the chain a call meets is the chain a click meets.
func (d *Dispatcher) Bind(h http.Handler) error {
	if d.delegations == nil {
		return errors.New("auth: the assistant's dispatcher has no delegations to " +
			"send grants for")
	}
	return d.to.bind("the assistant's dispatcher", h)
}

// Delegations is the minter whose grants this dispatcher sends, for the wiring
// that checks the two belong together.
func (d *Dispatcher) Delegations() *Delegations { return d.delegations }

// Do sends r through the API's handler as the person g was derived for, and
// answers what the chain answered, read to at most [exec.MaxResponseBytes], or
// [exec.PreviewMaxResponseBytes] for a preview's read ([exec.Request.ReadLimit]).
//
// An error is a request that could not be sent at all: a grant these
// delegations did not mint, a handler not yet bound, a request that is not
// one, or a context already done. Every answer the chain gave, a refusal
// included, is a [exec.Response].
func (d *Dispatcher) Do(ctx context.Context, g exec.Grant, r exec.Request) (exec.Response, error) {
	held, ok := g.(*grant)
	if !ok || held == nil || held.issuer == nil || held.issuer != d.delegations {
		return exec.Response{}, ErrForeignGrant
	}
	h, err := d.to.bound()
	if err != nil {
		return exec.Response{}, err
	}
	return sendInProcess(ctx, h, r, withInProcess, held.token)
}

// sendInProcess serves r through h on a fresh context mark has marked as its
// sender's own, presenting bearer where one is given, and answers what the
// chain answered: the one way a request the engine builds reaches its API,
// whoever it is made as.
func sendInProcess(ctx context.Context, h http.Handler, r exec.Request,
	mark func(context.Context) context.Context, bearer string) (exec.Response, error) {

	if err := ctx.Err(); err != nil {
		return exec.Response{}, err
	}
	u, err := r.URL()
	if err != nil {
		return exec.Response{}, fmt.Errorf("auth: an in-process call: %w", err)
	}
	if len(r.Body) > AssistMaxBody {
		return exec.Response{}, fmt.Errorf("auth: an in-process call's body is %d bytes, "+
			"over the %d a request may carry", len(r.Body), AssistMaxBody)
	}

	reqCtx, cancel := detached(ctx)
	defer cancel()
	// THE MODEL'S HALF OF A REFUSAL, heard in process only: the route
	// answers the person's words, and tells the tool's sentence here for
	// the model that made this request (internal/modelnote).
	reqCtx, note := modelnote.Expect(reqCtx)
	if r.Spend != nil {
		// THE TURN'S ATTRIBUTION AND METER, in process only, for a route that
		// calls a model on the turn's behalf ([exec.Request.Spend]).
		reqCtx = auxspend.WithUse(reqCtx, *r.Spend)
	}
	req, err := http.NewRequestWithContext(mark(reqCtx), r.Method, u.String(),
		bytes.NewReader(r.Body))
	if err != nil {
		return exec.Response{}, fmt.Errorf("auth: build an in-process call: %w", err)
	}
	req.RequestURI = u.RequestURI()
	req.RemoteAddr = "inproc"
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if len(r.Body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if r.IdempotencyKey != "" {
		req.Header.Set(opkey.Header, r.IdempotencyKey)
	}
	if r.IfMatch != "" {
		if !exec.ValidEntityTag(r.IfMatch) {
			return exec.Response{}, fmt.Errorf("auth: an in-process call's If-Match %q is "+
				"not one strong entity tag", r.IfMatch)
		}
		req.Header.Set("If-Match", r.IfMatch)
	}
	if r.IfNoneMatch != "" {
		if r.IfNoneMatch != exec.AnyRepresentation || r.IfMatch != "" {
			return exec.Response{}, fmt.Errorf("auth: an in-process call's If-None-Match %q "+
				"is not the create-only %q, or rides beside an If-Match", r.IfNoneMatch,
				exec.AnyRepresentation)
		}
		req.Header.Set("If-None-Match", r.IfNoneMatch)
	}

	out := newCapture(r.Bound())
	if err := serve(reqCtx, h, out, req); err != nil {
		return exec.Response{}, err
	}
	resp := out.response()
	resp.ModelDetail = note.Said()
	return resp, nil
}

// detached is a fresh context carrying only ctx's cancellation, deadline and
// trace span: nothing ctx's own request was resolved with.
func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	base := trace.ContextWithSpan(context.Background(), trace.SpanFromContext(ctx))
	cancelDeadline := context.CancelFunc(func() {})
	if deadline, ok := ctx.Deadline(); ok {
		base, cancelDeadline = context.WithDeadline(base, deadline)
	}
	out, cancel := context.WithCancelCause(base)
	stop := context.AfterFunc(ctx, func() { cancel(context.Cause(ctx)) })
	return out, func() { stop(); cancel(nil); cancelDeadline() }
}

// serve runs h for one in-process request, and turns a handler's panic into an
// error, as net/http's server turns one into a closed connection: in process,
// a panic would otherwise end the turn's goroutine and the engine with it. ctx
// is the request's own context, the one a panic is logged under. The handler is
// the API's whole chain, whose outermost wrapping has already told [panics].
func serve(ctx context.Context, h http.Handler, w http.ResponseWriter, r *http.Request) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			log.ErrorContext(ctx, "api_in_process_handler_panicked",
				"route", r.URL.Path, "panic", fmt.Sprint(recovered))
			err = fmt.Errorf("auth: the handler for %s panicked", r.URL.Path)
		}
	}()
	h.ServeHTTP(w, r)
	return nil
}

// capture is an in-memory [http.ResponseWriter] that keeps at most limit
// bytes of the body and says when it cut one.
type capture struct {
	header    http.Header
	status    int
	body      bytes.Buffer
	limit     int
	truncated bool
}

func newCapture(limit int) *capture { return &capture{header: http.Header{}, limit: limit} }

func (c *capture) Header() http.Header { return c.header }

func (c *capture) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
}

// Write keeps what fits and reports every byte written, so a handler is never
// told its answer failed because the reader stops listening early.
func (c *capture) Write(p []byte) (int, error) {
	c.WriteHeader(http.StatusOK)
	if room := c.limit - c.body.Len(); len(p) > room {
		c.body.Write(p[:max(room, 0)])
		c.truncated = true
		return len(p), nil
	}
	c.body.Write(p)
	return len(p), nil
}

func (c *capture) response() exec.Response {
	status := c.status
	if status == 0 {
		status = http.StatusOK
	}
	return exec.Response{Status: status, Header: c.header.Clone(),
		Body: bytes.Clone(c.body.Bytes()), Truncated: c.truncated}
}
