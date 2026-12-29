package jetstreamtest

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
)

type handedBack struct {
	N int `json:"n"`
}

func (handedBack) EventType() string { return "test.handed_back" }

func init() { events.Register[handedBack]() }

// MAIL HANDED BACK IN A FLEET OUTLIVES THE MAILBOX'S LEADER: what a draining
// node gave back while a roll moved the consumer's leader is every member's to
// deliver, not only the old leader's.
//
// Mutation: hand back with the client's bare Nak, and the new leader holds the
// message as outstanding for the ack window, half an hour.
func TestMailHandedBackOutlivesItsMailboxesLeader(t *testing.T) {
	t.Parallel()
	c := StartCluster(t, 3, js.Config{})
	q, ctx := c.Client(t, 0), t.Context()
	const topic, group = "crewlet.agent.bob.inbox", "agent-bob"
	if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	if err := q.Publish(ctx, topic, events.New(handedBack{N: 1}, events.TraceContext{})); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	nc, err := c.Servers[0].Conn()
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	t.Cleanup(nc.Close)
	await := takenBack(t, nc)
	if err := q.Subscribe(ctx, topic, group, func(context.Context, *events.Event) queue.Result {
		return queue.Defer(queue.DeferDraining, "the node drains")
	}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	await(1)
	held := awaitMailbox(t, nc, func(i *jetstream.ConsumerInfo) bool {
		return i.NumAckPending == 1 && i.Cluster != nil
	})
	if _, err := q.Detach(ctx, topic, group); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	old := held.Cluster.Leader
	stepCtx, cancel := context.WithTimeout(ctx, jsprovision.AskTerm(true))
	defer cancel()
	if _, err := nc.RequestWithContext(stepCtx,
		"$JS.API.CONSUMER.LEADER.STEPDOWN."+held.Stream+"."+held.Name, nil); err != nil {
		t.Logf("the step-down was not answered: %v", err)
	}
	awaitMailbox(t, nc, func(i *jetstream.ConsumerInfo) bool {
		return i.Cluster != nil && i.Cluster.Leader != "" && i.Cluster.Leader != old
	})

	got := make(chan struct{}, 1)
	if err := q.Subscribe(ctx, topic, group, func(context.Context, *events.Event) queue.Result {
		got <- struct{}{}
		return queue.Ack()
	}); err != nil {
		t.Fatalf("Subscribe, under the new leader: %v", err)
	}
	select {
	case <-got:
	case <-time.After(30 * time.Second): //fixedwait:liveness
		t.Fatal("the message handed back never ran under the new leader: it is held as outstanding")
	}
}

// takenBack listens from now on for the mailbox's leader taking a message handed back,
// and returns a wait for n of them: the leader's own word, since a hand-back is not
// answered and one sent is not one taken. nc is on the member the hand-backs go out from,
// so the leader hears of the listener before them.
func takenBack(t *testing.T, nc *nats.Conn) (await func(n int)) {
	t.Helper()
	taken, err := nc.SubscribeSync("$JS.EVENT.ADVISORY.CONSUMER.MSG_NAKED.>")
	if err != nil {
		t.Fatalf("subscribe the leader's advisories: %v", err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	return func(n int) {
		t.Helper()
		for i := range n {
			if _, err := taken.NextMsg(30 * time.Second); err != nil {
				t.Fatalf("the mailbox's leader took %d of %d messages handed back: %v", i, n, err)
			}
		}
	}
}

// awaitMailbox reads bob's mailbox until done says it is what the case needs.
func awaitMailbox(t *testing.T, nc *nats.Conn, done func(*jetstream.ConsumerInfo) bool) *jetstream.ConsumerInfo {
	t.Helper()
	api, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	var last *jetstream.ConsumerInfo
	for deadline := time.Now().Add(30 * time.Second); ; {
		stream, err := api.StreamNameBySubject(t.Context(), "crewlet.agent.bob.inbox")
		if err == nil {
			if s, err := api.Stream(t.Context(), stream); err == nil {
				for info := range s.ListConsumers(t.Context()).Info() {
					if info.Config.FilterSubject != "crewlet.agent.bob.inbox" {
						continue
					}
					if last = info; done(info) {
						return info
					}
				}
			}
		}
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatalf("the mailbox never reached the state this case needs: %+v (%v)", last, err)
		}
		time.Sleep(50 * time.Millisecond) //fixedwait:liveness
	}
}
