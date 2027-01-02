package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// gateLostBudget bounds reading what the logs lost and only an evicted node's rows hold, for the eviction's answer alone. A QUARTER of
// [GateJudgeBudget], which it is part of: a log that takes longer is said as not read, and the eviction still has its time.
const gateLostBudget = GateJudgeBudget / 4

// goesWithNode is what one log's facts say of a node's eviction: what the log LOST and goes with the node, and what a reanchor on this node gives
// up afterwards of what the log holds. Unread is why neither is known.
type goesWithNode struct {
	Lost   []statelog.GoesToo
	Then   *statelog.ReanchorThen
	Unread error
}

// lostWithNode is, by domain, what goes with node once it's evicted, by the facts that a reanchor's answer reads beforehand
// ([statelog.ReanchorInputs.GoesWith]), of each log that takes evictions.
func (e *Engine) lostWithNode(ctx context.Context, node string) map[string]goesWithNode {
	var logs []*runningLog
	for _, running := range e.core.Load().log.running() {
		if running.domain.ClaimsIdentity() {
			logs = append(logs, running)
		}
	}
	by := time.Now().Add(gateLostBudget)
	if limit, limited := ctx.Deadline(); limited && limit.Before(by) {
		by = limit
	}
	ctx, cancel := context.WithDeadline(ctx, by)
	defer cancel()
	found := make([]goesWithNode, len(logs))
	var reads sync.WaitGroup
	for i, running := range logs {
		reads.Go(func() {
			in, err := e.reanchorFacts(ctx, running, by)
			if err != nil {
				found[i].Unread = fmt.Errorf("engine: read what %s lost and %s may hold: %w", running.spec.Name, node, err)
				return
			}
			found[i].Lost = in.GoesWith(node)
			if evictees := in.Evictees(); slices.Contains(evictees, node) {
				// The facts leave that uncounted, and where it can't be counted in time it stays so.
				if enc, err := generationEncoder(running.domain); err == nil {
					in.AfterEviction = e.onceEvicted(ctx, running, enc, evictees)
				}
				found[i].Then = in.ReanchorOnce(node)
			}
		})
	}
	reads.Wait()
	goes := make(map[string]goesWithNode, len(logs))
	for i, running := range logs {
		goes[running.domain.Name()] = found[i]
	}
	return goes
}

// sayLostUnread logs the logs of goes that couldn't be read, one line for all.
func sayLostUnread(ctx context.Context, node string, goes map[string]goesWithNode) {
	var unread []error
	for _, domain := range slices.Sorted(maps.Keys(goes)) {
		if err := goes[domain].Unread; err != nil {
			unread = append(unread, err)
		}
	}
	if len(unread) == 0 {
		return
	}
	log.WarnContext(ctx, "retention_eviction_gives_up_unread", "node", node, "error", errors.Join(unread...).Error(),
		"detail", "what these logs lost and only the node's rows may hold couldn't be read, so the answer of its eviction says that alone")
}
