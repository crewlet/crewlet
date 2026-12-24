package jetstreamtest

import (
	"slices"
	"testing"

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
	// THE LEADER, whose failure the writer meets: one write goes unanswered.
	failing := slices.IndexFunc(c.Servers, func(s *js.Server) bool { return s.LeadsStream(stream) })
	if failing < 0 {
		t.Fatalf("no member leads %s as it was just made", stream)
	}
	brokertest.StopWrites(t, api, c.Configs[failing].StoreDir, stream, stream+".a", func(err error) bool {
		return err != nil
	})
	got := c.Client(t, failing).StoppedWrites()
	if len(got) != 1 || got[0].Scope != stoppedwrites.Stream || got[0].Stream != stream || got[0].Copies != 3 {
		t.Errorf("the member no longer writes %+v, want its copy of %s, one of 3", got, stream)
	}
	// The first write after the failure waits for another leader.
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
