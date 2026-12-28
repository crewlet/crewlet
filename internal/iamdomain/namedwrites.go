package iamdomain

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE CHANGES THE PEOPLE API MAKES TO A PERSON'S OWN DOCUMENT, each a write
// whose request is plain values. The rule that forms the new document is a
// method of the request, run inside the record's snapshot, so it is stated
// beside the record it decides and never in a handler. It is exported so that a
// surface's test double runs this rule instead of a copy of it.

// CredentialRevocation is what withdrawing one credential needs.
type CredentialRevocation struct {
	PersonID string

	// CredentialID names the credential. One the person does not hold, or that
	// was revoked before, changes nothing and is no refusal.
	CredentialID string

	// MayProve is whether the caller was admitted to change how the person
	// proves who they are. Without it only a machine token is withdrawn, and
	// anything else is [ErrProofNeeded].
	MayProve bool

	OpID   string
	Reason string
}

// EndedCredential is one credential a revocation withdrew.
type EndedCredential struct {
	ID     string
	Method CredentialMethod
}

// CredentialRevoked is what a revocation came to.
type CredentialRevoked struct {
	statelog.Result

	// Ended is every credential the record withdrew: the one named, and the
	// recovery codes with the last authenticator they stand in for. Empty where
	// nothing was left to withdraw, and on a collapsed or unknown result, whose
	// record this call cannot describe.
	Ended []EndedCredential
}

// ErrProofNeeded is a revocation naming a credential its caller was not admitted
// to withdraw. A refusal and not a skip: stepped over, it would publish the set
// unchanged and leave a record of a revocation that did not happen.
var ErrProofNeeded = errors.New("revoking this credential changes how its " +
	"owner proves who they are, which this request may not do")

// Of is what this revocation leaves of the credentials held, each withdrawn one
// marked at now, and which those are.
//
// THE LAST AUTHENTICATOR TAKES ITS RECOVERY CODES WITH IT, as
// [WithoutSecondFactor] takes both: codes stand in for an authenticator, and
// held alone they are a second factor every sign-in asks for, with ten
// single-use answers and no way to make more.
func (r CredentialRevocation) Of(held []Credential, now time.Time) (
	[]Credential, []EndedCredential, error) {

	left := slices.Clone(held)
	var ended []EndedCredential
	withdraw := func(c *Credential) {
		c.RevokedAt = now
		ended = append(ended, EndedCredential{ID: c.ID, Method: c.Method})
	}
	for i, c := range left {
		if c.ID != r.CredentialID || !c.RevokedAt.IsZero() {
			continue
		}
		if c.Method != MethodToken && !r.MayProve {
			return nil, nil, ErrProofNeeded
		}
		withdraw(&left[i])
	}
	if len(ended) != 1 || ended[0].Method != MethodTOTP ||
		slices.ContainsFunc(left, unrevoked(MethodTOTP)) {
		return left, ended, nil
	}
	for i := range left {
		if unrevoked(MethodRecovery)(left[i]) {
			withdraw(&left[i])
		}
	}
	return left, ended, nil
}

// unrevoked matches a credential of one method that nothing has revoked.
func unrevoked(method CredentialMethod) func(Credential) bool {
	return func(c Credential) bool {
		return c.Method == method && c.RevokedAt.IsZero()
	}
}

// RevokeCredential withdraws one of a person's credentials, marking it revoked
// and never deleting it: an investigation looks for when it was withdrawn and
// by whom.
func (w *Writer) RevokeCredential(ctx context.Context, in CredentialRevocation) (
	CredentialRevoked, error) {

	var ended []EndedCredential
	result, err := w.SetCredentials(ctx, CredentialSet{
		PersonID: in.PersonID, OpID: in.OpID, Reason: in.Reason,
		Apply: func(held []Credential) (left []Credential, err error) {
			left, ended, err = in.Of(held, w.Now().UTC())
			return left, err
		},
	})
	if err != nil || result.Collapsed || result.Outcome == statelog.OutcomeUnknown {
		return CredentialRevoked{Result: result}, err
	}
	return CredentialRevoked{Result: result, Ended: ended}, nil
}

// SecondFactorReset is what clearing a person's second factor needs.
type SecondFactorReset struct {
	PersonID string
	OpID     string
	Reason   string
}

// WithoutSecondFactor is held without its authenticators and recovery codes.
func WithoutSecondFactor(held []Credential) []Credential {
	left := make([]Credential, 0, len(held))
	for _, c := range held {
		if c.Method != MethodTOTP && c.Method != MethodRecovery {
			left = append(left, c)
		}
	}
	return left
}

// ResetSecondFactor clears a person's authenticators and recovery codes. It ends
// no session: one opened WITH the factor outlives it until [Writer.Revoke],
// which a caller resetting it for somebody else asks next.
func (w *Writer) ResetSecondFactor(ctx context.Context, in SecondFactorReset) (
	statelog.Result, error) {

	return w.SetCredentials(ctx, CredentialSet{
		PersonID: in.PersonID, OpID: in.OpID, Reason: in.Reason,
		Apply: func(held []Credential) ([]Credential, error) {
			return WithoutSecondFactor(held), nil
		},
	})
}

// PasswordLinkIssue is what issuing somebody a one-time password link needs.
type PasswordLinkIssue struct {
	PersonID string

	// CredentialID and Verifier are the link's, minted by the caller, who alone
	// holds its secret.
	CredentialID string
	Verifier     string
	ExpiresAt    fleettime.Deadline

	OpID   string
	Reason string
}

// ErrNoPassword refuses a password link for a service account, which signs in
// with no password at all.
var ErrNoPassword = errors.New("service accounts don't have passwords. " +
	"Create a new access token instead")

// ErrNotResettable refuses a password link for somebody whose stage a reset does
// not reach ([ResetStages]).
type ErrNotResettable struct{ Stage iam.Stage }

// Error says what to do first.
func (e *ErrNotResettable) Error() string {
	return fmt.Sprintf("this person is %s. Reactivate them before sending a "+
		"reset link", e.Stage)
}

// On is the person holding this link and no other outstanding one.
//
// THE ISSUER SEES THE LINK, so issuing it hands them the person's grants: may,
// which is [Writer.MayConfer], judges it as if every grant the person holds were
// being given to them from nothing.
func (i PasswordLinkIssue) On(p Person, now time.Time,
	may func(before, after []iam.Grant) error) (Person, error) {

	switch {
	case p.Kind != iam.KindPerson:
		return p, ErrNoPassword
	case !slices.Contains(ResetStages, p.Stage):
		return p, &ErrNotResettable{Stage: p.Stage}
	}
	if err := may(nil, p.Grants); err != nil {
		return p, err
	}
	p.Credentials = append(RevokeResetLinks(p.Credentials, now), Credential{
		V: DocumentVersion, ID: i.CredentialID, Method: MethodReset,
		Verifier: i.Verifier, ExpiresAt: i.ExpiresAt,
	})
	return p, nil
}

// IssuePasswordLink gives a person a one-time password link, revoking every
// outstanding one in the same record. A repeat of one that landed answers as it did
// while the link still opens ([Writer.landedAs]).
func (w *Writer) IssuePasswordLink(ctx context.Context, in PasswordLinkIssue) (
	statelog.Result, error) {

	result, err := w.UpdatePerson(ctx, PersonUpdate{
		PersonID: in.PersonID, OpID: in.OpID, Reason: in.Reason,
		Apply: func(p Person) (Person, error) {
			return in.On(p, w.Now().UTC(), w.MayConfer)
		},
	})
	if err == nil && result.Collapsed {
		_, err = w.landedAs(ctx, result, in.PersonID,
			Credential{ID: in.CredentialID, Method: MethodReset, Verifier: in.Verifier})
	}
	return result, err
}

// GrantsEdit is a change to the grants somebody holds: the whole set, or what to
// add and take away. The zero value changes nothing.
type GrantsEdit struct {
	// Set is the whole set, nil to leave it. It wins over the other two.
	Set *[]iam.Grant

	Add    []iam.Grant
	Remove []iam.Grant
}

// On is what this edit makes of the grants held, and whether it touches them.
func (e GrantsEdit) On(held []iam.Grant) ([]iam.Grant, bool) {
	if e.Set != nil {
		return *e.Set, true
	}
	if len(e.Add) == 0 && len(e.Remove) == 0 {
		return held, false
	}
	out := make([]iam.Grant, 0, len(held)+len(e.Add))
	for _, g := range held {
		if !slices.Contains(e.Remove, g) {
			out = append(out, g)
		}
	}
	for _, g := range e.Add {
		if !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	return out, true
}

// PersonEdit is what changing a person's name and grants needs.
type PersonEdit struct {
	PersonID string

	// Name is a new name in the clear, or nil to leave it ([PersonUpdate.Name]).
	Name *string

	// NameSealed is [PersonUpdate.NameSealed].
	NameSealed string

	// Grants is applied to what the person holds in the record's snapshot, never
	// to what an editor read earlier: another administrator's edit may have
	// landed in between, and this one changes only what it names.
	Grants GrantsEdit

	OpID   string
	Reason string
}

// EditPerson changes a person's name, their grants, or both, in one record under
// [Writer.UpdatePerson]'s rules.
func (w *Writer) EditPerson(ctx context.Context, in PersonEdit) (
	statelog.Result, error) {

	return w.UpdatePerson(ctx, PersonUpdate{
		PersonID: in.PersonID, Name: in.Name, NameSealed: in.NameSealed, OpID: in.OpID, Reason: in.Reason,
		Apply: func(p Person) (Person, error) {
			p.Grants, _ = in.Grants.On(p.Grants)
			return p, nil
		},
	})
}
