package executor

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/shellword"
)

// Over marks that a run's script ended its harness because only background
// shells still ran ([overWatch]), cleared with every run.
func (p Paths) Over() string { return p.WorkDir() + "/run-over" }

// overWatch is the parts of a run's script around its harness that end it once
// the run is over and only background shells hold it: watch, a process beside
// the harness, started with it ([launchWatched]), and after, its stop. after
// leaves `over` set where the harness was ended so, and code 0: how the run's
// turns ended is in the stream.
//
// A RUN IS ITS MAIN AGENT'S TURN AND ITS SUB-AGENTS' WORK: a shell may never
// end. over is the shell condition that says so from the harness's own
// records, with `os` set on every look but the first; stop then ends the
// harness. IT IS ENDED ON THE SECOND LOOK RUNNING, so one nothing holds leaves
// by itself, and keeps its own status.
func overWatch(paths Paths, over, stop string) (watch, after string) {
	mark := shellword.Quote(paths.Over())
	// Its `kill -0 "$harness"` holds only while the harness's parent reaps it:
	// [launchWatched]'s `wait "$harness"`, or a foreground watch that forks
	// every poll. `kill -0` takes an unreaped harness for running ([goneFunction]).
	watch = fmt.Sprintf(`( oc= os=; trap 'kill "$oc" 2> /dev/null; exit' TERM
while kill -0 "$harness" 2> /dev/null; do
  sleep 1 & oc=$!; wait "$oc"
  %s || { os=; continue; }
  [ -n "$os" ] || { os=1; continue; }
  kill -0 "$harness" 2> /dev/null || exit
  : > %s; %s; exit
done ) &
opid=$!`, over, mark, stop)
	after = fmt.Sprintf(`[ -z "${opid:-}" ] || { kill "$opid" 2> /dev/null; wait "$opid" 2> /dev/null; }
opid= over=; [ ! -e %s ] || [ -n "$endasked" ] || { over=1 code=0; }
`, mark)
	return watch, after
}

// overInterrupt is [overWatch]'s stop for a harness that stops its shells and
// exits on SIGINT, killed where it has not within ten seconds: Claude Code
// 2.1.310 took 0.7 s and Copilot 1.0.129 0.07 s.
const overInterrupt = `kill -INT "$harness"; ` + overLeaves

// overLeaves waits ten seconds for a harness told to end, then kills it.
const overLeaves = `for oi in 1 2 3 4 5 6 7 8 9 10; do kill -0 "$harness" 2> /dev/null || exit; sleep 1; done; kill -KILL "$harness" 2> /dev/null`

// claudeOverEvent is the type of the line the script ends a run's stream with
// where it ended the harness ([claudeOver]): the run's result, which the lines
// Claude Code writes as it stops its shells follow, and a run's result is its
// stream's last line ([ClaudeCode.Output]).
const claudeOverEvent = "crewlet.over"

// claudeResultLine is grep's patterns for a result line, whose type is not
// always its first key (2.1.310).
const claudeResultLine = `-e '^{"type":"result"' -e '^{"[^t].*"type":"result"'`

// claudeOver is [overWatch]'s condition for Claude Code, whose print mode waits
// for a background shell as for a sub-agent: the stream's last list of
// background tasks names shells and nothing else, and the main agent's turn has
// its result, of a request made since the last sub-agent left that list.
func claudeOver(paths Paths) string {
	return fmt.Sprintf(`{ tail -n 50 %[1]s | grep -q %[2]s && awk '
    /^\{"type":"system","subtype":"background_tasks_changed"/ { n = split("x" $0, part, /"task_type":"/); held = 0
      for (i = 2; i <= n; i++) if (part[i] !~ /^local_bash"/) held = 1
      if (was && !held) left = NR; was = held; shells = n > 1 && !held; next }
    /^\{"type":"system","subtype":"init"/ { asked = NR; next }
    /^\{"type":"user"/ { if ($0 !~ /"parent_tool_use_id":"/) asked = NR; next }
    /^\{"type":"result"/ || /^\{"[^t].*"type":"result"/ { done = NR }
    END { exit !(shells && done > asked && asked > left) }' %[1]s; }`,
		shellword.Quote(ClaudeCode{}.Output(paths).Stdout), claudeResultLine)
}

// claudeOverLine prints the [claudeOverEvent] line where the script ended the run, or
// where the stream's last line is not how it ended: its last turn asked its model
// nothing ([claudeResults]), or a hook ended that for good, whose result has no text and
// whose last words the line carries as `said` ([claudeSaid]).
func claudeOverLine(paths Paths) string {
	return fmt.Sprintf(`said=; if %s; then said=1; fi
idled=; if %s; then idled=1; fi
if [ -n "$over$said$idled" ]; then printf '{"type":"%s","result":'; %s | tr -d '\n'; [ -z "$said" ] || { printf ',"said":'; cat %s; }; printf '}\n'; fi
`, claudeSaid(paths), claudeResults(paths, "exit !(at < newest)"), claudeOverEvent,
		claudeResults(paths, `if (at) print last`), shellword.Quote(paths.ClaudeSaid()))
}

// claudeResults is an awk program over the stream's results that ends in end: last is the
// run's own, at its line, and newest the line of the stream's last. They differ where
// Claude Code went on to A TURN THAT ASKED ITS MODEL NOTHING, a success of no turns: one it
// takes on the end of a sub-agent whose report it has handed over already (measured on
// 2.1.345, 2.1.352 and 2.1.358; none on 2.1.330 or before), which has no words, or one a
// UserPromptSubmit hook refused, on a background command's end say, which has the hook's
// (2.1.358). Read as the run's result, either took the answer with it.
func claudeResults(paths Paths, end string) string {
	return fmt.Sprintf(`awk '/^\{"type":"result"/ || /^\{"[^t].*"type":"result"/ { newest = NR
      if (at && /"num_turns":0[,}]/ && /"subtype":"success"/ && !/"is_error":true/) next
      at = NR; last = $0 }
    END { %s }' %s`, end, shellword.Quote(ClaudeCode{}.Output(paths).Stdout))
}

// copilotOverEvent is the type of the line the script adds where it ended the
// harness ([copilotOver]): the abort and status Copilot reports then are its
// own end's, not the run's.
const copilotOverEvent = "crewlet.over"

// copilotOver is [overWatch]'s condition for GitHub Copilot CLI, whose stream
// lists no background work: the main agent is idle, or its turn failed, and the engine
// ended the run ([Paths.HoldEnded]); or it is so after a request made since it was last
// handed a sub-agent's answer, and every sub-agent that started has ended and been
// handed, as [copilotEvents] reads both, or its prompt was refused, which hands it for
// good. ONE GIVEN MORE WORK STARTS AND ENDS WITH ITS OWN TURNS: no `subagent` line says
// either (1.0.129), so it ends with the turn whose last message asked for no tool.
// NEVER A RUN THE ENGINE HOLDS ([copilotAsking]).
func copilotOver(paths Paths) string {
	return fmt.Sprintf(`{ ! %[2]s && tail -n 50 %[1]s | grep -q -e '^{"type":"assistant.idle"' -e '^{"type":"session.error"' && awk -v ended="$([ ! -s %[3]s ] || echo 1)" '
    function val(s, k) { return match(s, "\"" k "\":\"[^\"]*\"") ? substr(s, RSTART + length(k) + 4, RLENGTH - length(k) - 5) : "" }
    function works(a) { work[a] = 1; delete owed[a]; delete said[a] }
    function hand(a) { if (a in owed) { delete owed[a]; told = NR } }
    function ends(a) { if (a in work) { delete work[a]; if (!(a in nested)) owed[a] = 1 } }
    { type = substr($0, 10, index(substr($0, 10), "\"") - 1); at = index($0, ",\"agentId\":\"")
      who = type == "system.notification" ? "" : val(at ? substr($0, at) : "", "agentId") }
    type == "system.notification" { kind = substr($0, index($0, "\"kind\":{")); hand(val(kind, "agentId"))
      if (run = val(kind, "runId")) for (a in flow) if (flow[a] == run) hand(a)
      next }
    type == "subagent.started" { data = substr($0, 1, at); works(who); call[who] = val(data, "toolCallId")
      if (index(data, "\"parentId\":\"")) nested[who] = 1
      if (run = val(data, "workflowRunId")) flow[who] = run
      next }
    type == "tool.execution_start" { if (val($0, "toolName") ~ /^(read|write)_agent$/) { id = val($0, "toolCallId")
        asks[id] = val($0, "agent_id"); gives[id] = val($0, "toolName") == "write_agent"
        if (match($0, /"agent_ids":\[[^]]*/)) asks[id] = substr($0, RSTART + 13, RLENGTH - 13) } }
    type == "tool.execution_complete" { id = val($0, "toolCallId"); if (gives[id] && /"success":true/) { n = split(asks[id], to, /[",]+/); for (i = 1; i <= n; i++) if (to[i] != "") works(to[i]) }
      if (who == "") { if (id in asks && !gives[id]) hand(asks[id]); for (a in call) if (call[a] == id) hand(a) } }
    who != "" { if (type == "assistant.turn_start") { if (!(who in work)) works(who); delete said[who] }
      else if (type == "assistant.message") { if (/"toolRequests":\[\]/) said[who] = 1; else delete said[who] }
      else if (type ~ /^subagent\.(completed|failed)$/ || type == "assistant.turn_end" && (who in said)) ends(who)
      next }
    /"parentToolCallId":"/ { next }
    type == "session.warning" && /"warningType":"policy_blocked"/ { split("", owed) }
    type == "assistant.turn_start" { done = 0 }
    type == "model.call_start" { asked = NR }
    type == "assistant.idle" || type == "session.error" { done = NR }
    type == "result" { done = 0 }
    END { if (ended) exit !(done > asked)
      for (a in work) exit 1; for (a in owed) exit 1; exit !(done > asked && asked > told) }' %[1]s; }`,
		shellword.Quote(Copilot{}.Output(paths).Stdout), copilotAsking(paths), shellword.Quote(paths.HoldEnded()))
}

// copilotAsking is the shell condition that the process holding the run open
// ([Paths.CopilotAsking]) lives: its pid AND ITS START, which a later process
// given the same pid has not (copilot_hold.mjs, startOf).
func copilotAsking(paths Paths) string {
	return fmt.Sprintf(`{ [ -s %[1]s ] && read -r ap as < %[1]s && [ -n "$as" ] && if [ -e /proc/self/stat ]; then
      an=$(sed -n '$s/.*) //p' "/proc/$ap/stat" 2> /dev/null | cut -d ' ' -f 20)
    else an=$(LC_ALL=C ps -o lstart= -p "$ap" 2> /dev/null | awk '{ $1 = $1; print }'); fi && [ "$an" = "$as" ]; }`,
		shellword.Quote(paths.CopilotAsking()))
}
