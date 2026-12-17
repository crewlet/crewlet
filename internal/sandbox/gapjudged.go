package sandbox

import (
	"slices"

	"github.com/crewlet/crewlet/internal/events/types"
)

// killedUnread is the reasons a run's spend reads short where its script was
// killed before it wrote the closing record its runner charges by: Claude Code's
// result line, the request record a script appends, OpenCode's closing report
// and Antigravity CLI's result.
var killedUnread = []types.SpendGapWhy{types.SpendWhyNoResult, types.SpendWhyRecordUnreached,
	types.SpendWhyReportAfter, types.SpendWhyEndedUnsaid}

// gapJudged is r, as its box was read, with its spend's gap judged by how its
// job ended, which no runner can tell. ended says the engine ended the job, or
// saw it working as it did.
//
// A GAP THE RUN'S OWN END MAKES IS EXPECTED ([types.SpendGapWhy.Expected]): one
// its script recorded being asked for, or its own cap's enforcer stopped it at
// ([Result.StoppedAtCap]), past its cap or not. A harness that went by
// itself before that was not stopped, nor was one the kernel killed for memory,
// whoever asked after. NONE IS WHERE THE SCRIPT WAS KILLED: what it had yet to
// record may be every request the run finished, which no cap then counts, and a
// script that outlives its end is worth a look. Where the engine killed it, the
// closing record that cost ([killedUnread]) is named for the kill.
func (r Result) gapJudged(ended bool) Result {
	if !r.SpendGap.Gapped() {
		return r
	}
	if !r.ScriptFinished {
		if ended && !r.OutOfMemory && slices.Contains(killedUnread, r.SpendGapWhy) {
			r.SpendGapWhy = types.SpendWhyJobKilled
		}
		return r
	}
	stopped := !r.OutOfMemory && (r.JobEnd != "" || r.StoppedAtCap)
	r.SpendGapExpected = r.SpendGapWhy.Expected(stopped, !r.HarnessCutOff)
	return r
}
