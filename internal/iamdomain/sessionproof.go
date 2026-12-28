package iamdomain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// SessionProof is what was proved for a session that opens, judged in the
// snapshot its record is formed from ([Writer.OpenSession]), so the proof and
// the epoch the session opens at are read together: a session opens only while
// what was proved for it still holds.
//
// EXACTLY ONE of Token, Password, Issuer and Continues says how; the zero value
// proves nothing and is refused. A credential is named by its ID, never its
// bytes: a digest rewritten at a new cost or under a new key is the same one.
type SessionProof struct {
	// Token is a Tier A token presented as itself: the session's person is the
	// token's own login ([iam.TokenLogin]), whose secret is the config file's,
	// so there is no row to judge.
	Token bool

	// Password is the id of the password credential that was proved. ALONE IT
	// OPENS NOTHING for somebody who holds a second factor.
	Password string

	// Issuer is the issuer link ([Blinder.IssuerSubject]) the issuer vouched
	// for. Whether a second factor is asked beside it is the company's policy,
	// which the surface decides.
	Issuer string

	// VouchedAt is where the person's counters stood when the issuer vouched,
	// stated with Issuer and never without it. An issuer's word is said once,
	// where a password can be presented again, so what has ended the person's
	// sessions since has ended it too. The counters are read right after the
	// issuer's answer.
	VouchedAt *Counters

	// Continues is what the replaced session was opened at, for a session that
	// keeps its sign-in's proof, judged as VouchedAt is. A second factor is
	// always proved beside it. That the replaced session itself still stood is
	// judged by its close, which comes first ([Writer.CloseSession]), and not here.
	Continues *Counters

	// Factor is the id of the second factor's credential that was proved, an
	// authenticator's or the recovery codes', or empty for none.
	Factor string
}

// ErrProofOver refuses a session whose proof no longer holds on the rows it
// would open on: the credential was replaced or revoked, the issuer link moved,
// a second factor was set up, what it was given at has ended, or the person may
// not act. Nothing is published, and it is answered as every failed sign-in is.
var ErrProofOver = errors.New("iamdomain: what was proved for this session no longer holds")

// ErrProofUnstated refuses a session whose caller stated no proof, or one that
// contradicts itself: a mistake in this program, which no retry changes.
var ErrProofUnstated = errors.New("iamdomain: opening a session needs the one thing that was proved for it")

// validate refuses a proof that says nothing, or two things, of person.
func (p SessionProof) validate(person string) error {
	ways := 0
	for _, said := range []bool{p.Token, p.Password != "", p.Issuer != "", p.Continues != nil} {
		if said {
			ways++
		}
	}
	switch {
	case ways != 1:
		return fmt.Errorf("%w: a token, a password, an issuer link or the "+
			"session it continues", ErrProofUnstated)
	case p.Token != strings.HasPrefix(person, iam.TokenLoginPrefix):
		return fmt.Errorf("%w: a Tier A token's session is its own login's, "+
			"and nobody else's is a token's", ErrProofUnstated)
	case (p.Issuer != "") != (p.VouchedAt != nil):
		return fmt.Errorf("%w: an issuer link goes with the counters it was "+
			"vouched for at", ErrProofUnstated)
	case p.Token && p.Factor != "", p.Continues != nil && p.Factor == "":
		return fmt.Errorf("%w: a session that continues another's proof needs "+
			"the second factor proved for it, and a token's has none", ErrProofUnstated)
	}
	return nil
}

// judge refuses p where it does not hold of person in tx's snapshot, whose
// counters are now, and answers the blind of the issuer's account linked to them
// there, empty for none.
//
// ROWS THAT DO NOT HOLD THE PERSON ARE BEHIND, never a verdict: one who was
// removed is refused before this ([removedPersonIn]).
func (p SessionProof) judge(ctx context.Context, tx *sql.Tx, person string, now Counters) (string, error) {
	if p.Token {
		return "", nil
	}
	held, err := heldPerson(ctx, tx, person)
	if errors.Is(err, ErrNotFound) {
		return "", notHeldYet(person)
	}
	if err != nil {
		return "", err
	}
	_, names, err := identityOf(ctx, tx, person)
	if err != nil {
		return "", err
	}
	if !p.holds(held, names.Issuer, now) {
		return "", ErrProofOver
	}
	return names.Issuer, nil
}

// holds is [SessionProof.judge]'s verdict on the rows it read.
func (p SessionProof) holds(held Person, link string, now Counters) bool {
	switch {
	case !held.Stage.MayAct():
		return false
	case p.Password != "" && !holdsLive(held, p.Password, MethodPassword):
		return false
	case p.Issuer != "" && p.Issuer != link:
		return false
	case movedPast(p.VouchedAt, now), movedPast(p.Continues, now):
		return false
	case p.Factor != "":
		return holdsLive(held, p.Factor, SecondFactorMethods...)
	}
	return p.Password == "" || !holdsLive(held, "", SecondFactorMethods...)
}

// movedPast is [Counters.MovedPast] what a proof was stated at, or false where
// none was.
func movedPast(stated *Counters, now Counters) bool {
	return stated != nil && now.MovedPast(*stated)
}

// holdsLive reports whether held has a credential of one of methods that is not
// revoked: the one called id, or any where id is empty.
func holdsLive(held Person, id string, methods ...CredentialMethod) bool {
	return slices.ContainsFunc(held.Credentials, func(c Credential) bool {
		return (id == "" || c.ID == id) && slices.Contains(methods, c.Method) &&
			c.RevokedAt.IsZero()
	})
}

// notHeldYet is a decide whose snapshot does not hold the person it is about.
func notHeldYet(person string) error {
	return &statelog.Unavailable{Reason: statelog.ReasonBehind,
		Detail: "this node's rows don't hold person " + person + " yet"}
}
