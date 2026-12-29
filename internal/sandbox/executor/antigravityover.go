package executor

import (
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/shellword"
)

// agyCapWords is the error a request past the run's cap is refused with, as one of a run that
// is over is with [overWords]: the note helper's agy-hook says them (internal/notehelper),
// and Antigravity CLI writes them as its result's error.
const agyCapWords = "crewlet: the run reached its turn cap"

// The lines the note helper's agy-records ends a run's stream with, off what Antigravity
// CLI and its hooks kept: a step the stream lacks, the sub-agents whose end the main agent
// never read of, and how the run was ended, with what it left running
// (internal/notehelper's agyrecords.go).
const (
	agyStepEvent   = "crewlet.step"
	agyAgentsEvent = "crewlet.agents"
	agyOverEvent   = "crewlet.over"
)

// agyLaunched is the part of a run's script, its session settled, that empties what the
// run's hooks keep ([Paths.AgyState]) and notes the conversations the home holds, whose
// steps and sub-agents are an earlier run's.
func agyLaunched(paths Paths) string {
	return agyHelped(paths, "agy-launch") + ` < /dev/null || { echo 'crewlet: the state of the run could not be kept' >&2; exit 1; }` + "\n"
}

// agyHelped is the command of the note helper's adapter over the run's conversations, with
// more flags.
func agyHelped(paths Paths, adapter string, more ...string) string {
	q := shellword.Quote
	return strings.Join(append([]string{q(paths.AgyNoteHelper()), "-adapter", adapter, "-state", q(paths.AgyState()),
		"-dir", q(paths.AgyBrain())}, more...), " ")
}

// agyCopied defines agycopies, which has the workspaces Antigravity CLI copied for the
// sub-agents of the run's conversation hold what the run directory does: this start's files
// before agy starts, and none of them, the run's token among them, once that is removed
// (internal/notehelper's agycopies.go).
func agyCopied(paths Paths) string {
	return `agycopies() { [ -z "$s" ] || ` + agyHelped(paths, "agy-copies", `-run "$rd" -thread "$s"`) + " < /dev/null; }\n"
}

// agyOver is the functions, condition and stop of [overWatch] for an Antigravity CLI run.
//
// ITS STREAM CANNOT SAY THE AGENT IS DONE: agy prints its steps in order, so a command left
// running keeps back every later one, the answer and its usage among them (measured on
// 1.5.30 and 1.6.4), and a run whose turn failed, or whose agent waits for a job it set,
// never leaves. Its hooks say what each of its agents does, and the helper's agy-over judges
// by them once the main agent rests or the run's end was said, taking that end on the look
// that ends the run: the agent goes on or the run ends, never both.
//
// THE STOP IS AN INTERRUPT, on which agy goes at once and says nothing of what its stream
// held back: the helper reads that off its conversations ([agyRecords]). 1.5.30 leaves its
// commands running, so the stop notes them first, for the script to end ([agyShells]).
func agyOver(paths Paths) (functions, over, stop string) {
	q := shellword.Quote
	asked := agyHelped(paths, "agy-over", "-ended", q(paths.HoldEnded()), `-shells "$(agyshells | grep -c .)"`, "${os:+-take}")
	return agyShells + fmt.Sprintf(`agyisover() { { [ -s %[1]s ] || [ -s %[2]s ]; } && %[3]s < /dev/null 2> %[4]s; }`+"\n",
			q(paths.AgyRest()), q(paths.AgyStop()), asked, q(paths.AgyUntold())), "agyisover",
		"agyshells > " + q(paths.Over()) + "; " + overInterrupt
}

// agyEnds is the part of a run's script, its harness over, that ends the commands its stop
// noted ([agyOver]).
func agyEnds(paths Paths) string {
	return fmt.Sprintf(`[ -z "$over" ] || { groups=$(cat %s); agyto TERM; agygone; agyto KILL; agygone; }`+"\n",
		shellword.Quote(paths.Over()))
}

// agyShells defines agyshells: it prints the process group of each command the
// harness runs, every one of which 1.5.30 starts as a group of its own, and so each HOOK:
// none is signalled while agy lives, which sends the request whose hook a signal ended
// (measured on 1.5.30 and 1.6.5) and ends its hooks as it goes. An MCP server runs in the
// harness's own group. /proc where there is one, since a slim image has no ps; macOS, a
// direct box's, has none. agyto SIGNAL signals each of $groups and answers whether it
// reached any, and agygone waits up to five seconds for none. THE GROUPS ARE READ WHILE agy
// LIVES, whose children lead them: a command whose shell dies of the signal can leave a
// process deaf to it in a group nothing names any more. No `--` before the group: dash
// takes none there.
const agyShells = `agyshells() { { if [ -r /proc/self/stat ]; then cat /proc/[0-9]*/stat 2> /dev/null | sed 's/^\([0-9]*\) (.*) [A-Za-z] /\1 /'; else ps -A -o pid=,ppid=,pgid=; fi; } |
  awk -v h="$harness" '$2 == h && $3 == $1 { print $1 }'; }
agyto() { gr=1; for g in $groups; do kill "-$1" "-$g" 2> /dev/null && gr=0; done; return "$gr"; }
agygone() { oi=0; while [ "$oi" -lt 50 ] && agyto 0; do sleep 0.1; oi=$((oi + 1)); done; }
`

// agyRecords is the part of a run's script, its harness over, that ends the stream with
// what Antigravity CLI left out of it ([agyStepEvent]), or says a record of it was not
// read; and says why the run's end could not be told, where it last could not. A blank
// line first, since agy may have been killed inside one.
func agyRecords(paths Paths) string {
	q := shellword.Quote
	return fmt.Sprintf(`[ ! -s %[1]s ] || cat %[1]s >&2
echo; %[2]s < /dev/null || crunread
`, q(paths.AgyUntold()), agyHelped(paths, "agy-records", "-stream", q(paths.Result()))) + recordsRead()
}
