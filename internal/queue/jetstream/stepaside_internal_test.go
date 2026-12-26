package jetstream

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/brokerleave"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// ONE THAT CAN'T TELL ITS GROUP YET ISN'T OFF: while its broker starts it is kept, since its copies
// may be the ones that count, and once its streams are off it goes. A server that runs standalone
// stands in for the one that starts: its streams are on, and it reports no group.
//
// Mutation: whoever reports no group counted as off.
func TestAMemberThatReportsNoGroupYetIsKept(t *testing.T) {
	t.Parallel()
	e, err := startEmbedded(t.Context(), Config{ClusterName: "alone", ServerName: "a"})
	if err != nil {
		t.Fatalf("start the member: %v", err)
	}
	t.Cleanup(e.shutdown)
	e.copies = &shortcopy.Watch{}
	err = e.watchList(t.Context())
	e.copies = nil
	if err != nil {
		t.Fatalf("have it answer the others: %v", err)
	}
	q := &Queue{embedded: e}
	if _, err := q.LeaveCluster(t.Context(), brokerleave.Spared); !errors.Is(err, ErrMetaGroupDown) {
		t.Errorf("a member that can't report its group yet leaves with %v, want ErrMetaGroupDown", err)
	}
	if err := e.ns.ShutdownJetStream(); err != nil {
		t.Fatal(err)
	}
	if _, err := q.LeaveCluster(t.Context(), brokerleave.Spared); err != nil {
		t.Errorf("a member with its streams off is kept: %v", err)
	}
}

// A MEMBER ASKS ONCE TWO READINGS IN A ROW FOUND ITS LIST STOPPED, and again after the pause it is given
// each time, so that it doesn't meet another one's asking at every one of its own.
//
// Mutations: asked at each look; one look enough; a list that is written again forgotten.
func TestAMemberPausesAsItIsTold(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		began, asked := time.Now(), []time.Duration{}
		looks, pauses := []bool{true, false, true}, []time.Duration{3 * time.Second, 7 * time.Second, 5 * time.Second}
		stepsAside(t.Context(), func() time.Duration {
			next := pauses[0]
			pauses = pauses[1:]
			return next
		}, func() bool {
			if len(looks) == 0 {
				return true
			}
			next := looks[0]
			looks = looks[1:]
			return next
		}, func(context.Context) bool {
			asked = append(asked, time.Since(began))
			time.Sleep(brokerleave.AnswerWithin)
			return len(pauses) == 0
		})
		if want := []time.Duration{24 * time.Second, 31 * time.Second, 42 * time.Second, 51 * time.Second}; !slices.Equal(asked, want) {
			t.Errorf("asked after %v, want %v", asked, want)
		}
	})
}
