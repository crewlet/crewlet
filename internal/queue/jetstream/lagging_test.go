package jetstream

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/linktest"
	"github.com/crewlet/crewlet/internal/queue/queuetest"
)

// leafLag is how late a lagging leaf link delivers every chunk, each way: half
// a second, so a round trip to the member costs a second (sized against
// #1204's red-first runs). The lag is set only once the client is up
// (awaitLeafReady), so the link still forms; at 700 ms the consumer's own
// creation did not finish.
const leafLag = 500 * time.Millisecond

// The leaf's queue windows through a link that lags leafLag. A fetch keeps
// testTimings' poll: an answer that crosses back after it ends reaches the next.
const (
	// lagNakDelay spaces each redelivery flat, a round trip after the failure
	// lands, so a wait bounded at three seconds from its start cuts the
	// redelivery case every run.
	lagNakDelay = 2 * leafLag
	// lagAckWait is ten round trips: a handout's ack takes about three
	// seconds to reach the member here, past testTimings' two, which would
	// redeliver an event its handler still held.
	lagAckWait = 20 * leafLag
)

// A WAIT THAT KEEPS RECEIVING IS NEVER CUT, through a leaf whose link lags as
// a loaded broker does: the cases pass with every request answered a second
// late, round trip, for as long as their deliveries keep coming.
// queuetest.RunLagged says which cases and why only those.
//
// Mutation: bound queuetest's journal waits at three seconds from their start,
// and both cases fail here.
func TestCasesThroughALaggingLeaf(t *testing.T) {
	t.Parallel()
	queuetest.RunLagged(t, func(t *testing.T, opts ...queue.Option) queue.EventQueue {
		return openLaggingLeafForTest(t, Config{}, opts...)
	}, capabilitiesFor(func(t *testing.T, cfg Config) *Queue { return openLaggingLeafForTest(t, cfg) }))
}

// openLaggingLeafForTest is openLeafForTest whose leaf link lags leafLag each
// way once its client is up, with the leaf queue's windows sized to that lag
// wherever cfg leaves them unset.
func openLaggingLeafForTest(t *testing.T, cfg Config, opts ...queue.Option) *Queue {
	t.Helper()
	if cfg.NakDelay == 0 && cfg.NakCeiling == 0 {
		cfg.NakDelay, cfg.NakCeiling = lagNakDelay, lagNakDelay
	}
	if cfg.AckWait == 0 {
		cfg.AckWait = lagAckWait
	}
	var link *linktest.Link
	q := openLeafAcross(t, cfg, func(member string) string {
		link = linktest.Lagging(t, member)
		return link.Addr()
	}, opts...)
	link.Lag(leafLag)
	return q
}
