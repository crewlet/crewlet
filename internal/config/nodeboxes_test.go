package config

import (
	"math"
	"testing"
)

// WHAT A NODE GIVES ITS BOXES IS COUNTED IN WHAT A RUN IS: cores in thousandths of
// one, memory in bytes. A limit left out is none, and one too small to count, or too
// large to, is still a limit.
//
// Mutations, each red: read a limit of a ten-thousandth of a core as none; overflow
// on one no machine has.
func TestWhatANodeGivesItsBoxesIsCountedAsARunIs(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		given       NodeBoxes
		cpu, memory int64
	}{
		"nothing said":      {NodeBoxes{}, 0, 0},
		"half a core more":  {NodeBoxes{MaxCores: 2.5}, 2500, 0},
		"memory alone":      {NodeBoxes{MaxMemoryMiB: 3072}, 0, 3 << 30},
		"hardly any":        {NodeBoxes{MaxCores: 0.0001, MaxMemoryMiB: 1}, 1, 1 << 20},
		"past any machine":  {NodeBoxes{MaxCores: 1e300, MaxMemoryMiB: math.MaxInt}, math.MaxInt32, math.MaxInt64 >> 20 << 20},
		"not yet validated": {NodeBoxes{MaxCores: -1, MaxMemoryMiB: -1}, 0, 0},
	} {
		if cpu, memory := tc.given.CPU(), tc.given.Memory(); cpu != tc.cpu || memory != tc.memory {
			t.Errorf("%s: %+v is %d thousandths of a core and %d bytes, want %d and %d", name, tc.given, cpu, memory,
				tc.cpu, tc.memory)
		}
	}
}

// A RUN TAKES NO MORE OF ITS NODE THAN ITS CONTAINER LETS IT, and all it wants where
// no limit holds it.
//
// Mutation: hold a run with no limit to nothing.
func TestARunHoldsNoMoreThanItsContainerLetsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ limit, wants, holds int64 }{{0, 5, 5}, {3, 5, 3}, {8, 5, 5}} {
		if got := (HostRun{Limit: tc.limit}).Holds(tc.wants); got != tc.holds {
			t.Errorf("a run held to %d that wants %d holds %d, want %d", tc.limit, tc.wants, got, tc.holds)
		}
	}
}
