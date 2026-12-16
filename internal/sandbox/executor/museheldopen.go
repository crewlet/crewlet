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

// museHeldJudge is the awk that answers whether a background shell alone holds
// Muse open (exit 0), reading the main thread's session.jsonl (main, past its
// first skip lines) and each child's, named on stdin: the main thread's last
// run ended (a runtime.session terminal) with no request after it; every
// child's records end on a terminal before it, so its result reached that
// run; and a shell the model ran in the background still works, its output's
// chunk `background_running` with no `terminal_status` of the same exec after
// it. recorded_at reads as awk's double, whole to 2^53 microseconds.
const museHeldJudge = `function at(l) { if (match(l, /"recorded_at":[0-9]+/)) return substr(l, RSTART + 14, RLENGTH - 14) + 0; return 0 }
function exec(l) { if (match(l, /chunk_id\\": \\"exec-[0-9]+-/)) return substr(l, RSTART, RLENGTH); return "" }
BEGIN {
	n = 0; ended = 0; asked = 0
	while ((getline l < main) > 0) {
		if (++n <= skip) continue
		if (l ~ /"payload_type":"runtime.session"/ && l ~ /"kind":"terminal"/) ended = at(l)
		else if (l ~ /"kind":"model_input_trace_recorded"/) asked = at(l)
		e = exec(l)
		if (e != "" && l ~ /execution_state\\": \\"background_running/) shell[e] = 1
		else if (e != "" && l ~ /terminal_status\\"/) delete shell[e]
	}
	if (ended == 0 || asked > ended) exit 1
	working = 0
	for (e in shell) working++
	if (working == 0) exit 1
	while ((getline path) > 0) {
		last = 0
		while ((getline l < path) > 0) {
			if (l ~ /"payload_type":"runtime.session"/ && l ~ /"kind":"terminal"/) last = at(l)
			else if (l ~ /"kind":"model_input_trace_recorded"/) last = 0
		}
		close(path)
		if (last == 0 || last > ended) exit 1
	}
	exit 0
}`

// museHeldOpen is the part of a Muse Code run's script that defines
// `museheld`, the judge over the session the live count's pointer names
// ([Paths.CountRecord]), and `museshells`, which the launch runs once Muse
// has started ([launchWatched]): every [museHeldPoll] seconds while Muse runs
// and no end is under way, Muse ended through its own end once museheld holds,
// [Paths.MuseHeldOpen] then written where it went within the end's grace.
func museHeldOpen(paths Paths) string {
	q := shellword.Quote
	pointer := q(paths.CountRecord())
	return fmt.Sprintf(`museheld() { hm=$(sed -n 1p %[1]s 2> /dev/null); hs=$(sed -n 2p %[1]s 2> /dev/null); [ -n "$hm" ] || return 1; find "${hm%%/session.jsonl}/subagent" -type f -name session.jsonl 2> /dev/null | awk -v main="$hm" -v skip="${hs:-0}" %[2]s; }
museshells() { while [ -z "$endhalted" ] && kill -0 "$harness" 2> /dev/null; do if museheld; then end "$harness" && : > %[3]s; return 0; fi; sleep %[4]s; done; }
`, pointer, q(museHeldJudge), q(paths.MuseHeldOpen()), museHeldPoll)
}
