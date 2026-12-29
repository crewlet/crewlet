package advisordomain_test

import (
	"slices"

	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
)

// lostRows is what each record of this log does where something before it was lost, read off its apply.
func lostRows() []statelogtest.Lost {
	open := []string{"finding/open"}
	return slices.Concat(statelogtest.LostFramework(),
		statelogtest.NothingLost("run/request", "run/begin", "report/write", "machines/measure"),
		statelogtest.LostRead(statelogtest.Applies, "the count of episodes is lower, as every node counts it from the same rows",
			[]string{"finding/open", "finding/move"},
			"finding/open"),
		statelogtest.LostRead(statelogtest.Applies, "nothing is written where the row is missing",
			open,
			"finding/revise", "finding/refresh", "finding/explain", "finding/move", "finding/look", "finding/act",
			"finding/release"),
		statelogtest.LostRead(statelogtest.Applies, "lines of a run that has not begun",
			[]string{"run/begin"},
			"run/progress"),
		statelogtest.LostRead(statelogtest.Applies, "the row is whole but for who asked",
			[]string{"run/request", "run/begin"},
			"run/record"),
		statelogtest.LostRead(statelogtest.Applies, "an open episode stays the open one",
			[]string{"alarm/clear"},
			"alarm/raise"),
		statelogtest.LostRead(statelogtest.Applies, "nothing is written where the row is missing",
			[]string{"alarm/raise"},
			"alarm/clear"),
		statelogtest.LostRead(statelogtest.Applies, "it deletes what is there",
			open,
			"retention/expire"),
	)
}
