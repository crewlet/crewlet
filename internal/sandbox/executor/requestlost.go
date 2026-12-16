package executor

import (
	"slices"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A REQUEST ITS HARNESS LOST AND SENT AGAIN IS SPEND NOBODY STATED: dropped, or
// unanswered within its client's bound, it has no HTTP status, so its vendor may
// have billed the answer, and the harness states the second answer's usage alone
// (measured on every runner, but for the prompt Claude Code and Antigravity CLI
// state). A REFUSED one, a 429 or a 500, has its status and bills nothing. What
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
// counted off these lines.
const (
	lostRequestMark = `{"type":"crewlet.request_lost"}`
	lostUnreadMark  = `{"type":"crewlet.request_lost_unread"}`
)

// requestLoser is a decoder whose harness's own stream says it lost a request
// and sent it again.
type requestLoser interface{ lostRequest() bool }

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

// lostReleases is, for each runner that reads its harness's lost requests, the
// releases whose words for one were measured. A SET, NEVER A RANGE: another
// release may word one otherwise, and what it lost would go unsaid. A runner's
// own pinned release is in its set (TestEveryRegisteredRunnerSaysALostRequest).
// Claude Code's debug log is kept on its set alone: another's may hold a
// request's own text at that level.
var lostReleases = map[string][]string{
	AntigravityCLIName: {"1.5.30"},
	ClaudeCodeName:     {"2.1.310", "2.1.322", "2.1.330"},
	CodexName:          {"0.171.0"},
	CopilotName:        {"1.0.114"},
	GrokName:           {"2.0.15"},
	HermesName:         {"0.23.3"},
	KimiName:           {"2.7.2"},
	MuseName:           {"1.4.25"},
	OpenCodeName:       {"2.3.2"},
	PiName:             {"1.6.0"},
	QwenCodeName:       {"0.28.4"},
}

// lostOn is lost as a run of harness on release says it: its own word on a
// release measured ([lostReleases]), and on any other, or one that could not be
// told, that its lost requests were not read. A run that left no record of its
// session (started false) ran no harness.
func lostOn(harness, release string, started bool, lost types.SpendGapWhy) types.SpendGapWhy {
	if measured, reads := lostReleases[harness]; !reads || !started || slices.Contains(measured, release) {
		return lost
	}
	return types.SpendWhyLostUnread
}

// lostShort is result, as charged, marked short for why, "" where no request of
// the run's was lost; a gap of its own names more, and stands. A run charged
// nothing asked for nothing, so lost requests unread leave it none short.
func lostShort(result sandbox.Result, why types.SpendGapWhy) sandbox.Result {
	if why == "" || result.SpendGap != "" || why == types.SpendWhyLostUnread && result.InputTokens+result.OutputTokens == 0 {
		return result
	}
	result.SpendGap, result.SpendGapWhy = shortBy(runSpend{input: result.InputTokens, output: result.OutputTokens}, why)
	return result
}
