package executor

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

func init() { Register(Hermes{}) }

// HermesName is this runner's config name.
const HermesName = "hermes"

// Hermes drives Nous Research's Hermes Agent headless: `hermes chat
// --query-file … --format stream-json` in the box's own Hermes home, so the
// box's configuration, skills, plugins and memories load as a person's
// session loads them ([Hermes.Script]). Hermes runs every turn in a gateway
// it starts per home in a session of its own, which the script stops at the
// run's end and on every teardown ([hermesStopGateway]). The runner's plugin,
// loaded in that gateway, takes the run's notes, reports its skill loads and
// records each response's usage ([hermesPluginFiles]). The runner names the
// session itself, as its title ([Hermes.Session]). docs/concepts/
// code-sandbox.md, "Hermes Agent", holds the measurements.
type Hermes struct{}

var (
	_ Harness     = Hermes{}
	_ resumeGated = Hermes{}
)

// NewHermes returns the runner.
func NewHermes() *Runner { return New(Hermes{}) }

// Name is the harness's key in the runner registry.
func (Hermes) Name() string { return HermesName }

// MCPCallCeiling is none: the server's `timeout` carries the bridge's own
// bound ([hermesOverlay]), honoured whatever progress flows, and a 1040-second
// call under a 1050-second one was answered whole (measured on 0.23.3). Its
// transport gives up a response silent for 300 seconds, but its calls carry a
// progress token, so the bridge's progress keeps the response from it.
func (Hermes) MCPCallCeiling() time.Duration { return 0 }

// NamesTool is `mcp__<server>__<tool>`, each [underscored] (measured on 0.23.3), cut
// past 64 characters.
func (Hermes) NamesTool(name, server, tool string) bool {
	return name == mcpToolName(underscored(server), underscored(tool))
}

// hermesResumeFrameBytes is the largest frame a Hermes client takes from its
// gateway, and a `session.resume` answer carries the session's history in one
// (0.23.3's hermes_cli/gateway_client.py, connect_gateway's max_size).
const hermesResumeFrameBytes = 8 << 20

// hermesResumeAnswerFieldsBytes is the frame's room for the resume answer's
// fields beside its history. Measured on 0.23.3 (#2396), they were 3.2 KB:
// nearly all `info`, the banner inventory, which names every tool, skill and
// MCP server the box configures, so it grows by each one's name and has no
// ceiling. 256 KiB is 80 times that, thousands more names; a box given a bulk
// tool or skill catalogue past that needs this raised.
const hermesResumeAnswerFieldsBytes = 256 << 10

// hermesResumeHistoryBytes is the most history a Hermes resume is let carry
// ([hermesSessionGate]), the gate's count being the answer's history to the
// byte (#2396): 8,190,311 bytes resumed and 8,453,817 ended the run "Gateway
// disconnected" with no request, the frame cap between them.
const hermesResumeHistoryBytes = hermesResumeFrameBytes - hermesResumeAnswerFieldsBytes

// ResidentPeak is measured on 0.23.3 (residentpeak.go), in a container from
// its image, the gateway and the client together: MiB at one turn, then
// resuming 16, 64, 128 and 256 MiB of session. No run resumes more history
// than [hermesResumeHistoryBytes] ([hermesSessionGate]), so a run is weighed
// at the curve there at its most ([ResidentPeak.MostResumed]): about
// 431 MiB, between none's 409 and 16 MiB's 454.
func (Hermes) ResidentPeak() ResidentPeak {
	p := measuredPeak("0.23.3", 409, 454, 860, 1447, 2301)
	p.ResumesUpTo = hermesResumeHistoryBytes
	return p
}

// resumeRefusal is the loss the session gate refuses a session under where
// its history is past what a resume carries ([hermesResumeHistoryBytes]).
func (Hermes) resumeRefusal() executorkeep.Loss { return executorkeep.LossHistoryTooLarge }

// HandsSkills reports that a Hermes run takes skills of its own, written in
// [Paths.HermesSkills] beside the box's, given up as it ends ([releaseRunSkills]).
func (Hermes) HandsSkills() bool { return true }

// Session is the session a Hermes run works in ([Harness.Session]): a new one
// titled with an id the runner mints (`-c <id> --create-if-missing`), or the
// one it continues, by that title, with a fresh id beside it for a box that
// can take up neither its copy nor a carried one.
func (Hermes) Session(req sandbox.RunRequest) Session {
	if req.Resume != "" {
		return Session{ID: req.Resume, Continues: true, Fresh: uuid.NewString(),
			Replaces: req.Carried != nil && req.Carried.Replace}
	}
	return Session{ID: uuid.NewString()}
}

// hermesFloor is the oldest Hermes release the runner drives, its profile's
// executor floor ([runnerFloor]): the release every figure the runner rests on
// was measured on.
func hermesFloor() string { return runnerFloor(HermesName) }

// hermesGatewayStop bounds the wait for Hermes's gateway to go once the script
// sends its process group SIGTERM ([hermesStopGateway]): TEN SECONDS. The
// gateway interrupts its turn, kills its tools and closes its store; measured
// on 0.23.3 from its SIGTERM to its exit: 0.8 to 1.6 s on an idle 2-core box
// (19 runs), 2.4 to 3.1 s with that box's cores both busy (5), and 5.4 and 5.5 s,
// the worst seen, with three busy processes a core. Ten leaves 4.5 s past the
// worst. One cut short by SIGKILL leaves its turn unsettled, which the next
// resume discards first ([hermesDiscard]). The end path it opens stays inside
// [sandbox.JobEndWait] ([hermesEndPath]).
const hermesGatewayStop = 10 * time.Second

// hermesEndPath is the most a Hermes run's script spends after an end request
// reaches it while its client runs: the gateway's wait ([hermesGatewayStop]),
// the client's grace, and the pack ([sandbox.SessionPackWait]). The job's
// browser relay, TERMed before the gateway ([endHarness]), goes within its own
// bound while these run, under the grace, so it adds nothing. The engine waits
// [sandbox.JobEndWait] for an ended job before it kills it, so the path is held
// under it (TestAnEndedHermesRunsPathFitsTheEnginesWait).
func hermesEndPath(times hermesTimes) time.Duration {
	return times.gateway + times.stop + sandbox.SessionPackWait
}

// hermesTimes is the waits a run's script runs at: a value, so a case about a
// wait runs it at a length it can tell apart ([openCodeTimes]).
type hermesTimes struct{ stop, gateway time.Duration }

// hermesRunTimes is the waits every run's script runs at.
func hermesRunTimes() hermesTimes {
	return hermesTimes{stop: sandbox.JobStopGrace, gateway: hermesGatewayStop}
}

// Script is the run's script ([hermesScript]), run under sh as every runner's
// is, so the wrapper's redirections reach every step.
func (Hermes) Script(req sandbox.RunRequest, session Session, paths Paths, _ string) string {
	return hermesScript(req, session, paths, hermesRunTimes())
}

// hermesReleaseRefusal ends the run before its script writes anything of the
// run's into the Hermes home, the launch's skills given up as it ends, on a box
// whose Hermes names no release ([bareReleaseShell]) or one below
// [hermesFloor], saying which it printed and which it needs. A newer one runs.
func hermesReleaseRefusal() string {
	floor := hermesFloor()
	return bareReleaseShell("n") + `a=${n%%.*}; r=${n#*.}; b=${r%%.*}; c=${r##*.}
[ ${#a} -le 9 ] && [ ${#b} -le 9 ] && [ ${#c} -le 9 ] || n=
at() { [ -n "$n" ] && { [ "$a" -gt "$1" ] || { [ "$a" -eq "$1" ] && { [ "$b" -gt "$2" ] || { [ "$b" -eq "$2" ] && [ "$c" -ge "$3" ]; }; }; }; }; }
` + fmt.Sprintf(`[ -n "$n" ] || { echo "crewlet: this box's hermes --version printed '$(printf '%%s' "$v" | head -n 1)', which names no release the hermes runner reads (a bare MAJOR.MINOR.PATCH, never a pre-release); it drives Hermes Agent %[1]s — install it in the box image" >&2; exit 1; }
at %[2]s || { echo "crewlet: this box runs Hermes Agent $n; the hermes runner drives %[1]s or later — install %[1]s in the box image" >&2; exit 1; }
`, floor, floorArgs(floor))
}

// hermesScript is a Hermes run's script ([Hermes.Script]): the end protocol
// (end.go), whose request stops the gateway first; the Hermes home settled
// ([hermesOwnHome]); the release read, the home readied for it where it must be
// ([hermesReleaseRead]), and refused below [hermesFloor]; the plugin installed
// ([hermesInstall]); an earlier gateway stopped; the checkouts handed
// ([hermesCheckouts]); the session settled, the overlay installed
// ([hermesSessionGate]); the store left to it and the seat's others
// ([hermesSearched]); the run refused where the guard or its own gateway says
// ([hermesGuard], [hermesQuiet]); the session recorded; the client
// ([launchHarness]), again after a discard ([hermesDiscard]); the gateway
// stopped, the checkouts' copies removed, their skips said; the session
// indexed, its record and cap line added; it is packed ([hermesFinish]).
func hermesScript(req sandbox.RunRequest, session Session, paths Paths, times hermesTimes) string {
	q := shellword.Quote
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }

	// THE CHECKOUTS' COPIES AND THE RUN'S SKILLS OUT OF THE HOME'S SKILLS once
	// the gateway, where their firings run, has stopped, and what those firings
	// left out said ([Hermes.checkoutHome]), each step whatever came of the
	// other: a script that refuses the box too, or that its prologue ends over one
	// hold that lapsed, the launch having written its skills, or that a signal ends
	// ahead of the traps below; a run killed outright leaves them to the next run's
	// clear ([homeKeeper]).
	home := hermesLaunchHome(paths, req.Model)
	line(`hput() { %s; }; trap hput EXIT`, home.ended(hermesPutBack(paths)))
	b.WriteString(putOnSignal("hput"))
	b.WriteString(endPrologue(paths, times.stop))
	b.WriteString(hermesStopGateway(paths, times.gateway))
	ending := hermesEndsHold(req, paths)
	b.WriteString(endHarness(ending + "endgw"))
	line(`command -v hermes > /dev/null || { echo 'crewlet: no hermes on the box PATH' >&2; exit 127; }`)
	b.WriteString(saidShell)
	b.WriteString(hermesOwnHome(paths)) // before any `hermes`, which writes into its home, --version too
	b.WriteString(hermesReleaseRead(paths) + hermesReleaseUnread)
	b.WriteString(hermesReleaseRefusal())
	b.WriteString(hermesCarryRun(paths))
	b.WriteString(hermesSignInSaid(req, paths))
	b.WriteString(hermesInstall(paths))
	line(`st= code=1`)
	b.WriteString(hermesFinish(paths))
	// AFTER THE PACK where the run is ended: its waits are the session's, and what a kill
	// cuts off here the next clear does ([Hermes.homeRestore]); a deleted box has no such file.
	line("htidy() { %s; }", hermesTidy(paths))
	defineWaits, watchWaits, waitsShown := hermesWaits(paths)
	define, launch, last := hermesClient(req, paths)
	b.WriteString(defineWaits + define)
	line(`quit() { trap '' USR1; trap - EXIT TERM INT HUP; %sendgw; end "$harness"; harness=
%s%shput; finish; htidy; exit "$1"; }`, ending, waitsShown, last)
	line(`trap 'endgw; hput; htidy' EXIT`)
	line(`trap 'quit 143' TERM; trap 'quit 130' INT; trap 'quit 129' HUP`)
	// NO GATEWAY WHILE THE STORE IS RESTORED OR RENEWED, nor one an earlier run
	// left serving the next client with its own environment and plugin
	// settings (measured on 0.23.3).
	line(`endgw`)
	// THE CHECKOUTS IN THE WORKSPACE, as Hermes's own code reads them,
	// in the system prompt the session gate renews and the client launches
	// with ([hermesCheckouts]).
	b.WriteString(home.gate())
	b.WriteString(hermesSystemWithCheckouts(paths))
	b.WriteString(hermesSessionGate(req, session, paths, req.FreshWiring != nil))
	b.WriteString(hookHoldGate(req, session, paths))
	b.WriteString(hermesSearched(paths, req.Searched))
	b.WriteString(hermesGuard(req) + hermesQuiet)
	line(`printf 'id %%s\ncontinued %%s\nwhy %%s\nrefused %%s\nsearched %%s\nunremoved %%s\nunchecked %%s\nrelease %%s\n' "$sid" "$k" "$w" "$refused" "$srch" "$srchun" "$(printf '%%s' "$unc" | tr '\n' ' ' | head -c %d)" "$v" > %s`,
		hermesUncheckedMax, q(paths.SessionRecord()))
	b.WriteString(endBefore(paths))
	// THE BRIEF KEPT, so the relaunch after a discard hands the same words.
	line(`cat > %s || { echo 'crewlet: the brief could not be kept for Hermes, so the run does not start' >&2; exit 1; }`,
		q(paths.HermesBrief()))
	line(`rm -f %s %s %s %s %s`, q(paths.HermesRecord()), q(paths.HermesOpenRequests()), q(paths.HermesStderr()), q(paths.HermesWaits()), q(paths.HermesWaitsAdded()))
	line(`sp=; [ ! -s %s ] || sp=$(cat %s)`, q(paths.HermesSystem()), q(paths.HermesSystem()))
	// WHERE THIS LAUNCH'S ROWS BEGIN in the store, for its notes' confirm
	// ([Hermes.notesHeld]); none written where it cannot be read.
	line(`rm -f %[1]s; rs=$(hcarry top %[2]s); case "$rs" in 'crewlet-carry ok '[0-9]*) printf '%%s %%s\n' "$sid" "${rs#crewlet-carry ok }" > %[1]s;; esac`,
		q(paths.HermesRunStart()), q(paths.HermesStateDB()))
	b.WriteString(hermesSpentBefore(paths))
	missingBefore, missing := hermesServersMissing(paths, req.MCPServers)
	b.WriteString(missingBefore)
	line(`set -- -c "$sid"; [ "$k" = yes ] || set -- "$@" --create-if-missing`)
	b.WriteString(recordsDue())
	started := launchWatched(launch, strings.TrimSpace(watchWaits), paths, hermesInstructions)
	if req.Hold != "" {
		started = launchFunction(launch, strings.TrimSpace(watchWaits), paths)
	}
	launched := started + waitsShown
	b.WriteString(launched + hermesDiscard(paths, launched))
	line(`endgw; hput`)
	b.WriteString("waited\n" + last) // a turn of Hermes's own goes on until the gateway is gone
	if said := serversSaid(paths, req.MCPServers); said != "" {
		b.WriteString(missing + "(\n" + said + ")\n") // apart: its names are the script's too
	}
	line(`st=$(sed -n 's/^Session: *\([A-Za-z0-9_-]*\)$/\1/p' %s 2> /dev/null | head -n 1)`, q(paths.HermesStderr()))
	b.WriteString(hermesIndex(paths))
	b.WriteString(hermesRecordLines(paths))
	if limit := req.Limits.MaxTurns; limit > 0 {
		// THE CAP ENDED THE RUN only where Hermes said so as it exited 1;
		// the result reads it beside the record's tool rounds
		// ([hermesEvents.roundCapped]).
		line(`if [ "$code" = 1 ] && grep -qF -e %s -e %s %s; then printf '{"type":"%s","rounds":%d}\n'; fi`,
			q(hermesCapSentence), q(hermesCapNoSummary), q(paths.Result()), hermesCappedEvent, limit)
	}
	line(`finish`)
	line(`htidy`)
	line(`trap - EXIT TERM INT HUP`)
	line(`[ "$code" = 0 ] || [ ! -s %[1]s ] || { echo 'crewlet: hermes said:' >&2; grep -v '^Session: ' %[1]s | %[2]s >&2; }`,
		q(paths.HermesStderr()), saidEnd(hermesStderrShown))
	line(`exit "$code"`)
	return b.String()
}

// hermesServersMissing is the two parts of a run's script that keep the servers
// Hermes went on without ([Paths.mcpMissing]): how long its error log is before
// the launch (hlog), and, once the gateway is gone, each server it names past that.
// One gateway serves the run and connects to each server as it starts. No
// seconds: the log's clock starts with no line of the run's (measured on 1.1.2).
func hermesServersMissing(paths Paths, servers map[string]sandbox.MCPServer) (before, after string) {
	if len(companyServers(servers)) == 0 {
		return "", ""
	}
	log := shellword.Quote(paths.HermesErrorLog())
	before = "hlog=0; [ ! -f " + log + " ] || hlog=$(wc -l < " + log + " | tr -d ' ')\n"
	return before, "mkdir -p " + shellword.Quote(paths.MCPServers()) + "; [ ! -f " + log + " ] || " + linesPast("hlog", log) + " 2> /dev/null | sed -n " +
		shellword.Quote(`s/^[^']* tools\.mcp\.client: Failed to connect to MCP server '\([A-Za-z0-9_-]*\)'.*/\1/p`) +
		" >> " + shellword.Quote(paths.mcpMissing()) + "\n"
}

// hermesLaunch is the client's command line: the prompt from its file, the
// session the shell words session name, the stream on stdout, its error stream
// kept by the redirection keep ([Paths.HermesStderr]), and the launch flags
// Hermes freezes with a session ([hermesPolicy]), the provider the box said among
// them ([Paths.HermesProviderSaid]). The standing
// instructions ride [hermesInstructions], the client's alone.
func hermesLaunch(req sandbox.RunRequest, paths Paths, prompt, session, keep string) string {
	q := shellword.Quote
	flags := strings.Join(hermesFlags(req), " ")
	if flags != "" {
		flags = " " + flags
	}
	return fmt.Sprintf(`hermes chat --query-file %s --format stream-json %s%s ${pv:+--provider "$pv"} 2%s %s`,
		q(prompt), session, flags, keep, q(paths.HermesStderr()))
}

// hermesInstructions is the assignment that hands the client the standing instructions
// ([Paths.HermesSystem]), which the script holds in sp.
const hermesInstructions = `HERMES_EPHEMERAL_SYSTEM_PROMPT="$sp"`

// hermesFlags is the launch flags of req's run, each shell-quoted: its round
// cap, model and effort as its entry writes them (the hermes profile's
// model_args and effort). Hermes freezes all three with a session and refuses
// a resume that names others, so the session gate holds a continuation to
// the launch that created it ([hermesPolicy]).
func hermesFlags(req sandbox.RunRequest) []string {
	var out []string
	if n := req.Limits.MaxTurns; n > 0 {
		out = append(out, "--max-turns", fmt.Sprint(n))
	}
	if req.Model != "" {
		out = append(out, "-m", shellword.Quote(req.Model))
	}
	if req.Effort != "" {
		out = append(out, "--reasoning", shellword.Quote(req.Effort))
	}
	return out
}

// hermesPolicy is the launch Hermes freezes with a session (its model, effort,
// round cap and working directory), as the file the session gate compares
// ([Paths.HermesPolicy]); the working directory is the script's own, so it is
// filled in there, as the provider is where the launch says one.
func hermesPolicy(req sandbox.RunRequest) string {
	return fmt.Sprintf("model %s\nreasoning %s\nmax_turns %d\ncwd ", req.Model, req.Effort, req.Limits.MaxTurns)
}

// hermesStderrShown is how much of the client's error stream, from its end, a
// failed run's error stream is given: 4 KiB, as Codex's server log
// ([codexServerLogShown]), since a failure is read from that stream's end.
const hermesStderrShown = 4 << 10

// hermesCapSentence is what Hermes 0.23.3 ends a run's answer with where its
// --max-turns cut the turn short and the one request it then makes for a
// summary answered, and hermesCapNoSummary its whole answer where that
// request called a tool instead; it exits 1 either way (measured).
const (
	hermesCapSentence  = "the maximum tool-iteration limit was reached before a final answer"
	hermesCapNoSummary = "I reached the iteration limit and couldn't generate a summary."
)

// hermesCappedEvent is the line a run's script adds to its stream where Hermes
// exited 1 on its round cap ([hermesCapSentence]), naming the cap.
const hermesCappedEvent = "crewlet.round_cap"

// hermesRequestEvent is the type of the lines a run's script adds to its stream
// once Hermes has exited: each one line of the plugin's record of a response
// ([Paths.HermesRecord]), wrapped as `{"type":…,"line":<the record line>}`.
const hermesRequestEvent = "crewlet.hermes_request"

// hermesStopGateway defines the script's `endgw`: the gateway the home's pid
// file names, where that process is Hermes's gateway, sent SIGTERM as a
// process group (it runs in a session of its own) and given gateway to go,
// then SIGKILL. 0 where there was none. A pid file naming another process (a
// gateway killed and its pid reused) is left alone: the kernel's start time of
// the pid must be the one the file records, or, with no /proc, its command
// line, read whole (-ww, for a ps that cuts at the terminal's width), must be a
// `gateway run`. A gateway that exited is gone though its parent, the client,
// has not reaped it yet, and one whose main thread alone has exited is not
// ([goneFunction]).
func hermesStopGateway(paths Paths, gateway time.Duration) string {
	return goneFunction + fmt.Sprintf(`endgw() { gp=$(sed -n 's/.*"pid": *\([0-9][0-9]*\).*/\1/p' %[1]s 2> /dev/null | head -n 1); [ -n "$gp" ] || return 0; gs=$(sed -n 's/.*"start_time": *\([0-9][0-9]*\).*/\1/p' %[1]s 2> /dev/null | head -n 1); if [ -r /proc/"$gp"/stat ]; then [ -n "$gs" ] && [ "$(sed 's/.*) //' /proc/"$gp"/stat | cut -d' ' -f20)" = "$gs" ] || return 0; else case "$(ps -ww -o args= -p "$gp" 2> /dev/null)" in *'gateway run'*) ;; *) return 0;; esac; fi; kill -s TERM -- "-$gp" 2> /dev/null || kill -s TERM "$gp" 2> /dev/null || return 0; i=0; while ! gone "$gp" && [ "$i" -lt %[2]d ]; do sleep 0.1; i=$((i+1)); done; gone "$gp" || kill -s KILL -- "-$gp" 2> /dev/null || kill -s KILL "$gp" 2> /dev/null; return 0; }
`, shellword.Quote(paths.HermesGatewayPID()), int(gateway/(100*time.Millisecond)))
}

// hermesRecordLines is the part of a run's script that adds to its stream the
// responses the run's plugin recorded ([hermesRequestEvent]) and, as they are,
// its lines on lost requests ([lostRequestMark] and the two beside it, none of
// them a response), or that the record is there and cannot be read ([unreadRecordShell]); and [unansweredMark]
// or [noneSentMark] where the plugin left one ([Paths.HermesOpenRequests]).
func hermesRecordLines(paths Paths) string {
	record, open := shellword.Quote(paths.HermesRecord()), shellword.Quote(paths.HermesOpenRequests())
	return unreadRecordShell + `if crrecord ` + record + `; then sed -e '/^` + lostRequestMark + `$/b' -e '/^` + lostHeardMark +
		`$/b' -e '/^` + lostUnreadMark + `$/b' -e 's/^/{"type":"` + hermesRequestEvent +
		`","line":/' -e 's/$/}/' ` + record + " || crunread; fi\n" +
		`if crrecord ` + open + `; then grep -x -F -m 1 -e '` + unansweredMark + `' -e '` + noneSentMark + `' ` + open + "; fi\n" + hermesSpentLine(paths) + recordsRead()
}

// hermesSpentEvent is the type of the line a run's script adds to its stream
// after the plugin's record: what the session store had booked for the run's
// sessions before its launch and what it holds now, each as hermes_carry.py's
// spent answers it, and neither where either could not be read.
const hermesSpentEvent = "crewlet.hermes_spent"

// hermesSpentBefore reads the first of the two. A discard deletes the session
// with what was booked for it, so its relaunch reads it anew.
func hermesSpentBefore(paths Paths) string {
	return `sb=$(hcarry spent ` + shellword.Quote(paths.HermesStateDB()) + ` "$sid")` + "\n"
}

// hermesSpentLine reads the second and adds the line. Only once the gateway
// has gone: it writes what it booked last as it ends.
func hermesSpentLine(paths Paths) string {
	return `sa=$(hcarry spent ` + shellword.Quote(paths.HermesStateDB()) + ` "$sid")
case "$sb/$sa" in
'crewlet-carry ok '[0-9]*'/crewlet-carry ok '[0-9]*) printf '{"type":"` + hermesSpentEvent + `","before":[%s],"after":[%s]}\n' "${sb#crewlet-carry ok }" "${sa#crewlet-carry ok }" ;;
*) printf '{"type":"` + hermesSpentEvent + `"}\n' ;;
esac
`
}

// hermesDiscard relaunches the client once where Hermes refused to run the
// brief because the session holds a turn a killed gateway left unsettled:
// exit 3, its answer naming `hermes sessions discard` (measured on 0.23.3 after
// a SIGKILL). The brief was not sent, so it is sent again once the lost turn
// is discarded.
func hermesDiscard(paths Paths, launched string) string {
	q := shellword.Quote
	return fmt.Sprintf(`if [ "$code" = 3 ] && [ "$k" = yes ] && [ -z "$endasked" ] && grep -qF 'hermes sessions discard' %[1]s; then
st=$(sed -n "s/^$sid //p" %[2]s 2> /dev/null | head -n 1)
if [ -n "$st" ] && hermes sessions discard "$st" --yes < /dev/null > /dev/null 2>&1; then
endgw
`, q(paths.Result()), q(paths.HermesSessions())) + hermesSpentBefore(paths) + launched + "fi\nfi\n"
}

// hermesIndex records the session the box now holds: its stored id against
// the runner's ([Paths.HermesSessions]). The launch Hermes froze with a session
// the run creates is kept as the launch starts ([hermesSessionGate]).
func hermesIndex(paths Paths) string {
	q := shellword.Quote
	index := q(paths.HermesSessions())
	return fmt.Sprintf(`if [ -n "$st" ]; then { grep -v "^$sid " %[1]s 2> /dev/null; printf '%%s %%s\n' "$sid" "$st"; } > %[1]s.next && mv -f %[1]s.next %[1]s; fi
`, index)
}

// Output is where a Hermes run's stream lands, which is its result: its
// stdout, `--format stream-json`, with the lines its script adds after it
// ([hermesEvents]).
func (Hermes) Output(paths Paths) Output {
	return Output{Stdout: paths.Result(), Events: true, BriefOnStdin: true}
}

// hermesRouting is every variable of a Hermes run's environment that names where
// its model calls go, read in 0.23.3, 0.23.4, 0.23.6, 1.0.0 and 1.0.8: each
// provider's base_url_env_var in PROVIDER_REGISTRY (1.0 dropped Gemini's); those
// its code reads apart (OpenRouter's, a custom endpoint's, the Codex, Nous, Qwen
// and xAI logins', a local Ollama's, a cloud's region, project or profile and its
// file, the provider its configuration leaves open); the gateways of its own tools,
// where the Nous login's token signs in (0.23.3); and those the SDKs it calls read
// for a cloud client, but for Anthropic's for Vertex, which it never makes.
// ANTHROPIC_BASE_URL was measured routing a run (code-sandbox.md, "Hermes Agent");
// its carry gate also holds a continued session to the route it froze.
var hermesRouting = routes(roleEndpoint,
	"ACTUAL_BASE_URL", "AI_GATEWAY_BASE_URL", "ALIBABA_CODING_PLAN_BASE_URL",
	"ALIBABA_CODING_PLAN_CN_BASE_URL", "ANTHROPIC_BASE_URL", "ARCEE_BASE_URL", "AZURE_FOUNDRY_BASE_URL", "BEDROCK_BASE_URL",
	"COMMANDCODE_ANTHROPIC_BASE_URL", "COMMANDCODE_BASE_URL", "DASHSCOPE_BASE_URL", "DASHSCOPE_CN_BASE_URL",
	"DEEPINFRA_BASE_URL", "DEEPSEEK_BASE_URL", "GEMINI_BASE_URL", "GLM_BASE_URL", "GMI_BASE_URL",
	"HF_BASE_URL", "KILOCODE_BASE_URL", "KIMI_BASE_URL", "LM_BASE_URL", "META_BASE_URL", "MINIMAX_BASE_URL",
	"MINIMAX_CN_BASE_URL", "NEBIUS_BASE_URL", "NOVITA_BASE_URL", "NVIDIA_BASE_URL", "OLLAMA_BASE_URL",
	"OPENAI_BASE_URL", "OPENCODE_GO_BASE_URL", "OPENCODE_ZEN_BASE_URL", "RAMP_ROUTER_BASE_URL",
	"STEPFUN_BASE_URL", "TOKENHUB_BASE_URL", "TOKENPLAN_BASE_URL", "UPSTAGE_BASE_URL", "XAI_BASE_URL",
	"XIAOMI_BASE_URL", "OPENROUTER_BASE_URL", "NOUS_INFERENCE_BASE_URL", "NOUS_PORTAL_BASE_URL",
	"HERMES_PORTAL_BASE_URL", "HERMES_QWEN_BASE_URL", "HERMES_XAI_BASE_URL", "OLLAMA_HOST",
	"HERMES_CODEX_BASE_URL", "CUSTOM_BASE_URL", "HERMES_INFERENCE_PROVIDER",
	"AWS_REGION", "AWS_DEFAULT_REGION", "AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_CONFIG_FILE",
	"VERTEX_PROJECT_ID", "VERTEX_REGION",
	"ANTHROPIC_BEDROCK_BASE_URL", "ANTHROPIC_BEDROCK_MANTLE_BASE_URL", "ANTHROPIC_FOUNDRY_BASE_URL",
	"ANTHROPIC_GOOGLE_CLOUD_BASE_URL", "ANTHROPIC_VERTEX_BASE_URL", "AWS_BEDROCK_BASE_URL",
	"AZURE_OPENAI_ENDPOINT", "AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_BEDROCK", "AWS_ENDPOINT_URL_BEDROCK_RUNTIME",
	"GOOGLE_CLOUD_PROJECT", "GCLOUD_PROJECT",
	"CONNECTOR_GATEWAY_URL", "TOOL_GATEWAY_URL", "BROWSER_USE_GATEWAY_URL", "FAL_QUEUE_GATEWAY_URL",
	"FIRECRAWL_GATEWAY_URL", "KREA_GATEWAY_URL", "MODAL_GATEWAY_URL",
	"OPENAI_AUDIO_GATEWAY_URL", "PERPLEXITY_GATEWAY_URL", "TOOL_GATEWAY_DOMAIN")

// hermesTokenPlanRouting is two more such variables, named like credentials
// (a TOKEN component), so under env_sign_in they sign Hermes in: their values
// are the entry's sign-in (harnessprofile.IsCredentialName), never its route.
var hermesTokenPlanRouting = routes(roleSigns, "ALIBABA_TOKEN_PLAN_BASE_URL", "ALIBABA_TOKEN_PLAN_CN_BASE_URL")

// routing answers [router] with [hermesRouting] and [hermesTokenPlanRouting].
func (Hermes) routing() []routeVar { return slices.Concat(hermesRouting, hermesTokenPlanRouting) }

// Pins is HERMES_HOME, the box's own [Paths.HermesHome], whatever a profile
// sets, or the home of its own the script moves the run to ([hermesOwnHome]);
// HERMES_MANAGED_DIR, the run's overlay ([Paths.HermesManaged]); and the
// plugin's settings file ([Paths.HermesPluginConfig]), which the gateway the
// client starts inherits.
func (Hermes) Pins(_ context.Context, _ sandbox.RunRequest, paths Paths) []Pinned {
	return []Pinned{
		{Name: "HERMES_HOME", Value: paths.HermesHome()},
		{Name: "HERMES_MANAGED_DIR", Value: paths.HermesManaged()},
		{Name: hermesPluginSettingsEnv, Value: paths.HermesPluginConfig()},
	}
}

// Events is a new decoder for one stream, read whole or followed ([Decoder]).
func (Hermes) Events() Decoder { return &hermesEvents{} }

// Parse decodes a whole stream already in hand ([hermesEvents]).
func (Hermes) Parse(stdout []byte) sandbox.Result { return decodeAll(&hermesEvents{}, stdout) }

// artifactFiles is what a Hermes run leaves in its box beside the session it
// continues: the overlays with their tokens and the managed .env beside them,
// the plugin's settings and record, the routes, the kept brief, the client's
// error stream, the carry script, the one that asks for its providers and what the
// overlay stated and said, the note helper with its launch config and the system prompt with
// the checkouts' sections, and what a held run and its plugin tell each other
// ([hermesHeldRun]).
func (Hermes) artifactFiles(p Paths) []string {
	return []string{p.HermesOverlay(), p.HermesManagedEnv(), p.HermesOverlayStaged(), p.HermesOverlayFresh(), p.HermesPluginConfig(),
		p.HermesRecord(), p.HermesOpenRequests(), p.HermesWaits(), p.HermesWaitsAdded(), p.HermesNotesURL(), p.HermesNotesURLFresh(), p.HermesSkillsURL(),
		p.HermesSkillsURLFresh(), p.HermesBrief(), p.HermesStderr(), p.HermesCarry(), p.HermesCarryErrors(),
		p.HermesRecordRead(), p.HermesRunStart(), p.HermesNoteHelper(), p.HermesCheckoutLaunch(),
		p.HermesCheckoutSections(), p.HermesSystem(), p.HermesSearched(),
		p.HermesSessions() + ".next", p.HermesReleaseSaid(), p.HermesProviders(), p.HermesStated(), p.HermesProviderSaid(), p.HermesHeld(), p.HermesHeld() + ".next",
		p.HermesHeld() + ".lock", p.HermesOwn(), p.HermesPrompt(), p.HermesWord(), p.HermesWord() + ".next", p.HermesNote(),
		p.HermesNotePipe(), p.HermesOwnAdded(), p.HermesEnding()}
}

// artifactDirs is the staging directory a Hermes run installs its plugin from
// ([Paths.HermesStage]), its managed scope, which every launch writes afresh
// ([hermesInstallOverlay]), and the home a read of the release cut short leaves
// ([Paths.HermesReleaseHome]).
func (Hermes) artifactDirs(p Paths) []string {
	return []string{p.HermesStage(), p.HermesManaged(), p.HermesReleaseHome()}
}
