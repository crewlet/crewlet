package engine

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHETHER THE NODE A BOX IS ON WAS EVICTED, which ends the wait for it, is on the executor log, and the
// seat that waits may be on a node that holds none of its rows. That one asks a data node, whom the log
// has evicted and not of one node, so all it waits for are answered by one ask.
const (
	// evictionsAsk bounds the ask: two data nodes' whole attempts, so one that hangs leaves time for
	// the next, and a second beside them. What waits is looked at again, so the look waits no longer.
	evictionsAsk = 2*estate.EvictedAttempt + time.Second

	// evictionsStand is how long an answer stands, a failed one too: [sealedWaitFirst], the first wait of
	// a message, which so late an eviction barely lengthens. A box's holder looks each ten seconds, and
	// with no data node to answer spends one ask in that time on it, not one a look.
	evictionsStand = sealedWaitFirst
)

// evictionsHeard is what a data node last answered of whom the executor log has evicted.
type evictionsHeard struct {
	mu    sync.Mutex
	until time.Time
	nodes []string
}

// evictedKeeper reports whether node is evicted from the executor log: by this node's rows, or, where
// it holds none it can read, by a data node's. NOT KNOWN IS NO, which ends no wait.
func (e *Engine) evictedKeeper(ctx context.Context, node string) bool {
	evicted, read := e.evictedHere(ctx)
	if !read && e.router != nil {
		evicted = e.evictedElsewhere(ctx)
	}
	return slices.Contains(evicted, node)
}

// evictedElsewhere is whom the log has evicted by a data node's rows, nobody where none answers. Held for
// the ask, so whoever looks meanwhile has its answer.
func (e *Engine) evictedElsewhere(ctx context.Context) []string {
	h := &e.evictions
	h.mu.Lock()
	defer h.mu.Unlock()
	if time.Now().Before(h.until) {
		return h.nodes
	}
	asking, done := context.WithTimeout(ctx, evictionsAsk)
	defer done()
	nodes, err := e.router.ExecutorEvicted(asking)
	if err != nil && ctx.Err() != nil {
		return nil // The look is over, which says nothing for the next.
	}
	if err != nil {
		log.WarnContext(ctx, "executor_box_keeper_evictions_unread", "error", err.Error(), "detail",
			"no data node said whom the executor log has evicted, so a node whose box is waited for counts "+
				"as one that wasn't")
	}
	h.nodes, h.until = nodes, time.Now().Add(evictionsStand)
	return h.nodes
}

// evictedHere is whom the log has evicted as this node reads it ([logTombstones]), the last one first, and read false
// where that couldn't be read. One of whom nobody can tell it isn't among them: its box is waited for, as one that wasn't evicted.
func (e *Engine) evictedHere(ctx context.Context) (nodes []string, read bool) {
	on := logTombstones(ctx, e.backends.Store, executordomain.Domain{}, e.runningOf(executordomain.Domain{}), 0, nil)
	slices.SortFunc(on.Tombstones, func(a, b statelog.Tombstone) int {
		return cmp.Or(b.At.Compare(a.At), cmp.Compare(a.NodeID, b.NodeID))
	})
	for _, tomb := range on.Tombstones {
		nodes = append(nodes, tomb.NodeID)
	}
	return nodes, on.Read
}

// answersEvicted is that for a node that holds no rows ([estate.ExecutorHalf]). Rows that couldn't be read
// are a refusal, which another data node may do better than, never nobody. IN HALF THE ASKER'S TIME, as a
// question about seats is answered ([Engine.estateBackend]), so that a refusal still leaves some to ask that one.
func (e *Engine) answersEvicted(ctx context.Context) ([]string, error) {
	reading, cancel := halfOf(ctx)
	defer cancel()
	nodes, read := e.evictedHere(reading)
	if !read {
		return nil, &statelog.Refused{Code: statelog.RefuseStoreUnreadable, Level: statelog.ReadStale,
			Detail: "this node could not read whom the executor log has evicted"}
	}
	return nodes[:min(len(nodes), estate.MostEvicted)], nil
}
