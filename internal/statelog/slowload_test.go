package statelog_test

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A RECORD THE BROKER LOADS SLOWER THAN THE APPLIER'S PULL STANDS ([statelog.FetchWait])
// REACHES THIS NODE'S ROWS: every pull was over before the broker looked at it, so the
// node's copy stood still for good. A write is answered once its own node has applied it.
//
// Mutation: never pull without an expiry (waitsInVain in internal/queue/jetstream), and the
// first write's row never arrives.
func TestARecordThatLoadsSlowerThanAPullIsApplied(t *testing.T) {
	t.Parallel()
	srv, q := interceptedQueue(t)
	n := newWiredNode(t, q, "node-a")
	jsapitest.SlowLoads(t, srv.NATS(), jsapitest.ConsumerNext(n.spec.Name), nil, nats.Token(externaltest.Token))
	n.start()
	for _, id := range []string{"a", "b"} {
		if _, err := n.write(t.Context(), statelog.Subject{Kind: "object", ID: id}, statelog.Position{}); err != nil {
			t.Fatalf("the write of %s never reached this node's rows: %v", id, err)
		}
	}
}
