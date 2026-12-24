package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/iam"
)

// HOW THE ENGINE DOES A THING BY ITSELF: the request a person's click makes,
// sent in process through the handler the API port serves (ADR-3361).

// Never a call into the route's service: that would be a second door beside
// the guard, the authority row, the drain gate and the audit, each to be
// remembered again for every act the engine is ever given. Sent as a request,
// what the engine may do alone is decided where everything else is
// ([authz.AloneOf]'s rows), and its audit line is the route's own.

// It presents NO credential. What the guard reads is a context mark only this
// file sets, so no header, cookie or token off the wire is ever the engine, and
// there is nothing to steal. A request the engine's own principal makes is
// refused every surface a grant is ([AssistRefusedPath]) and every path no row
// decides ([Unguarded]).

// ErrNoEngineRoute reports a request naming a path the engine's own requests
// never reach.
var ErrNoEngineRoute = errors.New("auth: no route of the engine's own requests")

// EngineRequests sends the engine's own requests through the API's own handler,
// in process.
type EngineRequests struct {
	as iam.Principal
	to boundHandler
}

// NewEngineRequests builds the sender of as's requests. It refuses a principal
// that is not the engine's own: a sender that could act as a person or a
// credential would be a credential of theirs nobody issued.
func NewEngineRequests(as iam.Principal) (*EngineRequests, error) {
	if err := as.Validate(); err != nil {
		return nil, fmt.Errorf("auth: the engine's own requests: %w", err)
	}
	if as.Kind != iam.KindEngine || as.Via != "" {
		return nil, fmt.Errorf("auth: the engine's own requests are made as the engine, not as %s (%s)",
			as.Login, as.Kind)
	}
	return &EngineRequests{as: as}, nil
}

// Bind installs the handler every request is served by: the API's own, once,
// from api.New.
func (e *EngineRequests) Bind(h http.Handler) error {
	return e.to.bind("the engine's own requests", h)
}

// Do sends r as the engine and answers what the chain answered, read to r's own
// bound ([exec.Request.Bound]). An error is a request that could not be sent at
// all, a path the engine's own requests never reach among them
// ([ErrNoEngineRoute]); every answer the chain gave, a refusal included, is a
// response.
func (e *EngineRequests) Do(ctx context.Context, r exec.Request) (exec.Response, error) {
	h, err := e.to.bound()
	if err != nil {
		return exec.Response{}, err
	}
	if AssistRefusedPath(r.Path) || Unguarded(r.Path) {
		return exec.Response{}, fmt.Errorf("%w: %s", ErrNoEngineRoute, r.Path)
	}
	return sendInProcess(ctx, h, r, func(ctx context.Context) context.Context {
		return context.WithValue(ctx, engineRequestKey{}, e.as)
	}, "")
}

// engineRequestKey carries the principal of a request [EngineRequests.Do]
// built. UNEXPORTED, and that is the whole guarantee, as [inProcessKey]'s is.
type engineRequestKey struct{}

// engineRequestOf is the principal ctx's request is made as, where the engine
// made it.
func engineRequestOf(ctx context.Context) (iam.Principal, bool) {
	p, ok := ctx.Value(engineRequestKey{}).(iam.Principal)
	return p, ok
}
