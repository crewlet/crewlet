package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// SIGNING IN ON A NODE WHOSE IDENTITY COPY IS OUT OF SERVICE goes through a data
// node ([callerRows] is the same for a request already signed in): its rows
// answer who the login is, or who the issuer's account is linked to, and it
// publishes what the sign-in writes. Neither is EVER CHECKED ON THIS NODE'S OWN
// ROWS while the copy is out.

const (
	// maxSignInLookups is how many of this node's sign-ins ask another node who
	// somebody is at once. SIXTEEN, a quarter of what a data node answers at once
	// ([queue.ConcurrentAnswers]): whoever may type at a sign-in form is a
	// stranger, and the same answers check everybody already signed in here.
	maxSignInLookups = 16

	// peerOpenBudget bounds one of a sign-in's writes over the other data nodes:
	// two whole [estate.WayInAttempt], one lost on a node gone silent.
	peerOpenBudget = 2 * estate.WayInAttempt
)

// ErrNoSignInRows is a sign-in nobody could be looked up for: this node's own copy
// is out of service and no other node's rows are known to be good. It says
// nothing about the login.
var ErrNoSignInRows = errors.New("this server's copy of the accounts is out of service, " +
	"and no other data node answered for a sign-in")

// SignIn is what a password sign-in is decided on ([iamdomain.Reader.SignIn]).
func (e *Engine) SignIn(ctx context.Context, login, emailBlind string) (iamdomain.SignIn, error) {
	rows, ok := e.callerRows(ctx)
	if !ok {
		return iamdomain.SignIn{}, fmt.Errorf("%w: %w", ErrNoSignInRows, errNoDirectory)
	}
	return e.signInThrough(ctx, rows, login, emailBlind)
}

// signInThrough looks a sign-in up over rows. A REFUSAL HERE IS EVERY LOGIN'S:
// each is about this node or the one that answered, none about who was typed.
//
// WHAT CAN'T BE A LOGIN IS ASKED ABOUT AS NOTHING TYPED: a password in the wrong
// field stays here, and nobody holds it, so the answer is the one it would have
// had, the keys the company's passwords are under included.
func (e *Engine) signInThrough(ctx context.Context, rows callerRows, login, emailBlind string) (
	iamdomain.SignIn, error) {
	if rows.peers == nil {
		found, err := rows.own.SignIn(ctx, login, emailBlind)
		// THE FILE'S OWN, which every login meets. Any other may be about one row, so it is
		// answered as a wrong password is.
		if errors.Is(err, statelog.ErrStoreUnreadable) || errors.Is(err, store.ErrNoEstate) ||
			errors.Is(err, statelog.ErrFileReplaced) {
			err = fmt.Errorf("%w: %w", ErrNoSignInRows, err)
		}
		return found, err
	}
	if !iam.NamesLogin(login) {
		login = ""
	}
	leave, err := e.lookUpASignIn()
	if err != nil {
		return iamdomain.SignIn{}, err
	}
	defer leave()
	found, err := throughPeer(ctx, rows, iamdomain.Through{}, func(ctx context.Context, peer estate.Callers) (iamdomain.SignIn, error) {
		return peer.SignIn(ctx, login, emailBlind)
	})
	switch {
	case err != nil:
		return iamdomain.SignIn{}, fmt.Errorf("%w: %w", ErrNoSignInRows, err)
	case found.Lag > statelog.StallGrace:
		return iamdomain.SignIn{}, fmt.Errorf("%w: the node that answered is %s behind on "+
			"identity changes (limit %s)", ErrNoSignInRows, found.Lag, statelog.StallGrace)
	}
	found.Elsewhere = true
	return found, nil
}

// lookUpASignIn takes one of the [maxSignInLookups] places, or refuses at once.
func (e *Engine) lookUpASignIn() (leave func(), err error) {
	leave = func() { e.signInLookups.Add(-1) }
	if e.signInLookups.Add(1) > maxSignInLookups {
		leave()
		return nil, fmt.Errorf("%w: %d sign-ins are being looked up already",
			ErrNoSignInRows, maxSignInLookups)
	}
	return leave, nil
}

// SignInByIssuer is what a sign-in the issuer vouched for is decided on
// ([iamdomain.Reader.SignInByIssuer]), on rows that hold everything from does: what
// the sign-in's first half was answered on, zero for none. Nobody is proved at the
// identity log's end, read first, whoever's rows answer.
func (e *Engine) SignInByIssuer(ctx context.Context, blind string, from iamdomain.Through) (
	iamdomain.IssuerSignIn, error) {

	rows, ok := e.callerRows(ctx)
	if !ok {
		return iamdomain.IssuerSignIn{}, fmt.Errorf("%w: %w", ErrNoSignInRows, errNoDirectory)
	}
	return e.issuerSignInThrough(ctx, rows, blind, e.IdentityLogEnd, from)
}

// issuerSignInThrough is [Engine.signInThrough] for the issuer's account under blind.
// How far behind it may be is judged by the node that answers, which runs nothing past
// the grace, so the next is asked. An end logEnd can't read proves nobody anywhere.
func (e *Engine) issuerSignInThrough(ctx context.Context, rows callerRows, blind string,
	logEnd func(context.Context) (uint64, error), from iamdomain.Through) (iamdomain.IssuerSignIn, error) {

	end, err := logEnd(ctx)
	if err != nil {
		return iamdomain.IssuerSignIn{}, fmt.Errorf("%w: %w", ErrNoSignInRows, err)
	}
	if rows.peers == nil {
		if err = holdsFrom(ctx, rows.own, from); err != nil {
			return iamdomain.IssuerSignIn{}, fmt.Errorf("%w: %w", ErrNoSignInRows, err)
		}
		look := func() (iamdomain.IssuerSignIn, error) {
			found, failed := rows.own.SignInByIssuer(ctx, blind, end)
			if failed == nil && from.Known() && !found.Through.Covers(from) {
				// A SNAPSHOT TOOK THE ROWS' PLACE since they were found to hold it.
				return iamdomain.IssuerSignIn{}, fmt.Errorf("%w: %w", ErrNoSignInRows, statelog.ErrFileReplaced)
			}
			return found, failed
		}
		mine, failed := look()
		if !errors.Is(failed, iamdomain.ErrNotCurrent) {
			return mine, failed
		}
		// NOBODY, SAID BY ROWS SHORT OF THE LOG'S END, is asked again once they
		// hold it: a copy in service is a few records behind as a matter of course.
		// Somebody found waits for nothing.
		through := rows.own.Through()
		through.At.Seq = end
		if short := holdsFrom(ctx, rows.own, through); short != nil {
			return iamdomain.IssuerSignIn{}, fmt.Errorf("%w: %w", ErrNoSignInRows, short)
		}
		return look()
	}
	leave, err := e.lookUpASignIn()
	if err != nil {
		return iamdomain.IssuerSignIn{}, err
	}
	defer leave()
	found, err := throughPeer(ctx, rows, from, func(ctx context.Context, peer estate.Callers) (
		iamdomain.IssuerSignIn, error) {
		return peer.SignInByIssuer(ctx, blind, end)
	})
	if err != nil {
		return iamdomain.IssuerSignIn{}, fmt.Errorf("%w: %w", ErrNoSignInRows, err)
	}
	found.Elsewhere = true
	return found, nil
}

// holdsFrom waits, for [requestReadBudget] at most, until own's rows hold everything
// from does, or says why they won't.
func holdsFrom(ctx context.Context, own ownCallerRows, from iamdomain.Through) error {
	if !from.Known() || own.Through().Covers(from) {
		return nil
	}
	if !own.Through().Behind(from) {
		return errOtherHistory
	}
	bounded, cancel := context.WithTimeout(ctx, requestReadBudget)
	defer cancel()
	if err := own.AwaitApplied(bounded, uint64(from.At.Packed())); err != nil {
		return fmt.Errorf("wait for the rows this sign-in is decided on: %w", err)
	}
	return nil
}

// SignInElsewhere makes a sign-in's writes through another data node. NEVER HERE
// where none takes one, the end of the session a step-up replaces included, unlike
// any other end ([endThrough]): this node's own rows can't say that what was
// proved still holds, and one ended here would have no other opened for it.
type SignInElsewhere struct {
	engine *Engine
	by     iamdomain.Author
}

// SignInElsewhere writes as by, for a sign-in [Engine.SignIn] looked up elsewhere.
func (e *Engine) SignInElsewhere(by iamdomain.Author) SignInElsewhere {
	return SignInElsewhere{engine: e, by: by}
}

// OpenSession opens the session ([iamdomain.Writer.OpenSession]).
func (s SignInElsewhere) OpenSession(ctx context.Context, in iamdomain.SessionStart) (
	iamdomain.SessionOpened, error) {
	ctx, cancel := context.WithTimeout(ctx, peerOpenBudget)
	defer cancel()
	opened, err := s.engine.router.Opens().Session(ctx, s.by, in)
	if errors.Is(err, estate.ErrOutcomeUnknown) {
		return iamdomain.SessionOpened{Result: lostAnswer(in.OpID)}, nil
	}
	return opened, err
}

// SpendSecondFactor records the code as used ([iamdomain.Writer.SpendSecondFactor]).
func (s SignInElsewhere) SpendSecondFactor(ctx context.Context, in iamdomain.FactorSpend) (
	iamdomain.FactorSpent, error) {
	ctx, cancel := context.WithTimeout(ctx, peerOpenBudget)
	defer cancel()
	spent, err := s.engine.router.Opens().SecondFactor(ctx, s.by, in)
	if errors.Is(err, estate.ErrOutcomeUnknown) {
		return iamdomain.FactorSpent{Result: lostAnswer(in.OpID)}, nil
	}
	return spent, err
}

// CloseSession ends the session a step-up replaces ([iamdomain.Writer.EndSession]),
// leaving one [estate.WayInAttempt] of ctx's time to open the new one in.
func (s SignInElsewhere) CloseSession(ctx context.Context, lineage, person, reason,
	opID string) (statelog.Result, error) {
	budget := peerOpenBudget
	if due, bounded := ctx.Deadline(); bounded {
		budget = min(budget, time.Until(due)-estate.WayInAttempt)
	}
	if budget <= 0 {
		// NOBODY IS ASKED, so no end can stand: never "couldn't be confirmed".
		return statelog.Result{}, fmt.Errorf("no time to end the replaced session: %w", context.DeadlineExceeded)
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	ended, err := s.engine.router.Ends().Session(ctx, s.by, lineage, person, reason, opID)
	s.engine.closedThrough(lineage, ended.Result, err)
	if endMayStand(err) {
		return lostAnswer(opID), nil
	}
	return ended.Result, err
}

// lostAnswer is a write a data node was sent and never answered: it may stand, so
// the person is told it couldn't be confirmed, never that it wasn't made.
func lostAnswer(opID string) statelog.Result {
	return statelog.Result{Outcome: statelog.OutcomeUnknown, OpID: opID}
}
