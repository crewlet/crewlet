package estate

import (
	"context"
	"errors"
	"time"

	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// SIGNING OUT THROUGH ANOTHER DATA NODE: two of the four identity writes this
// package carries (opening.go has a sign-in's), for a data node whose own
// identity copy is out of service. Such a node checks its callers against a
// peer's rows ([Callers]), so it serves sessions its own copy can't end: one
// opened since the copy stopped, any at all on an evicted node or a log built
// again.
//
// EACH CAN ONLY TAKE ACCESS AWAY, and the node that runs it decides on its own
// rows whether the session is the named person's ([iamdomain.Writer.EndSession]).
// What crosses is whom the record names as its author, as the signed request's
// sender resolved them.

// IdentityEnder is the identity log's two ending writes, as a data node with
// sound rows makes them for another.
type IdentityEnder interface {
	EndSession(ctx context.Context, by iamdomain.Author, lineage, person, reason,
		opID string) (iamdomain.Ended, error)
	EndSessions(ctx context.Context, by iamdomain.Author, person, reason,
		opID string) (iamdomain.Ended, error)
}

var _ IdentityEnder = (*iamdomain.Writer)(nil)

const (
	// wayInResolve is how long the node that publishes a way-in write waits for
	// its own applier before it answers that the write is durable, which is all
	// its asker needs. ONE SECOND: a node that serves applies in milliseconds.
	wayInResolve = time.Second

	// WayInAttempt bounds one way-in write's wait on one node: the floor's
	// [statelog.ReadBudget], [wayInResolve] and gitlet.ReplyMargin, each whole.
	// FOUR SECONDS. A person waits for it with their hand on the browser, and
	// the same operation id is safe to ask of the next node.
	WayInAttempt = statelog.ReadBudget + wayInResolve + gitlet.ReplyMargin
)

type endSessionArgs struct {
	By      iamdomain.Author
	Lineage string
	Person  string
	Reason  string
	OpID    string
}

var opIdentityEndSession = define("identity.end_session", opIdempotentWrite, identityDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a endSessionArgs) (iamdomain.Ended, error) {
		if b.Ends == nil {
			return iamdomain.Ended{}, errNoHalf
		}
		return wayInHere(b.Ends.EndSession(statelog.WithResolveBudget(ctx, wayInResolve), a.By,
			a.Lineage, a.Person, a.Reason, a.OpID))
	}).refusedBeforeAsking(func(a endSessionArgs) error { return authored(a.By) }).
	byTheWayIn()

type endSessionsArgs struct {
	By     iamdomain.Author
	Person string
	Reason string
	OpID   string
}

var opIdentityEndSessions = define("identity.end_sessions", opIdempotentWrite, identityDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a endSessionsArgs) (iamdomain.Ended, error) {
		if b.Ends == nil {
			return iamdomain.Ended{}, errNoHalf
		}
		return wayInHere(b.Ends.EndSessions(statelog.WithResolveBudget(ctx, wayInResolve), a.By,
			a.Person, a.Reason, a.OpID))
	}).refusedBeforeAsking(func(a endSessionsArgs) error { return authored(a.By) }).
	byTheWayIn()

// authored refuses a way-in write that names nobody: a node of an older build reads an
// author it was not sent as nobody at all.
func authored(by iamdomain.Author) error {
	if by.Name == "" || by.Kind == "" {
		return errors.New("estate: a sign-in or sign-out written through another node names whose it is")
	}
	return nil
}

// wayInHere is one node's answer to a way-in write. A refusal made BEFORE ANY
// APPEND for that node's own reason (its rows lack the session or the person, it
// holds a record it can't read, it is evicted) ran nothing, so the router asks
// the next node. One about the write itself is every node's, one in doubt may
// have a record behind it ([iamdomain.EndInDoubt]), and one whose record a gate
// dropped holds the operation's id for the log's duplicate window: all three are
// the answer.
func wayInHere[T any](answer T, err error) (T, error) {
	var refused *statelog.Unavailable
	if errors.As(err, &refused) && !iamdomain.EndRefused(err) &&
		!iamdomain.EndInDoubt(err) && !refused.Landed() {
		var none T
		return none, declined{cause: err}
	}
	return answer, err
}

// Ends asks a data node to end a session, or everything a person holds. The
// engine alone holds it ([Router.Ends]), for the way in.
type Ends struct{ r *Router }

// Ends answers the identity log's two ending writes.
func (r *Router) Ends() Ends { return Ends{r: r} }

// Session ends one session as person's. [ErrUnserved] is that no node could and
// none tried; [ErrOutcomeUnknown] that one was asked and never answered.
func (x Ends) Session(ctx context.Context, by iamdomain.Author, lineage, person, reason,
	opID string) (iamdomain.Ended, error) {
	return x.observed(call(ctx, x.r, opIdentityEndSession, nil, endSessionArgs{By: by,
		Lineage: lineage, Person: person, Reason: reason, OpID: opID}))
}

// Sessions ends every session and machine token a person holds.
func (x Ends) Sessions(ctx context.Context, by iamdomain.Author, person, reason,
	opID string) (iamdomain.Ended, error) {
	return x.observed(call(ctx, x.r, opIdentityEndSessions, nil, endSessionsArgs{By: by,
		Person: person, Reason: reason, OpID: opID}))
}

// observed raises this node's floor to the end, so whichever node answers for
// a caller next holds it.
func (x Ends) observed(ended iamdomain.Ended, err error) (iamdomain.Ended, error) {
	x.r.Observe(ended.Result.Position)
	return ended, err
}
