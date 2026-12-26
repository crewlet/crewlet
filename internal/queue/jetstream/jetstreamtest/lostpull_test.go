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

// firstQuestion is when a seat first asks whether its read was lost (firstLostCheck in
// package jetstream).
const firstQuestion = time.Second

// A SEAT WHOSE READ WENT TO A LEADER CUT OFF FROM ITS GROUP HEARS ITS MAIL ONCE THE LINK IS
// BACK. Such a member goes on taking reads until it finds out it no longer leads, and then
// drops them in silence, while the others elected the next leader before the read was sent.
// The leader an earlier question found shows it, or the next one holding no read.
//
// Mutation: forget who led at the question before and count no answers, and the seat hears
// nothing for a third of its ack window, ten minutes.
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
	// answer of its to this case comes after its answer to the seat. One that found out
	// first, as it does ten seconds after the cut, dropped the read or refused it, and
	// answers neither: a weaker go, and the seat owes its mail there too.
	const api = "$JS.API.CONSUMER."
	asked, err := conns[0].SubscribeSync(api + "INFO." + stream + "." + lane)
	if err != nil {
		t.Fatalf("listen for the seat's question: %v", err)
	}
	endTurn()
	if _, err = asked.NextMsg(5 * firstQuestion); err == nil {
		_, err = conns[0].Request(api+"INFO."+stream+"."+lane, nil, 5*firstQuestion)
	}
	if err != nil {
		t.Logf("the member cut off found out it leads no more before it answered the seat: %v", err)
	}
	c.Heal(t, 0)
	select {
	case <-got:
	case <-time.After(time.Minute): //fixedwait:liveness
		t.Fatal("the message did not run within a minute of the link's return: the loop still waits for " +
			"the answer to a read its old leader dropped")
	}
}

// A SEAT WHOSE READ, OR ITS ANSWER, IS LOST WITH A LINK HEARS THE NEXT MESSAGE, though the
// lane's leader stays up and goes on leading: no lead moved and the node's own connection
// stood, so only what that leader holds shows it. Every seat of a node whose lane is led
// across the link goes deaf with it.
//
// A lead that moved meanwhile is another case's, so such a go proves nothing here and is
// made again.
//
// Mutation: never count the answers that name no pull, and the seat hears nothing for a
// third of its ack window, ten minutes.
func TestASeatHearsItsMailAfterALinkBreaksWithItsRead(t *testing.T) {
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
	const leader, goes = 1, 3
	nc, err := c.Servers[leader].Conn()
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	t.Cleanup(nc.Close)
	lead := func(stream, lane string) (name string, since time.Time) {
		api, err := jetstream.New(nc)
		if err != nil {
			t.Fatalf("jetstream: %v", err)
		}
		retry(t, "the lane's leader to answer", func() error {
			ask, cancel := context.WithTimeout(t.Context(), jsprovision.AskTerm(true))
			defer cancel()
			consumer, err := api.Consumer(ask, stream, lane)
			if err != nil {
				return err
			}
			cluster := consumer.CachedInfo().Cluster
			if cluster == nil || cluster.LeaderSince == nil {
				return errors.New("it names no election")
			}
			name, since = cluster.Leader, *cluster.LeaderSince
			return nil
		})
		return name, since
	}
	hears := func(from, to int, of func(stream, lane string) string) (leadStood bool) {
		stream, lane := ledBy(t, nc, topics.AgentInboxLane(topic), c.Configs[leader].ServerName)
		led, elected := lead(stream, lane)
		what := of(stream, lane)
		lost := c.Lose(t, from, to)
		retry(t, what+" to be on the wire", func() error {
			if !lost(what) {
				return errors.New("none has been sent yet")
			}
			return nil
		})
		c.Reconnect(t, 0, leader)
		retry(t, "publish the next message", func() error {
			pubCtx, cancel := context.WithTimeout(t.Context(), jsprovision.AskTerm(true))
			defer cancel()
			return q.Publish(pubCtx, topic, events.New(handedBack{N: 1}, events.TraceContext{}))
		})
		select {
		case <-got:
		case <-time.After(time.Minute): //fixedwait:liveness
			t.Fatalf("the message did not run within a minute of the link's return, with %q lost on it", what)
		}
		ledNow, electedNow := lead(stream, lane)
		return ledNow == led && electedNow.Equal(elected)
	}
	for _, way := range []struct {
		from, to int
		lost     func(stream, lane string) string
	}{
		{0, leader, func(stream, lane string) string { return "$JS.API.CONSUMER.MSG.NEXT." + stream + "." + lane }},
		{leader, 0, func(string, string) string { return "No Messages" }},
	} {
		for n := 1; !hears(way.from, way.to, way.lost); n++ {
			if n == goes {
				t.Fatalf("the lane's lead moved in each of %d goes, so none showed a lead that stayed", goes)
			}
		}
	}
}

// MAIL A NODE HANDS BACK COMES BACK THOUGH A LINK BREAKS WITH THE HAND-BACK, or with the
// read it waits for, minutes ahead of the ack window.
//
// A failed message's return is sent on the broker's word that no mail waits, so two reads
// come before it: a poll, which runs out, and one of what waits now. Broken after the
// first, the link takes the second with it, and the return stays owed until that read is
// found lost and sent again. Broken after both, it takes the return, which is repeated
// while it waits, or once a read finds the broker without it.
//
// Mutations: send no lost read again, or repeat no hand-back, and the message waits out
// its ack window, half an hour, or a third of it.
func TestFailedMailComesBackAfterALinkBreaksWithItsReturn(t *testing.T) {
	for name, through := range map[string]int{"with the read the return waits for": 1, "with the return": 2} {
		t.Run(name, func(t *testing.T) { comesBackAfterItsReturn(t, through) })
	}
}

// comesBackAfterItsReturn breaks the link once through of the seat's reads after the
// failed turn have passed.
func comesBackAfterItsReturn(t *testing.T, through int) {
	c := StartPartitionableCluster(t, 3, js.Config{})
	q, ctx := c.Client(t, 0), t.Context()
	seat := uuid.New() // Only a seat's own inbox has one reader.
	topic, group := topics.AgentInbox(seat), topics.AgentInboxGroup(seat)
	running, end, again := make(chan struct{}), make(chan struct{}), make(chan struct{}, 8)
	first := true
	if err := q.SubscribeBatch(ctx, topic, group, func(context.Context, []*events.Event) queue.Result {
		if first {
			first = false
			close(running)
			<-end
			return queue.Nak(errors.New("the first turn fails"))
		}
		again <- struct{}{}
		return queue.Ack()
	}, nil, nil); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	endTurn := sync.OnceFunc(func() { close(end) })
	t.Cleanup(endTurn)
	const leader = 1
	nc, err := c.Servers[leader].Conn()
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	t.Cleanup(nc.Close)
	stream, inbox := ledBy(t, nc, topic, c.Configs[leader].ServerName)
	if err := q.Publish(ctx, topic, events.New(handedBack{N: 1}, events.TraceContext{})); err != nil {
		t.Fatalf("publish: %v", err)
	}
	<-running
	next := "$JS.API.CONSUMER.MSG.NEXT." + stream + "." + inbox
	reads, err := nc.SubscribeSync(next)
	if err != nil {
		t.Fatalf("listen for the seat's reads: %v", err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	endTurn()
	for n := range through {
		if _, err := reads.NextMsg(time.Minute); err != nil {
			t.Fatalf("read %d of the seat after the failed turn: %v", n+1, err)
		}
	}
	gone := next
	if through > 1 {
		gone = "-NAK {"
	}
	lost := c.Lose(t, 0, leader)
	retry(t, gone+" to be on the wire", func() error {
		if !lost(gone) {
			return errors.New("none has been sent yet")
		}
		return nil
	})
	c.Reconnect(t, 0, leader)
	select {
	case <-again:
	case <-time.After(time.Minute): //fixedwait:liveness
		t.Fatal("the message was not back within a minute of the link's return: the broker still holds it as this node's")
	}
}

// MAIL LOST ON ITS FIRST WAY TO A NODE COMES BACK, minutes ahead of its ack window, on the
// seat's inbox as on its lane: the broker counts it as the node's before it writes it to
// the link, and the link breaks with it. The other of the two is led at the seat's own
// member, so its reads are answered throughout.
//
// Mutation: look for nothing, and the message waits out its ack window, half an hour.
func TestMailLostOnItsFirstWayComesBackAfterALinkBreaks(t *testing.T) {
	for name, priority := range map[string]bool{"on the inbox": false, "on the lane": true} {
		t.Run(name, func(t *testing.T) { comesBackAfterItsFirstWay(t, priority) })
	}
}

func comesBackAfterItsFirstWay(t *testing.T, priority bool) {
	c := StartPartitionableCluster(t, 3, js.Config{})
	q, ctx := c.Client(t, 0), t.Context()
	seat := uuid.New() // Only a seat's own inbox carries a lane, and has one reader.
	topic, group := topics.AgentInbox(seat), topics.AgentInboxGroup(seat)
	running, end, got := make(chan struct{}), make(chan struct{}), make(chan struct{}, 8)
	first := true
	if err := q.SubscribeBatch(ctx, topic, group, func(context.Context, []*events.Event) queue.Result {
		if first {
			first = false
			close(running)
			<-end
			return queue.Ack()
		}
		got <- struct{}{}
		return queue.Ack()
	}, nil, nil); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	endTurn := sync.OnceFunc(func() { close(end) })
	t.Cleanup(endTurn)
	const leader = 1
	nc, err := c.Servers[leader].Conn()
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	t.Cleanup(nc.Close)

	// THE MESSAGE WAITS BEHIND A TURN until the link loses what its leader sends, so the
	// read that is given it is the first one after.
	if err := q.Publish(ctx, topic, events.New(handedBack{N: 1}, events.TraceContext{})); err != nil {
		t.Fatalf("publish the first message: %v", err)
	}
	<-running
	away, near := topic, topics.AgentInboxLane(topic)
	mail := events.New(handedBack{N: 2}, events.TraceContext{})
	if priority {
		away, near = near, away
		mail.Payload = map[string]any{queue.PriorityField: true}
	}
	ledBy(t, nc, near, c.Configs[0].ServerName)
	stream, consumer := ledBy(t, nc, away, c.Configs[leader].ServerName)
	if err := q.Publish(ctx, topic, mail); err != nil {
		t.Fatalf("publish the second message: %v", err)
	}
	lost := c.Lose(t, leader, 0)
	endTurn()
	retry(t, "the message to be lost on its way", func() error {
		if !lost("$JS.ACK." + stream + "." + consumer + ".1.") {
			return errors.New("the leader has given it to no read yet")
		}
		return nil
	})
	c.Reconnect(t, 0, leader)
	select {
	case <-got:
	case <-time.After(time.Minute): //fixedwait:liveness
		t.Fatal("the message had not run within a minute of the link's return: the broker still holds it as this node's")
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
