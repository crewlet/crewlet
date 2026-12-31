package builtin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
)

// WHO A SEAT'S TURN IS ACTING FOR: the requester ceiling ([authz.Ceiling]),
// so somebody who may not read a thing cannot have an agent read it out. Every
// call a seat makes in a turn somebody woke is decided against it at the one
// gate (authority.go): the app ([authz.DecideWithinApps], ADR-0109) and, where
// a family's objects carry one, the relation ([authz.DecideWithin];
// codetools.go). It is composed here once: per family, an unmapped sender's
// turn could be a stranger's to one family and nobody's to the next, which
// reads for the stranger all the agent may. It never widens down a hand-on: a
// meet's call and every write that wakes another seat carry it
// ([workingForOf], [writtenForTurn]), and the store refuses an agent's write
// stating nothing (types.WrittenFor). A vendor's webhook wake is its edge
// (docs/concepts/gitlet.md, "Reads made for somebody else").

// Requesters composes the principal a seat's turn is acting for.
type Requesters interface {
	// Requester is the seat handle's principal as the authority table
	// decides it: the person bound to a human seat, or the agent seat
	// itself. An error is UNKNOWN, never "nobody".
	Requester(ctx context.Context, handle string) (iam.Principal, error)

	// Credential is a credential acting as no seat, by its login, as THIS
	// node resolves it now (a `token:` login is this node's Tier A token, any
	// other a directory service account), and whether this node can place it:
	// false for a login neither names, one bound to a seat, or one whose stage
	// may not act. An error is UNKNOWN, never "nobody".
	Credential(ctx context.Context, login string) (iam.Principal, bool, error)
}

// errNoRequesters is a ceiling asked of a surface wired with no composer:
// a ceiling this node could not compose, never a turn nobody woke.
var errNoRequesters = errors.New("builtin: this surface composes nobody a turn is acting for")

// ceilingOf is who a seat's turn is acting for: nobody beyond the seat for a
// turn nobody woke, one its own act's outcome woke with itself as sender (a
// code host telling the actor its push failed) and a call outside any turn;
// else whom its carrier names, an outsider who wrote an email among them; else
// the known requester that woke it, never the seat itself
// ([credentialCeiling] for a credential acting as no seat), read before the
// senders since a person's message names both their seat and themselves; else
// a stranger, for any sender but the seat with no known requester, even beside
// a colleague's voice. An error is UNKNOWN, never read as one of the kinds that
// bound nothing ([authz.Ceiling.Unbounded]).
func ceilingOf(ctx context.Context, turn *turnctx.Turn, seat string, r Requesters) (authz.Ceiling, error) {
	// The call's own where its gate bound one ([bindCeiling]).
	if bound, ok := ctx.Value(ceilingKey{}).(boundCeiling); ok {
		return bound()
	}
	return composeCeiling(ctx, turn, seat, r)
}

// boundCeiling is the requester ceiling of one call, composed at most once
// and only when a decision of the call first needs it ([bindCeiling]).
type boundCeiling func() (authz.Ceiling, error)

// ceilingKey is the context key a call's [boundCeiling] rides under.
type ceilingKey struct{}

// bindCeiling binds to a seat's call the ceiling of its turn: every decision
// the call makes (the gate's, every row the tool asks, a family's relation)
// reads one composition, made at most once and only when first needed, so a
// call deciding nothing reads nothing of the identity directory. Bound per
// call and never captured, as the principal is ([Authorizer]), so an
// administrator's revocation applies at the turn's next call (ADR-0109).
//
// A non-seat call binds nothing: a principal on their own credential is no
// deputy. A seat's call binds even with no composer: a turn somebody woke is
// then undecidable, never read as a turn nobody woke.
func bindCeiling(ctx context.Context, turn *turnctx.Turn, r Requesters) context.Context {
	p, how := iam.From(ctx)
	if how != iam.Resolved || p.Kind != iam.KindSeat {
		return ctx
	}
	// The turn's own seat, as every family names it to [ceilingOf].
	seat := p.Seat
	if handle := turn.Handle(); handle != "" {
		seat = handle
	}
	return context.WithValue(ctx, ceilingKey{}, boundCeiling(sync.OnceValues(func() (authz.Ceiling, error) {
		return composeCeiling(ctx, turn, seat, r)
	})))
}

// OutsideAnyTurn binds to ctx the ceiling of a seat's call outside any turn:
// nobody beyond the seat. A seat's decision with nothing bound is refused
// ([Decide]), so a path that skipped the gate is a visible refusal rather than
// every app granted; this is how a caller deciding with no turn on purpose
// says so ([Withheld], a case calling a tool directly).
func OutsideAnyTurn(ctx context.Context) context.Context {
	return context.WithValue(ctx, ceilingKey{}, boundCeiling(func() (authz.Ceiling, error) {
		return authz.Ceiling{Kind: authz.CeilingNone}, nil
	}))
}

// CallCeiling is the requester ceiling bound to this call ([bindCeiling],
// [OutsideAnyTurn]), false where none is. For a decision a surface makes
// inside a seat's call but outside this package (a file of an artifact that a
// module's plan sends), so it is held to whoever woke the
// turn as a builtin's own decision is. An error is UNKNOWN.
func CallCeiling(ctx context.Context) (authz.Ceiling, bool, error) {
	bound, ok := ctx.Value(ceilingKey{}).(boundCeiling)
	if !ok {
		return authz.Ceiling{}, false, nil
	}
	c, err := bound()
	return c, true, err
}

// credentialCeiling is the ceiling of a turn a credential acting as no seat
// woke ([turnctx.Turn.RequesterLogin]): that credential, held to the apps both
// its writes carried AND this node resolves it to now; never admin
// (ADR-0109). Both, because Tier A is per node and grants change: the carried
// apps alone would act here on another node's wider grants, or on grants
// narrowed since; this node's alone would widen a token it grants more.
//
// A STRANGER, never nobody, where either is empty: a write carrying no apps,
// or a login this node cannot place (an unnamed Tier A token, a service
// account missing, removed or suspended, or a seat-bound credential, whose
// writes are the person's and never reach here).
func credentialCeiling(ctx context.Context, login string, carried []iam.Grant,
	r Requesters) (authz.Ceiling, error) {

	if len(carried) == 0 {
		return authz.Ceiling{Kind: authz.CeilingStranger}, nil
	}
	if r == nil {
		return authz.Ceiling{}, errNoRequesters
	}
	credential, known, err := r.Credential(ctx, login)
	switch {
	case err != nil:
		return authz.Ceiling{}, fmt.Errorf("builtin: compose requester %s: %w", login, err)
	case !known:
		return authz.Ceiling{Kind: authz.CeilingStranger}, nil
	}
	now := iam.AppsOf(credential.Grants)
	credential.Grants = slices.DeleteFunc(iam.AppsOf(carried), func(app iam.Grant) bool {
		return !slices.Contains(now, app)
	})
	return authz.Ceiling{Kind: authz.CeilingRequester, Principal: credential}, nil
}

// CeilingOfTurn is the requester ceiling of turn, by the one composer the
// gate uses, for a decision the engine makes before any call (such as which
// atlas entries its prompt may show).
func CeilingOfTurn(ctx context.Context, turn *turnctx.Turn, r Requesters) (authz.Ceiling, error) {
	seat := ""
	if turn != nil && turn.Seat != nil {
		seat = turn.Seat.Handle()
	}
	return composeCeiling(ctx, turn, seat, r)
}

// composeCeiling is [ceilingOf] composed from the turn itself.
func composeCeiling(ctx context.Context, turn *turnctx.Turn, seat string, r Requesters) (authz.Ceiling,
	error) {

	if turn == nil {
		return authz.Ceiling{Kind: authz.CeilingNone}, nil
	}
	// A hand-on's carrier first ([types.ActingAs]): an ask, or the answer to
	// one, works for whoever the handing turn did, never the seat that asked
	// or answered.
	as := types.ActingAs(seat, turn.Requester, turn.RequesterLogin, turn.RequesterApps, turn.WorkingFor)
	if strangers(turn, seat, as) {
		as = types.ActsAs{Kind: types.ActsAsStranger}
	}
	// WITH THE WORDS THE TURN WAS SHOWN SINCE IT BEGAN, of whoever it works for.
	return ceilingCarried(ctx, as, types.WithWords(turn.WorkingFor, seat, turn.OutsideWords.Of()), seat, r)
}

// ceilingCarried is [ceilingActingAs] with whose words the carrier w says the work of
// seat's turn came with ([types.WorkingFor.OutsidersWords]).
func ceilingCarried(ctx context.Context, as types.ActsAs, w *types.WorkingFor, seat string, r Requesters) (
	authz.Ceiling, error) {

	c, err := ceilingActingAs(ctx, as, r)
	if of, came := w.OutsidersWords(); came && err == nil {
		c.WordsOf, c.Seat = of, seat
	}
	return c, err
}

// strangers reports a turn of seat acting as nobody and carrying nobody that
// a sender the company does not know woke: a stranger's, never the seat's own.
func strangers(turn *turnctx.Turn, seat string, as types.ActsAs) bool {
	return as.Kind == types.ActsAsNobody && turn.WorkingFor == nil && unknownSender(turn, seat)
}

// TurnCeilingKind is the kind of turn's ceiling on seat as [composeCeiling]
// reads it from identity alone, with no directory read: what a run's row
// records at launch (internal/sandbox's PendingRun.CeilingKind), which tells
// a stranger's run from the seat's own work where both act as nobody. A
// credential a directory read would refuse still reads as a requester here.
func TurnCeilingKind(turn *turnctx.Turn, seat string) authz.CeilingKind {
	if turn == nil {
		return authz.CeilingNone
	}
	switch as := types.ActingAs(seat, turn.Requester, turn.RequesterLogin, turn.RequesterApps,
		turn.WorkingFor); {
	case strangers(turn, seat, as):
		return authz.CeilingStranger
	case as.Kind == types.ActsAsSeat, as.Kind == types.ActsAsCredential && len(as.Apps) > 0:
		return authz.CeilingRequester
	case as.Kind == types.ActsAsOutsider:
		return authz.CeilingOutsider
	case as.Kind == types.ActsAsNobody:
		return authz.CeilingNone
	}
	return authz.CeilingStranger
}

// ceilingActingAs composes the ceiling of whom a turn acts as on this node: a
// seat as the directory holds it now, within any grants its carrier pinned
// ([heldThen]), a credential narrowed here ([credentialCeiling]), an outsider as
// the carrier named them, nobody as none and a stranger as one.
func ceilingActingAs(ctx context.Context, as types.ActsAs, r Requesters) (authz.Ceiling, error) {
	switch as.Kind {
	case types.ActsAsSeat:
		if r == nil {
			return authz.Ceiling{}, errNoRequesters
		}
		requester, err := r.Requester(ctx, as.Seat)
		if err != nil {
			return authz.Ceiling{}, fmt.Errorf("builtin: compose requester %s: %w", as.Seat, err)
		}
		if as.Within != nil {
			requester.Grants = heldThen(requester.Grants, *as.Within)
		}
		return authz.Ceiling{Kind: authz.CeilingRequester, Principal: requester}, nil
	case types.ActsAsCredential:
		return credentialCeiling(ctx, as.Login, as.Apps, r)
	case types.ActsAsOutsider:
		return authz.Ceiling{Kind: authz.CeilingOutsider, Outsider: as.Login}, nil
	case types.ActsAsNobody:
		return authz.Ceiling{Kind: authz.CeilingNone}, nil
	}
	return authz.Ceiling{Kind: authz.CeilingStranger}, nil
}

// unknownSender reports whether a sender of turn is somebody other than seat
// that the company does not know.
func unknownSender(turn *turnctx.Turn, seat string) bool {
	return slices.ContainsFunc(turn.Senders, func(s types.CanonicalIdentity) bool {
		// An empty handle is nobody's, never the seat's: a seat named ""
		// must not make every unknown sender its own.
		handle := strings.TrimSpace(s.Handle)
		return handle == "" || handle != seat
	})
}

// WorkingForCeiling is the ceiling of a turn a hand-on woke, composed again on
// this node from whoever it carried ([types.WorkingFor]): a seat requester as
// the directory holds them now, so a revocation since applies, within any
// grants the carrier pinned (the seat itself, carried back, is its own work);
// a credential narrowed again, never widened ([credentialCeiling]); an outsider
// as one; a stranger, nobody, or a kind this build does not know, as a stranger.
//
// Exported for internal/engine's merge-queue close of a landed change's work
// item, a write made after the enqueuing turn ended, so it reads this same
// composition, never a second one. A requester whose seat the organisation no
// longer holds fails with the composer's error wrapped (%w), which that caller
// tells from a failed read.
func WorkingForCeiling(ctx context.Context, w types.WorkingFor, seat string, r Requesters) (authz.Ceiling,
	error) {

	return ceilingCarried(ctx, types.ActingAs(seat, "", "", nil, &w), &w, seat, r)
}

// heldThen is the grants now holds that then held too, each set expanded
// (iam.Expand) so an admin grant gained since does not bring back every app:
// a pinned requester never holds more than the handing turn did, and an
// empty then holds nothing.
func heldThen(now, then []iam.Grant) []iam.Grant {
	held := iam.Expand(then)
	return slices.DeleteFunc(iam.Expand(now), func(g iam.Grant) bool { return !slices.Contains(held, g) })
}

// followUpWorkingFor is whom a follow-up works for, from the scheduling
// turn's ceiling ([workingForOf]): a follow-up always names whom it works for,
// the nobody kind where that turn worked for nobody but its seat (ADR-0212).
func followUpWorkingFor(c authz.Ceiling) *types.WorkingFor {
	if c.Kind == authz.CeilingNone {
		return &types.WorkingFor{Kind: types.WorkingForNobody, WordsOf: c.WordsOf}
	}
	return workingForOf(c)
}

// workingForOf is whom a turn's hand-on works for ([types.WorkingFor]), on an
// ask and every write ([writtenForTurn]): [whomFor], WITH THE WORDS THE WORK CAME
// WITH, the turn's own seat named then too ([types.WithWords]). It reads the
// call's bound ceiling ([ceilingOf]) and nothing else, so it cannot drift from
// the rule every family decides by and nothing the model writes reaches it.
func workingForOf(c authz.Ceiling) *types.WorkingFor {
	return types.WithWords(whomFor(c), c.Seat, c.WordsOf)
}

// whomFor is nil for the turn's own seat; the requester's seat, pinned to the
// grants the ceiling holds them to; a credential with the apps already narrowed
// here; the same outsider; a stranger for a stranger or a ceiling this build
// cannot read.
//
// EVERY SEAT HAND-ON PINS, not only one from a pinned turn: the ceiling's
// grants are already the handing turn's whole reach ([heldThen] narrowed them
// where its own carrier pinned), so the woken turn never holds more than the
// handing turn did, and one rule needs no ceiling to remember a pin (ADR-0109).
func whomFor(c authz.Ceiling) *types.WorkingFor {
	switch c.Kind {
	case authz.CeilingNone:
		return nil
	case authz.CeilingRequester:
		p := c.Principal
		if p.Kind == iam.KindMachine {
			return &types.WorkingFor{Kind: types.WorkingForCredential, Login: p.Login,
				Apps: iam.AppsOf(p.Grants)}
		}
		if seat := strings.TrimSpace(p.Seat); seat != "" {
			held := iam.Expand(p.Grants)
			return &types.WorkingFor{Kind: types.WorkingForSeat, Seat: seat, Grants: &held}
		}
	case authz.CeilingOutsider:
		return &types.WorkingFor{Kind: types.WorkingForOutsider, Login: c.Outsider}
	}
	return &types.WorkingFor{Kind: types.WorkingForStranger}
}
