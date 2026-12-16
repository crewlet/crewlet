package browserapi

import (
	"context"
	"sync"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// takeAdmitted is whether a take of the browser of launch, the job of turn's
// run, by the person in ctx is admitted: the take's admission
// ([Service.admit]) on the record a decision already read, found false where
// none names the run, so false wherever its sign-in or admission would refuse
// a take, and on a node serving no control; a draining node's refusal is the
// node's (the package doc's "The drain"). screen tells may_control from it
// beside a browser a take can hold, as a take reads that view
// (screen.Status.Takable). On the surface's fleet clock, as a question's own
// decision is, since no route decides the verb for a read, and its row asks
// no proof a reading could find stale. Its refusal goes unanswered, so an
// anchor that does not open is reported by the gestures it refuses, never at
// every read.
func (s *Service) takeAdmitted(ctx context.Context, turn string, launch uuid.UUID, run sandbox.PendingRun,
	found bool) bool {

	p, how := iam.From(ctx)
	if how != iam.Resolved || s.o.Controls == nil || iam.SignedInPerson(p) != "" {
		return false
	}
	_, refuse := s.admit(ctx, p, turn, launch, s.o.Clock,
		func(context.Context) (sandbox.PendingRun, bool, error) { return run, found, nil })
	return refuse == nil
}

// Offering is next, the question's reader of a seat's browser's state, asked
// with whether a take by the person asking is admitted, which its answer's
// may_control is told from (screen.ViewQuery.TakeAdmitted), decided on the
// record the question's decision read and handed it, which is not read again;
// next itself on a node that reads no state or serves no control.
func (s *Service) Offering(next queries.ExecutorBrowsers) queries.ExecutorBrowsers {
	if next == nil || s.o.Controls == nil {
		return next
	}
	return offering{s: s, next: next}
}

type offering struct {
	s    *Service
	next queries.ExecutorBrowsers
}

func (o offering) View(ctx context.Context, q screen.ViewQuery) (screen.Status, error) {
	q.TakeAdmitted = o.s.takeAdmitted(ctx, q.TurnID, q.LaunchID, q.Run, q.Found)
	return o.next.View(ctx, q)
}

// offered is whether a stream's person's take is admitted, between its hold,
// which decides it again on the hold's goroutine from before the stream
// starts, and the stream: the newest decision is kept, handed to the stream as
// it is attached, and again each time one is made after.
type offered struct {
	mu       sync.Mutex
	admitted bool
	st       Watched
}

func (o *offered) set(admitted bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.admitted = admitted
	if o.st != nil {
		o.st.SetTakeAdmitted(admitted)
	}
}

// attach hands st the newest decision, under the lock a decision is handed
// under, so a newer one is never overtaken by an older.
func (o *offered) attach(st Watched) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.st = st
	st.SetTakeAdmitted(o.admitted)
}
