package auth

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/logging"
)

// HOW A TIER A TOKEN BECOMES A PRINCIPAL. A Tier A token is the DEPLOYMENT's
// machine credential (break-glass, the CLI, a pipeline), never a stand-in for a
// person. This file composes the same [iam.Principal] a session cookie
// (sessions.go) and a machine token (tokens.go) yield, so the three shapes meet
// in [Guard.Resolve] only and no route knows which arrived. Every field is
// derived from configuration, with no store read, so it runs before any node
// has applied anything.

// TokenNamespace is the UUIDv5 namespace a Tier A token's principal id is
// derived under.
//
// DERIVED RATHER THAN MINTED, for the reason internal/org derives a seat's
// id: every node in the fleet computes the same id for the same token with no
// database and no coordination, so an audit row written on one node resolves
// to the same principal on every other. A minted id would differ per process
// and make one credential look like as many principals as there are nodes.
//
// A FIXED NAMESPACE rather than a per-deployment one, because the id has to be
// stable across a restart and a node rebuild, and the only inputs that are
// stable across both are this constant and the token's own id.
var TokenNamespace = uuid.MustParse("6f1c2d5e-9a34-5b7c-8e10-4d2f6a8b3c91")

// SeatBindings is what a Tier A token's seat binding is resolved through.
//
// Directory answers which seat the token's login row is bound to. Chart answers
// whether the credential may act as that seat NOW: the same [session.Chart] and
// [session.ResolveSeat] a signed-in person's binding uses, so a token and a
// cookie bound to one seat are told the same thing: served while the org holds
// it as a human seat, 403 `seat_unavailable` once it does not, 503 while this
// node cannot read the company. A plain handle lookup would let a token act as
// a removed or agent seat.
//
// The zero value binds nothing: tokens act as the bare credential. A Directory
// with no Chart cannot resolve, so every bound token answers 503.
type SeatBindings struct {
	// Directory reads the identity directory's row for a login. Nil binds
	// nothing.
	Directory BindingDirectory

	// Chart is the running org a binding is resolved in.
	Chart session.Chart
}

// BindingDirectory is the one read a Tier A token's seat binding needs.
//
// DEFINED HERE, by the caller, and one method wide.
type BindingDirectory interface {
	// BoundSeat answers the row a machine credential's login binds through,
	// as the seat table reads a holder: `Found` with a seat, or the zero row
	// for a credential nobody binds. AN ERROR IS THE UNKNOWN ARM — this node could not say — and
	// never "not bound", which would have a bound credential act as itself
	// here and as its seat on the next node: one actor under two names in
	// one audit trail.
	BoundSeat(ctx context.Context, login string) (session.PersonRow, error)
}

// errBindingUnavailable is the reason attached to a request whose Tier A
// token's seat binding this node could not resolve.
//
// A SENTENCE AND NOT A BARE SENTINEL, for [errIdentityUnavailable]'s reason:
// the gate downstream chooses a status from it, and it must read as an estate
// that could not be read rather than as a route nobody wired.
var errBindingUnavailable = errors.New("auth: this node could not resolve " +
	"which seat this credential is bound to")

// tokenPrincipal is who a Tier A token is by itself, whatever seat it is bound to.
//
// THE ADMIN POSTURE IS APPLIED HERE, as the request is resolved, which is what
// `api.auth.admin` being a decision-time bound means: nothing was written when it
// changed, so a node turned to `refuse` clamps admin away on the next request it
// serves. `crewlet validate` refuses a token listing admin on a refusing node; this
// is for the node whose posture isn't the one its document was validated against,
// which is every node mid-rollout. [iam.AdminPosture.Effective] expands admin into
// every app BEFORE it clamps, so a founder's `[admin]` keeps the tracker and the
// knowledge base on a refusing node.
func (g *Guard) tokenPrincipal(entry config.APIToken) iam.Principal {
	return iam.Principal{
		ID:     uuid.NewSHA1(TokenNamespace, []byte(entry.ID)),
		Login:  iam.TokenLogin(entry.ID),
		Kind:   iam.KindMachine,
		Grants: g.admin.Effective(entry.Grants),
		Stage:  iam.StageActive,
	}
}

// principalFor composes the principal a Tier A token acts as, three-valued
// exactly as a session is: resolved, resolved and refused its seat, or unknown.
func (g *Guard) principalFor(ctx context.Context, entry config.APIToken,
	proved fleettime.Proved) (iam.Principal, iam.Resolution, *Refusal) {

	p := g.tokenPrincipal(entry)
	// PRESENTING THE TOKEN IS THE PROOF, so it is fresh for the step-up
	// window.
	//
	// There is nothing else it could present: a Tier A token has no second
	// factor, no session and no person behind it. A credential that could
	// never be fresh would be one that could never reach a step-up gesture
	// — which is precisely the job break-glass exists for, on the day an
	// administrator is locked out and nobody else can sign in.
	g.proof.stamp(&p, proved)
	// A BOUND CREDENTIAL ACTS AS ITS SEAT, which is the one thing this
	// translation is not blunt about. The binding is the IDENTITY
	// DIRECTORY's: a token enrolled there as a machine under its own
	// login and bound to a seat acts as that seat's holder rather than as
	// a bare credential. It changes the KIND as well as the name, because
	// [iam.ActorFor] splits a person on their seat and a machine has no
	// such split — a write from a bound credential lands under the seat.
	//
	// KEYED ON THE LOGIN, never the bare token id: the login is what the
	// directory keeps to one holder, and only a MACHINE may hold
	// `token:<id>`, which internal/iam's per-kind grammar holds — so the
	// row a token binds through is never one a person chose.
	if g.bindings.Directory == nil {
		return p, iam.Resolved, nil
	}
	row, err := g.bindings.Directory.BoundSeat(ctx, p.Login)
	if err != nil {
		log.Log(ctx, logging.UnreadLevel(ctx), "api_token_binding_unavailable",
			"login", p.Login, "error", err)
		return iam.Principal{}, iam.Unknown, nil
	}
	if !row.Found || row.Seat == "" {
		return p, iam.Resolved, nil
	}
	// THE SESSION'S OWN TABLE, through the session's own chart seam — see
	// [SeatBindings] for what a second resolution cost.
	binding := session.ResolveSeat(ctx, g.bindings.Chart, row)
	switch binding.Answer() {
	case session.AnswerUnavailable:
		log.Log(ctx, logging.UnreadLevel(ctx), "api_token_seat_unavailable",
			"login", p.Login, "seat", row.Seat,
			"detail", binding.Detail, "error", errText(binding.Err))
		return iam.Principal{}, iam.Unknown, nil
	case session.AnswerServe:
		p.Kind, p.Seat = iam.KindPerson, binding.Handle()
		p.Position = binding.Seat.Unit
		return p, iam.Resolved, nil
	}
	// RESOLVED AND REFUSED, as a signed-in person bound to a gone seat is:
	// this node knows exactly which credential this is and will not say
	// what it acts as. It stays the MACHINE it is, with an empty seat, and
	// the refusal beside it is what says a binding was decided and this
	// node will not honour it: the guard writes the 403 everywhere but the
	// one surface that never reads a seat.
	return p, iam.Resolved, seatRefusal(binding)
}

// Resolve answers who a request is over a Tier A token, a machine token and a
// session cookie, in THREE arms:
//
//   - a credential that names somebody is [iam.Resolved];
//   - none, or one this node refuses, is [iam.Anonymous] (a guarded route 401s);
//   - one this node could not CHECK is [iam.Unknown] (unreadable session rows,
//     an unresolvable seat binding). Two arms would read "the store is down"
//     as "you are nobody" for the whole outage.
//
// The answer rides the context with the credential's end ([Lifetime]). The
// writer is taken because a SESSION can re-issue its cookie, and a re-issue a
// caller must remember to write gets forgotten, signing the person out.
func (g *Guard) Resolve(w http.ResponseWriter, r *http.Request) (
	*http.Request, *Refusal) {

	return g.resolve(w, r, false)
}

// resolve is [Guard.Resolve], and [Guard.ResolveOpen] when open is true — the
// one difference being a session's idle deadline, which an open connection
// does not answer to.
func (g *Guard) resolve(w http.ResponseWriter, r *http.Request, open bool) (
	*http.Request, *Refusal) {

	// THE ENGINE'S OWN REQUEST, which [EngineRequests.Do] alone can mark and
	// nothing off the wire can: it presents no credential, so it is asked
	// before every arm that reads one (enginerequests.go).
	if own, ok := engineRequestOf(r.Context()); ok {
		return r.WithContext(iam.WithPrincipal(r.Context(), own)), nil
	}
	// THE DEVELOPMENT PRINCIPAL NEXT, and only for a request that
	// presented nothing. It is nil on every build that did not ask for it
	// and on every posture that refused it at construction, so this is a
	// nil check on an ordinary run. See devprincipal.go.
	if dev := g.devResolution(r); dev != nil {
		return r.WithContext(iam.WithPrincipal(r.Context(), *dev)), nil
	}
	// THE EXPLICIT CREDENTIAL BEFORE THE AMBIENT ONE. sessions.go argues
	// the order; what it buys is that a request presenting a WRONG bearer
	// stays anonymous rather than being quietly upgraded by whatever
	// cookie happened to be in the jar.
	if candidate := g.Credential(r); candidate != "" {
		return g.bearer(r, candidate)
	}
	if g.sessions != nil {
		answer := g.sessions.resolve(w, r, g.admin, g.proof, g.tokenByLogin, open)
		if answer.presented {
			if answer.how == iam.Resolved {
				// A SESSION ENDS ON ITS OWN AT ITS ABSOLUTE DEADLINE,
				// which no re-issue moves. Its idle deadline rides
				// beside it for the one reader that bounds by both,
				// an assistant grant (assist.go).
				r = r.WithContext(withPresentedSession(
					withLifetime(r.Context(), answer.lifetime, g.sessions.signer.Clock()),
					answer.session))
			}
			if answer.tierA != nil && answer.how == iam.Resolved {
				return g.exchanged(r, *answer.tierA, answer.via)
			}
			if answer.how == iam.Resolved {
				return r.WithContext(
					iam.WithPrincipal(r.Context(), answer.principal)), answer.refusal
			}
			if answer.how == iam.Unknown {
				why := errIdentityUnavailable
				if errors.Is(answer.why, session.ErrIssuerUnasked) {
					why = answer.why
				}
				return r.WithContext(iam.WithUnresolved(r.Context(), why)), answer.refusal
			}
			ctx := iam.WithAnonymous(r.Context())
			if answer.malformed {
				ctx = refusedCredential(ctx)
			}
			return r.WithContext(ctx), answer.refusal
		}
	}
	return r.WithContext(iam.WithAnonymous(r.Context())), nil
}

// bearer resolves a request that presented candidate as its bearer: a Tier A
// entry, a machine token, or nobody.
func (g *Guard) bearer(r *http.Request, candidate string) (*http.Request, *Refusal) {
	// AN ASSISTANT GRANT BY ITS SHAPE, before any other comparison: it is
	// accepted only in process and decided by its own arm (assist.go), and
	// a value of that shape is never anything else.
	if IsAssistBearer(candidate) {
		return g.assist(r, candidate)
	}
	entry, ok := g.entry(candidate)
	if !ok && g.machine != nil {
		// THE THIRD ARM, chosen by the value's SHAPE and never
		// gated on it: a value that parses is still verified, and
		// one that does not is refused below like any other. See
		// tokens.go.
		if presented, isToken := credential.ParseToken(candidate); isToken {
			return g.token(r, presented)
		}
	}
	if !ok {
		// PRESENT AND WRONG IS STILL ANONYMOUS, not unknown:
		// this node checked and the answer was no. Unknown is
		// reserved for the question it could not ask.
		//
		// AND IT IS MARKED, so a guarded route's refusal can count
		// it as a failed attempt — never a row of its own, because
		// whoever holds the wrong value decides how many of these
		// there are, and never counted HERE, because an unguarded
		// route's bearer was not this guard's to check. See
		// audit.go.
		return r.WithContext(refusedCredential(
			iam.WithAnonymous(r.Context()))), nil
	}
	principal, how, refusal := g.principalFor(r.Context(), entry, g.fleet.Proved())
	if how == iam.Unknown {
		// THE CREDENTIAL IS GOOD AND ITS SEAT CANNOT BE SAID, which
		// is 503 and never the bare credential: served as itself
		// here and as its seat on the next node, one actor would
		// author under two names in one audit trail.
		return r.WithContext(
			iam.WithUnresolved(r.Context(), errBindingUnavailable)), nil
	}
	ctx := iam.WithPrincipal(r.Context(), principal)
	return r.WithContext(withTierA(ctx, entry, true)), refusal
}

// exchanged is who a session exchanged from a Tier A token is: THE TOKEN, as
// the entry this node holds for it says now.
//
// Composed from the configuration, never a directory row: the token is a
// config line, so [Sessions] has already refused a session whose entry this
// node no longer holds, and the principal comes from [Guard.principalFor], as
// the bearer's does: the entry's grants under this node's admin posture, its
// seat bound as the bearer's. The session is stepped up by construction (the
// token was the proof; a break-glass session reaching no step-up surface would
// be useless). It differs in the credential the request came THROUGH, the
// session (via), which the operator column records beside the token as author.
func (g *Guard) exchanged(r *http.Request, entry config.APIToken, via string) (
	*http.Request, *Refusal) {

	principal, how, refusal := g.principalFor(r.Context(), entry, g.fleet.Proved())
	if how == iam.Unknown {
		return r.WithContext(
			iam.WithUnresolved(r.Context(), errBindingUnavailable)), nil
	}
	principal.Via = via
	ctx := iam.WithPrincipal(r.Context(), principal)
	return r.WithContext(withTierA(ctx, entry, false)), refusal
}

// tokenByLogin is the Tier A entry a token's login names, or false — the
// guard's own table read through [tierATokens.byLogin], the one rule
// [SessionSubjects] reads it through too.
func (g *Guard) tokenByLogin(login string) (config.APIToken, bool) {
	return g.tokens.byLogin(login)
}
