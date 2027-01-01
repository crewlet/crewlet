package jetstreamtest

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/events"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// A LOOK AT WAITING MAIL LEAVES EVERY COPY AS THE OTHERS. Mail that its seat is done with goes from all of
// them, though somebody looked at it a moment before. A consumer that looks counts as one that wants the
// mail, so nothing is removed until it is gone; and one that only the leader has then takes it off the
// leader's copy alone. That copy is short from there on, for as long as any older letter waits before it, and
// the member hands over its lead for it.
//
// Mutation: look through a consumer the leader makes for itself, there for a quarter of a second after.
func TestALookAtWaitingMailLeavesEveryCopyAlike(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := StartCluster(t, 3, js.Config{SyncAlways: true, Replicas: 3})
	_, api := memberAPI(t, c, 0)
	sender := c.Client(t, 0)
	const asleep, awake, group, mail = "seat.asleep", "seat.awake", "grp", 4
	for _, topic := range []string{asleep, awake} {
		if _, err := sender.EnsureSubscription(ctx, topic, group); err != nil {
			t.Fatalf("make the mailbox of %s: %v", topic, err)
		}
	}
	if err := sender.Publish(ctx, asleep, &events.Event{Type: "waits"}); err != nil {
		t.Fatalf("send the older letter: %v", err)
	}
	stream, err := api.StreamNameBySubject(ctx, awake)
	if err != nil {
		t.Fatalf("find the stream of %s: %v", awake, err)
	}
	// copies is what each member's own copy holds.
	copies := func() (held []shortcopy.Copy) {
		stores, err := c.Servers[0].Stores(ctx)
		if err != nil {
			return nil
		}
		for _, member := range stores {
			if is, has := member.Copies[stream]; has {
				held = append(held, is)
			}
		}
		return held
	}
	alike := func(as func(shortcopy.Copy) bool) func() bool {
		return func() bool {
			held := copies()
			return len(held) == len(c.Servers) && !slices.ContainsFunc(held, func(is shortcopy.Copy) bool { return !as(is) })
		}
	}
	eventually(t, time.Minute, "every member to hold the older letter", alike(func(is shortcopy.Copy) bool { return is.Last == 1 }))
	older := copies()[0].Bytes
	if older == 0 {
		t.Fatal("premise: the older letter takes no room")
	}
	seat := onlyReaderOf(t, api, stream, awake)
	for looks := range c.Servers {
		client := c.Client(t, looks)
		for range mail {
			if err := client.Publish(ctx, awake, &events.Event{Type: "mail"}); err != nil {
				t.Fatalf("send mail: %v", err)
			}
		}
		batch, err := seat.Fetch(mail, jetstream.FetchMaxWait(time.Minute))
		if err != nil {
			t.Fatalf("take the mail: %v", err)
		}
		var taken []jetstream.Msg
		for msg := range batch.Messages() {
			taken = append(taken, msg)
		}
		if len(taken) != mail {
			t.Fatalf("premise: the seat took %d letters, want %d (%v)", len(taken), mail, batch.Error())
		}
		if seen, err := client.Backlog(ctx, awake, group, 64); err != nil || len(seen) != mail {
			t.Fatalf("the look through member %d = %d letters, %v; want %d", looks, len(seen), err, mail)
		}
		for _, msg := range taken {
			if err := msg.DoubleAck(ctx); err != nil {
				t.Fatalf("acknowledge a letter: %v", err)
			}
		}
		last := uint64(1 + mail*(looks+1))
		eventually(t, 20*time.Second, fmt.Sprintf("every copy to hold the older letter alone, %d bytes, after a look through member %d", older, looks),
			alike(func(is shortcopy.Copy) bool { return is.Last == last && is.Bytes == older }))
	}
}

// onlyReaderOf is the one consumer of stream that reads subject.
func onlyReaderOf(t *testing.T, api jetstream.JetStream, stream, subject string) jetstream.Consumer {
	t.Helper()
	of, err := api.Stream(t.Context(), stream)
	if err != nil {
		t.Fatalf("open %s: %v", stream, err)
	}
	var found []string
	listed := of.ListConsumers(t.Context())
	for info := range listed.Info() {
		if info.Config.FilterSubject == subject {
			found = append(found, info.Name)
		}
	}
	if err := listed.Err(); err != nil || len(found) != 1 {
		t.Fatalf("the readers of %s are %q, %v; want one", subject, found, err)
	}
	reader, err := of.Consumer(t.Context(), found[0])
	if err != nil {
		t.Fatalf("open the reader of %s: %v", subject, err)
	}
	return reader
}

// MAIL THAT WAS ACCEPTED IS SHOWN though one member's copy stands still, through whichever member it is
// looked for, and through a leaf: that copy lacks it, and knows of nothing that it lacks. The leader answers
// for the mail, and is one that writes.
//
// Mutation: look through a consumer, which the broker puts on any copy, the one that stands still among them.
func TestAcceptedMailIsShownThoughACopyStandsStill(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := startCluster(t, 3, js.Config{SyncAlways: true, Replicas: 3}, true)
	const still, topic, filler, group = 1, "seat.waits", "seat.filler", "grp"
	conn, api := memberAPI(t, c, 0)
	clients := make([]*js.Queue, len(c.Servers))
	for i := range clients {
		clients[i] = c.Client(t, i)
	}
	clients = append(clients, leafOf(t, c))
	if _, err := clients[0].EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("make the mailbox: %v", err)
	}
	send := func(what string) {
		t.Helper()
		if err := clients[0].Publish(ctx, topic, &events.Event{Type: what}); err != nil {
			t.Fatalf("send %s: %v", what, err)
		}
	}
	send("before")
	stream, err := api.StreamNameBySubject(ctx, topic)
	if err != nil {
		t.Fatalf("find the stream of %s: %v", topic, err)
	}
	stopAsItLeads(t, c, clients[still], still, conn, api, stream, filler)
	send("after")
	for i, q := range clients {
		// ENOUGH THAT A CONSUMER WOULD LAND ON THE COPY THAT STANDS STILL.
		for range 10 {
			look, cancel := context.WithTimeout(ctx, 20*time.Second)
			mail, err := q.Backlog(look, topic, group, 16)
			cancel()
			var shown []string
			for _, ev := range mail {
				shown = append(shown, ev.Type)
			}
			if want := []string{"before", "after"}; err != nil || !slices.Equal(shown, want) {
				t.Fatalf("the mail through client %d, the leaf's the last, is %q, %v; want %q", i, shown, err, want)
			}
		}
	}
}

// leafOf is the client of a leaf that joined c, a cluster with leaf listeners.
func leafOf(t *testing.T, c *Cluster) *js.Queue {
	t.Helper()
	leaf, err := js.StartServer(t.Context(), js.Config{ServerName: "leaf", LeafURLs: c.LeafURLs(),
		Replicas: len(c.Servers), FleetAuth: fleetAuth()})
	if err != nil {
		t.Fatalf("start a leaf of the cluster: %v", err)
	}
	t.Cleanup(leaf.Shutdown)
	q, err := leaf.Client(t.Context())
	if err != nil {
		t.Fatalf("a client of the leaf: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	return q
}
