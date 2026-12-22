package sandbox

import "github.com/crewlet/crewlet/internal/jobsupervisor"

// BoxMarkVar is the variable every process of a direct box is started with,
// its value the box's id. A process that outlived what started it (a setup
// step's background server, a job's once its supervisor was killed) is known by
// it to be the box's: at the box's keep and its release, and a job's as the
// engine kills its supervisor.
//
// NOT HOME, which names the box too: commands give their children another one.
const BoxMarkVar = "CREWLET_BOX_ID"

// JobMemory is what a job of a box in cell holds of its node's memory beside
// its harness, for as long as it runs: a `direct` job's supervisor
// ([jobsupervisor.Memory]), and nothing in a cell that runs none.
func JobMemory(cell Placement) int64 {
	if cell == Direct {
		return jobsupervisor.Memory
	}
	return 0
}
