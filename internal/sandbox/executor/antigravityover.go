package executor

import (
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/shellword"
)

// agyOverWords is the error a run the script ended over its shells alone is
// stopped with, which 1.5.30 writes as its result's error.
const agyOverWords = "crewlet: the run is over, with only background shells left"

// agyOverAnswer ends a turn before its request is sent, on [agyOverWords]: the
// answer the run's cap gives (internal/notehelper's agy-hook).
const agyOverAnswer = `{"injectSteps":[{"errorMessage":{"userMessage":"` + agyOverWords + `"}}],"terminationBehavior":"terminate"}`

// agyOverEvent is the line the script ends a run's stream with where it ended
// the run ([agyOver]), naming the background commands it stopped.
const agyOverEvent = "crewlet.over"

// agyOver is [overWatch]'s condition and stop for an Antigravity CLI run.
//
// ITS STREAM CANNOT SAY THE AGENT IS DONE: 1.5.30 prints its steps in order, so
// a background command keeps back the answer and its usage until it ends. Its
// Stop says so instead (`fullyIdle` false), kept until the next request.
// INTERRUPTED THERE, AGY NEVER PRINTS THEM and leaves the command running, so
// the stop ends the shells and lets agy print and leave. A turn it opens on the
// end of one that handled the signal gets [agyOverAnswer] before its request.
//
// ONE SIDE TAKES THE RECORD, the stop by renaming it or the next request by
// removing it, so a turn under way is never ended.
func agyOver(paths Paths) (over, stop string) {
	rest, ending := shellword.Quote(paths.AgyAtRest()), shellword.Quote(paths.AgyEnding())
	over = fmt.Sprintf(`{ grep -q '"fullyIdle": *false' %[1]s 2> /dev/null && { [ -z "$os" ] || mv %[1]s %[2]s 2> /dev/null; }; }`, rest, ending)
	stop = fmt.Sprintf(`agyleft %[1]s > %[2]s; agyshells TERM > /dev/null; agygone; agyshells KILL > /dev/null; agygone; rm -f %[1]s
  for oi in 1 2 3 4 5 6 7 8 9 10; do kill -0 "$harness" 2> /dev/null || exit; sleep 1; done; %[3]s`, ending, shellword.Quote(paths.Over()), overInterrupt)
	return over, stop
}

// agyLeft defines agyleft RECORD: the background commands still running as the
// agent came to rest, as JSON's `{"id","command"}` with commas between, off the
// conversation's transcript, whose path the record holds. Each has a step that
// says it runs, its id the step's, and a message once it finished (1.5.30).
const agyLeft = `agyleft() { tp=$(sed -n 's/.*"transcriptPath": *"\([^"]*\)".*/\1/p' "$1"); [ -r "$tp" ] || return 0; awk '
    /^\{"step_index":[0-9]+,/ { i = $0; sub(/^\{"step_index":/, "", i); sub(/,.*/, "", i) }
    /"status":"RUNNING"/ && (a = index($0, "\\nTask Description: ")) { c = substr($0, a + 20); if (match(c, /\\nTask logs are available at: .*/)) c = substr(c, 1, RSTART - 1); left[i] = c; next }
    /"source":"SYSTEM"/ { s = $0; while (match(s, /\/task-[0-9]+\\" finished/)) { delete left[substr(s, RSTART + 6, RLENGTH - 17)]; s = substr(s, RSTART + RLENGTH) } }
    END { for (i in left) { printf "%s{\"id\":\"%s\",\"command\":\"%s\"}", sep, i, left[i]; sep = "," } }' "$tp"; }
`

// agyShells defines agyshells SIGNAL: it signals the process group of each
// command the harness runs, every one of which 1.5.30 starts as a group of its
// own, and prints each it reached; agygone waits up to five seconds for none.
// /proc where there is one, since a slim image has no ps; macOS, a direct
// box's, has no /proc. No `--` before the group: dash takes none there.
const agyShells = `agyshells() { { if [ -r /proc/self/stat ]; then cat /proc/[0-9]*/stat 2> /dev/null | sed 's/^\([0-9]*\) (.*) [A-Za-z] /\1 /'; else ps -A -o pid=,ppid=,pgid=; fi; } |
  awk -v h="$harness" '$2 == h && $3 == $1 { print $1 }' | while read -r g; do kill "-$1" "-$g" 2> /dev/null && echo "$g"; done; }
agygone() { for oi in 1 2 3 4 5; do [ -n "$(agyshells 0)" ] || return 0; sleep 1; done; }
`

// agyRests is the Stop's command around take, the run's own, "" for none: it
// keeps the record unless take goes on from the rest, as a note does.
func agyRests(paths Paths, take string) string {
	rest := shellword.Quote(paths.AgyAtRest())
	said := ""
	if take != "" {
		said = `said=$(printf '%s' "$in" | ` + take + `); [ -z "$said" ] || { printf '%s' "$said"; exit 0; }; `
	}
	return fmt.Sprintf(`in=$(cat); %[1]sprintf '%%s\n' "$in" > %[2]s.next && mv -f %[2]s.next %[2]s`, said, rest)
}

// agyAsks is the PreInvocation's command around take, the run's own, "" for
// none: it removes the record, or ends a turn opened on a run being ended.
func agyAsks(paths Paths, take string) string {
	q := shellword.Quote
	return fmt.Sprintf(`if rm %[1]s 2> /dev/null || { [ ! -e %[2]s ] && [ ! -e %[3]s ]; }; then %[4]s; else while [ -e %[2]s ]; do sleep 0.1; done; printf '%%s' %[5]s; fi`,
		q(paths.AgyAtRest()), q(paths.AgyEnding()), q(paths.Over()), strings.TrimSpace(firstNonBlank(take, ":")), q(agyOverAnswer))
}
