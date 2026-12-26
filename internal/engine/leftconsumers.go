package engine

import (
	"context"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsapi"
)

// leftConsumersBound is how long a start waits to learn what its node's earlier processes left on
// the broker. The metadata leader answers from memory, in milliseconds; where nobody does for five
// seconds there is none, and the start goes on to steps that wait for one within bounds of their own.
const leftConsumersBound = 5 * time.Second

// clearLeftConsumers has the broker remove the consumers this node's earlier processes made for
// themselves alone and never gave up, as one that was killed cannot ([jsapi.ClearLeft]). BEFORE THIS
// PROCESS MAKES A LASTING ONE, so a node that fails at any later step of its start leaves no more
// behind than the start before it did.
//
// NEVER THOSE OF THE PROCESS HOLDING THE NODE'S PRESENCE, which is the node until that lapses: a
// second server given this node's id would otherwise deafen the one at work each time it starts.
// Nor is any of it a reason not to start: the broker reaps what is left, and the next start looks
// again.
func clearLeftConsumers(ctx context.Context, leases coord.Backend, js natsjs.JetStream, node string) {
	ctx, cancel := context.WithTimeout(ctx, leftConsumersBound)
	defer cancel()
	removed := 0
	present, err := coord.Holder(ctx, leases, coord.NodeResource(node))
	if err == nil {
		removed, err = jsapi.ClearLeft(ctx, js, present)
	}
	if err != nil {
		log.InfoContext(ctx, "left_consumers_unread", "node", node, "removed", removed, "error", err.Error(),
			"detail", "the broker did not say what this node's earlier processes left on its streams; it reaps "+
				"that itself, and the node's next start asks again")
		return
	}
	if removed > 0 {
		log.InfoContext(ctx, "left_consumers_removed", "node", node, "removed", removed,
			"detail", "an earlier process of this node ended without giving up the consumers it read the "+
				"broker's streams through; the broker was asked to remove them")
	}
}
