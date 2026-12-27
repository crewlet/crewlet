package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/issuercheck"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/statelog"
)

// issuerCheckDutyName is the lease of the duty that asks the OpenID Connect issuer
// again whether each sign-in through it stands ([issuercheck]).
const (
	issuerCheckDutyName = "issuer-check"
	issuerCheckDutyTTL  = issuercheck.LeaseTTL
)

// errNoIssuerChecks is an engine that can't ask an issuer again: hand-built, with no
// identity estate, coordination store or keyring.
var errNoIssuerChecks = errors.New("engine: asking the issuer again needs the identity estate, " +
	"the coordination store and a keyring. Set `secrets.keys` in this node's config file")

// IssuerCheckFiles keeps what the issuer is asked about a sign-in with
// ([issuercheck.File]): sealed under the fleet keyring, in the coordination store.
type IssuerCheckFiles struct {
	records issuercheck.Creates
	cipher  issuercheck.Cipher
}

// File is [issuercheck.File].
func (f IssuerCheckFiles) File(ctx context.Context, id uuid.UUID, who oidc.Identity, asked fleettime.Proved) error {
	if f.records == nil || f.cipher == nil {
		return errNoIssuerChecks
	}
	return issuercheck.File(ctx, f.records, f.cipher, id, who, asked)
}

// IssuerCheckFiles is what a sign-in through the issuer keeps its refresh token by.
func (e *Engine) IssuerCheckFiles() IssuerCheckFiles {
	if e.backends == nil || e.backends.Fleet == nil || e.cipher == nil {
		return IssuerCheckFiles{}
	}
	return IssuerCheckFiles{records: e.backends.Fleet, cipher: e.cipher}
}

// IssuerChecks builds that duty over issuer, for the node's API to serve: grace is how
// long the company lets a sign-in go on unconfirmed, and offline whether the issuer is
// asked for `offline_access`. Once: this node's alarm reads the one it built last.
func (e *Engine) IssuerChecks(issuer issuercheck.Issuer, grace func() time.Duration, offline bool) (
	*issuercheck.Duty, error) {

	writer := e.IAMWriter()
	if writer == nil || e.backends == nil || e.backends.Fleet == nil || e.cipher == nil {
		return nil, errNoIssuerChecks
	}
	ends := e.SessionEnds(writer)
	duty, err := issuercheck.New(issuercheck.Options{
		Issuer: issuer, Records: e.backends.Fleet, Cipher: e.cipher,
		Sessions: e.issuerCheckedSessions,
		End: func(ctx context.Context, s iamdomain.IssuerCheckedSession, why issuercheck.Why) error {
			return e.endUnconfirmed(ctx, ends, s, why)
		},
		Grace: grace, Claim: e.issuerCheckClaim(), Fleet: e.FleetTime(), Now: e.now,
	})
	if err != nil {
		return nil, err
	}
	e.issuerChecked.Store(&issuerChecked{duty: duty, offline: offline})
	return duty, nil
}

// IssuerWatch builds this node's view of whether that duty still runs anywhere, for the
// node's API to serve, and judges every session by it from here on.
func (e *Engine) IssuerWatch(grace func() time.Duration) (*issuercheck.Watch, error) {
	if e.backends == nil || e.backends.Fleet == nil || e.IAM() == nil {
		return nil, errNoIssuerChecks
	}
	watch, err := issuercheck.NewWatch(issuercheck.WatchOptions{Passes: e.backends.Fleet,
		Sessions: e.issuerCheckedSessions, Grace: grace, Fleet: e.FleetTime(), Now: e.now,
		Recheck: func() { e.identityMoved(iamdomain.Moved{Recheck: true}) }})
	if err != nil {
		return nil, err
	}
	e.issuerWatch.Store(watch)
	return watch, nil
}

// issuerJudged is identity with whether nobody can say that its session's sign-in
// stands ([issuercheck.Watch.Unknown]), as this node reads it now.
func (e *Engine) issuerJudged(identity session.Identity) session.Identity {
	if watch := e.issuerWatch.Load(); watch != nil {
		identity.Unasked = watch.Unknown(identity.Session.IssuerCheck)
	}
	return identity
}

// judgedDirectory is a directory whose sessions are judged so, for the browsers people
// are told on, whose devices a sign-in opened.
type judgedDirectory struct {
	session.Directory
	engine *Engine
}

// Resolve implements [session.Directory].
func (d judgedDirectory) Resolve(ctx context.Context, lineage, person string) (session.Identity, error) {
	identity, err := d.Directory.Resolve(ctx, lineage, person)
	return d.engine.issuerJudged(identity), err
}

// issuerCheckClaim claims or renews the lease, and gives it back while the duty doesn't
// want it, this node writes nothing or its identity copy is out of service: the duty
// reads who is signed in off that copy.
func (e *Engine) issuerCheckClaim() func(context.Context, bool) (bool, error) {
	lease := e.liveDuty(issuerCheckDutyName, issuerCheckDutyTTL)
	return func(ctx context.Context, wanted bool) (bool, error) {
		return lease.holds(ctx, wanted && e.mode.Publishes() && !e.identityOut(ctx))
	}
}

// issuerCheckedSessions is every live session an issuer's sign-in opened, and whether
// this node's rows hold the whole identity log, whose end is read first.
func (e *Engine) issuerCheckedSessions(ctx context.Context) ([]iamdomain.IssuerCheckedSession, bool, error) {
	reader := e.IAM()
	if reader == nil {
		return nil, false, errNoCoreRuntime
	}
	end, err := e.IdentityLogEnd(ctx)
	if err != nil {
		return nil, false, err
	}
	return reader.IssuerCheckedSessions(ctx, e.FleetTime(), end)
}

// endReasons is what a session ended so records as its reason.
var endReasons = map[issuercheck.Why]string{
	issuercheck.WhyOver:             "the single sign-on issuer says the sign-in is over",
	issuercheck.WhySilent:           "the single sign-on issuer didn't confirm the sign-in in time",
	issuercheck.WhyNothingToAskWith: "the single sign-on issuer couldn't be asked about the sign-in",
}

// endUnconfirmed ends one session the issuer no longer stands behind and announces it
// once the end landed.
func (e *Engine) endUnconfirmed(ctx context.Context, ends SessionEnds, s iamdomain.IssuerCheckedSession,
	why issuercheck.Why) error {

	result, err := ends.CloseSession(ctx, s.Lineage, s.PersonID, endReasons[why],
		statelog.NewOpID(e.now(), "issuer-check"))
	switch {
	case errors.Is(err, iamdomain.ErrSessionEnded):
		return nil
	case err != nil:
		return err
	case !durable(result):
		return fmt.Errorf("engine: whether session %s ended isn't known yet", s.Lineage)
	}
	e.authEvents.Emit(ctx, types.IAMSessionEnded{Person: s.PersonID, Lineage: s.Lineage,
		Reason: types.EndIssuerRecheck})
	return nil
}

// issuerChecked is the duty this node's alarm reads, and whether the issuer is asked for
// `offline_access`.
type issuerChecked struct {
	duty    *issuercheck.Duty
	offline bool
}

// issuerReading fills out with how the issuer's word on this company's sign-ins stands
// (`issuer_sign_ins_unconfirmed`), on the node that holds the duty, and on every node
// how many wait for one that holds it.
func (e *Engine) issuerReading(out *statelog.Reading) {
	if watch := e.issuerWatch.Load(); watch != nil {
		out.IssuerWaiting = watch.Waiting()
	}
	held := e.issuerChecked.Load()
	if held == nil {
		return
	}
	stands := held.duty.Standing()
	out.IssuerSignIns, out.IssuerUnanswered = stands.SignIns, stands.Unanswered
	out.IssuerUnasked, out.IssuerRefusal = stands.Unasked, stands.Refusal
	out.IssuerOffline, out.IssuerUnkept = held.offline, stands.Unkept
}
