package engine

import (
	"context"
	"errors"
	"strings"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT SOMEBODY CHANGES OF THEIR OWN ACCOUNT, for another data node
// ([estate.OwnChanger]) and through one ([OwnAccountElsewhere]): judged as the
// people pages' changes are, and besides, that the account is their own.

// own is this node's writer for a change to person's own account, whose author is
// that person and nobody for them, judged as [peopleChanges.as] judges one.
//
// WRITTEN FOR THEM, UNDER THIS NODE'S AUTHORITY, as such a change is on a sound copy
// ([iamdomain.Writer.For]): it rests on what they proved and no permission of theirs.
//
// REFUSED, IT IS LOOKED FOR FIRST: the change may be on these rows already, made for
// an ask nobody heard the answer of, and may be what ended the session it is asked
// through. The writer answered then decides nothing, so only the ledger can say yes.
func (c peopleChanges) own(ctx context.Context, by estate.ChangeAuthor, g gesture, person string,
	also func(ctx context.Context, rows *iamdomain.Reader) error) (*iamdomain.Writer, error) {

	author, judge, err := c.judged(ctx, by, onOwn(g, person), ofTheirOwn(person, also))
	var refused *authz.Refused
	switch {
	case errors.As(err, &refused):
		return c.writer.Judged(c.rows, func(context.Context, *iamdomain.Reader) error { return err }), nil
	case err != nil:
		return nil, err
	}
	return c.writer.For(author).Judged(c.rows, judge), nil
}

func onOwn(g gesture, person string) gesture {
	g.object = authz.Object{Kind: authz.KindPerson, Owner: person}
	return g
}

// ofTheirOwn refuses a change to person's account whose author is somebody else, then
// asks also, nil for nothing more.
func ofTheirOwn(person string, also func(ctx context.Context, rows *iamdomain.Reader) error) func(
	context.Context, *iamdomain.Reader, iam.Principal) error {

	return func(ctx context.Context, rows *iamdomain.Reader, p iam.Principal) error {
		if p.Kind != iam.KindPerson || p.ID.String() != person {
			return iamdomain.ErrOwnCopyNeeded
		}
		if also == nil {
			return nil
		}
		return also(ctx, rows)
	}
}

// ChangePassword is `POST /auth/password`, whose request carried the current one.
func (c peopleChanges) ChangePassword(ctx context.Context, by estate.ChangeAuthor, in iamdomain.OwnPassword) (
	iamdomain.Ended, error) {

	w, err := c.own(ctx, by, gesture{action: authz.ActionCredentialProof, proves: true}, in.PersonID, nil)
	if err != nil {
		return iamdomain.Ended{}, err
	}
	return w.ChangeOwnPassword(ctx, in)
}

// EnrolAuthenticator is `POST /auth/totp`. A FIRST FACTOR ONLY through a session
// these rows say may only enrol, whatever the asking node says of it.
func (c peopleChanges) EnrolAuthenticator(ctx context.Context, by estate.ChangeAuthor,
	in iamdomain.AuthenticatorEnrolment) (iamdomain.Ended, error) {

	w, err := c.own(ctx, by, gesture{action: authz.ActionCredentialProof, enrols: true}, in.PersonID,
		func(ctx context.Context, rows *iamdomain.Reader) error {
			lineage, isSession := strings.CutPrefix(by.Credential, iam.SessionPrefix)
			if !isSession {
				return nil
			}
			held, err := rows.Resolve(ctx, lineage, in.PersonID)
			if err != nil {
				return cannotJudge("this node can't read the session the change was asked through: " + err.Error())
			}
			in.FirstFactor = in.FirstFactor || held.Session.EnrolmentOnly
			return nil
		})
	if err != nil {
		return iamdomain.Ended{}, err
	}
	result, err := w.EnrolAuthenticator(ctx, in)
	return iamdomain.Ended{Result: result}, err
}

// ReplaceRecoveryCodes is `POST /auth/totp/recovery`.
func (c peopleChanges) ReplaceRecoveryCodes(ctx context.Context, by estate.ChangeAuthor, in iamdomain.RecoveryCodes) (
	iamdomain.Ended, error) {

	w, err := c.own(ctx, by, gesture{action: authz.ActionCredentialProof}, in.PersonID, nil)
	if err != nil {
		return iamdomain.Ended{}, err
	}
	result, err := w.ReplaceRecoveryCodes(ctx, in)
	return iamdomain.Ended{Result: result}, err
}

// LinkIssuer is the return from the issuer of somebody linking their account. THEIR
// STEP-UP IS JUDGED AS IT STOOD WHEN THEY SET OUT, which is when a node with a sound
// copy judges it: the time they took there is theirs.
func (c peopleChanges) LinkIssuer(ctx context.Context, by estate.ChangeAuthor, in iamdomain.IssuerLinkEdit) (
	iamdomain.Ended, error) {

	if in.Issuer == "" {
		return iamdomain.Ended{}, iamdomain.ErrOwnCopyNeeded
	}
	by.StepUp += in.Began.Age(c.fleet)
	w, err := c.own(ctx, by, gesture{action: authz.ActionCredentialProof}, in.PersonID, nil)
	if err != nil {
		return iamdomain.Ended{}, err
	}
	result, err := w.SetIssuerLink(ctx, in)
	return iamdomain.Ended{Result: result}, err
}

// MintToken is `POST /iam/credentials` for the caller's own account. AS ITS OWNER, not
// for them: what a token may carry is what they may confer.
func (c peopleChanges) MintToken(ctx context.Context, by estate.ChangeAuthor, in iamdomain.TokenMint) (
	iamdomain.TokenMinted, error) {

	w, err := c.as(ctx, by, onPerson(authz.ActionCredentialWrite, in.PersonID), ofTheirOwn(in.PersonID, nil))
	if err != nil {
		return iamdomain.TokenMinted{}, err
	}
	return w.MintToken(ctx, in)
}

// OwnAccountElsewhere makes what one person changes of their own account through
// another data node, for a node whose identity copy is out of service.
type OwnAccountElsewhere struct{ pages PeopleWriter }

// OwnAccountElsewhere is p's, under the settings this node's guard admitted them by.
func (e *Engine) OwnAccountElsewhere(own *iamdomain.Writer, p iam.Principal,
	settings func(context.Context) auth.LineageSettings) OwnAccountElsewhere {
	return OwnAccountElsewhere{pages: e.PeopleWriter(own, p, settings)}
}

// ChangeOwnPassword replaces the person's password
// ([iamdomain.Writer.ChangeOwnPassword]). WHAT IT ENDED IS HELD HERE too, or this
// node's own rows would go on serving their other sessions.
func (o OwnAccountElsewhere) ChangeOwnPassword(ctx context.Context, in iamdomain.OwnPassword) (iamdomain.Ended, error) {
	ended, err := changeElsewhere(ctx, o.pages, in.OpID,
		func(ctx context.Context, x estate.Changes) (iamdomain.Ended, error) { return x.ChangePassword(ctx, in) },
		unknownEnd)
	if err == nil && durable(ended.Result) {
		o.pages.engine.revokedThrough(in.PersonID, ended)
	}
	return ended, err
}

// EnrolAuthenticator gives the person an authenticator app
// ([iamdomain.Writer.EnrolAuthenticator]).
func (o OwnAccountElsewhere) EnrolAuthenticator(ctx context.Context, in iamdomain.AuthenticatorEnrolment) (
	statelog.Result, error) {
	return o.changed(ctx, in.OpID, in.PersonID,
		func(ctx context.Context, x estate.Changes) (iamdomain.Ended, error) {
			return x.EnrolAuthenticator(ctx, in)
		})
}

// ReplaceRecoveryCodes gives the person a new set of recovery codes
// ([iamdomain.Writer.ReplaceRecoveryCodes]).
func (o OwnAccountElsewhere) ReplaceRecoveryCodes(ctx context.Context, in iamdomain.RecoveryCodes) (
	statelog.Result, error) {
	return o.changed(ctx, in.OpID, in.PersonID,
		func(ctx context.Context, x estate.Changes) (iamdomain.Ended, error) {
			return x.ReplaceRecoveryCodes(ctx, in)
		})
}

// SetIssuerLink links the person's account at the issuer
// ([iamdomain.Writer.SetIssuerLink]).
func (o OwnAccountElsewhere) SetIssuerLink(ctx context.Context, in iamdomain.IssuerLinkEdit) (statelog.Result, error) {
	return o.changed(ctx, in.OpID, in.PersonID,
		func(ctx context.Context, x estate.Changes) (iamdomain.Ended, error) { return x.LinkIssuer(ctx, in) })
}

// changed makes one change that ends nothing.
func (o OwnAccountElsewhere) changed(ctx context.Context, opID, person string,
	ask func(context.Context, estate.Changes) (iamdomain.Ended, error)) (statelog.Result, error) {

	ended, err := changeElsewhere(ctx, o.pages, opID, ask, unknownEnd)
	if err == nil && durable(ended.Result) {
		o.pages.given(ended.Result, iamdomain.Moved{People: []string{person}})
	}
	return ended.Result, err
}

// MintToken adds a machine token ([iamdomain.Writer.MintToken]): while this node's
// copy is out of service one of the caller's own, and nobody else's.
func (w PeopleWriter) MintToken(ctx context.Context, in iamdomain.TokenMint) (iamdomain.TokenMinted, error) {
	switch {
	case !w.out(ctx):
		return w.Writer.MintToken(ctx, in)
	case w.caller.Kind != iam.KindPerson || w.caller.ID.String() != in.PersonID:
		return iamdomain.TokenMinted{}, iamdomain.ErrOwnCopyNeeded
	}
	minted, err := changeElsewhere(ctx, w, in.OpID,
		func(ctx context.Context, x estate.Changes) (iamdomain.TokenMinted, error) {
			return x.MintToken(ctx, in)
		},
		func(r statelog.Result) iamdomain.TokenMinted { return iamdomain.TokenMinted{Result: r} })
	if err == nil && durable(minted.Result) {
		w.given(minted.Result, iamdomain.Moved{People: []string{in.PersonID}})
	}
	return minted, err
}
