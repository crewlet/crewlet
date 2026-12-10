package engine

import (
	"testing"

	"github.com/crewlet/crewlet/internal/atlas/gather"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// A TURN'S ATLAS READ IS BOUNDED BY THE BROKER ITS COORDINATION STORE RUNS ON:
// the listings it waits on are asked at that broker's own ask term, so the
// read's sources and the systems block's deadline take the topology the
// store is built with (clusteredStream). A solo member's create can honestly
// take the solo budget, and a bound below it cuts a read within its contract.
//
// Mutation: hand the atlas a fixed topology, or give the block a deadline of
// another topology's, and a case is red.
func TestATurnsAtlasReadIsBoundedByItsCoordinationBroker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		boot *config.Bootstrap
		want jsprovision.Clustered
	}{
		{"a solo member", &config.Bootstrap{}, false},
		{"a clustered member", func() *config.Bootstrap {
			b := &config.Bootstrap{}
			b.Stream.Cluster.Name = "crewlet"
			return b
		}(), true},
		{"a node on an external broker", func() *config.Bootstrap {
			b := &config.Bootstrap{}
			b.Stream.Type = config.StreamNATS
			return b
		}(), true},
	} {
		e := &Engine{boot: tc.boot, backends: &Backends{}}
		if got := e.atlasRecords(t.Context()).Coordination; got != tc.want {
			t.Errorf("%s: the atlas reads its listings as clustered=%v, want %v", tc.name, got, tc.want)
		}
		if got, want := (atlasSystems{engine: e}).Deadline(), gather.ReadDeadline(tc.want); got != want {
			t.Errorf("%s: the systems block waits %s, want its read's deadline on that broker, %s",
				tc.name, got, want)
		}
	}
}
