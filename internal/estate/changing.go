package estate

import (
	"context"
	"errors"
	"time"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// TAKING ACCESS AWAY AND GIVING IT THROUGH ANOTHER DATA NODE, from the people
// pages of one whose own identity copy is out of service.
//
// THE NODE THAT MAKES THE RECORD DECIDES WHETHER ITS AUTHOR MAY, on its own rows
// and in the record's own snapshot. What crosses is the NAME of the credential
// the caller was admitted through ([ChangeAuthor]), beside what the asking
// node's configuration says of its callers; never a decision. Of somebody new it is
// their name and address sealed, and what checks their link, never what opens it.
//
// A REFUSAL THERE IS ONE NODE'S while its rows are no newer than those the
// caller was admitted on: the next is asked, and it is the answer once every
// node that could be asked said the same ([authz.Refused]).

// ChangeAuthor is who asks for a change to people, as another node judges them.
type ChangeAuthor struct {
	// Credential is the credential's name ([iam.Principal.Via], or a Tier A
	// token's own login), never its secret.
	Credential string

	// AsOf is the rows the caller was admitted on, zero for a Tier A token's.
	AsOf iam.RowsAt

	// Admin and StepUp are the asking node's admin posture and step-up window.
	Admin  iam.AdminPosture
	StepUp time.Duration

	// Token and TokenGrants are the asking node's Tier A entry the caller's
	// authority rests on, its id and what it may do; empty for one resting on
	// none.
	Token       string
	TokenGrants []iam.Grant
}

// PeopleChange is one change: whom or what it is about, why, and the operation
// it is made under.
type PeopleChange struct {
	// Target is the person's id, the credential's or the invitation's; empty
	// for everybody.
	Target string

	// Owner is whose credential Target is, empty for every other change.
	Owner string

	Reason string
	OpID   string
}

// GrantsChange is a change to what one person may do and is called, applied to what the
// rows it is decided on say they hold.
type GrantsChange struct {
	Person string
	Grants iamdomain.GrantsEdit

	// NameSealed is a new name for them, sealed on the asking node, empty for none.
	// LEFT OFF THE WIRE THEN: a build that doesn't know it takes an edit without one,
	// and refuses one with it whole.
	NameSealed string `json:",omitempty"`

	Reason string
	OpID   string
}

// PeopleChanger makes the people pages' changes on a data node, and those somebody
// makes to their own account, each judged on that node's rows as [ChangeAuthor]'s.
type PeopleChanger interface {
	EndSessions(ctx context.Context, by ChangeAuthor, c PeopleChange) (iamdomain.Ended, error)
	EndEveryone(ctx context.Context, by ChangeAuthor, c PeopleChange) (iamdomain.Ended, error)
	Suspend(ctx context.Context, by ChangeAuthor, c PeopleChange) (iamdomain.Ended, error)
	Remove(ctx context.Context, by ChangeAuthor, c PeopleChange) (iamdomain.Ended, error)
	RevokeCredential(ctx context.Context, by ChangeAuthor, c PeopleChange) (iamdomain.CredentialRevoked, error)
	RemoveIssuerLink(ctx context.Context, by ChangeAuthor, c PeopleChange) (iamdomain.Ended, error)
	CancelInvitation(ctx context.Context, by ChangeAuthor, c PeopleChange) (iamdomain.Ended, error)

	Reactivate(ctx context.Context, by ChangeAuthor, c PeopleChange) (iamdomain.Ended, error)
	SetGrants(ctx context.Context, by ChangeAuthor, c GrantsChange) (iamdomain.Ended, error)
	SetIdentity(ctx context.Context, by ChangeAuthor, c iamdomain.IdentityEdit) (iamdomain.Ended, error)
	ResetSecondFactor(ctx context.Context, by ChangeAuthor, c PeopleChange) (iamdomain.Ended, error)
	IssuePasswordLink(ctx context.Context, by ChangeAuthor, c iamdomain.PasswordLinkIssue) (iamdomain.Ended, error)
	Invite(ctx context.Context, by ChangeAuthor, c iamdomain.SealedInvitation) (iamdomain.InvitedSealed, error)
	Create(ctx context.Context, by ChangeAuthor, c iamdomain.SealedCreation) (iamdomain.CreatedSealed, error)
	MintToken(ctx context.Context, by ChangeAuthor, c iamdomain.TokenMint) (iamdomain.TokenMinted, error)

	OwnChanger
}

type changeArgs[C any] struct {
	By     ChangeAuthor
	Change C

	// NotBefore is what the rows a change is judged on must hold.
	NotBefore iamdomain.Through
}

// errUnnamed is a change whose author no node could judge.
var errUnnamed = errors.New("estate: a change to people made through another node names the " +
	"credential it was asked through, and the admin posture of the node it was asked on")

// defineChange declares one change, made by whichever data node's rows hold
// everything the asking node's do.
func defineChange[C, T any](name string,
	run func(PeopleChanger, context.Context, ChangeAuthor, C) (T, error)) op[changeArgs[C], T] {

	return define(name, opIdempotentWrite, identityDomain, false,
		func(ctx context.Context, b Backend, _ *Actor, a changeArgs[C]) (T, error) {
			var none T
			if b.Changes == nil {
				return none, errNoHalf
			}
			if err := holdsPeople(ctx, b, a.NotBefore, false); err != nil {
				return none, err
			}
			return wayInHere(run(b.Changes, statelog.WithResolveBudget(ctx, wayInResolve), a.By, a.Change))
		}).refusedBeforeAsking(func(a changeArgs[C]) error {
		if a.By.Credential == "" || !a.By.Admin.Valid() {
			return errUnnamed
		}
		return nil
	}).byTheWayIn()
}

var (
	opPeopleEndSessions  = defineChange("identity.sign_out_person", PeopleChanger.EndSessions)
	opPeopleEndEveryone  = defineChange("identity.sign_out_everyone", PeopleChanger.EndEveryone)
	opPeopleSuspend      = defineChange("identity.suspend", PeopleChanger.Suspend)
	opPeopleRemove       = defineChange("identity.remove", PeopleChanger.Remove)
	opPeopleRevoke       = defineChange("identity.revoke_credential", PeopleChanger.RevokeCredential)
	opPeopleUnlink       = defineChange("identity.remove_issuer_link", PeopleChanger.RemoveIssuerLink)
	opPeopleCancelInvite = defineChange("identity.cancel_invitation", PeopleChanger.CancelInvitation)
	opPeopleReactivate   = defineChange("identity.reactivate", PeopleChanger.Reactivate)
	opPeopleSetGrants    = defineChange("identity.set_grants", PeopleChanger.SetGrants)
	opPeopleSetIdentity  = defineChange("identity.set_identity", PeopleChanger.SetIdentity)
	opPeopleResetFactor  = defineChange("identity.reset_second_factor", PeopleChanger.ResetSecondFactor)
	opPeoplePasswordLink = defineChange("identity.issue_password_link", PeopleChanger.IssuePasswordLink)
	opPeopleInvite       = defineChange("identity.invite", PeopleChanger.Invite)
	opPeopleCreate       = defineChange("identity.create", PeopleChanger.Create)
	opPeopleMintToken    = defineChange("identity.mint_token", PeopleChanger.MintToken)
)

// refusedOnRows is a change one node's rows refuse and another's may not
// ([authz.Refused]): that node ran nothing, so the router asks the next.
func refusedOnRows(err error) bool {
	var refused *authz.Refused
	return errors.As(err, &refused) && !refused.Newer
}

// anothersToGive is a refusal that is the asked node's own, so another may still do
// what it refused: one on its rows ([refusedOnRows]), or a session's proof its build
// doesn't know, which the asker's does ([Opens.Session]).
func anothersToGive(err error) bool {
	return refusedOnRows(err) || errors.Is(err, iamdomain.ErrProofUnstated)
}

// Changes makes the people pages' changes on a data node whose rows hold
// everything a position names. The engine alone holds it ([Router.Changes]).
type Changes struct {
	r         *Router
	by        ChangeAuthor
	notBefore iamdomain.Through
}

// Changes asks for by's changes. Each raises this node's floor to what it
// learned: the record's position, or that of newer rows that refused it, which
// the caller's next request is then admitted on.
func (r *Router) Changes(by ChangeAuthor, notBefore iamdomain.Through) Changes {
	return Changes{r: r, by: by, notBefore: notBefore}
}

func askChange[C, T any](ctx context.Context, x Changes, o op[changeArgs[C], T], c C,
	at func(T) statelog.Position) (T, error) {

	answer, err := call(ctx, x.r, o, nil, changeArgs[C]{By: x.by, Change: c, NotBefore: x.notBefore})
	x.r.Observe(at(answer))
	var (
		refused *authz.Refused
		unread  *iamdomain.NotReadBack
	)
	switch {
	case errors.As(err, &refused) && refused.Newer:
		x.r.Observe(iamdomain.ThroughOf(refused.Rows).At)
	case errors.As(err, &unread):
		// IT LANDED, so the same ask is answered on rows that hold it.
		x.r.Observe(unread.Result.Position)
	}
	return answer, err
}

func endAt(e iamdomain.Ended) statelog.Position { return e.Result.Position }

// EndSessions ends every session and machine token of Target's.
func (x Changes) EndSessions(ctx context.Context, c PeopleChange) (iamdomain.Ended, error) {
	return askChange(ctx, x, opPeopleEndSessions, c, endAt)
}

// EndEveryone ends everybody's.
func (x Changes) EndEveryone(ctx context.Context, c PeopleChange) (iamdomain.Ended, error) {
	return askChange(ctx, x, opPeopleEndEveryone, c, endAt)
}

// Suspend suspends Target.
func (x Changes) Suspend(ctx context.Context, c PeopleChange) (iamdomain.Ended, error) {
	return askChange(ctx, x, opPeopleSuspend, c, endAt)
}

// Remove removes Target from the directory.
func (x Changes) Remove(ctx context.Context, c PeopleChange) (iamdomain.Ended, error) {
	return askChange(ctx, x, opPeopleRemove, c, endAt)
}

// RevokeCredential revokes Target, one of Owner's.
func (x Changes) RevokeCredential(ctx context.Context, c PeopleChange) (iamdomain.CredentialRevoked, error) {
	return askChange(ctx, x, opPeopleRevoke, c,
		func(r iamdomain.CredentialRevoked) statelog.Position { return r.Position })
}

// RemoveIssuerLink removes Target's single sign-on link, and ends nothing.
func (x Changes) RemoveIssuerLink(ctx context.Context, c PeopleChange) (iamdomain.Ended, error) {
	return askChange(ctx, x, opPeopleUnlink, c, endAt)
}

// CancelInvitation withdraws the invitation Target.
func (x Changes) CancelInvitation(ctx context.Context, c PeopleChange) (iamdomain.Ended, error) {
	return askChange(ctx, x, opPeopleCancelInvite, c, endAt)
}

// Reactivate lets Target act again. What they held before stays ended.
func (x Changes) Reactivate(ctx context.Context, c PeopleChange) (iamdomain.Ended, error) {
	return askChange(ctx, x, opPeopleReactivate, c, endAt)
}

// SetGrants changes what one person may do, their name, or both.
func (x Changes) SetGrants(ctx context.Context, c GrantsChange) (iamdomain.Ended, error) {
	return askChange(ctx, x, opPeopleSetGrants, c, endAt)
}

// SetIdentity changes somebody's login, seat or both, the seat by the handle the
// organisation running here has for it ([iamdomain.Writer.PlaceIdentity]).
func (x Changes) SetIdentity(ctx context.Context, c iamdomain.IdentityEdit) (iamdomain.Ended, error) {
	return askChange(ctx, x, opPeopleSetIdentity, c, endAt)
}

// IssuePasswordLink gives somebody a one-time password link, whose secret stays on the
// asking node.
func (x Changes) IssuePasswordLink(ctx context.Context, c iamdomain.PasswordLinkIssue) (iamdomain.Ended, error) {
	return askChange(ctx, x, opPeoplePasswordLink, c, endAt)
}

// ResetSecondFactor clears Target's authenticators and recovery codes, and ends
// nothing.
func (x Changes) ResetSecondFactor(ctx context.Context, c PeopleChange) (iamdomain.Ended, error) {
	return askChange(ctx, x, opPeopleResetFactor, c, endAt)
}

// Invite issues an invitation this node sealed.
func (x Changes) Invite(ctx context.Context, c iamdomain.SealedInvitation) (iamdomain.InvitedSealed, error) {
	return askChange(ctx, x, opPeopleInvite, c,
		func(i iamdomain.InvitedSealed) statelog.Position { return i.Position })
}

// Create adds a person or a service account this node sealed.
func (x Changes) Create(ctx context.Context, c iamdomain.SealedCreation) (iamdomain.CreatedSealed, error) {
	return askChange(ctx, x, opPeopleCreate, c,
		func(i iamdomain.CreatedSealed) statelog.Position { return i.Position })
}

// MintToken adds a machine token of its author's, or of a service account's.
func (x Changes) MintToken(ctx context.Context, c iamdomain.TokenMint) (iamdomain.TokenMinted, error) {
	return askChange(ctx, x, opPeopleMintToken, c,
		func(m iamdomain.TokenMinted) statelog.Position { return m.Result.Position })
}
