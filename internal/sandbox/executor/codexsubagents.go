package executor

import (
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A CODEX RUN IS KEPT OPEN UNTIL ITS SUB-AGENTS' ANSWERS REACH IT. Codex's
// `exec --remote` returns once the run's own turn completes, a spawned sub-agent
// still working on the app-server, and no turn opens at that one's end (measured
// on 0.171.0 and 0.180.0). So the run's harness is [codexRun]: exec, then
// codex-settle until every sub-agent of the run's is idle, then, for each result
// that reached no request, one more turn on the run's thread, WHOSE BRIEF HOLDS IT,
// its answer the run's. A result is handed over once, so one no turn takes up (its
// turn failed) leaves the run marked, and opens no other; and a turn needs
// [codexDeliverySteps] left. A cap, an end, the deadline or the cap's watch ends it.

// CodexSettled is where a run's script keeps codex-settle's count, `spawned
// <n> active <m> undelivered <u> steps <s>`, once it has read the run's
// sub-agent threads.
func (p Paths) CodexSettled() string { return p.WorkDir() + "/codex-settled" }

// CodexHanded is where the note helper keeps which sub-agents' results the run's
// turns were handed in their messages ([codexRun]), each once.
func (p Paths) CodexHanded() string { return p.WorkDir() + "/codex-handed" }

// CodexFollowUp is the brief of the turn a run takes once its sub-agents are idle,
// the results they left in it, as codex-settle writes it; gone where every one was
// heard or handed over ([codexRun]).
func (p Paths) CodexFollowUp() string { return p.WorkDir() + "/codex-follow-up" }

// CodexHeld is where a held run keeps what codex-hold last answered, and
// CodexNote what the engine last had it say to its agent ([codexRun]).
func (p Paths) CodexHeld() string { return p.WorkDir() + "/codex-held" }

// CodexNote is [Paths.CodexHeld]'s note.
func (p Paths) CodexNote() string { return p.WorkDir() + "/codex-note" }

// asksHold implements [holdAsker]: codex-hold asks, where the run has a hold route.
func (Codex) asksHold() {}

// codexDeliverySteps is the steps a further turn needs left under the run's cap: a
// call its agent may make on what it was handed, and the answer. ONE THE CAP ENDED
// WOULD TAKE THE RUN'S ANSWER WITH IT, so with fewer the run is over with the answer
// it has.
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
// stdin; then, while its last turn completed and no cap fired, codex-settle until
// its sub-agents are idle and, where it left a brief ([Paths.CodexFollowUp]) and
// the run's steps and turns (nt) leave [codexDeliverySteps] of its cap (limit, 0
// none), `exec --remote resume` on it ([codexFurtherEvent]). With hold, codex-hold
// asks first: `end` leaves the loop (a server stopped takes the rest, measured),
// `say` is the next turn's brief ([noteTurnEvent]), heard (sn) once it is over, a
// beat (bp) meanwhile; [holdLostStatus], or a note's turn said over running work
// (tk) failing with the server gone, fails the run ([holdLostEvent]). A turn a hook
// stopped failed ([codexHooksKept]). The last turn not failed gives the status, then
// [codexPasses] waits for its memory.
func codexRun(paths Paths, limit int, hold bool, wait codexMemoryWait) string {
	q := shellword.Quote
	sock := q("unix://" + paths.CodexSocket())
	settled, follow := q(paths.CodexSettled()), q(paths.CodexFollowUp())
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
	b.WriteString(codexHooksKept)
	line(`codexrun() { cp=; trap '%send "$cp" again; exit 143' TERM; %s`, trap, unlessAsked(paths))
	line(`exec 3<&0`)
	line(`%scodex exec --json --remote %s "$@" - <&3 3<&- & cp=$!`, codexTurnDue(paths, wait), sock)
	line(`exec 3<&-`)
	line(`wait "$cp"; c=$?; nt=1; if kept && [ "$c" = 0 ]; then c=1; fi`)
	if hold {
		line(`bp=; sn=0`)
	}
	line(`while [ "$c" = 0 ] && [ ! -s %s ]; do`, q(paths.CodexCapFired()))
	line(`thread || :; rollout || :`)
	if hold {
		held := q(paths.CodexHeld())
		capped := ""
		if limit > 0 {
			capped = fmt.Sprintf(` -limit %d -turns "$nt"`, limit)
		}
		line(`%s -said "$sn" -socket %s -thread-file %s -say %s%s%s > %s.next & cp=$!`, codexAsks(paths),
			q(paths.CodexSocket()), q(paths.CodexThread()), q(paths.CodexNote()), codexRecorded(paths), capped, held)
		line(`wait "$cp"; hc=$?; if [ "$hc" = %d ]; then printf '{"type":"%s"}\n'; break; fi`,
			holdLostStatus, holdLostEvent)
		line(`[ "$hc" = 0 ] && mv -f %[1]s.next %[1]s && read -r hw hn hk < %[1]s && [ "$hw" != end ] || break`, held)
		line(`bf=%s; te=%s; tf=%s; tk=${hk:-0}; ts=$hn`, q(paths.CodexNote()), noteTurnEvent, noteTurnFailedEvent)
		line(`if [ "$hw" != say ]; then`)
	}
	line(`%s -follow-up %s > %s.next & cp=$!`, codexSettle(paths), follow, settled)
	line(`wait "$cp" && mv -f %[1]s.next %[1]s && read -r _ _ _ _ _ _ _ sr < %[1]s && [ -s %[2]s ] || break`, settled, follow)
	if limit > 0 {
		line(`{ %s && [ "$sr" -lt %[3]d ] && %[2]s && [ "$nt" -lt %[3]d ]; } || break`,
			countHeld("sr"), countHeld("nt"), max(limit-codexDeliverySteps+1, 0))
	}
	if hold {
		line(`bf=%s; te=%s; tf=%s; tk=0; ts=0; fi`, follow, codexFurtherEvent, codexFurtherFailedEvent)
	}
	line(`turned; kb=$tn; %s; %s%scodex exec --json --remote %s resume "$tid" - < %s & cp=$!; wait "$cp"; fc=$?; nt=$((nt + 1))%s; ! kept || fc=1`,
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

// codexSettle is the note helper's codex-settle on the run's app-server, thread and
// record ([codexRun]).
func codexSettle(paths Paths) string {
	q := shellword.Quote
	return q(paths.CodexNoteHelper()) + " -adapter codex-settle -socket " + q(paths.CodexSocket()) +
		" -thread-file " + q(paths.CodexThread()) + codexRecorded(paths)
}

// codexRecorded is what the note helper judges the results of the run's sub-agents
// by: the run's rollout past the lines it began with ([Paths.CountRecord]), no
// number of them where the script found no rollout, and what its turns were handed.
func codexRecorded(paths Paths) string {
	q := shellword.Quote
	pointer := q(paths.CountRecord())
	return fmt.Sprintf(` -rollout "$(sed -n 1p %[1]s 2> /dev/null)" -after "$(sed -n 2p %[1]s 2> /dev/null | grep . || echo 0)" -handed %[2]s`,
		pointer, q(paths.CodexHanded()))
}

// codexSettledLine is the part of a run's script, once its harness is over and
// before its app-server stops, that reads the run's sub-agent threads once as
// they stand, an end's, a failed or capped turn's included, and adds the count
// to the stream ([codexSubagentsEvent]). A server already gone has none to
// read, so none is asked: its dials would be refused for their whole budget.
func codexSettledLine(paths Paths) string {
	q := shellword.Quote
	settled, pointer := q(paths.CodexSettled()), q(paths.CountRecord())
	return fmt.Sprintf(`if [ -s %[1]s ] && [ -s %[2]s ] && [ -x %[3]s ] && ! gone "$apid"; then %[4]s -once > %[5]s; sed -n 's/^spawned \([0-9][0-9]*\) active \([0-9][0-9]*\) undelivered \([0-9][0-9]*\) steps [0-9][0-9]*$/{"type":"%[6]s","spawned":\1,"active":\2,"undelivered":\3}/p' %[5]s 2> /dev/null; fi
`, q(paths.CodexThread()), pointer, q(paths.CodexNoteHelper()), codexSettle(paths), settled, codexSubagentsEvent)
}
