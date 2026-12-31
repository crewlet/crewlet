package jetstream

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats-server/v2/server"
	"golang.org/x/sync/errgroup"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// HOW MANY AGENTS A COMPANY HAS IS NOT THE BROKER'S TO DECIDE: each has three consumers on one
// stream, two of them its mailbox's (the inbox and its lane), and the embedded broker holds that
// stream to no number of them.
//
// Mutation: leave the limit to nats-server, and the agent past half of it has no mailbox.
func TestAnEmbeddedBrokerHoldsTheMailboxesOfAnyCompany(t *testing.T) {
	t.Parallel()
	q := openForTest(t, Config{})
	var hires errgroup.Group
	hires.SetLimit(16)
	for range server.JSDefaultMaxConsumersPerStream/2 + 1 {
		hires.Go(func() error {
			seat := uuid.New()
			_, err := q.EnsureSubscription(t.Context(), topics.AgentInbox(seat), topics.AgentInboxGroup(seat))
			return err
		})
	}
	if err := hires.Wait(); err != nil {
		t.Errorf("a company of %d agents: %v", server.JSDefaultMaxConsumersPerStream/2+1, err)
	}
}

// A SERVER THAT ALLOWS A STREAM TOO FEW CONSUMERS IS NAMED WHERE IT REFUSES ONE, with the setting
// to change: at an agent's mailbox, and at a live feed or a state log's reader, without which a node
// does not start. The broker's own words name neither the stream nor the setting, which is a default
// nobody there set.
//
// Mutation: hand on the broker's words alone at any of them, and nothing says what to change.
func TestAServersConsumerLimitIsNamedWhereItRefusesOne(t *testing.T) {
	t.Parallel()
	srv := externaltest.Start(t, queue.MaxPayloadBytes, func(o *server.Options) {
		o.JetStreamLimits.DefaultMaxConsumers = 1
	})
	q, err := Open(t.Context(), Config{URL: srv.URL(), Token: externaltest.Token})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	seat := uuid.New()
	feed := func() error {
		_, err := q.SubscribeStream(t.Context(), "crewlet.events.>", func(context.Context, string, *events.Event) {})
		return err
	}
	if err := feed(); err != nil {
		t.Fatalf("the one feed the server allows: %v", err)
	}
	log := DomainStream{Name: "CREWLET_LIMITED_LOG", Subjects: []string{"limited.log.>"}, MaxBytes: 1 << 20, Duplicates: time.Minute}
	if err := q.EnsureDomainStream(t.Context(), log); err != nil {
		t.Fatal(err)
	}
	reader := func(node string) error {
		_, err := q.DomainConsumer(t.Context(), log.Name, node, 0)
		return err
	}
	if err := reader("node-a"); err != nil {
		t.Fatalf("the one reader the server allows: %v", err)
	}
	for stream, ask := range map[string]func() error{
		streamAgent: func() error {
			_, err := q.EnsureSubscription(t.Context(), topics.AgentInbox(seat), topics.AgentInboxGroup(seat))
			return err
		},
		streamEvents: feed,
		log.Name:     func() error { return reader("node-b") },
	} {
		err := ask()
		if err == nil {
			t.Fatalf("%s took a second consumer from a server that allows one", stream)
		}
		for _, want := range []string{stream, "limits { default_max_consumers: -1 }", "stream.url"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal on %s does not name %q: %v", stream, want, err)
			}
		}
		if !jsprovision.Refused(err) {
			t.Errorf("the refusal on %s does not wrap the broker's own answer: %v", stream, err)
		}
	}
}
