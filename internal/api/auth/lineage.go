package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHO A CREDENTIAL'S NAME STANDS FOR NOW: the guard's fourth question, for a
// surface holding the NAME of a credential, not the credential.

// A view ticket is minted on the dashboard's origin and opened on the artifact
// origin, which never sees a cookie. It carries the name of the credential it
// was minted through (`session:<lineage>`, `pat:<id>`, `token:<id>`, the
// development principal's login), and every document the frame loads asks the
// identity rows again, so a sign-out, revocation, suspension or seat move ends
// the frame at its next document.

// No second policy: each class is decided by its bearer's table
// ([session.StandingByName], [credential.CheckHeld]) over the rows alone and
// composed by its bearer's function ([Guard.machinePrincipal],
// [Guard.principalFor]), so a ticket's principal is a request's on this node.
// What only a bearer proves (signature, idle deadline, secret) was proved when
// the ticket was minted, which never outlives the credential's absolute deadline.

// ErrNoLineage reports a principal acting through no credential a name can
// stand for: a seat's own turn, the engine itself.
var ErrNoLineage = errors.New("auth: the principal acts through no credential a " +
	"name can stand for")

// LineageOf is the name of the credential p acts through, the one
// [Lineages.Principal] resolves back: `session:<lineage>` for a browser
// session and `pat:<id>` for a machine token ([iam.Principal.Via]), and the
// login of a Tier A token or of the development principal, each of which is
// its own credential. ONE PACKAGE KNOWS BOTH DIRECTIONS, so a name minted here
// is always one this package can resolve.
func LineageOf(p iam.Principal) (string, error) {
	if p.Via != "" {
		if !iam.ValidCredentialName(p.Via) {
			return "", fmt.Errorf("%w: it acts through %q, which names no credential",
				ErrNoLineage, p.Via)
		}
		return p.Via, nil
	}
	switch {
	case strings.HasPrefix(p.Login, iam.TokenLoginPrefix):
		return p.Login, nil
	case p.Kind == iam.KindMachine && strings.HasPrefix(p.Login, DevPrincipalLoginPrefix):
		return p.Login, nil
	}
	return "", fmt.Errorf("%w: %s %q", ErrNoLineage, p.Kind, iam.RecordOwner(p))
}

// BegunThrough is the credential that what by begins in one request ends with, by
// name, where it is finished without that request: the one by acts through, and for
// Ask Crewlet the session of the person it asks for, whose grant is good for that
// request alone.
func BegunThrough(ctx context.Context, by iam.Actor) string {
	if claims, assisted := AssistOf(ctx); assisted {
		return claims.Credential
	}
	return by.OperatorID
}

// SessionStandings is the one read a session's name needs beyond the session
// arm's directory: whose session a lineage is, what ends it (its end, its
// absolute deadline, the company's last invalidation, its holder's revocation
// epoch) and how far the rows are vouched for, proved against the identity
// log's end so an absence is never a guess.
//
// CONSUMER-DEFINED and one method wide. The engine answers it
// (engine.Engine.SessionStanding); an ERROR is the unknown arm, always.
type SessionStandings interface {
	SessionStanding(ctx context.Context, lineage string) (iamdomain.HeldSession, error)
}

// Lineages re-composes, from the identity rows alone, the principal a
// credential's name stands for.
type Lineages struct {
	guard    *Guard
	standing SessionStandings
	// enrolling is [LineageSettings.Enrolling].
	enrolling bool
}

// NewLineages builds the resolver over a guard wired exactly as the API's is:
// its Tier A table and admin posture, its seat bindings, its session and
// machine-token arms, its development principal. Pass the API's own guard, so
// the two can never be wired apart.
func NewLineages(g *Guard, standing SessionStandings) (*Lineages, error) {
	switch {
	case g == nil:
		return nil, errors.New("auth: a lineage resolver needs the guard whose arms it " +
			"composes principals through")
	case standing == nil:
		return nil, errors.New("auth: a lineage resolver needs to read whose a session " +
			"is; without it no session's name could be resolved")
	}
	return &Lineages{guard: g, standing: standing}, nil
}

// Principal answers who the credential named lineage stands for now: resolved,
// with the principal composed as a request through it would be on this node;
// [iam.Anonymous] for a credential that is over, a class this build does not
// name, or a seat the chart will not let it act as; [iam.Unknown] for a node
// that cannot tell, which a caller answers 503.
func (l *Lineages) Principal(ctx context.Context, lineage string) (iam.Principal, iam.Resolution) {
	return l.PrincipalFor(ctx, lineage, session.NeedRead)
}

// PrincipalFor is [Lineages.Principal] for a request that needs need of the
// session: an assistant grant's request is judged at the need its own method
// carries ([needOf]), exactly as the person's cookie sending it would be, so a
// write through a grant is never admitted on rows that would answer the
// person's own write 503.
func (l *Lineages) PrincipalFor(ctx context.Context, lineage string, need session.Need) (iam.Principal, iam.Resolution) {
	switch {
	case strings.HasPrefix(lineage, iam.SessionPrefix):
		return l.session(ctx, lineage, need)
	case strings.HasPrefix(lineage, iam.MachineTokenPrefix):
		return l.machineToken(ctx, lineage)
	case strings.HasPrefix(lineage, iam.TokenLoginPrefix):
		entry, held := l.guard.tokens.byLogin(lineage)
		if !held {
			return iam.Principal{}, iam.Anonymous
		}
		return l.tierA(ctx, entry, "")
	case l.guard.dev != nil && lineage == l.guard.dev.login:
		return l.guard.dev.principal(), iam.Resolved
	}
	return iam.Principal{}, iam.Anonymous
}

// session resolves a browser session's name.
func (l *Lineages) session(ctx context.Context, name string, need session.Need) (iam.Principal, iam.Resolution) {
	s := l.guard.sessions
	raw := strings.TrimPrefix(name, iam.SessionPrefix)
	lineage, err := uuid.Parse(raw)
	if s == nil || err != nil || !iam.ValidSessionName(name) {
		// A NODE WITH NO SESSION ARM resolves no cookie either, so no
		// session's name stands for anybody here.
		return iam.Principal{}, iam.Anonymous
	}
	// JUDGED ON THE FLEET'S TIME, as the cookie is: another node stamped
	// the row's absolute expiry as a fleettime.Deadline (ADR-0203).
	held, err := l.standing.SessionStanding(ctx, raw)
	switch {
	case err != nil:
		log.Log(ctx, logging.UnreadLevel(ctx), "api_lineage_unavailable", "lineage", name,
			"error", err)
		return iam.Principal{}, iam.Unknown
	case !held.Live(l.guard.sessionClock()):
		return iam.Principal{}, iam.Anonymous
	}
	owner := held.Owner
	if strings.HasPrefix(owner, iam.TokenLoginPrefix) {
		// A SESSION EXCHANGED FROM A TIER A TOKEN stands for the token,
		// composed from the entry this node still holds under its id, as
		// the guard composes that session's cookie. HELD TO THE COOKIE'S
		// FRESHNESS here, by the session table's two facts: a person's
		// session meets them in the table below, and this one meets none.
		if held.Vouch.Lag > statelog.StallGrace || held.Vouch.Deferred {
			log.Log(ctx, logging.UnreadLevel(ctx), "api_lineage_unavailable", "lineage", name,
				"lag", held.Vouch.Lag, "unread_record", held.Vouch.Deferred)
			return iam.Principal{}, iam.Unknown
		}
		entry, known := l.guard.tokens.byLogin(owner)
		if !known {
			return iam.Principal{}, iam.Anonymous
		}
		return l.tierA(ctx, entry, iam.SessionName(raw))
	}
	identity, err := s.directory.Resolve(ctx, raw, owner)
	v := session.StandingByName(lineage, owner, identity, err)
	switch v.Answer(need) {
	case session.AnswerServe:
	case session.AnswerUnavailable:
		log.Log(ctx, logging.UnreadLevel(ctx), "api_lineage_unavailable", "lineage", name,
			"row", string(v.Row), "detail", v.Detail, "error", errText(v.Err))
		return iam.Principal{}, iam.Unknown
	default:
		return iam.Principal{}, iam.Anonymous
	}
	if v.Session.EnrolmentOnly && !l.enrolling {
		// A SESSION THAT MAY ONLY ENROL A SECOND FACTOR reaches nothing a
		// ticket opens.
		return iam.Principal{}, iam.Anonymous
	}
	binding := session.ResolveSeat(ctx, s.chart, v.Person)
	switch binding.Answer() {
	case session.AnswerServe:
	case session.AnswerUnavailable:
		log.Log(ctx, logging.UnreadLevel(ctx), "api_lineage_seat_unavailable", "lineage", name,
			"seat", v.Person.Seat, "detail", binding.Detail, "error", errText(binding.Err))
		return iam.Principal{}, iam.Unknown
	default:
		return iam.Principal{}, iam.Anonymous
	}
	return s.principal(v, binding, l.guard.admin, l.guard.proof), iam.Resolved
}

// machineToken resolves a machine token's name.
func (l *Lineages) machineToken(ctx context.Context, name string) (iam.Principal, iam.Resolution) {
	t := l.guard.machine
	id := strings.TrimPrefix(name, iam.MachineTokenPrefix)
	if t == nil || !iam.ValidMachineTokenName(name) {
		return iam.Principal{}, iam.Anonymous
	}
	// BY ITS ID ALONE: a ticket holds the token's name, never its secret,
	// which the request that minted the ticket proved — see [TokenDirectory].
	row, err := t.directory.MachineToken(ctx, credential.Token{ID: id})
	if err != nil {
		log.Log(ctx, logging.UnreadLevel(ctx), "api_lineage_unavailable", "lineage", name,
			"error", err)
		return iam.Principal{}, iam.Unknown
	}
	check := credential.CheckHeld(row, t.fleet, statelog.StallGrace)
	switch check.Answer {
	case credential.TokenValid:
	case credential.TokenUnknown:
		log.Log(ctx, logging.UnreadLevel(ctx), "api_lineage_unavailable", "lineage", name,
			"detail", check.Detail)
		return iam.Principal{}, iam.Unknown
	default:
		return iam.Principal{}, iam.Anonymous
	}
	p, refusal, unresolved := l.guard.machinePrincipal(ctx, id, row, t.fleet.Proved())
	switch {
	case unresolved != nil:
		return iam.Principal{}, iam.Unknown
	case refusal != nil:
		return iam.Principal{}, iam.Anonymous
	}
	return p, iam.Resolved
}

// tierA resolves a Tier A token's entry, through a session exchanged from it
// when via names one.
func (l *Lineages) tierA(ctx context.Context, entry config.APIToken, via string) (
	iam.Principal, iam.Resolution) {

	p, how, refusal := l.guard.principalFor(ctx, entry, l.guard.fleet.Proved())
	switch {
	case how != iam.Resolved:
		return iam.Principal{}, how
	case refusal != nil:
		return iam.Principal{}, iam.Anonymous
	}
	p.Via = via
	return p, iam.Resolved
}
