package jetstreamtest

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// ONE MEMBER'S COPY THAT IS NO LONGER WRITTEN IS THAT MEMBER'S ALONE: it says so, of a
// stream with three copies, the others say nothing, and the stream goes on without it.
//
// Mutation: count the copies of no stream.
func TestAMembersCopyNoLongerWrittenIsItsOwn(t *testing.T) {
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	const stream = "COPIED"
	_, api := memberAPI(t, c, 0)
	if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: stream, Subjects: []string{stream + ".>"},
		Replicas: 3, MaxBytes: 64 << 20}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	// THE LEADER, whose word is what tells: a write that meets its closed files goes
	// unanswered, but none does where its own snapshot meets them first.
	failing := slices.IndexFunc(c.Servers, func(s *js.Server) bool { return s.LeadsStream(stream) })
	if failing < 0 {
		t.Fatalf("no member leads %s as it was just made", stream)
	}
	broker := c.Client(t, failing)
	mend := brokertest.Unopenable(t, c.Configs[failing].StoreDir, stream)
	eventually(t, time.Minute, "the member saying that it no longer writes a copy", func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		_, _ = api.Publish(ctx, stream+".a", make([]byte, 512<<10)) // A new file is due every few MiB.
		return len(broker.StoppedWrites()) > 0
	})
	mend()
	got := broker.StoppedWrites()
	if len(got) != 1 || got[0].Scope != stoppedwrites.Stream || got[0].Stream != stream || got[0].Copies != 3 {
		t.Errorf("the member no longer writes %+v, want its copy of %s, one of 3", got, stream)
	}
	// Two copies are a majority: the stream goes on under another leader.
	if _, err := api.Publish(t.Context(), stream+".a", nil, jetstream.WithRetryAttempts(50)); err != nil {
		t.Errorf("a write with two copies written: %v", err)
	}
	for i := range c.Servers {
		if i == failing {
			continue
		}
		if got := c.Client(t, i).StoppedWrites(); len(got) != 0 {
			t.Errorf("member %d no longer writes %+v, want nothing", i, got)
		}
	}
}
