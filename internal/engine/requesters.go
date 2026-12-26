package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/statelog"
)

// turnRequesters composes the principal a seat's turn acts for: the requester
// ceiling every call in a turn somebody woke is decided against
// (builtin.Requesters). ONE value answers the app verbs and the relations the
// artifacts, datastore and code tools ask, so a requester is one principal
// whichever tool decides. Admin is never in a ceiling: an administrator asking
// an agent for somebody's private artifact asks as a colleague.
//
// An agent seat is the seat principal (every app). A person's seat is the
// person the routed identity directory binds to it, at their stage, with the
// apps their grants name (ADR-0109); a seat no row binds holds no app, since a
// permission is a person's (ADR-0033). A credential acting as no seat is
// [turnRequesters.Credential].
type turnRequesters struct{ engine *Engine }

// Credential is a credential acting as no seat, by its login, as THIS node
// resolves it now (builtin.Requesters.Credential): a machine principal with
// the apps its declaration's grants name, never admin, the same on every node
// whatever its admin posture.
//
// By the login's namespace alone: a `token:` login is a Tier A token of this
// node's own configuration (a directory row under it is read only for whether
// it binds the token to a seat, making it a person's), any other a directory
// service account. Not placed (false, no error; a stranger): a login neither
// names, a bound token, or an account removed, suspended, bound or not a
// machine. An error, a directory unread or unvouched, is UNKNOWN: neither a
// stranger (perhaps active) nor a credential (perhaps removed).
func (r turnRequesters) Credential(ctx context.Context, login string) (iam.Principal, bool, error) {
	// THE ROWS A REQUEST'S CALLER IS CHECKED AGAINST: another data node's where
	// this node holds none or its own copy is out of service.
	rows, ok := r.engine.callerRows(ctx)
	if !ok {
		return iam.Principal{}, false, errNoDirectory
	}
	return credentialOf(ctx, rows, r.engine.tierATokens, login)
}

// credentialDirectory is the part of the identity directory a credential's
// login is placed by.
type credentialDirectory interface {
	bindingDirectory
	serviceAccount(ctx context.Context, login string) (iamdomain.ServiceAccount,
		iamdomain.Vouch, error)
}

// credentialOf is [turnRequesters.Credential] over its two seams: the identity
// directory this node reads, and this node's Tier A tokens with the grants each
// declares.
func credentialOf(ctx context.Context, dir credentialDirectory, tokens map[string][]iam.Grant,
	login string) (iam.Principal, bool, error) {

	if id, isToken := strings.CutPrefix(login, iam.TokenLoginPrefix); isToken {
		grants, declared := tokens[id]
		if !declared {
			return iam.Principal{}, false, nil
		}
		bound, err := boundRowOf(ctx, dir, login)
		switch {
		case err != nil:
			return iam.Principal{}, false, err
		case bound.Found:
			return iam.Principal{}, false, nil
		}
		return iam.Principal{Kind: iam.KindMachine, Login: login, Stage: iam.StageActive,
			Grants: iam.AppsOf(grants)}, true, nil
	}
	account, vouch, err := dir.serviceAccount(ctx, login)
	// UNVOUCHED IS UNKNOWN WHATEVER THE ROW SAYS, as a data node asked for it
	// answers nothing then: an account these rows lack may be one not applied yet.
	if err != nil {
		return iam.Principal{}, false, fmt.Errorf("engine: read the directory's row "+
			"for %s: %w", login, err)
	}
	if err = vouchedFor(vouch, login); err != nil {
		return iam.Principal{}, false, err
	}
	if account.ID == "" || account.Seat != "" || !account.Stage.MayAct() {
		return iam.Principal{}, false, nil
	}
	// THE APPS THIS BUILD KNOWS, whichever build answered.
	p := iam.Principal{Kind: iam.KindMachine, Login: account.Login, Stage: account.Stage,
		Grants: iam.AppsOf(account.Apps)}
	if id, err := uuid.Parse(account.ID); err == nil {
		p.ID = id
	}
	return p, true, nil
}

// vouchedFor is why the rows whom's permissions were read from can't be gone by,
// or nil where they can.
func vouchedFor(vouch iamdomain.Vouch, whom string) error {
	switch {
	case vouch.Lag > statelog.StallGrace:
		return fmt.Errorf("engine: can't confirm what %s may use: this node is %s "+
			"behind on identity changes (limit %s)", whom, vouch.Lag, statelog.StallGrace)
	case vouch.Deferred:
		return fmt.Errorf("engine: can't confirm what %s may use: this node holds an "+
			"identity change it can't read", whom)
	}
	return nil
}

// errNoSuchSeat is a requester's handle the organisation holds no seat for:
// a definitive answer, which a caller asking on somebody's behalf long after
// they asked (the merge queue's close, codequeue.go) tells apart from a read
// that failed.
var errNoSuchSeat = errors.New("engine: the organisation holds no seat")

func (r turnRequesters) Requester(ctx context.Context, handle string) (iam.Principal, error) {
	seat, found, err := SeatViewOf(r.engine).Seat(ctx, handle)
	switch {
	case err != nil:
		return iam.Principal{}, err
	case !found:
		return iam.Principal{}, fmt.Errorf("%w %q", errNoSuchSeat, handle)
	}
	p := iam.Principal{Seat: seat.Handle, Position: seat.Unit, Stage: iam.StageActive}
	if org.RoleKind(seat.Kind) != org.KindHuman {
		p.Kind, p.Grants = iam.KindSeat, slices.Clone(iam.Apps)
		return p, nil
	}
	p.Kind = iam.KindPerson
	if r.engine.router == nil {
		return iam.Principal{}, errors.New("engine: this node reaches no identity directory")
	}
	// ONE SEAT'S REQUESTER, never the whole directory: this runs on a call
	// of any tool that decides for somebody, so it is the routed point read,
	// whose cost does not grow with everyone the company ever hired or removed.
	rows, ok := r.engine.callerRows(ctx)
	if !ok {
		return iam.Principal{}, errNoDirectory
	}
	h, held, err := rows.requester(ctx, r.engine.router, seat.Handle)
	switch {
	case err != nil:
		return iam.Principal{}, err
	case held && h.Removed:
		// THE PERSON WHO HELD IT WAS REMOVED, and nobody has held it
		// since: whoever speaks as the seat now acts as nobody.
		p.Stage = iam.StageRetired
		return p, nil
	case held:
		// THE PERSON BY THEIR ID AND SEAT: every artifact relation of a
		// person is decided on the seat they hold (a person's artifacts
		// are owned under it), so no login is needed for the ceiling.
		if id, err := uuid.Parse(h.Person); err == nil {
			p.ID = id
		}
		p.Stage = h.Stage
		if p.Stage.MayAct() {
			p.Grants = iam.AppsOf(h.Grants)
		}
		return p, nil
	}
	// A SEAT NOBODY HOLDS IN THE DIRECTORY is a person the chart knows by
	// their contacts alone: their seat's shares are theirs, and no app is.
	return p, nil
}
