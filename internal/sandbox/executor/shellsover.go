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
// 2.1.310 took 0.7 s and Copilot 1.0.114 0.5 s.
const overInterrupt = `kill -INT "$harness"; for oi in 1 2 3 4 5 6 7 8 9 10; do kill -0 "$harness" 2> /dev/null || exit; sleep 1; done; kill -KILL "$harness" 2> /dev/null`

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

// claudeOverLine prints the [claudeOverEvent] line.
func claudeOverLine(paths Paths) string {
	return fmt.Sprintf(`if [ -n "$over" ]; then printf '{"type":"%s","result":'; grep %s %s | sed -n '$p' | tr -d '\n'; printf '}\n'; fi
`, claudeOverEvent, claudeResultLine, shellword.Quote(ClaudeCode{}.Output(paths).Stdout))
}

// copilotOverEvent is the type of the line the script adds where it ended the
// harness ([copilotOver]): the abort and status Copilot reports then are its
// own end's, not the run's.
const copilotOverEvent = "crewlet.over"

// copilotOver is [overWatch]'s condition for GitHub Copilot CLI, whose stream
// lists no background work: the main agent is idle, or its turn failed, since
// a request it made after the last sub-agent ended, and every sub-agent that
// started has ended. ONE GIVEN MORE WORK STARTS AND ENDS WITH ITS OWN TURNS: no
// `subagent` line says either (1.0.114), so it ends with the turn whose last
// message asked for no tool.
func copilotOver(paths Paths) string {
	return fmt.Sprintf(`{ tail -n 50 %[1]s | grep -q -e '^{"type":"assistant.idle"' -e '^{"type":"session.error"' && awk '
    /^\{"type":"(subagent\.(started|completed|failed)|assistant\.(turn_start|turn_end|message))"/ && match($0, /"agentId":"[^"]*"/) {
      id = substr($0, RSTART, RLENGTH)
      if ($0 ~ /^\{"type":"(subagent\.started|assistant\.turn_start)"/) { at[id] = 1; delete said[id] }
      else if ($0 ~ /^\{"type":"assistant\.message"/) { if ($0 ~ /"toolRequests":\[\]/) said[id] = 1; else delete said[id] }
      else if ($0 !~ /^\{"type":"assistant\.turn_end"/ || (id in said)) { delete at[id]; left = NR }
      next }
    /"(agentId|parentToolCallId)":"/ { next }
    /^\{"type":"assistant\.turn_start"/ { asked = NR }
    /^\{"type":"(assistant\.idle|session\.error)"/ { done = NR }
    /^\{"type":"result"/ { done = 0 }
    END { for (id in at) exit 1; exit !(done > asked && asked > left) }' %[1]s; }`,
		shellword.Quote(Copilot{}.Output(paths).Stdout))
}
