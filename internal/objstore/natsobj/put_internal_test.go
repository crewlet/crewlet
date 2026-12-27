package natsobj

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsapi"
)

// A PUT THAT HAS RETURNED HOLDS NOTHING OF THE LINK'S WINDOW: it returns once
// it counts none of its messages out, so an answered message's bytes are back
// before it is counted. The put's own lock holds the count here, and the window
// must let the next transfer out meanwhile.
//
// Mutation: count the message out before its bytes are given back, and the next
// transfer waits for the count.
func TestAPutCountsAMessageOutOnlyOnceItsBytesAreBack(t *testing.T) {
	t.Parallel()
	msg := &nats.Msg{Data: []byte("held")}
	b := &Backend{across: true}
	take := b.pieceTake(len(msg.Data))
	window, err := jsapi.NewWindow(take)
	if err != nil {
		t.Fatal(err)
	}
	b.window = window
	if err := window.Take(t.Context(), take); err != nil {
		t.Fatal(err)
	}
	p := &put{b: b, out: 1, changed: make(chan struct{})}

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	settled := make(chan struct{})
	p.mu.Lock()
	go func() {
		defer close(settled)
		p.settle(msg)
	}()
	err = window.Take(ctx, take)
	p.mu.Unlock()
	<-settled
	if err != nil {
		t.Fatalf("the next transfer, behind an answered message its put had yet to count out: %v; "+
			"want it let out", err)
	}
	if p.out != 0 {
		t.Errorf("an answered message settled, the put counts %d out, want none", p.out)
	}
}
