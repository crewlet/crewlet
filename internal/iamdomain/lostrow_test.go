package iamdomain_test

import (
	"slices"

	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
)

// lostRows is what each record of this log does where something before it was lost, read off its apply.
func lostRows() []statelogtest.Lost {
	person := []string{"directory/enrol"}
	return slices.Concat(statelogtest.LostFramework(),
		statelogtest.NothingLost("directory/invite", "invalidation/invalidate"),
		statelogtest.LostRead(statelogtest.Applies, "the login, the address or the seat that a lost record freed has two holders",
			[]string{"directory/remove", "directory/identity"},
			"directory/enrol"),
		statelogtest.LostRead(statelogtest.Applies, "nothing is written where the row is missing",
			[]string{"directory/invite"},
			"directory/cancel"),
		statelogtest.LostRead(statelogtest.Applies, "nothing is written where the row is missing",
			person,
			"directory/identity", "directory/link", "person/update", "person/status"),
		statelogtest.LostRead(statelogtest.Applies, "the removal is written all the same, and it keeps the person out",
			person,
			"directory/remove"),
		statelogtest.LostRead(statelogtest.WritesHalf, "the end of the sessions of a person who is not there",
			person,
			"person/revoke", "person/password"),
		statelogtest.LostRead(statelogtest.WritesHalf, "a session of a person who is not there, which no check lets in",
			person,
			"session/open"),
		statelogtest.LostRead(statelogtest.Applies, "nothing is written where the row is missing",
			[]string{"session/open"},
			"session/close"),
		statelogtest.LostRead(statelogtest.Applies, "it deletes what is there",
			[]string{"session/open"},
			"sweep/sweep"),
	)
}
