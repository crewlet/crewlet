package engine

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// keptHeads answers [sandbox.ConversationHeads] from the conversation's head
// on the executor log, read at the level a turn's dispatch reads it.
type keptHeads struct {
	heads headReader
}

// ReadAfter implements [sandbox.ConversationHeads]: the head, which a turn
// keeping its box has not joined yet (its end is recorded after its box is
// kept), read the conversation after readThrough. Where either read names no
// position the keeping turn, ending last, is the later one ([readAfter]).
func (k keptHeads) ReadAfter(ctx context.Context, handle, conversation string, readThrough int64) (bool, error) {
	head, err := k.heads.Head(ctx, handle, conversation, statelog.Freshness{Level: statelog.ReadLinearizable})
	if err != nil {
		return false, err
	}
	if head.Session == nil || readThrough == 0 {
		return false, nil
	}
	return head.Session.ReadThrough.Packed() > readThrough, nil
}

// keptMeter records the node's kept boxes into its recorder
// ([sandbox.KeptMeter]). A nil recorder records nothing.
type keptMeter struct {
	metrics *metrics.Recorder
}

func (m keptMeter) NextTurnBox(outcome executorkeep.BoxOutcome, reason executorkeep.BoxLoss) {
	m.metrics.Add(metrics.ExecutorNextTurnBox, 1,
		metrics.Attrs{"outcome": string(outcome), "reason": string(reason)})
}

func (m keptMeter) KeptBytes(bytes int64) {
	m.metrics.Set(metrics.ExecutorKeptBoxesBytes, float64(bytes), nil)
}

func (m keptMeter) BoxSealed(base executorkeep.BoxBase, bytes int64) {
	m.metrics.ObserveValue(metrics.ExecutorBoxArchiveBytes, float64(bytes), metrics.Attrs{"base": string(base)})
}

func (m keptMeter) BoxRestored(base executorkeep.BoxBase, took time.Duration) {
	m.metrics.Observe(metrics.ExecutorBoxArchiveRestore, took, metrics.Attrs{"base": string(base)})
}
