package executor

import (
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/shellword"
)

// agyOverAnswer ends a turn before its request is sent, on [overWords], once the run is
// over ([agyAsks]), or its agent has answered and its cap leaves no steps for another
// (internal/notehelper's agy-hook): the answer the run's cap gives. 1.5.30 writes the
// words as its result's error.
const agyOverAnswer = `{"injectSteps":[{"errorMessage":{"userMessage":"` + overWords + `"}}],"terminationBehavior":"terminate"}`

// agyOverEvent is the line the script ends a run's stream with where it ended
// the run ([agyOver]), naming the background commands it stopped and the failure
// its agent came to rest on, "" for none: agy writes its own end, or the stop's
// words, in that failure's place.
const agyOverEvent = "crewlet.over"

// agyOver is [overWatch]'s condition and stop for an Antigravity CLI run.
//
// ITS STREAM CANNOT SAY THE AGENT IS DONE: 1.5.30 prints its steps in order, so
// a background command keeps back the answer and its usage until it ends. Its
// Stop says so instead (`fullyIdle` false), kept until the next request ([agyRests]).
// INTERRUPTED WITH A COMMAND RUNNING, AGY NEVER PRINTS THEM and leaves it running,
// so the stop ends the shells and lets agy print and leave.
//
// ONE SIDE TAKES THE RECORD, the stop by renaming it or the next request by
// removing it ([agyAsks]), so a turn under way is never ended.
func agyOver(paths Paths) (over, stop string) {
	rest, ending := shellword.Quote(paths.AgyAtRest()), shellword.Quote(paths.AgyEnding())
	over = fmt.Sprintf(`{ grep -q '"fullyIdle": *false' %[1]s 2> /dev/null && %[3]s &&
    { [ -z "$os" ] || mv %[1]s %[2]s 2> /dev/null; }; }`, rest, ending, agyRunOver(paths))
	stop = fmt.Sprintf(`printf ',"error":"%%s","shells":[%%s]' "$(agyfailed %[1]s)" "$(agyleft %[1]s)" > %[2]s; groups=$(agyshells); agyto TERM; agygone; agyto KILL; agygone; rm -f %[1]s
  for oi in 1 2 3 4 5 6 7 8 9 10; do kill -0 "$harness" 2> /dev/null || exit; sleep 1; done; %[3]s`, ending, shellword.Quote(paths.Over()), overInterrupt)
	return over, stop
}

// agyRunOver is the condition that a run whose agent rests with something left is over: the
// engine ended it ([Paths.HoldEnded]); or its turn failed, after which agy neither opens
// one on a message that came while the Stop hook held nor leaves (measured on 1.5.30 and
// 1.6.4); or a command still runs, by its transcript and by a process there to end. One
// that ended by itself since is the agent's to read of, in a turn agy opens.
func agyRunOver(paths Paths) string {
	rest := shellword.Quote(paths.AgyAtRest())
	return fmt.Sprintf(`{ [ -s %[2]s ] || grep -q '"terminationReason": *"ERROR"' %[1]s || { [ -n "$(agyleft %[1]s)" ] && [ -n "$(agyshells)" ]; }; }`,
		rest, shellword.Quote(paths.HoldEnded()))
}

// agySaysOver is the command that prints [agyOverEvent]'s line of a run the stop
// ended, off what it kept ([Paths.Over]): the event alone where it kept nothing.
func agySaysOver(paths Paths) string {
	return fmt.Sprintf(`printf '{"event":"%s"%%s}\n' "$(cat %s)"`, agyOverEvent, shellword.Quote(paths.Over()))
}

// agyLeft defines agyleft RECORD: the background commands still running as the
// agent came to rest, as JSON's `{"id","command"}` with commas between, off the
// conversation's transcript, whose path the record holds. Each has a step that
// says it runs, its id the step's, and a message once it finished, or was
// canceled, as one ended by a signal is (1.5.30): the transcript's once the agent
// was handed it, and until then a file beside it, marked `undelivered/`
// (internal/notehelper's agyMessage). agyfailed RECORD is the failure the agent
// came to rest on, as its JSON spells it: the record's, or of a turn a hook ended,
// as the run's cap does, the hook's words, which the transcript alone has (measured).
const agyLeft = `agysteps() { sed -n 's/.*"transcriptPath": *"\([^"]*\)".*/\1/p' "$1"; }
agyfailed() { if grep -q '"terminationReason": *"TERMINAL_CUSTOM_HOOK"' "$1"; then tail -n 1 "$(agysteps "$1")" 2> /dev/null | grep '"type":"ERROR_MESSAGE"'; else cat "$1"; fi |
  sed -nE 's/.*"error": *"(([^"\\]|\\.)*)".*/\1/p'; }
agyleft() { tp=$(agysteps "$1"); [ -r "$tp" ] || return 0; mp=${tp%/*/*}/messages
  set -- "$tp"; for m in "$mp"/undelivered/*; do m=$mp/${m##*/}.json; [ ! -r "$m" ] || set -- "$@" "$m"; done; awk '
    /^\{"step_index":[0-9]+,/ { i = $0; sub(/^\{"step_index":/, "", i); sub(/,.*/, "", i) }
    /"status":"RUNNING"/ && (a = index($0, "\\nTask Description: ")) { c = substr($0, a + 20); if (match(c, /\\nTask logs are available at: .*/)) c = substr(c, 1, RSTART - 1); left[i] = c; next }
    /"source":"SYSTEM"/ || FNR < NR { s = $0; while (match(s, /\/task-[0-9]+\\" (finished|was canceled)/)) { i = substr(s, RSTART + 6); sub(/\\.*/, "", i); delete left[i]; s = substr(s, RSTART + RLENGTH) } }
    END { for (i in left) { printf "%s{\"id\":\"%s\",\"command\":\"%s\"}", sep, i, left[i]; sep = "," } }' "$@"; }
`

// agyShells defines agyshells: it prints the process group of each command the
// harness runs, every one of which it starts as a group of its own. SO IT STARTS EACH
// HOOK, and sends the request whose hook a signal ended (measured on 1.5.30 and 1.6.5):
// the run's own, whose shells name the rest's record ([agyAsks], [agyRests]), are left
// out. /proc where there is one, since a slim image has no ps; macOS, a direct box's,
// has none. agyto SIGNAL signals each of $groups and answers whether it reached any,
// and agygone waits up to five seconds for none. THE GROUPS ARE READ ONCE, before the
// first signal: a command whose shell dies of it can leave a process deaf to it, in a
// group no child of the harness leads any more. No `--` before the group: dash takes
// none there.
const agyShells = `agyshells() { for g in $({ if [ -r /proc/self/stat ]; then cat /proc/[0-9]*/stat 2> /dev/null | sed 's/^\([0-9]*\) (.*) [A-Za-z] /\1 /'; else ps -A -o pid=,ppid=,pgid=; fi; } |
  awk -v h="$harness" '$2 == h && $3 == $1 { print $1 }'); do
  case $({ tr '\000' ' ' < "/proc/$g/cmdline" || ps -ww -o args= -p "$g"; } 2> /dev/null) in */` + agyRestName + `*) ;; *) echo "$g";; esac; done; }
agyto() { gr=1; for g in $groups; do kill "-$1" "-$g" 2> /dev/null && gr=0; done; return "$gr"; }
agygone() { for oi in 1 2 3 4 5; do agyto 0 || return 0; sleep 1; done; }
`

// agyRests is the Stop's command around take, the run's own, "" for none: it keeps the
// record unless take goes on from the rest, as a note does, or lets agy go on. In a run
// that is over ([agyAsks]) it does nothing: a note taken there would reach nobody.
func agyRests(paths Paths, take string) string {
	q := shellword.Quote
	said := ""
	if take != "" {
		said = `said=$(printf '%s' "$in" | ` + take + `); [ -z "$said" ] || { printf '%s' "$said"; exit 0; }; `
	}
	return fmt.Sprintf(`in=$(cat); if [ -s %[3]s ] || [ -e %[4]s ]; then exit 0; fi; %[1]sprintf '%%s\n' "$in" > %[2]s.next && mv -f %[2]s.next %[2]s`,
		said, q(paths.AgyAtRest()), q(paths.HoldEnded()), q(paths.Over()))
}

// agyStopLooks is how many looks, a fifth of a second apart, a turn opened on a run that
// is over takes for its stop to be through: 6 s, past the stop's second look, and short of
// the hook's own limit ([agyHookTimeout]), past which agy sends the request unanswered.
const agyStopLooks = 30

// agyAsks is the PreInvocation's command around take, the run's own, "" for none: it
// removes the record and goes on. A RUN THAT IS OVER, by the engine's word
// ([Paths.HoldEnded]) or its stop's ([Paths.Over]), GETS NO FURTHER REQUEST, though agy
// opens a turn on a message that waits or on the end of a command that handled its
// signal: it is answered [agyOverAnswer] once the stop is through, since a step still
// running keeps the answer back.
func agyAsks(paths Paths, take string) string {
	q := shellword.Quote
	return fmt.Sprintf(`if [ ! -s %[6]s ] && { rm %[1]s 2> /dev/null || { [ ! -e %[2]s ] && [ ! -e %[3]s ]; }; }; then %[4]s; else oi=0; while [ "$oi" -lt %[7]d ] && { [ -e %[2]s ] || [ ! -e %[3]s ]; }; do sleep 0.2; oi=$((oi + 1)); done; printf '%%s' %[5]s; fi`,
		q(paths.AgyAtRest()), q(paths.AgyEnding()), q(paths.Over()), strings.TrimSpace(firstNonBlank(take, ":")), q(agyOverAnswer),
		q(paths.HoldEnded()), agyStopLooks)
}
