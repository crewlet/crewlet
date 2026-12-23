package engine

import (
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// boxBudget is the node's box budget, of the room it had for its boxes as it
// started ([Engine.limitMemory]): what every launch waits for, for what its run
// needs ([agentLauncher.needs]). A node that keeps no room admits every launch at
// once.
func (e *Engine) boxBudget() *sandbox.BoxBudget {
	var room sandbox.BoxRoom
	if kept := e.boxMemory.Load(); kept != nil {
		room = kept.room
	}
	return sandbox.NewBoxBudget(room, boxBudgetMeter{metrics: e.metrics})
}

// boxBudgetMeter records the node's box budget into its recorder
// ([sandbox.BoxMeter]); the sandbox links no state log, so its instruments are
// named here. A nil recorder records nothing.
type boxBudgetMeter struct {
	metrics *metrics.Recorder
}

func (m boxBudgetMeter) BoxWaited(granted bool, waited time.Duration) {
	outcome := "admitted"
	if !granted {
		outcome = "ended"
	}
	m.metrics.Observe(metrics.ExecutorBoxRoomWait, waited, metrics.Attrs{"place": "node", "outcome": outcome})
}

func (m boxBudgetMeter) PodWaited(waited time.Duration) {
	m.metrics.Observe(metrics.ExecutorBoxRoomWait, waited, metrics.Attrs{"place": "quota", "outcome": "admitted"})
}

func (m boxBudgetMeter) BoxHeld(held sandbox.BoxRoom) {
	m.metrics.Set(metrics.ExecutorBoxRoomMemory, float64(held.Memory), nil)
	m.metrics.Set(metrics.ExecutorBoxRoomCores, float64(held.CPU)/1000, nil)
}

func (m boxBudgetMeter) BoxCorrected(bytes int64) {
	m.metrics.Add(metrics.ExecutorBoxRoomCorrected, uint64(bytes), nil)
}
