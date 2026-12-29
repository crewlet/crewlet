package usage_test

import "github.com/crewlet/crewlet/internal/statelog/statelogtest"

// lostRows is what each record of this log does where something before it was lost, read off its apply.
func lostRows() []statelogtest.Lost {
	// EACH REPLACES A DAY WHOLE: the log is compacted, so none is ever the only one to have been read.
	return statelogtest.NothingLost("seat", "schedule", "person", "repo_read", "meters")
}
