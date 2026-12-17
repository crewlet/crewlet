package executor

import (
	"strings"

	"github.com/crewlet/crewlet/internal/shellword"
)

// QWEN CODE ASKS A MODEL WHICH MEMORIES TO RECALL beside its run's first request,
// and goes on without the answer where the main reply comes first, 30 seconds
// pass, or the run is stopped. The vendor had that request, and neither the
// stream, the chat file nor the usage line names one unanswered, nor one whose
// connection broke and that was sent again (measured on 0.28.4). Its debug log
// alone does, so a run keeps one and reads off it whether either happened.
//
// THE LOG GOES WITH THE RUN. It may hold a vendor's own error text, and nothing
// bounds what another release writes there, so it is on for [lostReleases] alone,
// only the marks leave it, and the script removes it.

// QwenDebugDir is where Qwen Code writes its debug log, a file a session, where
// QWEN_DEBUG_LOG_FILE is on. No setting moves it apart from the sessions.
func (p Paths) QwenDebugDir() string { return p.QwenDir() + "/debug" }

// qwenRecallStart is the part of a run's script that has Qwen Code keep its
// debug log: qr says it is kept, ql is the session's, and qp its lines before
// the run. A box whose own environment has the log on keeps its files; else they
// are the run's to remove (qd), by qrgone however it ends ([qwenCheckoutsGate]),
// all but those listed here (qb), and one an earlier run of the session was
// killed before removing goes now.
func qwenRecallStart(paths Paths) string {
	q := shellword.Quote
	dir := q(paths.QwenDebugDir())
	return bareReleaseShell("qr") + `case "$qr" in ` + strings.Join(lostReleases[QwenCodeName], "|") + `) ;; *) qr= ;; esac
qd= qb= qp=0 ql=` + dir + `/"$s".txt
if [ -n "$qr" ]; then case "$(printf %s "${QWEN_DEBUG_LOG_FILE-}" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')" in
''|0|false|off|no) rm -f "$ql"; qd=1 qb=$(ls ` + dir + ` 2> /dev/null); export QWEN_DEBUG_LOG_FILE=1;;
*) [ ! -f "$ql" ] || qp=$(wc -l < "$ql" | tr -d ' ');; esac; fi
qrgone() { qd=; for qf in ` + dir + `/*.txt; do case "
$qb
" in *"
${qf##*/}
"*) ;; *) rm -f "$qf";; esac; done
[ ! -L ` + dir + `/latest ] || [ -e ` + dir + `/latest ] || rm -f ` + dir + `/latest; rmdir ` + dir + ` 2> /dev/null || :; }
`
}

// qwenRecallWords reads the chat file's new lines and then the debug log's, and
// prints the marks of a recall given up ([sideMark]) and of one lost and sent
// again ([lostRequestMark]).
//
// A RECALL REFUSED AND THEN GIVEN UP BILLS NOTHING, and ends `Retry aborted by
// signal` as the wait to send it again is cut; after a connection that broke, the
// same words leave that one unanswered. The other two are a request cut off
// before its reply and inside it. A LOST REQUEST'S RETRY NAMES NO OWNER in the
// log, so the main agent's and its subagents', which the chat file has, are
// taken off ([qwenLost] marks those).
const qwenRecallWords = `/` + unreadRecordERE + `/ { u = 1; next }
/^[{].*"event.name":"qwen-code.api_error"/ { if (!/"status_code":/ && !/ECONNREFUSED|ENOTFOUND|EAI_AGAIN/) c++; next }
/^[0-9T:.Z-]+ \[[A-Z]+\] \[RETRY\] / { r = t = /Attempt [0-9]+ failed\. Retrying/; next }
r && /transportCode: '(ECONNREFUSED|ENOTFOUND|EAI_AGAIN)'/ { t = 0 }
r && /^[}]/ { r = 0; l += t }
/^[0-9T:.Z-]+ \[[A-Z]+\] \[AUTO_MEMORY_RECALL\] (\[trace_id=[^]]*\] )?Model-driven auto-memory recall failed; using heuristic fallback\. / {
  if (/ Error: Request was aborted\.$/ || / TypeError: Value of "this" must be of DOMException$/) side = 1
  else if (t && / Error: Retry aborted by signal$/) { side = 1; l-- }
  t = 0
}
`

// qwenRecallRead is the part of a run's script that reads, once its harness is
// over, whether a recall was given up or lost ([qwenRecallWords]), where the run
// added to its chat file (cf, past its line n). Where the log was not kept or is
// gone, a box that holds a memory may have asked for one: on a release not
// measured that is [sideUnreadMark], on one measured a record unread. Then the
// log's files go. unreadRecordShell is its caller's.
func qwenRecallRead(paths Paths) string {
	q := shellword.Quote
	say := func(mark string) string { return `printf '\n%s\n' ` + q(mark) }
	return `if [ -n "$cf" ] && [ -n "$(crpast "${n:-0}" "$cf" | tail -n 1)" ]; then
if [ -n "$qr" ] && crthere "$ql"; then { crpast "${n:-0}" "$cf"; ! crrecord "$ql" || crpast "$qp" "$ql"; } | awk ` +
		q(qwenRecallWords+`END { if (u) print "\n" `+awkString(lostUnreadMark)+`; if (l > c) print "\n" `+awkString(lostRequestMark)+
			`; if (side) print "\n" `+awkString(sideMark)+` }`) + `
elif [ -n "$(find ` + q(paths.QwenMemoryDir()) + ` -type f -name '*.md' ! -name MEMORY.md 2> /dev/null | head -n 1)" ]; then
if [ -n "$qr" ]; then ` + say(lostUnreadMark) + `; else ` + say(sideUnreadMark) + `; fi; fi; fi
[ -z "$qd" ] || qrgone
`
}
