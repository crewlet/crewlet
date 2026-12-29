package executor

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A MUSE RUN HELD OPEN BY A BACKGROUND SHELL ALONE IS ENDED. Muse Code 1.4.25
// keeps its exec open while a shell the model ran in the background works
// (`sleep 100000`, alone or beside a child, held one to its end request,
// measured), though the main thread had answered and every child's result had
// reached it. So while Muse runs, the script reads the session's records once a
// second ([museHeldOpen]) and, once the main thread's run has ended after
// every child's and only a background shell still works, ends Muse through its
// own end (SIGTERM, which writes its records), the run's status then its
// answer's: every result reached the main agent, so nothing is cut.

// MuseHeldOpen is the marker a Muse Code run's script writes once it ended
// Muse because a background shell alone held it open ([museHeldOpen]).
func (p Paths) MuseHeldOpen() string { return p.WorkDir() + "/muse-held-open" }

// museHeldPoll is how often the script reads whether a background shell alone
// holds Muse open: once a second, one awk over the session's records, so a run
// so held keeps its seat and box a second at most.
const museHeldPoll = "1"

// museEndGrace is how many [museHeldPoll]s the script waits, once the engine
// told the run it is over, for the ended run's report on Muse's stdout, a
// `run.terminal` record past the end's mark ([museReported]), before it ends
// Muse anyway. The hook marks the end before Muse ends its turn, so an end at
// once can cut the report and lose the answer (1 run in 14). Muse 1.4.25 wrote
// it 108-174 ms after the mark in 12 of 12 runs (measured); 5 s is over 25
// times that, and bounds how long a Muse that waits on a sub-agent, never
// reporting, keeps its seat past the end.
const museEndGrace = "5"

// museReported is the start of the stdout record Muse ends its run's report
// with, completed or failed ([museEvents.Ended]). A model's words in any
// record are escaped, so only the record itself holds it.
const museReported = `"payload_type":"run.terminal.`

// THE RUN THE ENGINE ENDED IS THE FIRST REPORT PAST THE END'S MARK, never the
// newest run: a sub-agent's result that arrives once the ended run reported
// starts another run of Muse's own, one the end never chose (measured on
// 1.4.25: 6 of 8 runs whose sub-agent's result came 0.1-0.8 s after the end).
// The mark's first line is Muse's stdout size as the hook marked it
// (internal/notehelper's markEnded), its agent resting there, so an earlier
// run's report lies before it and the ended run's past it. `musepast` prints
// the stdout past it, nothing where the mark holds no size: `tail -c +SIZE`
// reads from the last byte before the mark, the break ending the record
// before, so no sum is taken.

// museEndedEvent is the type of the line a run's script adds to its stream
// once Muse has exited, where the engine ended the run: the ended run's
// report ([museEndedReport]), wrapped as `{"payload_type":…,"line":<it>}`.
const museEndedEvent = "crewlet.muse_ended"

// museEndedReport is the part of a run's script, once Muse has exited, that
// adds the ended run's report to its stream ([museEndedEvent]), the first past
// the end's mark: a later run's never replaces its answer ([museEvents.Line]).
func museEndedReport() string {
	return `musepast | grep -F ` + shellword.Quote(museReported) + ` | head -n 1 | ` +
		wrapRecordLines(`{"payload_type":"`+museEndedEvent+`","line":`) + "\n"
}

// museHeldJudge is the awk that answers whether a background shell alone holds
// Muse open (exit 0, printing the lines it read, which two polls must agree
// on), reading first each child's session.jsonl named on stdin, from its lines
// at the launch (lines, [Paths.MuseChildLines]: a child with none since, an
// earlier run's, is no child of this one), then the main thread's (past its
// first skip): every child's records end on a terminal before the main
// thread's last request, so that request took its result up (as
// [museEvents.subagentGap] judges it); that last run ended (a terminal) with
// no request after it; and a shell the model ran in the background works,
// its chunk `background_running` with no `terminal_status` of that exec
// after. recorded_at reads as awk's double, whole to 2^53 microseconds.
const museHeldJudge = `function at(l) { if (match(l, /"recorded_at":[0-9]+/)) return substr(l, RSTART + 14, RLENGTH - 14) + 0; return 0 }
function exec(l) { if (l ~ /"kind":"output"/ && match(l, /chunk_id` + museSays + `exec-[0-9]+-/)) return substr(l, RSTART, RLENGTH); return "" }
BEGIN {
	while ((getline l < lines) > 0) {
		c = l; sub(/^ */, "", c); f = c; sub(/ .*/, "", c); sub(/^[0-9]+ /, "", f)
		if (f != "total") before[f] = c + 0
	}
	latest = 0; read = 0
	while ((getline path) > 0) {
		last = 0; i = 0; mine = 0
		while ((getline l < path) > 0) {
			if (++i <= before[path]) continue
			mine = 1
			if (l ~ /"payload_type":"runtime.session"/ && l ~ /"kind":"terminal"/) last = at(l)
			else if (l ~ /"kind":"model_input_trace_recorded"/) last = 0
		}
		close(path)
		read += i
		if (!mine) continue
		if (last == 0) exit 1
		if (last > latest) latest = last
	}
	n = 0; ended = 0; asked = 0
	while ((getline l < main) > 0) {
		if (++n <= skip) continue
		if (l ~ /"payload_type":"runtime.session"/ && l ~ /"kind":"terminal"/) ended = at(l)
		else if (l ~ /"kind":"model_input_trace_recorded"/) asked = at(l)
		e = exec(l)
		if (e != "" && l ~ /execution_state` + museSays + `background_running/) shell[e] = 1
		else if (e != "" && l ~ /terminal_status\\"/) delete shell[e]
	}
	if (ended == 0 || asked > ended || latest >= asked) exit 1
	working = 0
	for (e in shell) working++
	if (working == 0) exit 1
	print n, read
	exit 0
}`

// museHeldOpen is the part of a Muse Code run's script that defines
// `museheld`, the judge over the session the live count's pointer names
// ([Paths.CountRecord]), `musepast`, and `museshells`, run once Muse has
// started ([launchWatched]): every [museHeldPoll] seconds while Muse runs and
// no end is under way, it ends Muse through its own end once museheld holds on
// two polls over the same lines (never on a half-written record or a child
// about to finish), then writes [Paths.MuseHeldOpen] where it went within the
// end's grace; and once the engine said the run is over ([Paths.HoldEnded])
// and the ended run reported ([museEndGrace]), as Muse waiting on a sub-agent
// never ends. No ask's mark is needed: 1.4.25 writes the main session nothing
// while a Stop hook blocks, and the run's terminal only after the Stop ending
// the turn, so museheld never holds mid-ask or within a note's turn (measured).
func museHeldOpen(paths Paths) string {
	q := shellword.Quote
	pointer := q(paths.CountRecord())
	return fmt.Sprintf(`museheld() { hm=$(sed -n 1p %[1]s 2> /dev/null); hs=$(sed -n 2p %[1]s 2> /dev/null); [ -n "$hm" ] || return 1; find "${hm%%/session.jsonl}/subagent" -type f -name session.jsonl 2> /dev/null | awk -v main="$hm" -v skip="${hs:-0}" -v lines=%[5]s %[2]s; }
musepast() { ho=$(sed -n 1p %[6]s 2> /dev/null); [ -n "${ho##*[!0-9]*}" ] && tail -c +"$ho" %[9]s 2> /dev/null; }
museshells() { hp=; hg=0; while [ -z "$endhalted" ] && kill -0 "$harness" 2> /dev/null; do if [ -s %[6]s ]; then if [ "$hg" -ge %[7]s ] || musepast | grep -qF %[8]s; then end "$harness" && : > %[3]s; return 0; fi; hg=$((hg + 1)); elif hn=$(museheld); then if [ "$hn" = "$hp" ]; then end "$harness" && : > %[3]s; return 0; fi; hp=$hn; else hp=; fi; sleep %[4]s; done; }
`, pointer, q(museHeldJudge), q(paths.MuseHeldOpen()), museHeldPoll, q(paths.MuseChildLines()), q(paths.HoldEnded()),
		museEndGrace, q(museReported), q(Muse{}.Output(paths).Stdout))
}
