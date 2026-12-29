package jetstream

import (
	"context"
	"encoding/base64"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/linktest"
)

// A LOOK ACROSS A LINK THAT GOES DOWN IN ITS MIDDLE IS MADE AGAIN, and whoever asked for it hears
// nothing of that. The link is down until the member has let go of what nobody listens to, so
// the look has to begin again. That is found out in seconds: the largest message a link may carry
// takes it four minutes, and the look waits that long only while the member may be sending one.
//
// Mutations: in jsapi's word wait for the crossing whatever the leader answers; take a pass that was
// lost for the reading's end; keep what it brought for the next one.
func TestALookAcrossALinkThatDropsIsMadeAgain(t *testing.T) {
	t.Parallel()
	const topic, group, mail, each = "seat.across", "grp", 48, 64 << 10
	link := linktest.SharedEachWay(t, "", 1<<20)
	cfg := testTimings(Config{FleetAuth: testFleetAuth()})
	memberCfg := cfg
	memberCfg.ServerName = "member"
	memberCfg.LeafHost, memberCfg.LeafPort, memberCfg.LeafAdvertise = "127.0.0.1", AnyPort, link.Addr()
	memberCfg.StoreDir, memberCfg.StoreMaxBytes = brokertest.TempDir(t), brokertest.StoreMaxBytes
	member := startTestServer(t, memberCfg)
	link.To(fmt.Sprintf("127.0.0.1:%d", member.LeafPort()))
	leafCfg := cfg
	leafCfg.ServerName, leafCfg.LeafURLs = "leaf", []string{"nats-leaf://" + link.Addr()}
	leaf := startTestServer(t, leafCfg)

	near, err := member.Client(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	far, err := leaf.Client(t.Context())
	if err != nil {
		t.Fatalf("a leaf across a link did not reach the fleet: %v", err)
	}
	if _, err := near.EnsureSubscription(t.Context(), topic, group); err != nil {
		t.Fatal(err)
	}
	var want []string
	for i := range mail {
		want = append(want, fmt.Sprintf("mail-%02d", i))
		if err := near.Publish(t.Context(), topic, &events.Event{Type: want[i], Payload: map[string]any{
			"text": base64.StdEncoding.EncodeToString(incompressible(t, each*3/4))}}); err != nil {
			t.Fatal(err)
		}
	}
	stream, err := near.streamFor(t.Context(), topic)
	if err != nil {
		t.Fatal(err)
	}
	passes := func() int {
		n, err := member.PassesOver(stream)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	// PARTLY IS 40 OF 48: the member sends two megabytes before it hears that the reader took some, so
	// by then the look holds a part of the mail.
	partly, began := make(chan struct{}), link.Count(server.DEFAULT_GLOBAL_ACCOUNT, linktest.ToNode).Carried
	var once sync.Once
	link.Watch(func(c linktest.Crossing) {
		if c.Account == server.DEFAULT_GLOBAL_ACCOUNT && c.Way == linktest.ToNode && c.Count.Carried > began+40*each {
			once.Do(func() { close(partly) })
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	type look struct {
		mail []*events.Event
		err  error
	}
	looked := make(chan look, 1)
	go func() {
		mail, err := far.Backlog(ctx, topic, group, mail)
		looked <- look{mail, err}
	}()
	select {
	case <-partly:
	case got := <-looked:
		t.Fatalf("premise: the look ended with %d and %v before the link went down", len(got.mail), got.err)
	}
	if n := passes(); n != 1 {
		t.Fatalf("premise: the member reads for %d looks, want this one", n)
	}
	link.Cut(server.DEFAULT_GLOBAL_ACCOUNT)
	until(t, "the member to let go of the look", func() bool { return passes() == 0 })
	link.Mend(server.DEFAULT_GLOBAL_ACCOUNT)

	got := <-looked
	var held []string
	for _, ev := range got.mail {
		held = append(held, ev.Type)
	}
	if got.err != nil || !slices.Equal(held, want) {
		t.Errorf("the look = %q, %v; want all of the mail, once", held, got.err)
	}
	until(t, "the member to let go of the second look", func() bool { return passes() == 0 })
}
