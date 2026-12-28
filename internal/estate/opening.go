package estate

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// SIGNING IN THROUGH ANOTHER DATA NODE, for a data node whose own identity copy is
// out of service: a read of the rows a sign-in is decided on, by password or through
// the company's issuer, and the two writes either makes. THE ASKING NODE CHECKS WHAT
// WAS TYPED AND WHAT THE ISSUER SAID, against rows that cross as they are stored. Of
// it cross the login, as typed, where it could be one, the blind of an address or of
// an issuer's account, and a used recovery code's stored digest: never a password, a
// code, an address or the issuer's token.
//
// THE TWO WRITES GIVE ACCESS, where an end only takes it away (ending.go). The node
// that publishes one judges it on its own rows, in the record's snapshot: a session
// opens only while what was proved still holds there ([iamdomain.SessionProof]). Only
// an asker with the fleet keyring is answered, which could already sign a cookie.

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

type issuerSignInArgs struct {
	Blind string

	// End is the identity log's last sequence as the asker read it before asking.
	End       uint64
	NotBefore iamdomain.Through
}

// WHO THE ISSUER'S ACCOUNT IS LINKED TO. Nobody's is answered only by rows that hold
// the log through End ([iamdomain.Reader.SignInByIssuer]), and a node that can't
// vouch for its rows, or can't read them, runs nothing: the next is asked. An
// unreadable row is no "nobody" here, as it is to [opIdentitySignIn]: the issuer has
// vouched for somebody, who guesses no name.
//
// A NAME OF ITS OWN, never a third way to ask [opIdentitySignIn]: a node that
// doesn't know it leaves it unserved, where it would answer the other as nobody.
var opIdentitySignInByIssuer = define("identity.sign_in_by_issuer", opRead, identityDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a issuerSignInArgs) (iamdomain.IssuerSignIn, error) {
		directory, err := callerDirectory(b, a.NotBefore)
		if err != nil {
			return iamdomain.IssuerSignIn{}, err
		}
		found, err := directory.SignInByIssuer(ctx, a.Blind, a.End)
		if errors.Is(err, iamdomain.ErrNotCurrent) && b.Reached != nil {
			// A FEW RECORDS BEHIND IS ORDINARY: nobody is asked again once these rows
			// hold the end, inside what the asker left.
			end := directory.Through().At
			end.Seq = a.End
			if _, behind := waitFloor(ctx, b, end, false); behind == nil {
				found, err = directory.SignInByIssuer(ctx, a.Blind, a.End)
			}
		}
		if errors.Is(err, iamdomain.ErrRowUnreadable) {
			// SAID HERE, where the row is: the next node may answer, and nothing else
			// says that this one can't.
			log.WarnContext(ctx, "identity_sign_in_row_unreadable", "error", err)
		}
		if err != nil {
			return iamdomain.IssuerSignIn{}, declined{cause: err}
		}
		return found.Narrowed(), cannotVouch(found.Vouch)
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
		proved, err := ProvedElsewhere(a.Start)
		if err != nil {
			return iamdomain.SessionOpened{}, err
		}
		opened, err := wayInHere(b.Opens.OpenSessionBy(
			statelog.WithResolveBudget(ctx, wayInResolve), a.By, a.Start))
		if err == nil {
			// WHICH NODE ASKED, on the one that made the record: the record
			// itself names the person, as a sign-in's always does.
			log.InfoContext(ctx, "identity_session_opened_for_a_node", "asked_by", a.Node,
				"proved_by", proved, "person", a.Start.Person, "lineage", a.Start.Lineage,
				"position", opened.Result.Position.String())
		}
		return opened, err
	}).refusedBeforeAsking(func(a openSessionArgs) error {
	// A PROOF NO NODE WOULD TAKE IS THE ASKER'S OWN MISTAKE, said before a node that
	// is silent makes it an unknown.
	_, unstated := ProvedElsewhere(a.Start)
	return cmp.Or(authored(a.By), unstated)
}).
	byTheWayIn()

// ProvedElsewhere is how a session another node asks for was proved, "password",
// "issuer" or "continued", or why none is opened on it. THREE PROOFS ARE TAKEN, each
// whole: a password, or an issuer's word with the counters it was given at, with the
// second factor proved beside it or none; and a factor beside the counters of the
// session it replaces. A token's and any mixture need the asking node's own rows.
// Exported for a fake of the asked node.
//
// THE ISSUER'S SESSION IT STANDS UNDER IS NO PROOF ([iamdomain.SessionStart.IssuerSession]):
// it names one more logout that ends the session, and a step-up by password keeps it.
func ProvedElsewhere(in iamdomain.SessionStart) (string, error) {
	p := in.Proof
	switch p {
	case iamdomain.SessionProof{Password: p.Password, Factor: p.Factor}:
		if p.Password != "" {
			return "password", nil
		}
	case iamdomain.SessionProof{Issuer: p.Issuer, VouchedAt: p.VouchedAt, Factor: p.Factor}:
		if p.Issuer != "" && p.VouchedAt != nil {
			return "issuer", nil
		}
	case iamdomain.SessionProof{Continues: p.Continues, Factor: p.Factor}:
		// A factor beside no counters is the first case's, and refused there.
		if p.Factor != "" {
			return "continued", nil
		}
	}
	return "", fmt.Errorf("%w: another node's sign-in opens a session on a password, on "+
		"an issuer's word and the counters it was given at, or on a second factor and the "+
		"counters of the session it replaces", iamdomain.ErrProofUnstated)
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

// SignInByIssuer is who the issuer's account under blind is linked to, with nobody
// proved at end, the identity log's end read before.
func (c Callers) SignInByIssuer(ctx context.Context, blind string, end uint64) (iamdomain.IssuerSignIn, error) {
	return call(ctx, c.r, opIdentitySignInByIssuer, nil, issuerSignInArgs{Blind: blind, End: end,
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
	if _, unstated := ProvedElsewhere(in); unstated == nil && errors.Is(err, iamdomain.ErrProofUnstated) {
		// A PROOF THIS BUILD TAKES, REFUSED AS NONE, is an older build's answer
		// ([anothersToGive]), and no other node was left: nothing ran anywhere.
		return iamdomain.SessionOpened{}, &ErrUnserved{Detail: err.Error()}
	}
	return opened, err
}

// SecondFactor records a second factor as used.
func (x Opens) SecondFactor(ctx context.Context, by iamdomain.Author, in iamdomain.FactorSpend) (
	iamdomain.FactorSpent, error) {
	spent, err := call(ctx, x.r, opIdentitySpendFactor, nil, spendFactorArgs{By: by, Spend: in})
	x.r.Observe(spent.Result.Position)
	return spent, err
}
