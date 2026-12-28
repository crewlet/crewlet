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
// only the marks leave it, and the script removes it, with any that a run killed
// before it could has left.

// QwenDebugDir is where Qwen Code writes its debug log, a file a session, where
// QWEN_DEBUG_LOG_FILE is on. No setting moves it apart from the sessions.
func (p Paths) QwenDebugDir() string { return p.QwenDir() + "/debug" }

// QwenDebugged is the sessions, one a line, whose debug log a run has Qwen Code keep
// in a directory not known to lie in the box's home, each written before Qwen Code
// starts, so the clear removes the log of a run killed first ([qwenDebuggedGone]).
// KEPT BY THE CLEAR ([keptRecords]) till each log is known gone.
func (p Paths) QwenDebugged() string { return p.WorkDir() + "/qwen-debugged" }

// qwenOwnLogGone is the shell functions `qrown SESSION`, which removes that session's
// debug log, and `latest` where it leads there, and `qrkept`, which does it for each
// session [Paths.QwenDebugged] names and removes the record once every log is known
// gone: outside the home, a directory not there now may be back, its log in it. A
// record that is no file, or a line naming no session, is none. A session carried to
// another box over the same directory loses the log that box is writing as this one's
// clear runs: one recall log, never a person's file.
func qwenOwnLogGone(paths Paths) string {
	dir, at := shellword.Quote(paths.QwenDebugDir()), shellword.Quote(paths.QwenDebugged())
	return `qrown() { rm -f ` + dir + `/"$1".txt; case $(readlink ` + dir + `/latest 2> /dev/null) in "$1".txt | */"$1".txt) rm -f ` + dir + `/latest;; esac; }
qrkept() { qru=; if [ -f ` + at + ` ] && [ ! -L ` + at + ` ]; then while IFS= read -r qro; do case $qro in '' | *[!0-9A-Za-z_-]*) continue;; esac
qrown "$qro"; if [ -d ` + dir + ` ] && [ -x ` + dir + ` ]; then [ ! -e ` + dir + `/"$qro".txt ] && [ ! -L ` + dir + `/"$qro".txt ]; else [ ! -d ` + dir + ` ] && crinhome ` + dir + `; fi || qru=1
done < ` + at + `; fi; [ -n "$qru" ] || rm -f ` + at + ` || :; }`
}

// qwenDebuggedGone is the shell removing the debug logs [Paths.QwenDebugged] names.
func qwenDebuggedGone(paths Paths) string {
	return homeInsideShell(paths.Home) + qwenOwnLogGone(paths) + "\nqrkept"
}

// qwenRecallStart is the part of a run's script that has Qwen Code keep its
// debug log: qr says it is kept, ql is the session's, qp its lines before the run,
// and qm a memory the run started with, one to recall. A box whose own environment
// has the log on keeps its files; any other's are the run's to remove, by qrgone
// now and, where this run keeps one (qd), however it ends ([qwenCheckoutsGate]).
// A directory that is a link goes as one, never what it names. IN A DIRECTORY NOT
// KNOWN TO LIE IN THE HOME ONLY THIS SESSION'S LOG GOES: the others there are a
// person's or another box's. qrmark records the session first ([Paths.QwenDebugged]).
func qwenRecallStart(paths Paths) string {
	q := shellword.Quote
	dir, home, at := q(paths.QwenDebugDir()), "crinhome "+q(paths.QwenDir()), q(paths.QwenDebugged())
	return bareReleaseShell("qr") + `case "$qr" in ` + strings.Join(lostReleases[QwenCodeName], "|") + `) ;; *) qr= ;; esac
` + homeInsideShell(paths.Home) + qwenOwnLogGone(paths) + `
qrmark() { ` + home + ` || printf '%s\n' "$s" >> ` + at + `; }
qrgone() { qd=; if ! ` + home + `; then qrown "$s"; qrkept; elif [ -L ` + dir + ` ]; then rm -f ` + dir + `; else rm -f ` + dir + `/*.txt ` + dir + `/latest; rmdir ` + dir + ` 2> /dev/null || :; fi; }
qb=${` + qwenMemoryBase + `:-}; [ -n "$qb" ] || qb=` + q(paths.QwenMemoryDir()) + `
qd= qp=0 ql=` + dir + `/"$s".txt qm=$(find "$qb"/ "$qb"/memories/ "$qb"/projects/ "$qb"/projects/*/memory/ -type f -name '*.md' ! -name MEMORY.md 2> /dev/null | head -n 1)
case "$(printf %s "${QWEN_DEBUG_LOG_FILE-}" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')" in
''|0|false|off|no) qrgone; [ -z "$qr" ] || ! qrmark || { qd=1; export QWEN_DEBUG_LOG_FILE=1; };;
*) [ ! -f "$ql" ] || qp=$(wc -l < "$ql" | tr -d ' ');; esac
`
}

// qwenRecallWords reads the session's new records ([qwenNewLines]) and then the
// debug log's lines, and prints the marks of a recall given up ([sideMark]) and of
// one lost and sent again ([lostRequestMark]).
//
// EACH FAILED REQUEST IS ONE LINE IN THE LOG, WHOSEVER IT WAS, and one record of the
// session's where it was the main agent's or a subagent's, retried or not: so those
// the records lack are the recall's ([qwenLost] marks the others), one refused with
// a status or never connected left out of both. One the run's stop cut off is in
// neither; one whose sign-in had expired is in the records alone, never sent.
// `Retry aborted by signal` is a recall given up as it waited to send again: after
// a refusal it bills nothing, after a connection that broke it leaves the last one
// unanswered. The other two are one cut off before its reply and inside it.
const qwenRecallWords = `function over() { if (e) l += t; e = 0 }
/` + unreadRecordERE + `/ { u = 1; next }
/^[{].*"event.name":"qwen-code.api_error"/ { if (!/"status_code":/ && !/ECONNREFUSED|ENOTFOUND|EAI_AGAIN|login credentials are no longer valid/) c++; next }
/^[0-9T:.Z-]+ \[[A-Z]+\] / { over() }
/^[0-9T:.Z-]+ \[[A-Z]+\] \[OPENAI_ERROR\] / { e = 1; t = !/ECONNREFUSED|ENOTFOUND|EAI_AGAIN/ }
e && /statusCode: / { t = 0 }
/^[0-9T:.Z-]+ \[[A-Z]+\] \[AUTO_MEMORY_RECALL\] (\[trace_id=[^]]*\] )?Model-driven auto-memory recall failed; using heuristic fallback\. / {
  if (/ Error: Request was aborted\.$/ || / TypeError: Value of "this" must be of DOMException$/) side = 1
  else if (t && / Error: Retry aborted by signal$/) g++
}
`

// qwenRecallRead is the part of a run's script that reads, once its harness is
// over, whether a recall was given up or lost ([qwenRecallWords]), where the run
// added to its chat file (cf, past its line n). Where the log was not kept or is
// gone, a run that started with a memory may have asked for one: on a release not
// measured that is [sideUnreadMark], on one measured [recallLogMissingMark]. Then
// the log's files go. unreadRecordShell and [qwenNewLines] are its caller's.
func qwenRecallRead() string {
	q := shellword.Quote
	say := func(mark string) string { return `printf '\n%s\n' ` + q(mark) }
	return `if [ -n "$cf" ] && [ -n "$(crpast "${n:-0}" "$cf" | tail -n 1)" ]; then
if [ -n "$qr" ] && crthere "$ql"; then { qwnew; ! crrecord "$ql" || crpast "$qp" "$ql"; } | awk ` +
		q(qwenRecallWords+`END { over(); l -= c; if (g > 0 && l > 0) { side = 1; l -= g }; if (u) print "\n" `+awkString(lostUnreadMark)+
			`; if (l > 0) print "\n" `+awkString(lostRequestMark)+`; if (side) print "\n" `+awkString(sideMark)+` }`) + `
elif [ -n "$qm" ]; then
if [ -n "$qr" ]; then ` + say(recallLogMissingMark) + `; else ` + say(sideUnreadMark) + `; fi; fi; fi
[ -z "$qd" ] || qrgone
`
}
