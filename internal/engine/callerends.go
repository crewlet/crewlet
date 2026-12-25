package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// SIGNING OUT ON A NODE WHOSE IDENTITY COPY IS OUT OF SERVICE goes through the
// data node its callers are checked through ([callerRows]), or it would serve
// sessions it cannot end: its own copy can't close one opened since the copy
// stopped, nor any at all once the node is evicted or the log was built again.
// Where no data node ends it this node still tries, since a copy that merely
// stopped can close what it holds.

const (
	// ownEndBudget is what this node's own attempt at an end is left, and its
	// whole bound. THREE SECONDS: the append and its answer, with
	// [ownEndResolve] inside.
	ownEndBudget = 3 * time.Second

	// ownEndResolve is how long that attempt waits for this node's applier,
	// which on a copy out of service may never apply it. The end is durable
	// without.
	ownEndResolve = time.Second

	// peerEndBudget bounds the ask of the other data nodes: two whole
	// [estate.EndAttempt], one lost on a node gone silent.
	peerEndBudget = 2 * estate.EndAttempt
)

// ownEnds is this node's own identity writer, as an end is made through it.
type ownEnds interface {
	Author() iamdomain.Author
	CloseSession(ctx context.Context, lineage, person, reason, opID string) (statelog.Result, error)
	Revoke(ctx context.Context, person, opID, reason string) (statelog.Result, error)
	EndSessions(ctx context.Context, by iamdomain.Author, person, reason,
		opID string) (iamdomain.Ended, error)
}

// SessionEnds ends sessions for the way in (internal/api/authapi's sign-outs):
// through this node's own writer, or through another data node's while this
// node's identity copy is out of service.
type SessionEnds struct {
	engine *Engine
	own    ownEnds
	// out is whether that copy is out of service ([Engine.identityOut]).
	out func(context.Context) bool
}

// SessionEnds ends sessions as whom own writes as, whichever node makes the
// record.
func (e *Engine) SessionEnds(own *iamdomain.Writer) SessionEnds {
	return SessionEnds{engine: e, own: own, out: e.identityOut}
}

// CloseSession ends one session ([iamdomain.Writer.CloseSession]).
func (s SessionEnds) CloseSession(ctx context.Context, lineage, person, reason,
	opID string) (statelog.Result, error) {

	e := s.engine
	if !s.out(ctx) {
		return s.own.CloseSession(ctx, lineage, person, reason, opID)
	}
	ended, err := endThrough(ctx, opID,
		func(ctx context.Context) (iamdomain.Ended, error) {
			return e.router.Ends().Session(ctx, s.own.Author(), lineage, person, reason, opID)
		},
		func(ctx context.Context) (iamdomain.Ended, error) {
			result, err := s.own.CloseSession(ctx, lineage, person, reason, opID)
			return iamdomain.Ended{Result: result}, err
		})
	if err == nil && durable(ended.Result) || errors.Is(err, iamdomain.ErrSessionEnded) {
		e.endedThrough.close(lineage)
		e.identityMoved(iamdomain.Moved{Sessions: []string{lineage}})
	}
	return ended.Result, err
}

// Revoke ends everything person holds ([iamdomain.Writer.Revoke]).
func (s SessionEnds) Revoke(ctx context.Context, person, opID, reason string) (
	statelog.Result, error) {

	e := s.engine
	if !s.out(ctx) {
		return s.own.Revoke(ctx, person, opID, reason)
	}
	ended, err := endThrough(ctx, opID,
		func(ctx context.Context) (iamdomain.Ended, error) {
			return e.router.Ends().Sessions(ctx, s.own.Author(), person, reason, opID)
		},
		func(ctx context.Context) (iamdomain.Ended, error) {
			return s.own.EndSessions(ctx, s.own.Author(), person, reason, opID)
		})
	if err == nil && durable(ended.Result) {
		e.endedThrough.revoke(person, ended.Epoch)
		moved := iamdomain.Moved{People: []string{person}}
		if strings.HasPrefix(person, iam.TokenLoginPrefix) {
			// A TIER A TOKEN'S SESSIONS are held under its login.
			moved.Logins = []string{person}
		}
		e.identityMoved(moved)
	}
	return ended.Result, err
}

// durable reports a write whose record is on the log.
func durable(r statelog.Result) bool {
	return r.Outcome == statelog.OutcomeApplied || r.Outcome == statelog.OutcomePending
}

// endThrough is one end asked of the other data nodes, then made here where
// none made it, under one operation id: a second ask of an end that landed finds
// it landed.
//
// AN END EITHER ATTEMPT LEAVES IN DOUBT IS UNKNOWN ([iamdomain.EndInDoubt]),
// whatever the other was refused with: one refusal says nothing of the other's
// record.
//
// ONE BOUND FOR ALL OF IT, the caller's deadline, of which this node's own
// attempt keeps [ownEndBudget] however long the others stay silent.
func endThrough(ctx context.Context, opID string,
	peers, own func(context.Context) (iamdomain.Ended, error)) (iamdomain.Ended, error) {

	budget := peerEndBudget
	if due, bounded := ctx.Deadline(); bounded {
		budget = min(budget, time.Until(due)-ownEndBudget)
	}
	asking, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	ended, err := peers(asking)
	if err == nil && durable(ended.Result) || iamdomain.EndRefused(err) {
		return ended, err
	}
	var unserved *estate.ErrUnserved
	lost := err == nil || errors.Is(err, estate.ErrOutcomeUnknown)
	if errors.As(err, &unserved) {
		lost = lost || unserved.Silent()
	} else {
		lost = lost || iamdomain.EndInDoubt(err)
	}

	making, cancelOwn := context.WithTimeout(
		statelog.WithResolveBudget(ctx, ownEndResolve), ownEndBudget)
	defer cancelOwn()
	mine, ownErr := own(making)
	switch {
	case ownErr == nil && durable(mine.Result), errors.Is(ownErr, iamdomain.ErrSessionEnded):
		return mine, ownErr
	case ownErr == nil, lost, iamdomain.EndInDoubt(ownErr):
		log.WarnContext(ctx, "identity_end_unknown", "op_id", opID, "asked", err, "own", ownErr)
		return iamdomain.Ended{Result: statelog.Result{Outcome: statelog.OutcomeUnknown,
			OpID: opID}}, nil
	}
	return iamdomain.Ended{}, fmt.Errorf("engine: this node's identity copy is out of "+
		"service (%w), and no data node made the change: %w", ownErr, err)
}

// endedThrough is what was ended here while this node's own copy was out of
// service: its rows may never take the record, and they answer again the moment
// every other node is silent. Read only then, and emptied as the copy comes
// back ([vouching]), whose rows say it from there.
type endedThrough struct {
	mu       sync.Mutex
	sessions map[string]struct{}
	// people is the revocation epoch each person was moved to.
	people map[string]uint64
}

func (t *endedThrough) close(lineage string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sessions == nil {
		t.sessions = map[string]struct{}{}
	}
	t.sessions[lineage] = struct{}{}
}

func (t *endedThrough) revoke(person string, epoch uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.people == nil {
		t.people = map[string]uint64{}
	}
	t.people[person] = max(t.people[person], epoch)
}

func (t *endedThrough) clear() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sessions, t.people = nil, nil
}

// of is whether lineage was closed here, and the epoch person was moved to.
func (t *endedThrough) of(lineage, person string) (closed bool, epoch uint64) {
	if t == nil {
		return false, 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	_, closed = t.sessions[lineage]
	return closed, t.people[person]
}

// session corrects one session's facts from this node's own rows.
func (t *endedThrough) session(lineage, person string, facts *session.Identity) {
	closed, epoch := t.of(lineage, person)
	if closed {
		// FOUND, whatever these rows hold: an absence there proves nothing.
		facts.Session.Found, facts.Session.Ended = true, true
	}
	facts.Person.Epoch = max(facts.Person.Epoch, epoch)
}

// token corrects one machine token's.
func (t *endedThrough) token(row *credential.TokenRow) {
	_, epoch := t.of("", row.Owner.ID)
	row.Owner.Epoch = max(row.Owner.Epoch, epoch)
}

// standing corrects a named session's, whose own epoch the answer does not
// carry and own is asked for.
func (t *endedThrough) standing(ctx context.Context, own ownCallerRows, lineage string,
	held *iamdomain.HeldSession) error {

	closed, epoch := t.of(lineage, held.Owner)
	if epoch > 0 && !closed {
		facts, err := own.Resolve(ctx, lineage, held.Owner)
		if err != nil {
			return err
		}
		closed = facts.Session.Epoch < epoch
	}
	held.Superseded = held.Superseded || closed
	return nil
}
