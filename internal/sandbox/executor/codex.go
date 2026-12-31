package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

func init() { Register(Codex{}) }

// CodexName is this runner's config name.
const CodexName = "codex"

// Codex drives OpenAI's Codex CLI headless: one `codex app-server` per run on
// a unix socket of the run's own, holding all of the run's configuration, and
// `codex exec --remote` against it with the brief ([Codex.Script]). Through
// the server and not `exec` alone, because the server is what takes a note
// into the running turn (`turn/steer`), which the note helper the script
// starts beside it sends ([Paths.CodexNoteHelper]). Codex mints its own
// session id ([sessionMinter]), which the script reports as `exec --json`
// prints it. docs/concepts/code-sandbox.md, "Codex", holds the measurements.
type Codex struct{}

var _ Harness = Codex{}

// NewCodex returns the runner.
func NewCodex() *Runner { return New(Codex{}) }

// Name is the harness's key in the runner registry.
func (Codex) Name() string { return CodexName }

// MCPCallCeiling is none: `tool_timeout_sec` carries the bridge's own bound
// ([codexConfigTOML]), and Codex cuts a call at it whatever progress flows. Unset,
// it cuts one at 300 seconds ("timed out awaiting tools/call after 300s");
// set to 1050, a 1040-second call was answered whole (measured on 0.171.0).
func (Codex) MCPCallCeiling() time.Duration { return 0 }

// NamesTool is `mcp__<server>__<tool>` as Codex's stream and hooks name a call
// ([codexToolName]) or with each of the two as its model is shown them, [underscored]
// and with no prefix where the server's then opens with one (measured on 0.171.0).
func (Codex) NamesTool(name, server, tool string) bool {
	shown := strings.TrimPrefix(underscored(server), "mcp__")
	return name == mcpToolName(server, tool) || name == mcpToolName(shown, underscored(tool))
}

// ResidentPeak is measured on 0.171.0, its git helpers included (residentpeak.go): MiB at
// one turn, then resuming 16, 64, 128 and 256 MiB of session.
func (Codex) ResidentPeak() ResidentPeak { return measuredPeak("0.171.0", 192, 254, 503, 843, 1474) }

// resumesOnLaunchRoute: measured on 0.171.0 ([launchRouted]):
// created on a config provider at stub A, resumed through
// `app-server` and `exec --remote resume` with its base_url at stub B; the
// resumed request (40767 bytes, the first run's prompt in it) reached B. A
// resume under another provider id exits 1 with no request, which no launch
// meets: the run's config.toml is its own and names no provider
// ([codexConfigTOML]), so every entry runs on Codex's built-in one.
func (Codex) resumesOnLaunchRoute() bool { return true }

// mintsSession reports that Codex mints its session's id as it starts: the
// thread id `exec --json` prints first (`thread.started`).
func (Codex) mintsSession() bool { return true }

// HandsSkills reports that a Codex run takes skills of its own, listed from
// [Paths.CodexSkills].
func (Codex) HandsSkills() bool { return true }

// Session is the session a Codex run works in ([Harness.Session]): none named
// for a new one, which Codex mints, or the one it continues, by the id Codex
// gave it. A continued run whose box can take up neither its copy nor a
// carried one starts a session of its own, again minted by Codex, so it names
// no Fresh id.
func (Codex) Session(req sandbox.RunRequest) Session {
	if req.Resume != "" {
		return Session{ID: req.Resume, Continues: true, Replaces: req.Carried != nil && req.Carried.Replace}
	}
	return Session{}
}

// codexFloor is the one Codex release the runner drives, its profile's
// executor floor ([runnerFloor]): the release every figure the runner rests on
// was measured on.
func codexFloor() string { return runnerFloor(CodexName) }

// codexListenWait bounds the wait for a run's app-server to listen on its
// socket: SIXTY SECONDS, OpenCode's bound for its own server on the same busy
// box ([openCodeListenWait]). Codex's static binary listened at once when
// measured; the bound is for one that never does.
const codexListenWait = 60 * time.Second

// codexTimes is the waits a run's script runs at: a value, so a case about a
// wait runs it at a length it can tell apart ([openCodeTimes]).
type codexTimes struct {
	listen, stop time.Duration
	clock        string
	memory       codexMemoryWait
}

// codexRunTimes is the waits every run's script runs at.
func codexRunTimes() codexTimes {
	return codexTimes{listen: codexListenWait, stop: sandbox.JobStopGrace, clock: openCodeClock,
		memory: codexMemoryWaits()}
}

// Script is the run's script ([codexScript]), run under sh as every runner's
// is, so the wrapper's redirections reach every step.
func (Codex) Script(req sandbox.RunRequest, session Session, paths Paths, _ string) string {
	return codexScript(req, session, paths, codexRunTimes())
}

// codexReleaseRead reads the box's `codex --version` once, as v.
const codexReleaseRead = "v=$(codex --version < /dev/null 2> /dev/null)\n"

// codexReleaseParse reads v as [releaseOf] does ([bareReleaseShell]): n is
// the bare release, "" for a pre-release or none; its numbers are a, b and c;
// and `at`, [claudeRelease]'s, is false for a release that does not read.
// Built when a script is, never at init: the hook init budget counts what
// the package allocates before main.
func codexReleaseParse() string {
	return bareReleaseShell("n") + `a=${n%%.*}; r=${n#*.}; b=${r%%.*}; c=${r##*.}
[ ${#a} -le 9 ] && [ ${#b} -le 9 ] && [ ${#c} -le 9 ] || n=
at() { [ -n "$n" ] && { [ "$a" -gt "$1" ] || { [ "$a" -eq "$1" ] && { [ "$b" -gt "$2" ] || { [ "$b" -eq "$2" ] && [ "$c" -ge "$3" ]; }; }; }; }; }
`
}

// codexReleaseRefusal ends the run before anything starts on a box whose
// Codex names no release ([codexReleaseParse]) or one below [codexFloor],
// saying which it printed and which it needs.
func codexReleaseRefusal() string {
	floor := codexFloor()
	return fmt.Sprintf(`[ -n "$n" ] || { echo "crewlet: this box's codex --version printed '$v', which names no release the codex runner reads (a bare MAJOR.MINOR.PATCH, never a pre-release); it drives %[1]s or later — install a release of it in the box image" >&2; exit 1; }
at %[2]s || { echo "crewlet: this box runs Codex $v; the codex runner drives %[1]s or later — install it in the box image" >&2; exit 1; }
`, floor, floorArgs(floor))
}

// codexScript is a Codex run's script ([Codex.Script]): the end protocol
// (end.go); the release, refused below [codexFloor]; the session settled, its
// configuration installed ([codexSessionGate], [codexFreshRoutes]) and
// recorded; the run's plugins there ([codexPluginsBring]); the app-server on
// [Paths.CodexSocket], its output off the stream, signed in with the entry's key
// where it has one ([codexSignIn]); the note helper beside it where the run is
// wired to its notes; a watcher writing the thread `exec --json` reports to
// [Paths.CodexThread], reported ([reportSession]); `exec --remote`, held open
// until its sub-agents are done ([codexRun]), under the end protocol, and their
// count ([codexSettledLine]); the helper and server stopped; then the rollout
// lines the run appended, of the kinds the result reads ([codexRolloutEvent]), and
// the session packed ([codexCapture]). Codex is its child, never PID 1: no reaper.
func codexScript(req sandbox.RunRequest, session Session, paths Paths, times codexTimes) string {
	q := shellword.Quote
	stream := q(paths.Result())
	sock := q(paths.CodexSocket())
	thread := q(paths.CodexThread())
	threadNext := q(paths.CodexThread() + ".next")
	runStart, runStartNext := q(paths.CodexRunStart()), q(paths.CodexRunStart()+".next")
	serverLog := q(paths.CodexServerLog())

	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }

	// THE HOME'S OWN CONFIGURATION BACK, and what the nested hook left out said
	// ([checkoutHome.ended]), however the script ends, its prologue included,
	// which ends it over one hold that lapsed, or by a signal ahead of the traps
	// below that end the server first.
	line(`cput() { %s; }; trap cput EXIT`, Codex{}.checkoutHome(paths).ended(codexRestoreHome(paths)))
	b.WriteString(putOnSignal("cput"))
	b.WriteString(endPrologue(paths, times.stop))
	b.WriteString(endHarness(""))
	line(`apid= hpid= tpid= gpid= tid= before=0 r=`)
	watch, unwatch := watcher("tpid", `while ! gone $$; do thread && break; sleep 0.1; done; while ! gone $$; do rollout && break; sleep 0.1; done; `+
		`while ! gone $$; do spawned; `+watcherPoll+`; done`)
	// stop: the watcher, the helper, then the app-server, TERM again on each
	// probe: on TERM it finishes the running turn first, and a second TERM
	// ends it at once (measured on 0.171.0), all within the job's grace.
	// THEN THE HOME'S OWN BACK, once the server is gone.
	line(`stop() { %s; end "$gpid"; end "$hpid"; end "$apid" again; gpid= hpid= apid=; rm -f %s; cput; }`,
		strings.TrimSpace(unwatch), sock)
	// THE THREAD, off the stream's first line past the script's own
	// ([recordsDueMark], [codexPluginsSaid]), the one `exec --json` prints as the
	// server starts the thread, before its turn:
	// written for the helper and reported for collection, with where the run
	// began in its rollout ([Paths.CodexRunStart]). Whole lines only: the
	// pattern ends the line.
	line(`thread() { t=$(head -n 3 %s 2> /dev/null | sed -n 's/^{"type": *"thread.started", *"thread_id": *"\([0-9A-Za-z-]*\)"}$/\1/p'); [ -n "$t" ] || return 1; tid=$t; printf '%%s %%s\n' "$tid" "$before" > %s && mv -f %s %s && printf '%%s\n' "$tid" > %s && mv -f %s %s && %s; }`,
		stream, runStartNext, runStartNext, runStart, threadNext, threadNext, thread, reportSession(paths, "tid"))
	b.WriteString(codexFinish(paths))
	b.WriteString(codexAborted(paths))
	// quit: a teardown signal's end, as OpenCode's ([openCodeScript]): exec
	// first, then everything beside it, then the session packed.
	line(`quit() { trap '' USR1; trap - EXIT TERM INT HUP; end "$harness"; harness=; %s; thread || :; stop; finish; %s; rm -f %s; exit "$1"; }`,
		strings.TrimSpace(unwatch), codexMemoryCut(paths, times.memory), serverLog)
	// said: the end of what the server printed, its retries' records left out. A
	// line that is no JSON record is not the form asked for, so nothing tells
	// whether it is a retry's: it is not said, only that it was there. `said all`
	// is a server's that never listened: it had made no request to retry, and
	// says why it ended in plain words.
	b.WriteString(saidShell)
	line(`said() { if [ "${1-}" = all ]; then grep -a -v -e %[3]s %[1]s | %[4]s; else if grep -a -v -e %[2]s %[1]s | tr -d '\000' | grep -a -q .; then echo %[5]s; fi; grep -a -e %[2]s %[1]s | grep -a -v -e %[3]s | %[4]s; fi; }`,
		serverLog, q(codexRecordOpens), q(codexRetryRecord), saidEnd(codexServerLogShown), q(codexLogUnformed))
	// The server's log goes too from here on: armed before anything below can end
	// the script.
	line(`trap 'stop; rm -f %s' EXIT`, serverLog)
	line(`trap 'quit 143' TERM; trap 'quit 130' INT; trap 'quit 129' HUP`)
	line(`command -v codex > /dev/null || { echo 'crewlet: no codex on the box PATH' >&2; exit 127; }`)
	b.WriteString(codexReleaseRead)
	b.WriteString(codexReleaseParse())
	b.WriteString(codexReleaseRefusal())
	line(`mkdir -p %s %s && chmod 700 %s || exit 1`, q(paths.CodexHome()), q(paths.CodexSessions()),
		q(paths.CodexHome()))
	b.WriteString(codexForget(paths))
	b.WriteString(launchedStands(paths.codexSettings(), paths))
	b.WriteString(codexSessionGate(session, paths, req.FreshWiring != nil))
	if session.Continues && req.FreshWiring != nil {
		b.WriteString(codexFreshRoutes(req, paths))
	}
	// THE RECORD, before the server and the run: the session continued, else
	// none, since Codex has not minted the new one yet ([sessionMinter]).
	line(`printf 'id %%s\ncontinued %%s\nwhy %%s\nrelease %%s\n' "$sid" "$k" "$w" "$v" > %s`, q(paths.SessionRecord()))
	line(`endbefore() { endedas=before; %s; exit 143; }`, strings.TrimSuffix(recordEnded(paths), "\n"))
	line(`[ -z "$endasked" ] || endbefore`)
	if session.Continues {
		b.WriteString(codexRunStart(paths, session.ID))
	}

	b.WriteString(codexPlaceThreads(paths))
	b.WriteString(codexBaseline(paths))

	line(`rm -f %s %s %s %s %s`, sock, thread, threadNext, runStart, q(paths.CodexHelperJoined()))
	// THE REPOSITORIES' INSTRUCTIONS AND SKILLS, none of their configuration
	// ([Codex.checkoutHome]), and the nested hook that hands a later checkout's
	// where the box holds the helper it runs ([codexNestedHook]).
	line(`[ ! -s %[1]s ] || cat %[1]s >&2`, q(paths.CodexGuardSaid()))
	h := Codex{}.checkoutHome(paths)
	b.WriteString(h.gate())
	// A BOX THAT SWITCHES THE NESTED HOOK OFF starts Codex without it, the
	// skip log saying so once Codex has stopped ([Paths.CodexHooksOffBy]).
	line(`if [ -n "$hk" ] && [ -s %[1]s ]; then hk=; printf 'crewlet: checkouts cloned during the run are not `+
		`handed their instructions and skills: %%s, so Codex does not run the hook that hands them\n' "$(cat %[1]s)" >> %[2]s; fi`,
		q(paths.CodexHooksOffBy()), q(h.skipped()))
	line(`hp=%s; hj=%s`, q(codexNestedHook(paths)), q(codexJoinHook(paths)))
	// THE RUN'S FILE IN THE START DIRECTORY NAMED, where the gate wrote it
	// ([codexStartDocs]). A bound of more digits than a sum holds ([countHeld]) is past
	// any file as it is.
	line(`pn= pb=; [ -z "$rp" ] || { { { IFS= read -r pn && read -r pb; } < %s && pz=$(wc -c < "$rq" | tr -d ' ') && %s; } || %s; `+
		`if %s; then pb=$((pb + pz)); fi; pb=project_doc_max_bytes=$pb; }`, q(paths.CodexStartDocs()), countHeld("pz"),
		unstarted("Codex could not be told of the run's file of its repositories' instructions"), countHeld("pb"))
	// The config.toml it loads is the home's with the run's over it
	// ([codexConfigOver]), as a person's session loads the home's. Started in the
	// script's own directory, exec's: under --remote a relative path and an
	// item's cwd resolve against the SERVER's (CODEX-MEASURE §18).
	// ITS RETRIES LOGGED ([codexRetryLog]), the box's own filter kept before
	// them and, where it has one or a format, handed back to the model's
	// commands, which start without the server's ([codexServerLogNames]),
	// where the person's own policy lets it through ([codexLogHandedBack]).
	line(`back() { [ -z "$2" ] || ! grep -q -x "$1" %s || printf 'shell_environment_policy.set.%%s="%%s"' "$1" "$(printf '%%s' "$2" | sed 's/[\\"]/\\&/g')"; }`, q(paths.CodexLogHandedBack()))
	line(`rl=$(back RUST_LOG "${RUST_LOG-}"); lf=$(back LOG_FORMAT "${LOG_FORMAT-}")`)
	line(`mt=$(cat %s); tv=$(cat %s)`, q(paths.CodexMemoryPin()), q(paths.CodexStartTrusted()))
	b.WriteString(serversReady(paths, paths.CodexNoteHelper(), req.MCPServers))
	line(`set -- %s ${mt:+-c "$mt"} ${tv:+-c "$tv"} ${rl:+-c "$rl"} ${lf:+-c "$lf"} ${pn:+-c "$pn" -c "$pb"}`, strings.Join(codexPosture(req), " "))
	b.WriteString(codexPluginsBring(paths))
	b.WriteString(codexHooksAsk(h.skipped(), times.listen))
	line(`RUST_LOG="${RUST_LOG:-error},%s,%s" LOG_FORMAT=json codex app-server --listen %s "$@" ${hk:+-c "$hp"} ${hj:+-c "$hj"} ${hs:+-c "$hs"} < /dev/null > %s 2>&1 &`,
		codexFrameLog, codexRetryLog, q("unix://"+paths.CodexSocket()), serverLog)
	line(`apid=$!`)
	b.WriteString(sinceShell(times.clock))
	line(`wfrom=$(%s)`, times.clock)
	line(`until [ -S %s ]; do`, sock)
	line(`  [ -z "$endasked" ] || endbefore`)
	line(`  if ! kill -0 "$apid" 2> /dev/null; then echo 'crewlet: codex app-server exited before it listened:' >&2; said all >&2; exit 1; fi`)
	line(`  crewlet_since wfrom; if [ "$ce" -ge %d ]; then echo 'crewlet: codex app-server did not listen on its socket within %s' >&2; exit 1; fi`,
		secs(times.listen), times.listen)
	line(`  sleep 0.1`)
	line(`done`)

	b.WriteString(codexSignIn(paths))
	b.WriteString(codexAskThreads(paths))
	if len(crewletServers(req.MCPServers)) > 0 {
		b.WriteString(codexBridgeCheck(req, paths))
	}
	b.WriteString(codexThreadStarts(paths))
	if session.Continues {
		b.WriteString(codexResume(paths, session.ID, req.MCPServers))
	}

	// AND ONCE THE THREAD IS KNOWN, ITS ROLLOUT, named for the live count
	// ([codexPointer]), then its sub-agents' as they start ([codexSpawnedPointer]).
	b.WriteString(codexPointer(paths))
	b.WriteString(codexSpawnedPointer(paths))
	b.WriteString(watch)

	// BESIDE EVERY RUN IT DOES SOMETHING FOR, one whose model a hook can keep something
	// from among them ([codexHooksAsk]'s hr).
	helper := codexStartHelper(req, session, paths)
	if !codexHelped(req) {
		helper = "if [ -n \"$hr\" ]; then\n" + helper + "fi\n"
	}
	b.WriteString(helper)

	if session.Continues {
		line(`set --; [ "$k" != yes ] || set -- resume "$sid"`)
	} else {
		line(`set --`)
	}
	// THE BRIEF ON STDIN (`-`), as `exec --remote` reads it (measured on 0.171.0),
	// and the run held open until its sub-agents are done ([codexRun]).
	b.WriteString(codexMemoriesConfig(paths, times.memory))
	b.WriteString(codexRun(paths, req.Limits.MaxTurns, req.Hold != "", times.memory))
	b.WriteString(recordsDue())
	b.WriteString(codexPluginsSaid)
	b.WriteString(launchHarness(`codexrun "$@"`, paths))
	// The guard first, so a helper stopped below is never taken for lost.
	line(`end "$gpid"; gpid=`)
	line(`if [ -e %s ]; then printf '{"type":"%s"}\n'; code=1; elif [ -e %s ]; then printf '{"type":"%s"}\n'; fi`,
		q(paths.CodexHelperLost()), codexHelperLostEvent, q(paths.CodexHelperEnded()), codexHelperEndedEvent)
	// The watcher over before the last read ([watcher]), so no two writers race
	// on a staging file; the rollout read too, for the count of a run whose
	// first turn failed and never reached the loop that reads it.
	b.WriteString(unwatch)
	line(`thread || :; rollout || :`)
	line(`[ -e %s ] || settled`, q(paths.Finishing()))
	if limit := req.Limits.MaxTurns; limit > 0 {
		// THE CAP ENDED THE RUN only where the helper marked it AND the turn
		// was aborted by an interrupt: a turn that completed before the
		// interrupt reached it completed, marker or not.
		line(`if [ -s %s ] && aborted; then printf '{"type":"%s","rounds":%d}\n'; code=1; fi`,
			q(paths.CodexCapFired()), codexCappedEvent, limit)
	}
	b.WriteString(codexAskOwnThread(paths))
	b.WriteString(codexMemoryCounted(paths, times.memory))
	b.WriteString(codexServersMissing(paths, req.MCPServers))
	b.WriteString(serversSaid(paths, req.MCPServers))
	line(`stop`)
	line(`finish`)
	line(`trap - EXIT TERM INT HUP`)
	line(`[ "$code" = 0 ] || [ -z "$(said | tr -d '\000' | head -c 1)" ] || { echo 'crewlet: codex app-server said:' >&2; said >&2; }`)
	line(`rm -f %s`, serverLog)
	line(`exit "$code"`)
	return b.String()
}

// codexNotesEnv and codexSkillsEnv are the variables the note helper reads the
// notes and skill-load routes from, set in its environment alone
// (internal/notehelper's -notes-env, -skills-env).
const (
	codexNotesEnv  = "CREWLET_NOTES_URL"
	codexSkillsEnv = "CREWLET_SKILLS_URL"
)

// codexServerLogShown is how much of the app-server's own output, from its
// end, a run that failed or never started is given in its error stream, its
// retries' records left out, since each holds what its vendor answered
// ([codexRetryLog]): 4 KiB, a few of its lines, since the run's failure is read
// from that stream's end within [sandbox.MaxFailureBytes] beside exec's own words.
const codexServerLogShown = 4 << 10

// codexFreshRoutes hands the note helper of a continued run that started a
// session of its own (k=no) the notes, skill-load and hold routes under the job's
// other token, as the gate hands Codex that token's configuration
// ([codexSessionGate]), and removes the other routes otherwise: the one place
// a run's helper routes are chosen.
func codexFreshRoutes(req sandbox.RunRequest, paths Paths) string {
	var b strings.Builder
	route := func(url, fresh string) { b.WriteString(freshRoute(url, fresh)) }
	if req.Steer.Set() {
		route(paths.CodexNotesURL(), paths.CodexNotesURLFresh())
	}
	if len(req.Skills) > 0 {
		route(paths.CodexSkillsURL(), paths.CodexSkillsURLFresh())
	}
	if req.Hold != "" {
		route(paths.HoldURL(), paths.HoldURLFresh())
	}
	return b.String()
}

// codexCappedEvent is the line a run's script adds to its stream, exiting 1,
// where the note helper marked the run's round cap ([Paths.CodexCapFired])
// AND the rollout lines the run appended record its turn aborted as
// interrupted (the script's `aborted`): a turn may complete before the helper's
// interrupt reaches it.
// Read as [sandbox.Result.StoppedAtCap] only beside that turn_aborted line
// too, so no other interrupt is taken for the cap.
const codexCappedEvent = "crewlet.round_cap"

// codexHelperLostEvent is the line a run's script adds to its stream where
// the note helper ended while Codex still worked ([codexStartHelper]): the run
// fails, never goes on past a cap or a skill guard no helper holds.
const codexHelperLostEvent = "crewlet.helper_lost"

// codexHelperEndedEvent is the line a run's script adds where the guard found
// the note helper ended and Codex's app-server gone ([codexStartHelper]): the
// run reads as its turns do, the helper's end in its record.
const codexHelperEndedEvent = "crewlet.helper_ended"

// codexHelped reports whether req's run needs the note helper beside Codex:
// wired to its notes, held to a round cap (Codex has none of its own,
// CODEX-MEASURE §17.1), or handed skills whose loads only it reports.
func codexHelped(req sandbox.RunRequest) bool {
	return req.Steer.Set() || req.Limits.MaxTurns > 0 || len(req.Skills) > 0
}

// codexStartHelper starts the note helper (internal/notehelper) for req's
// run, and a guard that fails the run closed where the helper ends while Codex
// works: it marks the helper lost ([Paths.CodexHelperLost]) and interrupts the
// turn in flight (-interrupt-once), or stops the app-server where that found
// none (3), cannot tell (1) or has no socket to ask. A helper found ended with
// its server gone is marked ended instead, so how fast the guard looked decides
// nothing: a dial refused at the socket, whose listener is gone (a killed
// server leaves it, a stopped one removes it: 0.171.0, measured), or no socket
// and the server over ([goneFunction]: an unreaped process is over too);
// no socket beside a live server is looked at once more. Its routes reach the
// helper's environment alone, never argv nor Codex's, since each carries the
// job's token; the helper's errors are the run's.
func codexStartHelper(req sandbox.RunRequest, session Session, paths Paths) string {
	q := shellword.Quote
	helper, sock, thread := q(paths.CodexNoteHelper()), q(paths.CodexSocket()), q(paths.CodexThread())
	base := fmt.Sprintf(`%s -adapter codex-app-server -socket %s -thread-file %s`, helper, sock, thread)
	env, flags := "", ""
	if req.Steer.Set() {
		env += fmt.Sprintf(`%s=$(cat %s) `, codexNotesEnv, q(paths.CodexNotesURL()))
		flags += " -notes-env " + codexNotesEnv
	}
	if len(req.Skills) > 0 {
		env += fmt.Sprintf(`%s=$(cat %s) `, codexSkillsEnv, q(paths.CodexSkillsURL()))
		flags += fmt.Sprintf(" -skills-env %s -skills-dir %s", codexSkillsEnv, q(paths.CodexSkills()))
		for _, digest := range skillDigests(req.Skills) {
			flags += " -skill-digest " + q(digest)
		}
	}
	if limit := req.Limits.MaxTurns; limit > 0 {
		flags += fmt.Sprintf(" -step-cap %d -cap-marker %s", limit, q(paths.CodexCapFired()))
	}
	named, joined := "", ""
	// THE JOIN SAID, which a new thread waits for where a hook can keep something
	// from the model ([codexJoinHook]), and what hooks kept ([codexHooksKept]).
	mark, next := q(paths.CodexHelperJoined()), q(paths.CodexThread()+".next")
	flags += " -joined " + mark + " ${hr:+-hooks-kept " + codexHooksKeptFile + "}"
	if session.Continues {
		// THE THREAD NAMED FIRST, AND THE HELPER JOINED BEFORE ITS TURN, or
		// ended, which the guard judges: Codex can leave a continued thread's
		// running turn out of its list (internal/notehelper's listed), so a
		// helper that joined later would hand it no note and count none of its
		// rounds. The helper bounds its join, so the wait needs no bound.
		named = fmt.Sprintf(`[ "$k" != yes ] || { printf '%%s\n' "$sid" > %[1]s && mv -f %[1]s %[2]s; } || { printf 'crewlet: the Codex session this run continues could not be written to %%s, which its note helper reads\n' %[2]s >&2; exit 1; }
`, next, thread)
		joined = fmt.Sprintf(`while [ "$k" = yes ] && [ ! -e %s ] && ! gone "$hpid"; do [ -z "$endasked" ] || endbefore; sleep 0.1; done
`, mark)
	}
	// The helper is executable: the repository gate made it so ([checkoutHome.gate]).
	return named + fmt.Sprintf(`%[1]s%[2]s%[3]s < /dev/null > /dev/null &
hpid=$!
( while ! gone $$ && ! gone "$hpid"; do sleep %[4]s; done; ! gone $$ || exit 0; look=; while %[6]s < /dev/null > /dev/null 2>&1; [ $? = %[7]d ]; do if [ -S %[9]s ] || gone "$apid"; then : > %[8]s; exit 0; fi; [ -z "$look" ] || break; look=1; sleep %[4]s; done; : > %[5]s; [ -S %[9]s ] && %[2]s -interrupt-once < /dev/null > /dev/null || end "$apid" again ) &
gpid=$!
`, env, base, flags, codexGuardPoll, q(paths.CodexHelperLost()), codexAlive(paths), holdLostStatus, q(paths.CodexHelperEnded()), sock) + joined
}

// codexBridgeCheck is the part of a Codex run's script that starts nothing
// unless the note helper's codex-bridge, asking the app-server before the
// thread starts, finds Codex would hand the model each bridge's tools under
// their own names (internal/notehelper, "The Codex bridge check"): run in the
// background, so an end request is taken while it waits, and its refusal,
// naming the server, on the run's error stream. Each bridge goes as the
// SHA-256 of every address the run wrote for it, both wirings' where it has two.
func codexBridgeCheck(req sandbox.RunRequest, paths Paths) string {
	type bridge struct {
		Name    string   `json:"name"`
		Digests []string `json:"url_sha256"`
	}
	var bridges []bridge
	for _, name := range crewletServers(req.MCPServers) {
		b := bridge{Name: name, Digests: []string{sha256Hex(req.MCPServers[name].URL)}}
		if f := req.FreshWiring; f != nil {
			if s, ok := f.MCPServers[name]; ok {
				b.Digests = append(b.Digests, sha256Hex(s.URL))
			}
		}
		bridges = append(bridges, b)
	}
	return codexAsk("codex-bridge", map[string]any{"socket": paths.CodexSocket(),
		"wait_seconds": waitSeconds(codexAskWait), "servers_wait_seconds": waitSeconds(codexServersWait(req.MCPServers)),
		"bridges": bridges},
		"Codex would not hand its model the engine's own tools under their own names, or that could not be checked")
}

// codexKeyEnv is the variable an entry's API key is in: its profile's
// api_key_env, which `codex exec` reads.
const codexKeyEnv = "CODEX_API_KEY"

// codexMemoryStore keeps the app-server's sign-in in its own memory: a key it
// is signed in with is saved as no login, and a login the home holds is
// neither read nor changed. The question of where the box compacts sets it too
// ([codexPointScript]): it would otherwise answer under the configuration that
// login's organization manages, which a run on the key is not under (measured
// on 0.171.0 and 0.179.0).
const codexMemoryStore = `cli_auth_credentials_store="ephemeral"`

// codexSignIn is the part of a run's script that, where its environment holds
// an API key, has the note helper's codex-sign-in sign the app-server in with
// it (internal/notehelper). The server makes the run's requests and does not
// read the key, so they would go out unsigned, or on a login the home holds.
// It comes before anything else is asked of the server, on every launch, since
// the sign-in ends with the server; a run it refuses is not started.
func codexSignIn(paths Paths) string {
	return `if [ -n "${` + codexKeyEnv + `-}" ]; then
` + codexAsk("codex-sign-in", map[string]any{"socket": paths.CodexSocket(), "wait_seconds": waitSeconds(codexAskWait),
		"key_env": codexKeyEnv}, "Codex was not signed in with the run's API key") + `fi
`
}

// codexResume is the part of a continued run's script that has the note
// helper's codex-resume load the session's thread on this launch's model and
// effort before `exec --remote … resume` joins it (internal/notehelper): Codex
// resumes a thread on the ones its last turn recorded, so an entry the operator
// moved to another model, or the next entry of a chain, would run on the
// earlier one. A run that cannot is not started, never run on the earlier one.
func codexResume(paths Paths, thread string, servers map[string]sandbox.MCPServer) string {
	return `if [ "$k" = yes ]; then
` + askSession(paths) + codexAsk("codex-resume", map[string]any{"socket": paths.CodexSocket(),
		"wait_seconds": waitSeconds(codexServersWait(servers)),
		"thread":       thread}, "Codex would not resume the session on this launch's model") + `fi
`
}

// codexAsk is the part of a Codex run's script that has the note helper's
// adapter, handed config, ask the app-server before the thread starts: in the
// background, so an end request is taken while it waits. The run does not
// start unless it exits 0, why after the helper's own words.
func codexAsk(adapter string, config map[string]any, why string) string {
	raw, _ := json.Marshal(config) // strings and ints cannot fail to encode
	q := shellword.Quote
	return fmt.Sprintf(`printf '%%s\n' %[1]s > "$rr/%[2]s.json" || exit 1
"$rh" -adapter %[2]s -config "$rr/%[2]s.json" < /dev/null &
%[4]swait "$cpid" || { echo %[3]s >&2; exit 1; }
`, q(string(raw)), adapter, q("crewlet: the run does not start: "+why+" (above)"), codexAwaited)
}

// codexAskWait bounds each answer [codexAsk] waits for: a tool listing starts
// the bridge under its own startup bound ([codexMCPStartupWait]), past which the
// run would fail anyway, so that and the helper's own thirty-second bound on an
// answer.
const codexAskWait = codexMCPStartupWait + 30*time.Second

// codexServersWait bounds an answer that starts the run's servers: a thread's
// load, and the bridge check's listing of others. FOUR LIMITS: Codex holds each
// of a server's setting up, its handshake, that of a command it starts again and
// its listing to the whole limit (read, 0.180.0's rmcp_client.rs), and past this
// wait the run would not start.
func codexServersWait(servers map[string]sandbox.MCPServer) time.Duration {
	return max(codexAskWait, limitsWait(servers, 4)+30*time.Second)
}

// codexServerLog is the server's log filter that writes each MCP server a thread
// could not start, codexServerFailed how each such line opens its fields: a
// command's or a relayed address's by its name, and a plain address's by its name
// in quotes of its own (measured on 0.180.0). codexServerTargets matches the
// target of every record of Codex's MCP client and its library: the run names a
// server it went without in its own words ([serversSaid]), so they add nothing
// and none is said ([codexRetryRecord]).
const (
	codexServerLog     = "codex_mcp::rmcp_client=warn,codex_mcp_startup=warn"
	codexServerFailed  = `"message":"MCP server \(startup failed\|unavailable\)"`
	codexServerTargets = `codex_mcp[^"]*\|codex_rmcp_client[^"]*\|rmcp[^"]*`
	// codexServerRequired is in every record on a server the thread needs, whatever
	// its target: the core's of a session not created is one.
	codexServerRequired = `required MCP servers failed to initialize\|handshaking with MCP server`
)

// codexThreadStarts keeps when the run's thread starts (mf) and how many lines
// the server's log has by then (ml): its servers start from here on.
func codexThreadStarts(paths Paths) string {
	return "mf=$(date -u '+%H %M %S'); ml=$(wc -l < " + shellword.Quote(paths.CodexServerLog()) + " | tr -d ' ')\n"
}

// codexServersMissing is the part of a run's script that keeps the servers the
// run's thread started without, each with the seconds from the thread's start
// until Codex gave it up ([Paths.mcpMissing]). FROM THAT START ON
// ([codexThreadStarts]), since the bridge check may have started them before it,
// and BEFORE THE FIRST REQUEST alone, which waits for every server: a sub-agent's
// thread starts them again, and one the run had is not missing.
func codexServersMissing(paths Paths, servers map[string]sandbox.MCPServer) string {
	if len(companyServers(servers)) == 0 {
		return ""
	}
	q := shellword.Quote
	return linesPast("ml", q(paths.CodexServerLog())) + ` 2> /dev/null | sed -e ` + q("/"+codexStepOpens+"/q") + ` | grep -a -e ` + q(codexServerFailed) +
		` | sed -n -e ` + q(`s/^{"timestamp":"[^"T]*T\([0-9][0-9]\):\([0-9][0-9]\):\([0-9][0-9]\)[^"]*".*"server_name":"\(\\"\)*\([^"\]*\).*/\1 \2 \3 \5/p`) +
		` | awk -v from="$mf" ` + q(codexGivenUpAwk) + ` > ` + q(paths.mcpMissing()) + "\n"
}

// codexGivenUpAwk is [codexServersMissing]'s sum, over midnight too: each line's
// name, whole, since one a person's own configuration names may hold a space, and
// the seconds from the time of day in from to its own.
const codexGivenUpAwk = `{ split(from, f, " "); d = ($1 - f[1]) * 3600 + ($2 - f[2]) * 60 + $3 - f[3]
if (d < 0) d += 86400; n = $0; sub(/^[^ ]* [^ ]* [^ ]* /, "", n); printf "%s\t%d\n", n, d }`

// sha256Hex is the SHA-256 of s in hex.
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// codexGuardPoll is how often the guard looks for the helper: half a second,
// a few of a model's shortest responses, so a run outlives its helper by at
// most that before its turn is interrupted.
const codexGuardPoll = "0.5"

// codexRunStart sets before to WHERE THE RUN BEGINS IN THE ROLLOUT IT
// CONTINUES, its line count once the gate has settled it (a compressed one
// written plain, [codexSessionGate]): every line past it is the run's own,
// which is all the result reads.
func codexRunStart(paths Paths, thread string) string {
	return fmt.Sprintf(`if [ "$k" = yes ]; then r=$(%s); before=; [ -z "$r" ] || before=$(wc -l < "$r" | tr -d " "); fi`+"\n",
		codexRolloutPath(paths, thread))
}

// codexAborted defines the script's `aborted`: true where the rollout lines
// the run appended (past before, of the thread reported, else the one
// continued) record a turn aborted as interrupted, as the result reads them
// ([codexEvents.keepRollout]). A compressed rollout alone is no resume's, so
// it holds no line of the run's, and is passed over, as finish passes it.
func codexAborted(paths Paths) string {
	return fmt.Sprintf(`aborted() { as=${tid:-$sid}; [ -n "$as" ] || return 1; af=$(find -H %s -type f -name "rollout-*-$as.jsonl" 2> /dev/null | LC_ALL=C sort | head -n 1); [ -n "$af" ] && `+linesPast("before", `"$af"`)+` | grep -E '"type": *"turn_aborted"' | grep -qE '"reason": *"interrupted"'; }`+"\n",
		shellword.Quote(paths.CodexSessions()))
}

// codexFinish defines what a run's script reads and packs of what its Codex
// left: `settled`, the count of its sub-agents; `answered`, all of its turns';
// and `finish`, run once Codex and everything beside it have stopped, on the
// run's own end and a teardown's alike, which runs `answered` where the run did
// not itself, held for its memory ([codexPasses]). The session is the thread
// Codex reported, else the one it continued, as collection reads it
// ([Runner.ReportedSession]).
//
// `answered` appends the rollout lines the run wrote of the kinds the result
// reads ([codexRolloutEvent], [codexRolloutKinds]), a rollout that is there and
// cannot be read said ([unreadRecordShell]), its sub-agents' spend and web searches
// ([codexSpawned], [codexSpawnedWeb]) and the shells that ended with it ([codexShells]).
func codexFinish(paths Paths) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	sessions := shellword.Quote(paths.CodexSessions())
	lost := codexLostRead(paths.CodexServerLog())
	b.WriteString(unreadRecordShell + codexNamed + codexOwn)
	line(`settled() {`)
	b.WriteString(codexSettledLine(paths))
	line(`}`)
	line(`found() { [ -z "$tid" ] || sid=$tid; r=; [ -z "$sid" ] || r=$(find -H %s -type f -name "rollout-*-$sid.jsonl" 2> /dev/null | LC_ALL=C sort | head -n 1); }`,
		sessions)
	line(`answered() {`)
	line(`found; rr=`)
	b.WriteString(codexRequestsOpen())
	line(`if [ -n "$sid" ] && crroot %[1]s; then cu=$(find -H %[1]s -name "rollout-*-$sid.jsonl" 2> /dev/null)
if [ -n "$r" ]; then if crrecord "$r"; then rr=$r; crpast "$before" "$r" | grep -E -e '%[2]s' -e '^%[5]s' -e '%[3]s' | %[6]s | %[4]s; fi; elif [ -n "$cu" ]; then crunread; else crlisted %[1]s; fi; fi`,
		sessions, codexRolloutKinds, unreadRecordERE, wrapRecordLines(`{"type":"`+codexRolloutEvent+`","line":`),
		codexCompactedOpens, codexCompactedNamed)
	b.WriteString(codexSpawned(paths))
	b.WriteString(codexSpawnedWeb(paths))
	b.WriteString(codexRequestsRead(paths))
	b.WriteString(codexShells(paths))
	b.WriteString(lost)
	b.WriteString(recordsRead())
	line(`}`)
	// WHAT THE MEMORY ASKED FOR is read once the server is gone, and so is a
	// request of its that was lost.
	line(`finish() {`)
	line(`if [ -e %s ]; then`, shellword.Quote(paths.Finishing()))
	b.WriteString(lost)
	line(`else answered; fi`)
	line(`found`)
	b.WriteString(codexAskedRead(paths))
	b.WriteString(codexBaselineKept(paths))
	b.WriteString(codexCapture(paths))
	line(`}`)
	return b.String()
}

// codexFrameLog holds the server's WebSocket library to its errors at any level
// the box sets, since at trace it writes each frame and a handshake's headers:
// the key [codexSignIn] hands over, and the one each request is signed with
// (measured on 0.171.0 and 0.179.0). A filter of the box's that names one of the
// library's own modules outranks it.
const codexFrameLog = "tungstenite=error"

// codexRetryLog is the server's log filter that writes each model request Codex
// sends again, a sub-agent's too, which nothing else states: its core's where a
// reply was cut off (but a compaction's of its own making, [codexResentNotice]),
// and its HTTP client's where the connection broke before one, by `is_connect`
// alone, since its line of one answered holds the answer's headers; each request
// over ([codexStep]), and each one's tokens ([codexRequestLog]). None holds a
// request's headers or body (its source).
//
// It is JSON, so no vendor's words spell a field or a target. codexRecordOpens
// opens a record; codexRetryRecord matches any above and any of a tool server's
// ([codexServerTargets]), which never leave the box; codexLostLine one lost, the client's only
// where it had connected; codexRefusedLine the core's of one refused, unbilled ([codexCoreRetry]).
const (
	codexRetryLog = "codex_core::responses_retry=warn,codex_http_client::client[{is_connect}]=debug," +
		"codex_core::post_sampling_token_estimate=trace," + codexServerLog + "," + codexRequestLog
	codexRecordOpens = `^{"timestamp":"[^"]*","level":"[A-Z]*","fields":{`
	codexLogUnformed = "the server's log was not in the expected form"
	codexRetryRecord = `"target":"\(codex_core::responses_retry\|codex_http_client::client\|codex_otel\.trace_safe\|` +
		codexServerTargets + `\)"\|` + codexServerRequired + `\|` + codexStepOpens
	codexStepOpens = `"message":"post sampling token estimate"`
	codexLostLine  = `"message":"\(` + codexResentWords + `\).*` + codexCoreRetry +
		`\|"message":"Request failed","method":"POST","url":"[^"]*/responses.*"is_connect":false.*"target":"codex_http_client::client"`
	codexRefusedLine = `"\(sampling\|compact\)_error":"\([^"]*status:* [0-9]\|We[^ ]*re currently experiencing high demand\)` +
		`\|"http_status_code":[0-9]\|"error_kind":"internal_server_error"`
)

// codexCoreRetry is the target of the core's lines on a request it sends again,
// codexResentWords how one opens, and codexWaitsWords the one said in their place
// where no connection was made, so nothing was asked. 0.171.0 has a line for a
// turn's request and one for a remote compaction's, each with its error's words;
// 0.180.0 one for any, a local compaction's too, with the error's kind and, where
// the provider answered one, its status. A 500 has words or a kind of its own in
// either and no status, which nothing but a 500 is given (both sources).
const (
	codexCoreRetry   = `"target":"codex_core::responses_retry"`
	codexResentWords = `stream disconnected - retrying sampling request\|remote compaction v2 stream failed; retrying\|retrying response stream`
	codexWaitsWords  = `stream connection failed; waiting to retry`
)

// codexLostRead is the part of `finish` that reads the server's log for a request
// lost ([lostRequestRead]). A LINE OF THE CORE'S RETRIES IN NO FORM KNOWN is said
// ([lostUnwordedMark]) and never passed over: a release that words one anew leaves
// the spend marked short, not whole.
func codexLostRead(log string) string {
	q := shellword.Quote
	return lostRequestRead(log, codexLostLine, codexRefusedLine) + fmt.Sprintf(`
! crplain %[1]s || [ -z "$(LC_ALL=C grep -a -e %[2]s %[1]s 2> /dev/null | LC_ALL=C grep -a -v -e %[3]s | tr -d '\000' | head -c 1)" ] || printf '\n%%s\n' %[4]s
`, q(log), q(codexRecordOpens+`.*`+codexCoreRetry),
		q(codexRecordOpens+`"message":"\(`+codexResentWords+`\|`+codexWaitsWords+`\)`), q(lostUnwordedMark))
}

// codexRolloutKinds matches a rollout line of a kind a run's result reads, as
// Codex 0.171.0 opens one (its envelope's time, ordinal and type, and an
// event's own type first in its payload): a turn's context or spend, a token
// count, an aborted turn, or a turn's end with an error, by that key of its own
// (a text that quotes one has its quotes escaped). Matched at the line's head,
// never anywhere in it, so no other line that quotes one in its text reaches the
// result's whole-line read ([readCodexRollout]): an MCP call's end whose
// structured content names one runs past its bound beside an image.
const codexRolloutKinds = `^[{]"timestamp":"[^"]*","ordinal":[0-9][0-9]*,"type":"(turn_context"|token_usage_record"|` +
	`event_msg","payload":[{]"type":"(token_count"|turn_aborted"|task_complete".*,"error":[{]))`

// codexCompactedOpens opens the rollout line a compaction ends with, naming the
// response that made its summary (compaction_response_id, on 0.171.0 and
// 0.180.0, inline and remote alike).
const codexCompactedOpens = `[{]"timestamp":"[^"]*","ordinal":[0-9][0-9]*,"type":"compacted"`

// codexCompactedNamed is the sed that cuts a `compacted` line, which holds the
// history it replaced, to the response it names, "" for one that names none.
const codexCompactedNamed = `LC_ALL=C sed -e '/^` + codexCompactedOpens + `/{' ` +
	`-e 's/^\(` + codexCompactedOpens + `\).*"compaction_response_id":"\([^"]*\)".*$/\1,"payload":{"compaction_response_id":"\2"}}/' -e t ` +
	`-e 's/^\(` + codexCompactedOpens + `\).*$/\1,"payload":{}}/' -e '}'`

// codexStep prints `step` and the turn for each line the core logs
// ([codexRetryLog]) as a request of a turn is over and did not fail, its reply
// dropped or not: the turn's id and a count, never a request's text. It has a
// target of its own: at the one of the core's turns, a line is logged for every
// piece of a reply. Its source, and measured on 0.171.0 and 0.180.0.
//
// NO STEP IN A LOG THAT WAS READ (a line `log` opens one), beside a turn that ended
// with a record of its own, is a release that writes none this build knows: a
// dropped reply would go unsaid, so the log is said unworded ([lostUnwordedMark]).
const codexStep = `s/` + codexRecordOpens + codexStepOpens + `,"turn_id":"\([^" ]*\)".*/step \1/p`

// codexRequests reads the run's [codexStep] lines, then each of its rollouts after
// a line `file`, for a request with no answer ([unansweredMark]) and one whose
// reply was dropped ([droppedMark]).
//
// CODEX WRITES NO LINE AS IT ASKS, so one is out after each line it asks on (a
// turn's start, where it may ask for a compaction before any other line, its
// context, a message within it, another agent's too, the last result its open calls
// waited for) until the response's token_usage_record, the turn's end, a refused
// one's too, or a stop ([codexCutCall]). A DROPPED REPLY LEAVES NO RECORD, SO A
// TURN'S STEPS OUTNUMBER ITS RECORDS, less each compaction's own, before its
// `compacted`, and one whose calls had not ended, of a turn a rollout names: the
// memory's agent keeps none. Counted, never by time. Measured on 0.171.0 and 0.180.0.
var codexRequests = `awk ` + shellword.Quote(`function over() { if (o) u = 1; if (n > 0 && l != "") r[l]--; n = o = b = 0; l = "" } `+
	`$1 == "file" { over(); f = 1; next } !f { if ($1 == "step") { s[$2]++; w = 1 } else if ($1 == "log") g = 1; next } `+
	`/^[{]"timestamp":"[^"]*","ordinal":[0-9][0-9]*,"type":"/ { `+
	`if (/^[^}]*"type":"response_item","payload":[{]"type":"(function|custom_tool)_call"/) n++; `+
	`else if (/^[^}]*"type":"response_item","payload":[{]"type":"(function|custom_tool)_call_output"/) { if (n > 0) n--; if (/`+codexCutCall+`/) b = 0; o = b && !n } `+
	`else if (/^[^}]*"type":"turn_context"/ || /^[^}]*"type":"event_msg","payload":[{]"type":"task_started"/) { n = 0; o = b = 1; own[key("turn_id")] = 1 } `+
	`else if (/^[^}]*"type":"response_item","payload":[{]"type":"agent_message"/ || (/^[^}]*"type":"response_item","payload":[{]"type":"message"/ && /"role":"user"/ && !/<turn_aborted>/)) { if (b) o = !n } `+
	`else if (/^[^}]*"type":"compacted"/) { if (l != "") r[l]--; l = "" } `+
	`else if (/^[^}]*"type":"event_msg","payload":[{]"type":"task_complete"/) { o = b = 0; if (l != "" && (l in own)) e = 1 } `+
	`else if (/^[^}]*"type":"event_msg","payload":[{]"type":"turn_aborted"/) b = 0; `+
	`else if (/^[^}]*"type":"token_usage_record"/) { o = 0; l = ""; i = key("response_id"); if (!(i in seen)) { seen[i] = 1; l = key("turn_id"); r[l]++ } } } `+
	`function key(k) { return match($0, "\"" k "\":\"[^\"]*\"") ? substr($0, RSTART + length(k) + 4, RLENGTH - length(k) - 5) : "" } `+
	`END { over(); for (t in s) if ((t in own) && s[t] > r[t] + 0) d = 1; `+
	`if (u) print "\n" `+awkString(unansweredMark)+`; if (d) print "\n" `+awkString(droppedMark)+`; `+
	`if (e && g && !w) print "\n" `+awkString(lostUnwordedMark)+` }`)

// codexCutCall matches the whole result of a call a stop cut short, a program's
// (measured on 0.180.0) or a tool's (its source). ITS TURN ASKS NOTHING MORE, on what
// its other calls bring neither, though Codex records those in the calls' order, so
// after it.
const codexCutCall = `"output":"(aborted by user after [0-9.]+s|Wall time: [0-9.]+ seconds\\naborted by user)"`

// codexRequestsRead is the part of `finish` that runs [codexRequests] over the
// run's own rollout, past what it held before ($rr, "" where it could not be
// read, said already), and its sub-agents' own lines.
func codexRequestsRead(paths Paths) string {
	log := shellword.Quote(paths.CodexServerLog())
	return fmt.Sprintf(`{ ! crplain %[1]s || { echo log; sed -n %[2]s %[1]s 2> /dev/null; }; [ -z "$rr" ] || { printf '\nfile\n'; crpast "$before" "$rr" 2> /dev/null; }
%[3]s | while IFS= read -r sf; do ! crplain "$sf" || { printf '\nfile\n'; codexown "$sf" 2> /dev/null; }; done; } | %[4]s`+"\n",
		log, shellword.Quote(codexStep), codexSpawnedRollouts(paths), codexRequests)
}

// codexSpawned is the part of `finish` that appends the spend of the run's
// sub-agents: each a thread of its own (multi_agent, on by default) with its
// own rollout, whose token_usage_record lines name the session's root thread
// as `session_id` and its turn as `root_turn_id`, a sub-agent's sub-agent's
// too (0.171.0's source: ThreadManager::spawn_thread, TokenUsageRecord). So
// each record naming the session, by its session_id anywhere in it, never its
// place among the keys, in every other rollout written since the run's record
// ([Paths.SessionRecord]) is appended, and the result counts those under the
// run's own turns ([codexRollout.Usage]); so is a rollout's last line left
// torn without it, for the result to mark ([codexTornUsage]). A rollout that is
// another session's is passed over ([codexNamed]); one that cannot be read, or
// told, is said ([unreadRecordShell]). Its compactions go too ([codexCompactedNamed]).
func codexSpawned(paths Paths) string {
	return fmt.Sprintf(`%[1]s | while IFS= read -r sf; do crrecord "$sf" || continue; codexnamed "$sf" "$sid"; case $? in 1) continue ;; 2) crunread; continue ;; esac; { cat "$sf" || crunread; } | grep -E -e '^%[2]s.*"session_id":"'"$sid"'"' -e '^%[5]s' -e '%[3]s'; [ -z "$(tail -c 1 "$sf" 2> /dev/null)" ] || tail -n 1 "$sf" 2> /dev/null | LC_ALL=C grep -v -F -e '"session_id":"'"$sid"'"'; done | %[6]s | %[4]s`+"\n",
		codexOtherRollouts(paths), codexSpawnedRecord, unreadRecordERE,
		wrapRecordLines(`{"type":"`+codexRolloutEvent+`","line":`), codexCompactedOpens, codexCompactedNamed)
}

// codexOtherRollouts lists the rollout of every other thread written since the
// run's record, another session's among them ([codexNamed]).
func codexOtherRollouts(paths Paths) string {
	return fmt.Sprintf(`[ -z "$sid" ] || [ ! -e %[2]s ] || find -H %[1]s -name 'rollout-*.jsonl' ! -name "rollout-*-$sid.jsonl" -newer %[2]s 2> /dev/null | LC_ALL=C sort`,
		shellword.Quote(paths.CodexSessions()), shellword.Quote(paths.SessionRecord()))
}

// codexSpawnedRollouts lists the rollouts of the run's sub-agents that can be
// read, no other session's; [codexSpawned] says each it cannot tell.
func codexSpawnedRollouts(paths Paths) string {
	return codexOtherRollouts(paths) + ` | while IFS= read -r sf; do ! crplain "$sf" || ! codexnamed "$sf" "$sid" || printf '%s\n' "$sf"; done`
}

// codexSpawnedWebEvent is the type of the line the script writes where a sub-agent of the run
// searched the web: the stream has an item for each search of the run's own, and none for one
// of theirs (measured, 0.180.0).
const codexSpawnedWebEvent = "crewlet.spawned_web_search"

// codexSearched is what a rollout line of a web search holds: by the tool a model's provider hosts
// `web_search_call`, and by the one most of Codex's models call from their programs the item
// `web.search` (measured, 0.180.0), or `web_search_end` in a thread of its older history mode (read,
// rollout/src/policy.rs). A text that quotes one has its quotes escaped.
const codexSearched = `"type":"web_search_(call|end)"|"kind":"web[.]search"`

// codexSpawnedWeb is the part of `answered` that writes it, for the take of what the run learned
// ([memoryStore.WebMarks]).
func codexSpawnedWeb(paths Paths) string {
	return fmt.Sprintf(`if { %s | while IFS= read -r sf; do codexown "$sf" 2> /dev/null; done; } | grep -q -E -e '%s'; then printf '\n%%s\n' '{"type":"%s"}'; fi`+"\n",
		codexSpawnedRollouts(paths), codexSearched, codexSpawnedWebEvent)
}

// codexNamed defines codexnamed, whether the rollout $1 is of the session $2:
// 0 where it is, 1 where it is another's or holds no whole line yet, so no
// request, 2 where that cannot be told. TWO HOMES MAY LEAD TO ONE ~/.codex, so
// another run's rollouts, or the person's, are written beside this run's while
// it works. Codex opens every rollout with a session_meta line whose session_id
// is the root thread's, a sub-agent's too (measured on 0.171.0), and a text
// that quotes the key has its quotes escaped.
const codexNamed = `codexnamed() { cm=$(head -n 1 "$1" 2> /dev/null) || return 2
  case $cm in *'"session_id":"'"$2"'"'*) return 0 ;; *'"session_id":"'*) return 1 ;; esac
  case "$(head -n 1 "$1" 2> /dev/null; echo x)" in *'
x') return 2 ;; esac; return 1; }
`

// codexOwn defines codexown, the lines of the rollout $1 but for those a v2
// sub-agent's opens with (0.171.0, 0.180.0, measured): a copy of its caller's, that
// one's turns, calls and results among them, whose `ordinal` is below the one the
// first line says its own start at. A token_usage_record is never among them.
const codexOwn = `codexown() { awk 'NR == 1 && match($0, /"subagent_history_start_ordinal":[0-9]+/) { own = substr($0, RSTART + 33, RLENGTH - 33) + 0 }
  NR > 1 && own && match($0, /^[{]"timestamp":"[^"]*","ordinal":[0-9]+/) { at = substr($0, RSTART, RLENGTH); sub(/.*:/, "", at); if (at + 0 < own) next }
  { print }' "$1"; }
`

// codexSpawnedRecord opens a token_usage_record line, as Codex 0.171.0 writes
// one: its envelope, before the record's own keys.
const codexSpawnedRecord = `[{]"timestamp":"[^"]*","ordinal":[0-9][0-9]*,"type":"token_usage_record",`

// codexKept matches a rollout line the script appends ([codexRolloutKinds]).
var codexKept = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(codexRolloutKinds)
})

// codexPointer defines the script's `rollout`: the rollout of the thread the
// run reported, named in [Paths.CountRecord] with the lines it held as the run
// began, for the live count ([Codex.liveRecord]); false while Codex has not
// written it.
func codexPointer(paths Paths) string {
	pointer := shellword.Quote(paths.CountRecord())
	return fmt.Sprintf(`rollout() { [ -n "$tid" ] || return 1; f=$(find -H %s -type f -name "rollout-*-$tid.jsonl" 2> /dev/null | LC_ALL=C sort | head -n 1); [ -n "$f" ] || return 1; printf '%%s\n%%s\n' "$f" "$before" > %s.next && mv -f %s.next %s; }`+"\n",
		shellword.Quote(paths.CodexSessions()), pointer, pointer, pointer)
}

// CodexSpawnedRecords is where a Codex run's script names its sub-agents'
// rollouts as it finds them ([codexSpawnedPointer]): the session's id, then
// each rollout's path, each on a line of its own, written whole.
func (p Paths) CodexSpawnedRecords() string { return p.WorkDir() + "/codex-spawned-records" }

// spawnedRecordsPoll is how often a script's watcher looks for a new
// sub-agent's record (Codex's rollout, Muse Code's session.jsonl): once a
// second, so the engine's next count, 2 seconds after its last, reads one that
// started between the two.
const spawnedRecordsPoll = "1"

// codexSpawnedPointer defines the script's `spawned`: every rollout but the
// run's own written since its record was, found as `finish` finds them
// ([codexSpawned]) and left out where it is another session's ([codexNamed]),
// named in [Paths.CodexSpawnedRecords] for the live count ([Codex.threadsCount]).
func codexSpawnedPointer(paths Paths) string {
	names := shellword.Quote(paths.CodexSpawnedRecords())
	return fmt.Sprintf(`spawned() { { printf '%%s\n' "$tid"; find -H %s -type f -name 'rollout-*.jsonl' ! -name "rollout-*-$tid.jsonl" -newer %s 2> /dev/null | LC_ALL=C sort | while IFS= read -r sf; do codexnamed "$sf" "$tid"; [ $? = 1 ] || printf '%%s\n' "$sf"; done; } > %s.next && mv -f %s.next %s; }`+"\n",
		shellword.Quote(paths.CodexSessions()), shellword.Quote(paths.SessionRecord()), names, names, names)
}

// Output is where a Codex run's stream lands, which is its result: its
// stdout, `exec --json`, with the rollout lines its script adds after it
// ([codexEvents]).
func (Codex) Output(paths Paths) Output {
	return Output{Stdout: paths.Result(), Events: true, BriefOnStdin: true}
}

// routing answers [router] with the key, the access token, a workload's identity
// (any one of its five selects it over every other sign-in), where a login's
// refresh and sign-out go, and where an access token is asked whose it is or an
// agent identity's run is registered (0.180.0's login crate). A Codex run's calls
// go to its built-in provider: OPENAI_BASE_URL in its env moved no request
// (measured on 0.171.0, stand-ins at both routes: neither was reached).
func (Codex) routing() []routeVar {
	return slices.Concat(routes(roleSigns, codexKeyEnv, "CODEX_ACCESS_TOKEN", "OPENAI_FEDERATION_RULE_ID",
		"OPENAI_IDENTITY_TOKEN_FILE", "OPENAI_IDENTITY_TOKEN_SOURCE", "OPENAI_SPIFFE_AUDIENCE", "OPENAI_SPIFFE_ID"),
		routes(roleEndpoint, "CODEX_REFRESH_TOKEN_URL_OVERRIDE", "CODEX_REVOKE_TOKEN_URL_OVERRIDE",
			"CODEX_AUTHAPI_BASE_URL", "CODEX_AGENT_IDENTITY_AUTHAPI_BASE_URL"))
}

// Pins is CODEX_HOME, the box's own [Paths.CodexHome], where the run's
// configuration, login, sessions and skills are, whatever a profile sets.
func (Codex) Pins(_ context.Context, _ sandbox.RunRequest, paths Paths) []Pinned {
	return []Pinned{{Name: "CODEX_HOME", Value: paths.CodexHome()}}
}

// Events is a new decoder for one stream, read whole or followed ([Decoder]).
func (Codex) Events() Decoder { return &codexEvents{memory: codexKeepsMemory()} }

// Parse decodes a whole stream already in hand ([codexEvents]).
func (Codex) Parse(stdout []byte) sandbox.Result {
	return decodeAll(&codexEvents{memory: codexKeepsMemory()}, stdout)
}

// artifactFiles is what a Codex run leaves in its box beside the session it
// continues: its staged configurations with their tokens (config.toml is the
// home's, put back as the run ends), the socket, the thread, the helper, its
// routes and its renew config, the server's output.
func (Codex) artifactFiles(p Paths) []string {
	return append(launchedArtifacts(p), p.CodexConfig(), p.CodexConfigFresh(), p.CodexSocket(),
		p.CodexCapFired(), p.CodexHelperJoined(), p.CodexHelperLost(), p.CodexHelperEnded(), p.CodexSkillsURL(), p.CodexSkillsURLFresh(),
		p.CodexThread(), p.CodexThread()+".next", p.CodexSettled(), p.CodexSettled()+".next", p.CodexHanded(), p.CodexFollowUp(), p.CodexHeld(), p.CodexHeld()+".next", p.CodexNote(), p.CodexSpawnedRecords(), p.CodexSpawnedRecords()+".next", p.CodexNoteHelper(), p.CodexNotesURL(),
		p.CodexNotesURLFresh(), p.CodexRenew(), p.CodexRepoAgents(), p.CodexHooksOffBy(), p.CodexMemoryPin(), p.CodexStartTrusted(), p.CodexPlugins(), p.CodexLogHandedBack(),
		p.CodexServerLog(), p.CodexGuardConfig(), p.codexAskedConfig(), p.CodexGuardSaid(), p.CodexCheckoutLaunch(),
		p.CodexStartAsked(), p.CodexStartLeased(), p.CodexStartDocs(),
		// Where the last run began is the next run's to write once it knows its
		// thread: until then a take of a continued session reads none, never
		// the earlier run's start ([codexRunFrom]).
		p.CodexRunStart(), p.CodexRunStart()+".next",
		p.CodexMemories(), p.CodexMemoryTurns(), p.CodexMemoryTurns()+".said")
}

// artifactDirs is the directory a Codex run's launch leaves in its box. Never
// its skills': they sit in CODEX_HOME's own skill root beside the home's, and
// the run gives up its own as it ends ([releaseRunSkills]).
func (Codex) artifactDirs(p Paths) []string { return []string{p.CodexPoint()} }
