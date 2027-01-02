package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// gateLostBudget bounds reading what the logs lost and only an evicted node's rows hold, for the eviction's answer alone. A QUARTER of
// [GateJudgeBudget], which it is part of: a log that takes longer is said as not read, and the eviction still has its time.
const gateLostBudget = GateJudgeBudget / 4

// lostWithNode is, by domain, what each log lost and goes with node once it's evicted, by the facts that a reanchor's answer reads
// beforehand ([statelog.ReanchorInputs.GoesWith]). unread is the domains of the logs where that couldn't be read in time.
func (e *Engine) lostWithNode(ctx context.Context, node string) (lost map[string][]statelog.GoesToo, unread map[string]error) {
	var logs []*runningLog
	for _, running := range e.core.Load().log.running() {
		if running.domain.ClaimsIdentity() {
			logs = append(logs, running)
		}
	}
	by := time.Now().Add(gateLostBudget)
	ctx, cancel := context.WithDeadline(ctx, by)
	defer cancel()
	found, failed := make([][]statelog.GoesToo, len(logs)), make([]error, len(logs))
	var reads sync.WaitGroup
	for i, running := range logs {
		reads.Go(func() {
			in, err := e.reanchorFacts(ctx, running, by)
			if err != nil {
				failed[i] = fmt.Errorf("engine: read what %s lost and %s may hold: %w", running.spec.Name, node, err)
				return
			}
			found[i] = in.GoesWith(node)
		})
	}
	reads.Wait()
	lost, unread = map[string][]statelog.GoesToo{}, map[string]error{}
	for i, running := range logs {
		if name := running.domain.Name(); failed[i] != nil {
			unread[name] = failed[i]
		} else if len(found[i]) > 0 {
			lost[name] = found[i]
		}
	}
	return lost, unread
}

// sayLostUnread logs the logs of unread, one line for all.
func sayLostUnread(ctx context.Context, node string, unread map[string]error) {
	if len(unread) == 0 {
		return
	}
	all := make([]error, 0, len(unread))
	for _, err := range unread {
		all = append(all, err)
	}
	log.WarnContext(ctx, "retention_eviction_gives_up_unread", "node", node, "error", errors.Join(all...).Error(),
		"detail", "what these logs lost and only the node's rows may hold couldn't be read, so the answer of its eviction says that alone")
}
