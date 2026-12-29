package executor

import (
	"fmt"
	"strings"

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
// there, marked) and [codexDeliverySteps] are left. A cap, an end, the deadline
// or the cap's watch ends it.

// CodexSettled is where a run's script keeps codex-settle's count, `spawned
// <n> active <m> undelivered <u> steps <s>`, once it has read the run's
// sub-agent threads.
func (p Paths) CodexSettled() string { return p.WorkDir() + "/codex-settled" }

// CodexUndelivered is where a run's codex-settle keeps the sub-agent threads it
// last found undelivered, for the next to say how many a further turn
// delivered ([codexRun]).
func (p Paths) CodexUndelivered() string { return p.WorkDir() + "/codex-undelivered" }

// CodexFollowUp is the brief of the turn a run takes once its sub-agents'
// threads are idle ([codexFollowUpHead]).
func (p Paths) CodexFollowUp() string { return p.WorkDir() + "/codex-follow-up" }

// CodexHeld is where a held run keeps what codex-hold last answered, and
// CodexNote what the engine last had it say to its agent ([codexRun]).
func (p Paths) CodexHeld() string { return p.WorkDir() + "/codex-held" }

// CodexNote is [Paths.CodexHeld]'s note.
func (p Paths) CodexNote() string { return p.WorkDir() + "/codex-note" }

// asksHold implements [holdAsker]: codex-hold asks, where the run has a hold route.
func (Codex) asksHold() {}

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

// codexDeliverySteps is the steps a further turn needs left under the run's cap: a
// wait_agent, which its brief asks for, and the answer. ONE THE CAP ENDED WOULD TAKE
// THE RUN'S ANSWER WITH IT, so with fewer the run is over with the answer it has.
const codexDeliverySteps = 2

// codexFurtherEvent and codexFurtherFailedEvent are the lines a run's script
// adds to its stream before each further turn ([codexRun]) and after one that
// failed. THE FURTHER TURN IS THE ENGINE'S DELIVERY, never the main agent's
// work: one that fails leaves the run its last answer and that answer's
// status ([codexEvents.furtherFailed]), marked, and the loop ends.
const (
	codexFurtherEvent       = "crewlet.further_turn"
	codexFurtherFailedEvent = "crewlet.further_turn_failed"
)

// noteTurnEvent and noteTurnFailedEvent are the same lines, a held Hermes run's
// too ([hermesHeldRun]), for a turn that gives the main agent the engine's note,
// on the work it left running or a person's answer ([codexRun]): one that fails
// leaves the run as it stood before, marked as a note that did not reach the
// agent, not a delivery ([codexEvents.noteFailed]).
const (
	noteTurnEvent       = "crewlet.note_turn"
	noteTurnFailedEvent = "crewlet.note_turn_failed"
)

// holdLostEvent is the line a run's script adds where codex-hold found the
// app-server gone, or hermes-hold the gateway (their status [holdLostStatus]):
// the work the run held went with it, and the run fails saying so
// ([codexEvents.holdLost]).
const holdLostEvent = "crewlet.hold_lost"

// codexServerUnknownEvent is the line a held run's script adds where a turn
// failed and codex-alive could not tell whether the app-server still serves: its
// message is the helper's error, and the turn reads as failed on its own.
const codexServerUnknownEvent = "crewlet.server_unknown"

// holdLostStatus is codex-hold's and hermes-hold's status for a server gone
// (internal/notehelper's exitLost).
const holdLostStatus = 3

// codexSubagentsEvent is the type of the line a run's script adds to its
// stream once its harness is over: codex-settle's count of the run's sub-agent
// threads, those still working and those whose result reached no request.
const codexSubagentsEvent = "crewlet.subagents"

// codexRun defines the script's `codexrun`, the run's harness under the end
// protocol ([launchHarness]): `exec --remote` on the run's thread, its brief on
// stdin; then, while its last turn completed, no cap fired, and its steps and
// turns (nt) leave [codexDeliverySteps] of its cap (limit, 0 none), codex-settle until
// its sub-agents are idle and, where a result reached no request (after a further
// turn, ft, only where it delivered one, sd), `exec --remote resume` on it
// ([codexFollowUpHead], [codexFurtherEvent]). With hold, codex-hold asks first:
// `end` leaves the loop (a server stopped takes the rest, measured), `say` is
// the next turn's brief ([noteTurnEvent]), heard (sn) once it is over, a beat
// (bp) meanwhile; [holdLostStatus], or a note's turn said over running work (tk)
// failing with the server gone, fails the run ([holdLostEvent]). The last
// turn not failed gives the status, then [codexPasses] waits for its memory.
func codexRun(paths Paths, limit int, hold bool, wait codexMemoryWait) string {
	q := shellword.Quote
	sock := q("unix://" + paths.CodexSocket())
	settled, follow, pointer := q(paths.CodexSettled()), q(paths.CodexFollowUp()), q(paths.CountRecord())
	owed := q(paths.CodexUndelivered())
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	trap, brief, beat, beaten, given, lost := "", follow, "", "", "", ""
	turn := fmt.Sprintf(`printf '{"type":"%s"}\n'`, codexFurtherEvent)
	failed := fmt.Sprintf("'%s'", codexFurtherFailedEvent)
	if hold {
		trap, brief, failed = `end "$bp"; `, `"$bf"`, `"$tf"`
		// A NOTE'S TURN NAMES ITS NOTE, which Codex taking the turn puts in front
		// of the agent ([codexRead.holdSaid]); a further turn's names none.
		turn = `printf '{"type":"%s","said":%s}\n' "$te" "${ts:-0}"`
		beat = fmt.Sprintf(`%s -said "$sn" -working & bp=$!; `, codexAsks(paths))
		beaten, given = `; end "$bp"; bp=`, "\n[ \"$hw\" != say ] || sn=$hn"
		lost = codexTurnLost(paths)
	}
	line(`codexrun() { cp=; trap '%send "$cp" again; exit 143' TERM`, trap)
	line(`exec 3<&0`)
	line(`%scodex exec --json --remote %s "$@" - <&3 3<&- & cp=$!`, codexTurnDue(paths, wait), sock)
	line(`exec 3<&-`)
	line(`wait "$cp"; c=$?; ft=; nt=1; rm -f %s`, owed)
	if hold {
		line(`bp=; sn=0`)
	}
	line(`while [ "$c" = 0 ] && [ ! -s %s ]; do`, q(paths.CodexCapFired()))
	line(`thread || :; rollout || :`)
	if hold {
		held := q(paths.CodexHeld())
		capped := ""
		if limit > 0 {
			capped = fmt.Sprintf(` -limit %d -turns "$nt" -rollout "$(sed -n 1p %[2]s)" -after "$(sed -n 2p %[2]s)"`,
				limit, pointer)
		}
		line(`%s -said "$sn" -socket %s -thread-file %s -say %s%s > %s.next & cp=$!`,
			codexAsks(paths), q(paths.CodexSocket()), q(paths.CodexThread()), q(paths.CodexNote()), capped, held)
		line(`wait "$cp"; hc=$?; if [ "$hc" = %d ]; then printf '{"type":"%s"}\n'; break; fi`,
			holdLostStatus, holdLostEvent)
		line(`[ "$hc" = 0 ] && mv -f %[1]s.next %[1]s && read -r hw hn hk < %[1]s && [ "$hw" != end ] || break`, held)
		line(`bf=%s; te=%s; tf=%s; tk=${hk:-0}; ts=$hn`, q(paths.CodexNote()), noteTurnEvent, noteTurnFailedEvent)
		line(`if [ "$hw" != say ]; then`)
	}
	line(`%s -rollout "$(sed -n 1p %[2]s)" -after "$(sed -n 2p %[2]s)" -undelivered %[3]s > %[4]s.next & cp=$!`,
		codexSettle(paths), pointer, owed, settled)
	line(`wait "$cp" && mv -f %[1]s.next %[1]s && read -r _ _ _ _ _ su _ sr _ sd < %[1]s || break`, settled)
	line(`{ %s && [ "$su" -gt 0 ]; } && { [ -z "$ft" ] || { %s && [ "$sd" -gt 0 ]; }; } && { [ %[3]d = 0 ] || { %[4]s && [ "$sr" -lt %[6]d ] && %[5]s && [ "$nt" -lt %[6]d ]; }; } || break`,
		countHeld("su"), countHeld("sd"), limit, countHeld("sr"), countHeld("nt"), max(limit-codexDeliverySteps+1, 0))
	line(`ft=1`)
	line(`{ printf '%%s' %s; tr '\n' ' ' < %s | sed 's/ *$//'; printf '%%s\n' %s; } > %s || break`,
		q(codexFollowUpHead), owed, q(codexFollowUpTail), follow)
	if hold {
		line(`bf=%s; te=%s; tf=%s; tk=0; ts=0; fi`, follow, codexFurtherEvent, codexFurtherFailedEvent)
	}
	line(`%s; %s%scodex exec --json --remote %s resume "$tid" - < %s & cp=$!; wait "$cp"; fc=$?; nt=$((nt + 1))%s`,
		turn, beat, codexTurnDue(paths, wait), sock, brief, beaten)
	line(`[ "$fc" = 0 ] || { %sprintf '{"type":"%%s"}\n' %s; break; }%s`, lost, failed, given)
	line(`done`)
	b.WriteString(codexPasses(paths, wait))
	line(`exit "$c"; }`)
	return b.String()
}

// codexAsks is the note helper's codex-hold on the run's hold route and the
// record of its tries ([codexRun]).
func codexAsks(paths Paths) string {
	q := shellword.Quote
	return fmt.Sprintf(`%s=$(cat %s) %s -adapter codex-hold -hold-env %[1]s -tries %[4]s`, holdEnv,
		q(paths.HoldURL()), q(paths.CodexNoteHelper()), q(paths.HoldTries()))
}

// codexTurnLost is what a held run's script does on a turn that failed, before
// it says so as tf: A NOTE'S TURN THAT FAILED AS THE SERVER WENT took the work
// the note was said over (tk) with it, as codex-hold's lost status says; a turn
// over none, a delivery's, keeps its own failure. codex-alive dials the server:
// a dial refused, or a socket gone, is the server gone. One it cannot tell of
// reads as the turn's own failure, said in the run's record with its error: a
// server that went refuses at once, so what is left is a live server's full
// backlog or the box's own trouble, never a server gone.
func codexTurnLost(paths Paths) string {
	return fmt.Sprintf(`[ "$tk" = 0 ] || { ae=$(%s 2>&1 > /dev/null); case $? in 0) ;; %d) tf=%s ;; *) `+
		`printf '{"type":"%s","message":"%%s"}\n' "$(printf '%%s' "$ae" | tr '\n' ' ' | tr -d '\000-\037' | sed 's/[\\"]/\\&/g')" ;; esac; }; `,
		codexAlive(paths), holdLostStatus, holdLostEvent, codexServerUnknownEvent)
}

// codexAlive is the note helper's codex-alive on the run's app-server
// ([codexRun], [codexStartHelper]).
func codexAlive(paths Paths) string {
	return shellword.Quote(paths.CodexNoteHelper()) + " -adapter codex-alive -socket " +
		shellword.Quote(paths.CodexSocket())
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
// to the stream ([codexSubagentsEvent]). A server already gone has none to
// read, so none is asked: its dials would be refused for their whole budget.
func codexSettledLine(paths Paths) string {
	q := shellword.Quote
	settled, pointer := q(paths.CodexSettled()), q(paths.CountRecord())
	return fmt.Sprintf(`if [ -s %[1]s ] && [ -s %[2]s ] && [ -x %[3]s ] && ! gone "$apid"; then %[4]s -once -rollout "$(sed -n 1p %[2]s)" -after "$(sed -n 2p %[2]s)" > %[5]s; sed -n 's/^spawned \([0-9][0-9]*\) active \([0-9][0-9]*\) undelivered \([0-9][0-9]*\) steps [0-9][0-9]*$/{"type":"%[6]s","spawned":\1,"active":\2,"undelivered":\3}/p' %[5]s 2> /dev/null; fi
`, q(paths.CodexThread()), pointer, q(paths.CodexNoteHelper()), codexSettle(paths), settled, codexSubagentsEvent)
}
