package executor

import (
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A HERMES RUN IS HELD BY ITS GATEWAY, which outlives the client a turn is: the
// shells the agent left running go on in it, and another client on the same
// session puts the engine's note to the agent, its history whole (measured on
// 0.23.3 and 1.1.1). So a held run's harness is [hermesHeldRun]: the client,
// then hermes-hold's ask and a client for each note, until the engine's word
// ends it and the script stops the gateway, which ends the shells.

// asksHold implements [holdAsker]: hermes-hold asks, where the run has a hold route.
func (Hermes) asksHold() {}

// hermesOwnTurnEvent opens the lines of a turn Hermes opened of its own, and
// hermesOwnAnswerEvent ends them with its answer (hermes_plugin.py's _Held):
// between them stand the lines the client streams a turn in.
const (
	hermesOwnTurnEvent   = "crewlet.own_turn"
	hermesOwnAnswerEvent = "crewlet.own_answer"
)

// hermesClientLeft is what the script puts in [Paths.HermesPrompt] once a client
// has exited (hermes_plugin.py's _CLIENT_LEFT). THE TURN IT GAVE IS OVER THEN,
// whatever the plugin was told: Hermes empties its hooks as it loads its plugins
// again, which it does for each one a new home's first run installs, and an end
// it announces meanwhile reaches nobody (measured on 1.1.2).
const hermesClientLeft = "left"

// hermesEndsHold marks that the script stops the gateway itself, before each
// time it does: the ask that then finds it gone has lost nothing.
func hermesEndsHold(req sandbox.RunRequest, paths Paths) string {
	if req.Hold == "" {
		return ""
	}
	return ": > " + shellword.Quote(paths.HermesEnding()) + "; "
}

// hermesClient is the client a run's script launches for its brief
// ([hermesLaunch]), and for a held run the script's `hermesrun` around it
// ([hermesHeldRun]); last is what the script runs once the gateway is gone, for
// what a turn of Hermes's own did until then ([hermesTurnOrder]).
func hermesClient(req sandbox.RunRequest, paths Paths) (define, launch, last string) {
	first := hermesLaunch(req, paths, paths.HermesBrief(), `"$@"`, ">")
	if req.Hold == "" {
		return "", first, ""
	}
	return hermesHeldRun(req, paths, hermesInstructions+" "+first), `hermesrun "$@"`, "owned\n"
}

// hermesHeldRun defines `hermesrun`, a held run's harness under the end protocol
// ([launchHarness]): the client on the run's brief (first); then, while its last
// turn completed, hermes-hold's ask, and on `say` a client on the engine's note
// ([noteTurnEvent]), heard (sn) once it is over, a beat (bp) meanwhile. A
// note's turn that Hermes's round cap stopped ends the run on the cap; any other
// failure keeps the answer before it, or, where the note was said over running
// work (hk) and the gateway went, loses the run's work.
func hermesHeldRun(req sandbox.RunRequest, paths Paths, first string) string {
	q := shellword.Quote
	word, own, prompt, pipe := q(paths.HermesWord()), q(paths.HermesOwn()), q(paths.HermesPrompt()), q(paths.HermesNotePipe())
	count := q(paths.HermesOwnAdded())
	asks := fmt.Sprintf(`%s=$(cat %s) %s -adapter hermes-hold -hold-env %[1]s -tries %[4]s -said "$sn"`, holdEnv,
		q(paths.HoldURL()), q(paths.HermesNoteHelper()), q(paths.HoldTries()))
	capped := ""
	if limit := req.Limits.MaxTurns; limit > 0 {
		capped = fmt.Sprintf(" -limit %d", limit)
	}
	alive := q(paths.HermesNoteHelper()) + " -adapter hermes-hold -once -state " + q(paths.HermesHeld())
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	// open names the prompt a client is about to give, and left that it has gone.
	open := func(file string) string { return fmt.Sprintf(`printf '%%s' %s > %s`, q(file), prompt) }
	left := "echo " + hermesClientLeft + " > " + prompt
	b.WriteString(hermesTurnOrder(paths))
	line(`hermesrun() { cp= bp= rp= sn=0; trap 'end "$bp"; end "$cp" again; [ -z "$rp" ] || { true 3<> "$np"; drained; }; exit 143' TERM; %s`, unlessAsked(paths))
	line(`np=%s; rm -f %s %s %s %s %s`, pipe, q(paths.HermesHeld()), own, count, word, q(paths.HermesEnding()))
	line(`%s; %s & cp=$!; wait "$cp"; c=$?; cp=; %s`, open(paths.HermesBrief()), first, left)
	line(`[ "$c" != 0 ] || [ -s %s ] || echo 'crewlet: the runner'"'"'s Hermes plugin did not say what the agent left running, so it ends with the run' >&2`,
		q(paths.HermesHeld()))
	line(`while [ "$c" = 0 ]; do`)
	line(`%s -state %s -say %s%s > %s.next & cp=$!`, asks, q(paths.HermesHeld()), q(paths.HermesNote()), capped, word)
	line(`look=%s; while ! gone "$cp"; do owned; sleep "$look"; look=%s; done; wait "$cp"; hc=$?; cp=`,
		hermesFirstLook, hermesOwnLook)
	line(`if [ "$hc" = %d ]; then [ -e %s ] || printf '{"type":"%s"}\n'; break; fi`, holdLostStatus, q(paths.HermesEnding()),
		holdLostEvent)
	line(`[ "$hc" = 0 ] && mv -f %[1]s.next %[1]s && read -r hw hn hk < %[1]s && [ "$hw" = say ] || break`, word)
	line(`rm -f "$np"; mkfifo "$np" || break; %s`, open(paths.HermesNote()))
	line(`%s -working & bp=$!`, asks)
	line(`noted < "$np" & rp=$!`)
	line(`%s > "$np" & cp=$!; wait "$cp"; nc=$?; cp=; %s; drained; end "$bp"; bp=`,
		hermesInstructions+" "+hermesLaunch(req, paths, paths.HermesNote(), `-c "$sid"`, ">>"), left)
	line(`if [ "$nc" = 0 ]; then sn=$hn; continue; fi`)
	line(`if [ "$nc" = 1 ] && tail -n 1 %s | grep -qF -e %s -e %s; then c=1; break; fi`, q(paths.Result()),
		q(hermesCapSentence), q(hermesCapNoSummary))
	line(`lost=%s; [ "$hk" = 0 ] || [ -e %s ] || { %s 2> /dev/null; [ $? != %d ] || lost=%s; }`, noteTurnFailedEvent,
		q(paths.HermesEnding()), alive, holdLostStatus, holdLostEvent)
	line(`printf '{"type":"%%s"}\n' "$lost"; break`)
	line(`done`)
	line(`rm -f %s "$np"`, prompt)
	line(`sed -n 's/.*"untold": "\([^"][^"]*\)".*/crewlet: \1/p' %s >&2 2> /dev/null`, q(paths.HermesHeld()))
	line(`exit "$c"; }`)
	return b.String()
}

// hermesTurnOrder defines what puts EVERY TURN IN THE STREAM IN THE ORDER IT
// OPENED, one of Hermes's own too. `owned` adds what the plugin wrote of those
// (count, how many of its lines) as the run rests, and at last once the gateway
// is gone, which goes on with such a turn until then. NO SIGNAL COMES BETWEEN
// the adding and the count, or what adds next would add the lines again.
// One can open as a note's client starts, whose turn then waits for it, so
// `noted` keeps the client's first lines back until its agent speaks (its first
// line is the session's): what opened before is over by then, and goes in first.
// `drained` waits for `noted`, only so long, since whatever the client started
// may hold the pipe. A request to end opens the pipe itself: a client that never
// did would keep `noted` waiting on it.
func hermesTurnOrder(paths Paths) string {
	own, count := shellword.Quote(paths.HermesOwn()), shellword.Quote(paths.HermesOwnAdded())
	return fmt.Sprintf(`owned() { %s; ( trap '' TERM INT HUP; sed -n "$((od + 1)),${on}p" %s; echo "$on" > %s ); }
`, hermesNewLines(own, count), own, count) +
		fmt.Sprintf(`noted() { IFS= read -r n1; IFS= read -r n2; owned; printf '{"type":"%s","said":%%s}\n' "$hn"; `+
			`for nl in "$n1" "$n2"; do [ -z "$nl" ] || printf '%%s\n' "$nl"; done; exec cat; }
`, noteTurnEvent) +
		fmt.Sprintf(`drained() { dn=0; while ! gone "$rp" && [ "$dn" -lt %d ]; do sleep 0.1; dn=$((dn+1)); done; end "$rp" again; rp=; }
`, hermesDrainTicks)
}

// hermesFirstLook and hermesOwnLook pace the script beside an ask, in seconds:
// how long after the first look, so a run with nothing left ends at once, and how
// often then the turns Hermes opens of its own are added to the stream, which is
// as late as a person watching sees them and the engine's word is acted on.
const (
	hermesFirstLook = "0.1"
	hermesOwnLook   = "1"
)

// hermesDrainTicks is how many tenths of a second a note's client, once it has
// exited, leaves to what it wrote: at most a pipe's 64 KiB, copied in
// milliseconds, so five seconds are for a box with no processor to spare.
const hermesDrainTicks = 50

// hermesOwnSilentWords is what a run's record says of a turn of Hermes's own that
// ended with no answer.
const hermesOwnSilentWords = "the turn Hermes opened itself ended with no answer"

// hermesHoldLostWords is the error of a run whose gateway ended while it held
// work still running.
const hermesHoldLostWords = "Hermes's gateway ended while the run held work still running, so that work was lost"

// hermesOwnTurnWords begins what a run's record says before a turn Hermes opened
// of its own, whose message follows.
const hermesOwnTurnWords = "Hermes opened this turn itself, while no turn of the run's was under way, with: "

// hermesEnding is what of a run's stream its answer and status are read off.
type hermesEnding struct {
	answer        string
	answerDropped int
	exitCode      int
	failure       string
	done          bool
}

// hermesNoteTurns is what a held run's stream says of its notes' turns
// ([hermesHeldRun]).
type hermesNoteTurns struct {
	// before is how the run stood as its newest note's turn began, and
	// noteFailed says that turn failed, which leaves the run so; holdLost, that
	// the gateway went with the work the run held.
	before               hermesEnding
	noteFailed, holdLost bool
	// noteOwed is the number of the note whose turn the script started and the
	// agent has not yet spoken in, holdSaid the newest one it has
	// ([sandbox.Result.HoldSaid]), and saidBefore holdSaid as the newest note's
	// turn found it, restored where that turn fails.
	noteOwed, holdSaid, saidBefore int
}

// noteHeard says the agent spoke or called a tool: the note its turn was given
// is in front of it.
func (h *hermesNoteTurns) noteHeard() {
	if h.noteOwed > 0 {
		h.holdSaid, h.noteOwed = max(h.holdSaid, h.noteOwed), 0
	}
}

// ending is how the run stands now.
func (d *hermesEvents) ending() hermesEnding {
	return hermesEnding{answer: d.answer, answerDropped: d.answerDropped, exitCode: d.exitCode, failure: d.failure, done: d.done}
}

// restore puts the run back as e stood.
func (d *hermesEvents) restore(e hermesEnding) {
	d.answer, d.answerDropped, d.exitCode, d.failure, d.done = e.answer, e.answerDropped, e.exitCode, e.failure, e.done
}

// heldLine reads one of the lines a held run's script and plugin add to its
// stream. THE NEWEST TURN'S ANSWER IS THE RUN'S, one of Hermes's own included.
func (d *hermesEvents) heldLine(ev hermesEvent) {
	switch ev.Type {
	case noteTurnEvent:
		d.sayWords()
		d.before, d.saidBefore = d.ending(), d.holdSaid
		d.noteOwed = max(ev.Said, 0)
	case noteTurnFailedEvent:
		d.restore(d.before)
		d.noteFailed, d.holdSaid, d.noteOwed = true, d.saidBefore, 0
	case holdLostEvent:
		d.holdLost = true
		d.transcript.add(activityline.Words(activityline.TagError, hermesHoldLostWords))
	case hermesOwnTurnEvent:
		d.sayWords()
		d.transcript.add(activityline.Words(activityline.TagNote, hermesOwnTurnWords+ev.Text))
	case hermesOwnAnswerEvent:
		d.sayWords()
		switch answer := strings.TrimSpace(ev.Text); {
		case answer == "":
			d.transcript.add(activityline.Words(activityline.TagError, hermesOwnSilentWords))
		case !d.following:
			d.keepAnswer(answer)
		}
	}
}
