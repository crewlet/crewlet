package estate

import (
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// SIGNING IN THROUGH ANOTHER DATA NODE, for a data node whose own identity copy
// is out of service: one read of the rows a password sign-in is decided on, and
// the two writes it makes. THE ASKING NODE CHECKS WHAT WAS TYPED, against rows
// that cross as they are stored. What crosses of what a person typed is their
// login, as typed, where it could be one, an address's blind, and for a recovery
// code used, its stored digest: never a password, a code or an address.
//
// THESE TWO GIVE ACCESS, where an end only takes it away (ending.go). The node
// that publishes one judges it on its own rows, in the record's snapshot: a
// session opens only while what the asker says was proved still holds there
// ([iamdomain.SessionProof]). An asker holds the fleet keyring, or its request
// is not answered at all, and with it could already sign a session's cookie.

// IdentityOpener is the identity log's two writes a sign-in makes, as a data
// node with sound rows makes them for another.
type IdentityOpener interface {
	OpenSessionBy(ctx context.Context, by iamdomain.Author, in iamdomain.SessionStart) (iamdomain.SessionOpened, error)
	SpendSecondFactorBy(ctx context.Context, by iamdomain.Author, in iamdomain.FactorSpend) (iamdomain.FactorSpent, error)
}

var _ IdentityOpener = (*iamdomain.Writer)(nil)

type signInArgs struct {
	Login      string
	EmailBlind string
	NotBefore  iamdomain.Through
}

var opIdentitySignIn = define("identity.sign_in", opRead, identityDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a signInArgs) (iamdomain.SignIn, error) {
		directory, err := callerDirectory(b, a.NotBefore)
		if err != nil {
			return iamdomain.SignIn{}, err
		}
		found, err := directory.SignIn(ctx, a.Login, a.EmailBlind)
		if errors.Is(err, iamdomain.ErrRowUnreadable) {
			// THIS NAME'S ALONE, so it is answered as nobody's: an error sends
			// the asker to a second node, which takes longer for exactly this
			// name. Said here, where the row is, without the name.
			log.WarnContext(ctx, "identity_sign_in_row_unreadable", "error", err)
			found.Person, err = iamdomain.Sighting{}, nil
		}
		if err != nil {
			return iamdomain.SignIn{}, err
		}
		return found.Narrowed(), nil
	}).oneAnswer().checksACaller().decidesWhoMayAct()

type openSessionArgs struct {
	By    iamdomain.Author
	Start iamdomain.SessionStart

	// Node is the node that asks, for the answering one's log alone.
	Node string
}

var opIdentityOpenSession = define("identity.open_session", opIdempotentWrite, identityDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a openSessionArgs) (iamdomain.SessionOpened, error) {
		if b.Opens == nil {
			return iamdomain.SessionOpened{}, errNoHalf
		}
		if err := OnAPassword(a.Start); err != nil {
			return iamdomain.SessionOpened{}, err
		}
		opened, err := wayInHere(b.Opens.OpenSessionBy(
			statelog.WithResolveBudget(ctx, wayInResolve), a.By, a.Start))
		if err == nil {
			// WHICH NODE ASKED, on the one that made the record: the record
			// itself names the person, as a sign-in's always does.
			log.InfoContext(ctx, "identity_session_opened_for_a_node", "asked_by", a.Node,
				"person", a.Start.Person, "lineage", a.Start.Lineage,
				"position", opened.Result.Position.String())
		}
		return opened, err
	}).refusedBeforeAsking(func(a openSessionArgs) error { return authored(a.By) }).
	byTheWayIn()

// OnAPassword refuses a session opened for another node on anything but a password,
// with the second factor proved beside it or none. A token's, an issuer's and a
// continued sign-in are each made on the asking node's own rows or not at all.
//
// THE ISSUER'S SESSION IT STANDS UNDER IS NO PROOF ([iamdomain.SessionStart.IssuerSession]):
// it names one more logout that ends the session, and a step-up by password keeps it.
//
// Exported for a fake of the asked node, which refuses what a real one does.
func OnAPassword(in iamdomain.SessionStart) error {
	if in.Proof.Password == "" ||
		in.Proof != (iamdomain.SessionProof{Password: in.Proof.Password, Factor: in.Proof.Factor}) {
		return fmt.Errorf("%w: another node's sign-in opens a session on a password",
			iamdomain.ErrProofUnstated)
	}
	return nil
}

type spendFactorArgs struct {
	By    iamdomain.Author
	Spend iamdomain.FactorSpend
}

var opIdentitySpendFactor = define("identity.spend_factor", opIdempotentWrite, identityDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a spendFactorArgs) (iamdomain.FactorSpent, error) {
		if b.Opens == nil {
			return iamdomain.FactorSpent{}, errNoHalf
		}
		return wayInHere(b.Opens.SpendSecondFactorBy(
			statelog.WithResolveBudget(ctx, wayInResolve), a.By, a.Spend))
	}).refusedBeforeAsking(func(a spendFactorArgs) error { return authored(a.By) }).
	byTheWayIn()

// SignIn is the rows a password sign-in is decided on, by login or, where that is
// empty, an address's blind.
func (c Callers) SignIn(ctx context.Context, login, emailBlind string) (iamdomain.SignIn, error) {
	return call(ctx, c.r, opIdentitySignIn, nil, signInArgs{Login: login, EmailBlind: emailBlind,
		NotBefore: c.notBefore})
}

// Opens asks a data node to make a sign-in's writes. The engine alone holds it
// ([Router.Opens]), for the way in. Each raises this node's floor to its record, so
// whichever node answers for the person next holds it.
type Opens struct{ r *Router }

// Opens answers the identity log's two writes a sign-in makes.
func (r *Router) Opens() Opens { return Opens{r: r} }

// Session opens one session. [ErrUnserved] is that no node could and none tried;
// [ErrOutcomeUnknown] that one was asked and never answered.
func (x Opens) Session(ctx context.Context, by iamdomain.Author, in iamdomain.SessionStart) (
	iamdomain.SessionOpened, error) {
	opened, err := call(ctx, x.r, opIdentityOpenSession, nil,
		openSessionArgs{By: by, Start: in, Node: x.r.self})
	x.r.Observe(opened.Result.Position)
	return opened, err
}

// SecondFactor records a second factor as used.
func (x Opens) SecondFactor(ctx context.Context, by iamdomain.Author, in iamdomain.FactorSpend) (
	iamdomain.FactorSpent, error) {
	spent, err := call(ctx, x.r, opIdentitySpendFactor, nil, spendFactorArgs{By: by, Spend: in})
	x.r.Observe(spent.Result.Position)
	return spent, err
}
