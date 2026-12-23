package sandbox

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// WHAT A SEAT'S RUNS COME TO IS WHAT THEY USE ON AVERAGE, the time without one averaged
// in and whatever the time they were counted over, so an agent hired this week and one
// a year old compare. The older a run the less it counts: a week without any halves
// it. An agent's first run is averaged over a day, or an hour's build would take a
// whole node for the agent that ran it.
//
// Mutation: divide by the time alone, or never let a run count for less, and the year
// is red; average a first run over the time since it ended, and it is infinite.
func TestASeatsLoadIsWhatItsRunsUseOnAverage(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	const week = 7 * 24 * time.Hour
	near := func(what string, got, want int64) {
		t.Helper()
		if off := got - want; off < -want/30 || off > want/30 {
			t.Errorf("%s: %d, want about %d", what, got, want)
		}
	}
	// Half of every hour on two processors and 3 GiB.
	half := RunSpent{CPUSeconds: 2 * 1800, MemoryMiBSeconds: 3072 * 1800}
	for _, days := range []int{2, 30, 365} {
		var runs coord.RunsUse
		now := start
		for range days * 24 {
			now = now.Add(time.Hour)
			runs = runsAfter(runs, half, now)
		}
		cpu, memory := SeatLoad(runs, now)
		near("the processors of a seat counted for some days", cpu, 1000)
		near("the memory of a seat counted for some days", memory, 1536)
		if days == 365 {
			cpu, memory = SeatLoad(runs, now.Add(week))
			near("the processors of a seat quiet for a week", cpu, 500)
			near("the memory of a seat quiet for a week", memory, 768)
		}
	}

	first := runsAfter(coord.RunsUse{}, RunSpent{CPUSeconds: 4 * 3600, MemoryMiBSeconds: 8192 * 3600}, start)
	cpu, memory := SeatLoad(first, start)
	near("the processors of a first run's hour", cpu, 4000/24*21/20) // A day's use in one go, not yet a day old.
	near("the memory of a first run's hour", memory, 8192/24*21/20)

	if cpu, memory := SeatLoad(coord.RunsUse{}, start); cpu != 0 || memory != 0 {
		t.Errorf("a seat that had no run comes to %d and %d", cpu, memory)
	}
}

// A COUNT DATED AHEAD OF THE FLEET'S CLOCKS IS NONE, and the next run starts it anew:
// kept, it would not lessen until the clocks reached it. One a node wrote whose clock
// is ahead by what two may differ counts.
func TestWhatRunsCameToDatedAheadOfTheClocksIsNone(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	spent := RunSpent{CPUSeconds: 1e5, MemoryMiBSeconds: 1e8}
	ahead := runsAfter(coord.RunsUse{}, spent, now.Add(useAhead+time.Second))
	if cpu, memory := SeatLoad(ahead, now); cpu != 0 || memory != 0 {
		t.Errorf("a count dated ahead comes to %d and %d", cpu, memory)
	}
	want := runsAfter(coord.RunsUse{}, spent, now)
	if got := runsAfter(ahead, spent, now); got != want {
		t.Errorf("a run after one dated ahead is kept as %+v, want %+v", got, want)
	}
	near := runsAfter(coord.RunsUse{}, spent, now.Add(useAhead))
	if got, _ := SeatLoad(near, now); got == 0 {
		t.Error("a count dated ahead by no more than two clocks differ does not count")
	}
}

// A BOX OFF THE NODE'S MACHINE LEAVES WHAT ITS SEAT'S RUNS CAME TO ALONE: the record is
// written whole, and a seat moved to Kubernetes for one run would otherwise weigh
// nothing on its node from then on.
//
// Mutation: write the record without them.
func TestABoxElsewhereLeavesWhatTheRunsCameTo(t *testing.T) {
	t.Parallel()
	uses, seat := &kubeUseMemory{uses: map[uuid.UUID]coord.SeatBoxUse{}}, uuid.New()
	keep := func(spent RunSpent) coord.SeatBoxUse {
		t.Helper()
		if err := KeepSeatUse(t.Context(), uses, seat, coord.BoxUse{MemoryMiB: 2048}, spent); err != nil {
			t.Fatalf("KeepSeatUse: %v", err)
		}
		kept, _, err := uses.SeatBoxUse(t.Context(), seat)
		if err != nil {
			t.Fatalf("SeatBoxUse: %v", err)
		}
		return kept
	}
	if first := keep(RunSpent{}); first.Runs != (coord.RunsUse{}) {
		t.Errorf("a box elsewhere counts as a run on a node's own machine: %+v", first.Runs)
	}
	here := keep(RunSpent{CPUSeconds: 7200, MemoryMiBSeconds: 4096 * 3600})
	if here.Runs.CPUSeconds != 7200 || here.Runs.MemoryMiBSeconds != 4096*3600 || here.Runs.At.IsZero() {
		t.Fatalf("a run on this machine is kept as %+v", here.Runs)
	}
	after := keep(RunSpent{})
	if len(after.Boxes) != 3 || after.Runs != here.Runs {
		t.Errorf("after a box elsewhere the seat's record is %+v, want three boxes and %+v", after, here.Runs)
	}
}
