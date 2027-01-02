package jetstreamtest

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// A MEMBER THAT STOPS GIVES ITS MAILBOXES TO THE MEMBER WHOSE COPIES ARE WHOLE, never to the one that lost some of their letters and
// stands at the same entry of the log. Started again beside that one it would drop the letters too. The server picks either, so there
// are ten mailboxes, each with a reader that the stopping member leads as well.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead.
//
// Mutation: let the server choose.
func TestAStoppingMemberGivesItsMailboxesToAWholeCopy(t *testing.T) {
	const stops, short, whole, letters, lost = 0, 1, 2, 5, 2
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	conn, api := memberAPI(t, c, whole)
	var mailboxes []string
	for i := range 10 {
		name := fmt.Sprintf("MAIL_%d", i)
		made, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: name, Subjects: []string{name + ".>"}, Replicas: 3,
			Retention: jetstream.WorkQueuePolicy, MaxBytes: 120_000}) // Its blocks are the smallest there are, so each letter has one.
		if err != nil {
			t.Fatal(err)
		}
		if _, err = made.CreateConsumer(t.Context(), jetstream.ConsumerConfig{Durable: "reads", AckPolicy: jetstream.AckExplicitPolicy, Replicas: 3}); err != nil {
			t.Fatal(err)
		}
		for range letters {
			if _, err := api.Publish(t.Context(), name+".waits", make([]byte, 18_000), jetstream.WithRetryAttempts(50)); err != nil {
				t.Fatal(err)
			}
		}
		mailboxes = append(mailboxes, name)
	}
	stopEmptied(t, c, api, short, mailboxes...)
	for _, name := range mailboxes {
		brokertest.LoseBlock(t, c.Configs[short].StoreDir, name, lost)
	}
	forgetsItsStop(t, c.Configs[short].StoreDir)
	c.restartServer(t, short)
	asks := c.Client(t, stops)
	eventually(t, 2*time.Minute, "the copies that lost a letter to be found short", func() bool {
		got, err := asks.OthersLack(t.Context())
		return err == nil && !slices.ContainsFunc(mailboxes, func(name string) bool {
			return !slices.Contains(got.Lacking[name], c.Configs[short].ServerName)
		})
	})
	leadsAll := func() bool {
		all := true
		for _, name := range mailboxes {
			if !c.Servers[stops].LeadsStream(name) {
				askToLead(t, conn, name, c.Configs[stops].ServerName)
				all = false
			} else if !c.Servers[stops].LeadsConsumer(name, "reads") {
				askConsumerToMove(t, conn, name, "reads", c.Configs[stops].ServerName)
				all = false
			}
		}
		return all
	}
	eventually(t, time.Minute, "the member that stops to lead every mailbox and its reader", leadsAll)

	c.StopMember(stops)
	eventually(t, time.Minute, "every mailbox and its reader to be led again", func() bool {
		led := 0
		for _, name := range mailboxes {
			if c.Servers[short].LeadsStream(name) || c.Servers[short].LeadsConsumer(name, "reads") {
				t.Fatalf("%s is led by the member whose copy lost a letter", name)
			}
			if c.Servers[whole].LeadsStream(name) && c.Servers[whole].LeadsConsumer(name, "reads") {
				led++
			}
		}
		return led == len(mailboxes)
	})
	c.restartServer(t, stops)
	settle(t, c, api, stops, mailboxes...)
	for _, name := range mailboxes {
		if !brokertest.HasBlock(t, c.Configs[stops].StoreDir, name, lost) {
			t.Errorf("%s: the member that stopped dropped a letter as it came back", name)
		}
	}
}
