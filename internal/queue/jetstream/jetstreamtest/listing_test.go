package jetstreamtest

import (
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"

	"github.com/crewlet/crewlet/internal/queue"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// THE MAILBOXES ARE LISTED WHILE A MEMBER IS AWAY. A live feed's consumer has one copy, so
// with the member it was put on away nobody is left to answer for it, and the metadata leader
// lists its own record of it. Taken for no answer, that failed every listing until the member
// was back: each other node warned at every pass, and a mailbox nobody had registered was not
// found.
//
// Mutation: take a consumer's name from its info alone in [jsapi.Meta.Consumers].
func TestTheMailboxesAreListedWhileAMemberIsAway(t *testing.T) {
	t.Parallel()
	const away = 2
	c := StartCluster(t, 3, js.Config{})
	q := c.Client(t, 0)
	mailbox := queue.Subscription{Topic: "listed.mail", Group: "reader"}
	if _, err := q.EnsureSubscription(t.Context(), mailbox.Topic, mailbox.Group); err != nil {
		t.Fatalf("make the mailbox: %v", err)
	}
	_, api := memberAPI(t, c, 0)
	events, err := api.StreamNameBySubject(t.Context(), topics.Event("listed"))
	if err != nil {
		t.Fatalf("find the events' stream: %v", err)
	}
	// The broker puts each feed on a member of its own choice.
	for placed := false; !placed; {
		feed, err := api.CreateConsumer(t.Context(), events, jetstream.ConsumerConfig{
			Name: "feed_" + nuid.Next(), AckPolicy: jetstream.AckNonePolicy, InactiveThreshold: time.Minute})
		if err != nil {
			t.Fatalf("open a feed: %v", err)
		}
		on := feed.CachedInfo().Cluster
		if len(on.Replicas) != 0 {
			t.Fatalf("the feed has %d copies beside its leader's, so this case stages nothing", len(on.Replicas))
		}
		placed = on.Leader == c.Configs[away].ServerName
	}
	c.StopMember(away)

	// Until the others know the member is away, a listing waits for its answer and fails.
	deadline := time.After(time.Minute)      //fixedwait:liveness
	again := time.NewTicker(time.Second / 2) //fixedwait:liveness
	defer again.Stop()
	for {
		got, err := q.ListSubscriptions(t.Context(), "listed.>")
		if err == nil {
			if !slices.Equal(got, []queue.Subscription{mailbox}) {
				t.Fatalf("listed %v, want %v", got, mailbox)
			}
			return
		}
		select {
		case <-again.C:
		case <-deadline:
			t.Fatalf("a minute after a member went away, the mailboxes can't be listed: %v", err)
		}
	}
}
