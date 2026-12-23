package config

import "math"

// NodeBoxes is the most of a node's machine its agents' runs are given at once, for
// a machine that runs something else too. Each run holds what its agent's recent
// runs used, and one that does not fit beside the rest waits (internal/sandbox's
// BoxBudget). A check of a change is no agent's run: gitlet.max_checks bounds those.
//
// A MAXIMUM, NEVER A RESERVATION: past what the machine leaves it changes nothing,
// and nothing of Crewlet's takes what a lower one leaves. It says when a run
// starts, and stops none that grows.
type NodeBoxes struct {
	// MaxCores is the most processors, by what the runs use on average. Zero (an
	// absent key) gives them every one the node has.
	MaxCores float64 `yaml:"max_cores,omitempty" json:"max_cores,omitempty" js:"min=0" desc:"The most cores the agents' runs in this node's direct and container boxes are given at once, a fraction allowed, each counted at what its agent's recent runs used on average; 0 gives them all the node has."`

	// MaxMemoryMiB is the most memory, by the most the runs used. Zero (an absent
	// key) gives them what the engine leaves (internal/nodebudget). Below what one
	// run of the company's largest harness needs, the node does not start.
	MaxMemoryMiB int `yaml:"max_memory_mib,omitempty" json:"max_memory_mib,omitempty" js:"min=0" desc:"The most memory, in MiB, the agents' runs in this node's direct and container boxes are given at once, each counted at the most its agent's recent runs used; 0 gives them what the engine leaves."`
}

// CPU is [NodeBoxes.MaxCores] in thousandths of a core, zero where none is set.
func (b NodeBoxes) CPU() int64 {
	if b.MaxCores <= 0 {
		return 0
	}
	// A FRACTION TOO SMALL TO COUNT is still a limit, never none.
	return max(1, int64(min(b.MaxCores*1000, math.MaxInt32)))
}

// Memory is [NodeBoxes.MaxMemoryMiB] in bytes, zero where none is set.
func (b NodeBoxes) Memory() int64 {
	return min(int64(max(0, b.MaxMemoryMiB)), math.MaxInt64>>20) << 20
}

// validate refuses a limit below nothing: zero is unset, and a negative is a value
// somebody typed.
func (b NodeBoxes) validate(path Path) error {
	var p problems
	if b.MaxCores < 0 {
		p.add(at(path, "max_cores"), ErrOutOfRange,
			"must be 0 (every core the node has) or a positive number of cores, got %g", b.MaxCores)
	}
	if b.MaxMemoryMiB < 0 {
		p.add(at(path, "max_memory_mib"), ErrOutOfRange,
			"must be 0 (what the engine leaves of the node's memory) or a positive number of MiB, got %d",
			b.MaxMemoryMiB)
	}
	return p.err()
}
