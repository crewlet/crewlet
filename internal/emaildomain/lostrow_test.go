package emaildomain_test

import (
	"slices"

	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
)

// lostRows is what each record of this log does where something before it was lost, read off its apply.
func lostRows() []statelogtest.Lost {
	return slices.Concat(statelogtest.LostFramework(),
		statelogtest.LostRead(statelogtest.WritesHalf, "a step moves the words before the lost ones to the state that those were in",
			[]string{"book/change"},
			"book/change"),
	)
}
