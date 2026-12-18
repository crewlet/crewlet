package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A GROK BUILD RUN'S REQUESTS ARE ITS AGENT HOST'S DAEMON LOG LINES
// ([grokUsagePrefix]), its spend and its count alike: 2.0.15 writes one a
// request as it is answered, a subagent's (under its own conversation), the
// title's, a compaction's and a memory capture's included, none for a request
// a 429 refused (its retry writes one). Measured against a stand-in: 8 for 8,
// 10 for 10, 5 for 5 with a capture, the 6 answered before a SIGKILL all there
// after it. Every grok process writes a log, `daemon-<pid>-<hex>.log`, under
// [Paths.GrokDaemonLogs], which no setting moves but GROK_HOME (unset for a
// run), and exits with grok. A box runs one job at a time
// ([sandbox.PriorBox.ContinuesIn]), so every line past the launch's sizes is
// the run's ([grokDaemonPast]). The stream's `usage` lines miss the title's, a
// compaction's and a capture's, and usage.json is written once a turn ends.

// grokUsagePrefix opens a daemon log's line for one answered request, a JSON
// object after it ([grokDaemonLine]).
const grokUsagePrefix = "xai-grok-agent-host usage "

// grokLostLine and grokLostCall match a daemon log's line for a request that
// Grok sends again with no status refusing it, its main agent's or a
// subagent's: measured on 2.0.15, the first for a reply dropped or gone quiet
// part-way, the second for one that never began or that an error sent inside it
// broke off. A 500 is the second's line with `failure: "http", status: 500`,
// never the first's, whose `countAsServerError=true` is a reply gone quiet.
const (
	grokLostLine = `^warn @anysphere\/agent-client:turn-runner: \[AGENT_ERROR_DIAGNOSTICS\] requestId=[^ ]* ` +
		`originalRequestId=[^ ]* decision=RETRY (`
	grokLostCall = `^[0-9:.]* *INFO *Retrying a model call meta={.*failure: "transport"`
)

// grokUnanswered reads one daemon log's new lines for a request with no answer
// when its run ended ([unansweredMark]), the log's last change (UTC, HH:MM:SS) in
// the awk variable at: measured on 2.0.15, the first line for the main agent's or a
// subagent's, the second for a side request's ([sideMark]), as the session title's,
// which the host drops once the turn is over. A reply that broke off is worded
// otherwise (`TypeError: terminated`) and is sent again ([grokLostLine]).
//
// A REQUEST REFUSED AND WAITING TO BE SENT AGAIN ENDS ON THE SAME LINE, so one after
// a retry's, nothing answered or asked since, counts only once that retry's delay
// had passed; where no time says so, it counts. Grok writes the line before it exits
// where it ended by itself too, over a sub-agent's own sub-agent (4 runs of 4).
const grokUnanswered = `function s(t, a) { split(t, a, ":"); return a[1] * 3600 + a[2] * 60 + a[3] } ` +
	`/^` + grokUsagePrefix + `/ || /^@anysphere\/agent: Running step / { w = 0 } ` +
	`/^[0-9:.]* *INFO *Retrying a model call meta=[{]/ { w = match($0, /delayMs: [0-9]+/) ? substr($0, RSTART + 9, RLENGTH - 9) / 1000 : 0; from = s($1) } ` +
	`/^debug @anysphere\/agent-host:provider-runtime: Model call result rejected [{].*"error":"(AbortError:|Error: cancel_action)/ { ` +
	`gone = at ? s(at) + 1 - from : w; if (gone < 0) gone += 86400; if (!w || gone >= w) o = 1; w = 0 } ` +
	`/^[0-9:.]* *DEBUG *Model call result rejected meta=[{].*error: "AbortError:/ { side = 1 } `

// grokUsageMark is the type of the line a run's script adds to its stream once
// its harness exits, before the daemon log lines past the launch
// ([grokDaemonUsage]); the main record's mark ends them.
const grokUsageMark = "crewlet.grok_usage"

// grokRunStart is the part of a run's script that records, as it begins, each
// daemon log's size in bytes and name, a line each ([Paths.GrokDaemonStart]);
// none written, a log that could not be measured among them, means the run's
// requests are not counted off the logs, and gsz, the script's, says they were.
func grokRunStart(paths Paths) string {
	q := shellword.Quote
	start := q(paths.GrokDaemonStart())
	return unreadRecordShell + `gsz=; rm -f ` + start + ` && { gu=; crwhole ` + q(paths.GrokDaemonLogs()) + ` || gu=1; for f in ` +
		q(paths.GrokDaemonLogs()) + `/*.log; do if crplain "$f"; then gb=$(wc -c < "$f") || gu=1; printf '%s %s\n' "${gb##* }" "${f##*/}"; elif crthere "$f"; then gu=1; fi; done; [ -z "$gu" ]; } > ` +
		start + `.next && mv -f ` + start + `.next ` + start +
		` && gsz=1 || echo 'crewlet: the agent host logs were not measured as the run began, so its requests are read off its stream alone' >&2` + "\n"
}

// grokDaemonPast is the shell that prints the daemon logs' request lines and lost
// requests' marks ([grokLostLine]) written since the launch: each log from its
// last byte then (a line's end, read as an empty line), one it did not list whole, and each cut on a line
// of its own, so a line a killed process left unended joins no other. A log, or
// their directory, that is there and cannot be read is said
// ([unreadRecordShell], which its caller defines). No arithmetic: a size off wc
// may pass a 32-bit shell's integers.
func grokDaemonPast(paths Paths) string {
	q := shellword.Quote
	return grokDaemonLogs(paths, `grokpast | sed -n -e `+q("/^"+grokUsagePrefix+"/p")+` -e `+q("/^"+unreadRecordMark+"$/p")+` -e `+
		q("s/"+grokLostLine+".*/"+lostRequestMark+"/p")+` -e `+q("s/"+grokLostCall+".*/"+lostRequestMark+"/p"))
}

// grokDaemonLogs is the shell that runs each, a command, for every daemon log
// ([grokDaemonPast]): its path in f, and the lines it gained what grokpast prints.
func grokDaemonLogs(paths Paths, each string) string {
	q := shellword.Quote
	return `grokpast() { { if [ -z "$o" ] || [ "$o" = 0 ]; then cat "$f"; else tail -c +"$o" "$f"; fi || crunread; echo; }; }; ` +
		`if crrecords ` + q(paths.GrokDaemonLogs()) + `; then for f in ` + q(paths.GrokDaemonLogs()) +
		`/*.log; do crrecord "$f" || continue; o=$(awk -v n="${f##*/}" '$2 == n { print $1; exit }' ` + q(paths.GrokDaemonStart()) +
		`) || { crunread; continue; }; ` + each + `; done; fi`
}

// grokDaemonUsage is the part of a run's script that adds to its stream, once
// its harness has exited, the mark, the request lines the daemon logs gained
// ([grokDaemonPast]) and whether one, or a side request, had no answer
// ([grokUnanswered]); nothing where the launch recorded no sizes (gsz,
// [grokRunStart]), and a record of them gone since, or that cannot be read, is
// said.
func grokDaemonUsage(paths Paths) string {
	return unreadRecordShell + `if [ -n "$gsz" ]; then printf '\n%s\n' ` +
		shellword.Quote(`{"type":"`+grokUsageMark+`"}`) + `; if crplain ` + shellword.Quote(paths.GrokDaemonStart()) +
		`; then ` + grokDaemonPast(paths) + `; ` + grokDaemonLogs(paths, `grokpast | awk -v at="$(date -u -r "$f" +%H:%M:%S 2> /dev/null)" `+
		shellword.Quote(grokUnanswered+`END { if (o) print "\n" `+awkString(unansweredMark)+`; if (side) print "\n" `+awkString(sideMark)+` }`)) +
		`; else crunread; fi; fi` + "\n" + recordsRead()
}

// storeRequests implements [storeCounted]: the requests the daemon logs gained
// since the launch, one an invocation however often written; ok is false
// until the script has recorded the logs' sizes. A log, or the sizes, the box
// cannot read, or not within [storeCountWait], is [errStoreAnswer], never a
// lower count. ONE EXEC A READ, as a box lists no directory.
func (Grok) storeRequests(ctx context.Context, box sandbox.Sandbox, paths Paths) (int, bool, error) {
	q := shellword.Quote
	start := q(paths.GrokDaemonStart())
	res, err := box.Exec(ctx, storeCountBounded(unreadRecordShell+`crthere `+start+` || exit 0; if crplain `+start+`; then `+
		grokDaemonPast(paths)+`; else crunread; fi`+
		` | awk -v unread=`+q(unreadRecordMark)+` '$0 == unread { u = 1 } match($0, /"invocationId":"[^"]*"/) { k = substr($0, RSTART, RLENGTH); if (!(k in s)) { s[k] = 1; n++ } } END { if (u) print "unread"; else print "requests " n + 0 }'`,
		storeCountWait), sandbox.ExecOptions{TimeoutSec: storeCountWait.Seconds()})
	if err != nil {
		return 0, false, fmt.Errorf("executor: counting the run's requests in its Grok Build daemon logs: %w", err)
	}
	out := strings.TrimSpace(res.Stdout)
	if out == "" && res.ExitCode == 0 {
		return 0, false, nil
	}
	count, said := strings.CutPrefix(out, "requests ")
	n, err := strconv.Atoi(count)
	if !said || err != nil || n < 0 {
		return 0, false, fmt.Errorf("executor: counting the run's requests in its Grok Build daemon logs answered %q: %s: %w",
			firstLine(res.Stdout, transcriptDetailLimit), firstLine(res.Stderr, transcriptDetailLimit), errStoreAnswer)
	}
	return n, true, nil
}

// grokDaemonLine is what a run reads of a daemon log's request line, after its
// prefix: the invocation, read once however often written, and its tokens,
// inputTokens the whole prompt with its cached share in it and outputTokens
// the reply with its reasoning in it (measured on 2.0.15 against a stand-in
// stating 1,000 in with 400 cached and 7 out with 5 reasoning: 1000, 400, 7).
type grokDaemonLine struct {
	Usage struct {
		InvocationID string `json:"invocationId"`
		Usage        *struct {
			InputTokens        *int `json:"inputTokens"`
			OutputTokens       *int `json:"outputTokens"`
			InputTokensDetails struct {
				CachedTokens int `json:"cachedTokens"`
			} `json:"inputTokensDetails"`
		} `json:"usage"`
	} `json:"usage"`
}

// grokDaemon is a run's requests off the daemon log lines its script added
// ([grokUsageMark]): read says the script added them, partial that one did not
// read as 2.0.15 writes it, so the figure is not whole.
type grokDaemon struct {
	read, partial bool
	seen          idSet
	spent         runSpend
}

// line reads one line after the mark.
func (g *grokDaemon) line(line []byte) {
	rest, ok := bytes.CutPrefix(line, []byte(grokUsagePrefix))
	var l grokDaemonLine
	if !ok || json.Unmarshal(rest, &l) != nil || l.Usage.InvocationID == "" || l.Usage.Usage == nil ||
		l.Usage.Usage.InputTokens == nil || l.Usage.Usage.OutputTokens == nil {
		g.partial = true
		return
	}
	u := l.Usage.Usage
	in, cached, out := *u.InputTokens, u.InputTokensDetails.CachedTokens, *u.OutputTokens
	if in < 0 || out < 0 || cached < 0 || cached > in {
		g.partial = true
		return
	}
	if g.seen.has(l.Usage.InvocationID) {
		return
	}
	g.seen.add(l.Usage.InvocationID)
	g.spent.input += in - cached
	g.spent.cacheRead += cached
	g.spent.output += out
}

// grokShellMark is the type of the line a run's script adds for each shell the
// run left in the background: its task, and how the file Grok keeps its output
// in, which its start in the stream names, says it ended.
const grokShellMark = "crewlet.shell"

// grokShells is the part of a run's script that adds the [grokShellMark] lines:
// Grok stops a shell its run left without a line in the stream or the session's
// record, and writes `status: aborted` in the shell's file (2.0.15). Before the
// daemon lines' mark, after which every line is a log's.
func grokShells(paths Paths) string {
	return fmt.Sprintf(`grep -F '"type":"BackgroundTaskStarted"' %s | sed -n 's/.*"task_id":"\([^" \\]*\)".*"output_file":"\([^"\\]*\)".*/\1 \2/p' | while read -r gi gt; do gs=$(sed -n 's/^status: *\([a-z_]*\).*/\1/p' "$gt" 2> /dev/null | head -n 1); printf '{"type":"%s","task_id":"%%s","status":"%%s"}\n' "$gi" "$gs"; done
`, shellword.Quote(Grok{}.Output(paths).Stdout), grokShellMark)
}

// grokAgentMark is the type of the line a run's script adds for each sub-agent
// the run left at work in the background, one a sub-agent started included:
// Grok's word for how its latest turn ended, "" for none.
const grokAgentMark = "crewlet.subagent"

// grokOverEvent is the type of the line the script adds where it ended the
// harness ([grokOver]): the `end` Grok writes then, `cancelled`, is that end's.
const grokOverEvent = "crewlet.over"

// grokAgents is the shell function that prints each sub-agent the stream shows
// left at work in the background, with how its latest turn ended, `working`
// for one still in it: the last line of its transcript, one file an agent
// whatever started it, `{"type":"turn_ended","status":"success"}`, or `aborted`
// for one stopped (2.0.15).
func grokAgents(paths Paths) string {
	q := shellword.Quote
	return fmt.Sprintf(`grokagents() { sed -n '/"type":"tool_call_update"/s/.*"Subagent started in background\.\\nsubagent_id: \([0-9a-f-]*\)\\n.*/\1/p' %s | sort -u | while read -r ga; do
  ge=working; for gf in %s/*/agent-transcripts/*/subagents/"$ga".jsonl; do gl=$(tail -n 1 "$gf" 2> /dev/null | sed -n 's/^{"type":"turn_ended","status":"\([a-z_]*\)".*/\1/p'); [ -z "$gl" ] || ge=$gl; done
  echo "$ga $ge"; done; }
`, q(Grok{}.Output(paths).Stdout), q(paths.GrokProjects()))
}

// grokTurnDone is the type of the line the script adds where the main agent's
// latest turn ended by itself: 2.0.15 writes its `error` for a run's first
// prompt only as it exits, whatever the turn a sub-agent's end opened since came
// to (measured).
const grokTurnDone = "crewlet.turn_done"

// grokTurns is the shell function that prints Grok's log's line of the main
// agent's latest turn: its start or, with its outcome, its end. Of the lines past
// the log's size as the run begins alone, since a home keeps its log; its last
// byte, the newline before them, comes with them.
func grokTurns(paths Paths) string {
	return fmt.Sprintf(`gl=%s; gls=$(wc -c < "$gl" 2> /dev/null) || gls=0
grokturn() { tail -c +"$gls" "$gl" 2> /dev/null | grep -F '"sid":"'"$s"'"' | grep -F '"msg":"agent-host live turn ' | tail -n 1; }
`, shellword.Quote(paths.GrokLog()))
}

// grokOver is [overWatch]'s condition for a Grok Build run, whose stream tags
// no line with its agent: a background shell was started, since Grok leaves by
// itself where none runs; every sub-agent left in the background has ended;
// and the main agent has answered the last one, by its session's record, read
// by the run's helper on the node Grok unpacks as it first starts, or its latest
// turn failed or met the run's turn cap, by Grok's log: GROK WAITS ON A SHELL
// AFTER EITHER as after any other, and opens a turn on a sub-agent's end at once
// (measured on 2.0.15).
func grokOver(paths Paths) string {
	q := shellword.Quote
	return fmt.Sprintf(`{ grep -qF '"type":"BackgroundTaskStarted"' %s && ! grokagents | grep -q ' working$' && {
    grokturn | grep -qF -e '"outcome":"Failed"' -e '"outcome":"MaxStepsReached"' || {
    %s    [ -n "$gn" ] && "$gn" --no-warnings %s over %s/"$s"/session.sqlite %s %s 2> /dev/null; }; }; }`,
		q(Grok{}.Output(paths).Stdout), grokNode(paths), q(paths.GrokHelper()), q(paths.GrokSessions()),
		q(grokSummaryOpen), q(grokFeedbackOpen))
}

// grokAgentsEnded is the part of a run's script that adds the [grokAgentMark]
// lines, before the daemon lines' mark, after which every line is a log's.
func grokAgentsEnded() string {
	return fmt.Sprintf(`grokagents | while read -r ga ge; do [ "$ge" != working ] || ge=; printf '\n{"type":"%s","agent":"%%s","status":"%%s"}\n' "$ga" "$ge"; done
`, grokAgentMark)
}

// grokFlushSkipped is the part of a run's script that keeps a turn Grok
// completed a clean exit where only its memory capture did not finish: under
// --memory-flush 2.0.15 then exits 1, its error stream's last line
// [grokFlushSkippedLine], its stream ended `end_turn` and its session whole
// (measured: a capture answered unreadably twice). It marks the stream
// ([grokUnsavedMark]), so the run's transcript says no observation was saved;
// the job Grok's database keeps to retry goes with the next launch's emptying
// of memory-v2.
func grokFlushSkipped(paths Paths) string {
	return fmt.Sprintf(`if [ "$code" = 1 ] && grokturn | grep -qF '"outcome":"Completed"' && tail -n 1 %s 2> /dev/null | grep -q %s; then code=0; printf '\n%%s\n' %s; fi
`, shellword.Quote(paths.Err()), shellword.Quote("^"+grokFlushSkippedLine),
		shellword.Quote(`{"type":"`+grokUnsavedMark+`"}`))
}

// grokFlushSkippedLine opens the line 2.0.15 ends its error stream with where
// --memory-flush gave up on a turn's capture (measured), no character of it
// one a basic regular expression reads.
const grokFlushSkippedLine = "Error: memory flush skipped: "

// grokMemoryWritten is the part of a run's script that marks its stream
// ([grokMemoryMark]) where its memory-v2 Dream ran: a note it folded is
// archived (the 2.0.15 user guide), and no Dream was measured, so whether the
// daemon logs its requests as they do capture's is not known and the run's
// figure is short ([grokEvents.spendGap]). A file under an archive/ newer than
// the launch's record of the daemon logs ([grokRunStart]) is the run's; where
// none was written, any is, since a launch empties memory-v2 of all but what it
// restores, never an archive; so is a memory-v2 no find lists, a link or one
// closed. Before the daemon lines' mark, after which every line is a log's.
func grokMemoryWritten(paths Paths) string {
	q := shellword.Quote
	return fmt.Sprintf(`gm=%[1]s/memory-v2; if [ -d "$gm" ]; then if [ -L "$gm" ]; then gf=$gm; elif [ -f %[2]s ]; then gf=$(find "$gm" -path '*/archive/*' -type f -newer %[2]s 2> /dev/null) || gf=$gm; else gf=$(find "$gm" -path '*/archive/*' -type f 2> /dev/null) || gf=$gm; fi; [ -z "$gf" ] || printf '\n%%s\n' %[3]s; fi
`, q(paths.GrokHome()), q(paths.GrokDaemonStart()), q(`{"type":"`+grokMemoryMark+`"}`))
}
