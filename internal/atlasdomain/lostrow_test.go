package atlasdomain_test

import (
	"slices"

	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
)

// lostRows is what each record of this log does where something before it was lost, read off its apply.
func lostRows() []statelogtest.Lost {
	claim := []string{"entry/claim"}
	return slices.Concat(statelogtest.LostFramework(),
		statelogtest.NothingLost("entry/claim", "entry/read"),
		statelogtest.LostRead(statelogtest.Applies, "the marker is written all the same, and it keeps the entry out",
			claim,
			"entry/purge", "value/purge"),
		statelogtest.LostRead(statelogtest.Applies, "it deletes what is there",
			claim,
			"expiry/expire"),
	)
}
