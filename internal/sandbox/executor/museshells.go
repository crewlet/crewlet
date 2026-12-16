package executor

import (
	"encoding/json"
	"fmt"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// museShellsEvent is the type of the line a run's script adds to its stream
// for each session's shells that ended with the run ([museShellsOut]).
const museShellsEvent = "crewlet.muse_shells"

// museShellsJudge is the awk that reads a Muse Code session's records on stdin
// (its lines from this run) and prints the shells that ended with it, measured
// on 1.4.25: a shell's task names its command in task_stream_linked's
// display.prompt_preview, and its output chunks (`exec-` chunk ids, under the
// task's id) say background_running while it works, then a terminal_status;
// "cancelled by runtime client" is the status Muse's own end leaves. One line,
// `{"payload_type":…,"stopped":N,"names":[…]}`, names the first max in the
// order they started, each its preview's first line (at most 800 bytes, never
// ending mid-escape) else its task's id; none where no shell ended so.
const museShellsJudge = `function trail(s,   n) { n = 0; while (n < length(s) && substr(s, length(s) - n, 1) == "\\") n++; return n }
function cut(s,   i, t) {
	i = index(s, "\\n"); if (i) s = substr(s, 1, i - 1)
	if (length(s) > 800) s = substr(s, 1, 800)
	if (match(s, /\\u[0-9A-Fa-f]?[0-9A-Fa-f]?[0-9A-Fa-f]?$/)) { t = substr(s, 1, RSTART - 1); if (trail(t) % 2 == 0) s = t }
	if (trail(s) % 2 == 1) s = substr(s, 1, length(s) - 1)
	return s
}
function task(l) { if (match(l, /"task_id":"[^"\\]*"/)) return substr(l, RSTART + 11, RLENGTH - 12); return "" }
/"kind":"task_stream_linked"/ {
	id = task($0)
	if (id != "" && match($0, /"prompt_preview":"([^"\\]|\\.)*"/)) name[id] = cut(substr($0, RSTART + 18, RLENGTH - 19))
	next
}
/chunk_id\\": \\"exec-/ {
	id = task($0); if (id == "") next
	if (!(id in state)) order[++k] = id
	if ($0 ~ /execution_state\\": \\"background_running/ || $0 ~ /terminal_reason\\": \\"cancelled by runtime client/) state[id] = 1
	else if ($0 ~ /terminal_status\\": \\"/) state[id] = 0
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
	return fmt.Sprintf("awk -v max=%d -v event=%s %s", sandbox.MaxShellsNamed, museShellsEvent,
		shellword.Quote(museShellsJudge))
}

// museShells is a run's shells that ended with it, as its script's lines name
// them ([museShellsEvent]): the first [sandbox.MaxShellsNamed] names, kept
// across the main thread's and its subagents' sessions, and how many in all.
type museShells struct {
	names   []string
	stopped int
}

// line adds one session's line.
func (s *museShells) line(raw []byte) {
	var l struct {
		Stopped int      `json:"stopped"`
		Names   []string `json:"names"`
	}
	if json.Unmarshal(raw, &l) != nil || l.Stopped < len(l.Names) {
		return
	}
	s.stopped += l.Stopped
	for _, name := range l.Names {
		if len(s.names) < sandbox.MaxShellsNamed {
			s.names = append(s.names, name)
		}
	}
}

// on is res with its shells named ([sandbox.BoundShells]), the rest counted.
func (s *museShells) on(res sandbox.Result) sandbox.Result {
	kept, more := sandbox.BoundShells(s.names)
	res.ShellsStopped, res.ShellsStoppedMore = kept, more+s.stopped-len(s.names)
	return res
}
