package executordomain_test

import (
	"slices"

	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
)

// lostRows is what each record of this log does where something before it was lost, read off its apply.
func lostRows() []statelogtest.Lost {
	begin, seat := []string{"conversation/begin"}, []string{"seat/followup_set"}
	return slices.Concat(statelogtest.LostFramework(),
		statelogtest.NothingLost("conversation/begin", "seat/followup_set"),
		statelogtest.LostRead(statelogtest.Applies, "the session is the capture's alone, or none where it names media that is not there",
			begin,
			"conversation/capture"),
		statelogtest.LostRead(statelogtest.Applies, "a turn that captured nothing ends the same",
			begin,
			"conversation/end"),
		statelogtest.LostRead(statelogtest.Applies, "nothing is written where the row is missing",
			begin,
			"conversation/delete", "conversation/box_archive", "conversation/plans_reset"),
		statelogtest.LostRead(statelogtest.Applies, "the removal is written all the same, and it keeps late ones out",
			begin,
			"seat/seat_delete"),
		statelogtest.LostRead(statelogtest.Applies, "it deletes what is there",
			[]string{"seat/seat_delete"},
			"seat/delete"),
		statelogtest.LostRead(statelogtest.Applies, "nothing is written where the row is missing",
			seat,
			"seat/followup_cancel", "seat/followup_fired"),
		statelogtest.LostRead(statelogtest.Applies, "one that names a turn whose files are not there is dropped whole",
			[]string{"harness/harness_apply"},
			"harness/harness_apply", "harness/harness_remove_entry"),
		statelogtest.LostRead(statelogtest.WritesHalf, "an index of a file, or a job of a kept text, that is not there",
			[]string{"harness/harness_apply"},
			"harness/harness_apply"),
		statelogtest.LostRead(statelogtest.Applies, "the removal is kept all the same",
			[]string{"harness/harness_apply"},
			"harness/harness_remove"),
	)
}
