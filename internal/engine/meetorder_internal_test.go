package engine

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// muteRoom is a queue that cannot say whether an inbox takes new mail.
type muteRoom struct{ queue.EventQueue }

func (muteRoom) TakesNew(context.Context, string, string) (bool, error) { return false, errSilent }

// A FREE SLOT IS NO ROOM WHERE THE INBOX TAKES NO NEW MAIL: with more aside than it keeps nobody
// reads the meet's message until something aside has gone, which may hang on a person for days, so
// the seat leaves at capacity and the others hear so at once. Up to there the dispatcher starts the
// turn, and while the queue cannot say, nothing is decided and the next read asks again.
//
// Mutations, each red: go by the free slot alone; count the last one the inbox keeps as one too
// many; take a queue that cannot say for one that takes no mail, or for one that does.
func TestAFreeSlotIsNoRoomWhereTheInboxTakesNoNewMail(t *testing.T) {
	t.Parallel()
	for backend, open := range unreadQueues {
		for name, tc := range map[string]struct {
			aside          int
			leaves, silent bool
		}{
			"as many aside as it keeps": {aside: queue.MaxAside},
			"one more":                  {aside: queue.MaxAside + 1, leaves: true},
			"nobody can say":            {silent: true},
		} {
			t.Run(backend+"/"+name, func(t *testing.T) {
				t.Parallel()
				q := newMutedRig(t, open(t))
				q.nodeHoldsSwe(t)
				m := q.in[0]
				var aside atomic.Int64
				ran := subscribeBeside(t, q.routerRig, countsAside(&aside))
				for i := range tc.aside {
					q.postFor(t, "lead", bob, "chat:C1", "and this", uint64(100+i))
				}
				waitFor(t, "the mail to wait aside", func() bool { return aside.Load() == int64(tc.aside) })
				if _, ok, err := q.store.DecideEnding(t.Context(), "run-1", sandbox.Decision{
					License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}}); err != nil || !ok {
					t.Fatalf("DecideEnding = %v, %v", ok, err)
				}
				at := q.holdsInbox(t)
				said := q.says(t, m, 1, "look at the canary")
				if tc.silent {
					q.e.backends.Queue = muteRoom{q.q}
				}
				read := q.e.routeSeat(t.Context(), "swe", q.subject, q.group, q.e.seatRoute("swe"))
				now, err := q.e.meets.Get(t.Context(), m.ID)
				if err != nil {
					t.Fatal(err)
				}
				p, _ := now.Participant("swe")
				if read.failed != tc.silent || (p.State == meet.StateLeft) != tc.leaves ||
					tc.leaves && p.Reason != meet.ReasonAtCapacity {
					t.Fatalf("after the router's read (failed %t) swe is %+v, want it to have left at capacity: %t",
						read.failed, p, tc.leaves)
				}
				if tc.leaves || tc.silent {
					return
				}
				if err := q.q.ResumeTopic(t.Context(), q.subject, q.group, at, "the case's"); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "a turn on the message", func() bool {
					return slices.Equal(slices.Concat(ran()...), []string{said.ID.String()})
				})
			})
		}
	}
}
