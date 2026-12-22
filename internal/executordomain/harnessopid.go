package executordomain

import (
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/statelog"
)

// HarnessApplyOpID is the operation one take of a seat's harness memory is
// applied under: the seat and its harness, the turn, the job's launch and what
// the take found the job in, minted at `at` (the launch's start, or where that
// was rebased), so every read of one box is one operation and a read that could
// keep nothing ([executorkeep.TakeState]) never spends a later one's.
//
// NO CONTENT IS IN IT: a digest of what was taken would let whoever holds the
// log confirm a guessed secret offline, and two reads of one box can scrub it
// differently.
func HarnessApplyOpID(at time.Time, handle, harness, turn, launch string, state executorkeep.TakeState) string {
	return statelog.DeriveOpID(at, "executor-harness-apply", handle, harness, turn, launch, string(state))
}
