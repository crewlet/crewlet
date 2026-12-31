package setupapi

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/setup"
)

// Checking an integration because a person asked: the read-only pass, made on
// this node's own time and read from the fleet's status.
//
// ANSWERED BEFORE THE APP IS. An app that gives no answer keeps a pass for as
// long as [setup.PassDeadline], and whoever holds the request open (a page, a
// proxy) gives up first, on the engine, which is well. So the route says since
// when a look is the one asked for, and the check has ended once the status has
// such a look ([CheckAsked]).

// CheckBound is the longest a check is at work after its answer: the wait for
// another writer, which holds the surface no longer than its lease, and then the
// check's own hold, its record included. The dashboard follows one for as long
// (`CHECK_BOUND_MS`, held by TestTheDashboardFollowsACheckToItsEnd).
const CheckBound = 2 * setup.LeaseTTL

// pressedTogether is how long before a press a look may have begun and still be
// the one it asks for. Longer than two pages take to press at once and than two
// nodes' clocks differ, and shorter than anybody takes to change something at an
// app and come back to press.
const pressedTogether = 2 * time.Second

// CheckAsked is what `check` is answered with: the first look that began no
// earlier than Since is the check, and it has ended once the status's
// `last_attempt_at` is one. A whole second, as that is sent.
type CheckAsked struct {
	Since time.Time `json:"since"`
}

var (
	// errLookedSince is a check not made because another writer's look, begun
	// since it was asked for, has ended.
	errLookedSince = errors.New("setupapi: a look at the integration that began since the check was asked for has ended")
	// errStopping is why a check was cut off, or not begun.
	errStopping = errors.New("setupapi: this node is stopping")
)

// check serves POST /setup/integrations/{kind}/check.
func (s *Service) check(w http.ResponseWriter, r *http.Request) {
	kind, _, ok := s.passOf(w, r)
	if !ok {
		return
	}
	by := attributionOf(r)
	asked := CheckAsked{Since: s.now().UTC().Truncate(time.Second).Add(-pressedTogether)}
	// NOTHING BEGINS WHERE THE STATUS CAN'T BE READ: whoever asked would wait for an
	// end that nobody can see.
	_, err := s.currentState(r.Context(), kind)
	if err == nil && !s.checks.start(r.Context(), kind, asked.Since, func(ctx context.Context, since func() time.Time) {
		s.look(ctx, kind, since, s.readOnlyInput(setup.CauseCheck, by))
	}) {
		err = errStopping
	}
	if err != nil {
		log.ErrorContext(r.Context(), "setup_check_not_started", "integration", kind,
			"error", err.Error(), "by", by.Name, "operator", by.OperatorID)
		detail := "What Crewlet knows of this integration could not be read, so nothing was checked. Try again."
		if errors.Is(err, errStopping) {
			detail = "This node is stopping, so nothing was checked. Try again in a moment."
		}
		httpjson.UnavailableWith(w, httpjson.CodeUnavailable, authz.RetryUndecidedSeconds,
			httpjson.Detail{"detail": detail})
		return
	}
	httpjson.Write(w, http.StatusAccepted, asked)
}

// look makes the check of kind that was asked for, as soon as no other writer holds
// the surface.
//
// A LOOK THAT BEGAN SINCE IS THE CHECK, so two people who ask at once, on one node or
// two, have the app asked once. One at work as the check was asked for is not: it may
// have read, a minute ago, what the person has just put right.
func (s *Service) look(ctx context.Context, kind integration.Kind, since func() time.Time, in setup.PassInput) {
	waited, stop := context.WithTimeout(ctx, setup.LeaseTTL)
	defer stop()
	for {
		run, err := s.runHeld(ctx, kind, in, since)
		var unread leaseUnread
		switch {
		case errors.Is(err, errSurfaceHeld), errors.As(err, &unread):
			select {
			case <-time.After(surfaceRetryEvery):
				continue
			case <-waited.Done():
			}
			if errors.Is(context.Cause(ctx), errStopping) {
				return // whoever holds the surface looks at it
			}
			log.WarnContext(ctx, "setup_check_not_made", "integration", kind, "error", err.Error(),
				"by", in.By.Name, "detail", "the reconcile loop looks at the integration when it is due")
		case errors.Is(err, errLookedSince), errors.Is(err, errStopping):
			log.InfoContext(ctx, "setup_check_left", "integration", kind, "reason", err.Error(),
				"by", in.By.Name)
		case err != nil:
			log.ErrorContext(ctx, "setup_pass_failed", "integration", kind, "error", err.Error(),
				"by", in.By.Name, "operator", in.By.OperatorID)
		default:
			log.InfoContext(ctx, "setup_pass_ran", "integration", kind, "run", run.ID, "read_only", true,
				"findings", len(run.Findings), "by", in.By.Name, "operator", in.By.OperatorID)
		}
		return
	}
}

// Stop cuts off every check this node is making and waits for each to give its
// surface back, for as long as ctx allows; none starts after. A check writes
// nothing at an app, so nothing is left half done, and the integration is due at
// once for the loop ([Service.cutOff]).
func (s *Service) Stop(ctx context.Context) { s.checks.stop(ctx) }

// checks are the checks this node is making for whoever asked. THEIR LIFETIME IS
// THE SURFACE'S, not the request's, and [Service.Stop] ends it: one nobody can
// stop would hold its lease, and ask the coordination store, past the engine.
type checks struct {
	mu      sync.Mutex
	stopped bool
	making  map[*checking]struct{}
	running sync.WaitGroup
}

// checking is one check on its way: of what, since when a look is it, whether its
// own has begun, and how to end it.
type checking struct {
	kind  integration.Kind
	since time.Time
	begun bool
	cut   context.CancelCauseFunc
}

// start runs look on its own, unless a check of kind is waiting here for its turn,
// which is then this one too: so one is at work and one waits at most, however often
// it is asked for. False on a node that is stopping.
//
// look calls since once, as its turn comes: the check is closed to later presses then.
func (c *checks) start(ctx context.Context, kind integration.Kind, since time.Time,
	look func(ctx context.Context, since func() time.Time),
) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return false
	}
	for at := range c.making {
		if at.kind == kind && !at.begun {
			at.since = since
			return true
		}
	}
	ctx, cut := context.WithCancelCause(context.WithoutCancel(ctx))
	one := &checking{kind: kind, since: since, cut: cut}
	if c.making == nil {
		c.making = map[*checking]struct{}{}
	}
	c.making[one] = struct{}{}
	c.running.Go(func() {
		defer func() {
			cut(nil)
			c.mu.Lock()
			defer c.mu.Unlock()
			delete(c.making, one)
		}()
		look(ctx, func() time.Time {
			c.mu.Lock()
			defer c.mu.Unlock()
			one.begun = true
			return one.since
		})
	})
	return true
}

// stop is [Service.Stop].
func (c *checks) stop(ctx context.Context) {
	c.mu.Lock()
	c.stopped = true
	for one := range c.making {
		one.cut(errStopping)
	}
	c.mu.Unlock()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		c.running.Wait()
	}()
	select {
	case <-ended:
	case <-ctx.Done():
		log.WarnContext(ctx, "setup_checks_still_running", "detail", "a check did not end within "+
			"the shutdown's grace, so its integration is held until its lease lapses")
	}
}
