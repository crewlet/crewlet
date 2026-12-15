package sandbox

import (
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A JOB'S SETUP LISTING COMES FROM WHERE ITS BOX WAS MADE: a box made for it
// lists its own setup; a kept box, or the turn's own box a relaunch continues
// in, carries the record of the job it was made for, never a fresh listing
// over a home a job wrote in; a box restored from its sealed archive carries
// none, its row naming no record, so its listing is unknown.
//
// Mutation: list a kept or continued box afresh, or carry a sealed one's
// kept record, and a case goes red.
func TestAJobsSetupListingComesFromWhereItsBoxWasMade(t *testing.T) {
	t.Parallel()
	box := &FakeSandbox{}
	sealed := executorkeep.BoxArchiveRow{}
	for name, c := range map[string]struct {
		took   keptTake
		reused bool
		want   MemorySetup
	}{
		"made":      {want: MemorySetup{Made: true}},
		"continued": {reused: true, want: MemorySetup{From: "prior"}},
		"kept":      {took: keptTake{box: box, memoryLaunch: "kept"}, want: MemorySetup{From: "kept"}},
		"sealed":    {took: keptTake{box: box, sealed: &sealed, memoryLaunch: "kept"}, want: MemorySetup{}},
	} {
		if got := memorySetupOf(c.took, c.reused, PriorBox{MemoryLaunch: "prior"}); got != c.want {
			t.Errorf("%s: the job's listing comes from %+v, want %+v", name, got, c.want)
		}
	}
}
