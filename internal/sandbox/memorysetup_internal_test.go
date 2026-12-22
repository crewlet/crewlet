package sandbox

import (
	"reflect"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A JOB'S SETUP LISTING COMES FROM WHERE ITS BOX WAS MADE: a box made for it
// lists its own setup, and so does one kept or restored from its seal, its
// take having brought it back to its last setup before running the steps
// again ([SetupReverter]), with the scopes that revert could not bring back; the turn's own
// box a relaunch continues in carries the record of the job it was made for.
//
// Mutation: carry a kept or sealed box's last listing over the steps its take
// ran again, or list a continued box afresh, and a case goes red.
func TestAJobsSetupListingComesFromWhereItsBoxWasMade(t *testing.T) {
	t.Parallel()
	box := &FakeSandbox{}
	sealed := executorkeep.BoxArchiveRow{}
	reverted := SetupReverted{Lost: []string{"skills"}, Unseen: []string{"rules"}}
	for name, c := range map[string]struct {
		took   keptTake
		reused bool
		want   MemorySetup
	}{
		"made":      {want: MemorySetup{Made: true}},
		"continued": {reused: true, want: MemorySetup{From: "prior"}},
		"kept":      {took: keptTake{box: box, reverted: reverted}, want: MemorySetup{Made: true, Reverted: reverted}},
		"sealed":    {took: keptTake{box: box, sealed: &sealed, reverted: reverted}, want: MemorySetup{Made: true, Reverted: reverted}},
	} {
		if got := memorySetupOf(c.took, c.reused, PriorBox{MemoryLaunch: "prior"}); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: the job's listing comes from %+v, want %+v", name, got, c.want)
		}
	}
}
