package jetstreamtest

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/queue"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A NODE OPENS STREAMS THAT HAVE NO LEADER: two members of five are down, and with them two of the
// three copies of every stream it opens. None of them takes a write until one is back, but what each
// is set to the member left can say, and opening one asks no more. Waited for a leader, the first of
// them ended the start. A WHOLE NODE NEEDS MORE, a leader for what it reads and writes as it comes up.
//
// WHICH MAILBOXES EXIST is said then too, by names alone: of an agent that has one and one that has
// none, the second is named and nobody waits for the first one's leader.
//
// Mutation: in jsapi's settings take a leader's word alone, or in MissingSubscriptions list the infos.
func TestStreamsWithoutALeaderAreOpened(t *testing.T) {
	const prefix = "unled"
	logStream := worklet.Domain{}.Stream().Name
	c := StartCluster(t, 5, js.Config{SyncAlways: true, Replicas: 3})
	// THE METADATA GROUP'S LEADER STAYS UP throughout, so that no step waits for an election of it.
	left, others := metaLeader(t, c)
	keepers, away := others[:2], others[2:]
	// MADE WHILE THREE ARE UP, so those three keep every copy. A leader that doesn't know yet that
	// the others are gone places copies on them too.
	for _, i := range away {
		c.StopMember(i)
	}
	until(t, "the leader knows the other two to be gone", func() bool {
		seen, err := c.Servers[left].MetaGroup()
		gone := 0
		for _, peer := range seen.Peers {
			if peer.Offline {
				gone++
			}
		}
		return err == nil && gone == len(away)
	})
	made, never := mailbox(), mailbox()
	if _, err := start(t, "a member", c.Servers[left], c.Configs[left], prefix).
		EnsureSubscription(t.Context(), made.Topic, made.Group); err != nil {
		t.Fatalf("make an agent's mailbox: %v", err)
	}
	for _, i := range away {
		c.restartServer(t, i)
	}
	until(t, "the two that are back have caught up with the metadata group", func() bool {
		seen, err := c.Servers[left].MetaGroup()
		return err == nil && !slices.ContainsFunc(seen.Peers, func(peer js.MetaPeer) bool { return !peer.Current || peer.Offline })
	})
	for _, i := range keepers {
		c.StopMember(i)
	}
	opened := []string{"CREWLET_EVENTS", "CREWLET_AGENT", logStream, "KV_" + prefix + "_leases",
		"KV_" + prefix + "_duties", "KV_" + prefix + "_claims", natsobj.Stream}
	until(t, "nothing a start opens has a leader", func() bool {
		_, unled, err := c.Servers[left].Held()
		return err == nil && !slices.ContainsFunc(opened, func(name string) bool { return !slices.Contains(unled, name) })
	})

	for who, member := range map[string]int{"the member that is left": left, "one that keeps none of them": away[0]} {
		began := time.Now()
		q := start(t, who, c.Servers[member], c.Configs[member], prefix)
		t.Logf("%s started in %v", who, time.Since(began)) //fixedwait:measure what a start costs then
		missing, err := q.MissingSubscriptions(t.Context(), []queue.Subscription{made, never})
		if err != nil || !slices.Equal(missing, []queue.Subscription{never}) {
			t.Errorf("%s: the missing mailboxes are %v, %v; want %v alone", who, missing, err, never)
		}
		// WHERE A LOG STANDS. A node's reader of it has a leader of its own, which that takes too.
		log, err := q.DomainLog(t.Context(), logStream)
		if err != nil {
			t.Fatalf("%s: open a state log: %v", who, err)
		}
		if at, err := log.AnyStats(t.Context()); err != nil || at.CreatedAt.IsZero() {
			t.Errorf("%s: a state log stands at %+v, %v; want a member's word for it", who, at, err)
		}
		stop, err := q.SubscribeStream(t.Context(), topics.EventsPrefix+">",
			func(context.Context, string, *events.Event) {})
		if err != nil {
			t.Fatalf("%s: a feed of the events: %v", who, err)
		}
		if err := stop(t.Context()); err != nil {
			t.Errorf("%s: end the feed: %v", who, err)
		}
	}
}

// mailbox is the pair of a new agent's inbox.
func mailbox() queue.Subscription {
	id := uuid.New()
	return queue.Subscription{Topic: topics.AgentInbox(id), Group: topics.AgentInboxGroup(id)}
}

// metaLeader is the member that leads the metadata group, and the others.
func metaLeader(t *testing.T, c *Cluster) (leader int, others []int) {
	t.Helper()
	group, err := c.Servers[0].MetaGroup()
	if err != nil {
		t.Fatal(err)
	}
	leader = -1
	for i, cfg := range c.Configs {
		if cfg.ServerName == group.Leader {
			leader = i
			continue
		}
		others = append(others, i)
	}
	if leader < 0 {
		t.Fatalf("premise: the metadata group's leader is %q, none of the %d", group.Leader, len(c.Configs))
	}
	return leader, others
}

// until waits for a premise of a case, which premise says.
func until(t *testing.T, premise string, holds func() bool) {
	t.Helper()
	for range 600 {
		if holds() {
			return
		}
		time.Sleep(100 * time.Millisecond) //fixedwait:liveness
	}
	t.Fatalf("premise: not true in 600 looks, a tenth of a second apart, that %s", premise)
}
