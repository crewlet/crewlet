package executor

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// codexShellsEvent is the type of the line a Codex run's script adds to its
// stream for each thread's shells that ended with the run ([codexShells]).
const codexShellsEvent = "crewlet.codex_shells"

// codexShellsJudge is the awk that reads a Codex rollout on stdin (its lines
// from this run) and prints the shells that ended with it, measured on 0.171.0:
// an exec_command call whose own output says "Process running with session ID
// N" above its "Output:" (below it is the command's own) went on in the
// background (a write_stdin poll's says it too, of the same session), and
// ended there unless a poll's output said it exited, or its
// CommandExecution item_completed came before the thread's last task_complete
// or with an exit of its own; Codex's own end records one still working after
// that task_complete with exit_code -1, a kill nothing. One line,
// `{"type":…,"stopped":N,"names":[…]}`, names the first max in the order they
// went to the background, each its call's `cmd` ([shellNamesAwk]), else its
// call's id; none where no shell ended so.
const codexShellsJudge = shellNamesAwk + `function call(l) { if (match(l, /"call_id":"[^"\\]*"/)) return substr(l, RSTART + 11, RLENGTH - 12); return "" }
function argcmd(l,   i, c, t, esc) {
	if (!match(l, /\\"cmd\\": *\\"/)) return ""
	t = ""; esc = 0
	for (i = RSTART + RLENGTH; i <= length(l) && length(t) <= 800; i++) {
		c = substr(l, i, 1)
		if (c == "\\") { i++; c = substr(l, i, 1); if (c != "\\" && c != "\"") c = "\\" c }
		if (!esc && c == "\"") break
		esc = !esc && c == "\\"
		t = t c
	}
	return cut(t)
}
/"type":"function_call"[,}]/ && /"name":"exec_command"/ { id = call($0); if (id != "") { execs[id] = 1; name[id] = argcmd($0) }; next }
/"type":"function_call"[,}]/ && /"name":"write_stdin"/ { id = call($0); if (id != "" && match($0, /\\"session_id\\": *[0-9]+/)) { s = substr($0, RSTART, RLENGTH); sub(/.*[^0-9]/, "", s); polled[id] = s }; next }
/"type":"function_call_output"/ {
	id = call($0); if (id == "") next
	o = index($0, "\\nOutput:"); st = o ? substr($0, 1, o) : $0
	if ((id in execs) && !(id in yielded) && match(st, /Process running with session ID [0-9]+/)) {
		yielded[id] = 1; order[++k] = id; s = substr(st, RSTART + 32, RLENGTH - 32); session[s] = id
	} else if ((id in polled) && st ~ /Process exited with code/ && (polled[id] in session)) exited[session[polled[id]]] = 1
	next
}
/"type":"task_complete"/ { last = NR; next }
/"type":"item_completed"/ && match($0, /"item":[{]"type":"CommandExecution","id":"[^"\\]*"/) {
	id = substr($0, RSTART + 40, RLENGTH - 41); at[id] = NR; killed[id] = ($0 ~ /"exit_code":-1[,}]/)
}
END {
	n = 0; out = ""
	for (i = 1; i <= k; i++) {
		id = order[i]
		if ((id in exited) || ((id in at) && (at[id] < last || !killed[id]))) continue
		if (++n <= max) out = out (n > 1 ? "," : "") "\"" ((name[id] != "") ? name[id] : id) "\""
	}
	if (n) printf "{\"type\":\"%s\",\"stopped\":%d,\"names\":[%s]}\n", event, n, out
}`

// codexShells is the part of a Codex run's `finish` that adds the shells that
// ended with the run ([codexShellsJudge]): the run's own rollout's from its
// lines at the launch, and each of its sub-agents', a rollout written since
// the run's record ([Paths.SessionRecord]) that names the run's session, as
// [codexSpawned] finds them.
func codexShells(paths Paths) string {
	judge := fmt.Sprintf("awk -v max=%d -v event=%s %s", sandbox.MaxShellsNamed, codexShellsEvent,
		shellword.Quote(codexShellsJudge))
	return fmt.Sprintf(`[ -z "$r" ] || ! crplain "$r" || crpast "$before" "$r" | %[3]s
[ -z "$sid" ] || [ ! -e %[2]s ] || find -H %[1]s -name 'rollout-*.jsonl' ! -name "rollout-*-$sid.jsonl" -newer %[2]s 2> /dev/null | LC_ALL=C sort | while IFS= read -r sf; do ! crplain "$sf" || ! grep -q -F '"session_id":"'"$sid"'"' "$sf" 2> /dev/null || %[3]s < "$sf"; done
`, shellword.Quote(paths.CodexSessions()), shellword.Quote(paths.SessionRecord()), judge)
}
