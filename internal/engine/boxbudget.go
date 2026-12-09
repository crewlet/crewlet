package engine

import (
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// boxBudget is the node's box budget, sized by the line it kept for its boxes'
// harness runs as it started ([Engine.keepBoxes]): what every launch the
// engine weighed waits for ([agentLauncher.boxWeight]). A node that kept no
// line admits every launch at once.
func (e *Engine) boxBudget() *sandbox.BoxBudget {
	var line int64
	if kept := e.boxMemory.Load(); kept != nil {
		line = kept.line
	}
	return sandbox.NewBoxBudget(line, boxBudgetMeter{metrics: e.metrics})
}

// boxBudgetMeter records the node's box budget into its recorder
// ([sandbox.BoxMeter]); the sandbox links no state log, so its instruments are
// named here. A nil recorder records nothing.
type boxBudgetMeter struct {
	metrics *metrics.Recorder
}

func (m boxBudgetMeter) BoxWaited(admitted bool, waited time.Duration) {
	outcome := "admitted"
	if !admitted {
		outcome = "ended"
	}
	m.metrics.Observe(metrics.ExecutorBoxMemoryWait, waited, metrics.Attrs{"outcome": outcome})
}

func (m boxBudgetMeter) BoxHeld(bytes int64) {
	m.metrics.Set(metrics.ExecutorBoxMemoryHeldBytes, float64(bytes), nil)
}

func (m boxBudgetMeter) BoxCorrected(bytes int64) {
	m.metrics.Add(metrics.ExecutorBoxMemoryCorrectedBytes, uint64(bytes), nil)
}

func (m boxBudgetMeter) BoxReclaimed() {
	m.metrics.Add(metrics.ExecutorBoxMemoryReclaimed, 1, nil)
}
