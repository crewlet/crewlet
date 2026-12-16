package executor

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A CODEX RUN IS KEPT OPEN UNTIL ITS SUB-AGENTS ARE DONE. Codex 0.171.0's
// spawn_agent always runs the sub-agent's thread beside its parent's, and
// `exec --remote` returns once the run's own turn completes, a sub-agent still
// working on the app-server, whose answer reaches the model only in a later
// request of its parent (measured: never, where the script then stopped the
// server and killed it mid-request). So the run's harness is [codexRun]: exec,
// then the note helper's codex-settle until every thread the run's spawned is
// idle on the app-server's own status, then one more turn on the run's thread,
// whose first request carries each result (measured), its answer the run's.
// The app-server's record cannot tell a result the model already took from
// one it never got, so a run that spawned any always takes that turn.

// CodexSettled is where a run's script keeps codex-settle's count, `spawned
// <n> active <m>`, written once it has read the run's sub-agent threads.
func (p Paths) CodexSettled() string { return p.WorkDir() + "/codex-settled" }

// CodexFollowUp is the brief of the turn a run takes once its sub-agents'
// threads are idle ([codexSubagentsFollowUp]).
func (p Paths) CodexFollowUp() string { return p.WorkDir() + "/codex-follow-up" }

// codexSubagentsFollowUp is that turn's brief: Crewlet's words, which ask the
// model to answer on the results the turn's request carries.
const codexSubagentsFollowUp = "Your sub-agents have finished, and their results are above. " +
	"Give your final answer to the task, including what they found."

// codexSubagentsEvent is the type of the line a run's script adds to its
// stream once its harness is over: codex-settle's count of the run's sub-agent
// threads and of those still working as the run ended.
const codexSubagentsEvent = "crewlet.subagents"

// codexRun defines the script's `codexrun`, the run's harness under the end
// protocol ([launchHarness]): `exec --remote` on the run's thread, its brief
// on the script's stdin; then, where that turn completed with no cap fired,
// codex-settle until the run's sub-agent threads are idle, and where the run
// spawned any, `exec --remote resume` of the thread on
// [codexSubagentsFollowUp], its status the run's. A TERM, an end's, ends
// whichever runs, as the end protocol ends a harness.
func codexRun(paths Paths) string {
	q := shellword.Quote
	sock := q("unix://" + paths.CodexSocket())
	settle := q(paths.CodexNoteHelper()) + " -adapter codex-settle -socket " + q(paths.CodexSocket()) +
		" -thread-file " + q(paths.CodexThread())
	settled, follow := q(paths.CodexSettled()), q(paths.CodexFollowUp())
	return fmt.Sprintf(`codexrun() { cp=; trap 'end "$cp" again; exit 143' TERM
exec 3<&0
codex exec --json --remote %[1]s "$@" - <&3 3<&- & cp=$!
exec 3<&-
wait "$cp"; c=$?
if [ "$c" = 0 ] && [ ! -s %[2]s ]; then
thread || :
%[3]s > %[4]s.next & cp=$!
if wait "$cp" && mv -f %[4]s.next %[4]s && grep -q '^spawned [1-9]' %[4]s; then
printf '%%s\n' %[5]s > %[6]s && { codex exec --json --remote %[1]s resume "$(cat %[7]s)" - < %[6]s & cp=$!; wait "$cp"; c=$?; }
fi
fi
exit "$c"; }
`, sock, q(paths.CodexCapFired()), settle, settled, q(codexSubagentsFollowUp), follow, q(paths.CodexThread()))
}

// codexSettledLine is the part of a run's script, once its harness is over and
// before its app-server stops, that adds codex-settle's count to the stream
// ([codexSubagentsEvent]): the harness's own, or, where it took none (an end,
// a failed or capped turn), the threads read once as they stand.
func codexSettledLine(paths Paths) string {
	q := shellword.Quote
	settled := q(paths.CodexSettled())
	return fmt.Sprintf(`if [ -s %[1]s ] && [ -x %[2]s ]; then [ -s %[3]s ] || %[2]s -adapter codex-settle -once -socket %[4]s -thread-file %[1]s > %[3]s; sed -n 's/^spawned \([0-9][0-9]*\) active \([0-9][0-9]*\)$/{"type":"%[5]s","spawned":\1,"active":\2}/p' %[3]s 2> /dev/null; fi
`, q(paths.CodexThread()), q(paths.CodexNoteHelper()), settled, q(paths.CodexSocket()), codexSubagentsEvent)
}
