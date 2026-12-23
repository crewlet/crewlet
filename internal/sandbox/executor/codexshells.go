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
// ended there unless a poll's output said it exited, or its CommandExecution
// item_completed came before the thread's last turn ended or with an exit of
// its own; Codex's own end records one still working after that with exit_code
// -1, a kill nothing. One line, `{"type":…,"stopped":N,"names":[…]}`, names the
// first max in the order they went to the background, each its call's `cmd`
// ([shellNamesAwk]), else its call's id, a program's as [codexProgramShells]
// says; none where no shell ended so.
const codexShellsJudge = shellNamesAwk + codexProgramShells + `function call(l) { if (match(l, /"call_id":"[^"\\]*"/)) return substr(l, RSTART + 11, RLENGTH - 12); return "" }
function argcmd(l,   i, c, t, esc) {
	if (!match(l, /[^A-Za-z0-9_]cmd(\\")?: *\\"/)) return ""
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
		s = substr(st, RSTART + 32, RLENGTH - 32); session[s] = id; went(id)
	} else if ((id in polled) && st ~ /Process exited with code/ && (polled[id] in session)) exited[session[polled[id]]] = 1
	next
}
/"type":"task_complete"/ || /"type":"turn_aborted"/ { last = NR; next }
/"type":"item_completed"/ && match($0, /"item":[{]"type":"CommandExecution","id":"[^"\\]*"/) {
	id = substr($0, RSTART + 40, RLENGTH - 41); dead = ($0 ~ /"exit_code":-1[,}]/)
	if (!(id in execs)) id = ended($0, id, dead)
	at[id] = NR; killed[id] = dead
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

// codexProgramShells is the part of that awk for a shell a program started, as
// most of Codex's models start each (its code mode): its exec_command is no
// call of the rollout's (measured on 0.171.0 and 0.180.0), so it is known by
// its process id. Its CommandExecution holds that and the command. A kill
// leaves only what the program printed: the command's result, printed whole,
// calls the same id its session_id where the command went on, and names it by
// the `cmd` of a program holding one alone, else by the program's id.
const codexProgramShells = `function went(id) { if (!(id in yielded)) { yielded[id] = 1; order[++k] = id } }
function ended(l, id, dead,   p) {
	if (!match(l, /"process_id":"[0-9]+"/)) return id
	p = "p" substr(l, RSTART + 14, RLENGTH - 15)
	if (dead) { name[p] = lastword(l); went(p) }
	return p
}
function lastword(l,   i, c, t, body, esc) {
	if (!match(l, /"command":[[]/)) return ""
	t = ""; body = 0; esc = 0
	for (i = RSTART + RLENGTH; i <= length(l) && length(t) <= 800; i++) {
		c = substr(l, i, 1)
		if (!body) { if (c == "]") break; if (c == "\"") { body = 1; t = "" } }
		else if (!esc && c == "\"") body = 0
		else { esc = !esc && c == "\\"; t = t c }
	}
	return cut(t)
}
/"type":"custom_tool_call"[,}]/ { id = call($0); l = $0; if (id != "" && gsub(/[^A-Za-z0-9_]cmd(\\")?: *\\"/, "&", l) == 1) name[id] = argcmd($0); next }
/"type":"custom_tool_call_output"/ {
	id = call($0); l = $0
	while (match(l, /\\"wall_time_seconds\\": *[-+.0-9eE]+,(\\n)? *\\"session_id\\": *[0-9]+/)) {
		s = substr(l, RSTART, RLENGTH); l = substr(l, RSTART + RLENGTH); sub(/.*[^0-9]/, "", s); p = "p" s
		if (!(p in yielded)) name[p] = (name[id] != "") ? name[id] : id
		went(p)
	}
	next
}
`

// codexShells is the part of a Codex run's `finish` that adds the shells that
// ended with the run ([codexShellsJudge]): the run's own rollout's from its
// lines at the launch, and each of its sub-agents', a rollout written since
// the run's record ([Paths.SessionRecord]) that names the run's session, as
// [codexSpawned] finds them.
func codexShells(paths Paths) string {
	judge := fmt.Sprintf("awk -v max=%d -v event=%s %s", sandbox.MaxShellsNamed, codexShellsEvent,
		shellword.Quote(codexShellsJudge))
	return fmt.Sprintf(`[ -z "$r" ] || ! crplain "$r" || crpast "$before" "$r" | %[3]s
[ -z "$sid" ] || [ ! -e %[2]s ] || find %[1]s -name 'rollout-*.jsonl' ! -name "rollout-*-$sid.jsonl" -newer %[2]s 2> /dev/null | LC_ALL=C sort | while IFS= read -r sf; do ! crplain "$sf" || ! grep -q -F '"session_id":"'"$sid"'"' "$sf" 2> /dev/null || %[3]s < "$sf"; done
`, shellword.Quote(paths.CodexSessions()), shellword.Quote(paths.SessionRecord()), judge)
}
