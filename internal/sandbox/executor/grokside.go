package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A GROK BUILD RUN'S REQUESTS ARE ITS AGENT HOST'S DAEMON LOG LINES: 2.0.15
// writes a usage line ([grokUsagePrefix]) as each request is answered, a
// subagent's (under its own conversation), the title's, a compaction's and a
// capture's included, none for one a 429 refused, whose retry writes one
// (measured: 8 for 8, 10 for 10, 5 for 5 with a capture, the 6 answered before
// a SIGKILL all there): its spend. Each grok process writes a log,
// `daemon-<pid>-<hex>.log`, under [Paths.GrokDaemonLogs], which only GROK_HOME
// (unset for a run) moves. A box runs one job at a time
// ([sandbox.PriorBox.ContinuesIn]), so in its home every line past the launch's
// sizes is the run's ([grokDaemonPast]), unlike one out of it ([grokCharged]). The
// stream's `usage` lines miss the title's, a compaction's and a capture's, and
// usage.json comes once a turn ends. The cap counts steps ([grokStepPrefix]).

// grokUsagePrefix opens a daemon log's line for one answered request, a JSON
// object after it ([grokDaemonLine]).
const grokUsagePrefix = "xai-grok-agent-host usage "

// grokStepPrefix opens the daemon log line the turn cap counts
// ([grokCapLines]), Grok's words, not Crewlet's: 2.0.15 logs one as each
// agent's step starts its request, the main agent's and a subagent's (its
// toolName TASK) alike, and none for the title, a compaction or a capture
// (testdata/grok/2.0.15/turn-cap.measured.txt; every *.daemon-log.txt there,
// TestGrokCountsEachAgentStepOfEveryRecordedLog). A release that words it
// otherwise logs none, which the count reads as unknown ([errGrokUnmarked]).
const grokStepPrefix = "@anysphere/agent: Running step "

// grokTurnPrefix opens the daemon log line 2.0.15 writes as a conversation's
// turn starts, a JSON object naming its `conversationId` after it, before any
// step or usage line; and grokServingOpen, grokServingAt and grokServingEnd are
// the words around the one directory a log's `[mcp <name>] serving <dir>; …`
// names before that: where its Grok started, its links resolved (measured with
// ~/.grok, and with the home itself, a link; each *.daemon-log.txt under
// testdata/grok holds one). Its socket's line names where ~/.grok leads instead,
// whichever box wrote it.
const (
	grokTurnPrefix  = "@anysphere/agent-host:turn-routing: Selected Agent Host turn runtime "
	grokServingOpen = "[mcp "
	grokServingAt   = "] serving "
	grokServingEnd  = "; its MCP servers start at their first use"
)

// grokWhoseLog reads a daemon log to its first answered request, past which a
// line may hold what a tool or a message said, and prints own where a turn or
// that request is the session's in the awk variable own, else 1 where the log
// shows a request asked, 0 where not, then the directory its Grok started in,
// none where the log names none, two that differ, or in another form.
func grokWhoseLog() string {
	return `BEGIN { at = ` + awkString(grokServingAt) + `; end = ` + awkString(grokServingEnd) + ` } ` +
		`index($0, ` + awkString(grokServingOpen) + `) == 1 && (i = index($0, at)) { ` +
		`p = substr($0, i + length(at)); n = length(p) - length(end); ` +
		`if (n < 1 || substr(p, n + 1) != end || (dir != "" && dir != substr(p, 1, n))) bad = 1; else dir = substr(p, 1, n) } ` +
		`index($0, ` + awkString(grokStepPrefix) + `) == 1 { asked = 1 } ` +
		`index($0, ` + awkString(grokTurnPrefix) + `) == 1 || index($0, ` + awkString(grokUsagePrefix) + `) == 1 { ` +
		`asked = 1; if (index($0, own)) { print "own"; done = 1; exit } } ` +
		`index($0, ` + awkString(grokUsagePrefix) + `) == 1 { exit } ` +
		`END { if (!done) print (asked + 0) (bad ? "" : dir) }`
}

// grokCharged defines grokcharged, whether the daemon log $1 is charged to the
// run, its session $s: 0 for one that is, 1 for one that is not, another box's or
// one that shows no request yet, 2 where it does not say, so the run is short,
// and 3 where it could not be read. In the box's home every log is ([boxhome]).
// Out of it a log is the run's by its session, or by the directory its Grok
// started in: ANOTHER BOX'S LIVE RUN, OR THE PERSON'S OWN GROK, LOGS BESIDE THIS
// RUN'S. Never by its name's process id, which two containers may share.
// internal/notehelper's grokDaemonCount judges alike.
func grokCharged(paths Paths) string {
	return homeInsideShell(paths.Home) + whoseShell(paths.Home) + `grokall=; ! crinhome ` + shellword.Quote(paths.GrokDaemonLogs()) + ` || grokall=1
grokcharged() { [ -z "$grokall" ] || return 0
gd=$(awk -v own='"conversationId":"'"${s-}"'"' ` + shellword.Quote(grokWhoseLog()) + ` "$1" 2> /dev/null) || return 3
[ "$gd" != own ] || return 0
crwhose "${gd#?}"; case $?$gd in 0*) return 0 ;; 1* | 20*) return 1 ;; esac; return 2; }
`
}

// errGrokUnmarked is daemon logs that gained answered requests and no agent's
// step ([grokStepPrefix]): a release that no longer logs the line, so the
// run's turn count is unknown, never 0 and never its requests, and a capped
// run fails, its cap not held ([grokUnmarkedWhat]): --max-turns holds each
// turn's main agent alone. A run that ends after its title's answer and
// before its first step reads so too.
var errGrokUnmarked = fmt.Errorf("executor: the run's Grok Build daemon logs show requests answered and no agent's step: %w",
	errStoreAnswer)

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
// Grok's own log ([Paths.GrokLog]) has a line too, 0 where it is not there yet and
// none where it could not be measured, so a Stop hook then goes without it.
func grokRunStart(paths Paths) string {
	q := shellword.Quote
	start := q(paths.GrokDaemonStart())
	return unreadRecordShell + `gsz=; rm -f ` + start + ` && { gu=; crrootwhole ` + q(paths.GrokDaemonLogs()) + ` || gu=1; for f in ` +
		q(paths.GrokDaemonLogs()) + `/*.log; do if crplain "$f"; then gb=$(wc -c < "$f") || gu=1; printf '%s %s\n' "${gb##* }" "${f##*/}"; elif crthere "$f"; then gu=1; fi; done; ` +
		`f=` + q(paths.GrokLog()) + `; if crplain "$f"; then gb=$(wc -c < "$f") && printf '%s %s\n' "${gb##* }" "${f##*/}"; elif ! crthere "$f"; then printf '0 %s\n' "${f##*/}"; fi; [ -z "$gu" ]; } > ` +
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
	return grokDaemonLines(paths, `-e `+q("/^"+grokUsagePrefix+"/p")+` -e `+
		q("s/"+grokLostLine+".*/"+lostRequestMark+"/p")+` -e `+q("s/"+grokLostCall+".*/"+lostRequestMark+"/p"), `crunread`)
}

// grokDaemonLines is the shell that prints what the sed expressions exprs
// print of the daemon logs' lines written since the launch ([grokDaemonPast]),
// and [unreadRecordMark] for each that could not be read, unplaced as
// [grokDaemonLogs] runs it.
func grokDaemonLines(paths Paths, exprs, unplaced string) string {
	return grokDaemonLogs(paths, `grokpast | sed -n `+exprs+` -e `+shellword.Quote("/^"+unreadRecordMark+"$/p"), unplaced)
}

// grokCapLines is the shell that prints, for the daemon logs' lines written
// since the launch, s for each agent's step ([grokStepPrefix]), what the turn
// cap counts, and u for each answered request. A STEP, NOT A REQUEST: the
// title, a compaction and a capture are spend, never a turn, and --max-turns
// bounds none (measured at a cap of 3: 3 steps, the title and a capture, 5
// requests). Counted as it starts, so a step cut off unanswered counts; its
// line names no request, so one written twice would count twice, which no run
// showed. A log not known to be the run's is an x line, its name after it, as
// one that could not be read is after its mark ([grokNamedUnread]).
func grokCapLines(paths Paths) string {
	q := shellword.Quote
	return grokDaemonLines(paths, `-e `+q("s/^"+sedLiteral(grokStepPrefix)+".*/s/p")+` -e `+
		q("s/^"+sedLiteral(grokUsagePrefix)+".*/u/p")+` -e `+q("/^"+unreadRecordMark+" /p"),
		`printf 'x %s\n' "$(crname)"`)
}

// grokNamedUnread is [unreadRecordShell] whose mark is followed by the name of
// the daemon log at hand ([grokDaemonLogs]), where one is.
const grokNamedUnread = unreadRecordShell + `f=; crname() { printf %s "${f##*/}" | tr -c 'A-Za-z0-9._-' '?'; }
crunread() { printf '\n%s\n' '` + unreadRecordMark + `'"${f:+ $(crname)}"; }
`

// sedLiteral is s as a basic regular expression that matches it alone, with
// sed's address delimiter escaped.
func sedLiteral(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`\/[].*^$`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// grokDaemonLogs is the shell that runs each, a command, for every daemon log
// ([grokDaemonPast]) that gained lines and is the run's ([grokCharged]): its path
// in f, and those lines what grokpast prints. For one not known to be the run's
// or another's it runs unplaced, and one it cannot read is said unread.
func grokDaemonLogs(paths Paths, each, unplaced string) string {
	q := shellword.Quote
	return grokCharged(paths) + `grokpast() { { if [ -z "$o" ] || [ "$o" = 0 ]; then cat "$f"; else tail -c +"$o" "$f"; fi || crunread; echo; }; }; ` +
		`if crroot ` + q(paths.GrokDaemonLogs()) + `; then for f in ` + q(paths.GrokDaemonLogs()) +
		`/*.log; do crrecord "$f" || continue; o=$(awk -v n="${f##*/}" '$2 == n { print $1; exit }' ` + q(paths.GrokDaemonStart()) +
		`) || { crunread; continue; }; [ -n "$grokall" ] || { gz=$(wc -c < "$f") || { crunread; continue; }; [ "${gz##* }" != "${o:-0}" ] || continue; }; ` +
		`grokcharged "$f"; case $? in 1) continue ;; 2) ` + unplaced + `; continue ;; 3) crunread; continue ;; esac; ` + each + `; done; fi`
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
		shellword.Quote(grokUnanswered+`END { if (o) print "\n" `+awkString(unansweredMark)+`; if (side) print "\n" `+awkString(sideMark)+` }`), `crunread`) +
		`; else crunread; fi; fi` + "\n" + recordsRead()
}

// grokUnmarkedWhat is what a capped run's failure says of its record where
// its steps were unknown ([errGrokUnmarked], [uncountedCapWhat]).
const grokUnmarkedWhat = "showed answered requests and no agent's step"

// grokUnmarkedNote is what the transcript of a capped run says where its
// steps were unknown ([errGrokUnmarked]).
const grokUnmarkedNote = "Grok Build's daemon logs show requests answered and no agent's step, as Grok " +
	"Build 2.0.15 logs one, so this run's turn count is unknown and its turn cap was not held"

// grokUnplacedNamed is how many logs a sentence names ([storeTally.named]): a
// person's own Grok adds one each time it starts.
const grokUnplacedNamed = 3

// grokUnplacedNote is what the transcript of a capped run says where a daemon
// log could not be told to be its own or another's ([grokCharged]).
func grokUnplacedNote(held storeTally) string {
	return fmt.Sprintf("Grok Build's daemon logs %s do not say whether this run's Grok wrote them, so this run's "+
		"turn count is unknown: its turn cap was judged by the %d agent step(s) known to be its own",
		held.named(), held.requests)
}

// storeRequests implements [storeCounted]: the agents' steps the turn cap
// counts in what the daemon logs gained since the launch ([grokCapLines]); ok
// is false until the script has recorded the logs' sizes. A log, or the sizes,
// the box cannot read, or not within [storeCountWait], is [errStoreAnswer], the
// log named ([uncountedStore]), never a lower count; answered requests and no step, [errGrokUnmarked]. ONE THAT
// DOES NOT SAY WHOSE IT IS ([grokCharged]) is told beside the count, not in it:
// most likely a person's own Grok, whose work fails no run. With no step known to
// be the run's it may be the run's own, and fails the count as one unread. ONE
// EXEC A READ, as a box lists no directory.
func (Grok) storeRequests(ctx context.Context, box sandbox.Sandbox, paths Paths) (storeTally, bool, error) {
	q := shellword.Quote
	start := q(paths.GrokDaemonStart())
	res, err := box.Exec(ctx, sandbox.BoundedInBox(grokNamedUnread+`crthere `+start+` || exit 0; if crplain `+start+`; then s=$(sed -n 's/^id //p' `+
		q(paths.SessionRecord())+` 2> /dev/null); `+grokCapLines(paths)+`; else crunread; fi`+
		` | awk -v unread=`+q(unreadRecordMark)+` -v most=`+strconv.Itoa(grokUnplacedNamed)+` '$1 == unread { r = 1; `+
		`if (NF > 1 && !seen[$2]++ && ++b <= most) bad = bad " " $2 } $0 == "s" { n++ } $0 == "u" { a++ } `+
		`/^x / { if (++x <= most) names = names " " $2 } `+
		`END { if (r) print "unread", b + 0 bad; else if (x && !n && !a) print "unplaced", x names; `+
		`else if (a && !n) print "unmarked"; else print "requests", n + 0 (x ? " " x names : "") }'`,
		storeCountWait), sandbox.ExecOptions{TimeoutSec: storeCountWait.Seconds()})
	if err != nil {
		return storeTally{}, false, fmt.Errorf("executor: counting the run's requests in its Grok Build daemon logs: %w", err)
	}
	out := strings.TrimSpace(res.Stdout)
	switch {
	case out == "" && res.ExitCode == 0:
		return storeTally{}, false, nil
	case out == "unmarked" && res.ExitCode == 0:
		return storeTally{}, true, errGrokUnmarked
	}
	held, said := grokTally(out)
	switch {
	case !said:
		return storeTally{}, false, fmt.Errorf("executor: counting the run's requests in its Grok Build daemon logs answered %q: %s: %w",
			firstLine(res.Stdout, transcriptDetailLimit), firstLine(res.Stderr, transcriptDetailLimit), errStoreAnswer)
	case strings.HasPrefix(out, "unread ") && held.unplaced > 0:
		return storeTally{}, false, &uncountedStore{what: "could not be read where the run left it (" + held.named() + ")"}
	case strings.HasPrefix(out, "unread "):
		return storeTally{}, false, &uncountedStore{what: "could not be read where the run left it"}
	case strings.HasPrefix(out, "unplaced "):
		return storeTally{}, false, &uncountedStore{what: "shows no step known to be its own (" + held.named() +
			" may be another Grok's)"}
	}
	return held, true, nil
}

// grokTally is a count's answer: `requests` and the steps known to be the run's,
// or `unread` or `unplaced` for no count, then the logs it could not place or
// read, how many and the first's names.
func grokTally(out string) (storeTally, bool) {
	words := strings.Fields(out)
	var held storeTally
	var err, bad error
	switch {
	case len(words) < 2:
		return storeTally{}, false
	case words[0] == "requests":
		held.requests, err = strconv.Atoi(words[1])
		words = words[2:]
	case words[0] == "unread", words[0] == "unplaced":
		words = words[1:]
	default:
		return storeTally{}, false
	}
	if len(words) > 0 {
		held.unplaced, bad = strconv.Atoi(words[0])
		held.names = words[1:]
	}
	return held, err == nil && bad == nil && held.requests >= 0 && held.unplaced >= len(held.names)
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

// grokShellMark is the type of the line a run's script adds for each command the
// run left in the background: its task, and how the file Grok keeps its output
// in says it ended, `succeeded`, `failed` or `aborted`, with its exit code.
const grokShellMark = "crewlet.shell"

// grokShells is the part of a run's script that adds the [grokShellMark] lines:
// the stream never says how a command left running ended, nor that Grok stopped
// it with the run, and the command's file says both, its status above the output
// and its code below (2.0.15). Its start names the file, but for a command Grok
// itself moved to the background past the time its call waits, by its number
// alone. Before the daemon lines' mark, after which every line is a log's.
func grokShells(paths Paths) string {
	q := shellword.Quote
	return fmt.Sprintf(`grep -F '"type":"BackgroundTaskStarted"' %s | sed -n 's/.*"task_id":"\([^" \\]*\)".*"output_file":"\([^"\\]*\)".* task \([0-9][0-9]*\)[ .].*/\1 \3 \2/p' | while read -r gi gk gt; do
  [ -n "$gt" ] || gt=$(ls -t %s/*/terminals/"$gk".txt 2> /dev/null | head -n 1)
  gs=$(sed -n '/^status: /{s/^status: *\([a-z_]*\).*/\1/p;q;}' "$gt" 2> /dev/null)
  case $gs in succeeded | failed) gc=$(tail -n 5 "$gt" 2> /dev/null | sed -n 's/^exit_code: \(-\{0,1\}[0-9][0-9]*\)$/\1/p' | tail -n 1);; *) gc=;; esac
  printf '{"type":"%s","task_id":"%%s","status":"%%s","exit_code":%%s}\n' "$gi" "$gs" "${gc:-null}"; done
`, q(Grok{}.Output(paths).Stdout), q(paths.GrokProjects()), grokShellMark)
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
// byte, the newline before them, comes with them. And grokidle, whether it has
// stood on an end for [grokOpensWithin] looks in a row. And grokreopened, whether Grok
// opened one since the engine ended the run, whose mark's first line is the log's size then.
func grokTurns(paths Paths) string {
	return fmt.Sprintf(`gl=%s; gls=$(wc -c < "$gl" 2> /dev/null) || gls=0
grokturn() { tail -c +"$gls" "$gl" 2> /dev/null | grep -F '"sid":"'"$s"'"' | grep -F '"msg":"agent-host live turn ' | tail -n 1; }
grokidle() { gt=$(grokturn); [ "$gt" = "${gtw:-}" ] || { gtw=$gt gtq=0; }; case $gt in *'"msg":"agent-host live turn settled"'*) gtq=$((gtq + 1)); [ "$gtq" -ge %d ];; *) false;; esac; }
grokreopened() { ho=$(sed -n 1p %s 2> /dev/null); [ -n "${ho##*[!0-9]*}" ] && tail -c +"$ho" "$gl" 2> /dev/null | grep -F '"sid":"'"$s"'"' | grep -qF '"msg":"agent-host live turn started"'; }
`, shellword.Quote(paths.GrokLog()), grokOpensWithin, shellword.Quote(paths.HoldEnded()))
}

// grokOpensWithin is how many looks, a second apart, Grok is given to open its
// agent's turn on an end the Stop hook let go for: twice the 5 s it waits for a
// shell whose process is gone while a child holds its output (measured on 2.0.15
// and 2.0.30; an end it records at once opens one in 0.4 s).
const grokOpensWithin = 10

// grokOver is [overWatch]'s condition for a Grok Build run, whose stream tags no line
// with its agent. GROK WAITS ON A SHELL its agent left, and by itself leaves only where
// none runs: the run is over once one was started, the Stop hook does not ask (its mark
// names no process that runs, [markGone]), every background sub-agent has ended, and the
// main agent's latest turn failed or met its cap, by Grok's log, or it answered the last
// message, by its session's record, read by the run's helper on the node Grok unpacks,
// and no beat of a turn's stands: one does from the hook's return for a turn Grok is to
// open too, and ONE THAT NEVER CAME counts as none (grokidle), as nobody holds that rest.
// Or once the engine's hold says so ([Paths.HoldEnded]). BOTH WAIT ON THE CAPTURE UP TO
// ITS BOUND ([grokCaptureWait]), but not past the engine's end once Grok opened a turn
// (grokreopened), on work that ended meanwhile, which nobody asked for. AN ORDERED END CUTS
// IT: a stop, the engine's cap, the deadline or a retire is the end request no watch holds.
func grokOver(paths Paths) string {
	// A block opens no turn, which settles only after its last Stop, so one
	// failed under a beat is the note's own (measured on 2.0.15; unheld, the
	// watch interrupted Grok 2.2 s after the answer, its hook mid-ask and the
	// engine having answered only `hold`). HOLD-ENDED IS MARKED ON ANY `end`
	// WORD, a 401 or 404 for a token the engine no longer knows among them:
	// harmless, as the engine's own end request, its SIGTERM, wins.
	// THE ENGINE'S END WAITS ON NO REPORT, unlike Muse's ([museEndGrace]): the
	// words it was given on are the run's answer ([grokSaidLine]), whether the
	// interrupt finds Grok in the hook or past it (measured on 2.0.15 and 2.0.30).
	q := shellword.Quote
	return fmt.Sprintf(`{ [ -s %[1]s ] && grokreopened; } || { { [ -s %[1]s ] || { grep -qF '"type":"BackgroundTaskStarted"' %[2]s && %[3]s && ! grokagents | grep -q ' working$' && {
    grokturn | grep -qF -e '"outcome":"Failed"' -e '"outcome":"MaxStepsReached"' || { { %[4]s || grokidle; } && {
    %[5]s    [ -n "$gn" ] && "$gn" --no-warnings %[6]s over %[7]s/"$s"/session.sqlite %[8]s 2> /dev/null; }; }; }; }; } && {
    %[5]s    [ -z "$gn" ] || { gwn=$("$gn" --no-warnings %[6]s capturing %[9]s 2> /dev/null); gwc=$?; [ $gwc = 1 ] && gw=; } || { [ $gwc = 3 ] || { [ "$gwn" = "$gwj" ] || gw=; gwj=$gwn; }; gw=${gw:-$(%[11]s)}; crewlet_since gw; [ "$ce" -ge %[10]d ]; }; }; }`,
		q(paths.HoldEnded()), q(Grok{}.Output(paths).Stdout), markGone(paths.HoldAsking()), markGone(paths.HoldBeat()),
		grokNode(paths), q(paths.GrokHelper()), q(paths.GrokSessions()), q(grokFeedbackOpen),
		q(paths.GrokHome()+"/memory-v2"), int(grokCaptureWait/time.Second), openCodeClock)
}

// grokSaidEvent is the type of the line the script adds where the engine ended the run,
// with the words the main agent had ended its turn on as `said`.
const grokSaidEvent = "crewlet.said"

// grokSaidLine is the part of a run's script that adds it. THE ANSWER IS THE ONE THE RUN
// WAS ENDED ON, and so is its success: the session's record goes on past it, with a notice
// of work that ended since, and with the turn Grok may have opened on it, cut, refused or
// capped wherever it stood ([grokEvents.recovered]).
func grokSaidLine(paths Paths) string {
	return fmt.Sprintf(`[ ! -s %[1]s ] || [ ! -s %[2]s ] || { printf '\n{"type":"%[3]s","said":'; cat %[2]s; printf '}\n'; }
`, shellword.Quote(paths.HoldEnded()), shellword.Quote(paths.GrokSaid()), grokSaidEvent)
}

// markGone is the shell test that the mark at path no longer stands: no file,
// or one naming a process that no longer runs, by its first word, the id
// ([holdStops]), which a hook killed before its own end leaves.
func markGone(path string) string {
	q := shellword.Quote(path)
	return `{ [ ! -e ` + q + ` ] || { mg=; read -r mg mgn < ` + q + `; ! kill -0 "$mg"; } 2> /dev/null; }`
}

// grokCaptureWait is the longest a run's end waits on a capture job still to
// settle once its main agent is done: 2.0.15 tries a capture twice, each
// attempt held to 120 s, then leaves the job to a later retry (measured: two
// timeouts, --memory-flush giving up at 243 s, 3 s of it the turn), so a job
// unsettled past it is one no wait of the run's saves. A look restarts it
// where it finds no capture or other jobs (gwj, by job_id), so a later turn's
// capture waits its own; one whose store does not read (exit 3) changes
// neither. The interrupt ends a capture still out, unsaved (measured: SIGINT
// 2 s after the turn under --memory-flush). The wait runs while Grok does, so
// no bound of the engine's times it: it times a script past its harness
// ([sandbox.JobEndWait], short of this) and a hold told to end not at all.
const grokCaptureWait = 2 * 120 * time.Second

// grokAgentsEnded is the part of a run's script that adds the [grokAgentMark]
// lines, before the daemon lines' mark, after which every line is a log's.
func grokAgentsEnded() string {
	return fmt.Sprintf(`grokagents | while read -r ga ge; do [ "$ge" != working ] || ge=; printf '\n{"type":"%s","agent":"%%s","status":"%%s"}\n' "$ga" "$ge"; done
`, grokAgentMark)
}

// grokFlushSkipped is the part of a run's script that keeps a turn Grok
// completed a clean exit where only --memory-flush did not: 2.0.15 then exits 1,
// its stream ended `end_turn`, its session whole and its error stream's last
// line one of two (measured). [grokFlushUnfinished]: the capture did not finish
// (answered unreadably twice, or timed out twice at 120 s), marked
// [grokUnsavedMark], the job Grok keeps to retry going with the next launch's
// emptying of memory-v2. [grokFlushOff]: memory was off for the session, by a
// setting of the box's or its account's or a start in a temporary directory
// ([grokTempStart]), marked [grokMemoryOffMark] with the launch's word on which.
// Every other exit 1 stays a failure.
func grokFlushSkipped(paths Paths) string {
	q := shellword.Quote
	return fmt.Sprintf(`if [ "$code" = 1 ] && grokturn | grep -qF '"outcome":"Completed"'; then case "$(tail -n 1 %s 2> /dev/null)" in
  %s*) code=0; printf '\n%%s\n' %s ;;
  %s*) code=0; if [ "$(cat %s 2> /dev/null)" = temp ]; then printf '\n%%s\n' %s; else printf '\n%%s\n' %s; fi ;;
esac; fi
`, q(paths.Err()), q(grokFlushUnfinished), q(`{"type":"`+grokUnsavedMark+`"}`), q(grokFlushOff),
		q(paths.GrokMemoryTemp()), q(`{"type":"`+grokMemoryOffMark+`","why":"temp"}`),
		q(`{"type":"`+grokMemoryOffMark+`"}`))
}

// grokFlushUnfinished and grokFlushOff open the lines 2.0.15 ends its error
// stream with where --memory-flush gave up on a turn's capture, and where
// memory was off for the session (measured).
const (
	grokFlushUnfinished = "Error: memory flush skipped: Memory flush did not finish"
	grokFlushOff        = "Error: memory flush skipped: Memory is turned off for this session"
)

// grokTempStart reports whether the directory Grok starts in, the box's home
// (grokScript), is in a temporary directory, the realpath of one of
// [grokTempDirs] or the box's TMPDIR or under one, where 2.0.15 keeps its
// memory off whatever turns it on: the start directory decides, not the home
// (measured: a start under each, one equal to TMPDIR, a link into /tmp; a home
// under /tmp started elsewhere keeps it on, as does a TMPDIR under the start),
// TMPDIR the run's own, env laid over the box's as the job's is. The launch
// records it ([Paths.GrokMemoryTemp]) for the run's note.
func grokTempStart(ctx context.Context, box sandbox.Sandbox, paths Paths, env map[string]string) (bool, error) {
	res, err := box.Exec(ctx, grokTempScript(paths.Home, grokTempDirs), sandbox.ExecOptions{Env: env})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return false, fmt.Errorf("executor: finding whether Grok Build starts in a temporary directory: %w", err)
	}
	return strings.TrimSpace(res.Stdout) == "temp", nil
}

// grokTempDirs are the temporary directories 2.0.15 keeps memory off under
// beside TMPDIR (measured; /dev/shm is not one).
var grokTempDirs = []string{"/tmp", "/var/tmp"}

// grokTempCell reports whether m's boxes keep their homes in a temporary
// directory: Grok starts in the home, so it keeps its memory off there
// ([grokTempStart]). Links resolve on the engine host, the view of a direct
// cell's boxes; a container's or a kubernetes cell's may differ, so for them
// the prompt's word is the engine's guess and the launch's own reading
// ([Paths.GrokMemoryTemp]) is what tells the run.
func grokTempCell(m MemoryMember) bool { return grokTempCellIn(m.Home, m.TempDir, grokTempDirs) }

// grokTempCellIn reports whether home is, or is under, one of dirs or tmpdir,
// by the rule [grokTempScript] holds a box to: each as written and resolved on
// the engine host, where a direct cell's boxes live (macOS's /tmp is
// /private/tmp); a container's home resolves as itself.
func grokTempCellIn(home, tmpdir string, dirs []string) bool {
	if home == "" {
		return false
	}
	homes := []string{home, resolvedOnHost(home)}
	for _, d := range append(slices.Clone(dirs), tmpdir) {
		if d == "" {
			continue
		}
		for _, t := range []string{d, resolvedOnHost(d)} {
			for _, h := range homes {
				if t != "/" && (h == t || strings.HasPrefix(h, t+"/")) {
					return true
				}
			}
		}
	}
	return false
}

// resolvedOnHost is p with every link of its longest existing ancestor on the
// engine host resolved, the rest joined on as written.
func resolvedOnHost(p string) string {
	rest := ""
	for at := filepath.Clean(p); ; at = filepath.Dir(at) {
		if resolved, err := filepath.EvalSymlinks(at); err == nil {
			return filepath.Join(resolved, rest)
		}
		if filepath.Dir(at) == at {
			return filepath.Clean(p)
		}
		rest = filepath.Join(filepath.Base(at), rest)
	}
}

// grokTempScript prints `temp` where start's realpath is, or is under, the
// realpath of one of dirs or of TMPDIR.
func grokTempScript(start string, dirs []string) string {
	list := make([]string, len(dirs))
	for i, d := range dirs {
		list[i] = shellword.Quote(d)
	}
	return fmt.Sprintf(`h=$(cd %s && pwd -P) || exit 1; for t in %s "${TMPDIR:-}"; do [ -n "$t" ] && r=$(cd "$t" 2> /dev/null && pwd -P) || continue; [ "$r" != / ] || continue; case "$h/" in "$r"/*) echo temp; exit 0 ;; esac; done; exit 0`,
		shellword.Quote(start), strings.Join(list, " "))
}

// grokMemoryWritten is the part of a run's script that marks its stream
// ([grokMemoryMark]) where a memory-v2 Dream started in the run: the helper
// finds a Dream's claim in a scope's database (grok_helper.mjs `dreamed`),
// which a launch starts afresh, so a claim is the run's, one Dream cancelled at
// the exit or folding only restored notes included. No Dream was measured, so
// whether the daemon logs its requests as they do capture's is not known and
// the run's figure is short ([grokEvents.spendGap]). Where the helper cannot
// say (no node, a store it refuses), the mark too. Before the daemon lines'
// mark, after which every line is a log's.
func grokMemoryWritten(paths Paths) string {
	q := shellword.Quote
	return fmt.Sprintf(`gm=%[1]s/memory-v2; if [ -e "$gm" ] || [ -L "$gm" ]; then %[2]sgd=3; [ -z "$gn" ] || { "$gn" --no-warnings %[3]s dreamed "$gm" 2> /dev/null; gd=$?; }; [ "$gd" = 1 ] || printf '\n%%s\n' %[4]s; fi
`, q(paths.GrokHome()), strings.TrimSuffix(grokNode(paths), "\n")+"; ", q(paths.GrokHelper()),
		q(`{"type":"`+grokMemoryMark+`"}`))
}
