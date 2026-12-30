package executor

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// museShellsEvent is the type of the line a run's script adds to its stream
// for each session's shells that ended with the run ([museShellsOut]).
const museShellsEvent = "crewlet.muse_shells"

// museShellEndedEvent is the type of the line the script adds for each shell
// that ended by itself or by the model once its call had left it running, its
// session's own record of that in `line` ([museEvents.commandEnded]): Muse tells
// the model in the run's context and its stream nowhere (measured on 1.4.25).
const museShellEndedEvent = "crewlet.muse_shell_ended"

// museSays parts a field of what a tool says in its session's record from the text that field
// holds, in an awk pattern: JSON in a string, which 1.4.25 writes with a blank past each colon
// and 1.5.5 with none (measured).
const museSays = `\\": ?\\"`

// museShellsJudge is the awk that reads a Muse Code session's records on stdin
// (its lines from this run) and prints the shells that ended with it, measured
// on 1.4.25 and 1.5.5: a shell's task names its command in task_stream_linked's
// display.prompt_preview, and its output chunks, `exec-<shell>-<chunk>`, say
// background_running while it works, then a terminal_status; "cancelled by
// runtime client" is what Muse's own end leaves. A SHELL IS ITS FIRST CHUNK'S
// TASK: a look at it, or a stop of it, answers under a task of its own with the
// shell's next chunk, and a sub-agent's result quotes its shells' in a record
// that is no `output`. Any other end of one that ran in the background is passed
// on as it is read ([museShellEndedEvent]). One line,
// `{"payload_type":…,"stopped":N,"names":[…]}`, names the first max in the order
// they started, each its preview's first line ([shellNamesAwk]) else its task's id.
const museShellsJudge = shellNamesAwk + `function task(l) { if (match(l, /"task_id":"[^"\\]*"/)) return substr(l, RSTART + 11, RLENGTH - 12); return "" }
/"kind":"task_stream_linked"/ {
	id = task($0)
	if (id != "" && match($0, /"prompt_preview":"([^"\\]|\\.)*"/)) name[id] = cut(substr($0, RSTART + 18, RLENGTH - 19))
	next
}
/"kind":"output"/ && match($0, /chunk_id` + museSays + `exec-[0-9]+-/) {
	e = substr($0, RSTART, RLENGTH); id = task($0); if (id == "") next
	if (!(e in begun)) { begun[e] = 1; order[++k] = id }
	if ($0 ~ /execution_state` + museSays + `background_running/) state[id] = behind[id] = 1
	else if ($0 ~ /terminal_reason` + museSays + `cancelled by runtime client/) state[id] = 1
	else if ($0 ~ /terminal_status` + museSays + `/) {
		state[id] = 0
		if (id in behind) print "{\"payload_type\":\"" ended "\",\"line\":" $0 "}"
	}
}
END {
	n = 0; out = ""
	for (i = 1; i <= k; i++) {
		id = order[i]; if (!state[id]) continue
		if (++n <= max) out = out (n > 1 ? "," : "") "\"" ((id in name) ? name[id] : id) "\""
	}
	if (n) printf "{\"payload_type\":\"%s\",\"stopped\":%d,\"names\":[%s]}\n", event, n, out
}`

// museShellsOut is the script's command that adds to the stream the shells
// whose session's lines from this run its stdin holds ([museShellsJudge]).
func museShellsOut() string {
	return fmt.Sprintf("awk -v max=%d -v event=%s -v ended=%s %s", sandbox.MaxShellsNamed, museShellsEvent,
		museShellEndedEvent, shellword.Quote(museShellsJudge))
}
