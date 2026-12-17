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
// A JOB THE ENGINE KILLED WITH ITS SCRIPT was interrupted, whatever closing
// record that cost ([killedUnread]), and reads so on every runner. AND A GAP THE
// RUN'S OWN END MAKES IS EXPECTED ([types.SpendGapWhy.Expected]): one it was asked
// for, by its script's record or this read's sight of it, or its round cap. A
// harness that went by itself before its job was ended was not stopped, nor was
// one the kernel killed for memory, whoever asked after.
func (r Result) gapJudged(ended bool) Result {
	if !r.SpendGap.Gapped() {
		return r
	}
	killed := ended && !r.ScriptFinished && !r.OutOfMemory
	if killed && slices.Contains(killedUnread, r.SpendGapWhy) {
		r.SpendGapWhy = types.SpendWhyInterrupted
	}
	stopped := !r.OutOfMemory && (killed || r.JobEnd != "" || r.RoundCapped)
	r.SpendGapExpected = r.SpendGapWhy.Expected(stopped, r.ScriptFinished && !r.HarnessCutOff)
	return r
}
