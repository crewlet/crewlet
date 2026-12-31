package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHICH IDENTITY ROWS A REQUEST'S CALLER IS CHECKED AGAINST, and the credential
// a turn is worked for ([turnRequesters.Credential]): this node's own, or a data
// node's through the estate's router where this node holds none, or where its
// own copy is OUT OF SERVICE (ADR-0079). Without the second case a node whose
// identity copy is out refused every signed-in request while its peers held
// sound rows. FACTS cross and the verdict is formed here, by the
// tables a node's own rows are read through.

// ownCallerRows is this node's own identity reader as [callerRows] reads it.
type ownCallerRows interface {
	bindingDirectory
	Resolve(ctx context.Context, lineage, person string) (session.Identity, error)
	MachineToken(ctx context.Context, id string) (credential.TokenRow, error)
	SessionStanding(ctx context.Context, lineage string, end uint64) (iamdomain.HeldSession, error)
	SignIn(ctx context.Context, login, emailBlind string) (iamdomain.SignIn, error)
	SignInByIssuer(ctx context.Context, blind string, end uint64) (iamdomain.IssuerSignIn, error)
	Requester(ctx context.Context, seat string) (iamdomain.Requester, bool, error)
	AwaitApplied(ctx context.Context, position uint64) error
	Through() iamdomain.Through
}

// callerRows is where one request's caller is checked, chosen once per request
// ([Engine.callerRows]).
type callerRows struct {
	// own is this node's reader, nil on a node without `data`.
	own ownCallerRows

	// peers is the router other data nodes are asked through, and nil while
	// this node's own copy is in service: a peer is asked only in its place.
	peers *estate.Router

	// round is where a decision about a connection already open shares its
	// answers with every other of the same credential, and nil for a request,
	// whose ask is its own: joining one already under way could be answered
	// from before a sign-out the caller has just seen confirmed.
	round *openRound

	// over is what this node ended or was told ended through another node
	// ([endedThrough]), which its own rows may not hold yet, or ever; nil says
	// nothing.
	over *endedThrough

	// file is this node's replicated file, which a read and what corrects it are of one
	// opening of ([corrected]). Nil holds them to none.
	file statelog.Opened

	// proof is set where what is asked stays ([Engine.provenRows]), so a copy out of
	// service answers in no data node's place.
	proof bool
}

// callerRows is the rows a caller is checked against now, or false on an engine
// that can read none: a data node whose core is not up yet included, since a
// peer's answer must not stand in for rows it is about to apply.
//
// WITHOUT WAITING for a verdict on the copy ([localEstate.outOfService]): this
// runs before every request, and a copy nobody has judged yet is read as sound,
// as it always was. The copy's own rows are back the moment a verdict finds
// them sound.
func (e *Engine) callerRows(ctx context.Context) (callerRows, bool) {
	if e == nil {
		return callerRows{}, false
	}
	c := e.core.Load()
	switch {
	case c != nil && c.iamReader != nil:
		rows := callerRows{own: c.iamReader, over: &e.endedThrough, file: e.domainEstate()}
		if e.identityOut(ctx) {
			rows.peers = e.router
			if _, open := iam.OpenConnection(ctx); open {
				rows.round = e.openRounds.current()
			}
		}
		return rows, true
	case e.router != nil && e.local == nil:
		return callerRows{peers: e.router}, true
	}
	return callerRows{}, false
}

// identityOut reports whether this node's identity copy is out of service, by
// the verdict every request's rows are chosen on ([Engine.callerRows]).
func (e *Engine) identityOut(ctx context.Context) bool {
	return e.router != nil && e.local != nil &&
		len(e.local.outOfService(ctx, iamdomain.Domain{}.Name())) > 0
}

// errPositionUnknown is an own copy that cannot say how far it had got, so no
// other node's rows are known to be as new.
var errPositionUnknown = errors.New("this node can't tell which position of the " +
	"identity log its own copy reached, so no other node's rows are known to be as new")

// errOtherHistory is a floor that rows here and the rows it was read on don't share:
// two histories of the identity log, which nothing orders.
var errOtherHistory = errors.New("this node's rows and the ones this sign-in began on " +
	"are from two histories of the identity log")

// notBefore is what a data node's rows must hold to answer in place of these: what
// this node's copy reached, and from, what the asker was answered on before, zero
// for nothing.
func (r callerRows) notBefore(from iamdomain.Through) (iamdomain.Through, error) {
	if r.own == nil {
		return from, nil
	}
	reached := r.own.Through()
	switch {
	case !reached.Known():
		return iamdomain.Through{}, errPositionUnknown
	case !from.Known() || reached.Covers(from):
		return reached, nil
	case from.Covers(reached):
		return from, nil
	}
	return iamdomain.Through{}, errOtherHistory
}

// throughPeer asks a data node for one caller's facts, on rows that hold from too
// ([callerRows.notBefore]).
//
// NEVER OLDER THAN THE ROWS HERE: the position this node's copy reached goes
// with the question, and a node whose rows are not known to cover it, on
// another log included, is passed over ([estate.Callers]). So a revocation this
// node has honoured holds whoever answers. A copy that cannot name its position
// asks nobody. How current the answer is, is the caller's table's to weigh on
// the answering node's lag, as it weighs its own.
//
// BOUNDED BY [peerCheckBudget], never by [requestReadBudget], which would end a
// failover at the first silent node.
func throughPeer[T any](ctx context.Context, rows callerRows, from iamdomain.Through,
	ask func(context.Context, estate.Callers) (T, error)) (T, error) {

	notBefore, err := rows.notBefore(from)
	if err != nil {
		var none T
		return none, err
	}
	bounded, cancel := context.WithTimeout(ctx, peerCheckBudget)
	defer cancel()
	return ask(bounded, rows.peers.Callers(notBefore))
}

// corrected is read's answer off this node's own rows, with what was ended through another node
// and they don't hold ([endedThrough.before]), out being whether their copy is out of service.
//
// WHERE THE ROWS STAND AND WHAT THEY SAY ARE OF ONE FILE: a snapshot put in place between the two
// can end before an ending that the last file held. So an ending is dropped once the read is over,
// and a file replaced under it has all of it asked again.
func corrected[T any](r callerRows, out bool, read func(over endedView) (T, error)) (T, error) {
	var (
		answer  T
		reached iamdomain.Through
	)
	ask := func() (err error) {
		if !out {
			reached = r.own.Through()
		}
		answer, err = read(r.over.before(r.own, out))
		return err
	}
	var err error
	if r.file == nil {
		err = ask()
	} else {
		err = statelog.WholeOnOneFile(r.file, ask)
	}
	if err == nil && !out {
		r.over.forget(reached)
	}
	return answer, err
}

// peerCheckBudget bounds one check of a caller through other data nodes.
// SIX SECONDS, two whole [estate.CallerAttempt]: one on a peer that has gone
// silent, which the router then asks last, and one on the next. A request
// longer in doubt is better answered 503.
const peerCheckBudget = 2 * estate.CallerAttempt

// orOwn is a caller's facts from a data node where one is asked, and from this
// node's own rows where none is, or where none answered: a copy out of service
// for one record it cannot read still holds everybody else's rows, and the
// tables refuse what it cannot vouch for. own is told whether the copy it reads
// is out of service, whose ABSENCES prove nothing.
//
// key names the credential asked about WHOLE, a machine token's secret
// included, since two decisions with one key share one answer; lag is how far
// behind the answer's rows are.
func orOwn[T any](ctx context.Context, rows callerRows, key any, what string,
	lag func(T) time.Duration,
	ask func(context.Context, estate.Callers) (T, error),
	own func(ctx context.Context, out bool) (T, error)) (T, error) {

	if rows.peers == nil {
		return own(ctx, false)
	}
	if round := rows.round; round != nil {
		rows.round = nil
		// WHOEVER'S ROWS THEY ARE: this node's own keep a connection open no
		// longer than a peer's do.
		fresh := func(answer T, err error) (T, error) {
			if err == nil && lag(answer) > openCheckLag {
				err = errTooFarBehind
			}
			return answer, err
		}
		return askOnce(ctx, round, key, func(ctx context.Context) (T, error) {
			return orOwn(ctx, rows, key, what, lag,
				func(ctx context.Context, peer estate.Callers) (T, error) { return fresh(ask(ctx, peer)) },
				func(ctx context.Context, out bool) (T, error) { return fresh(own(ctx, out)) })
		})
	}
	var none T
	answer, err := throughPeer(ctx, rows, iamdomain.Through{}, ask)
	if err == nil {
		return answer, nil
	}
	if rows.own == nil || rows.proof {
		return none, fmt.Errorf("engine: ask a data node for %s: %w", what, err)
	}
	mine, ownErr := own(ctx, true)
	if ownErr != nil {
		return none, fmt.Errorf("engine: this node's identity copy is out of service "+
			"(%w), and no data node answered for %s: %w", ownErr, what, err)
	}
	return mine, nil
}

// What a decision about an open connection asks for, as [orOwn]'s key.
type (
	sessionKey  struct{ lineage, person string }
	standingKey struct {
		lineage string
		end     uint64
	}
	loginKey   string
	accountKey string
	seatKey    string
)

// errAbsentWhileOut is a row a copy out of service does not hold, which says
// nothing about whether it exists.
var errAbsentWhileOut = errors.New("it doesn't hold the row, which proves nothing " +
	"while it is out of service")

// session is the facts one session bearer is checked against.
func (r callerRows) session(ctx context.Context, lineage, person string) (session.Identity, error) {
	return orOwn(ctx, r, sessionKey{lineage, person}, "the rows a session is checked against",
		func(i session.Identity) time.Duration { return i.Lag },
		func(ctx context.Context, peer estate.Callers) (session.Identity, error) {
			return peer.Session(ctx, lineage, person)
		},
		func(ctx context.Context, out bool) (session.Identity, error) {
			identity, err := corrected(r, out, func(over endedView) (session.Identity, error) {
				identity, err := r.own.Resolve(ctx, lineage, person)
				if err == nil {
					err = over.session(lineage, person, &identity)
				}
				return identity, err
			})
			if err != nil {
				return session.Identity{}, err
			}
			identity.Unproven = out
			return identity, nil
		})
}

// standing is who holds the session named lineage and what ends it, proved at
// end where nobody does ([Engine.SessionStanding]).
//
// A PEER'S ANSWER IS HELD TO ITS VOUCH HERE, by the session table's two facts,
// so one it cannot vouch for leaves the question to the rows here. Those are
// answered with theirs, for the caller to weigh ([Engine.SessionStanding]).
func (r callerRows) standing(ctx context.Context, lineage string, end uint64) (
	iamdomain.HeldSession, error) {

	return orOwn(ctx, r, standingKey{lineage, end}, "whose session "+lineage+" is",
		func(h iamdomain.HeldSession) time.Duration { return h.Vouch.Lag },
		func(ctx context.Context, peer estate.Callers) (iamdomain.HeldSession, error) {
			held, err := peer.SessionStanding(ctx, lineage, end)
			switch {
			case err != nil:
				return iamdomain.HeldSession{}, err
			case held.Vouch.Lag > statelog.StallGrace:
				return iamdomain.HeldSession{}, fmt.Errorf("the node that answered is %s "+
					"behind on identity changes (limit %s)", held.Vouch.Lag, statelog.StallGrace)
			case held.Vouch.Deferred:
				return iamdomain.HeldSession{}, errors.New("the node that answered holds " +
					"an identity change it can't read that may affect this person")
			}
			return held, nil
		},
		func(ctx context.Context, out bool) (iamdomain.HeldSession, error) {
			return corrected(r, out, func(over endedView) (iamdomain.HeldSession, error) {
				held, err := r.own.SessionStanding(ctx, lineage, end)
				if err == nil && out && held.Owner == "" {
					return iamdomain.HeldSession{}, errAbsentWhileOut
				}
				if err == nil {
					err = over.standing(ctx, r.own, lineage, &held)
				}
				return held, err
			})
		})
}

// machineToken is the row a presented machine token is checked against. From a
// peer it is NARROWED (internal/estate's TokenFacts): a MAC checks the whole
// token's verifier there, so the table decides as over this node's own rows
// and no secret or verifier crosses the broker.
func (r callerRows) machineToken(ctx context.Context, presented credential.Token) (
	credential.TokenRow, error) {

	return orOwn(ctx, r, presented, "the rows machine token "+presented.ID+" is checked against",
		func(row credential.TokenRow) time.Duration { return row.Lag },
		func(ctx context.Context, peer estate.Callers) (credential.TokenRow, error) {
			return peer.MachineToken(ctx, presented)
		},
		func(ctx context.Context, out bool) (credential.TokenRow, error) {
			bounded, cancel := context.WithTimeout(ctx, requestReadBudget)
			defer cancel()
			row, err := corrected(r, out, func(over endedView) (credential.TokenRow, error) {
				row, err := r.own.MachineToken(bounded, presented.ID)
				if err == nil && out && (!row.Found || !row.Owner.Found) {
					err = errAbsentWhileOut
				}
				if err == nil {
					err = over.token(presented.ID, &row)
				}
				return row, err
			})
			if err != nil {
				return credential.TokenRow{}, err
			}
			return row, nil
		})
}

// vouchedBinding is a login's directory row and how far whoever answered can
// vouch for it.
type vouchedBinding struct {
	row   iamdomain.Sighting
	vouch iamdomain.Vouch
}

// sightingOf is a binding as the directory's own row states it, with the
// credentials and grants a binding does not carry left empty.
func sightingOf(bound estate.Binding) iamdomain.Sighting {
	return iamdomain.Sighting{ID: bound.ID, Kind: bound.Kind, Stage: bound.Stage,
		Login: bound.Login, Seat: bound.Seat}
}

// PersonByLoginVouched is the row a login binds, narrowed to the binding where a
// data node answered ([estate.Binding]). A login no row binds is served from a
// copy out of service too: unbound is the narrower answer, and the one a
// break-glass token needs on the node it came to fix ([boundRowOf]).
func (r callerRows) PersonByLoginVouched(ctx context.Context, login string) (
	iamdomain.Sighting, iamdomain.Vouch, error) {

	bound, err := orOwn(ctx, r, loginKey(login), "the row "+login+" is bound by",
		// A TOKEN BOUND TO NOTHING IS NEVER TOO OLD, as [boundRowOf] serves it.
		func(b vouchedBinding) time.Duration {
			if strings.HasPrefix(login, iam.TokenLoginPrefix) && !binds(b.row) {
				return 0
			}
			return b.vouch.Lag
		},
		func(ctx context.Context, peer estate.Callers) (vouchedBinding, error) {
			binding, vouch, err := peer.BindingByLogin(ctx, login)
			row := sightingOf(binding)
			return vouchedBinding{row: row, vouch: vouch}, err
		},
		func(ctx context.Context, out bool) (vouchedBinding, error) {
			bounded, cancel := context.WithTimeout(ctx, requestReadBudget)
			defer cancel()
			return corrected(r, out, func(over endedView) (vouchedBinding, error) {
				row, vouch, err := r.own.PersonByLoginVouched(bounded, login)
				if err == nil {
					row, err = over.binding(row)
				}
				return vouchedBinding{row: row, vouch: vouch}, err
			})
		})
	return bound.row, bound.vouch, err
}

var _ credentialDirectory = callerRows{}

// vouchedAccount is the service account a login names, and how far whoever
// answered can vouch for it.
type vouchedAccount struct {
	account iamdomain.ServiceAccount
	vouch   iamdomain.Vouch
}

// serviceAccount is the service account a login names, with the apps it uses.
// Apart from the binding above, whose answer from a data node carries none
// ([estate.Binding]): read off that, every account would use no app.
func (r callerRows) serviceAccount(ctx context.Context, login string) (
	iamdomain.ServiceAccount, iamdomain.Vouch, error) {

	held, err := orOwn(ctx, r, accountKey(login), "the service account "+login,
		func(a vouchedAccount) time.Duration { return a.vouch.Lag },
		func(ctx context.Context, peer estate.Callers) (vouchedAccount, error) {
			account, vouch, err := peer.ServiceAccount(ctx, login)
			return vouchedAccount{account: account, vouch: vouch}, err
		},
		func(ctx context.Context, out bool) (vouchedAccount, error) {
			bounded, cancel := context.WithTimeout(ctx, requestReadBudget)
			defer cancel()
			return corrected(r, out, func(over endedView) (vouchedAccount, error) {
				row, vouch, err := r.own.PersonByLoginVouched(bounded, login)
				switch {
				case err != nil:
					return vouchedAccount{}, err
				case out && row.ID == "":
					return vouchedAccount{}, errAbsentWhileOut
				}
				row, err = over.binding(row)
				return vouchedAccount{account: iamdomain.ServiceAccountOf(row), vouch: vouch}, err
			})
		})
	return held.account, held.vouch, err
}

// heldSeat is who holds one seat, with their grants, and whether anybody does.
type heldSeat struct {
	requester iamdomain.Requester
	held      bool
}

// requester is who holds seat, with the grants a turn worked for them is held to.
//
// THROUGH THE ROUTER WHILE THIS NODE'S COPY IS IN SERVICE TOO, unlike the rest
// here: it reads that copy first, once it holds what this node wrote through
// another, and asks the next node where it can't vouch. So no answer of the
// router's is from before an end this node made elsewhere, and only the rows
// read here with no node answering are corrected by what was ended.
func (r callerRows) requester(ctx context.Context, router *estate.Router, seat string) (
	iamdomain.Requester, bool, error) {

	if r.peers == nil {
		reached := r.own.Through()
		if !reached.Known() {
			reached = iamdomain.Through{}
		}
		return router.Callers(reached).Requester(ctx, seat)
	}
	found, err := orOwn(ctx, r, seatKey(seat), "who holds seat "+seat,
		func(h heldSeat) time.Duration { return h.requester.Vouch.Lag },
		func(ctx context.Context, peer estate.Callers) (heldSeat, error) {
			requester, held, err := peer.Requester(ctx, seat)
			return heldSeat{requester: requester, held: held}, err
		},
		func(ctx context.Context, _ bool) (heldSeat, error) {
			bounded, cancel := context.WithTimeout(ctx, requestReadBudget)
			defer cancel()
			return corrected(r, true, func(over endedView) (heldSeat, error) {
				requester, held, err := r.own.Requester(bounded, seat)
				switch {
				case err != nil:
					return heldSeat{}, err
				case !held:
					return heldSeat{}, errAbsentWhileOut
				}
				if err = vouchedFor(requester.Vouch, "seat "+seat); err != nil {
					return heldSeat{}, err
				}
				if err = over.requester(&requester); err != nil {
					return heldSeat{}, err
				}
				return heldSeat{requester: requester, held: true}, nil
			})
		})
	return found.requester, found.held, err
}

// awaitApplied waits until the rows a session is checked against hold the
// position its bearer states. Where a data node answers for this one it raises
// the router's floor and returns: whichever node is asked next waits for it.
func (r callerRows) awaitApplied(ctx context.Context, position uint64) error {
	if r.peers == nil {
		return r.own.AwaitApplied(ctx, position)
	}
	r.peers.Observe(statelog.Unpack(iamdomain.Domain{}.Stream().Name, int64(position)))
	return nil
}

// SessionRows is the directory and the applier the API's session arm checks a
// cookie through ([callerRows]).
type SessionRows struct{ engine *Engine }

// SessionRows is this engine's.
func (e *Engine) SessionRows() SessionRows { return SessionRows{engine: e} }

// Resolve implements [session.Directory]. An error is the unknown arm (503),
// never "not signed in".
func (s SessionRows) Resolve(ctx context.Context, lineage, person string) (session.Identity, error) {
	rows, ok := s.engine.callerRows(ctx)
	if !ok {
		return session.Identity{}, errNoDirectory
	}
	// JUDGED HERE AND NOT IN THE SHARED ROUND: it is this node's reading, of now.
	identity, err := rows.session(ctx, lineage, person)
	return s.engine.issuerJudged(identity), err
}

// AwaitApplied waits for the position a bearer states, as the session arm asks
// before a write presenting a session just opened.
func (s SessionRows) AwaitApplied(ctx context.Context, position uint64) error {
	rows, ok := s.engine.callerRows(ctx)
	if !ok {
		return errNoDirectory
	}
	return rows.awaitApplied(ctx, position)
}

var _ session.Directory = SessionRows{}
