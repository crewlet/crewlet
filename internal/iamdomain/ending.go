package iamdomain

import (
	"context"
	"errors"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// ENDING SESSIONS FOR ANOTHER NODE. A node whose own identity copy is out of
// service cannot always publish the end somebody asked it for: its copy is
// behind the session's own subject, or holds a record it cannot read, or the
// node may not write the log at all. A data node with sound rows publishes it
// instead (internal/estate), through these two writes and no other, which name
// their author and take nothing else of the asking node's.

// Author is whom a record names as having made a gesture ([Writer.Actor],
// [Writer.ActorKind], [Writer.OperatorID]).
type Author struct {
	Name       string
	Kind       iam.Kind
	OperatorID string
}

// Author is whom this writer's records name.
func (w *Writer) Author() Author {
	return Author{Name: w.Actor, Kind: w.ActorKind, OperatorID: w.OperatorID}
}

// by is this writer's authority, its records naming a.
func (w *Writer) by(a Author) *Writer {
	next := *w
	next.Actor, next.ActorKind, next.OperatorID = a.Name, a.Kind, a.OperatorID
	return &next
}

// Ended is what an end came to: the write's own answer, and for a person's
// every session the revocation epoch it moved them to, zero for one session.
type Ended struct {
	Result statelog.Result
	Epoch  uint64

	// Generation is the session generation an end of everybody's moved the
	// company to, zero for any other.
	Generation uint64

	// Unmeasured is an end of everybody's by a node that had not measured its clock:
	// on rows and a log that came back from an older copy its number may be one that
	// was given out before, so it is made once more ([fleettime.Clock.NumberPast]).
	// Never set where the ledger answered ([statelog.Result.Collapsed]): the record
	// doesn't say it of whoever made it.
	Unmeasured bool

	// Stood is where the rows stood that held a change of login or seat already, read
	// after them: it has no record, so no position. Zero where one was written.
	Stood Through
}

// EndSession is [Writer.CloseSession] by another node's author, for a session
// THESE ROWS HOLD and hold as person's. One they do not hold is refused, for a
// node that does to end: a close recorded here would rest on the asking node's
// word for whose it is.
func (w *Writer) EndSession(ctx context.Context, by Author, lineage, person, reason,
	opID string) (Ended, error) {

	result, err := w.by(by).closeSession(ctx, lineage, person, reason, opID,
		&statelog.Unavailable{Reason: statelog.ReasonBehind, OpID: opID,
			Detail: "this node's rows don't hold session " + lineage})
	return Ended{Result: result}, err
}

// EndSessions is [Writer.Revoke] by another node's author.
func (w *Writer) EndSessions(ctx context.Context, by Author, person, reason,
	opID string) (Ended, error) {
	return w.by(by).revoke(ctx, person, opID, reason)
}

// ErrOwnCopyNeeded refuses a change to people on a node whose own identity copy
// is out of service, for one no other node makes in its place.
var ErrOwnCopyNeeded = errors.New("this change needs this server's own copy of the accounts, " +
	"which is out of service")

// EndRefused reports that err says a session's or a person's end was DECIDED
// against, or needs no deciding: it has already ended, its person is removed,
// or it is not the author's to end. Every node answers the same, so no other is
// asked.
func EndRefused(err error) bool {
	var refused *statelog.Unavailable
	return errors.Is(err, ErrSessionEnded) || errors.Is(err, ErrRefused) ||
		errors.As(err, &refused) && refused.Reason.RefusesTheWrite()
}

// EndInDoubt reports that an end which failed with err may stand on the log all
// the same: any failure but a lost race, one [EndRefused] names, and the state
// log's own refusal made before any append or of a record known to apply
// nowhere. ONE QUESTION for the node asked, the node asking and the answer a
// person reads: only an end not in doubt is "not ended".
func EndInDoubt(err error) bool {
	if err == nil || errors.Is(err, statelog.ErrConflict) || EndRefused(err) {
		return false
	}
	var refused *statelog.Unavailable
	if !errors.As(err, &refused) {
		return true
	}
	return refused.Reason.FromGate() && !refused.Position.IsZero() && !refused.Landed()
}
