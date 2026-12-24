package jetstreamtest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// A SEAT WHOSE READ IS LOST WITH ITS LEADER HEARS THE NEXT MESSAGE. Every cycle reads the
// priority lane first and waits for the broker's answer; here the member leading the lane
// dies with that read on the wire, which nobody is told of. The next leader is asked
// again, and the message published since is run, minutes ahead of the read's own bound.
//
// Mutation: never ask whether a read was lost, and the seat hears nothing for a third of
// its ack window, ten minutes.
func TestASeatHearsItsMailAfterItsLeaderDiesWithAReadOnTheWire(t *testing.T) {
	c := StartPartitionableCluster(t, 3, js.Config{})
	q, ctx := c.Client(t, 0), t.Context()
	seat := uuid.New() // Only a seat's own inbox carries a lane.
	topic, group := topics.AgentInbox(seat), topics.AgentInboxGroup(seat)
	got := make(chan struct{}, 8)
	if err := q.SubscribeBatch(ctx, topic, group, func(_ context.Context, evs []*events.Event) queue.Result {
		for range evs {
			got <- struct{}{}
		}
		return queue.Ack()
	}, nil, nil); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	nc, err := c.Servers[0].Conn()
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	t.Cleanup(nc.Close)

	const leader = 1
	stream, lane := ledBy(t, nc, topics.AgentInboxLane(topic), c.Configs[leader].ServerName)
	lost := c.Lose(t, 0, leader)
	retry(t, "a read of the lane to be on the wire", func() error {
		if !lost("$JS.API.CONSUMER.MSG.NEXT." + stream + "." + lane) {
			return errors.New("the loop has sent none yet")
		}
		return nil
	})
	c.Partition(t, leader)

	retry(t, "publish to the members left", func() error {
		pubCtx, cancel := context.WithTimeout(ctx, jsprovision.AskTerm(true))
		defer cancel()
		return q.Publish(pubCtx, topic, events.New(handedBack{N: 1}, events.TraceContext{}))
	})
	select {
	case <-got:
	case <-time.After(time.Minute): //fixedwait:liveness
		t.Fatal("the message did not run within a minute: the loop still waits for the answer to a read " +
			"that died with the lane's leader")
	}
}

// A SEAT WHOSE READ WENT TO A LEADER CUT OFF FROM ITS GROUP HEARS ITS MAIL ONCE THE LINK IS
// BACK. Such a member goes on taking reads until it finds out it no longer leads, and then
// drops them in silence, while the others elected the next leader before the read was sent.
// Only the leader an earlier question found shows it.
//
// Mutation: forget who led at the question before, and the seat hears nothing for a third
// of its ack window, ten minutes.
func TestASeatHearsItsMailAfterItsLeaderWasCutOff(t *testing.T) {
	c := StartPartitionableCluster(t, 3, js.Config{})
	q, ctx := c.Client(t, 0), t.Context()
	seat := uuid.New() // Only a seat's own inbox carries a lane.
	topic, group := topics.AgentInbox(seat), topics.AgentInboxGroup(seat)
	running, end, got := make(chan struct{}), make(chan struct{}), make(chan struct{}, 8)
	first := true
	if err := q.SubscribeBatch(ctx, topic, group, func(_ context.Context, evs []*events.Event) queue.Result {
		if first {
			first = false
			close(running)
			<-end
			return queue.Ack()
		}
		for range evs {
			got <- struct{}{}
		}
		return queue.Ack()
	}, nil, nil); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	endTurn := sync.OnceFunc(func() { close(end) })
	t.Cleanup(endTurn)
	var conns [2]*nats.Conn // The seat's own member, cut off below, and one that stays.
	for i := range conns {
		nc, err := c.Servers[i].Conn()
		if err != nil {
			t.Fatalf("conn: %v", err)
		}
		t.Cleanup(nc.Close)
		conns[i] = nc
	}

	// ITS NEXT READ WAITS FOR A TURN, so it goes out only once another member leads. The
	// message it is for is in the lane before the cut.
	if err := q.Publish(ctx, topic, events.New(handedBack{N: 1}, events.TraceContext{})); err != nil {
		t.Fatalf("publish the first message: %v", err)
	}
	<-running
	urgent := events.New(handedBack{N: 2}, events.TraceContext{})
	urgent.Payload = map[string]any{queue.PriorityField: true}
	if err := q.Publish(ctx, topic, urgent); err != nil {
		t.Fatalf("publish the second message: %v", err)
	}
	cutOff := c.Configs[0].ServerName
	stream, lane := ledBy(t, conns[0], topics.AgentInboxLane(topic), cutOff)
	c.Partition(t, 0)
	others, err := jetstream.New(conns[1])
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	retry(t, "the members left to elect another leader", func() error {
		ask, cancel := context.WithTimeout(ctx, jsprovision.AskTerm(true))
		defer cancel()
		consumer, err := others.Consumer(ask, stream, lane)
		if err != nil {
			return err
		}
		if l := consumer.CachedInfo().Cluster.Leader; l == "" || l == cutOff {
			return fmt.Errorf("they name %q", l)
		}
		return nil
	})

	// THE LINK COMES BACK ONCE THE OLD LEADER HAS THE READ AND HAS ANSWERED FOR IT: an
	// answer of its to this case comes after its answer to the seat.
	const api = "$JS.API.CONSUMER."
	asked, err := conns[0].SubscribeSync(api + "INFO." + stream + "." + lane)
	if err != nil {
		t.Fatalf("listen for the seat's question: %v", err)
	}
	endTurn()
	if _, err := asked.NextMsg(30 * time.Second); err != nil {
		t.Fatalf("the seat never asked whether its read was lost: %v", err)
	}
	if _, err := conns[0].Request(api+"INFO."+stream+"."+lane, nil, 30*time.Second); err != nil {
		t.Fatalf("the member cut off no longer answers as the leader: %v", err)
	}
	c.Heal(t, 0)
	select {
	case <-got:
	case <-time.After(time.Minute): //fixedwait:liveness
		t.Fatal("the message did not run within a minute of the link's return: the loop still waits for " +
			"the answer to a read its old leader dropped")
	}
}

// ledBy hands the lead of the consumer reading topic to the member name, and answers its
// stream and its own name.
func ledBy(t *testing.T, nc *nats.Conn, topic, name string) (stream, consumer string) {
	t.Helper()
	api, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	retry(t, name+" to lead "+topic, func() error {
		ctx, cancel := context.WithTimeout(t.Context(), jsprovision.AskTerm(true))
		defer cancel()
		if stream, err = api.StreamNameBySubject(ctx, topic); err != nil {
			return err
		}
		s, err := api.Stream(ctx, stream)
		if err != nil {
			return err
		}
		consumers := s.ListConsumers(ctx)
		for info := range consumers.Info() {
			if info.Config.FilterSubject != topic {
				continue
			}
			consumer = info.Name
			if info.Cluster != nil && info.Cluster.Leader == name {
				return nil
			}
			askConsumerToMove(t, nc, stream, consumer, name)
			return fmt.Errorf("%s is led by another", consumer)
		}
		if err := consumers.Err(); err != nil {
			return err
		}
		return fmt.Errorf("no consumer reads %s", topic)
	})
	return stream, consumer
}
