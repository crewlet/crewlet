package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// CHANGES TO PEOPLE FOR ANOTHER DATA NODE, whose own identity copy is out of
// service ([estate.PeopleChanger]). This node judges the author again, by the
// request path's own rule ([auth.Lineages]) and the route's own row of the
// authority table, inside the snapshot the record is formed in.

// peopleChanges makes them, through this node's writer and over its rows.
type peopleChanges struct {
	writer *iamdomain.Writer
	rows   *iamdomain.Reader
	fleet  fleettime.Clock
}

var _ estate.PeopleChanger = peopleChanges{}

// gesture is one row of the authority table a change is judged by.
type gesture struct {
	action authz.Action
	object authz.Object

	// proves is a change whose request carried its author's proof, which needs no
	// step-up before it, and enrols the one a session that may only enrol makes.
	proves, enrols bool
}

func onPerson(action authz.Action, person string) gesture {
	return gesture{action: action, object: authz.Object{Kind: authz.KindPerson, Owner: person}}
}

// as is this node's writer as by, whose every record is judged again in its own
// snapshot: that its author may take g, and what also says.
//
// JUDGED ONCE BEFORE TOO, for whom the record names. Should the author's own name
// move between the two, this node declines, and the next names them right.
func (c peopleChanges) as(ctx context.Context, by estate.ChangeAuthor, g gesture,
	also func(ctx context.Context, rows *iamdomain.Reader, p iam.Principal) error) (*iamdomain.Writer, error) {

	author, judge, err := c.judged(ctx, by, g, also)
	if err != nil {
		return nil, err
	}
	return c.writer.As(author).Judged(c.rows, judge), nil
}

// judged is whom by stands for, who may take g as [peopleChanges.as] says, and what
// judges it again in a record's snapshot.
func (c peopleChanges) judged(ctx context.Context, by estate.ChangeAuthor, g gesture,
	also func(ctx context.Context, rows *iamdomain.Reader, p iam.Principal) error) (
	iam.Principal, iamdomain.Judge, error) {

	may := func(ctx context.Context, rows *iamdomain.Reader) (iam.Principal, error) {
		p, err := c.author(ctx, rows, by, g.enrols)
		if err == nil {
			err = c.judge(ctx, rows, by, p, g)
		}
		if err == nil && also != nil {
			err = also(ctx, rows, p)
		}
		return p, err
	}
	author, err := may(ctx, c.rows)
	if err != nil {
		return iam.Principal{}, nil, err
	}
	return author, func(ctx context.Context, rows *iamdomain.Reader) error {
		now, err := may(ctx, rows)
		if err == nil && iam.ActorFor(now) != iam.ActorFor(author) {
			return cannotJudge("the change's author goes by another name since it was asked")
		}
		return err
	}, nil
}

// cannotJudge is this node unable to say whether a change's author may make it:
// nothing was written, and another node is asked.
func cannotJudge(why string) error {
	return &statelog.Unavailable{Reason: statelog.ReasonBehind, Detail: why}
}

// author is whom by's credential stands for on rows, under the asking node's
// settings; enrolling is [auth.LineageSettings.Enrolling].
func (c peopleChanges) author(ctx context.Context, rows *iamdomain.Reader, by estate.ChangeAuthor,
	enrolling bool) (iam.Principal, error) {

	p, err := standsFor(ctx, rows, by.Credential, auth.LineageSettings{Admin: by.Admin, StepUp: by.StepUp,
		Token: config.APIToken{ID: by.Token, Grants: by.TokenGrants}, Enrolling: enrolling}, c.fleet)
	var over *authz.Refused
	if errors.As(err, &over) {
		return iam.Principal{}, onRows(over, by, rows)
	}
	return p, err
}

// standsFor is whom the credential called name stands for on rows, under settings,
// or a refusal ([authz.Refused.Over]) where it stands for nobody any more.
func standsFor(ctx context.Context, rows *iamdomain.Reader, name string, settings auth.LineageSettings,
	fleet fleettime.Clock) (iam.Principal, error) {

	lineages, err := auth.LineagesOver(judgedRows{rows}, settings, fleet)
	if err != nil {
		return iam.Principal{}, err
	}
	p, how := lineages.PrincipalFor(ctx, name, session.NeedWrite)
	switch how {
	case iam.Resolved:
		return p, nil
	case iam.Anonymous:
		return iam.Principal{}, &authz.Refused{Over: true}
	}
	return iam.Principal{}, cannotJudge("this node can't say whom the credential " + name + " stands for")
}

// judge is the authority table's answer for p on g.
func (c peopleChanges) judge(ctx context.Context, rows *iamdomain.Reader, by estate.ChangeAuthor,
	p iam.Principal, g gesture) error {

	if g.proves {
		p.ReauthAt = c.fleet.Proved().Lapse(by.StepUp)
	}
	d := authz.Decide(ctx, p, g.action, g.object, authz.NoChart{}, c.fleet)
	switch {
	case d.Unknown():
		return cannotJudge("this node can't decide " + string(g.action) + ": " + d.Err.Error())
	case !d.Allowed:
		return onRows(authz.RefusedBy(d), by, rows)
	}
	return nil
}

// onRows is a refusal with what the rows it was reached on held, READ AFTER
// THEM: a position before may be short of what they say, and would pass a change
// of the author's rights for the same rows.
func onRows(refused *authz.Refused, by estate.ChangeAuthor, rows *iamdomain.Reader) error {
	held, admitted := rows.Through(), iamdomain.ThroughOf(by.AsOf)
	refused.Rows = iam.RowsAt{Position: uint64(held.At.Packed()), Log: held.KeyedTo}
	refused.Newer = admitted.Known() && !admitted.Covers(held)
	return refused
}

// judgedRows is an identity reader as the request path's rule reads it.
type judgedRows struct{ *iamdomain.Reader }

func (r judgedRows) MachineToken(ctx context.Context, t credential.Token) (credential.TokenRow, error) {
	return r.Reader.MachineToken(ctx, t.ID)
}

// SessionStanding asks for no proof that a session's absence is one: these rows
// hold everything the caller was admitted on, its start included.
func (r judgedRows) SessionStanding(ctx context.Context, lineage string) (iamdomain.HeldSession, error) {
	return r.Reader.SessionStanding(ctx, lineage, 0)
}

func (r judgedRows) BoundSeat(ctx context.Context, login string) (session.PersonRow, error) {
	return boundRowOf(ctx, r.Reader, login)
}

// EndSessions ends what a person holds, as `DELETE /iam/people/{id}/sessions`.
func (c peopleChanges) EndSessions(ctx context.Context, by estate.ChangeAuthor, in estate.PeopleChange) (
	iamdomain.Ended, error) {

	w, err := c.as(ctx, by, onPerson(authz.ActionSessionEnd, in.Target), nil)
	if err != nil {
		return iamdomain.Ended{}, err
	}
	return w.EndSessions(ctx, w.Author(), in.Target, in.Reason, in.OpID)
}

// EndEveryone is `POST /iam/invalidate-all`.
func (c peopleChanges) EndEveryone(ctx context.Context, by estate.ChangeAuthor, in estate.PeopleChange) (
	iamdomain.Ended, error) {

	w, err := c.as(ctx, by, gesture{action: authz.ActionSessionInvalidate}, nil)
	if err != nil {
		return iamdomain.Ended{}, err
	}
	return w.InvalidateAll(ctx, in.OpID, in.Reason)
}

// Suspend is `PATCH /iam/people/{id}` to the stage suspended.
func (c peopleChanges) Suspend(ctx context.Context, by estate.ChangeAuthor, in estate.PeopleChange) (
	iamdomain.Ended, error) {

	w, err := c.as(ctx, by, gesture{action: authz.ActionDirectoryWrite}, nil)
	if err != nil {
		return iamdomain.Ended{}, err
	}
	return w.Suspend(ctx, in.Target, in.OpID, in.Reason)
}

// Remove is `DELETE /iam/people/{id}`.
func (c peopleChanges) Remove(ctx context.Context, by estate.ChangeAuthor, in estate.PeopleChange) (
	iamdomain.Ended, error) {

	w, err := c.as(ctx, by, gesture{action: authz.ActionDirectoryWrite}, nil)
	if err != nil {
		return iamdomain.Ended{}, err
	}
	result, err := w.Remove(ctx, in.Target, in.OpID, in.Reason)
	return iamdomain.Ended{Result: result}, err
}

// RevokeCredential is `DELETE /iam/credentials/{id}`: a machine token, or, by
// the row that asks more, what its owner proves themselves with. Never a second
// factor, whose loss gives a password alone the account.
func (c peopleChanges) RevokeCredential(ctx context.Context, by estate.ChangeAuthor, in estate.PeopleChange) (
	iamdomain.CredentialRevoked, error) {

	w, err := c.as(ctx, by, onPerson(authz.ActionCredentialWrite, in.Owner),
		func(ctx context.Context, rows *iamdomain.Reader, p iam.Principal) error {
			held, err := rows.Credentials(ctx, in.Owner)
			if err != nil {
				return cannotJudge("this node can't read what the credential is: " + err.Error())
			}
			for _, one := range held {
				switch {
				case one.ID != in.Target || one.Method == iamdomain.MethodToken:
				case one.Method == iamdomain.MethodTOTP, one.Method == iamdomain.MethodRecovery:
					return iamdomain.ErrOwnCopyNeeded
				default:
					return c.judge(ctx, rows, by, p, onPerson(authz.ActionCredentialProof, in.Owner))
				}
			}
			return nil
		})
	if err != nil {
		return iamdomain.CredentialRevoked{}, err
	}
	// THE PROOF WAS JUDGED ABOVE, in the snapshot the credential is withdrawn in.
	return w.RevokeCredential(ctx, iamdomain.CredentialRevocation{PersonID: in.Owner,
		CredentialID: in.Target, MayProve: true, OpID: in.OpID, Reason: in.Reason})
}

// RemoveIssuerLink is the first record of `DELETE /iam/people/{id}/issuer-link`,
// whose second is [peopleChanges.EndSessions].
func (c peopleChanges) RemoveIssuerLink(ctx context.Context, by estate.ChangeAuthor, in estate.PeopleChange) (
	iamdomain.Ended, error) {

	w, err := c.as(ctx, by, gesture{action: authz.ActionSignInWrite}, nil)
	if err != nil {
		return iamdomain.Ended{}, err
	}
	result, err := w.SetIssuerLink(ctx, iamdomain.IssuerLinkEdit{PersonID: in.Target, OpID: in.OpID,
		Reason: in.Reason})
	return iamdomain.Ended{Result: result}, err
}

// CancelInvitation is `DELETE /iam/invitations/{id}`.
func (c peopleChanges) CancelInvitation(ctx context.Context, by estate.ChangeAuthor, in estate.PeopleChange) (
	iamdomain.Ended, error) {

	w, err := c.as(ctx, by, gesture{action: authz.ActionDirectoryWrite}, nil)
	if err != nil {
		return iamdomain.Ended{}, err
	}
	result, err := w.CancelInvitation(ctx, in.Target, in.OpID, in.Reason)
	return iamdomain.Ended{Result: result}, err
}

// Reactivate is `PATCH /iam/people/{id}` to the stage active.
func (c peopleChanges) Reactivate(ctx context.Context, by estate.ChangeAuthor, in estate.PeopleChange) (
	iamdomain.Ended, error) {

	w, err := c.as(ctx, by, gesture{action: authz.ActionDirectoryWrite}, nil)
	if err != nil {
		return iamdomain.Ended{}, err
	}
	result, err := w.SetStage(ctx, in.Target, iam.StageActive, in.OpID, in.Reason)
	return iamdomain.Ended{Result: result}, err
}

// SetGrants is the permissions and the name of `PATCH /iam/people/{id}`: what the author
// may give is asked where the record is formed ([iamdomain.Writer.UpdatePerson]).
func (c peopleChanges) SetGrants(ctx context.Context, by estate.ChangeAuthor, in estate.GrantsChange) (
	iamdomain.Ended, error) {

	w, err := c.as(ctx, by, gesture{action: authz.ActionDirectoryWrite}, nil)
	if err != nil {
		return iamdomain.Ended{}, err
	}
	result, err := w.EditPerson(ctx, iamdomain.PersonEdit{PersonID: in.Person, Grants: in.Grants,
		NameSealed: in.NameSealed, OpID: in.OpID, Reason: in.Reason})
	return iamdomain.Ended{Result: result}, err
}

// SetIdentity is the login and the seat of `PATCH /iam/people/{id}`, the seat as the
// asking node's organisation has it.
func (c peopleChanges) SetIdentity(ctx context.Context, by estate.ChangeAuthor, in iamdomain.IdentityEdit) (
	iamdomain.Ended, error) {

	w, err := c.as(ctx, by, gesture{action: authz.ActionDirectoryWrite}, nil)
	if err != nil {
		return iamdomain.Ended{}, err
	}
	result, err := w.SetPlacedIdentity(ctx, in)
	ended := iamdomain.Ended{Result: result}
	if err == nil && durable(result) && result.Position.IsZero() {
		ended.Stood = c.rows.Through()
	}
	return ended, err
}

// ResetSecondFactor is the first record of `POST /iam/people/{id}/mfa/reset`,
// whose second is [peopleChanges.EndSessions].
func (c peopleChanges) ResetSecondFactor(ctx context.Context, by estate.ChangeAuthor, in estate.PeopleChange) (
	iamdomain.Ended, error) {

	w, err := c.as(ctx, by, gesture{action: authz.ActionSignInWrite}, nil)
	if err != nil {
		return iamdomain.Ended{}, err
	}
	result, err := w.ResetSecondFactor(ctx, iamdomain.SecondFactorReset{PersonID: in.Target, OpID: in.OpID,
		Reason: in.Reason})
	return iamdomain.Ended{Result: result}, err
}

// IssuePasswordLink is `POST /iam/people/{id}/password-reset`: that its author may
// confer what the person holds is asked where the record is formed
// ([iamdomain.PasswordLinkIssue.On]).
func (c peopleChanges) IssuePasswordLink(ctx context.Context, by estate.ChangeAuthor, in iamdomain.PasswordLinkIssue) (
	iamdomain.Ended, error) {

	w, err := c.as(ctx, by, gesture{action: authz.ActionSignInWrite}, nil)
	if err != nil {
		return iamdomain.Ended{}, err
	}
	result, err := w.IssuePasswordLink(ctx, in)
	return iamdomain.Ended{Result: result}, err
}

// Invite is `POST /iam/invitations`, for an address somebody signed in chose:
// never one whose link was made elsewhere, nor a company's first.
func (c peopleChanges) Invite(ctx context.Context, by estate.ChangeAuthor, in iamdomain.SealedInvitation) (
	iamdomain.InvitedSealed, error) {

	if in.Minted || in.Unclaimed {
		return iamdomain.InvitedSealed{}, iamdomain.ErrOwnCopyNeeded
	}
	w, err := c.as(ctx, by, gesture{action: authz.ActionSignInWrite}, nil)
	if err != nil {
		return iamdomain.InvitedSealed{}, err
	}
	return w.InviteSealed(ctx, in)
}

// Create is `POST /iam/people`, whose first password link a person has and a service
// account doesn't.
func (c peopleChanges) Create(ctx context.Context, by estate.ChangeAuthor, in iamdomain.SealedCreation) (
	iamdomain.CreatedSealed, error) {

	if !in.Kind.Valid() || (in.Kind == iam.KindPerson) != (in.Link != nil) {
		return iamdomain.CreatedSealed{}, iamdomain.ErrOwnCopyNeeded
	}
	w, err := c.as(ctx, by, gesture{action: authz.ActionSignInWrite}, nil)
	if err != nil {
		return iamdomain.CreatedSealed{}, err
	}
	return w.CreateSealed(ctx, in)
}

// MintToken is `POST /iam/credentials`. WHOSE ACCOUNT IT MAY BE FOR is asked where the
// record is formed: the author's own, or a service account's ([iamdomain.Writer.MintToken]).
func (c peopleChanges) MintToken(ctx context.Context, by estate.ChangeAuthor, in iamdomain.TokenMint) (
	iamdomain.TokenMinted, error) {

	w, err := c.as(ctx, by, onPerson(authz.ActionCredentialWrite, in.PersonID), nil)
	if err != nil {
		return iamdomain.TokenMinted{}, err
	}
	return w.MintToken(ctx, in)
}

// PeopleWriter is one caller's authority to change people, as the people pages
// use it: this node's own writer, and while its identity copy is out of service,
// another data node's for the changes that take access away or give it.
type PeopleWriter struct {
	// Writer is this node's, as the caller while they are signed in ([Engine.whileSignedIn]).
	// A CHANGE NOT OVERRIDDEN BELOW is its own, on whatever this node's copy allows, so each
	// one the people pages make is: put to another node while the copy is out of service, or
	// refused.
	*iamdomain.Writer

	engine   *Engine
	caller   iam.Principal
	settings func(context.Context) auth.LineageSettings
	// rows says what this node's own rows hold, which another's must too.
	rows interface{ Through() iamdomain.Through }
	// out is whether that copy is out of service ([Engine.identityOut]).
	out func(context.Context) bool
}

// PeopleWriter is p's, under the settings this node's guard admitted them by.
func (e *Engine) PeopleWriter(own *iamdomain.Writer, p iam.Principal,
	settings func(context.Context) auth.LineageSettings) PeopleWriter {
	return PeopleWriter{Writer: e.whileSignedIn(own.As(p), p, settings, false), engine: e, caller: p,
		settings: settings, rows: e.IAM(), out: e.identityOut}
}

// whileSignedIn is own making a change of p's only while the credential they ask
// through stands on the rows its record is formed from; enrolling is
// [auth.LineageSettings.Enrolling].
//
// THEIR REQUEST WAS LET IN ON EARLIER ONES, before it had come in whole, which its
// sender may draw out, and rows of this node's that may be a minute old: signed out
// meanwhile, they would be given a token or a permission that outlasts their end. Ask
// Crewlet's was as well: whom it asks for may have approved it after their end.
func (e *Engine) whileSignedIn(own *iamdomain.Writer, p iam.Principal, settings func(context.Context) auth.LineageSettings,
	enrolling bool) *iamdomain.Writer {

	name, ends := endedByRows(p)
	if !ends && !iam.ValidAssistName(name) {
		return own
	}
	return own.Judged(e.IAM(), func(ctx context.Context, rows *iamdomain.Reader) error {
		by := name
		if claims, assisted := auth.AssistOf(ctx); assisted {
			by = claims.Credential
		}
		mine := settings(ctx)
		mine.Enrolling = enrolling
		_, err := standsFor(ctx, rows, by, mine, e.FleetTime())
		return err
	})
}

// endedByRows is the credential p asks through where identity rows say whether it
// stands. They say nothing of a grant of the Dashboard Assistant's, whose request names
// the session that it asks through ([auth.AssistOf]), of a development principal, or of
// none.
func endedByRows(p iam.Principal) (name string, ends bool) {
	name, err := auth.LineageOf(p)
	return name, err == nil && !iam.ValidAssistName(name) && !strings.HasPrefix(name, auth.DevPrincipalLoginPrefix)
}

// PeopleChangedElsewhere reports that this node's identity copy is out of
// service, so a change to people is made from here only where [PeopleWriter] takes
// it to another node.
func (e *Engine) PeopleChangedElsewhere(ctx context.Context) bool { return e.identityOut(ctx) }

// author is the caller as another node judges them, or
// [iamdomain.ErrOwnCopyNeeded] for one whose credential no rows answer for
// ([endedByRows]).
func (w PeopleWriter) author(ctx context.Context) (estate.ChangeAuthor, error) {
	name, ends := endedByRows(w.caller)
	if !ends {
		return estate.ChangeAuthor{}, fmt.Errorf("%w (acting through %q)", iamdomain.ErrOwnCopyNeeded, w.caller.Via)
	}
	mine := w.settings(ctx)
	return estate.ChangeAuthor{Credential: name, AsOf: w.caller.AsOf, Admin: mine.Admin,
		StepUp: mine.StepUp, Token: mine.Token.ID, TokenGrants: mine.Token.Grants}, nil
}

// changeElsewhere makes one change on another data node.
//
// NEVER HERE where none made it, unlike a person's own sign-out ([endThrough]):
// what this node's rows still say of the caller may be over.
func changeElsewhere[T any](ctx context.Context, w PeopleWriter, opID string,
	ask func(context.Context, estate.Changes) (T, error), unknown func(statelog.Result) T) (T, error) {

	var none T
	by, err := w.author(ctx)
	if err != nil {
		return none, err
	}
	floor := w.rows.Through()
	if !floor.Known() {
		return none, fmt.Errorf("%w: %w", statelog.ErrUnavailable, errPositionUnknown)
	}
	// AND WHAT A PEOPLE PAGE SHOWED LAST, or a node behind it answers "nobody by
	// that name" about somebody on the page.
	for _, seen := range []iamdomain.Through{iamdomain.ThroughOf(by.AsOf), w.engine.peopleShown.through()} {
		if seen.Covers(floor) {
			floor = seen
		}
	}
	asking, cancel := context.WithTimeout(ctx, peerEndBudget)
	defer cancel()
	answer, err := ask(asking, w.engine.router.Changes(by, floor))
	var unserved *estate.ErrUnserved
	var unread *estate.ErrUnknownKeys
	switch {
	// A NODE THAT ANSWERED IT RAN OUT OF TIME may have written the record first.
	case errors.Is(err, estate.ErrOutcomeUnknown), errors.As(err, &unserved) && unserved.Silent(),
		errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		log.WarnContext(ctx, "people_change_unknown", "op_id", opID, "error", err)
		return unknown(statelog.Result{Outcome: statelog.OutcomeUnknown, OpID: opID}), nil
	case errors.As(err, &unserved), errors.As(err, &unread):
		return none, fmt.Errorf("%w: this node's identity copy is out of service, and no other "+
			"data node made the change: %w", statelog.ErrUnavailable, err)
	}
	return answer, err
}

// on is a record's position with the log it is on, where this node can say: the
// node that made it held everything these rows do ([estate.PeopleChanger]), so in
// their generation it wrote to their log. Of a later one the log isn't known.
func (w PeopleWriter) on(at statelog.Position) iamdomain.Through {
	record := iamdomain.Through{At: at}
	if mine := w.rows.Through(); mine.Known() && mine.At.Generation == at.Generation {
		record.KeyedTo = mine.KeyedTo
	}
	return record
}

func unknownEnd(r statelog.Result) iamdomain.Ended { return iamdomain.Ended{Result: r} }

// given is what a change that gave somebody something leaves here: the next people
// page holds it, on this node's own copy too once that is back, and what is open
// for them is checked again.
func (w PeopleWriter) given(result statelog.Result, moved iamdomain.Moved) {
	w.engine.peopleShown.saw(w.on(result.Position))
	w.engine.identityMoved(moved)
}

// Revoke ends everything person holds ([iamdomain.Writer.Revoke]).
func (w PeopleWriter) Revoke(ctx context.Context, person, opID, reason string) (statelog.Result, error) {
	if !w.out(ctx) {
		return w.Writer.Revoke(ctx, person, opID, reason)
	}
	ended, err := changeElsewhere(ctx, w, opID,
		func(ctx context.Context, x estate.Changes) (iamdomain.Ended, error) {
			return x.EndSessions(ctx, estate.PeopleChange{Target: person, Reason: reason, OpID: opID})
		}, unknownEnd)
	if err == nil && durable(ended.Result) {
		w.engine.revokedThrough(person, ended)
	}
	return ended.Result, err
}

// InvalidateAll ends everybody's ([iamdomain.Writer.InvalidateAll]).
func (w PeopleWriter) InvalidateAll(ctx context.Context, opID, reason string) (iamdomain.Ended, error) {
	if !w.out(ctx) {
		return w.Writer.InvalidateAll(ctx, opID, reason)
	}
	ended, err := changeElsewhere(ctx, w, opID,
		func(ctx context.Context, x estate.Changes) (iamdomain.Ended, error) {
			return x.EndEveryone(ctx, estate.PeopleChange{Reason: reason, OpID: opID})
		}, unknownEnd)
	if err == nil && durable(ended.Result) {
		w.engine.endedThrough.everybody(ended.Generation, ended.Result.Position)
		w.engine.identityMoved(iamdomain.Moved{Everyone: true})
	}
	return ended, err
}

// SetStage suspends a person or lets them act again ([iamdomain.Writer.SetStage]).
// Any other stage needs this node's own copy.
func (w PeopleWriter) SetStage(ctx context.Context, person string, stage iam.Stage,
	opID, reason string) (statelog.Result, error) {

	if !w.out(ctx) {
		return w.Writer.SetStage(ctx, person, stage, opID, reason)
	}
	switch stage {
	case iam.StageSuspended:
	case iam.StageActive:
		return w.reactivate(ctx, person, opID, reason)
	default:
		return statelog.Result{}, iamdomain.ErrOwnCopyNeeded
	}
	ended, err := changeElsewhere(ctx, w, opID,
		func(ctx context.Context, x estate.Changes) (iamdomain.Ended, error) {
			return x.Suspend(ctx, estate.PeopleChange{Target: person, Reason: reason, OpID: opID})
		}, unknownEnd)
	if err == nil && durable(ended.Result) {
		w.engine.goneThrough(person, ended.Epoch, w.on(ended.Result.Position))
	}
	return ended.Result, err
}

func (w PeopleWriter) reactivate(ctx context.Context, person, opID, reason string) (statelog.Result, error) {
	ended, err := changeElsewhere(ctx, w, opID,
		func(ctx context.Context, x estate.Changes) (iamdomain.Ended, error) {
			return x.Reactivate(ctx, estate.PeopleChange{Target: person, Reason: reason, OpID: opID})
		}, unknownEnd)
	if err == nil && durable(ended.Result) {
		w.engine.endedThrough.back(person, w.on(ended.Result.Position))
		w.given(ended.Result, iamdomain.Moved{Seats: true, People: []string{person}, Recheck: true})
	}
	return ended.Result, err
}

// EditPerson changes what a person may do and is called
// ([iamdomain.Writer.EditPerson]), their name sealed here.
func (w PeopleWriter) EditPerson(ctx context.Context, in iamdomain.PersonEdit) (statelog.Result, error) {
	if !w.out(ctx) {
		return w.Writer.EditPerson(ctx, in)
	}
	change := estate.GrantsChange{Person: in.PersonID, Grants: in.Grants, NameSealed: in.NameSealed,
		Reason: in.Reason, OpID: in.OpID}
	if in.Name != nil {
		var err error
		if change.NameSealed, err = w.SealName(in.PersonID, *in.Name); err != nil {
			return statelog.Result{}, err
		}
	}
	ended, err := changeElsewhere(ctx, w, in.OpID,
		func(ctx context.Context, x estate.Changes) (iamdomain.Ended, error) { return x.SetGrants(ctx, change) },
		unknownEnd)
	if err == nil && durable(ended.Result) {
		if _, touched := in.Grants.On(nil); touched {
			w.engine.endedThrough.granted(in.PersonID, in.Grants, w.on(ended.Result.Position))
		}
		w.given(ended.Result, iamdomain.Moved{People: []string{in.PersonID}, Recheck: true})
	}
	return ended.Result, err
}

// ResetSecondFactor clears a person's second factor
// ([iamdomain.Writer.ResetSecondFactor]).
func (w PeopleWriter) ResetSecondFactor(ctx context.Context, in iamdomain.SecondFactorReset) (statelog.Result, error) {
	if !w.out(ctx) {
		return w.Writer.ResetSecondFactor(ctx, in)
	}
	ended, err := changeElsewhere(ctx, w, in.OpID,
		func(ctx context.Context, x estate.Changes) (iamdomain.Ended, error) {
			return x.ResetSecondFactor(ctx, estate.PeopleChange{Target: in.PersonID, Reason: in.Reason, OpID: in.OpID})
		}, unknownEnd)
	if err == nil && durable(ended.Result) {
		w.given(ended.Result, iamdomain.Moved{People: []string{in.PersonID}})
	}
	return ended.Result, err
}

// Invite issues an invitation ([iamdomain.Writer.Invite]): sealed here, so neither
// the address nor the link's secret leaves this node, and decided there. NO LINK
// BESIDE AN OUTCOME NOBODY CAN CONFIRM: the same operation asked again shows it.
func (w PeopleWriter) Invite(ctx context.Context, in iamdomain.InviteMint) (iamdomain.InviteIssued, error) {
	switch {
	case !w.out(ctx):
		return w.Writer.Invite(ctx, in)
	case in.Link != nil || in.Unclaimed:
		return iamdomain.InviteIssued{}, iamdomain.ErrOwnCopyNeeded
	}
	sealed, secret, err := w.SealInvitation(ctx, in)
	if err != nil {
		return iamdomain.InviteIssued{}, err
	}
	issued, err := changeElsewhere(ctx, w, in.OpID,
		func(ctx context.Context, x estate.Changes) (iamdomain.InvitedSealed, error) {
			return x.Invite(ctx, sealed)
		},
		func(r statelog.Result) iamdomain.InvitedSealed { return iamdomain.InvitedSealed{Result: r} })
	if err == nil && durable(issued.Result) {
		w.given(issued.Result, iamdomain.Moved{})
	}
	return issued.With(secret), err
}

// Create adds a person or a service account ([iamdomain.Writer.Create]), sealed here
// as an invitation is.
func (w PeopleWriter) Create(ctx context.Context, in iamdomain.Creation) (iamdomain.Created, error) {
	if !w.out(ctx) {
		return w.Writer.Create(ctx, in)
	}
	sealed, link, err := w.SealCreation(ctx, in)
	if err != nil {
		return iamdomain.Created{}, err
	}
	created, err := changeElsewhere(ctx, w, in.OpID,
		func(ctx context.Context, x estate.Changes) (iamdomain.CreatedSealed, error) {
			return x.Create(ctx, sealed)
		},
		func(r statelog.Result) iamdomain.CreatedSealed { return iamdomain.CreatedSealed{Result: r} })
	if err == nil && durable(created.Result) {
		w.given(created.Result, iamdomain.Moved{Seats: true, People: []string{in.PersonID}})
	}
	return created.With(link), err
}

// MintToken adds a machine token ([iamdomain.Writer.MintToken]), whose secret stays here.
func (w PeopleWriter) MintToken(ctx context.Context, in iamdomain.TokenMint) (iamdomain.TokenMinted, error) {
	if !w.out(ctx) {
		return w.Writer.MintToken(ctx, in)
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

// Remove removes a person ([iamdomain.Writer.Remove]).
func (w PeopleWriter) Remove(ctx context.Context, person, opID, reason string) (statelog.Result, error) {
	if !w.out(ctx) {
		return w.Writer.Remove(ctx, person, opID, reason)
	}
	ended, err := changeElsewhere(ctx, w, opID,
		func(ctx context.Context, x estate.Changes) (iamdomain.Ended, error) {
			return x.Remove(ctx, estate.PeopleChange{Target: person, Reason: reason, OpID: opID})
		}, unknownEnd)
	if err == nil && durable(ended.Result) {
		w.engine.goneThrough(person, ended.Epoch, w.on(ended.Result.Position))
	}
	return ended.Result, err
}

// RevokeCredential withdraws one credential ([iamdomain.Writer.RevokeCredential]).
func (w PeopleWriter) RevokeCredential(ctx context.Context, in iamdomain.CredentialRevocation) (
	iamdomain.CredentialRevoked, error) {

	if !w.out(ctx) {
		return w.Writer.RevokeCredential(ctx, in)
	}
	revoked, err := changeElsewhere(ctx, w, in.OpID,
		func(ctx context.Context, x estate.Changes) (iamdomain.CredentialRevoked, error) {
			return x.RevokeCredential(ctx, estate.PeopleChange{Target: in.CredentialID, Owner: in.PersonID,
				Reason: in.Reason, OpID: in.OpID})
		},
		func(r statelog.Result) iamdomain.CredentialRevoked { return iamdomain.CredentialRevoked{Result: r} })
	if err == nil && durable(revoked.Result) {
		// THE ONE ASKED FOR, whatever the answer lists: a second ask of one that
		// landed lists none.
		w.engine.endedThrough.credential(in.CredentialID, revoked.Position)
		w.engine.identityMoved(iamdomain.Moved{People: []string{in.PersonID}})
	}
	return revoked, err
}

// SetIssuerLink removes a person's single sign-on link
// ([iamdomain.Writer.SetIssuerLink]); making one needs this node's own copy.
func (w PeopleWriter) SetIssuerLink(ctx context.Context, in iamdomain.IssuerLinkEdit) (statelog.Result, error) {
	switch {
	case !w.out(ctx):
		return w.Writer.SetIssuerLink(ctx, in)
	case in.Issuer != "":
		return statelog.Result{}, iamdomain.ErrOwnCopyNeeded
	}
	ended, err := changeElsewhere(ctx, w, in.OpID,
		func(ctx context.Context, x estate.Changes) (iamdomain.Ended, error) {
			return x.RemoveIssuerLink(ctx, estate.PeopleChange{Target: in.PersonID, Reason: in.Reason, OpID: in.OpID})
		}, unknownEnd)
	return ended.Result, err
}

// IssuePasswordLink gives somebody a one-time password link
// ([iamdomain.Writer.IssuePasswordLink]).
func (w PeopleWriter) IssuePasswordLink(ctx context.Context, in iamdomain.PasswordLinkIssue) (statelog.Result, error) {
	if !w.out(ctx) {
		return w.Writer.IssuePasswordLink(ctx, in)
	}
	ended, err := changeElsewhere(ctx, w, in.OpID,
		func(ctx context.Context, x estate.Changes) (iamdomain.Ended, error) {
			return x.IssuePasswordLink(ctx, in)
		},
		unknownEnd)
	if err == nil && durable(ended.Result) {
		w.given(ended.Result, iamdomain.Moved{People: []string{in.PersonID}})
	}
	return ended.Result, err
}

// SetIdentity changes a login, a seat or both ([iamdomain.Writer.SetIdentity]), the
// seat checked in the organisation running here.
func (w PeopleWriter) SetIdentity(ctx context.Context, in iamdomain.IdentityEdit) (statelog.Result, error) {
	if !w.out(ctx) {
		return w.Writer.SetIdentity(ctx, in)
	}
	placed, err := w.PlaceIdentity(ctx, in)
	if err != nil {
		return statelog.Result{}, err
	}
	ended, err := changeElsewhere(ctx, w, in.OpID,
		func(ctx context.Context, x estate.Changes) (iamdomain.Ended, error) {
			return x.SetIdentity(ctx, placed)
		},
		unknownEnd)
	if err == nil && durable(ended.Result) {
		at := w.on(ended.Result.Position)
		if ended.Result.Position.IsZero() {
			// WHAT THEY HOLD ALREADY, as after a lost answer: this node's own rows
			// may not, so it waits for what those that do held. Every node that
			// makes this change says where they stood; unsaid, nothing could be
			// held here, so it is not told as done.
			if at = ended.Stood; !at.Known() {
				return statelog.Result{Outcome: statelog.OutcomeUnknown, OpID: in.OpID}, nil
			}
		}
		w.engine.endedThrough.moved(in.PersonID, at)
		w.given(ended.Result, iamdomain.Moved{Seats: true, People: []string{in.PersonID}, Recheck: true})
	}
	return ended.Result, err
}

// CancelInvitation withdraws an invitation ([iamdomain.Writer.CancelInvitation]).
func (w PeopleWriter) CancelInvitation(ctx context.Context, id, opID, reason string) (statelog.Result, error) {
	if !w.out(ctx) {
		return w.Writer.CancelInvitation(ctx, id, opID, reason)
	}
	ended, err := changeElsewhere(ctx, w, opID,
		func(ctx context.Context, x estate.Changes) (iamdomain.Ended, error) {
			return x.CancelInvitation(ctx, estate.PeopleChange{Target: id, Reason: reason, OpID: opID})
		}, unknownEnd)
	return ended.Result, err
}

// goneThrough holds here that person may not act since at, and ends what they
// hold here. EVERYTHING ELSE OPEN IS CHECKED AGAIN, since a Tier A token acts
// through the person's row under a login nobody here was told.
func (e *Engine) goneThrough(person string, epoch uint64, at iamdomain.Through) {
	e.endedThrough.gone(person, epoch, at)
	e.identityMoved(iamdomain.Moved{Seats: true, People: []string{person}, Recheck: true})
}

// revokedAlready is the instant a credential ended through another node is shown
// revoked at to a check, which reads only that there is one.
var revokedAlready = time.UnixMilli(1).UTC()
