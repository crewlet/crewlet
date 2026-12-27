package iamdomain

import (
	"context"
	"errors"
	"slices"

	"github.com/crewlet/crewlet/internal/statelog"
)

// THE CHANGES SOMEBODY MAKES TO HOW THEY PROVE WHO THEY ARE, each a write whose
// request is plain values, for the people API's reason (namedwrites.go). What a
// request states of its session or its proof is the caller's to have judged; the
// rule over what the person HOLDS is the request's own, run in the snapshot.

// AuthenticatorEnrolment is what giving a person an authenticator app needs.
type AuthenticatorEnrolment struct {
	PersonID string

	// CredentialID and SealedSeed are the authenticator's, the seed sealed as
	// that credential's by the caller, and Step the one its first code was at.
	CredentialID string
	SealedSeed   string
	Step         int64

	// FirstFactor is whether the enrolment may only be the person's first
	// second factor: it is asked through a session a password alone opened.
	// One they already hold is then [ErrFactorHeld].
	FirstFactor bool

	OpID   string
	Reason string
}

// ErrFactorHeld refuses a first enrolment for a person who holds a second factor.
//
// A PASSWORD NEVER OVERRIDES A FACTOR: a session that may only enrol is proved
// by a password alone, so without this whoever knew the password could enrol
// their own authenticator over the owner's. A whole session replaces its own.
var ErrFactorHeld = errors.New("two-step verification is already set up on " +
	"this account, and this session may only set up the first")

// Of is the credentials held with this authenticator in place of any other.
func (e AuthenticatorEnrolment) Of(held []Credential) ([]Credential, error) {
	if e.FirstFactor && slices.ContainsFunc(held, func(c Credential) bool {
		return c.Method.SecondFactor() && c.RevokedAt.IsZero()
	}) {
		return nil, ErrFactorHeld
	}
	return append(withoutMethod(held, MethodTOTP),
		TOTPCredential(e.CredentialID, e.SealedSeed, e.Step)), nil
}

// EnrolAuthenticator gives a person an authenticator app, in place of the one
// they hold.
func (w *Writer) EnrolAuthenticator(ctx context.Context, in AuthenticatorEnrolment) (
	statelog.Result, error) {

	return w.SetCredentials(ctx, CredentialSet{
		PersonID: in.PersonID, OpID: in.OpID, Reason: in.Reason, Apply: in.Of,
	})
}

// RecoveryCodes is what giving a person a new set of recovery codes needs.
type RecoveryCodes struct {
	PersonID string

	// CredentialID is the set's, and Verifiers the codes' hashes, never a code.
	CredentialID string
	Verifiers    []string

	OpID   string
	Reason string
}

// ErrNoAuthenticator refuses recovery codes to a person who holds no
// authenticator app. Codes held alone are a second factor every sign-in asks
// for, with ten single-use answers and no way to make more.
var ErrNoAuthenticator = errors.New("recovery codes need an authenticator " +
	"app they stand in for")

// Of is the credentials held with this set in place of any other.
func (r RecoveryCodes) Of(held []Credential) ([]Credential, error) {
	if !slices.ContainsFunc(held, unrevoked(MethodTOTP)) {
		return nil, ErrNoAuthenticator
	}
	return append(withoutMethod(held, MethodRecovery),
		RecoveryCredential(r.CredentialID, r.Verifiers)), nil
}

// ReplaceRecoveryCodes gives a person a new set of recovery codes, in place of
// the one they hold.
func (w *Writer) ReplaceRecoveryCodes(ctx context.Context, in RecoveryCodes) (
	statelog.Result, error) {

	return w.SetCredentials(ctx, CredentialSet{
		PersonID: in.PersonID, OpID: in.OpID, Reason: in.Reason, Apply: in.Of,
	})
}

// withoutMethod is a copy of held with no credential of one method.
func withoutMethod(held []Credential, method CredentialMethod) []Credential {
	return slices.DeleteFunc(slices.Clone(held),
		func(c Credential) bool { return c.Method == method })
}

// OwnPassword is what somebody changing their own password needs.
type OwnPassword struct {
	PersonID string

	// Proved is the id of the password credential the caller verified. BY ITS
	// ID, never its bytes: every password set is a new credential, while a
	// re-hash or a rekey rewrites how the same password is stored.
	Proved string

	// CredentialID and Verifier are the new password's ([PasswordSet]).
	CredentialID string
	Verifier     string

	OpID   string
	Reason string
}

// ErrPasswordMoved refuses a change whose person's password is no longer the one
// its caller verified: somebody changed or reset it in between.
var ErrPasswordMoved = errors.New("the password this request verified is no " +
	"longer the one held")

// Check refuses unless held still has the password this change was proved by.
func (o OwnPassword) Check(held []Credential) error {
	proved := unrevoked(MethodPassword)
	if !slices.ContainsFunc(held, func(c Credential) bool {
		return c.ID == o.Proved && proved(c)
	}) {
		return ErrPasswordMoved
	}
	return nil
}

// ChangeOwnPassword replaces the password its caller proved, under
// [Writer.SetPassword]'s rules, and answers the epoch their sessions ended at.
func (w *Writer) ChangeOwnPassword(ctx context.Context, in OwnPassword) (Ended, error) {
	return w.setPassword(ctx, PasswordSet{
		PersonID: in.PersonID, CredentialID: in.CredentialID, Verifier: in.Verifier,
		Check: func(p Person, _ Counters) error { return in.Check(p.Credentials) },
		OpID:  in.OpID, Reason: in.Reason,
	})
}
