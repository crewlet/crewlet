package estate

import (
	"context"

	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// OwnChanger makes what somebody changes of their own account, from a node whose
// own identity copy is out of service. THE PERSON A CHANGE NAMES IS ITS AUTHOR,
// judged so on the rows it is made on.
//
// WHAT SOMEBODY TYPED STAYS WHERE IT WAS TYPED: a password crosses as the digest
// the asking node sealed, a seed sealed too, codes and a token's secret as what
// checks them, and the proof of the old password as the id of the credential.
type OwnChanger interface {
	// ChangePassword takes the current password, proved in the same request, for
	// the step-up every other change needs. It ends the person's sessions, and
	// answers at which epoch.
	ChangePassword(ctx context.Context, by ChangeAuthor, c iamdomain.OwnPassword) (iamdomain.Ended, error)

	// EnrolAuthenticator is the one change a session that may only enrol makes,
	// and then of a first factor alone, as that node's rows hold the session.
	EnrolAuthenticator(ctx context.Context, by ChangeAuthor, c iamdomain.AuthenticatorEnrolment) (iamdomain.Ended, error)
	ReplaceRecoveryCodes(ctx context.Context, by ChangeAuthor, c iamdomain.RecoveryCodes) (iamdomain.Ended, error)
	LinkIssuer(ctx context.Context, by ChangeAuthor, c iamdomain.IssuerLinkEdit) (iamdomain.Ended, error)
	MintToken(ctx context.Context, by ChangeAuthor, c iamdomain.TokenMint) (iamdomain.TokenMinted, error)
}

var (
	opOwnPassword      = defineChange("identity.change_own_password", PeopleChanger.ChangePassword)
	opOwnAuthenticator = defineChange("identity.enrol_authenticator", PeopleChanger.EnrolAuthenticator)
	opOwnRecovery      = defineChange("identity.replace_recovery_codes", PeopleChanger.ReplaceRecoveryCodes)
	opOwnLink          = defineChange("identity.link_issuer", PeopleChanger.LinkIssuer)
	opOwnToken         = defineChange("identity.mint_own_token", PeopleChanger.MintToken)
)

// ChangePassword replaces the password its author proved, and ends their sessions.
func (x Changes) ChangePassword(ctx context.Context, c iamdomain.OwnPassword) (iamdomain.Ended, error) {
	return askChange(ctx, x, opOwnPassword, c, endAt)
}

// EnrolAuthenticator gives its author an authenticator app.
func (x Changes) EnrolAuthenticator(ctx context.Context, c iamdomain.AuthenticatorEnrolment) (iamdomain.Ended, error) {
	return askChange(ctx, x, opOwnAuthenticator, c, endAt)
}

// ReplaceRecoveryCodes gives its author a new set of recovery codes.
func (x Changes) ReplaceRecoveryCodes(ctx context.Context, c iamdomain.RecoveryCodes) (iamdomain.Ended, error) {
	return askChange(ctx, x, opOwnRecovery, c, endAt)
}

// LinkIssuer links its author's account at the company's issuer.
func (x Changes) LinkIssuer(ctx context.Context, c iamdomain.IssuerLinkEdit) (iamdomain.Ended, error) {
	return askChange(ctx, x, opOwnLink, c, endAt)
}

// MintToken adds a machine token of its author's.
func (x Changes) MintToken(ctx context.Context, c iamdomain.TokenMint) (iamdomain.TokenMinted, error) {
	return askChange(ctx, x, opOwnToken, c,
		func(m iamdomain.TokenMinted) statelog.Position { return m.Result.Position })
}
