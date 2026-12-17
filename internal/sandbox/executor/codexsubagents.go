package executor

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A CODEX RUN IS KEPT OPEN UNTIL ITS SUB-AGENTS' ANSWERS REACH IT. Codex
// 0.171.0's `exec --remote` returns once the run's own turn completes, a
// spawned sub-agent still working on the app-server, whose answer reaches the
// model only in a later request of its parent (measured: never, where the
// script then stopped the server). So the run's harness is [codexRun]: exec,
// then codex-settle until every thread the run spawned is idle, then, while a
// result reached no request, one more turn on the run's thread, whose first
// request carries it (measured), its answer the run's; again while each turn
// delivers one of them (one that delivered none would again: the run ends
// there, marked). A cap, an end, the deadline or the cap's watch ends it.

// CodexSettled is where a run's script keeps codex-settle's count, `spawned
// <n> active <m> undelivered <u> responses <r>`, once it has read the run's
// sub-agent threads.
func (p Paths) CodexSettled() string { return p.WorkDir() + "/codex-settled" }

// CodexUndelivered is where a run's codex-settle keeps the sub-agent threads it
// last found undelivered, for the next to say how many a further turn
// delivered ([codexRun]).
func (p Paths) CodexUndelivered() string { return p.WorkDir() + "/codex-undelivered" }

// CodexFollowUp is the brief of the turn a run takes once its sub-agents'
// threads are idle ([codexFollowUpHead]).
func (p Paths) CodexFollowUp() string { return p.WorkDir() + "/codex-follow-up" }

// codexFollowUpHead and codexFollowUpTail are that turn's brief, Crewlet's
// words, around the threads codex-settle last found undelivered
// ([Paths.CodexUndelivered]): Codex puts a result in front of the model in
// the turn's request (measured), but writes none for a child given more work
// since its last (send_input), whose newest wait_agent returns at once
// (measured); the turn's answer is the run's, so it asks for the final
// answer in their light, never for more work.
const (
	codexFollowUpHead = "Your sub-agents have finished. Their results are above; where the newest result of " +
		"one of these agents is not, call wait_agent on it to read it: "
	codexFollowUpTail = ". Then give your final answer to the task, including what they found."
)

// codexFurtherEvent and codexFurtherFailedEvent are the lines a run's script
// adds to its stream before each further turn ([codexRun]) and after one that
// failed. THE FURTHER TURN IS THE ENGINE'S DELIVERY, never the main agent's
// work: one that fails leaves the run its last answer and that answer's
// status ([codexEvents.furtherFailed]), marked, and the loop ends.
const (
	codexFurtherEvent       = "crewlet.further_turn"
	codexFurtherFailedEvent = "crewlet.further_turn_failed"
)

// codexSubagentsEvent is the type of the line a run's script adds to its
// stream once its harness is over: codex-settle's count of the run's sub-agent
// threads, those still working and those whose result reached no request.
const codexSubagentsEvent = "crewlet.subagents"

// codexRun defines the script's `codexrun`, the run's harness under the end
// protocol ([launchHarness]): `exec --remote` on the run's thread, its brief
// on the script's stdin; then, while its last turn completed with no cap fired
// and both the run's responses its records state and its turns (nt, each at
// least one request, so a provider stating no usage cannot pass it) are
// under its cap (limit, 0 none: a further turn's request would take it
// past), codex-settle until the run's sub-agent threads
// are idle and, where a result reached no request (after a further turn, ft,
// only where that turn delivered one, sd), `exec --remote resume` of the thread on
// its brief ([codexFollowUpHead]) ([codexFurtherEvent]); the status of
// the last turn that did not fail is the run's. A TERM, an end's, ends
// whichever runs, as the end protocol ends a harness.
func codexRun(paths Paths, limit int) string {
	q := shellword.Quote
	sock := q("unix://" + paths.CodexSocket())
	settled, follow, pointer := q(paths.CodexSettled()), q(paths.CodexFollowUp()), q(paths.CountRecord())
	return fmt.Sprintf(`codexrun() { cp=; trap 'end "$cp" again; exit 143' TERM
exec 3<&0
codex exec --json --remote %[1]s "$@" - <&3 3<&- & cp=$!
exec 3<&-
wait "$cp"; c=$?; ft=; nt=1; rm -f %[14]s
while [ "$c" = 0 ] && [ ! -s %[2]s ]; do
thread || :; rollout || :
%[3]s -rollout "$(sed -n 1p %[7]s)" -after "$(sed -n 2p %[7]s)" -undelivered %[14]s > %[4]s.next & cp=$!
wait "$cp" && mv -f %[4]s.next %[4]s && read -r _ _ _ _ _ su _ sr _ sd < %[4]s || break
{ %[11]s && [ "$su" -gt 0 ]; } && { [ -z "$ft" ] || { %[13]s && [ "$sd" -gt 0 ]; }; } && { [ %[8]d = 0 ] || { %[12]s && [ "$sr" -lt %[8]d ] && %[16]s && [ "$nt" -lt %[8]d ]; }; } || break
ft=1
{ printf '%%s' %[5]s; tr '\n' ' ' < %[14]s | sed 's/ *$//'; printf '%%s\n' %[15]s; } > %[6]s && printf '{"type":"%[9]s"}\n' && { codex exec --json --remote %[1]s resume "$tid" - < %[6]s & cp=$!; wait "$cp"; fc=$?; nt=$((nt + 1)); }
[ "$fc" = 0 ] || { printf '{"type":"%[10]s"}\n'; break; }
done
exit "$c"; }
`, sock, q(paths.CodexCapFired()), codexSettle(paths), settled, q(codexFollowUpHead), follow, pointer, limit,
		codexFurtherEvent, codexFurtherFailedEvent, countHeld("su"), countHeld("sr"), countHeld("sd"),
		q(paths.CodexUndelivered()), q(codexFollowUpTail), countHeld("nt"))
}

// codexSettle is the note helper's codex-settle on the run's app-server and
// thread ([codexRun]).
func codexSettle(paths Paths) string {
	q := shellword.Quote
	return q(paths.CodexNoteHelper()) + " -adapter codex-settle -socket " + q(paths.CodexSocket()) +
		" -thread-file " + q(paths.CodexThread())
}

// codexSettledLine is the part of a run's script, once its harness is over and
// before its app-server stops, that reads the run's sub-agent threads once as
// they stand, an end's, a failed or capped turn's included, and adds the count
// to the stream ([codexSubagentsEvent]).
func codexSettledLine(paths Paths) string {
	q := shellword.Quote
	settled, pointer := q(paths.CodexSettled()), q(paths.CountRecord())
	return fmt.Sprintf(`if [ -s %[1]s ] && [ -s %[2]s ] && [ -x %[3]s ]; then %[4]s -once -rollout "$(sed -n 1p %[2]s)" -after "$(sed -n 2p %[2]s)" > %[5]s; sed -n 's/^spawned \([0-9][0-9]*\) active \([0-9][0-9]*\) undelivered \([0-9][0-9]*\) responses [0-9][0-9]*$/{"type":"%[6]s","spawned":\1,"active":\2,"undelivered":\3}/p' %[5]s 2> /dev/null; fi
`, q(paths.CodexThread()), pointer, q(paths.CodexNoteHelper()), codexSettle(paths), settled, codexSubagentsEvent)
}
