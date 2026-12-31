package stream

import (
	"context"
	"net/http"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/iam"
)

// HoldOptions is what a held request decides beside its credential.
type HoldOptions struct {
	// Recheck decides the request's own verb again, as the principal just
	// decided (in ctx), after each decision that keeps the principal and each
	// published company that keeps its seat: where a socket decides its watch
	// again. A refusal ends the hold refused, with [authz.RefusalFields]'
	// status, code and detail; an unknown keeps it, as a socket keeps its
	// watch, since nothing was learned against the decision that admitted it.
	// Nil decides nothing beside the credential.
	Recheck func(ctx context.Context) authz.Decision
	// Kept tells the request's surface its hold was decided again and kept, as
	// the principal just decided (in ctx): after each decision that keeps the
	// principal (at the opening, an identity move, or the credential's own end
	// while the guard still serves it) and each published company that keeps
	// its seat, once Recheck, where given, kept it too, allowed or unknown. It
	// decides what the surface shows its reader, never whether it reads, so it
	// ends nothing, and a panic in it is contained. Nil tells nothing.
	Kept func(ctx context.Context)
}

// Held is one request held open past its answer, decided as a socket is until
// its holder releases it ([Service.Hold]).
type Held struct {
	// done is closed once the credential has ended the hold, ending set
	// before it is.
	done   chan struct{}
	ending Ending

	// stop ends the deciding goroutine, and gone is closed once that
	// goroutine has left the registry and ended.
	stop context.CancelFunc
	gone chan struct{}
}

// Hold decides a request held open past its answer as a socket is decided
// (lifetime.go): its credential as the guard resolved r, decided again by what
// ends it and at nothing else, and opts.Recheck where a socket decides its
// watch again, telling opts.Kept wherever a decision keeps it. It answers at
// once. The goroutine deciding it is the caller's: it ends with ctx, and
// [Held.Release], which the caller defers as it holds, waits for it.
//
// A REQUEST ITS ROUTE DID NOT RESOLVE IS NEVER HELD: Hold answers it with a
// hold already ended, as a decision would end it, signed out where it
// presented no credential and undecided where this node could not tell.
func (s *Service) Hold(ctx context.Context, guard *auth.Guard, r *http.Request,
	opts HoldOptions) *Held {

	// THE REQUEST CARRIES ITS RESOLUTION: the guard resolved r before its
	// route admitted it, as a socket's handshake is resolved.
	//nolint:contextcheck // the resolution's own; see the paragraph above
	principal, how := iam.From(r.Context())
	if how == iam.Resolved {
		return s.hold(ctx, credentialOf(guard, r, principal), opts)
	}
	// A SURFACE THAT HOLDS A REQUEST ITS GUARD DID NOT ADMIT is a wiring
	// defect, which the log names: an outage, or no credential, is the
	// guard's to answer before any route admits the request.
	//nolint:contextcheck // why the request is unresolved, off its own context
	log.WarnContext(ctx, "stream_hold_unresolved", "route", r.URL.Path,
		"resolution", string(how), "error", iam.Reason(r.Context()))
	if how == iam.Unknown {
		return ended(undecided(""))
	}
	return ended(signedOut())
}

// While is r's context, which ends too once the credential that let r in has
// ([Service.Hold]): for an answer that stays open and is simply cut there, its
// client's next request being told why. The caller defers release.
func (s *Service) While(guard *auth.Guard, r *http.Request) (ctx context.Context, release func()) {
	ctx, end := context.WithCancel(r.Context())
	held := s.Hold(ctx, guard, r, HoldOptions{})
	left := make(chan struct{})
	go func() {
		defer close(left)
		select {
		case <-held.Done():
			end()
		case <-ctx.Done():
		}
	}()
	return ctx, func() {
		end()
		held.Release()
		<-left
	}
}

// ended is a hold its credential ended before anything held it: never
// registered, decided by no goroutine, its ending already answered.
func ended(e Ending) *Held {
	h := &Held{done: make(chan struct{}), ending: e, stop: func() {}, gone: make(chan struct{})}
	close(h.done)
	close(h.gone)
	return h
}

// hold is [Service.Hold] over a credential already built, and how its suite
// holds one decided by a guard of its own.
func (s *Service) hold(ctx context.Context, cred credential, opts HoldOptions) *Held {
	ctx, stop := context.WithCancel(ctx)
	h := &Held{done: make(chan struct{}), stop: stop, gone: make(chan struct{})}
	// REGISTERED with one decision pending, as a socket is, so a record
	// that landed between the request's resolution and this line is heard.
	l := newListener(cred.opened)
	leave := s.listeners.add(l)
	go func() {
		defer close(h.gone)
		defer leave()
		if e := s.decideHeld(ctx, l, cred, opts); e.Kind.Valid() {
			h.ending = e
			close(h.done)
		}
	}()
	return h
}

// decideHeld runs the lifetime loop for one held request. A PANIC IN IT ENDS
// THE HOLD UNDECIDED, as it closes a socket: a request nobody decides again is
// let go, and its client's next request is decided from the start.
func (s *Service) decideHeld(ctx context.Context, l *listener, cred credential,
	opts HoldOptions) (e Ending) {

	defer containPanic(ctx, "hold_decide", func() { e = undecided("") })
	return holdDecided(ctx, l, cred, nil, recheckOf(opts))
}

// recheckOf is what a hold keeps after each decision that keeps its principal:
// its own verb decided again, a refusal ending it refused and an unknown
// keeping it ([HoldOptions.Recheck]), and then, kept, its surface told
// ([HoldOptions.Kept]).
func recheckOf(opts HoldOptions) func(context.Context) (Ending, bool) {
	if opts.Recheck == nil && opts.Kept == nil {
		return nil
	}
	return func(ctx context.Context) (Ending, bool) {
		if opts.Recheck != nil {
			switch d := opts.Recheck(ctx); {
			case d.Unknown():
				log.InfoContext(ctx, "stream_hold_undecidable", "error", d.Err)
			case !d.Allowed:
				status, code, detail := authz.RefusalFields(d)
				log.InfoContext(ctx, "stream_hold_refused", "code", string(code),
					"reason", string(d.Reason))
				return refused(status, code, detail), false
			}
		}
		if opts.Kept != nil {
			contained(ctx, "hold_kept", func() { opts.Kept(ctx) })
		}
		return Ending{}, true
	}
}

// Done is closed once the credential has ended the hold: [Held.Ending] says
// why. Neither [Held.Release] nor the end of the hold's context closes it.
func (h *Held) Done() <-chan struct{} { return h.done }

// Ending is why the credential ended the hold, once [Held.Done] is closed,
// and the zero Ending before.
func (h *Held) Ending() Ending {
	select {
	case <-h.done:
		return h.ending
	default:
		return Ending{}
	}
}

// Release stops deciding the request, takes it out of the registry identity
// moves and published companies reach, and returns once its goroutine has
// ended. Calling it again does nothing more.
func (h *Held) Release() {
	h.stop()
	<-h.gone
}
