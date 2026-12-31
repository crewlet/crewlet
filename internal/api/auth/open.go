package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
)

// AN OPEN CONNECTION'S CREDENTIAL, decided again on the connection's behalf.
//
// A REST request is decided once and is over. A connection held open — the
// dashboard's live socket — is decided at its handshake and then stays open
// for as long as the tab does, and what ends it is not a timer but the record
// that ended its credential: the holder of the connection decides it again
// when the identity estate says that credential moved, at the instant the
// credential ends on its own ([Lifetime]), and, in memory, on each company
// published ([Guard.SeatRefusal]). Each is answered here, by the guard's own
// rules, so a connection and a request presenting the same credential are
// never told two different things.

// ResolveOpen answers who the credential an OPEN CONNECTION was opened with is
// NOW, by [Guard.Resolve]'s rules over the connection's handshake request, with
// ONE difference: a session's IDLE deadline is set aside
// ([session.Signer.ValidateOpen]).
//
// The idle deadline is moved by a re-issue on a REST response, which a
// connection never receives: its idle deadline stays the handshake's plus the
// limit however busy the tab is, so every dashboard left open past it would be
// closed by the first identity event while its person is at the screen. An
// open live view is activity; the session is decided on its ROWS (ended,
// revoked, person suspended or removed, generation moved) and its ABSOLUTE
// deadline, which no re-issue moves.
func (g *Guard) ResolveOpen(r *http.Request) (*http.Request, *Refusal) {
	// MARKED AS AN OPEN CONNECTION'S for whatever reads the rows
	// ([iam.WithOpenConnection]).
	return g.resolveAgain(r.WithContext(iam.WithOpenConnection(r.Context(), time.Now())))
}

// resolveAgain decides once more who the credential is NOW that r was let in with, its
// session's idle deadline set aside: what is under way is activity.
//
// NOTHING IS WRITTEN: an open connection was hijacked at its handshake, so there is no
// cookie to set, and any other answer has its own from when it was let in. A refusal is
// not COUNTED (audit.go): this is a re-decision, not a presented credential.
func (g *Guard) resolveAgain(r *http.Request) (*http.Request, *Refusal) {
	return g.resolve(discardWriter{header: http.Header{}}, r, true)
}

// SeatRefusal is the guard's own seat rule for p's credential acting as p's
// seat now, decided in memory: nil while the running organisation holds it as
// a human seat; the refusal a request presenting the credential is answered
// with once it does not ([seatRefusal]: 403 `seat_unavailable` naming the
// seat); and an error where this node cannot say, which a request is answered
// 503. It is [session.ResolveSeat] over the chart of the arm that composed p
// ([Guard.seatChart]) and reads no identity row, so a connection held open is
// decided by it on every company published.
func (g *Guard) SeatRefusal(ctx context.Context, p iam.Principal) (*Refusal, error) {
	if p.Seat == "" {
		return nil, nil
	}
	binding := session.ResolveSeat(ctx, g.seatChart(p), session.PersonRow{Found: true, Seat: p.Seat})
	switch binding.Answer() {
	case session.AnswerServe:
		return nil, nil
	case session.AnswerUnavailable:
		if binding.Err != nil {
			return nil, fmt.Errorf("auth: %s: %w", binding.Detail, binding.Err)
		}
		return nil, errors.New("auth: " + binding.Detail)
	}
	return seatRefusal(binding), nil
}

// seatChart is the chart the arm that composed p resolves its seat in, told by
// the credential p acts through ([LineageOf]) as [Lineages.PrincipalFor] tells
// the arm: a machine token's arm; a Tier A token's bindings, presented or
// through a session exchanged from it; and the session arm for a browser
// session, an assistant grant's included, which acts only through its
// person's own session ([iam.SignedInPerson]). Nil for any other: no arm
// seats it.
func (g *Guard) seatChart(p iam.Principal) session.Chart {
	name, err := LineageOf(p)
	switch {
	case err != nil:
	case strings.HasPrefix(name, iam.MachineTokenPrefix):
		if g.machine != nil {
			return g.machine.chart
		}
	case strings.HasPrefix(p.Login, iam.TokenLoginPrefix):
		return g.bindings.Chart
	case strings.HasPrefix(name, iam.SessionPrefix), strings.HasPrefix(name, iam.AssistPrefix):
		if g.sessions != nil {
			return g.sessions.chart
		}
	}
	return nil
}

// lifetimeKey carries the deadline the credential a request presented ends at
// on its own, and the clock its arm judged it on.
type lifetimeKey struct{}

// lifetime is what [lifetimeKey] carries.
type lifetime struct {
	at    fleettime.Deadline
	clock fleettime.Clock
}

// withLifetime marks ctx with the deadline its credential ends at on its own
// and the clock the arm resolving it judged it on; the zero Deadline marks
// nothing.
func withLifetime(ctx context.Context, at fleettime.Deadline, clock fleettime.Clock) context.Context {
	if at.IsZero() {
		return ctx
	}
	return context.WithValue(ctx, lifetimeKey{}, lifetime{at: at, clock: clock})
}

// Lifetime is the deadline the credential a resolved request presented ends
// at ON ITS OWN, whatever any record says — a session's absolute deadline, a
// machine token's expiry, an assistant grant's — and false for a credential
// with none: a Tier A token, which ends when the configuration stops naming
// it, and the development principal. Another node minted it, so it is judged
// on the fleet's time, never early (ADR-0203): clock is the one the guard
// judged it on, which a timer counting to it reads too.
//
// A CONNECTION HELD PAST THE REQUEST is what asks: nothing else will say when
// that deadline passes, because no record is written at it.
func Lifetime(ctx context.Context) (at fleettime.Deadline, clock fleettime.Clock, ok bool) {
	l, ok := ctx.Value(lifetimeKey{}).(lifetime)
	return l.at, l.clock, ok && !l.at.IsZero()
}

// discardWriter is an [http.ResponseWriter] whose output goes nowhere — the
// writer [Guard.resolveAgain] resolves into.
type discardWriter struct{ header http.Header }

func (d discardWriter) Header() http.Header         { return d.header }
func (d discardWriter) Write(b []byte) (int, error) { return len(b), nil }
func (d discardWriter) WriteHeader(int)             {}
