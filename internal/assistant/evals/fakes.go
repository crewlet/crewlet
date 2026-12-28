package evals

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/chain"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// Grant is a grant handle as a suite holds one: an id, an expiry, and a
// sentinel token the suite may plant to prove it never reaches a record, a
// log or a prompt.
type Grant struct {
	GrantID   uuid.UUID
	ExpiresAt time.Time
	Token     string
}

var _ exec.Grant = Grant{}

// ID implements [exec.Grant].
func (g Grant) ID() uuid.UUID { return g.GrantID }

// Expires implements [exec.Grant].
func (g Grant) Expires() time.Time { return g.ExpiresAt }

// Dispatcher answers each request with what its handler says and records
// every request with the grant it rode, so a suite asserts the assistant
// reached its tools as requests and nothing else.
type Dispatcher struct {
	Handler func(exec.Request) exec.Response

	mu   sync.Mutex
	sent []Sent
}

// Sent is one request a dispatcher was handed.
type Sent struct {
	Grant   uuid.UUID
	Request exec.Request
}

var _ exec.Dispatcher = (*Dispatcher)(nil)

// Do implements [exec.Dispatcher].
func (d *Dispatcher) Do(ctx context.Context, g exec.Grant, r exec.Request) (exec.Response, error) {
	if err := ctx.Err(); err != nil {
		return exec.Response{}, err
	}
	d.mu.Lock()
	d.sent = append(d.sent, Sent{Grant: g.ID(), Request: r})
	d.mu.Unlock()
	resp := exec.Response{Status: http.StatusNotFound,
		Body: []byte(`{"error":"not_found","message":"There is no such record here."}`)}
	if d.Handler != nil {
		resp = d.Handler(r)
	}
	// CUT AS THE REAL DISPATCHER CUTS ([exec.Request.Bound]), so a suite
	// whose handler answers a long record meets the bound a turn would.
	if bound := r.Bound(); len(resp.Body) > bound {
		resp.Body, resp.Truncated = resp.Body[:bound], true
	}
	if resp.Status == http.StatusNotFound && r.Method == http.MethodGet && r.Path == "/org" {
		// THE COMPANY EVERY RIG RUNS IN, for a handler that names no chart
		// of its own: on UTC, with no seats, which is what a task's preview
		// reads its clock and its seat names from.
		return JSON(map[string]any{"timezone": "UTC"}), nil
	}
	if resp.Status == http.StatusNotFound && r.Method == http.MethodGet && r.Path == "/viewer" {
		// AND THE PERSON EVERY RIG ASKS AS, for a handler that names none:
		// a seat whose team owns the RIG project and space, which is where a
		// create's preview resolves a project or container its call omits.
		return JSON(map[string]any{"handle": "rig", "project": "RIG", "space": "RIG"}), nil
	}
	return resp, nil
}

// Sent is every request the dispatcher was handed.
func (d *Dispatcher) Sent() []Sent {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.sent)
}

// JSON is a 200 answer carrying v.
func JSON(v any) exec.Response {
	raw, _ := json.Marshal(v)
	return exec.Response{Status: http.StatusOK, Header: http.Header{}, Body: raw}
}

// Revoker records every grant and turn revoked.
type Revoker struct {
	mu     sync.Mutex
	grants []uuid.UUID
	turns  []uuid.UUID
	// grew is closed on the next revoke, so a suite waiting in
	// [Revoker.Await] wakes when one lands. Nil until a suite waits.
	grew chan struct{}
}

var _ assistant.Revoker = (*Revoker)(nil)

// Revoke implements [assistant.Revoker].
func (r *Revoker) Revoke(id uuid.UUID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.grants = append(r.grants, id)
	if r.grew != nil {
		close(r.grew)
		r.grew = nil
	}
}

// Await reports whether grant id is revoked within the wait.
func (r *Revoker) Await(id uuid.UUID, within time.Duration) bool {
	deadline := time.NewTimer(within)
	defer deadline.Stop()
	for {
		r.mu.Lock()
		if slices.Contains(r.grants, id) {
			r.mu.Unlock()
			return true
		}
		if r.grew == nil {
			r.grew = make(chan struct{})
		}
		grew := r.grew
		r.mu.Unlock()
		select {
		case <-grew:
		case <-deadline.C:
			return false
		}
	}
}

// RevokeTurn implements [assistant.Revoker].
func (r *Revoker) RevokeTurn(turn uuid.UUID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.turns = append(r.turns, turn)
}

// RevokedTurn reports whether every grant of a turn was ended.
func (r *Revoker) RevokedTurn(turn uuid.UUID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Contains(r.turns, turn)
}

// Revoked reports whether a grant was revoked.
func (r *Revoker) Revoked(id uuid.UUID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Contains(r.grants, id)
}

// Catalogue offers a fixed list of tools to everybody.
type Catalogue []catalog.Tool

// Offered implements [assistant.Catalogue].
func (c Catalogue) Offered(iam.Principal, []string) []catalog.Tool { return slices.Clone(c) }

// Models answers with one model: a scripted [Model] in a suite, or a real
// providers.llm entry when `crewlet assistant eval -model` measures one.
type Models struct {
	Provider llm.Provider
	Key      string
	Err      error
	// Images is whether the model takes images.
	Images bool
	// Search is whether the model's harness has a search-only run.
	Search bool
	// Title and Summary answer the two calls a conversation makes in the
	// background where set, so a case's scripted or measured rounds are its
	// turns' own; nil answers from Provider.
	Title, Summary llm.Provider
	// Boxed is run with its runs in box, for a suite about a node that makes them. nil
	// makes none, and nothing is said of one.
	Boxed func(run llm.Provider, box *assistant.Box) llm.Provider
	// Expected hears that a question is on its way; nil is told nothing.
	Expected func()
}

// Expect implements [assistant.Models].
func (m Models) Expect() {
	if m.Expected != nil {
		m.Expected()
	}
}

// ReadsImages implements [assistant.Models].
func (m Models) ReadsImages() bool { return m.Images && m.Err == nil }

// Searches implements [assistant.Models].
func (m Models) Searches() bool { return m.Search && m.Err == nil }

// Model implements [assistant.Models].
func (m Models) Model(ctx context.Context, _ iam.Principal, use auxspend.Use,
	box *assistant.Box) (llm.Provider, string, error) {
	if m.Err != nil {
		return nil, "", m.Err
	}
	// A CALL BESIDE THE ROUNDS IS HELD ON THE TURN'S METER, as the engine's
	// seam holds it before the call (internal/engine's recordedProvider).
	if use.Budget != nil {
		if err := use.Budget.Held(ctx); err != nil {
			return nil, "", err
		}
	}
	provider := m.Provider
	switch {
	case use.Purpose == types.AuxAssistantTitle && m.Title != nil:
		provider = m.Title
	case use.Purpose == types.AuxAssistantSummary && m.Summary != nil:
		provider = m.Summary
	}
	if box != nil && m.Boxed != nil {
		provider = m.Boxed(provider, box)
	}
	return provider, m.Key, nil
}

// HeldSummary answers every summary call with the same words: a call no turn
// makes, which is neither a case's to measure nor its script's to play.
type HeldSummary struct{}

// Model implements [llm.Provider].
func (HeldSummary) Model() string { return "held-summary" }

// Complete implements [llm.Provider].
func (HeldSummary) Complete(context.Context, llm.Request) (*llm.Completion, error) {
	return &llm.Completion{Content: "An earlier part of this conversation.", Model: "held-summary",
		StopReason: llm.StopEnd}, nil
}

// Unready implements [assistant.Models] the engine's way: the model's own
// verdict, so a model that knows it would fail says so.
func (m Models) Unready(ctx context.Context) error {
	if m.Provider == nil {
		return nil
	}
	return chain.Unready(ctx, []llm.Provider{m.Provider})
}

// Budget hands every turn one meter, or none.
type Budget struct {
	M assistant.Meter
	// Err is what every meter is refused with, nil for none: a held company
	// ([assistant.Held]) or a hold not read yet.
	Err error
}

// Meter implements [assistant.Budget].
func (b Budget) Meter(context.Context, iam.Principal) (assistant.Meter, error) {
	if b.Err != nil {
		return nil, b.Err
	}
	return b.M, nil
}

// Audit keeps every event published.
type Audit struct {
	mu     sync.Mutex
	events []*events.Event
	hold   chan struct{}
	// grew is closed on the next publish, so a suite waiting in [Audit.Await]
	// wakes when a record lands rather than polling for it. Nil until a
	// suite waits.
	grew chan struct{}
}

// Hold makes every publish wait until release closes (or its context ends),
// so a suite can act while a runner is still tearing down.
func (a *Audit) Hold(release chan struct{}) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.hold = release
}

// Publish implements [assistant.AuditPublisher].
func (a *Audit) Publish(ctx context.Context, _ string, ev *events.Event) error {
	a.mu.Lock()
	hold := a.hold
	a.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, ev)
	if a.grew != nil {
		close(a.grew)
		a.grew = nil
	}
	return nil
}

// Await returns every event published once there are at least n, waiting
// up to `within` for them, and false with what there is if they never come.
//
// A TURN'S AUDIT RECORD LANDS AFTER ITS STREAM ENDS: the runner tells the
// person first and publishes the record after the done frame (assistant's
// turn.go), so a suite that read [Audit.Events] the moment it saw done raced
// the runner, and on a loaded runner read nothing at all.
func (a *Audit) Await(n int, within time.Duration) ([]*events.Event, bool) {
	deadline := time.NewTimer(within)
	defer deadline.Stop()
	for {
		a.mu.Lock()
		if len(a.events) >= n {
			out := slices.Clone(a.events)
			a.mu.Unlock()
			return out, true
		}
		if a.grew == nil {
			a.grew = make(chan struct{})
		}
		grew := a.grew
		a.mu.Unlock()
		select {
		case <-grew:
		case <-deadline.C:
			return a.Events(), false
		}
	}
}

// Events is every event published.
func (a *Audit) Events() []*events.Event {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.events)
}

// Metrics records nothing a suite asserts on.
type Metrics struct{}

// Add implements [assistant.Metrics].
func (Metrics) Add(string, uint64, metrics.Attrs) {}

// Observe implements [assistant.Metrics].
func (Metrics) Observe(string, time.Duration, metrics.Attrs) {}

// Set implements [assistant.Metrics].
func (Metrics) Set(string, float64, metrics.Attrs) {}

// Hold is a company's hold a suite sets and lifts ([assistant.Hold]).
type Hold struct {
	// Now is the clock a lift is stamped by: the rig's, so the service's
	// grace after it is judged on one clock.
	Now func() time.Time

	mu       sync.Mutex
	reason   string
	err      error
	lifted   chan struct{}
	liftedAt time.Time
}

// Set holds the company for reason; "" lifts the hold, closing what a waiting
// resume waits on.
func (h *Hold) Set(reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case reason != "" && h.lifted == nil:
		h.lifted = make(chan struct{})
	case reason == "" && h.lifted != nil:
		close(h.lifted)
		h.lifted = nil
		if h.Now != nil {
			h.liftedAt = h.Now()
		}
	}
	h.reason = reason
}

// Unread makes the hold one this node has not read, answering err.
func (h *Hold) Unread(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.err = err
}

// Held implements [assistant.Hold].
func (h *Hold) Held() (string, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return "", false, h.err
	}
	return h.reason, h.reason != "", nil
}

// LiftedAt implements [assistant.Hold].
func (h *Hold) LiftedAt() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.liftedAt
}

// Lifted implements [assistant.Hold].
func (h *Hold) Lifted() <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lifted == nil {
		done := make(chan struct{})
		close(done)
		return done
	}
	return h.lifted
}
