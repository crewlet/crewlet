package accessdomain_test

import (
	"slices"

	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
)

// lostRows is what each record of this log does where something before it was lost, read off its apply.
func lostRows() []statelogtest.Lost {
	return slices.Concat(statelogtest.LostFramework(),
		statelogtest.NothingLost("certificate/issued", "growth/growth", "verdict/verdict"),
		statelogtest.LostRead(statelogtest.Applies, "it is what later ones are compared with, as after an expiry",
			[]string{"told/told", "seat/forget"},
			"told/told"),
		statelogtest.LostRead(statelogtest.Applies, "the row names a certificate that is not there, as after an expiry",
			[]string{"certificate/issued"},
			"command/ran"),
		statelogtest.LostRead(statelogtest.Applies, "nothing is written where the row is missing",
			[]string{"command/ran"},
			"command/resealed"),
		statelogtest.LostRead(statelogtest.Applies, "nothing is written where the row is missing",
			[]string{"verdict/verdict"},
			"verdict/resealed"),
		statelogtest.LostRead(statelogtest.Applies, "the removal is written all the same, and it keeps an older one out",
			[]string{"told/told"},
			"seat/forget"),
		statelogtest.LostRead(statelogtest.Applies, "it deletes what is there",
			[]string{"told/told"},
			"expiry/expire"),
	)
}
