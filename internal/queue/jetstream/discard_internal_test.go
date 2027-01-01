package jetstream

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// A DELETE TAKES THE LETTERS IT SAW, NONE THAT CAME SINCE: the purge of each box is asked
// again where its answer was lost, and by then the next group's mail may be there.
//
// Mutation: purge the box whole, and the request asked again takes the later letters.
func TestAPurgeAskedAgainTakesNoLaterLetter(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := newQueue(t)
	topic, group := topics.AgentInbox(uuid.New()), "g"
	asked := make(chan *nats.Msg, 8)
	if _, err := q.nc.ChanSubscribe("$JS.API.STREAM.PURGE."+q.mustStream(t, topic), asked); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	publish := func(n int) {
		t.Helper()
		for _, e := range []int{n, n + 1} {
			letter := ev(e)
			if e == n {
				queue.Prioritize(letter)
			}
			if err := q.Publish(ctx, topic, letter); err != nil {
				t.Fatalf("Publish: %v", err)
			}
		}
	}
	publish(1)
	if _, err := q.DeleteSubscription(ctx, topic, group, 0); err != nil {
		t.Fatalf("DeleteSubscription: %v", err)
	}
	publish(3)
	for box := range 2 {
		select {
		case purge := <-asked:
			if _, err := q.nc.Request(purge.Subject, purge.Data, 30*time.Second); err != nil {
				t.Fatalf("ask for the purge again: %v", err)
			}
		case <-time.After(30 * time.Second): //fixedwait:liveness
			t.Fatalf("the delete asked for %d purges, want one for each box", box)
		}
	}
	if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	mail, err := q.Backlog(ctx, topic, group, 8)
	if err != nil {
		t.Fatalf("Backlog: %v", err)
	}
	if got := probesOf(mail); !slices.Equal(got, []int{3, 4}) {
		t.Errorf("after the purges were asked again the mailbox holds %v, want the two later letters", got)
	}
}
