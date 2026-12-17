package types

import "slices"

// SubagentGap is how a run's answer falls short of its sub-agents' work, where
// its harness ran sub-agents of its own: [SubagentCut], the run ended without
// a sub-agent's answer reaching its main agent (one cut while working, or one
// that finished after its main agent was stopped, at its cap say), other than
// one its main agent stopped itself, while a stop from outside always is; or
// [SubagentUnknown], the records that would say could not be read. The zero
// value is no gap: every sub-agent's answer reached the main agent, or it
// started none. A cut run's answer is not the whole of its work, whatever it
// says, so the run's report says so beside it.
type SubagentGap string

// The gaps this build writes.
const (
	SubagentCut     SubagentGap = "cut"
	SubagentUnknown SubagentGap = "unknown"
)

// SubagentGaps is the closed set.
var SubagentGaps = []SubagentGap{SubagentCut, SubagentUnknown}

// Valid reports whether g is one of [SubagentGaps]. The zero value is not: it
// is no gap.
func (g SubagentGap) Valid() bool { return slices.Contains(SubagentGaps, g) }

// Gapped reports whether g marks a gap: any value but the zero one, so a kind
// a newer build writes still marks its run's answer short.
func (g SubagentGap) Gapped() bool { return g != "" }
