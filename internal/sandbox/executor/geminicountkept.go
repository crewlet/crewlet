package executor

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A CAPPED GEMINI CLI RUN IS COUNTED OFF ITS OWN TELEMETRY, which names its
// flash side calls its chat file never shows, received in the box and kept as
// a counter ([keptCounter]), never as the file Gemini CLI would write: that grew
// by about 128 KB a request (measured on 0.70.0), its system instructions and
// tool definitions each time. gemini_count.mjs is the receiver; the script
// starts it before Gemini CLI, exports its address, and a guard ends Gemini CLI
// once the receiver is gone, since a run whose count is lost would run on
// uncounted (an export to nobody fails silently, measured: exit 0).

// geminiCountLostEvent is the line the script adds to the stream where the
// receiver ended while Gemini CLI ran: the run is never a success.
const geminiCountLostEvent = "crewlet_gemini_count_lost"

// geminiCountLostWords is the run's error where its count was lost.
const geminiCountLostWords = "the receiver counting this run's model requests for its round cap stopped while " +
	"Gemini CLI ran, so the run was ended: its requests could no longer be counted"

// geminiCountStartTries is how many tenths of a second the script waits for the
// receiver to listen: thirty seconds, far past node's start on a loaded box,
// spent only by a receiver that never listens, which refuses the run.
const geminiCountStartTries = 300

// geminiCountGuardPoll is how often the guard looks for the receiver: as
// [codexGuardPoll], so a run outlives its count by at most that.
const geminiCountGuardPoll = codexGuardPoll

// geminiCountStop is the part of the script's restore that stops the guard and
// then the receiver, so a receiver stopped here is never taken for lost; each
// waited for, so neither is left for a box with no init to reap.
const geminiCountStop = `[ -z "${cg:-}" ] || { kill "$cg"; wait "$cg"; } 2> /dev/null; ` +
	`[ -z "${cr:-}" ] || { kill "$cr"; wait "$cr"; } 2> /dev/null; cg= cr=`

// geminiCountGraceTries is how many tenths of a second the guard waits for
// Gemini CLI to end on SIGTERM before it SIGKILLs it: five seconds, past the
// under two seconds 0.70.0 took to end both its processes (measured).
const geminiCountGraceTries = 50

// geminiCountKids lists the children of the pid in p: by pgrep where the box
// has it, else off /proc. GEMINI CLI 0.70.0 RELAUNCHES ITSELF as a child with a
// larger heap and forwards SIGTERM to it, but a SIGKILL reaches the parent alone
// and leaves the child making requests (both measured), so the guard takes the
// children before it signals and SIGKILLs them with the parent.
const geminiCountKids = `{ pgrep -P "$p" 2> /dev/null || for s in /proc/[0-9]*/status; do ` +
	`[ "$(sed -n 's/^PPid:[[:space:]]*//p' "$s" 2> /dev/null)" = "$p" ] && { d=${s%/status}; echo "${d#/proc/}"; }; done; }`

// geminiCountStart starts the receiver as cr, waits for it to listen, exports
// its address for Gemini CLI, and starts the guard as cg: once the receiver is
// gone while the script runs, the guard marks the count lost and ends Gemini
// CLI by the pid it writes as it starts ([Paths.GeminiPID]), and its children
// ([geminiCountKids]).
func geminiCountStart(paths Paths) string {
	q := shellword.Quote
	port, pid := q(paths.GeminiCountPort()), q(paths.GeminiPID())
	return fmt.Sprintf(`rm -f %[1]s %[2]s %[3]s
node %[4]s %[1]s %[5]s < /dev/null > /dev/null & cr=$!
i=0; while [ ! -s %[1]s ] && kill -0 "$cr" 2> /dev/null && [ "$i" -lt %[6]d ]; do sleep 0.1; i=$((i+1)); done
{ read -r cport ctoken cpid < %[1]s; } 2> /dev/null; [ -n "$ctoken" ] || { echo "crewlet: the receiver that counts this capped run's model requests did not start; the run was not started." >&2; exit 1; }
export GEMINI_TELEMETRY_OTLP_ENDPOINT="http://127.0.0.1:$cport/$ctoken"
( while kill -0 $$ 2> /dev/null && kill -0 "$cr" 2> /dev/null; do sleep %[7]s; done; kill -0 $$ 2> /dev/null || exit 0; : > %[3]s; until p=$(cat %[2]s 2> /dev/null) && [ -n "$p" ] || ! kill -0 $$ 2> /dev/null; do sleep 0.1; done; [ -n "$p" ] || exit 0; k=$(%[8]s); kill "$p" 2> /dev/null; i=0; while kill -0 "$p" 2> /dev/null && [ "$i" -lt %[9]d ]; do sleep 0.1; i=$((i+1)); done; kill -9 "$p" $k 2> /dev/null ) & cg=$!`,
		port, pid, q(paths.GeminiCountLost()), q(paths.GeminiCountReceiver()), q(paths.GeminiCount()),
		geminiCountStartTries, geminiCountGuardPoll, geminiCountKids, geminiCountGraceTries)
}

// geminiCountEnded is the script's lines once Gemini CLI has exited: the guard
// stopped first, the loss said where the guard marked it, then the receiver
// stopped, its count already written by the export Gemini CLI waited for.
func geminiCountEnded(paths Paths) []string {
	return []string{
		`[ -z "$cg" ] || { kill "$cg"; wait "$cg"; } 2> /dev/null; cg=`,
		fmt.Sprintf(`if [ -e %s ]; then printf '{"type":"%s"}\n'; code=1; fi`, shellword.Quote(paths.GeminiCountLost()),
			geminiCountLostEvent),
		`[ -z "$cr" ] || { kill "$cr"; wait "$cr"; } 2> /dev/null; cr=`,
	}
}

// keptCounters implements [countersKept]: the receiver's counter, beside the
// chat file ([GeminiCLI.countedRecords]) and the stream.
func (GeminiCLI) keptCounters() []keptCounter { return []keptCounter{geminiCountCounter{}} }

// geminiCountCounter is the receiver's counter of a capped run's responses.
type geminiCountCounter struct{}

func (geminiCountCounter) counterPath(paths Paths) string { return paths.GeminiCount() }

// unarmed implements [keptCounter]: the script refuses a capped run whose
// receiver never listened, so a counter never started is one lost with its box.
func (geminiCountCounter) unarmed(turnCap int) string {
	return fmt.Sprintf("this run had a turn cap of %d model requests, and the receiver that counts them for it "+
		"never started, so its requests were not counted", turnCap)
}
