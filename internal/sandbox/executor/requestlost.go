package executor

import (
	"slices"
	"sync"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A REQUEST ITS HARNESS LOST AND SENT AGAIN IS SPEND NOBODY STATED: dropped, or
// unanswered within its client's bound, it has no HTTP status, so its vendor may
// have billed the answer, and the harness states the second answer's usage alone
// (measured on every runner, but for the prompt Claude Code and Antigravity CLI
// 1.5.30 state). A REFUSED one, a 429 or a 500, has its status and bills nothing. What
// was lost is not guessed: the figure is marked short ([types.SpendWhyRequestLost]).
//
// Where its stream says so, a harness's decoder reads it ([requestLoser]). Most
// say a sub-agent's nowhere in it, so a run's script, driver or plugin reads the
// harness's own record in the box and writes [lostRequestMark] alone: no line of
// a log reaches the stream.

// lostRequestMark is the line that says the run's harness lost a request and
// sent it again, and lostUnreadMark the one that says what would tell could not
// be read. No decoder is handed either ([recordMarks.take]). The second leaves
// the spend short as a record unread does, and not a cap unheld: no request is
// counted off these lines. lostHeardMark is the one of a harness that can be
// asked whether its losses are told ([lostWords]' asked), before its first request, and
// of one whose record tells of a request sent again, a refused one too;
// lostUnwordedMark the one that says the record was read and is not in a form this
// build knows, so a loss in it would go unsaid.
const (
	lostRequestMark  = `{"type":"crewlet.request_lost"}`
	lostUnreadMark   = `{"type":"crewlet.request_lost_unread"}`
	lostHeardMark    = `{"type":"crewlet.request_lost_heard"}`
	lostUnwordedMark = `{"type":"crewlet.request_lost_unworded"}`
)

// requestLoser is a decoder whose harness's own stream says it lost a request
// and sent it again.
type requestLoser interface{ lostRequest() bool }

// lostStater is a requestLoser whose stream may state every request its run
// lost by a field, so its record's words are missed only where statesLost says
// it does not.
type lostStater interface{ statesLost() bool }

// resender is a decoder whose harness's stream says a request was sent again, whatever
// ended the first, where its record has a line for each ([lostHeardMark]).
type resender interface{ resent() bool }

// lostSigns is what a run said of the requests it lost: that one was sent again,
// in its stream or by its record's line; that one had no answer when the run
// ended, and whether a sub-agent was cut at work then ([subagentWorker]); that its
// reply was dropped for a newer message, or a side one was given up, or was still out
// ([sideAsker]), or could not be told on this release (requestended.go); that its record
// could not be read, or is in no form this build knows ([lostUnwordedMark]); whether its
// stream states each one sent again by a field, whether the run said it would hear of
// one, or its record told of one sent again ([lostHeardMark]), and whether its stream
// did ([resender]); and that it sent none ([noneSentMark], [noneSender]).
type lostSigns struct {
	streamed, recorded, unanswered, subagentCut, dropped, side, sideOut, sideUnread, recallLogMissing, unread, unworded, stated, heard, resent, noneSent bool
}

// lostSignsOf is what dec's stream and marks say of the run's lost requests.
func lostSignsOf(dec Decoder, marks recordMarks) lostSigns {
	signs := lostSigns{recorded: marks.lost, unanswered: marks.unanswered, dropped: marks.dropped,
		side: marks.side, sideUnread: marks.sideUnread, recallLogMissing: marks.recallLogMissing, unread: marks.lostUnread,
		unworded: marks.lostUnworded, heard: marks.lostHeard && !marks.lostUnread, noneSent: marks.noneSent}
	if ender, ok := dec.(unanswerer); ok {
		signs.unanswered = signs.unanswered || ender.unanswered()
	}
	if asker, ok := dec.(sideAsker); ok {
		signs.sideOut = asker.sideUnanswered()
	}
	if sender, ok := dec.(noneSender); ok {
		signs.noneSent = signs.noneSent || sender.noneSent()
	}
	if worker, ok := dec.(subagentWorker); ok {
		signs.subagentCut = signs.unanswered && worker.subagentWorked()
	}
	if loser, ok := dec.(requestLoser); ok {
		signs.streamed = loser.lostRequest()
	}
	if stater, ok := dec.(lostStater); ok {
		signs.stated = stater.statesLost()
	}
	if again, ok := dec.(resender); ok {
		signs.resent = again.resent()
	}
	return signs
}

// lostRequestShell defines crlost, which reads a harness's lines on its input
// and writes [lostRequestMark] where one matches the basic regular expression
// $1 and, given one, not $2, and [lostUnreadMark] for an [unreadRecordMark]
// among them. It reads its input whole: a filter that stopped at the first match
// would break the pipe of the read before it, which would be said unread. Read
// as text (-a) whatever a line holds: grep names a file with a NUL byte in it in
// place of its lines.
const lostRequestShell = `crlost() { crl=$(export LC_ALL=C; grep -a -e "$1" -e '^` + unreadRecordMark + `$' | { if [ -n "${2-}" ]; then grep -a -v -e "$2"; else cat; fi; } | sed -e 's/^` + unreadRecordMark + `$/u/' -e t -e 's/.*/l/' | sort -u)
case $crl in *u*) printf '\n%s\n' '` + lostUnreadMark + `';; esac
case $crl in *l*) printf '\n%s\n' '` + lostRequestMark + `';; esac; }
`

// lostRequestRead is the part of a run's script that reads the harness's
// diagnostics in file for a line that matches lost and not except ("" for
// none). A file that is not there says nothing.
func lostRequestRead(file, lost, except string) string {
	q := shellword.Quote
	return unreadRecordShell + lostRequestShell + `{ ! crrecord ` + q(file) + ` || crpast 0 ` + q(file) + `; } | crlost ` +
		q(lost) + ` ` + q(except)
}

// lostReleases is, for each runner, the releases what it says of a lost request
// was measured on. A SET, NEVER A RANGE: another release may word one otherwise,
// and what it lost would go unsaid. A runner's own pinned release is in its set
// (TestEveryRegisteredRunnerSaysALostRequest). Claude Code and Antigravity CLI have
// none: their logs are read by their form ([claudeLostLine], [agyLostLine]).
var lostReleases = map[string][]string{
	CodexName:    {"0.171.0", "0.180.0"},
	CopilotName:  {"1.0.129"},
	GrokName:     {"2.0.15"},
	HermesName:   {"0.23.3", "1.0.8", "1.1.0"},
	KimiName:     {"2.7.2"},
	MuseName:     {"1.4.25"},
	OpenCodeName: {"2.3.2"},
	PiName:       {"1.6.0", "1.12.0"},
	QwenCodeName: {"0.28.4"},
}

// lostWords is the runners that tell a lost request from a refused one by WORDS of
// their harness in its record, read on [lostReleases] alone. A runner not here, and
// what any says in its stream, reads FIELDS (a status, a kind of failure, or for pi a
// failed message and the one after it), on every release. ended is the same of a request unanswered as the run
// ended or a side request given up (requestended.go). asked is a harness each run asks
// whether its losses are still told in those words and heard: the answer stands in its
// release's place. floor is one whose record is read by its form from that release on,
// and not kept before it ([claudeLostFloor]). QWEN CODE IS NOT HERE: it words its
// recall's end alone, which its script reads or says unread (qwenrecall.go). NOR IS
// CODEX: its script says a log in no form it knows ([codexLostRead]). Built at first use:
// a floor reads the harness profiles, which a push's hook must not pay for at its start.
var lostWords = sync.OnceValue(func() map[string]lostWording {
	return map[string]lostWording{
		AntigravityCLIName: {record: true, floor: agyFloor()},
		ClaudeCodeName:     {record: true, floor: claudeLostFloor},
		GrokName:           {record: true, ended: true},
		HermesName:         {record: true, asked: true},
	}
})

// lostWording is what [lostWords] holds of one runner.
type lostWording struct {
	record, ended, asked bool
	floor                string
}

// lostOn is why the spend of a run of harness, charged result, is short by its lost
// requests, "" where it is not. Words are read as [lostWords] says, and are words not
// read on any other release, but where its stream states each ([lostStater]). A run that
// left no record of its session (started false) ran no harness, and one charged nothing
// asked for nothing: words not read leave neither short.
//
// ONE REASON IS NAMED WHERE SEVERAL HOLD, AND IT NEVER HIDES AN ALARM: first one that
// always raises `spend_unread`, then those the run's own end or a message makes expected
// ([types.SpendGapWhy.Expected]), a sub-agent cut with a request out, a request out with
// none at work, a side request given up, and a reply dropped.
func lostOn(harness string, result sandbox.Result, started bool, signs lostSigns) types.SpendGapWhy {
	words, worded := lostWords()[harness]
	unmeasured := worded && started && !slices.Contains(lostReleases[harness], result.HarnessVersion)
	if words.asked {
		unmeasured = started && !signs.heard
	}
	if words.floor != "" {
		unmeasured = started && !releaseAtLeast(result.HarnessVersion, words.floor)
		// WHAT THE STREAM SAYS IS THE RECORD'S WITNESS: a request sent again that the
		// record has no line of is told there in a form this build doesn't know.
		signs.unworded = signs.unworded || !unmeasured && signs.resent && !signs.heard && !signs.unread
	}
	switch {
	case signs.streamed, signs.recorded && (!unmeasured || !words.record || words.asked):
		return types.SpendWhyRequestLost
	case ((unmeasured || signs.unworded) && !signs.stated || signs.sideUnread) && result.InputTokens+result.OutputTokens != 0:
		return types.SpendWhyLostUnread
	case signs.recallLogMissing:
		return types.SpendWhyRecallLogMissing
	case signs.unread:
		return types.SpendWhyRecordRefused
	case signs.subagentCut && (!unmeasured || !words.ended):
		// NO HARNESS'S MARK SAYS WHOSE REQUEST WAS OUT: the main agent's, out while
		// a sub-agent ran a tool, is named here too. The spend is short either way.
		return types.SpendWhySubagentCut
	case signs.unanswered && (!unmeasured || !words.ended):
		return types.SpendWhyInterrupted
	case (signs.side || signs.sideOut) && (!unmeasured || !words.ended):
		return types.SpendWhySideUnanswered
	case signs.dropped && (!unmeasured || !words.record):
		return types.SpendWhyReplyDropped
	}
	return ""
}

// lostShort is result, as charged, marked short for why, "" where no request of
// the run's was lost; a gap of its own names more, and stands, but one that may
// be expected never over one that raises ([lostOn]).
func lostShort(result sandbox.Result, why types.SpendGapWhy) sandbox.Result {
	hides := result.SpendGapWhy.Expected(true, true) && !why.Expected(true, true)
	if why == "" || result.SpendGap != "" && !hides {
		return result
	}
	result.SpendGap, result.SpendGapWhy = shortBy(runSpend{input: result.InputTokens, output: result.OutputTokens}, why)
	return result
}
