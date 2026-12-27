//go:build race

package walled

import (
	"context"
	"net"
	"sync"
	"testing"
)

func init() {
	does["race"] = func(ctx context.Context, ch *Channel, _ *net.TCPConn) {
		n := 0
		var both sync.WaitGroup
		for range 2 {
			both.Go(func() { n++ })
		}
		both.Wait()
		_ = ch.Send(ctx, note{Count: n})
	}
}

// A DATA RACE BEHIND THE WALLS FAILS ITS CASE, or this suite would find those of one side alone.
func TestARaceBehindTheWallsIsSeen(t *testing.T) {
	p, err := here.start(t.Context(), Command{Name: "many", Memory: 256 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	if err := doing(t, p, "race", nil).Receive(t.Context(), &note{}); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil || !raced(p) {
		t.Errorf("a process with a race in it ended with %v (%v) and said %q", p.Err(), err, p.said.String())
	}
}
