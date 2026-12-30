package artifactdata_test

import (
	"slices"

	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
)

// lostRows is what each record of this log does where something before it was lost, read off its apply.
func lostRows() []statelogtest.Lost {
	return slices.Concat(statelogtest.LostFramework(),
		statelogtest.LostRead(statelogtest.WritesHalf, "a document of the merged fields alone, in a collection whose rules were lost",
			[]string{"store/write", "store/configure"},
			"store/write"),
		statelogtest.LostRead(statelogtest.Applies, "it is refused as a conflict where the version it takes back is not there",
			[]string{"store/write"},
			"store/undo"),
		statelogtest.NothingLost("store/configure"),
		statelogtest.LostRead(statelogtest.Applies, "the marker is written all the same, and it keeps the store out",
			[]string{"store/write", "store/configure"},
			"store/purge"),
	)
}
