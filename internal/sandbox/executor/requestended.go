package executor

import (
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A REQUEST STILL UNANSWERED WHEN ITS RUN ENDED is spend nobody stated either:
// its vendor had it, and may bill what it made of it, while no harness's figure
// holds it (measured on every runner, stopped, killed outright or, a sub-agent's,
// as the run itself finished). The run is charged what it
// states and marked short ([types.SpendWhyInterrupted]). A RUN ENDED INSIDE A
// TOOL CALL asked for nothing more, so it is charged exactly and not marked,
// and neither is one whose last request was refused, with nothing sent since.
//
// A decoder reads it where its stream says so ([unanswerer]); elsewhere a run's
// script, driver or plugin reads the harness's own record and writes
// [unansweredMark] alone, as it does a lost request's ([lostRequestMark]).

// unansweredMark is the line that says a model request of the run's had no
// answer when the run ended. No decoder is handed it ([recordMarks.take]).
const unansweredMark = `{"type":"crewlet.request_unanswered"}`

// noneSentMark is the line that says the run's own plugin was loaded in its harness
// and saw no turn begin and no model request sent, for a harness whose stream ends
// alike where it refused the session and where its provider refused the request.
const noneSentMark = `{"type":"crewlet.no_request_sent"}`

// A REPLY ITS HARNESS DROPS FOR A NEWER MESSAGE, a note steered into the run or
// a sub-agent's mail, is the same as the run goes on: Kimi Code breaks the
// request off, and Codex does, or waits a whole reply out and throws it away, and
// each asks again and states the second reply alone. So the run is marked short
// ([types.SpendWhyReplyDropped]), by its script's [droppedMark]. Every other
// runner lets the reply end and charges both (measured on each).
//
// KNOWN LIMIT, read in Codex's source and not measured: a message that lands as
// its core waits to send a REFUSED request again ends it as a dropped reply does,
// so the run is marked though nothing was billed. A refusal its HTTP client sends
// again by itself is not taken for one, nor is any of Kimi Code's (both measured).

// droppedMark is the line that says a reply of the run's was dropped for a newer
// message. No decoder is handed it ([recordMarks.take]).
const droppedMark = `{"type":"crewlet.request_dropped"}`

// A SIDE REQUEST ITS HARNESS GAVE UP, one beside the work that the run went on
// without, is spend nobody stated too: Grok Build's session title as its turn
// ends, Qwen Code's recall of its memory (qwenrecall.go), and a text OpenCode has a
// model write beside an agent's steps, which its decoder reads ([sideAsker]). It is named
// for what it is ([types.SpendWhySideUnanswered]), since it interrupted nothing.

// sideMark is the line that says a side request of the run's was given up
// unanswered, sideUnreadMark the one that says the run may have asked one on a
// release whose words for it were not measured, and recallLogMissingMark the one
// that says it may have on one measured whose log is gone (qwenrecall.go). No
// decoder is handed any ([recordMarks.take]).
const (
	sideMark             = `{"type":"crewlet.side_unanswered"}`
	sideUnreadMark       = `{"type":"crewlet.side_unread"}`
	recallLogMissingMark = `{"type":"crewlet.recall_log_missing"}`
)

// unanswerer is a decoder whose stream says whether a request of its run had no
// answer when the stream ended. Asked once the stream is over.
type unanswerer interface{ unanswered() bool }

// sideAsker is a decoder whose stream says whether a side request of its run's had
// no answer when the stream ended.
type sideAsker interface{ sideUnanswered() bool }

// noneSender is a decoder whose stream may say, as [noneSentMark] does, that its run sent
// no request at all.
type noneSender interface{ noneSent() bool }

// noneAnswerer is a decoder whose stream says that no request of its run had an
// answer, of a harness whose missing figure would read as a record gone missing.
// Such a run is interrupted, [neverAnswered], where one was still out.
type noneAnswerer interface{ noneAnswered() bool }

// neverAnswered is result, charged nothing, marked as interrupted, in place of a
// figure gone missing, where no request of the run's was answered (none)
// and one was still out as it ended: there was no figure to miss. QWEN CODE'S
// STREAM SHOWS NO RECALL of its memory, which its usage line alone counts: that
// line missing says nothing was answered only where the harness, asked to end,
// went within its grace. It then writes the line for a recall alone, and none
// for nothing (both recorded on 0.28.4).
func neverAnswered(result sandbox.Result, none bool, signs lostSigns) sandbox.Result {
	missing := result.SpendGap == "" || result.SpendGapWhy == types.SpendWhyUsageLineMissing
	if !none || !signs.unanswered || !missing || result.InputTokens+result.OutputTokens != 0 {
		return result
	}
	if result.SpendGapWhy == types.SpendWhyUsageLineMissing && result.JobEnd != sandbox.JobEndAsked {
		return result
	}
	result.SpendGap, result.SpendGapWhy = types.SpendUnknown, types.SpendWhyInterrupted
	return result
}

// openRequestRead is a filter over ONE record's lines that writes
// [unansweredMark] where the last of them to match either awk condition matches
// open, the line a harness writes as it sends a request, and not closed, the one
// it writes once the request is answered or refused. It prints nothing else.
func openRequestRead(open, closed string) string {
	return `awk ` + shellword.Quote(open+` { o = 1; next } `+closed+` { o = 0 } END { if (o) print "\n" `+
		awkString(unansweredMark)+` }`)
}
