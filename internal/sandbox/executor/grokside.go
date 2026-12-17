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
// session title's and a compaction's included, and none for a request a 429
// refused (its retry writes one). Measured against a stand-in: 8 for 8, 10 for
// 10, and the 6 answered before a SIGKILL all there after it. Every grok
// process writes a log of its own (`daemon-<pid>-<hex>.log`) under
// [Paths.GrokDaemonLogs], which no setting moves but GROK_HOME (unset for a
// run), and exits with grok. A box runs one job at a time
// ([sandbox.PriorBox.ContinuesIn]), so every line past the launch's sizes is
// the run's ([grokDaemonPast]). The stream's `usage` lines miss the title's and
// a compaction's, and usage.json is written once a turn ends.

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
// had passed; where no time says so, it counts.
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

// grokMemoryWritten is the part of a run's script that marks its stream
// ([grokMemoryMark]) where the run wrote under ~/.grok/memory-v2 anyway:
// `--no-memory` keeps memory-v2 off unless a requirements.toml turns it on,
// and then its capture requests are in no count, so the run's figure is short
// ([grokEvents.spendGap]). A file newer than the launch's record of the daemon
// logs ([grokRunStart]) is the run's; where none was written, any file is,
// since a figure said to be short when it is whole misleads less than the
// reverse; so is a directory no find lists, a link or one closed. Before the
// daemon lines' mark, after which every line is a log's.
func grokMemoryWritten(paths Paths) string {
	q := shellword.Quote
	return fmt.Sprintf(`gm=%[1]s/memory-v2; if [ -d "$gm" ]; then if [ -L "$gm" ]; then gf=$gm; elif [ -f %[2]s ]; then gf=$(find "$gm" -type f -newer %[2]s 2> /dev/null) || gf=$gm; else gf=$(find "$gm" -type f 2> /dev/null) || gf=$gm; fi; [ -z "$gf" ] || printf '\n%%s\n' %[3]s; fi
`, q(paths.GrokHome()), q(paths.GrokDaemonStart()), q(`{"type":"`+grokMemoryMark+`"}`))
}
