package jetstreamtest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/queue"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
)

// AN ASK SAID TO BE SERVED BY NOBODY WAS HANDED TO NOBODY, between two members and across a leaf's
// link either way. A server hears of a subscription made on another a moment late, so an ask in
// between is refused though somebody serves it by then: whoever does must not have had that one,
// since its asker says that nothing was done and asks again. One that was handed over and isn't
// answered is silence, however far away it was lost.
//
// Mutation: answer [queue.ErrNobodyServes] for an ask whose time ran out, or nothing for one the
// broker had nobody for.
func TestAnAskNobodyServesWasHandedToNobody(t *testing.T) {
	c := startCluster(t, 3, js.Config{}, true)
	leaf, err := js.StartServer(t.Context(), js.Config{ServerName: "leaf", LeafURLs: c.LeafURLs(),
		Replicas: 3, FleetAuth: fleetAuth()})
	if err != nil {
		t.Fatalf("start a leaf of the cluster: %v", err)
	}
	t.Cleanup(leaf.Shutdown)
	onLeaf, err := leaf.Client(t.Context())
	if err != nil {
		t.Fatalf("a client of the leaf: %v", err)
	}
	t.Cleanup(func() { _ = onLeaf.Stop(context.WithoutCancel(t.Context())) })
	const rounds = 50
	for name, between := range map[string]struct{ serves, asks *js.Queue }{
		"one member to another": {c.Client(t, 0), c.Client(t, 1)},
		"a leaf to a member":    {c.Client(t, 0), onLeaf},
		"a member to a leaf":    {onLeaf, c.Client(t, 1)},
	} {
		for round := range rounds {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			subject := fmt.Sprintf("crewlet.test.unserved.%s.%d", strings.ReplaceAll(name, " ", "-"), round)
			if _, err := between.asks.Ask(ctx, subject, []byte("before"), 1); !errors.Is(err, queue.ErrNobodyServes) {
				t.Fatalf("%s: an ask before anybody serves answers %v, want %v", name, err, queue.ErrNobodyServes)
			}
			heard := make(chan string, 1000)
			stop, err := between.serves.Serve(ctx, subject, 1, func(_ context.Context, raw []byte) ([]byte, error) {
				heard <- string(raw)
				if string(raw) == "silent" {
					return nil, errors.New("no answer to this one")
				}
				return raw, nil
			})
			if err != nil {
				t.Fatalf("%s: serve: %v", name, err)
			}
			// THE ONE THAT IS ANSWERED CAME LAST over the one way there is, so whatever went before it
			// was heard before it too.
			refused := map[string]bool{"before": true}
			for ask := 0; ; ask++ {
				body := fmt.Sprintf("ask %d", ask)
				replies, err := between.asks.Ask(ctx, subject, []byte(body), 1)
				if err == nil && len(replies) == 1 {
					break
				}
				if !errors.Is(err, queue.ErrNobodyServes) {
					t.Fatalf("%s: ask %d = (%d replies, %v)", name, ask, len(replies), err)
				}
				refused[body] = true
			}
			for len(heard) > 0 {
				if got := <-heard; refused[got] {
					t.Errorf("%s: %q was said to be served by nobody, and somebody was handed it", name, got)
				}
			}
			silent, gone := context.WithCancel(ctx)
			go func() { <-heard; gone() }()
			if replies, err := between.asks.Ask(silent, subject, []byte("silent"), 1); err != nil || len(replies) > 0 {
				t.Errorf("%s: an ask that was handed over and not answered = (%d replies, %v), want neither", name,
					len(replies), err)
			}
			if err := stop(ctx); err != nil {
				t.Errorf("%s: withdraw: %v", name, err)
			}
			cancel()
		}
	}
}
