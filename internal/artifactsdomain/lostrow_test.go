package artifactsdomain_test

import (
	"slices"

	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
)

// lostRows is what each record of this log does where something before it was lost, read off its apply.
func lostRows() []statelogtest.Lost {
	artifact, folder := []string{"artifact/create", "source/create"}, []string{"folder/create"}
	kit, thread := []string{"brand/adopt"}, []string{"comment/comment_open"}
	return slices.Concat(statelogtest.LostFramework(),
		statelogtest.NothingLost("folder/create", "module/keep", "reader/inbox_marks"),
		statelogtest.LostRead(statelogtest.Applies, "it is refused where its folder is not there, as where that was removed",
			folder,
			"artifact/create", "source/create", "artifact/move"),
		statelogtest.LostRead(statelogtest.Applies, "on an artifact that is not there it is refused, as on one that was purged",
			artifact,
			"artifact/publish", "artifact/restore_version", "artifact/patch", "artifact/share", "artifact/unshare",
			"artifact/transfer", "artifact/trash", "artifact/purge_begin", "artifact/restore", "artifact/link_work_item",
			"asset/create", "brand/adopt"),
		statelogtest.LostRead(statelogtest.Applies, "nothing is written where the row is missing",
			artifact,
			"asset/remove", "reader/pin", "reader/unpin", "reader/opened", "reader/read_elevated"),
		statelogtest.LostRead(statelogtest.Applies, "the marker is written all the same, and it keeps the artifact out",
			artifact,
			"artifact/purge"),
		statelogtest.LostRead(statelogtest.Applies, "it is refused where the folder is not there",
			folder,
			"folder/rename", "folder/move", "folder/remove"),
		statelogtest.LostRead(statelogtest.Applies, "the history says that a kit was cleared, and names none",
			kit,
			"brand/clear"),
		statelogtest.LostRead(statelogtest.WritesHalf, "a thread on a version that is not there",
			[]string{"artifact/publish"},
			"comment/comment_open"),
		statelogtest.LostRead(statelogtest.WritesHalf, "an answer to a remark that is not there",
			[]string{"comment/comment_reply"},
			"comment/comment_reply"),
		statelogtest.LostRead(statelogtest.Applies, "nothing is written where the row is missing",
			thread,
			"comment/comment_reply", "comment/comment_edit", "comment/comment_remove", "comment/comment_resolve",
			"comment/comment_reopen"),
		statelogtest.LostRead(statelogtest.Applies, "nothing is written where the row is missing",
			[]string{"module/keep"},
			"module/release", "module/remove"),
	)
}
