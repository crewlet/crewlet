package executor

import (
	"path"

	"github.com/crewlet/crewlet/internal/shellword"
)

// claudeLostFloor is the oldest Claude Code release a run is started with its debug
// log on: 2.1.143, the oldest measured to take `--debug-file` and to keep it at the
// level CLAUDE_CODE_DEBUG_LOG_LEVEL names. An option a release doesn't know ends the run.
const claudeLostFloor = "2.1.143"

// THE LOG IS READ BY THE FORM OF ITS LINES, ON EVERY RELEASE: a list of releases is
// behind as soon as one ships. A line opens with its time and its level, and a message
// with a line's end in it is one JSON string ([claudeLogOpens]), so what a server
// answered never opens one. Only that a line of a form stands there is said, since a
// line may hold a server's own words. Measured on 2.1.143, 2.1.163, 2.1.267, 2.1.310,
// 2.1.330 and 2.1.358, a sub-agent's requests as the main thread's.
const (
	claudeLogLine  = `^[0-9][0-9T:.Z-]* \[[A-Z]*\] `
	claudeLogOpens = claudeLogLine + `"*`

	claudeAttempt      = `API error (attempt [0-9]*/[0-9]*): `
	claudeStreamAgain  = `Stream .* retrying streaming ([0-9]`
	claudeUnstreamed   = `Error streaming, falling back to non-streaming mode: `
	claudeStreamStatus = `Mid-stream [0-9]`
)

// claudeLostLine matches a request that ended with no HTTP status and was sent again:
// an attempt that names none (`undefined Request timed out.`, or an empty answer in
// words alone), and a stream begun anew, whatever broke the first off. One refused
// names its status there, a number. claudeLastAttempt matches those never sent again:
// the last attempt, and one its run aborted.
const (
	claudeLostLine    = claudeLogOpens + `\(` + claudeAttempt + `[^0-9]\|` + claudeStreamAgain + `\|` + claudeUnstreamed + `[^0-9]\)`
	claudeLastAttempt = claudeLogOpens + `API error (attempt \(\([0-9]*\)/\2): \|[0-9]*/[0-9]*): undefined Request was aborted\)`
)

// claudeResentLine matches any request sent again, a refused one too ([lostHeardMark]).
// claudeRequestLine matches a line that opens as one on a failed request does, and
// claudeKnownLine those of them in a form this build knows: any other may say a loss
// in words of its own ([lostUnwordedMark]).
const (
	claudeResentLine = claudeLogOpens + `\(` + claudeAttempt + `\|` + claudeStreamAgain + `\|` + claudeUnstreamed + `\|` +
		claudeStreamStatus + `\)`
	claudeRequestLine = claudeLogOpens + `\(API error (\|Stream \|Mid-stream \|Error streaming\)`
	claudeKnownLine   = claudeLogOpens + `\(` + claudeAttempt + `\|` + claudeStreamAgain + `\|` + claudeUnstreamed + `\|` + claudeStreamStatus +
		`\|Error streaming (non-streaming fallback disabled): \|Stream \(completed\|ended\|connection closed\) \)`
)

// claudeLogOn is the part of a run's script that starts its harness with the log on.
// THE SCRIPT MAKES THE FILE ITSELF: Claude Code makes none where it has nothing to
// write, so one gone at the end was taken away, by a run that cleared its temporary
// files, and may have told of a loss. dl is set while the log is to be read.
func claudeLogOn(p Paths) string {
	q := shellword.Quote
	return `if at ` + floorArgs(claudeLostFloor) + ` && mkdir -p ` + q(path.Dir(p.ClaudeDebugLog())) + ` && : > ` + q(p.ClaudeDebugLog()) +
		`; then dl=1; set -- "$@" --debug-file ` + q(p.ClaudeDebugLog()) + "; export CLAUDE_CODE_DEBUG_LOG_LEVEL=warn; fi\n"
}

// claudeLostRead is the part of a run's script that says what its log holds of a
// request lost, by marks alone, and nothing where the log was never on.
func claudeLostRead(p Paths) string {
	q, log := shellword.Quote, shellword.Quote(p.ClaudeDebugLog())
	say := func(mark string) string { return `printf '\n%s\n' ` + q(mark) }
	has := func(line string) string { return `LC_ALL=C grep -a -q -e ` + q(line) + ` ` + log }
	return `if [ -n "${dl-}" ]; then
[ -e ` + log + ` ] || [ -L ` + log + ` ] || ` + say(lostUnreadMark) + `
` + lostRequestRead(p.ClaudeDebugLog(), claudeLostLine, claudeLastAttempt) + `
if crplain ` + log + `; then
if ` + has(claudeResentLine) + `; then ` + say(lostHeardMark) + `; fi
if { [ -s ` + log + ` ] && ! ` + has(claudeLogLine) + `; } || [ -n "$(LC_ALL=C grep -a -e ` + q(claudeRequestLine) + ` ` + log +
		` | LC_ALL=C grep -a -v -e ` + q(claudeKnownLine) + ` | tr -d '\000' | head -c 1)" ]; then ` + say(lostUnwordedMark) + `; fi
fi
fi`
}
