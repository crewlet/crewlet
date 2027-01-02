package executor

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

func init() { Register(OpenCode{}) }

// OpenCodeName is this runner's config name.
const OpenCodeName = "opencode"

// transcriptDetailLimit caps one transcript line's echoed text: the grammar's
// own preview bound.
const transcriptDetailLimit = activityline.DetailLimit

// openCodeUsageEvent is the type of the one line the run's script adds to the
// event stream once the run has ended: its session's id and its server's
// sessions, newest first, each with its totals ([openCodeRunUsage]). A
// session's totals are its own steps alone, never a subagent's, whose steps
// are a child session's of their own (measured on 2.3.2: 3,008 input tokens,
// its three requests', beside a child's,
// testdata/opencode/2.3.2/holdings/child-session.json.gz), so the run is
// charged its session and every one under it. OpenCode never prints this
// type, so nothing it emits is read as it.
const openCodeUsageEvent = "crewlet.usage"

// openCodeTreeSessions is the most sessions that line lists, newest first. A
// THOUSAND: about 450 bytes an entry on 2.3.2, so near half a MiB, one call
// inside [openCodeCallWait]. A run whose server fills the list, from this run
// or from a home that outlives its turns, is charged what was listed and
// marked cut, in its transcript too, rather than charged short in silence.
const openCodeTreeSessions = 1000

// openCodeUsageBefore is the type of the line a run that CONTINUES a session
// adds before its `opencode run`: the session's own report (`session.get`),
// asked for before the run takes it up. OpenCode reports the session's
// lifetime totals, an import's restored ones included, so a continued run's
// own spend is the totals after less the report before. The session alone: one
// the run takes up holds no child session, children never imported nor kept
// ([openCodeSessionGate], [openCodeRenew]), so every one under it after is the
// run's. Never printed by OpenCode, as [openCodeUsageEvent].
const openCodeUsageBefore = "crewlet.usage_before"

// openCodeUsageBeforeUnread is the type of the line a run that continues a
// session adds where the report before it could not be read: the run's own
// spend is then unknown ([openCodeEvents.spendGap]).
const openCodeUsageBeforeUnread = "crewlet.usage_before_unread"

// openCodeNothingHeld is what a run's script says, before the session, where the
// one the run continues holds no message ([openCodeRunStart]): OpenCode would
// answer in it as if it remembered. Only an answer of none that names no next page
// (2.3.2 and 2.6.6 name none), never a call that failed, read off its first bytes,
// since a message can run to tens of mebibytes.
const openCodeNothingHeld = "crewlet: OpenCode holds no message of the session this run continues: "

// openCodeBeganEvent is the type of the line a run's script writes just before
// its client starts, so a job killed outright with nothing said after it is told
// from one that never started ([openCodeEvents.spendGap]).
const openCodeBeganEvent = "crewlet.began"

// openCodeContextEvent is the type of the lines a run's script adds once its
// session is exported: each a page of the session's message list as its server
// answered it, or a marker that a page was past what the pages may put into
// the stream ([openCodeContext]). Never printed by OpenCode, as
// [openCodeUsageEvent].
const openCodeContextEvent = "crewlet.context"

// openCodeContextPages is the most pages, one assistant message each, a run's
// script asks for to measure its session's newest request ([openCodeContext]).
// A page past the first is asked only where the one before held a failed
// message. A job that ended by itself ends on a step's error at most once, but
// one that made no request pages back into the session it took up, which an
// end request may have left with two interrupted steps: the real exports
// (testdata/opencode/2.3.2/export.json) hold the measuring step
// fourth newest, behind two interrupted and one refused. SIX holds that and
// two failures more. Past it, the job's record keeps the measure carried along
// its copy's lineage.
const openCodeContextPages = 6

// openCodeContextBytes is the most the measure's pages may put into the event
// stream in all ([openCodeContext]), which the read collecting the job carries
// back within the poll's share of its budget ([sandbox.BoxReadBudget]).
//
// ONE MEBIBYTE: OpenCode cuts a tool's text output at 50 KiB, so a step's
// message holds about twenty, while a step that read an image carries it as a
// data URI of up to about 27 MiB, which no page should carry. Past it, a
// marker says the page's size and no page follows, never a page cut short.
// Each line stays far under the stream's line bound ([maxLineBytes]).
const openCodeContextBytes = 1 << 20

// openCodeListenWait bounds the wait for the run's private server to say where
// it listens: 0.4 to 0.5 s on 2.3.2 (six starts, a 2-core container), so
// sixty is room for a contended box, short of holding a seat for a server
// that is never coming up.
const openCodeListenWait = 60 * time.Second

// openCodeClock is the command a run's script reads the time from, in whole
// seconds, to bound its waits for its servers ([sinceShell]).
const openCodeClock = "date +%s"

// sinceShell defines `crewlet_since VAR`: ce, the seconds the clock has moved
// on since it printed the reading VAR holds, read off the two readings' last
// six digits, so a shell of 32-bit integers (mksh), which wraps the clock
// itself from 2038-01-19, meets no number past 2·10⁶. Exact for every wait it
// bounds, each far below 10⁶ seconds. 0 where either reading is empty or no
// number; and past [sinceMostSeconds], a step of the clock, which also sets
// VAR to the reading now, so the wait starts again from it. Named, not
// handed, so it can restart the wait; called in the script's own shell.
func sinceShell(clock string) string {
	return `crewlet_since() { ca=$(` + clock + `); eval "cb=\${$1}"; case $ca:$cb in :*|*:|*[!0-9:]*) ce=0;; *) ` +
		`cn=000000$ca cb=000000$cb; cn=${cn#"${cn%??????}"} cb=${cb#"${cb%??????}"}; ` +
		`case ${#cn}${#cb} in 66) ce=$(( (1$cn - 1$cb + 1000000) % 1000000 )); ` +
		`[ "$ce" -le ` + strconv.Itoa(sinceMostSeconds) + ` ] || { ce=0; eval "$1=\$ca"; };; *) ce=0;; esac;; esac; }` +
		"\n"
}

// sinceMostSeconds is the most crewlet_since reads as time gone by: a day,
// past every wait a box script bounds with it, a minute at most
// ([openCodeRunTimes], [codexRunTimes]). Past it the clock stepped between
// the readings, back (nearly 10⁶ off the six digits) or forward by more than
// a day, and neither is time the wait spent: it reads 0 and the wait starts
// again from the reading now, so either step costs one wait at most.
const sinceMostSeconds = 24 * 60 * 60

// openCodeMCPWait is the least the run waits for its declared MCP servers to
// connect before the brief is sent, their own limits where longer
// ([startsWait]). A server has thirty seconds to connect and thirty to list its tools
// ([openCodeServerStart]), and they connect concurrently, so one still pending past both
// is stuck: the run starts without it, as OpenCode would, and says so on stderr, or ends
// where it is the engine's own ([openCodeOwnServer]).
const openCodeMCPWait = 60 * time.Second

// openCodeServerStart is how long OpenCode gives a server the engine sets no start limit
// for ([sandbox.MCPServer.StartTimeout]) to connect, and again to list its tools:
// OpenCode's own default for both (2.3.2, 2.7.0).
const openCodeServerStart = 30 * time.Second

// openCodeCallWait bounds one call a run's script makes to its own server
// whose answer is small: the readiness `mcp.list`, `session.get`, the usage's
// `session.list` (half a MiB at most, [openCodeTreeSessions]), the leftover
// steers' inbox list and cancels, the end's `session.interrupt`,
// the login's export and import, and the stored logins' list and removal. Past
// it the call is ended and the script goes on as where the server is gone, or,
// before the client, ends the run ([openCodeBounded], [openCodeForgetLogins]).
//
// TEN SECONDS, about three times the slowest such call measured on 2.3.2: a
// readiness `mcp.list` answers in 0.4 s, 3.5 s where the server's OTLP endpoint
// refuses connections (2 cores; other kinds untested). Past it a call costs
// what a gone server does; OpenCode's own client never gives up.
const openCodeCallWait = 10 * time.Second

// openCodeSessionCallWait bounds one call a run's script makes to its own
// server whose answer holds the session or one message of it, the export
// ([openCodeCapture]) and a page of the message list ([openCodeContext]):
// bounded in count, not bytes, since a message carries a file a tool read as a
// data URI.
//
// THIRTY SECONDS, about five times the slowest measured: 6.4 s to export a 256
// MiB session (the most a kept session's export holds unpacked, the scrub's
// plaintext bound, [scrubPlainMax]) on a busy 2-core box, an earlier
// OpenCode 2 release. Past it only the wait is lost: an export it ended is packed on demand
// once the job is over ([OpenCode.Pack]), and a page it ended leaves the
// figure carried along the copy's lineage.
const openCodeSessionCallWait = 30 * time.Second

// openCodeLoginSync is how often a run given a login exports it over the box's
// copy while it works ([OpenCode.Script]).
//
// THE INTERVAL IS THE LOSS WINDOW: a refreshed login lives only in OpenCode's
// database until exported, and every production teardown of a run in flight
// kills it outright ([sandbox.Local.Kill], `docker rm -f`). An OAuth token
// lives an hour or more, so thirty seconds leaves under one refresh in a
// hundred in the window, at one export per interval (0.14 s on an earlier
// OpenCode 2 release, under half a percent of a core); ten seconds would triple that for a
// window a mid-run kill already makes rare.
const openCodeLoginSync = 30 * time.Second

// OpenCode drives OpenCode 2 headless (`@opencode/cli`); the script refuses
// 1.x, which cannot run it, by name. The seat's model is a custom provider
// with an explicit base URL and model id: OpenCode otherwise resolves
// "<provider>/<model>" against a catalogue and the vendor's endpoint, failing
// a gateway's unlisted model or silently hitting the wrong host.
//
// A PERSON'S NOTES REACH THE RUN AT ITS NEXT STEP: the run's plugin
// (opencode_steer.js, [OpenCode.WriteConfig]) polls the bridge's notes route
// ([sandbox.SteerWiring.URL]) and admits each as a steer with `resume: false`,
// handed the model after the step in flight; one after the session settled
// starts nothing. A policy denying the plugin (`integration.use`) leaves a run
// that never asked, which the collection says (steer_reader_never_ran).
type OpenCode struct{}

var _ Harness = OpenCode{}

// NewOpenCode returns the runner.
func NewOpenCode() *Runner { return New(OpenCode{}) }

// Name is the harness's key in the runner registry.
func (OpenCode) Name() string { return OpenCodeName }

// MCPCallCeiling is none: `timeout.execution` carries the bridge's own bound
// ([openCodeMCP]), and a 1040-second call under a 1050-second one was answered
// whole (measured on 2.3.2).
func (OpenCode) MCPCallCeiling() time.Duration { return 0 }

// NamesTool is `<server>_<tool>`, each cleaned by [openCodeToolPrefix] (measured on
// 2.3.2).
func (OpenCode) NamesTool(name, server, tool string) bool {
	return name == openCodeToolPrefix(server)+"_"+openCodeToolPrefix(tool)
}

// ResidentPeak is measured on 2.3.2 (residentpeak.go), its run's own server
// and client together, the session padded in its database: MiB at one turn,
// then resuming 16, 64, 128 and 256 MiB of session.
func (OpenCode) ResidentPeak() ResidentPeak {
	return measuredPeak("2.3.2", 626, 688, 996, 1529, 2232)
}

// resumesOnLaunchRoute: measured on 2.3.2 ([launchRouted]): created on a
// provider whose baseURL was stub A, `run --session` with it at stub B, with
// another provider id at B, and with both configured and `--model` naming B's;
// each resumed request (25187 bytes, the first run's prompt in it) reached B.
func (OpenCode) resumesOnLaunchRoute() bool { return true }

// Resumes says OpenCode continues a session it reported: naming a session its
// database holds is the whole of continuing it ([OpenCode.Session],
// [openCodeSessionGate]).
func (OpenCode) Resumes() bool { return true }

// NoteInstruction is the standing instruction about notes an OpenCode run is
// given: it takes a person's notes between its steps, through the plugin its
// configuration loads — see [OpenCode].
func (OpenCode) NoteInstruction() string { return OpenCodeSteerInstruction }

// Script is the run: a short shell script ([openCodeScript]), since OpenCode
// 2 is driven through a server of the run's own. `opencode run` alone either
// attaches to the host's shared background service, holding the credentials of
// whichever run started it, or (`--standalone`) sends the brief before the MCP
// servers connect, and 2.0 fixes a step's tools as it starts, so the first
// step lacked the seat's bridged tools. So the script starts `opencode serve`
// on a loopback port of its own, waits for every declared MCP server to leave
// `pending`, runs the brief against it and stops it. Between them: the session
// settled ([openCodeSessionGate]), the login kept ([openCodeLoginSync]),
// leftover steers cancelled ([openCodeLeftoverSteers]), the session exported
// ([openCodeCapture]) and measured ([openCodeContext]), every call bounded
// ([openCodeBounded]), an end on request honoured (end.go).
func (OpenCode) Script(req sandbox.RunRequest, session Session, paths Paths, _ string) string {
	times := openCodeRunTimes()
	times.mcp = max(times.mcp, startsWait(req.MCPServers))
	return openCodeScript(req, session, paths, times)
}

// openCodeRunTimes is the waits every run's script runs at ([openCodeTimes]).
func openCodeRunTimes() openCodeTimes {
	return openCodeTimes{
		listen: openCodeListenWait, mcp: openCodeMCPWait, sync: openCodeLoginSync, stop: sandbox.JobStopGrace,
		call: openCodeCallWait, sessionCall: openCodeSessionCallWait,
		clock: openCodeClock,
	}
}

// openCodeTimes is how long a run's script waits for its server to listen, its
// MCP servers to connect and each kind of call, how often it exports a login,
// the grace it gives a process of its own to go, and the clock it reads them
// on: a value rather than the constants inline ([openCodeRunTimes]), so a case
// about a wait runs it at a length it can tell apart, and decides when a bound
// runs out rather than racing the wall clock.
type openCodeTimes struct {
	listen, mcp, sync, stop time.Duration
	call, sessionCall       time.Duration
	clock                   string
}

// secs is a wait as the script reads one: whole seconds, never under one, since
// the script's clock reads whole seconds ([openCodeClock]) and a bound of zero
// would end every call as it starts.
func secs(d time.Duration) int { return max(1, int(d/time.Second)) }

// newOpenCodeSession mints the id a run's session is created under: 32
// lowercase hex characters from crypto/rand, which [OpenCode.Session] prefixes
// with the `ses_` 2.0 requires. Random rather than derived from the run,
// because OpenCode CONTINUES a session it already holds, and a reused box
// holds the last run's.
func newOpenCodeSession() string {
	var raw [16]byte
	// crypto/rand.Read does not fail on the platforms this builds for: it
	// crashes the process rather than return an error since Go 1.24.
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

// Session is the session an OpenCode run works in ([Harness.Session]), each id
// `ses_` and a minted [newOpenCodeSession]: the one it continues
// ([sandbox.RunRequest.Resume]), or a new one, plus, for a continued run, the
// new one it starts instead where its box holds that one neither way. `run
// --session` on an id OpenCode does not hold CREATES it, so a run never names
// an id it was not handed or minted.
func (OpenCode) Session(req sandbox.RunRequest) Session {
	if req.Resume != "" {
		return Session{ID: "ses_" + strings.TrimPrefix(req.Resume, "ses_"), Continues: true,
			Fresh:    "ses_" + newOpenCodeSession(),
			Replaces: req.Carried != nil && req.Carried.Replace}
	}
	return Session{ID: "ses_" + newOpenCodeSession()}
}

// openCodeRelease is the OpenCode release this runner is written for, its
// profile's executor floor ([runnerFloor]): a box on an older one is refused at
// the run's start, naming its release ([openCodeScript]); a newer one runs; and
// it is the oldest whose sessions are continued ([OpenCode.releases]).
func openCodeRelease() string { return runnerFloor(OpenCodeName) }

// openCodeArchiveFormat is the layout an OpenCode run packs its session in: the
// document `opencode session export` prints — the session and its settled
// messages — gzipped, which `opencode session import` reads back
// ([openCodeScript]). A change to what is packed is a new format, which a box
// of this build refuses rather than reads.
const openCodeArchiveFormat = 1

// ArchiveFormat is the layout an OpenCode run packs its session in
// ([carrier]).
func (OpenCode) ArchiveFormat() int { return openCodeArchiveFormat }

// VersionCommand prints a box's OpenCode release ([carrier]).
func (OpenCode) VersionCommand() string { return "opencode --version" }

// Pack exports session now ([carrier]), as a run's script does once its run
// ends ([openCodeCapture]), but through a private server (`--standalone`),
// since the run's server, whose address and password only its script held, may
// be gone: into staged, its own staging directory, and over dest
// ([Paths.SessionPackHeld]), its digest kept ([openCodePackNow]). Never held to
// a room, as a save is: a refused final pack would lose the job's newest state
// on an estimate that counts every session in the box.
func (OpenCode) Pack(paths Paths, session, staged, dest string, _ bool) string {
	// Whether the job may still work (the ignored flag) changes nothing: the
	// export holds only settled messages either way.
	return openCodePackNow(paths, session, staged, dest, false)
}

// PackSave packs a save of rec's session beside its running server ([saver]),
// by the pack on demand's own export ([openCodePackNow]), into staged and over
// dest, waiting where its box lacks the room the export takes
// ([openCodeSaveRoom]). A record naming no release this build reads
// ([openCodeReads]) is refused before any script runs (the package doc's "An
// OpenCode session saved beside its running server").
func (OpenCode) PackSave(paths Paths, rec sessionRecord, staged, dest string) (string, error) {
	if release := releaseOf(rec.release); !openCodeReads(release) {
		return "", fmt.Errorf("executor: OpenCode %q is no release this build reads, %s or newer, so its session "+
			"is not saved as it works", release, openCodeRelease())
	}
	return openCodePackNow(paths, rec.id, staged, dest, true), nil
}

// openCodePackNow is ONE PACK ON DEMAND, [OpenCode.Pack]'s and
// [OpenCode.PackSave]'s: the pins every standalone call takes
// ([openCodeStandalonePins]), the room where room (a save's alone,
// [openCodeSaveRoom]), the probe, and [openCodePack]'s bounded export through
// a private server, beside a server that may still be writing (the package
// doc's "An OpenCode session saved beside its running server").
//
// It ends [packNothing] ONLY ON OPENCODE'S OWN ANSWER that it holds no such
// session ([openCodeNotHeld]), [packNoRoom] where a save's box lacks the room,
// and [packFailed] wherever else no archive was made ([Runner.PackCapture]): a
// probe that could not say is no "no session".
func openCodePackNow(paths Paths, session, staged, dest string, room bool) string {
	// A probe read as "no session" recorded a session the box held as none,
	// and the turn's end named an older capture as its last.
	q := shellword.Quote
	var b strings.Builder
	b.WriteString("sid=" + q(session) + " packed=\n" + openCodeStandalonePins + openCodeQuiet() + openCodeRunData(paths))
	if room {
		// THE ROOM BEFORE ANY OPENCODE PROCESS, the probe's included: the
		// probe is a standalone OpenCode too. No database yet is no session
		// yet, which the probe says; one it holds all the same is in a
		// database the room never read, which the export is not run on.
		b.WriteString(sandbox.MemoryDomainScript + "\n" + openCodeSaveRoom + "\n")
		fmt.Fprintf(&b, `db="`+openCodeDB+`" bounded=`+"\n"+
			`if [ -f "$db" ]; then crewlet_memory 2> /dev/null | crewlet_save_fits "$(crewlet_size "$db")" "$(crewlet_size "$db-wal")" || exit %d; bounded=1; fi`+"\n",
			packNoRoom)
	}
	b.WriteString(`if probe=$(opencode api --standalone session.get --param sessionID="$sid" < /dev/null 2>&1); then held=$probe; else held=; fi` + "\n")
	fmt.Fprintf(&b, `case "$held" in *%s*) ;; *) case "$probe" in %s) exit %d;; esac; `+
		`printf '%%s\n' "${probe:-OpenCode answered nothing about the session}" >&2; exit %d;; esac`+"\n",
		shellword.Quote(`"id":"`+session+`"`), openCodeNotHeld, packNothing, packFailed)
	if room {
		fmt.Fprintf(&b, `[ -n "$bounded" ] || { echo "crewlet: OpenCode's database is not at $db, so the memory its export takes cannot be bounded" >&2; exit %d; }`+"\n",
			packFailed)
	}
	b.WriteString(openCodePack(paths, staged, dest, "--standalone", "", true))
	fmt.Fprintf(&b, "[ -n \"$packed\" ] || exit %d\n", packFailed)
	return b.String()
}

// openCodeStandalonePins is what every standalone call of a pack on demand runs
// under: the models fetch and the updater off, so a save, which every running
// job takes every interval, reaches nothing off the box (2.3.2 refreshes its
// models.dev catalogue where the fetch is not switched off, seen in a run's
// events). No proxy pin: a proxy that never answers held up no 2.3.2
// standalone export (measured).
const openCodeStandalonePins = `export OPENCODE_DISABLE_MODELS_FETCH=1 OPENCODE_DISABLE_AUTOUPDATE=1` + "\n"

// openCodeSaveNeedFactor and openCodeSaveNeedBase are the memory an OpenCode
// save's export is held to need: the factor times its database's bytes and
// its WAL's, plus the base. Twelve and 128 MiB hold every point measured on
// 2.3.2 with a fifth's room for a shape not measured at the bound: the
// steepest a slope of 8.6, the highest intercept 125 MiB, a character past
// Latin-1 in every string (16 MiB peaked at 253 MiB, held to 328; 66 MiB at
// 693, held to 917); an all-ASCII session, 3.4 to 4.7, is over-counted. The
// package doc has the measurements.
const (
	openCodeSaveNeedFactor = 12
	openCodeSaveNeedBase   = 128 << 20
)

// openCodeSaveRoom is [saveRoom] at an OpenCode save's need.
var openCodeSaveRoom = saveRoom("export", openCodeSaveNeedFactor, openCodeSaveNeedBase)

// saveRoom defines crewlet_size (a file's bytes, 0 where it is none),
// crewlet_save_room, which prints the room a save's pack may take off
// crewlet_memory's lines on its input ([sandbox.MemoryDomainScript]): the
// domain's limit less what its kernel cannot reclaim, capped by the machine's
// MemAvailable, else MemAvailable alone, else nothing; and crewlet_save_fits
// FILE [WAL], which fails, saying both figures, where the need, factor times
// their bytes plus base, exceeds a room read: in awk, whose numbers hold every
// byte count a box has, where a shell's may be 32 bits (mksh). AN UNREAD ROOM
// REFUSES NOTHING: the node's one pack slot still serializes such a pack where
// its box shares the node's memory.
func saveRoom(what string, factor, base int) string {
	return `crewlet_size() { if [ -f "$1" ]; then ls -Lln "$1" | awk '{print $5}'; else echo 0; fi; }
crewlet_save_room() {
awk -F= '$1=="limit"{l=$2} $1=="held"{h=$2} $1=="avail_kb"{a=$2}
END{n=""; if (l ~ /^[0-9]+$/ && h ~ /^-?[0-9]+$/) n=l-h; if (a ~ /^[0-9]+$/) {v=a*1024; if (n=="" || v<n) n=v}; if (n!="") {if (n<0) n=0; printf "%.0f\n", n}}'
}
crewlet_save_fits() {
room=$(crewlet_save_room); need=$(awk -v d="${1:-0}" -v w="${2:-0}" 'BEGIN{printf "%.0f\n", ` + strconv.Itoa(factor) + ` * (d + w) + ` + strconv.Itoa(base) + `}')
[ -z "$room" ] || awk -v n="$need" -v r="$room" 'BEGIN{exit !(n + 0 <= r + 0)}' || { echo "crewlet: the save's ` + what + ` needs about $need bytes of memory, and its box has $room" >&2; return 1; }
}`
}

// openCodeNotHeld matches OpenCode's answer to `session.get` on an id its
// database does not hold: its NotFoundError, printed as "Session not found:
// <id>", the one answer that says the box holds no such session.
const openCodeNotHeld = `*'Session not found'*|*NotFoundError*`

// layout is an OpenCode archive's: one gzipped JSON document
// ([openCodeArchiveFormat]).
func (OpenCode) layout() archiveLayout { return archiveDocument }

// charges is true of the export, the one document its meter counts whole
// ([carrier.charges]).
func (OpenCode) charges(string, string) bool { return true }

// releases is which releases of OpenCode continue a session ([releaseRule]).
func (OpenCode) releases() releaseRule {
	return releaseRule{harness: "OpenCode", floor: openCodeRelease()}
}

// Continues is the rule of [OpenCode.releases] on a session carried to box ([carrier]).
func (o OpenCode) Continues(box, writer string) (bool, string) {
	return o.releases().continues(box, writer)
}

// ContinuesWriter is [OpenCode.Continues] judged of the writer alone ([carrier]).
func (o OpenCode) ContinuesWriter(writer string) (bool, string) { return o.releases().writer(writer) }

// openCodeOlderCheck is the script's refusal of a box whose OpenCode 2 is
// older than [openCodeRelease], its release read off `$v` as [releaseOf]
// reads one ([bareReleaseShell]: a pre-release reads as none, and is let
// run), each number compared as a number, one of ten digits or more, which
// mksh's integers would wrap, as newer.
func openCodeOlderCheck() string {
	var maj, mnr, pat int
	if _, err := fmt.Sscanf(openCodeRelease(), "%d.%d.%d", &maj, &mnr, &pat); err != nil {
		panic("executor: the opencode profile's floor is no release: " + openCodeRelease())
	}
	return bareReleaseShell("r") + fmt.Sprintf(`older() { o=$IFS; IFS=.; set -- $1; IFS=$o; `+
		`[ ${#1} -le 9 ] && [ ${#2} -le 9 ] && [ ${#3} -le 9 ] || return 1; `+
		`[ "$1" -lt %[1]d ] && return 0; [ "$1" -gt %[1]d ] && return 1; `+
		`[ "$2" -lt %[2]d ] && return 0; [ "$2" -gt %[2]d ] && return 1; `+
		`[ "$3" -lt %[3]d ]; }; `+
		`if [ -n "$r" ] && older "$r"; then echo "crewlet: this box runs OpenCode $r; the opencode runner `+
		`supports OpenCode %[4]s or newer — install one in the box image" >&2; exit 1; fi`,
		maj, mnr, pat, openCodeRelease())
}

// openCodeScript is the run's script for one session ([OpenCode.Script]).
// Every command but the run reads /dev/null, not the brief on stdin, and
// writes only to a file, a command substitution or /dev/null: stdout is the
// event stream.
//
// AN ANSWER GOES THROUGH A FILE WHERE THE FILE DOES WORK: a bounded call's
// ([openCodeAnswerFile]), the export, measured or bounded ([openCodePack]),
// and the message list's pages, each measured before it is printed
// ([openCodeContext]). An unbounded call's answer is read through `$(…)`.
func openCodeScript(req sandbox.RunRequest, session Session, paths Paths, times openCodeTimes) string {
	doc := shellword.Quote(paths.CredentialDocument())
	next := shellword.Quote(paths.CredentialDocument() + ".next")
	loop := shellword.Quote(paths.CredentialDocument() + ".sync")
	srv := shellword.Quote(paths.OpenCodeServer())
	vrr := shellword.Quote(paths.OpenCodeVersionRead())
	ans := openCodeAnswerFile(paths)
	cfg := shellword.Quote(paths.OpenCodeConfig())

	// The brief goes on stdin ([Output.BriefOnStdin]), since OpenCode
	// re-quotes an argv prompt; the session is named ([OpenCode.Session]) so
	// the usage report is this run's; a title stops 2.0 making a second billed
	// call to write one.
	run := []string{"opencode", "run", "--server", `"$url"`, "--format", "json",
		"--title", "crewlet", "--session", `"$sid"`}
	// THE ENTRY'S MODEL AS WRITTEN, as every run on the host on the same
	// providers.llm entry hands `--model`: OpenCode splits it at its first
	// slash into provider and model, signed in by that provider's login or
	// key. A launch passes over every other harness's entry. THE EFFORT RIDES
	// THE MODEL as its variant, `provider/model#variant`: OpenCode 2 has no
	// flag for it.
	if req.Model != "" {
		model := req.Model
		if req.Effort != "" {
			model += "#" + req.Effort
		}
		run = append(run, "--model", shellword.Quote(model))
	}

	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }

	// THE END PROTOCOL BEFORE ANYTHING ELSE (end.go). The run's own end of its
	// harness interrupts the session through its server first, which settles
	// the step in flight so the export holds it, then ends the client within
	// the grace. Ended alone, the client leaves the server working the step,
	// its tool call running to the end (measured on 2.3.2; the API names it
	// `session.interrupt`, not `session.abort`). On
	// 2.3.2 the interrupted client is gone within 0.2 s of its SIGTERM
	// (measured), so the end is recorded as asked. The interrupt is
	// BOUNDED ([openCodeBounded]), never by the request it serves: a server that never answers leaves the step
	// unsettled, as a gone one does, and no end waits on the server.
	b.WriteString(endPrologue(paths, times.stop))
	b.WriteString(endHarness(fmt.Sprintf(`[ -z "$url" ] || bounded interrupt %d - opencode api --server "$url" session.interrupt --param sessionID="$sid" > /dev/null 2>&1`,
		secs(times.call))))

	b.WriteString(openCodeSettleData(paths))

	// ABSENT AND FAILING ARE TWO ANSWERS: an opencode that is installed but
	// cannot start is not told to install, and the words it failed with are
	// kept, since that stderr is the transcript when nothing else was written.
	line(`command -v opencode > /dev/null || { echo 'crewlet: no opencode on the box PATH' >&2; exit 127; }`)
	// 1.x prints a bare version, 2.x `opencode v2.…`.
	line(`v=$(opencode --version < /dev/null 2> %s) || { st=$?; echo "crewlet: opencode is on the box PATH, but opencode --version failed with exit $st:" >&2; cat %s >&2; rm -f %s; exit 1; }`,
		vrr, vrr, vrr)
	line(`rm -f %s`, vrr)
	line(`case "$v" in [0-9]*) echo "crewlet: this box runs OpenCode $v; the opencode runner drives OpenCode 2 (the @opencode/cli package) — install it in the box image" >&2; exit 1;; esac`)
	// AN OLDER 2.x IS REFUSED BY NAME ([openCodeRelease]); a newer runs, and
	// one whose release does not read (a pre-release among them) is let run,
	// as a release the engine cannot read is taken for a current one.
	line(`%s`, openCodeOlderCheck())
	// THE SERVER'S PASSWORD IS ITS OWN: `opencode serve` given
	// OPENCODE_PASSWORD or OPENCODE_SERVER_PASSWORD prints none, and the
	// listen wait would run out. So both are unset, the wait asks for the
	// password line too, and the run's clients are handed it as
	// OPENCODE_PASSWORD, which a client reads first; the server is
	// started without it, so nothing the agent runs inherits it.
	line(`unset OPENCODE_PASSWORD OPENCODE_SERVER_PASSWORD`)
	b.WriteString(openCodeQuiet())
	// THE RUN'S CONFIGURATION, refused where there is none: the server would
	// otherwise run on the image's and checkout's documents, without the run's
	// posture or servers. A shell variable, never exported: it is handed to
	// the server alone.
	line(`config=$(cat %s) && [ -n "$config" ] || { echo 'crewlet: the run has no OpenCode configuration at '%s >&2; exit 1; }`,
		cfg, cfg)
	line(`imported= spid= xpid= xout=%s url=`, loop)
	b.WriteString(openCodeStops(paths))
	b.WriteString(openCodeServerGone)
	// SAID WHEREVER A CALL TO IT FAILS, or what is said is the call's guess: an MCP
	// server still connecting, a document that takes the bridge's place.
	line(`serverended() { servergone || return 1; echo "crewlet: this box's OpenCode ended before its run did (exit $sx); a plugin of the box's can end it" >&2; }`)
	b.WriteString(openCodeBounded(paths, times))
	b.WriteString(openCodeCursor())
	// holds: the file is a whole, non-empty JSON array. A database that
	// dropped a credential it could not refresh exports `[]`, which
	// must never replace the box's login: the teardown would write it back
	// over the shared one.
	line(`holds() { t=$(tr -d '[:space:]' < "$1") || return 1; case "$t" in '['*']') [ "$t" != '[]' ];; *) return 1;; esac; }`)
	// keep TAG FILE FLAGS...: one export into FILE, moved over the document
	// only where it holds a login and differs from it, bounded as TAG
	// ([openCodeBounded]). The three exports (the loop's, the last, a
	// signal's) each write their own FILE and never overlap: the loop is
	// stopped and waited for before either other starts, so no older export
	// lands last.
	line(`keep() { kt=$1 f=$2; shift 2; if bounded "$kt" %d - opencode auth export "$@" > "$f" 2> /dev/null && holds "$f" && [ "$(cat "$f")" != "$(cat %s)" ]; then mv -f "$f" %s; else rm -f "$f"; fi; }`,
		secs(times.call), doc, doc)
	// quit: a teardown signal's end, never an end request's: the end request
	// ignored, a call in flight ended and reaped (unbound), the run's client
	// ended (it runs in the background, so the group's signal did not stop the
	// script's wait on it), the loop stopped, the login exported once more,
	// the server stopped. The EXIT trap is cleared too, since quit did all it
	// would: left set, `exit` ran its stops again over stopped processes.
	// THE CHECKOUTS' END ([openCodeCheckoutsEnd]) once the server has stopped,
	// on every end: a teardown's signal, an exit before the run, and its own.
	line(`ocput() { %s; }`, openCodeCheckoutsEnd(paths))
	line(`quit() { trap '' USR1; trap - EXIT TERM INT HUP; unbound; end "$harness"; harness=; unsync; [ -z "$imported" ] || keep quit %s --standalone; stop; ocput; exit "$1"; }`, next)
	line(`trap 'unsync; stop; ocput' EXIT`)
	line(`trap 'quit 143' TERM; trap 'quit 130' INT; trap 'quit 129' HUP`)
	b.WriteString(openCodeSessionGate(session, paths, req.FreshWiring != nil))
	// THE RECORD, before the server and the run, so a run killed or ended
	// before it reported anything still says which session it took up and why
	// it began again. The release last, as the harness printed it
	// ([parseSessionRecord]).
	line(`printf 'id %%s\ncontinued %%s\nwhy %%s\nrelease %%s\n' "$sid" "$k" "$w" "$v" > %s`,
		shellword.Quote(paths.SessionRecord()))
	// A REQUEST BEFORE THE SERVER LISTENS starts no server and no run: the job
	// is recorded as ended before its harness started, and the EXIT trap stops
	// the server. A session the box holds is packed by the read that asked
	// ([OpenCode.Pack]).
	b.WriteString(endBefore(paths))
	// THE CHECKOUTS IN THE WORKSPACE ([OpenCode.checkoutHome]), before
	// the server that reads their sections and skills starts.
	b.WriteString(openCodeCheckoutsGate(paths))

	// ON THE SERVER ALONE: it runs the session, so only it reads the run's
	// configuration, as OPENCODE_CONFIG_CONTENT, which OpenCode ranks above a
	// repository's opencode.json and .opencode/, and the run's session, which
	// its notes plugin admits notes to and its checkouts plugin hands
	// checkouts in. The client and the `api` calls, the login's import among
	// them, are answered by it.
	line(`OPENCODE_FLAGS="$crflags" OPENCODE_CONFIG_CONTENT="$config" CREWLET_RUN_SESSION="$sid" opencode serve --hostname 127.0.0.1 --port 0 < /dev/null > %s 2>&1 &`,
		srv)
	line(`spid=$!`)
	line(`wfrom=$(%s)`, times.clock)
	line(`until %s; do`, openCodeListens(srv))
	line(`  [ -z "$endasked" ] || endbefore`)
	line(`  if ! kill -0 "$spid" 2> /dev/null; then echo 'crewlet: opencode serve exited before it listened:' >&2; cat %s >&2; exit 1; fi`, srv)
	line(`  crewlet_since wfrom; if [ "$ce" -ge %d ]; then`, int(times.listen.Seconds()))
	line(`    if grep -q '^server listening on ' %s 2> /dev/null; then echo 'crewlet: opencode serve listened but printed no server password within %s' >&2; else echo 'crewlet: opencode serve did not say where it listens within %s' >&2; fi`,
		srv, times.listen, times.listen)
	line(`    exit 1`)
	line(`  fi`)
	line(`  sleep 0.2`)
	line(`done`)
	line(`%s`, openCodeAddress(srv))
	line(`rm -f %s`, srv)
	// THE LOGIN, where the box was given one ([Paths.CredentialDocument]):
	// imported through the run's own server, once every login its database
	// held is removed ([openCodeForgetLogins]), and exported over the document
	// while the run works and as it ends ([openCodeLoginSync]). An entry that
	// signs in with a key gives its box none: the run environment's key signs it in.
	// Through the server, so no second OpenCode runtime opens the database.
	// Before the client, so an end request ends each call and starts no run.
	b.WriteString(openCodeForgetLogins(ans, secs(times.call)))
	line(`if [ -z "$endasked" ] && [ -s %s ]; then`, doc)
	line(`  if bounded login %d e opencode auth import --server "$url" %s > /dev/null 2>&1; then imported=1; elif [ -z "$endasked" ]; then echo 'crewlet: OpenCode refused the login this box was given — sign the engine in again with crewlet llm login' >&2; exit 1; fi`,
		secs(times.call), doc)
	line(`fi`)
	line(`if [ -n "$imported" ]; then`)
	line(`  %s &`, openCodeExporter(times.sync, loop))
	line(`  xpid=$!`)
	line(`fi`)

	if checks := openCodeReadiness(req.MCPServers); checks != "" {
		line(`wfrom=$(%s); om= own= lost=`, times.clock)
		line(`while :; do`)
		// A REQUEST HERE starts no run, leaving the tail to export the session
		// through the server that is up, and ends a call it finds in flight.
		line(`  [ -z "$endasked" ] || break`)
		// THE ANSWER FROM A FILE, as every bounded call's is
		// ([openCodeAnswerFile]). EACH CALL BOUNDED BY WHAT IS LEFT OF THE LOOP'S WAIT,
		// and by [openCodeCallWait], since the deadline is read only between
		// calls.
		line(`  crewlet_since wfrom; mr=$(( %d - ce )); [ "$mr" -le %d ] || mr=%d; [ "$mr" -ge 1 ] || mr=1`,
			int(times.mcp.Seconds()), secs(times.call), secs(times.call))
		line(`  bounded mcp "$mr" e opencode api --server "$url" mcp.list > %s 2> /dev/null || [ -n "$endasked" ] || ! serverended || exit 1`, ans)
		line(`  s=$(cat %s 2> /dev/null); rm -f %s`, ans, ans)
		b.WriteString(openCodeShadowCheck(req.MCPServers))
		line(`  ready=1 own=; crewlet_since wfrom`) // after the call, which may wait for a server itself
		b.WriteString(checks)
		line(`  if [ -n "$lost" ] || [ "$ready" = 1 ]; then break; fi`)
		line(`  crewlet_since wfrom; if [ "$ce" -ge %d ]; then`, int(times.mcp.Seconds()))
		line(`    if [ -n "$own" ]; then lost='still connecting after %s'; else echo 'crewlet: an MCP server was still connecting after %s; the run starts without it' >&2; fi; break`, times.mcp, times.mcp)
		line(`  fi`)
		line(`  sleep 0.5`)
		line(`done`)
	}
	b.WriteString(openCodeBridgeDeclared(req.MCPServers, ans, secs(times.call)))
	b.WriteString(openCodeOwnServerLost(req.MCPServers))

	// WHERE THE RUN BEGAN IN THE SESSION IT CONTINUES, recorded before the
	// run takes it up: see [openCodeRunStart]. Its end's pack trims by it.
	b.WriteString(openCodeTrimStart + "\n")
	if session.Continues {
		b.WriteString(openCodeRunStart(paths, times, ans))
	}

	// WHAT THE CONTINUED SESSION HAD SPENT ([openCodeUsageBefore]), asked just
	// before the run takes it up and after an import, so the totals it
	// restored are taken off too. A new session's totals begin at the run.
	if session.Continues {
		line(`if [ "$k" = yes ]; then if bounded before %d e opencode api --server "$url" session.get --param sessionID="$sid" > %s 2> /dev/null && before=$(cat %s) && case "$before" in '{'*) :;; *) false;; esac; then printf '{"type":"%s","report":%%s}\n' "$before"; else printf '{"type":"%s"}\n'; fi; fi; rm -f %s`,
			secs(times.call), ans, ans, openCodeUsageBefore, openCodeUsageBeforeUnread, ans)
	}
	line(`[ ! -f %[1]s ] || cat %[1]s`, shellword.Quote(paths.OpenCodePlugins()))
	line(`[ -n "$endasked" ] || printf '%%s\n' '{"type":"%s"}'`, openCodeBeganEvent)
	over, endClient, ifOver := openCodeOver(paths, secs(times.call))
	watch, unwatch := overWatch(paths, over, endClient)
	b.WriteString(launchWatched(strings.Join(run, " "), watch, paths))
	b.WriteString(unwatch + ifOver)
	// A COUNT THE PLUGIN COULD NOT WRITE ended the server, marked beside the
	// counter, and fails the run, saying why ([openCodeCountLostEvent]). The
	// server's own output is no place for it: the script unlinks that once it
	// has read the password. Where even the mark failed, the server's end
	// fails the run's client all the same.
	if req.Limits.MaxTurns > 0 {
		line(`if [ -e %s ]; then printf '{"type":"%s"}\n'; code=1; fi`, shellword.Quote(paths.OpenCodeCountLost()),
			openCodeCountLostEvent)
	}
	// A SERVER THAT ENDED UNDER ITS CLIENT, but for the count plugin's end of it, said above.
	line(`[ "$code" = 0 ] || [ -n "$endasked" ] || [ -e %s ] || serverended`, shellword.Quote(paths.OpenCodeCountLost()))
	// NOTHING THE PLUGIN ADMITTED IS LEFT IN THE SESSION once the run has
	// ended: see [openCodeLeftoverSteers].
	if req.Steer.Set() || req.Hold != "" {
		line(`%s`, openCodeLeftoverSteers(ans, times))
	}
	// THE USAGE from the sessions, not the stream: `run --format json` drops
	// the final step's counts, and shows no subagent's ([openCodeUsageEvent]).
	// Before it what the list will not say ([openCodeSpentEvent]), read after the
	// list, so that a session deleted since is in one of them. After it the newest
	// request of each session of its that was stopped, whose tokens no total holds
	// ([openCodeStoppedPages]), within the call's bound.
	line(`ud=$(%s)`, times.clock)
	line(`if bounded report %d - opencode api --server "$url" session.list --param order=desc --param limit=%d > %s 2> /dev/null; then report=$(cat %s) && case "$report" in '{'*) cat %s 2> /dev/null; printf '{"type":"%s","session":"%%s","sessions":%%s}\n' "$sid" "$report"; %s;; esac; fi; rm -f %s`,
		secs(times.call), openCodeTreeSessions, ans, ans, shellword.Quote(paths.OpenCodeSpent()), openCodeUsageEvent,
		openCodeStoppedPages(ans, times), ans)
	// NOTHING TO EXPORT of a session the run never started: an end before its
	// client started leaves a minted session OpenCode does not hold.
	line(`if [ "$endedas" != before ] || [ "$k" = yes ]; then`)
	b.WriteString(openCodeCapture(paths, times))
	line(`fi`)
	// WHAT THE SESSION'S NEWEST REQUEST CARRIED, asked of its server once it is
	// exported, and never on an end request: see [openCodeContext].
	b.WriteString(openCodeContext(paths, times))
	line(`unsync`)
	line(`[ -z "$imported" ] || keep last %s --server "$url"`, next)
	line(`stop; ocput; trap - EXIT TERM INT HUP`)
	// A REQUEST THE SERVER LOST AND SENT AGAIN, any session's, which the count
	// plugin marked ([Paths.OpenCodeRequestLost]): the stream shows the main
	// session's alone. After stop, the server's last retry written.
	line(`[ ! -e %s ] || printf '%%s\n' '%s'`, shellword.Quote(paths.OpenCodeRequestLost()), lostRequestMark)
	line(`exit "$code"`)
	return b.String()
}

// openCodeListens is the shell's test that the `opencode serve` printing into
// srv, a quoted path, has said where it listens and its password.
func openCodeListens(srv string) string {
	return fmt.Sprintf(`grep -q '^server listening on ' %[1]s 2> /dev/null && grep -q '^server password ' %[1]s 2> /dev/null`, srv)
}

// openCodeAddress sets url and the exported OPENCODE_PASSWORD, which a client
// reads first, from what the server printed into srv ([openCodeListens]).
func openCodeAddress(srv string) string {
	return fmt.Sprintf(`url=$(sed -n 's/^server listening on //p' %[1]s); OPENCODE_PASSWORD=$(sed -n 's/^server password //p' %[1]s); export OPENCODE_PASSWORD`, srv)
}

// openCodeServerGone defines `servergone`, asked where a call to the script's OpenCode
// server, spid, failed: true where that ended by itself, its exit then in sx and spid
// empty. It looks for a second, since a server closes its socket before it is gone, or
// until an end request, and needs `gone` ([goneFunction]).
const openCodeServerGone = `servergone() { [ -n "$spid" ] || return 1; si=0; until gone "$spid"; do [ "$si" -lt 10 ] && [ -z "$endasked" ] || return 1; si=$((si + 1)); sleep 0.1; done; wait "$spid"; sx=$?; spid=; }
`

// openCodeRunStart records, for a run that continues its session (`continued
// yes`), WHERE THE RUN BEGAN IN IT: the newest message the session holds
// before the run takes it up, asked of the run's server once its MCP servers
// are ready, never on an end request ([openCodeBounded]), and written to the
// record as a `from` line ([Paths.SessionRecord], [parseSessionRecord],
// [sandbox.RunStart]). Every message after it is the run's own. The ask names
// `order=desc` and `limit=1` rather than rest on a default, and reads only the
// answer's cursor ([openCodeCursor]), never the message. The record is written
// anew, `from` before `release`, and moved over the old whole, since its
// reader stops at the release; the end's pack trims by it ([trimStartVar]).
// Anything that fails writes no `from`: "not known", never "the whole session".
// An answer of no message ends the run ([openCodeNothingHeld]).
func openCodeRunStart(paths Paths, times openCodeTimes, ans string) string {
	rec := shellword.Quote(paths.SessionRecord())
	next := shellword.Quote(paths.SessionRecord() + ".next")
	return `[ "$k" != yes ] || ` + askSession(paths) + fmt.Sprintf(`if [ "$k" = yes ] && bounded start %[1]d e opencode api --server "$url" session.message.list --param sessionID="$sid" --param order=desc --param limit=1 > %[2]s 2> /dev/null; then rs=$(listcursor %[2]s); [ -z "$rs" ] || { printf 'id %%s\ncontinued %%s\nwhy %%s\nfrom %%s\nrelease %%s\n' "$sid" "$k" "$w" "$rs" "$v" > %[4]s && mv -f %[4]s %[3]s && %[5]s=$rs; }; case "$rs$(head -c 64 %[2]s | tr -d '[:space:]')" in '{"data":[]'*) rm -f %[2]s; printf '%%s%%s\n' %[6]s "$sid" >&2; exit 1;; esac; fi; rm -f %[2]s %[4]s
`, secs(times.sessionCall), ans, rec, next, trimStartVar, shellword.Quote(openCodeNothingHeld))
}

// openCodeTrimStart is the script's [trimStartVar] before its run records where
// it began: 0 where the run began its session, unset where it continues one,
// which cuts nothing until [openCodeRunStart] records the start.
const openCodeTrimStart = trimStartVar + `=; [ "$k" != no ] || ` + trimStartVar + `=0`

// openCodeAnswerFile is the file a run's script has a BOUNDED call to its
// server ([openCodeBounded]) write its answer to, quoted, removed once read:
// `bounded` runs the call in the background so an end request can stop it,
// and inside a command substitution it would run in a subshell, which an end
// request never reaches. One file serves because the script makes one
// OpenCode call at a time and nothing it starts beside itself writes here.
// The export and the message list's pages have their own ([openCodePack],
// [openCodeContext]).
func openCodeAnswerFile(paths Paths) string {
	return shellword.Quote(paths.OpenCodeAnswer())
}

// openCodeForgetLogins removes, through the run's server and ans, every login
// the box's database holds: an earlier run's import, and whatever else was
// stored since. The run imports its own after, so only the login it was handed
// signs it in. A database still holding one ends the run before its client
// starts. Each call is bounded by wait seconds and ended by an end request,
// after which nothing more is asked: no run starts.
func openCodeForgetLogins(ans string, wait int) string {
	list := fmt.Sprintf(`bounded forget %[2]d e opencode api --server "$url" credential.list > %[1]s 2>&1 || [ -n "$endasked" ] || { serverended || echo "crewlet: OpenCode could not list the logins its database holds: $(cat %[1]s)" >&2; exit 1; }`, ans, wait)
	return `if [ -z "$endasked" ]; then` + "\n" +
		"  " + list + "\n" +
		`  if [ -z "$endasked" ] && grep -q '"id":' ` + ans + `; then` + "\n" +
		`    grep -o '"id":"[^"]*","integrationID":' ` + ans + ` | sed 's/^"id":"\([^"]*\)".*/\1/' > ` + ans + `.ids` + "\n" +
		fmt.Sprintf(`    while IFS= read -r id; do bounded forget %d e opencode api --server "$url" credential.remove --param credentialID="$id" > /dev/null 2>&1; done < %s.ids; rm -f %s.ids`, wait, ans, ans) + "\n" +
		"    " + list + "\n" +
		`    if [ -z "$endasked" ] && grep -q '"id":' ` + ans + `; then echo 'crewlet: OpenCode kept a login the run could not remove, so the run does not start' >&2; exit 1; fi` + "\n" +
		"  fi\n  rm -f " + ans + "\nfi\n"
}

// openCodeSessionGate decides, before the run's server starts (it is handed
// the session), the session the run works in as sid; as k, whether it is the
// one it was asked to continue; and where not, why, as w.
//
// A continued run takes up the box's own copy unless an export carried in
// ([Paths.SessionCarried]) is one the copy does not hold
// ([Paths.SessionDigests], carry.go); that export, or one carried into a box
// with no copy, is imported in the copy's place. Neither held nor imported,
// the run starts its minted session instead and says why. An import writes no
// instruction state (core/src/session/transfer.ts), so its first request reads
// the run's instructions as initial, in the system prompt. Children are never
// imported: a subagent's work reaches the parent as its task's result.
func openCodeSessionGate(session Session, paths Paths, rewired bool) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	if !session.Continues {
		line(`sid=%s k=no w=`, q(session.ID))
		return b.String()
	}
	staged := paths.SessionStaging()
	carried := q(paths.SessionCarried())
	digests := q(paths.SessionDigests())
	export := q(staged + "/export.json")
	// Every ask goes to a private server (`--standalone`): the run's has not
	// started, and a bare command reaches the host's shared service
	// ([OpenCode.Script]). These calls are not bounded: the job's end and the
	// turn's cap bound them from outside, OpenCode's WAL database never makes
	// a reader wait on a writer, and a writer meeting a lock fails past
	// OpenCode's busy_timeout (5 s on every release read), read as a session
	// not imported.
	line(`sid=%s k=yes w= h= d= own=`, q(session.ID))
	line(`held=$(opencode api --standalone session.get --param sessionID="$sid" < /dev/null 2> /dev/null) || held=`)
	line(`case "$held" in *%s*) h=1;; esac`, q(`"id":"`+session.ID+`"`))
	// THE EXPORT'S DIGEST, where one was carried in and the box can take it:
	// the box's copy is kept unless the export is one it does not hold.
	line(`if [ -s %s ]; then d=$(cksum < %s 2> /dev/null) || d=; fi`, carried, carried)
	if session.Replaces {
		// A COPY ITS RUN WAS CUT OFF IN is replaced by the export whatever it
		// holds: it may hold a step that never settled, which an export leaves
		// out (transfer.ts).
		line(`if [ -n "$h" ] && [ -s %s ]; then h= own=1; fi`, carried)
	} else {
		line(`if [ -n "$h" ] && [ -n "$d" ] && ! grep -qxF "$sid $d" %s 2> /dev/null; then h= own=1; fi`, digests)
	}
	b.WriteString(OpenCode{}.releases().gate(session, paths))
	line(`if [ -z "$w" ] && [ -z "$h" ]; then`)
	line(`  if ! command -v gzip > /dev/null 2>&1; then w='this box has no gzip to unpack its export with'`)
	line(`  else`)
	line(`    rm -rf %s`, q(staged))
	line(`    if ! { mkdir -p %s && gzip -dc < %s > %s 2> /dev/null; }; then w='its export could not be unpacked'`,
		q(staged), carried, export)
	line(`    elif [ -n "$own" ] && ! out=$(opencode session delete --standalone "$sid" < /dev/null 2>&1); then w="OpenCode did not delete the box's own copy, which the export carried here replaces: $(printf '%%s' "$out" | tr '\n' ' ')"`)
	line(`    else`)
	// IMPORTED under `$PWD`, where `opencode run` works, keeping its id and
	// restoring its totals, the box's copy deleted (with its children) only
	// once the export unpacked. The import must SAY `Imported session: <id>`:
	// on an id it holds it answers "Session already exists" with success and
	// imports nothing, and `run --session` on an id not held makes an empty
	// session answered as if it remembered.
	line(`      out=$(opencode session import --standalone --directory "$PWD" %s < /dev/null 2>&1)`, export)
	// AN IMPORT IS CONTINUED ONLY ONCE ITS DIGEST IS RECORDED and read back
	// ([recordDigest]): unrecorded, the copy would go on past an export the
	// box does not know it holds, which carried in again would be imported
	// over it. Recorded before the import, a failed import would leave the
	// line naming a copy that does not hold it.
	line(`      case "$out" in *%s*) %s || w=%s;; *) w="OpenCode did not import it: $(printf '%%s' "$out" | tr '\n' ' ')";; esac`,
		q("Imported session: "+session.ID), recordDigest(paths, "sid"), q(restoreDigestUnrecorded))
	line(`    fi`)
	line(`    rm -rf %s`, q(staged))
	line(`  fi`)
	line(`fi`)
	b.WriteString(openCodeRenew(session, paths))
	line(`rm -f %s`, carried)
	// A NEW SESSION IS HANDED THE BRIEF WRITTEN FOR ONE where the run was
	// given it ([sandbox.RunRequest.FreshBrief]): the brief on stdin continues
	// a session OpenCode does not hold.
	line(`if [ -n "$w" ]; then sid=%s k=no; printf '%%s%%s\n' %s "$w" >&2; [ ! -s %s ] || exec < %s; fi`,
		q(session.Fresh),
		q("crewlet: this run was asked to continue the OpenCode session "+session.ID+
			", and starts a new session, "+session.Fresh+", instead: "),
		q(paths.FreshBrief()), q(paths.FreshBrief()))
	line(`%s`, openCodeStaleSteers())
	if rewired {
		// THE RUN IS WIRED TO THE SESSION IT STARTS
		// ([sandbox.RunRequest.FreshWiring]): a fresh session's values
		// ([Paths.OpenCodeValuesFresh]) move over the continued one's, the
		// other set removed before the server reads them, so the token the run
		// dials tells the bridge which session it started
		// (internal/api/mcpbridge), unforgeable by the model. A configuration
		// naming no value has neither set; every other has both
		// ([OpenCode.WriteConfig]), so a lone set is an unfinished write, and
		// the run ends rather than start its own session on the continued
		// one's token and skill guard, or with no values at all.
		values, fresh := q(paths.OpenCodeValues()), q(paths.OpenCodeValuesFresh())
		line(`if [ -n "$w" ]; then { [ -e %s ] || [ ! -e %s ]; } && rm -rf %s && { [ ! -e %s ] || mv %s %s; } || { echo 'crewlet: the new session could not be wired to the tools of its seat, so the run does not start' >&2; exit 1; }; else rm -rf %s; fi`,
			fresh, values, values, fresh, fresh, values, fresh)
	}
	return b.String()
}

// openCodeRenew is the part of a continuing run's gate that re-imports the
// box's own copy (h), so its first request renders this launch's standing
// instructions whole as the leading ones: the package doc's "A continued
// OpenCode session's standing instructions" says why, and what it costs. The
// copy is exported, held to a carried export's checks (the save room, non-empty,
// within [heldPlainMax], naming the session by [openCodeExportID]), deleted only
// then, and imported; any failure starts the minted session, saying why, and an
// import that failed keeps its export at [Paths.OpenCodeRenewExport]. The
// copy's child sessions are deleted with it and not imported, as on the carried
// path: nothing reads a finished run's children from the box (every read names
// sid alone).
func openCodeRenew(session Session, paths Paths) string {
	q := shellword.Quote
	return sandbox.MemoryDomainScript + "\n" + openCodeSaveRoom + "\n" + fmt.Sprintf(`if [ -n "$h" ] && [ -z "$w" ]; then
  rx=%[1]s re=%[2]s kept= db="`+openCodeDB+`"; rm -f "$rx"; mkdir -p %[3]s
  if [ ! -f "$db" ]; then w="its database is not at $db, so the memory re-importing it takes cannot be bounded"
  elif ! crewlet_memory 2> /dev/null | crewlet_save_fits "$(crewlet_size "$db")" "$(crewlet_size "$db-wal")" 2> "$re"; then w="its box lacks the room to re-import it: $(cat "$re" 2> /dev/null)"
  elif ! opencode session export --standalone "$sid" < /dev/null > "$rx" 2> "$re"; then w="OpenCode did not export it to renew its instructions: $(tr '\n' ' ' < "$re" 2> /dev/null)"
  elif ! { n=$(wc -c < "$rx" | tr -d ' ') && [ "$n" != 0 ] && %[7]s; }; then w="its export to renew its instructions is empty or past %[4]d bytes"
  elif x=$(%[5]s); [ -z "$x" ]; then w="its export to renew its instructions does not lead with a session's id (info.id)"
  elif [ "$x" != "$sid" ]; then w="its export to renew its instructions names another session"
  elif ! out=$(opencode session delete --standalone "$sid" < /dev/null 2>&1); then w="OpenCode did not delete it to renew its instructions: $(printf '%%s' "$out" | tr '\n' ' ')"
  else
    out=$(opencode session import --standalone --directory "$PWD" "$rx" < /dev/null 2>&1)
    case "$out" in *%[6]s*) ;; *) kept=1 w="OpenCode did not re-import it to renew its instructions, its export kept at $rx: $(printf '%%s' "$out" | tr '\n' ' ')";; esac
  fi
  [ -n "$kept" ] || rm -f "$rx"; rm -f "$re"
fi
`, q(paths.OpenCodeRenewExport()), q(paths.SessionStaging()+"/renew-error"), q(paths.SessionStaging()), heldPlainMax,
		openCodeExportID, q("Imported session: "+session.ID), sizeWithin("n", heldPlainMax))
}

// openCodeExportID is the pipeline that prints the session id the export at
// $rx LEADS with, nothing where it leads with none: its first 4 KiB, whitespace
// stripped, read up to the `{"info":{"id":"…"` OpenCode writes first (2.3.2),
// bytewise, since the cut may split a character.
// The export is pretty-printed, so a match on its text as written never
// found the compact `"id":"…"`, and every continued run started a new session.
// No program runs on the box's content (OpenCode's own runtime would load the
// home's bunfig.toml and BUN_OPTIONS), and nothing of the export reaches a
// reason. A release that writes info.id elsewhere starts the minted session,
// saying so.
const openCodeExportID = `head -c 4096 -- "$rx" 2> /dev/null | tr -d ' \t\r\n' | LC_ALL=C sed -n 's/^{"info":{"id":"\([^"\\]*\)".*/\1/p'`

// openCodeCapture exports the session the run worked in (sid) once the run has
// ended, after its leftover steers are cancelled and before its server stops,
// to be continued in another box: [openCodePack] through the run's own server,
// over [Paths.SessionCapture], trimmed by the box's release ([trimRelVar]).
//
// NEVER THE DATABASE: OpenCode keeps its logins in the same file, and a remote
// box is never handed one. A box without gzip, or a failed export, is said on
// stderr; the run's status is never the export's. The export is BOUNDED
// ([openCodeSessionCallWait]): one past it never moves into place, and the
// read that takes the session packs it on demand ([OpenCode.Pack]), so a hung
// server costs the bound, never the session.
func openCodeCapture(paths Paths, times openCodeTimes) string {
	return bareReleaseShell(trimRelVar) + openCodePack(paths, paths.SessionStaging(), paths.SessionCapture(),
		`--server "$url"`, fmt.Sprintf("bounded export %d - ", secs(times.sessionCall)), false)
}

// openCodePack is ONE PACK for [openCodeCapture] and [openCodePackNow], at the
// bounds a take keeps ([trimAt]): [openCodePackAt].
func openCodePack(paths Paths, staged, dest, server, call string, bounded bool) string {
	return openCodePackAt(paths, staged, dest, server, call, bounded, trimAt())
}

// openCodePackAt exports sid through server, the run's own (`--server "$url"`)
// or a pack on demand's private one (`--standalone`), trims it past at
// ([trimStaged], [trimPacked]) and gzips it in staged, moved over dest with its
// digest kept and its trim said ([trimMarked]); bounded, an export empty or
// past [heldPlainMax] once trimmed is refused before gzip. It holds settled
// messages, never the note inbox. THE EXPORT GOES TO A FILE that gzip then
// reads: a pack on demand measures it there, and the run's script calls
// through `bounded`, which a pipeline's subshell would keep from an end
// request ([openCodeAnswerFile]). call prefixes the export: bounded in the
// run's script, bare in a pack on demand, under [sandbox.SessionPackWait],
// since OpenCode's WAL database lets it complete beside a live, stopped,
// killed or writing server.
func openCodePackAt(paths Paths, staged, dest, server, call string, bounded bool, at trimPoints) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	export, capture, failed := q(staged+"/export.json"), q(staged+"/capture"), q(staged+"/error")
	bound := ""
	if bounded {
		bound = fmt.Sprintf(`n=$(wc -c < %[1]s | tr -d ' ') && { [ "${n:-0}" != 0 ] || { echo 'OpenCode exported it empty' > %[2]s; false; }; } && { %[4]s || { echo "its export is $n bytes, past the %[3]d a kept session's scrub reads" > %[2]s; false; }; } && `,
			export, failed, heldPlainMax, sizeWithin("n", heldPlainMax))
	}
	gz := fmt.Sprintf(`gzip -c < %s > %s`, export, capture)
	line(`if command -v gzip > /dev/null 2>&1; then`)
	line(`  rm -rf %s; if mkdir -p %s && %sopencode session export %s "$sid" < /dev/null > %s 2> %s && %s && %s%s && %s && %s && %s && mv -f %s %s; then packed=1; %s; else echo "crewlet: the session $sid was not exported to be continued in another box: $(cat %s 2> /dev/null)" >&2; fi`,
		q(staged), q(staged), call, server, export, failed, trimStaged(OpenCode{}, at, export), bound, gz,
		trimPacked(OpenCode{}, at, export, staged, gz), packDigest(paths, "sid", staged), packUnmark(dest),
		capture, q(dest), trimMarked(dest)+"; "+wholeKept(paths, "sid", staged, dest), failed)
	line(`  rm -rf %s`, q(staged))
	line(`else`)
	line(`  echo 'crewlet: this box has no gzip, so the session was not exported to be continued in another box' >&2`)
	line(`fi`)
	return b.String()
}

// openCodeContext measures the session the run worked in (sid) as its job
// ends, for a relaunch continuing the box's copy (internal/sandbox's
// LaunchRecord.Context): once the session is exported it asks the run's server
// for the newest assistant messages ONE A PAGE (`type=assistant`, `limit=1`),
// by each page's cursor ([openCodeCursor]), each page through a file and
// printed as one stream line ([openCodeContextEvent]), since a message's bytes
// are unbounded; one past what is left of [openCodeContextBytes] is said by
// its size and ends the asking. It stops at a page with no failed message or
// after [openCodeContextPages], skipping no page between two printed, so the
// engine ([measuredPrompt]) never takes an older figure for a newer request. A
// missing cursor, a page past its bound or an end request stops it: an end's
// wait is the export's ([sandbox.JobEndWait]).
func openCodeContext(paths Paths, times openCodeTimes) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`ctxfile=%s ctxcur= ctxn=0 ctxleft=%d`, shellword.Quote(paths.OpenCodeContext()),
		openCodeContextBytes)
	line(`while [ -z "$endasked" ] && [ "$ctxn" -lt %d ]; do`, openCodeContextPages)
	line(`  ctxn=$((ctxn + 1))`)
	line(`  bounded page %d e opencode api --server "$url" session.message.list --param sessionID="$sid" --param type=assistant --param limit=1 ${ctxcur:+--param cursor="$ctxcur"} > "$ctxfile" 2> /dev/null || break`,
		secs(times.sessionCall))
	// A PAGE'S SIZE HELD TO ITS DIGITS FIRST ([sizeWithin]): a page of 2 GiB
	// or more, which mksh's integers would wrap, is past what is left unread.
	line(`  ctxsize=$(wc -c < "$ctxfile" | tr -d ' '); case $ctxsize in ''|0|*[!0-9]*) break;; esac`)
	line(`  if ! { %s && [ "$ctxsize" -le "$ctxleft" ]; }; then printf '{"type":"%s","skipped":%%s}\n' "$ctxsize"; break; fi`,
		sizeWithin("ctxsize", openCodeContextBytes), openCodeContextEvent)
	line(`  ctxleft=$((ctxleft - ctxsize))`)
	// Line breaks out, which JSON strings never hold raw, so a page is one
	// line. The test for a failed message is coarse in the safe direction
	// (any error object, a tool's too, costs a page more): the ENGINE decides
	// from the pages, never the script. The script measures because no pack
	// can: a company that keeps no session makes none.
	line(`  printf '{"type":"%s","page":'; tr -d '\n' < "$ctxfile"; printf '}\n'`, openCodeContextEvent)
	line(`  grep -q '"error"[[:space:]]*:[[:space:]]*{' "$ctxfile" || break`)
	line(`  ctxcur=$(listcursor "$ctxfile")`)
	line(`  [ -n "$ctxcur" ] || break`)
	line(`done`)
	line(`rm -f "$ctxfile"`)
	return b.String()
}

// openCodeCursorTail is how much of a list answer's end the script reads its
// cursor from ([openCodeCursor]).
//
// ONE KIBIBYTE: the answer ends `"cursor":{"previous":"…","next":"…"}}`, at
// most 326 bytes for a 64-byte message id (236 for the 30-byte ids OpenCode
// mints, testdata/opencode/<version>/context), plus a pretty-printer's tens,
// and none of a message's data URI, which can run to tens of mebibytes.
const openCodeCursorTail = 1 << 10

// openCodeCursor is the script's one reading of a list answer's cursor,
// `listcursor FILE`: the `next` of the answer in FILE, or nothing.
//
// READ AS TEXT, since a box may have no JSON parser: `next` is the last key of
// the whole answer, so it is matched anchored at the end (base64url holds no
// quote), and a `next` inside a message is never it. FROM THE END ALONE
// ([openCodeCursorTail]), whose first byte may fall inside a multi-byte
// character, so UNDER LC_ALL=C: under UTF-8, GNU sed's `.` matches no such cut
// character, and the match would print it before the cursor.
func openCodeCursor() string {
	return fmt.Sprintf(`listcursor() { LC_ALL=C tail -c %d "$1" | LC_ALL=C tr -d '\n' | LC_ALL=C sed -n 's/.*"next"[[:space:]]*:[[:space:]]*"\([A-Za-z0-9_-]*\)"[[:space:]]*}[[:space:]]*}[[:space:]]*$/\1/p'; }
`, openCodeCursorTail)
}

// openCodeStops is the script's two stops beside end ([endFunction], defined
// first): stop ends its server, unsync its login exporter
// ([openCodeExporter]).
//
// THE EXPORTER IS TOLD AGAIN until it goes (end's second operand): forked while
// the script traps SIGTERM, it drops one sent before it clears that handler (a
// stop right after the fork: 100 of 100 lost under dash, 1 to 3 under bash).
// WHAT A KILLED ONE LEFT IS UNSYNC'S: killed past end's bound, it has not
// finished its trap, so its file, a second copy of the login, is dropped here,
// and the export it was waiting on ended by its call's files
// ([openCodeBounded]). THE SERVER IS TOLD ONCE: it is stopped long after it
// starts, and a repeat would interrupt its own shutdown.
func openCodeStops(paths Paths) string {
	// WHAT WORKED BESIDE THE RUN SPENT IS SAID ONCE ITS SERVER HAS GONE, on every way out of
	// the script, a run refused before it began among them: until then it works on
	// ([openCodeSpentEvent]).
	return `stop() { end "$spid"; spid=; cat ` + shellword.Quote(paths.OpenCodeSpent()) + ` 2> /dev/null || :; }
unsync() { [ -z "$xpid" ] || { end "$xpid" again || wait "$xpid" 2> /dev/null; xpid= bcur=` + openCodeSyncTag + ` bs=; }; [ -z "$xout" ] || rm -f "$xout"; unbound; }
`
}

// openCodeSyncTag is the tag the login exporter's calls run under
// ([openCodeExporter]), by which unsync finds the one a killed exporter left.
const openCodeSyncTag = "sync"

// openCodeBounded is the script's one way to call its own server: `bounded TAG
// WAIT ENDS CMD...` runs CMD on /dev/null, ends it past WAIT seconds and,
// where ENDS is `e`, at an end request (starting none once one came), and
// answers CMD's status, or 124; `unbound` ends and reaps the call in flight.
// Unbounded, a server that never answered held the script until the job was
// stopped (crewlet#1088). A subshell starts the call, writes its pid, then its
// status, so a stop signals the call itself and "over" is a written status,
// never `kill -0`, which reads an unreaped child as running (crewlet#1164).
// Ended SIGTERM, then SIGKILL past [sandbox.JobStopGrace], polled each tenth
// of a second. ONE CALL A TAG: the main flow's go one at a time, the end's
// interrupt runs only while it waits on the harness, and the login loop's tags
// are its own.
func openCodeBounded(paths Paths, times openCodeTimes) string {
	// The subshell's TERM and HUP trap writes the status as a teardown's
	// signal takes it, so quit's unbound finds the call over at once. The
	// clock is read once in ten polls, since it moves in whole seconds. Calls
	// beside no server go unbounded: see [openCodeSessionGate].
	//
	// THE CALLER OPENS BOTH FILES, so once removed they are gone however late the
	// subshell writes: by name, a status would come back beside the box's login,
	// or land on its tag's next call. A .pid there, even empty, says a call may be
	// in flight, this shell's (bs) or a killed exporter's ([openCodeStops]).
	// unbound TELLS THE CALL AGAIN each poll: forked while its subshell traps
	// SIGTERM, a call drops one that lands before it clears that handler.
	grace := int(times.stop / (100 * time.Millisecond))
	return sinceShell(times.clock) + fmt.Sprintf(`bcur=
bounded() { bt=$1 bw=$2 bx=$3; shift 3; bf=%[1]s"$bt"; if [ "$bx" = e ] && [ -n "$endasked" ]; then return 124; fi; rm -f "$bf.pid" "$bf.done"; bcur=$bt bs= bn=0; { ( trap 'trap "" TERM HUP; echo 143 >&8; exit 143' TERM HUP; "$@" < /dev/null 8>&- 9>&- & echo $! >&9; wait $!; bc=$?; trap '' TERM HUP; echo "$bc" >&8 ) & } 8> "$bf.done" 9> "$bf.pid"; bs=$!; bd=$(%[2]s); until [ -s "$bf.done" ]; do if { [ "$bx" = e ] && [ -n "$endasked" ]; } || { [ $((bn %% 10)) = 0 ] && crewlet_since bd && [ "$ce" -ge "$bw" ]; }; then unbound; return 124; fi; sleep 0.1; bn=$((bn + 1)); done; wait "$bs" 2> /dev/null || wait "$bs" 2> /dev/null; bc=$(cat "$bf.done"); rm -f "$bf.pid" "$bf.done"; bcur=; return "$bc"; }
unbound() { [ -n "$bcur" ] || return 0; bf=%[1]s"$bcur" bi=0; [ -e "$bf.pid" ] || { rm -f "$bf.done"; bcur=; return 0; }; until [ -s "$bf.pid" ] || [ -s "$bf.done" ] || [ "$bi" -ge %[3]d ]; do sleep 0.1; bi=$((bi + 1)); done; bp=$(cat "$bf.pid" 2> /dev/null); bi=0; until [ -s "$bf.done" ] || [ "$bi" -ge %[3]d ]; do [ -z "$bp" ] || kill "$bp" 2> /dev/null; sleep 0.1; bi=$((bi + 1)); done; if [ ! -s "$bf.done" ] && [ -n "$bp" ]; then kill -9 "$bp" 2> /dev/null; bi=0; until [ -s "$bf.done" ] || [ "$bi" -ge %[3]d ]; do sleep 0.1; bi=$((bi + 1)); done; fi; [ ! -s "$bf.done" ] || [ -z "$bs" ] || wait "$bs" 2> /dev/null || wait "$bs" 2> /dev/null; rm -f "$bf.pid" "$bf.done"; bcur=; }
`, shellword.Quote(paths.OpenCodeCall("")), times.clock, grace)
}

// openCodeEndCalls is every call a run's script makes to its own server that
// no end request ends (every `bounded` call whose ENDS is `-`), keyed by its
// tag, with its kind's bound: each runs on an end request's way out. The
// cancels share one bound, and keep's export runs under its caller's tag.
func openCodeEndCalls(times openCodeTimes) map[string]time.Duration {
	return map[string]time.Duration{
		"interrupt": times.call, "inbox": times.call, "cancel": times.call, "report": times.call,
		"export": times.sessionCall, `"$kt"`: times.call,
	}
}

// openCodeEndPath is the most an OpenCode run's script spends after an end
// request reaches it while its harness runs: every call no request ends at its
// bound ([openCodeEndCalls]) plus a grace, and a grace each for the harness,
// the login loop, the export a killed loop leaves and the server. The watcher's
// call ([openCodeOver]) may take one more as it is ended with the watcher: the
// sum holds it already, since inbox and cancel are given a grace each and never
// both spend it (a listing that ran out cancels nothing). The engine waits
// [sandbox.JobEndWait] for an ended job before it kills it and packs its
// session on demand, so the path is held under it
// (TestAnEndedRunsPathFitsTheEnginesWait, which also holds openCodeEndCalls to
// the rendered script's calls).
func openCodeEndPath(times openCodeTimes) time.Duration {
	var path time.Duration
	for _, call := range openCodeEndCalls(times) {
		path += call + times.stop
	}
	return path + 4*times.stop
}

// openCodeExporter is the login exporter: a subshell exporting the login into
// file and over the document every sync ([openCodeLoginSync]) until unsync
// stops it ([openCodeStops]). Its SIGTERM trap leaves nothing in the job's
// group: it ends the export in flight (unbound, further stops ignored, since
// unsync repeats them) and removes its file (`out`), else a second copy of the
// login beside the document. The sleep is ended with SIGKILL, never SIGTERM,
// which a just-forked sleep can lose to the inherited trap; a stop between
// forking the sleep and holding its pid (`w` set) is recorded (`s`) and acted
// on once `z` holds it; and the pid is forgotten (`z=`) right after its
// `wait`, since a `direct` box shares the host's pids and a later stop could
// signal one reused. SIGINT IS LEFT TO THE SCRIPT, which then stops it: every
// other shell starts it so, and under mksh one ended it and left its sleep.
func openCodeExporter(sync time.Duration, file string) string {
	return fmt.Sprintf(`( z= w= s= out=%[2]s; trap '' INT; trap 'if [ -n "$w" ]; then s=1; else trap "" TERM; unbound; [ -z "$z" ] || { kill -9 "$z" 2> /dev/null; wait "$z"; }; rm -f "$out"; exit 0; fi' TERM; while :; do w=1; sleep %[1]s & z=$!; w=; [ -z "$s" ] || { kill -9 "$z" 2> /dev/null; wait "$z"; exit 0; }; wait "$z"; z=; keep %[3]s "$out" --server "$url"; done ) < /dev/null > /dev/null 2>&1`,
		strconv.FormatFloat(sync.Seconds(), 'f', -1, 64), file, openCodeSyncTag)
}

// openCodeSteerIDs reads, from a `session.inbox.list` answer on stdin, the
// ids of the steers the notes plugin admitted ([OpenCode.inboxID]), one a
// line, as text, a group so a redirect feeds its grep (a note's quotes are escaped there): the listing is
// `{"data":[{"id":"msg_…",…}]}` (measured on 2.3.2,
// testdata/opencode/2.3.2/inbox-list.json), and an id OpenCode minted is
// never of the plugin's shape.
const openCodeSteerIDs = `{ grep -o '"id":"msg_[0-9a-f]\{32\}"' | sed 's/^"id":"//; s/"$//' | sort -u; }`

// openCodeLeftoverSteers is the script's line that cancels every steer the
// run's notes plugin admitted to the session (sid) and OpenCode never
// delivered, once `opencode run` has exited and before the server stops. Such
// a note already waits on the run's record for the review or the next brief,
// but the session's inbox is durable: left pending, OpenCode puts it before a
// continued run's next prompt too, and the model reads it twice (measured on
// 2.3.2, across a server's restart). The listing goes to the answer file, as
// every bounded call's does ([openCodeAnswerFile]), its ids read by
// [openCodeSteerIDs]. Each call is bounded ([openCodeCallWait]) and the
// cancels share one bound more, so the tail spends two bounds at most
// ([openCodeEndPath]). A failed listing or cancel costs only the duplicate.
func openCodeLeftoverSteers(ans string, times openCodeTimes) string {
	return fmt.Sprintf(`if bounded inbox %[2]d - opencode api --server "$url" session.inbox.list --param sessionID="$sid" > %[1]s 2> /dev/null; then `+
		`kd=$(%[3]s); `+
		`for id in $(%[4]s < %[1]s); do `+
		`crewlet_since kd; kr=$(( %[2]d - ce )); [ "$kr" -ge 1 ] || break; `+
		`bounded cancel "$kr" - opencode api --server "$url" session.inbox.cancel --param sessionID="$sid"`+
		` --param inboxID="$id" > /dev/null 2>&1; done; fi; rm -f %[1]s`,
		ans, secs(times.call), times.clock, openCodeSteerIDs)
}

// openCodeStaleSteers is the session gate's line that cancels, in a session
// the run continues in its box's own copy, every steer an earlier run's
// notes plugin admitted and OpenCode never delivered: a run killed mid-way
// never reached its own cancels ([openCodeLeftoverSteers]), and its pending
// steers survive in the box's copy (measured on 2.3.2), which OpenCode would
// hand this run ahead of its brief while the brief retells them. Through
// private servers and unbounded, as every call of the gate is
// ([openCodeSessionGate]); this run's own plugin has admitted nothing yet.
func openCodeStaleSteers() string {
	return `if [ "$k" = yes ] && inbox=$(opencode api --standalone session.inbox.list --param sessionID="$sid" < /dev/null 2> /dev/null); then ` +
		`for id in $(printf '%s\n' "$inbox" | ` + openCodeSteerIDs + `); do ` +
		`opencode api --standalone session.inbox.cancel --param sessionID="$sid" --param inboxID="$id" < /dev/null > /dev/null 2>&1; done; fi`
}

// openCodeReadiness is the script's test of one `mcp.list` answer, `$s`,
// against every server the run declares: present, and not `pending`; empty
// when it declares none. Matched as literal text spelled as the answer spells
// it ([jsonStringify]), since a box may have no JSON parser. An absent name is
// still connecting: the workspace's servers start when first asked about. The
// engine's own is held to more ([openCodeOwnServer]).
func openCodeReadiness(servers map[string]sandbox.MCPServer) string {
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	slices.Sort(names)
	var b strings.Builder
	for _, name := range names {
		present := `"name":` + jsonStringify(name)
		pending := present + `,"status":{"status":"pending"`
		fmt.Fprintf(&b, "  case \"$s\" in *%s*) case \"$s\" in *%s*) ready=0;; esac;; *) ready=0;; esac\n",
			shellword.Quote(present), shellword.Quote(pending))
		if servers[name].AlwaysLoaded {
			b.WriteString(openCodeOwnServer(name, present+`,"status":{"status":"`))
			continue
		}
		// SAID ONCE, when it is first seen to have failed, with the time it was given.
		fmt.Fprintf(&b, "  case \"$s\" in *%s*) case \"$om\" in *%s*) ;; *) om=\"$om\"%[2]s; "+
			"printf 'crewlet: the MCP server %%s did not start in %%ss, so the run went without its tools\\n' %[3]s \"$ce\" >&2;; esac;; esac\n",
			shellword.Quote(present+`,"status":{"status":"failed"`), shellword.Quote("/"+name+"/"), shellword.Quote(name))
	}
	return b.String()
}

// openCodeOwnServer reads off the answer how OpenCode has the server the run offers
// directly ([sandbox.MCPServer.AlwaysLoaded]), the engine's own, whose state the answer
// gives after status: `own` is its name while it is pending, and `lost` why OpenCode has
// it neither connected nor pending, in the error OpenCode gives or by the state itself.
//
// WITHOUT IT A RUN HAS NONE OF THE TOOLS IT REPORTS AND ASKS THROUGH, so it ends before
// its brief ([openCodeOwnServerLost]) rather than work and then be failed as it is
// collected ([bridgeUnconnected]). ONLY ON OPENCODE'S WORD: an answer that never names
// it, or in a shape this check does not know, starts the run as before.
func openCodeOwnServer(name, status string) string {
	state, why := shellword.Quote(status), shellword.Quote(`","error":"`)
	return fmt.Sprintf("  case \"$s\" in *%[1]sconnected\\\"*) ;; *%[1]s*) own=%[2]s r=${s#*%[1]s}; e=${r%%%%\\\"*}\n"+
		"    if [ \"$e\" != pending ]; then case \"$r\" in \"$e\"%[3]s*) lost=${r#\"$e\"%[3]s}; lost=${lost%%%%\\\"\\}*};; "+
		"*) lost=\"OpenCode has it as $e\";; esac; fi;; esac\n", state, shellword.Quote(name), why)
}

// openCodeOwnServerLost ends a run whose own server OpenCode did not connect
// ([openCodeOwnServer]), before its brief; empty for a run that has none. AFTER
// [openCodeBridgeDeclared], which knows better where OpenCode took nothing of the run's.
func openCodeOwnServerLost(servers map[string]sandbox.MCPServer) string {
	for _, s := range servers {
		if s.AlwaysLoaded {
			return saidShell + `if [ -n "$lost" ] && [ -z "$endasked" ]; then { printf '%s' "crewlet: OpenCode did not connect Crewlet's own ` +
				`MCP server $own, without which the run has none of its seat's tools, so it was ended before its brief: "; ` +
				`printf '%s\n' "$lost" | ` + saidStart(openCodeSaidMax) + `; } >&2; exit 1; fi` + "\n"
		}
	}
	return ""
}

// openCodeShadowCheck ends a run before it starts where the `mcp.list` answer
// ($s) lists a server whose tools OpenCode would name like those of a server
// the run offers directly ([sandbox.MCPServer.AlwaysLoaded]): the engine's
// own. OpenCode names a tool `<server>_<tool>`, writing every character
// outside `A-Za-z0-9_-` as `_`, a later registration replacing the earlier,
// so a server `crewlet_x` or `crewlet.x` would answer or
// lose the engine's `x_y`. A seat's server cannot be named so, but the image's
// or repository's configuration can declare one ([OpenCode.WriteConfig]). The
// character after the name is listed rather than ranged, so no locale changes
// the match, and every occurrence is tried, since the run's own server is
// among them.
func openCodeShadowCheck(servers map[string]sandbox.MCPServer) string {
	const kept = `ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-`
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		if !servers[name].AlwaysLoaded {
			continue
		}
		prefix := shellword.Quote(`"name":` + strings.TrimSuffix(jsonStringify(name), `"`))
		fmt.Fprintf(&b, "  r=$s\n")
		fmt.Fprintf(&b, "  while :; do case \"$r\" in *%s*) r=${r#*%s};; *) break;; esac\n", prefix, prefix)
		fmt.Fprintf(&b, "    case \"$r\" in [!\\\"%s]*) echo \"crewlet: this box's OpenCode configuration declares an MCP "+
			"server named \"%s\"${r%%%%\\\"*}, whose tools OpenCode would name like those of the run's own server "+
			"\"%s\" (\"%s\"_<tool>); rename it in the image's or the repository's OpenCode configuration\" >&2; exit 1;; esac\n",
			kept, shellword.Quote(name), shellword.Quote(name), shellword.Quote(name))
		fmt.Fprintf(&b, "  done\n")
	}
	return b.String()
}

// openCodeBridgeDeclared ends a run before its brief where OpenCode did not take the run's own
// configuration ([OpenCode.WriteConfig]): no document of `config.get`'s answer, which lists every one,
// declares the bridge ([sandbox.MCPServer.AlwaysLoaded]), and `mcp.list` never names it, which a server
// still starting does not either. Another document's server of that name the launch refused
// ([openCodePolicy]). Matched as literal text, since a box may have no JSON parser.
func openCodeBridgeDeclared(servers map[string]sandbox.MCPServer, ans string, wait int) string {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		if !servers[name].AlwaysLoaded {
			continue
		}
		fmt.Fprintf(&b, "bdn=%s bdk=%s bda=%s bdw=%d\n", shellword.Quote(name), shellword.Quote(jsonStringify(name)+":{"), ans, wait)
		b.WriteString(`if [ -z "$endasked" ]; then bounded mcp "$bdw" e opencode api --server "$url" config.get > "$bda" 2> /dev/null; dc=$?
  c=$(cat "$bda" 2> /dev/null); rm -f "$bda"
  if [ -n "$endasked" ]; then :
  elif [ "$dc" != 0 ]; then
    serverended || echo "crewlet: this box's OpenCode gave no configuration documents (opencode api config.get, exit $dc), which say whether it took the run's own, with Crewlet's MCP server $bdn; fix that opencode or its configuration" >&2
    exit 1
  else case "$c" in *"$bdk"*) ;; *)
    echo "crewlet: this box's OpenCode did not take the run's own configuration: none of its documents (opencode api config.get) declares Crewlet's MCP server $bdn, which the run's tools go through; fix that opencode" >&2
    exit 1 ;; esac
  fi
fi
`)
	}
	return b.String()
}

// openCodeToolPrefix is how OpenCode names each tool of server name, less its
// `_<tool>`: every character outside `A-Za-z0-9_-` written `_`
// ([openCodeShadowCheck]).
func openCodeToolPrefix(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '_' || r == '-' || r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return r
		}
		return '_'
	}, name)
}

// jsonStringify spells s as JavaScript's JSON.stringify does, as OpenCode
// prints a server's name, not as encoding/json does: Go escapes `&`, `<`, `>`,
// U+2028 and U+2029, which JSON.stringify leaves literal, so such a
// name never matched and the run waited out [openCodeMCPWait]. JSON.stringify
// escapes exactly `"`, `\` and the control characters below U+0020, five in
// short form, the rest as `\u` and four lowercase hex digits. A byte that is
// not UTF-8 is U+FFFD, written as itself, as encoding/json put it in the
// config OpenCode read.
func jsonStringify(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, r)
				continue
			}
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// WriteConfig writes the run's OpenCode 2 configuration and returns its path
// ([Paths.OpenCodeConfig]). The script hands its content to the server as
// OPENCODE_CONFIG_CONTENT, which ranks above a repository's opencode.json and
// .opencode/ where OPENCODE_CONFIG ranks below (core/src/config.ts), so the
// repository's own loads beneath it. 2.0's format: a directly offered server,
// a remote one without OAuth and a last-match-wins rule list exist only there.
// No credential is written; a key rides the run env. Every entry the run owns
// states `disabled: false`, and a document switching the run's agent or
// Crewlet's server off refuses the run ([openCodePolicy]). Values are files ([openCodeValueFiles]); the plugins come last in
// `plugins`, after any `-<id>` removal beneath. Every path is under the work
// dir ([openCodeReferable]). Written every run: the script refuses to run
// without it.
func (o OpenCode) WriteConfig(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, _ Session,
	paths Paths) (string, error) {
	box = homeFiles(box)
	// So every run's configuration names a path under the work dir.
	if err := openCodeReferable(paths.WorkDir()); err != nil {
		return "", fmt.Errorf("executor: this box's home %q cannot be named in an OpenCode "+
			"run's configuration: %w; a local box's home is under providers.sandbox.local.state_dir, "+
			"which needs a path without such characters", paths.Home, err)
	}
	home, askErr := openCodeAsked(ctx, box, req, paths)
	if askErr != nil {
		return "", openCodeRefusal(req, askErr)
	}
	top := openCodeRulesOver(home.docs)
	cfg := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		// Sharing is disabled: a run's transcript is company work, and
		// OpenCode's share feature publishes it to a URL.
		"share": "disabled",
		// A harness that updates itself mid-run swaps the tool under the brief
		// between launch and result, needs network a box may not have, and
		// does both while a seat's turn is suspended waiting on it.
		"update": "disable",
		// 2.0 keeps a git snapshot of the working directory at every step,
		// for an undo a headless run never offers — on a large checkout a
		// copy of its tree per step, for nothing.
		"snapshots": false,
		// THE AGENT THE RUN IS, stated rather than inherited, for the
		// reason the permissions are: the turn cap below is set on an
		// agent, and an image whose own config named another default would
		// run the brief on an agent the cap never reached.
		"default_agent": openCodeAgent,
		// NO BACKGROUND SUMMARY. Within half the room left of its point (at
		// most 60,000 tokens), 2.3.2 sends a second model request beside the
		// step's, a compaction summary it keeps for later and writes nowhere
		// the export holds, so its tokens are spent and never counted. Off,
		// none goes out (measured); a compaction runs as it always does.
		"compaction": map[string]any{"background": false},
	}
	// NO AUTOMATIONS, whatever a home's or a repository's document beneath this
	// one says: OpenCode offers the run no scheduling tool and fires no schedule.
	openCodeAutomationsOff(cfg)
	// THE RUN'S MODEL FOR WHATEVER WORKS BESIDE IT, a session that OpenCode or a
	// plugin opens and names no model for. Left out, such a one asks the newest model
	// OpenCode has at hand, its own free hosted ones among them, or on 2.7.0 the one
	// the box's last conversation ran on: none that the entry named. Without the
	// entry's effort, which OpenCode gives no session that goes by this one.
	if req.Model != "" {
		cfg["model"] = req.Model
	}
	// THE RUN'S AGENT STATED ON, for the reason its servers are; a home's or a
	// repository's switching it off refuses the run instead ([openCodePolicy]).
	agent := map[string]any{"disabled": false}
	// THE RUN'S TURN CAP, as the agent's `steps` (Claude Code's --max-turns,
	// [ClaudeCode.Script]): the one bound on an executor's work, already
	// reconciled into Limits. Absent at zero, which is uncapped: OpenCode
	// refuses a step count below one.
	if req.Limits.MaxTurns > 0 {
		agent["steps"] = req.Limits.MaxTurns
	}
	var rules []map[string]string
	// THE ENTRY'S WEB DENIED IN THE PERMISSIONS TOO, the run's and its agent's,
	// beside the web tools' plugins taken out below: Code Mode's `execute`
	// fetches under the webfetch permission, and on 2.3.2 a repository's agent
	// rule allowing it outranked the run's own rules until the agent's denied
	// it as well.
	if req.WebDenied {
		rules = []map[string]string{
			{"action": "webfetch", "resource": "*", "effect": "deny"},
			{"action": "websearch", "resource": "*", "effect": "deny"},
		}
		top = append(top, openCodeRunRules("permissions", rules...)...)
	}
	cfg["permissions"] = openCodeRuleList(top)
	// THE TOOLS OF THE RUN'S OWN SERVERS ALLOWED LAST in its agent's rules,
	// over an `ask` of a person's: 2.3.2 reads an agent's rules after every
	// document's own, the run's included. A person's deny of them refuses the
	// run instead ([openCodePolicy]): without them a model's call answered "No
	// tool named" with the run exiting 0 (measured). A seat's other servers
	// stay a home's to deny.
	for _, name := range crewletServers(req.MCPServers) {
		rules = append(rules, map[string]string{"action": openCodeToolPrefix(name) + "_*", "resource": "*",
			"effect": "allow"})
	}
	if len(rules) > 0 {
		agent["permissions"] = rules
	}
	cfg["agents"] = map[string]any{openCodeAgent: agent}
	// NO PLUGIN, SEAT SKILL OR SERVER OF THE RUN'S A CONFIGURATION STOPS,
	// judged under the run's own rules ([openCodePolicy]).
	own := []string{paths.OpenCodeToolEnvPlugin(), paths.OpenCodeOverPlugin(), paths.OpenCodeCountPlugin(), paths.OpenCodeSessionsPlugin()}
	if req.Steer.Set() {
		own = append(own, paths.OpenCodeSteerPlugin())
	}
	var skillNames []string
	for _, s := range req.Skills {
		skillNames = append(skillNames, s.Listed())
	}
	if len(skillNames) > 0 {
		own = append(own, paths.OpenCodeSkillsPlugin())
	}
	if err := openCodePolicy(home, openCodeGiven{model: req.Model, servers: req.MCPServers, skills: skillNames, plugins: own, top: top,
		agent: openCodeRunRules("agents."+openCodeAgent+".permissions", rules...)}); err != nil {
		return "", openCodeRefusal(req, err)
	}
	values := &openCodeValueFiles{dir: paths.OpenCodeValues()}
	wired := openCodeWiring(sandbox.Wiring{MCPServers: req.MCPServers, Steer: req.Steer, Hold: req.Hold,
		SkillLoads: req.SkillLoads}, req.Steer.Set(), len(req.Skills) > 0, values)
	// AND THE SAME VALUES UNDER THE JOB'S OTHER BRIDGE TOKEN, for a session
	// the script starts in place of the continued one
	// ([sandbox.RunRequest.FreshWiring], [openCodeSessionGate]): the same
	// references in the one order, written beside the first set, so one
	// configuration serves either session, and a wiring that would need two is
	// refused.
	var fresh *openCodeValueFiles
	if f := req.FreshWiring; f != nil {
		fresh = &openCodeValueFiles{dir: paths.OpenCodeValues()}
		rewired := openCodeWiring(*f, req.Steer.Set(), len(req.Skills) > 0, fresh)
		if !reflect.DeepEqual(rewired, wired) || len(fresh.files) != len(values.files) ||
			f.Steer.Set() != req.Steer.Set() || (f.Hold != "") != (req.Hold != "") || f.SkillLoads.Set() != req.SkillLoads.Set() {
			return "", errors.New("executor: the run's two wirings, for the session it continues and for " +
				"one of its own, are not the same configuration, so the run cannot be wired to whichever " +
				"session its box starts")
		}
	}
	if wired.servers != nil {
		cfg["mcp"] = map[string]any{"servers": wired.servers}
	}
	// OPENCODE DESKTOP'S BROWSER PLUGIN OUT OF EVERY RUN, first: a headless run
	// has no Desktop to attach, so its tools are denied anyway, and it names
	// its namespace `browser`, under whose description 2.3.2 listed a seat's
	// browser server's tools in Code Mode's catalogue. Out, that line names
	// the server and its count alone, and nothing else in a request changes,
	// with a browser server or without (measured on 2.3.2).
	plugins := []any{"-opencode.browser"}
	// THE PLUGIN THAT TELLS THE RUN'S SESSIONS FROM OTHERS, before those that ask it.
	if err := box.WriteFile(ctx, paths.OpenCodeSessionsPlugin()+"/"+openCodeSteerEntry, openCodeSessionsPlugin); err != nil {
		return "", fmt.Errorf("executor: writing the plugin that tells an OpenCode run's sessions from others: %w", err)
	}
	plugins = append(plugins, map[string]any{"package": paths.OpenCodeSessionsPlugin(),
		"options": map[string]string{"file": paths.OpenCodeSpent()}})
	if req.Steer.Set() {
		if err := box.WriteFile(ctx, paths.OpenCodeSteerPlugin()+"/"+openCodeSteerEntry, openCodeSteerPlugin); err != nil {
			return "", fmt.Errorf("executor: writing OpenCode's notes plugin: %w", err)
		}
		plugins = append(plugins, map[string]any{
			"package": paths.OpenCodeSteerPlugin(),
			"options": map[string]string{"url": wired.steer},
		})
	}
	// THE RUN'S OWN SKILLS, in a directory its `skills` names (an entry
	// OpenCode adds to every other document's), and the plugin reporting each
	// load to the bridge, with the skill route as its one option
	// ([writeOpenCodeSkills], opencode_skills.js). The checkouts' skills in a
	// directory of their own beside them ([OpenCode.checkoutHome]).
	skills := []string{paths.OpenCodeCheckoutSkills()}
	if len(req.Skills) > 0 {
		if err := writeOpenCodeSkills(ctx, box, req.Skills, paths); err != nil {
			return "", err
		}
		skills = append([]string{paths.OpenCodeSkills()}, skills...)
		if err := box.WriteFile(ctx, paths.OpenCodeSkillsPlugin()+"/"+openCodeSteerEntry, openCodeSkillsPlugin); err != nil {
			return "", fmt.Errorf("executor: writing OpenCode's skill-load plugin: %w", err)
		}
		plugins = append(plugins, map[string]any{
			"package": paths.OpenCodeSkillsPlugin(),
			"options": map[string]string{"url": wired.skills},
		})
	}
	cfg["skills"] = skills
	// THE CHECKOUTS PLUGIN, where the box holds the helper and no document
	// keeps it from loading, which then refuses nothing ([writeOpenCodeCheckouts]).
	checkouts, checkoutsErr := writeOpenCodeCheckouts(ctx, box, req, paths,
		openCodePluginStopped(home, paths.OpenCodeCheckoutsPlugin()), wired.hold != "")
	if checkoutsErr != nil {
		return "", checkoutsErr
	}
	if checkouts != nil {
		plugins = append(plugins, checkouts)
	}
	// THE ENTRY'S WEB TOOLS OFF where it denies them, as its runs on the engine
	// host have none: their plugins taken out, which on 2.3.2 left webfetch
	// and websearch unregistered for the run and every subagent, an agent of
	// the repository's own allowing them included. A repository's `plugins`
	// naming them again does not bring them back.
	if req.WebDenied {
		plugins = append(plugins, "-opencode.tool.webfetch", "-opencode.tool.websearch")
	}
	// THE COUNT PLUGIN, on every run, counting each request its server answers,
	// a subagent's included ([openCodeCountCounter]). Only a capped run is ended
	// where its count cannot be written.
	if err := box.WriteFile(ctx, paths.OpenCodeCountPlugin()+"/"+openCodeSteerEntry, openCodeCountPlugin); err != nil {
		return "", fmt.Errorf("executor: writing OpenCode's count plugin: %w", err)
	}
	plugins = append(plugins, map[string]any{
		"package": paths.OpenCodeCountPlugin(),
		"options": map[string]any{"file": paths.OpenCodeCount(), "lost": paths.OpenCodeRequestLost(),
			"web": paths.OpenCodeWebUsed(), "capped": req.Limits.MaxTurns > 0},
	})
	// THE PLUGIN THAT SAYS THE RUN IS OVER though a background shell still
	// runs, on every run ([openCodeOver]), asking the engine through the note
	// helper where the run does.
	if err := box.WriteFile(ctx, paths.OpenCodeOverPlugin()+"/"+openCodeSteerEntry, openCodeOverPlugin); err != nil {
		return "", fmt.Errorf("executor: writing the plugin that says an OpenCode run is over: %w", err)
	}
	if err := box.WriteFile(ctx, paths.OpenCodeOverPlugin()+"/"+holdClientFile, holdClient); err != nil {
		return "", fmt.Errorf("executor: writing the hold client of the plugin that says an OpenCode run is over: %w", err)
	}
	plugins = append(plugins, map[string]any{"package": paths.OpenCodeOverPlugin(),
		"options": openCodeOverOptions(paths, wired.hold, req.Limits.MaxTurns)})
	// AND ON EVERY RUN THE PLUGIN THAT KEEPS [openCodeHarnessEnv] OUT OF THE
	// COMMANDS ITS MODEL RUNS (opencode_toolenv.js), last.
	if err := box.WriteFile(ctx, paths.OpenCodeToolEnvPlugin()+"/"+openCodeSteerEntry, openCodeToolEnvPlugin); err != nil {
		return "", fmt.Errorf("executor: writing OpenCode's tool-environment plugin: %w", err)
	}
	cfg["plugins"] = append(plugins, map[string]any{
		"package": paths.OpenCodeToolEnvPlugin(),
		"options": map[string]any{"names": openCodeHarnessEnv, "restores": openCodeRestores},
	})
	// AND NOT A PACKAGE THAT DID NOT COME, which would hold the run's first request while
	// OpenCode asks for it again (opencodeplugins.go).
	if len(home.denied) > 0 {
		cfg["policies"] = openCodeRuleList(openCodeDenied(home.denied, home.plugins))
	}
	if err := writeOpenCodeMissing(ctx, box, paths, home.missing); err != nil {
		return "", err
	}
	for _, v := range values.files {
		if err := box.WriteFile(ctx, v.path, []byte(v.value)); err != nil {
			return "", fmt.Errorf("executor: writing a value of OpenCode's configuration: %w", err)
		}
	}
	if fresh != nil {
		for _, v := range fresh.files {
			at := paths.OpenCodeValuesFresh() + strings.TrimPrefix(v.path, paths.OpenCodeValues())
			if err := box.WriteFile(ctx, at, []byte(v.value)); err != nil {
				return "", fmt.Errorf("executor: writing a value of OpenCode's configuration for a "+
					"session of the run's own: %w", err)
			}
		}
	}
	// THE SYSTEM TEXT AS AN INSTRUCTION FILE: OpenCode has no flag adding to
	// its system prompt, but appends each instruction file (a global or
	// project AGENTS.md, each `instructions` entry) after its agent's own
	// prompt. An `instructions` entry because entries are ADDITIVE across
	// documents, where writing the global AGENTS.md would overwrite an
	// operator's, in a directory the image decides; rewritten every run, so a
	// reused box carries no old entry. ABSOLUTE, since a relative entry is
	// matched walking up from the working directory. TOLD OF NOTES on a run
	// wired to them ([withNoteInstruction]). The checkouts' sections after
	// it, a file OpenCode skips while the gate has written none
	// ([OpenCode.checkoutHome]).
	system := req.System
	if req.Steer.Set() {
		system = withNoteInstruction(system, o.NoteInstruction())
	}
	instructions := []string{paths.OpenCodeCheckoutSections()}
	if system != "" {
		if err := box.WriteFile(ctx, paths.System(), []byte(system)); err != nil {
			return "", fmt.Errorf("executor: writing the system prompt: %w", err)
		}
		instructions = append([]string{paths.System()}, instructions...)
	}
	cfg["instructions"] = instructions
	blob, err := openCodeJSON(cfg)
	if err != nil {
		return "", err
	}
	if err := box.WriteFile(ctx, paths.OpenCodeConfig(), blob); err != nil {
		return "", fmt.Errorf("executor: writing OpenCode's configuration: %w", err)
	}
	return paths.OpenCodeConfig(), nil
}

// openCodeJSON is v as the configuration's text: indented, and with `&`, `<`
// and `>` written as themselves. OpenCode finds a `{file:<path>}` reference in
// the TEXT, before it parses it ([openCodeReferable]), so a path encoding/json
// escaped for HTML — `&` as `\u0026` — would name a file that is not there.
func openCodeJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("executor: rendering OpenCode's configuration: %w", err)
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// openCodeAgent is the OpenCode agent a run runs as: `build`, the harness's
// default primary agent, with every tool. Its config, `agents.<name>`, carries
// the run's turn cap as `steps`.
const openCodeAgent = "build"

// openCodeValueFiles is the values a run's configuration names by reference:
// each MCP server's url, header value and environment value and each plugin's
// route, one file apiece under [Paths.OpenCodeValues], named `v1`, `v2`, … in
// the configuration's order, so the same request writes the same files.
// OpenCode replaces `{file:<path>}` with the file's content, TRIMMED of edge
// whitespace and JSON-escaped (core/src/config/variable.ts), which only an
// environment value can lose. A missing file reads as empty, warned of only in
// OpenCode's own log, so the files are written before the configuration.
type openCodeValueFiles struct {
	dir   string
	files []openCodeValueFile
}

// openCodeValueFile is one value and the file it is written to.
type openCodeValueFile struct{ path, value string }

// ref is the reference naming value's file, which it records for writing.
// Every file is the directory and `v<n>` in it, and [OpenCode.WriteConfig]
// already held the work directory above it to what a reference can carry.
func (v *openCodeValueFiles) ref(value string) string {
	path := v.dir + "/v" + strconv.Itoa(len(v.files)+1)
	v.files = append(v.files, openCodeValueFile{path: path, value: value})
	return "{file:" + path + "}"
}

// openCodeWired is the part of a run's configuration that names the job's bridge
// endpoint, every value a reference into its value files: its MCP servers
// ([openCodeMCP]), nil for none, and the references to the notes, skill-load and
// hold routes its plugins post to, "" for a route it has not.
type openCodeWired struct {
	servers             map[string]any
	steer, skills, hold string
}

// openCodeWiring is w as a run's configuration names it ([openCodeWired]), its
// values recorded in values in the configuration's one order: servers by name,
// then the notes route where steer, the skill-load route where skills, and the
// hold route where w has one.
// The same order for the run's own wiring and the one under the job's other
// bridge token ([sandbox.RunRequest.FreshWiring]), so a reference of either
// names the same file and the script can hand either set to one configuration.
func openCodeWiring(w sandbox.Wiring, steer, skills bool, values *openCodeValueFiles) openCodeWired {
	var out openCodeWired
	if len(w.MCPServers) > 0 {
		out.servers = openCodeMCP(w.MCPServers, values)
	}
	if steer {
		out.steer = values.ref(w.Steer.URL)
	}
	if skills {
		out.skills = values.ref(w.SkillLoads.URL)
	}
	if w.Hold != "" {
		out.hold = values.ref(w.Hold)
	}
	return out
}

// openCodeReferable is nil where `{file:<path>}` names path, and any path
// below it, to OpenCode as itself, and otherwise says why not. OpenCode
// replaces every `{env:…}` and then `{file:…}` in the configuration's text
// before parsing it, and resolves a relative path against the checkout, so a
// path is named only where it is absolute, holds no brace, and is carried by
// the JSON text as itself: no `"`, `\`, control character, U+2028 or U+2029,
// which the text holds escaped, and nothing that is not UTF-8, which it holds
// as U+FFFD.
func openCodeReferable(path string) error {
	if !strings.HasPrefix(path, "/") {
		return fmt.Errorf("the path %q is not absolute", path)
	}
	if strings.ContainsAny(path, "{}") {
		return fmt.Errorf("the path %q holds a brace, which opens or ends a reference", path)
	}
	ref := "{file:" + path + "}"
	if text, err := openCodeJSON(ref); err != nil || string(text) != `"`+ref+`"` {
		return fmt.Errorf("the path %q holds a character the configuration's text cannot "+
			"carry as itself", path)
	}
	return nil
}

// openCodeMCP translates the generic launch specs into OpenCode 2's schema, every value a
// reference to a value file ([openCodeValueFiles]). THE ENGINE'S OWN TOOLS ARE OFFERED DIRECTLY
// (`codemode: false`, [sandbox.MCPServer.AlwaysLoaded]); every other server is left to Code Mode,
// OpenCode's default, one `execute` tool searching the rest, each call still its own MCP call the
// bridge decides and records. So submit_work and ask_and_wait are `crewlet_<tool>` on every model.
// A REMOTE SERVER NEVER STARTS OAUTH: a headless run has nobody to complete it, and the bridge's
// token is in its URL path. EVERY SERVER IS ON ([OpenCode.WriteConfig]) AND STATES ITS OWN LIMITS,
// in milliseconds: one unstated is the `mcp.timeout` of the box's own documents, where 1 ms cost a
// run its tools ([openCodeServerStart]). `timeout.execution` only where the engine sets a wait
// ([sandbox.MCPServer.CallTimeout]): OpenCode cancels a call past it whatever progress flows, and
// unset waits twelve hours.
func openCodeMCP(servers map[string]sandbox.MCPServer, values *openCodeValueFiles) map[string]any {
	out := make(map[string]any, len(servers))
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		s := servers[name]
		entry := map[string]any{"disabled": false}
		if s.AlwaysLoaded {
			entry["codemode"] = false
		}
		start := waitMillis(cmp.Or(s.StartTimeout, openCodeServerStart))
		timeout := map[string]any{"startup": start, "catalog": start}
		if ms := waitMillis(s.CallTimeout); ms > 0 {
			timeout["execution"] = ms
		}
		entry["timeout"] = timeout
		if s.Transport == sandbox.TransportHTTP {
			entry["type"] = "remote"
			entry["url"] = values.ref(s.URL)
			entry["oauth"] = false
			if len(s.Headers) > 0 {
				entry["headers"] = openCodeRefs(s.Headers, values)
			}
			out[name] = entry
			continue
		}
		// ONE ARGV, not a command and its arguments: this harness takes the
		// whole invocation as a single array.
		cmd := make([]string, 0, len(s.Args)+1)
		if s.Command != "" {
			cmd = append(cmd, s.Command)
		}
		for _, a := range s.Args {
			if a != "" {
				cmd = append(cmd, a)
			}
		}
		entry["type"] = "local"
		entry["command"] = cmd
		if len(s.Env) > 0 {
			entry["environment"] = openCodeRefs(s.Env, values)
		}
		out[name] = entry
	}
	return out
}

// openCodeRefs is a header or environment map with every value a reference to
// its file, taken in key order.
func openCodeRefs(m map[string]string, values *openCodeValueFiles) map[string]string {
	out := make(map[string]string, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		out[k] = values.ref(m[k])
	}
	return out
}

// Output is where OpenCode writes: its stdout IS its event stream, from which
// its result is derived, and the stream is the result file the clear removes,
// so a reused box never shows a job another's. Its brief arrives on stdin
// ([Output.BriefOnStdin]). The done marker is the end of a run, as for every
// harness: 2.0 against the script's own server exits when its session does,
// and the script after it. A stream's end is never read as the end, which
// would collect a run before its script added the usage and wrote back the
// login.
func (OpenCode) Output(paths Paths) Output {
	return Output{Stdout: paths.Result(), Events: true, BriefOnStdin: true}
}

// openCodeRouting is every variable 2.3.2's provider plugins and its catalogue's
// addresses take a part of where a model's calls go from: an Azure resource, a
// cloud's region, project or profile and its file, a Cloudflare account and
// gateway, and the hosts of Databricks, Snowflake, Neon and GitLab; and
// ANTHROPIC_BASE_URL, for its claude-agent provider, the box's Claude Code. The
// provider is the one its model names
// ([harnessprofile.Profile.ModelNamesProvider]), and any credential-named variable
// signs it in (env_sign_in). No other provider's address moves by one: with no
// network, ANTHROPIC_BASE_URL, OPENAI_BASE_URL and OPENROUTER_BASE_URL at a
// stand-in, its models still dialled their own hosts.
var openCodeRouting = routes(roleEndpoint,
	"ANTHROPIC_BASE_URL", "AWS_CONFIG_FILE", "AWS_DEFAULT_REGION", "AWS_PROFILE", "AWS_REGION",
	"AZURE_COGNITIVE_SERVICES_RESOURCE_NAME", "AZURE_RESOURCE_NAME", "CLOUDFLARE_ACCOUNT_ID", "CLOUDFLARE_GATEWAY_ID",
	"DATABRICKS_HOST", "GCLOUD_PROJECT", "GCP_PROJECT", "GITLAB_INSTANCE_URL", "GOOGLE_CLOUD_LOCATION", "GOOGLE_CLOUD_PROJECT",
	"GOOGLE_VERTEX_LOCATION", "GOOGLE_VERTEX_PROJECT", "NEON_AI_GATEWAY_BASE_URL", "SNOWFLAKE_ACCOUNT",
	"VERTEX_LOCATION")

// routing answers [router] with [openCodeRouting].
func (OpenCode) routing() []routeVar { return openCodeRouting }

// Pins is nothing: OpenCode compacts near its model's own window, and its run's
// layout is written into its configuration ([OpenCode.WriteConfig]).
func (OpenCode) Pins(context.Context, sandbox.RunRequest, Paths) []Pinned { return nil }

// Events is a new decoder for one stream, read whole or followed ([Decoder]).
func (OpenCode) Events() Decoder { return &openCodeEvents{} }

// Parse decodes a whole stream already in hand: the result of a run whose
// result IS its stream.
//
// The run's tokens and price come from the session's usage report the script
// appends ([openCodeUsageEvent]), and stay ZERO where there is none, never
// estimated: a reader cannot tell an invented number in the spend rollup.
func (OpenCode) Parse(stdout []byte) sandbox.Result {
	return decodeAll(&openCodeEvents{}, stdout)
}

// openCodeEvent is the part of one stream event this runner reads, and no
// more: the event carries the tool's whole state, its output included, which a
// map of every field would hold several times over. DECODED LOOSELY, a field
// whose type a release changed skipped rather than the event lost
// ([decodeOpenCodeEvent]), since a box runs whatever the operator's image has.
type openCodeEvent struct {
	Type  string          `json:"type"`
	Tool  string          `json:"tool"`
	Name  string          `json:"name"`
	Error json.RawMessage `json:"error"`
	Part  struct {
		// MessageID is the message the part belongs to: each step of a
		// run is a message of its own.
		MessageID string          `json:"messageID"`
		Tool      string          `json:"tool"`
		Text      string          `json:"text"`
		Reason    string          `json:"reason"`
		Input     json.RawMessage `json:"input"`
		State     struct {
			Status string          `json:"status"`
			Error  string          `json:"error"`
			Output string          `json:"output"`
			Input  json.RawMessage `json:"input"`
			// Metadata names the session a `subagent` call started.
			Metadata struct {
				Metadata struct {
					SessionID string `json:"sessionID"`
					// Exit is what a shell's command exited with, Truncated
					// whether its output is shown by its end alone, and Status
					// `running` where the call left it so, as ShellID.
					Exit      int    `json:"exit"`
					Truncated bool   `json:"truncated"`
					Status    string `json:"status"`
					ShellID   string `json:"shellID"`
				} `json:"metadata"`
			} `json:"metadata"`
			// Time is when the call started and ended, in Unix ms.
			Time struct {
				Start int64 `json:"start"`
				End   int64 `json:"end"`
			} `json:"time"`
		} `json:"state"`
	} `json:"part"`
	// Report is the session's own report, on the line a continued run's
	// script adds before the run ([openCodeUsageBefore]).
	Report *openCodeReport `json:"report"`
	// Session and Sessions are the run's session and its server's sessions,
	// on the line the script adds once the run ended ([openCodeUsageEvent]).
	Session  string            `json:"session"`
	Sessions *openCodeSessions `json:"sessions"`
	// Spent is what one session spent in the run's server ([openCodeSpentEvent]).
	Spent *openCodeSpent `json:"spent"`
	// Jobs are what a main agent that stopped still waits on
	// ([openCodeWaitEvent]).
	Jobs []struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
	} `json:"jobs"`
	// Notes are what the engine has to say of the run before OpenCode starts
	// ([openCodePluginsEvent]).
	Notes []string `json:"notes"`
	// Answer is the jobs the server listed as the script ended the client
	// ([openCodeJobsEvent]).
	Answer struct {
		Data []struct {
			ID      string `json:"id"`
			Kind    string `json:"kind"`
			Command string `json:"command"`
		} `json:"data"`
	} `json:"answer"`
}

// openCodeWaitEvent is the line OpenCode prints once its main agent stops with
// work in the background: each sub-agent still at work, by its session (measured
// on 2.3.2). It ends the run only once none is left, and prints no line that
// would repeat its last ([openCodeEvents.settled]).
const openCodeWaitEvent = "background_wait"

// openCodeReport is `opencode api session.get`'s answer, a session's totals.
type openCodeReport struct {
	Data openCodeTotals `json:"data"`
}

// openCodeSessions is `opencode api session.list`'s answer: sessions, each
// with its totals ([openCodeUsageEvent]).
type openCodeSessions struct {
	Data []openCodeTotals `json:"data"`
}

// openCodeTotals is the part of a session a result reads: its id, the session
// it is a child of, the price OpenCode put on it, and its token totals across
// its steps.
//
// `output` is the VISIBLE text alone: 2.0 subtracts the reasoning tokens from
// the provider's output count and reports them beside it, and every provider
// bills them as output — so the result's output is the two added back. `input`
// is the prompt NOT served from the cache, the cache's two shares reported
// beside it, so the result's whole prompt count is the three added.
type openCodeTotals struct {
	ID       string  `json:"id"`
	ParentID string  `json:"parentID"`
	Cost     float64 `json:"cost"`
	// Outcome is how the session's last work ended, and Time when it last
	// changed, began work and settled, in Unix ms ([openCodeTotals.stopped]).
	Outcome string `json:"outcome"`
	Time    struct {
		Updated int64 `json:"updated"`
		Busy    int64 `json:"busy"`
		Idle    int64 `json:"idle"`
	} `json:"time"`
	Tokens struct {
		Input     int `json:"input"`
		Output    int `json:"output"`
		Reasoning int `json:"reasoning"`
		Cache     struct {
			Read  int `json:"read"`
			Write int `json:"write"`
		} `json:"cache"`
	} `json:"tokens"`
}

// add adds o's price and tokens to t's.
func (t *openCodeTotals) add(o openCodeTotals) {
	t.Cost += o.Cost
	t.Tokens.Input += o.Tokens.Input
	t.Tokens.Output += o.Tokens.Output
	t.Tokens.Reasoning += o.Tokens.Reasoning
	t.Tokens.Cache.Read += o.Tokens.Cache.Read
	t.Tokens.Cache.Write += o.Tokens.Cache.Write
}

// openCodeRunUsage is what the run whose session is sid spent, from its
// server's sessions: that session's totals and those of every session under
// it, a subagent's child included, each once. The walk is bounded by the
// list, itself at most [openCodeTreeSessions]. Where the spend is unknown
// (the session not listed) or may be short (a full list, whatever its oldest
// entry: a session another wrote to while this run worked stands before one of
// the run's, so nothing in the list says none of the run's lies past it), it
// says why ([openCodeEvents.spendGap]) and, for the transcript, in words; else
// "", "". Beside it, the ids of those sessions, and of those of them that were
// stopped ([openCodeTotals.stopped]).
func openCodeRunUsage(sid string, sessions []openCodeTotals) (report *openCodeReport, ids, stopped []string, why types.SpendGapWhy, note string) {
	children := map[string][]openCodeTotals{}
	var run *openCodeTotals
	for i, s := range sessions {
		if s.ID == sid && run == nil {
			run = &sessions[i]
		}
		if s.ParentID != "" {
			children[s.ParentID] = append(children[s.ParentID], s)
		}
	}
	if run == nil {
		return nil, nil, nil, types.SpendWhySessionUnlisted, fmt.Sprintf("this run's session %s was not among the %d "+
			"sessions its server listed", sid, len(sessions))
	}
	report, ids = &openCodeReport{Data: *run}, []string{sid}
	if run.stopped() {
		stopped = append(stopped, sid)
	}
	seen := map[string]bool{sid: true}
	for queue := []string{sid}; len(queue) > 0; queue = queue[1:] {
		for _, c := range children[queue[0]] {
			if !seen[c.ID] {
				seen[c.ID], ids = true, append(ids, c.ID)
				report.Data.add(c)
				if c.stopped() {
					stopped = append(stopped, c.ID)
				}
				queue = append(queue, c.ID)
			}
		}
	}
	if len(sessions) >= openCodeTreeSessions {
		return report, ids, stopped, types.SpendWhySessionsPastList, fmt.Sprintf("this run's sessions may run past the %d "+
			"its server listed, so it is charged what those spent", len(sessions))
	}
	return report, ids, stopped, "", ""
}

// openCodeInput is the part of a tool call's input a transcript line names.
type openCodeInput struct {
	Command     string `json:"command"`
	FilePath    string `json:"filePath"`
	Path        string `json:"path"`
	Pattern     string `json:"pattern"`
	Description string `json:"description"`
}

// decodeOpenCodeEvent reads one line as an event, or reports that it is not
// one: a line that is not a JSON object, or a partial one — the stream is
// flushed live and a read can end mid-line, and the next read has it whole.
//
// A TYPE MISMATCH IS NOT A LOST EVENT: encoding/json skips a field whose value
// does not fit its Go type, decodes the rest and reports the first mismatch,
// so the mismatch is ignored and the event kept.
func decodeOpenCodeEvent(line []byte) (openCodeEvent, bool) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return openCodeEvent{}, false
	}
	var ev openCodeEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		var mismatch *json.UnmarshalTypeError
		if !errors.As(err, &mismatch) {
			return openCodeEvent{}, false
		}
	}
	return ev, true
}

// openCodeEvents decodes one stream into the answer and a readable transcript,
// read whole or followed across reads ([Decoder]).
//
// THE ANSWER IS THE LAST MESSAGE'S TEXT, never every step's joined: each step
// is a message of its own (`part.messageID`), and a run handed a note after
// answering answers again in a later step, the stream showing no event for the
// note. Joined, the result held the superseded answer and any narration. The
// transcript keeps every step's text, and the result prefers the run's report
// anyway ([Paths.Findings]).
type openCodeEvents struct {
	undecidedLines

	// countLost says the count plugin ended the server for a count it could
	// not write ([openCodeCountLostEvent]).
	countLost bool

	subagentLedger
	backgroundShells
	// waited is whether the main agent has stopped with sub-agents open, and
	// woken whether it took a step since, so one of them may have ended.
	// stepping is whether its latest step has not finished, and presumed is
	// whether those open are only taken to be at work, no wait line having said
	// so since it last stopped ([openCodeEvents.settled]).
	waited, woken, stepping, presumed bool

	// answers is the text of the latest message that produced any, in
	// order, and message that message's id. A text event that names no
	// message belongs to the latest one: only a message that names itself
	// and differs ends it, so a stream that names none is read whole.
	// answerBytes is what answers hold joined, and answerDropped what the
	// message wrote past [openCodeEvents.bound], counted rather than kept.
	answers       []string
	message       string
	answerBytes   int
	answerDropped int
	// readBound is the most of the answer, or of the plain output, kept:
	// [sandbox.MaxFileBytes], what a run's report is read to whatever the
	// harness wrote it as, where zero; a test lowers it.
	readBound  int
	transcript transcriptLines
	// seq numbers the run's tool calls ([activityline]).
	seq int
	// errText is the last error the stream carried, and errEvent its event
	// whole, by whose `error.type` a spent plan is told ([sandbox.Result.Event]).
	errText, errEvent string
	// overflowed is whether the last error the stream carried is OpenCode's
	// own for a conversation past its model's context.
	overflowed bool
	sawEvent   bool
	sawLine    bool
	// began is whether the script started the client ([openCodeBeganEvent]).
	began bool
	// ended is whether the newest step ended the run ([openCodeEvents.Ended]).
	ended bool
	// steps is each message a step_start or step_finish named: one model
	// request each ([openCodeEvents.Requests]).
	steps idSet

	// usage is the run's totals, its session's and every one under it, when
	// the script printed them, listed the ids of those sessions
	// ([openCodeRunUsage]), and usageBefore the session's report a continued
	// run's script printed before the run took it up ([openCodeUsageBefore]).
	usage, usageBefore *openCodeReport
	listed             []string
	// usageShort is why the sessions listed fall short of the run's
	// ([openCodeRunUsage]), "" where they hold it whole.
	usageShort types.SpendGapWhy
	// spent is what the server's sessions spent that the list will not give as
	// the run's ([openCodeEvents.spentLine]).
	spent []openCodeSpent
	// stopped is the run's sessions that were stopped at work, and newest
	// what the script read of each one's newest request
	// ([openCodeEvents.cutShort]).
	stopped []string
	newest  map[string]openCodeNewest
	// beforeUnread is whether a continued run's report before it could not be
	// read ([openCodeUsageBeforeUnread]).
	beforeUnread bool

	// plain is the output while no event has been seen: a run that printed its
	// answer as text, not the event stream, whose whole output is then the
	// answer (its exit status, not this decoder, says whether it failed). Held
	// to [openCodeEvents.bound], what lies past it counted rather than kept.
	plain        strings.Builder
	plainDropped int64

	// following is a decoder read through Entries, which keeps neither
	// the answer nor the plain output a Result would need: a live reading
	// holds it for as long as somebody watches.
	following bool

	// named is every message the run's events name (`part.messageID`), so the
	// measure of the session's newest request says whether the run made it
	// ([openCodeEvents.contextLine]): kept only while no live reading follows the
	// stream, which never asks it and holds the decoder as long as somebody
	// watches.
	named idSet

	// measured is the measure of the session's newest request as the pages
	// of its message list read it, and why there is none where there is none;
	// read whether the reading is over, a figure found or a reason to stop
	// met; and pages how many pages it has read ([openCodeEvents.contextLine]).
	measured contextRead
	read     bool
	pages    int
}

// Entries implements [Decoder].
func (d *openCodeEvents) Entries(end bool) []string {
	d.following = true
	d.answers = nil
	d.named = idSet{}
	d.plain.Reset()
	return d.transcript.take(end)
}

func (d *openCodeEvents) Line(line []byte) {
	if len(bytes.TrimSpace(line)) == 0 {
		return
	}
	ev, ok := decodeOpenCodeEvent(line)
	if ok && ev.Type == openCodeBeganEvent {
		// The script's, and no output of the harness's.
		d.began = true
		return
	}
	if ok && ev.Type == openCodePluginsEvent { // the engine's
		for _, note := range ev.Notes {
			d.transcript.add(activityline.Words(activityline.TagNote, note))
		}
		return
	}
	if ok && ev.Type == openCodeSpentEvent { // a plugin's of ours
		d.spentLine(ev.Spent)
		return
	}
	d.sawLine = true
	if !ok {
		if !d.sawEvent {
			d.keepPlain(line)
		}
		return
	}
	if !d.sawEvent {
		// The first event: whatever plain text came before it was a banner,
		// not an answer.
		d.sawEvent = true
		d.plain.Reset()
		d.plainDropped = 0
	}
	if id := ev.Part.MessageID; id != "" && !d.following {
		d.named.add(id)
	}
	switch ev.Type {
	case "step_start":
		d.ended, d.woken, d.stepping = false, d.waited, true
		d.step(ev.Part.MessageID)
	case "step_finish":
		d.ended, d.stepping = ev.Part.Reason != openCodeStepCalls, false
		if d.ended {
			// THE WAIT LINE AFTER NAMES THOSE AT WORK, and says who was heard. None
			// comes where it would repeat the last (measured on 2.3.2), where none
			// works, nor before a note's step.
			d.waited, d.woken, d.presumed = true, false, d.open.len() > 0
		}
		d.step(ev.Part.MessageID)
	case "text":
		if chunk := strings.TrimSpace(ev.Part.Text); chunk != "" {
			if !d.following {
				d.answer(ev.Part.MessageID, chunk)
			}
			d.transcript.said(chunk)
		}
	case openCodeWaitEvent:
		var agents []string
		for _, job := range ev.Jobs {
			if job.Kind == "subagent" {
				agents = append(agents, job.ID)
			}
		}
		// A STEP THAT BEGAN AND NEVER FINISHED FAILED, and answered none of
		// those that ended before it (measured on 2.3.2).
		var unheard []string
		for id := range d.open.m {
			if d.stepping && !slices.Contains(agents, id) {
				unheard = append(unheard, id)
			}
		}
		d.openCodeWaits(append(agents, unheard...))
		for _, id := range unheard {
			d.subagentEnds(id, false)
		}
		d.waited, d.stepping = true, false
	case "tool_use":
		if firstNonBlank(ev.Part.Tool, ev.Tool) == "subagent" {
			id := ev.Part.State.Metadata.Metadata.SessionID
			d.subagentStarted(id)
		}
		d.seq++
		d.tool(d.seq, ev)
	case "error":
		d.ended = true
		d.errText, d.errEvent = errorText(ev.Error), boundedEvent(line)
		d.overflowed = openCodeContextOverflow(ev.Error)
		d.transcript.add(activityline.Words(activityline.TagError, d.errText))
	case openCodeShellEvent:
		d.shellEnded(line)
	case openCodeUnheardEvent:
		d.subagentUnheard(ev.Session)
	case openCodeJobsEvent:
		// A SUBAGENT AMONG THEM is said by its session's outcome
		// ([openCodeEvents.settled]).
		for _, job := range ev.Answer.Data {
			if job.Kind == "shell" {
				d.shellStopped(job.ID, job.Command)
			}
		}
	case openCodeUsageEvent:
		if ev.Sessions != nil {
			var note string
			if d.usage, d.listed, d.stopped, d.usageShort, note = openCodeRunUsage(ev.Session, ev.Sessions.Data); note != "" {
				d.transcript.add(activityline.Words(activityline.TagNote, note))
			}
			d.settled()
		}
	case openCodeStoppedEvent:
		d.stoppedLine(line)
	case openCodeUsageBefore:
		if ev.Report != nil {
			d.usageBefore = ev.Report
		}
	case openCodeUsageBeforeUnread:
		d.beforeUnread = true
	case openCodeContextEvent:
		d.contextLine(line)
	case openCodeCountLostEvent:
		d.countLost = true
		d.transcript.add(activityline.Words(activityline.TagError, openCodeCountLostWords))
	}
}

// contextLine reads one of the lines a run's script adds of its session's message
// list ([openCodeContext]), in order: the first message of the pages that
// measured a prompt is the figure ([measuredPrompt]), the run's own where its
// events named it, and the reading is over; a marker of a page past the
// pages' budget, and a line or a page that does not decode, end it with none,
// since the page it stands for may hold the figure and a later page's would
// then be an older request's. A live reading reads none of it.
//
// A PAGE A MESSAGE AT A TIME ([eachElement]), each decoded by its keys exactly
// as written ([threadDecoding]) into the few values the measure reads
// ([openCodeMeasuredWire]), and never its content.
func (d *openCodeEvents) contextLine(line []byte) {
	if d.following || d.read {
		return
	}
	var w struct {
		Page    json.RawMessage `json:"page"`
		Skipped json.RawMessage `json:"skipped"`
	}
	if err := wireDecode(line, &w); err != nil {
		d.endContext(contextRead{why: "a line of the session's message list the run's script printed does " +
			"not decode: " + err.Error(), failed: true})
		return
	}
	if w.Skipped != nil {
		d.endContext(contextRead{why: fmt.Sprintf("a page of the session's message list of %s was past the %s "+
			"the pages may put into the run's stream, so it and every older one went unread",
			humanSize(looseInt(w.Skipped)), humanSize(openCodeContextBytes))})
		return
	}
	d.pages++
	n, own, found, err := d.page(w.Page)
	switch {
	case err != nil:
		d.endContext(contextRead{why: fmt.Sprintf("page %d of the session's message list does not decode: %v",
			d.pages, err), failed: true})
	case found:
		d.endContext(contextRead{measure: sandbox.RequestMeasure{Tokens: n, Own: own}})
	}
}

// errFigureFound stops the walk of a page at its first message that measured a
// prompt ([openCodeEvents.page]).
var errFigureFound = errors.New("the page's figure is found")

// page is the first message of one page of the session's message list, raw,
// that measured a prompt: its figure, whether the run's events named it, and
// whether one did; an error where the page, or a message of it before that one,
// does not decode.
func (d *openCodeEvents) page(raw json.RawMessage) (int64, bool, bool, error) {
	if !wireObject(raw) {
		return 0, false, false, fmt.Errorf("the page is %s, not an object", wireKind(raw))
	}
	var page struct {
		Data json.RawMessage `json:"data"`
	}
	if err := wireDecode(raw, &page); err != nil {
		return 0, false, false, err
	}
	var (
		figure int64
		own    bool
	)
	err := eachElement(page.Data, func(element json.RawMessage, _ int) error {
		if !wireObject(element) {
			return fmt.Errorf("a message is %s, not an object", wireKind(element))
		}
		var w openCodeMeasuredWire
		if err := wireDecode(element, &w); err != nil {
			return err
		}
		m, id, err := w.message()
		if err != nil {
			return err
		}
		if n, measured := measuredPrompt(m); measured {
			figure, own = n, d.named.has(id)
			return errFigureFound
		}
		return nil
	})
	if errors.Is(err, errFigureFound) {
		return figure, own, true, nil
	}
	if err != nil {
		return 0, false, false, fmt.Errorf("data: %w", err)
	}
	return 0, false, false, nil
}

// endContext ends the reading of the session's message list with read.
func (d *openCodeEvents) endContext(read contextRead) { d.measured, d.read = read, true }

// request is the measure of the session's newest request as the pages its run's
// script printed read it, and why there is none where there is none
// ([contextReader]).
func (d *openCodeEvents) request() contextRead {
	switch {
	case d.read:
		return d.measured
	case d.pages == 0:
		return contextRead{why: "the run's stream holds no page of the session's message list: its job was " +
			"ended on request, its script could not ask its server, or the session holds no assistant message"}
	}
	return contextRead{why: fmt.Sprintf("none of the %d page(s) of the session's message list the run's "+
		"script asked holds a settled assistant message that measured a prompt: it asks one message a page, "+
		"newest first, at most %d pages, and no page past one whose message did not fail", d.pages,
		openCodeContextPages)}
}

// answer adds one text event's chunk to the answer: after the latest message's
// text where the event is that message's, or names none; in its place where it
// names a later one.
// A later message lets the earlier one's chunks go. A chunk that would take
// the message past the bound, its line break counted, is counted rather than
// kept, and so is every later chunk of the message.
func (d *openCodeEvents) answer(message, chunk string) {
	if message != "" {
		if d.message != "" && message != d.message {
			d.answers, d.answerBytes, d.answerDropped = nil, 0, 0
		}
		d.message = message
	}
	if d.answerDropped > 0 || d.answerBytes+len(chunk)+1 > d.bound() {
		d.answerDropped += len(chunk) + 1
		return
	}
	d.answers = append(d.answers, chunk)
	d.answerBytes += len(chunk) + 1
}

// bound is [openCodeEvents.readBound], or [sandbox.MaxFileBytes] where unset.
func (d *openCodeEvents) bound() int {
	if d.readBound > 0 {
		return d.readBound
	}
	return sandbox.MaxFileBytes
}

// settledHead is text, whole lines that a bound cut after, held to what its
// redaction settles ([redact.Settled]), so a reader that redacts it reads an
// opening of what the whole text redacts to; and the bytes it held back.
func settledHead(text string) (string, int) {
	kept := text[:redact.Settled(text)]
	return kept, len(text) - len(kept)
}

// withNote is text with note on a line after it, or note alone.
func withNote(text, note string) string {
	if text == "" {
		return note
	}
	return text + "\n" + note
}

func (d *openCodeEvents) keepPlain(line []byte) {
	if d.following {
		return
	}
	if d.plainDropped > 0 || d.plain.Len()+len(line)+1 > d.bound() {
		d.plainDropped += int64(len(line) + 1)
		return
	}
	d.plain.Write(line)
	d.plain.WriteByte('\n')
}

// Skipped counts a line past the stream's bound, and ends the reading of the
// session's message list where it has found no figure: the line may be a page
// of it, which may hold the figure, and a later page's would then be an older
// request's ([openCodeEvents.contextLine]).
func (d *openCodeEvents) Skipped(line LongLine) {
	n, bound := line.Size, line.Bound
	d.sawLine = true
	switch lineType(line) {
	case "step_start", "step_finish":
		if message := windowField(line.Head, "messageID", false); message != "" {
			d.step(message)
		} else {
			d.undecided++
		}
	case "":
		d.undecided++
	}
	if !d.read {
		d.endContext(contextRead{why: fmt.Sprintf("a line of %s, past the %s a line of the stream is read "+
			"within, came before any page that measured a prompt", humanSize(n), humanSize(int64(bound)))})
	}
	if !d.sawEvent {
		d.plainDropped += n
		return
	}
	d.transcript.skip(n, bound)
}

// openCodeStepCalls is the reason a step ends on that another follows: the
// model called tools, whose results the next step answers.
const openCodeStepCalls = "tool-calls"

// Ended implements [Decoder]: a step that ended for any reason but tool calls,
// with no step begun after it, or an `error` event, which `opencode run`
// prints as it gives up. Measured on 2.3.2: a finished run ends on a `stop`
// step, a refused request and an interrupted session on an `error`, and a
// client killed mid-turn on a `tool-calls` step or on nothing.
func (d *openCodeEvents) Ended() bool { return d.ended }

// Requests implements [Decoder]: the messages the stream's steps named, one a
// step and a step one model request, whichever of its start and finish the
// stream holds: a step cut off where its harness was killed has no finish.
// Measured on 2.3.2 against a stand-in: 31 messages for 31 requests, none for a
// 429 or a 500 it retried. Not a subagent's steps, which are its own
// session's and which `opencode run` does not print (measured: 4 of a run's
// 7 requests, a subagent's 3 among them), nor a compaction's summary
// requests, which are spend: THE TURN CAP'S COUNT is the larger of it and the
// count plugin's record, which shows a subagent's too ([OpenCode.keptCounters]).
func (d *openCodeEvents) Requests() int { return d.steps.len() }

// spendGap is how the run's spend falls short of what it spent
// ([sandbox.Result.SpendGap]): unknown where a run that made a request, or
// started and said nothing, has no usage report after it, or one that does not list its session, or continued a
// session whose report before it did not read; and cut where its sessions may
// run past the list, or where their lines alone say what they spent.
// Either report the script could not read, past its bound or not JSON, is the gap;
// OpenCode's own lines state no usage the decoder could sum.
func (d *openCodeEvents) spendGap() (types.SpendGap, types.SpendGapWhy) {
	var why types.SpendGapWhy
	switch {
	case d.beforeUnread && d.usage != nil:
		why = types.SpendWhyReportBefore
	case d.beforeUnread && d.steps.len() > 0:
		why = types.SpendWhyReportsMissing
	case d.usageShort != "" && (d.usage != nil || d.steps.len() > 0):
		why = d.usageShort
	case d.usage == nil && (d.steps.len() > 0 || d.began && d.usageShort == ""):
		why = types.SpendWhyReportAfter
	case len(d.spent) >= openCodeTreeSessions:
		why = types.SpendWhySessionsPastList
	default:
		return "", ""
	}
	return shortBy(d.ownSpend(), why)
}

// unanswered implements [unanswerer]: a request stopped in flight, whose tokens no
// total holds ([openCodeEvents.cutShort]).
func (d *openCodeEvents) unanswered() bool { return d.cutShort() }

// openCodeWaits makes agents the sub-agents still at work: every other is heard.
func (d *openCodeEvents) openCodeWaits(agents []string) {
	d.subagentLedger, d.waited, d.woken, d.presumed = subagentLedger{}, false, false, false
	for _, id := range agents {
		d.subagentStarted(id)
	}
}

// settled drops the sub-agents open that the run's sessions show ended by
// themselves, where no wait line says who is at work. One a stop cut is then
// known, and where none was, a step the run was cut in may have been on one of
// their ends ([openCodeEvents.subagentGap]).
func (d *openCodeEvents) settled() {
	if d.usage == nil || !d.presumed && !d.woken {
		return
	}
	for id := range d.open.m {
		if !slices.Contains(d.stopped, id) {
			d.open.take(id)
		}
	}
	d.presumed = false
	d.woken = d.woken && d.open.len() == 0
}

// subagentGap implements [subagentGapper]. A RUN CUT BETWEEN ITS MAIN AGENT'S
// FIRST STEP AFTER A WAIT AND ITS NEXT STOP is unknown: a sub-agent's end, a
// shell's and a note each open one, and no line says which. So is one whose
// sessions went unread where no wait line was printed. One the plugin kept from the
// main agent is told of whatever the rest say.
func (d *openCodeEvents) subagentGap() types.SubagentGap {
	if !d.unheard && (d.woken || d.presumed && d.open.len() > 0) {
		return types.SubagentUnknown
	}
	return d.subagentLedger.subagentGap()
}

// InFlight implements [Decoder]: none, as OpenCode's own steps stops before
// the next request (measured on 2.3.2: a cap of 3, 3 requests).
func (d *openCodeEvents) InFlight() int { return 0 }

// step records the message one step event names.
func (d *openCodeEvents) step(message string) {
	if message == "" {
		return
	}
	d.steps.add(message)
}

func (d *openCodeEvents) Result() sandbox.Result {
	if !d.sawLine {
		return d.charged(sandbox.Result{Error: "the harness produced no output"})
	}
	if !d.sawEvent {
		// Output that is not the event stream: the whole of it is the
		// answer.
		text := d.plain.String()
		if d.plainDropped > 0 {
			kept, held := settledHead(text)
			text = withNote(strings.TrimSpace(kept), fmt.Sprintf("(%s more of the output not kept: past the %s "+
				"a run's plain output is read to)", humanSize(d.plainDropped+int64(held)), humanSize(int64(d.bound()))))
		}
		text = strings.TrimSpace(text)
		return d.charged(sandbox.Result{Text: text, Success: true, DeliveredRefs: deliveredRefs(text)})
	}
	body := strings.TrimSpace(strings.Join(d.answers, "\n"))
	success := body != "" && d.errText == "" && !d.countLost
	if d.answerDropped > 0 {
		var lines strings.Builder
		for _, chunk := range d.answers {
			lines.WriteString(chunk)
			lines.WriteByte('\n')
		}
		kept, held := settledHead(lines.String())
		body = withNote(strings.TrimSpace(kept), fmt.Sprintf("(%s more of the answer not kept: past the %s "+
			"a run's answer is read to)", humanSize(int64(d.answerDropped+held)), humanSize(int64(d.bound()))))
		success = d.errText == "" && !d.countLost
	}
	res := sandbox.Result{
		Text:          body,
		Success:       success,
		DeliveredRefs: deliveredRefs(body),
	}
	d.transcript.hand(&res)
	res = d.charged(res)
	if d.usage != nil {
		res.SessionID = d.usage.Data.ID
	}
	res.SpendGap, res.SpendGapWhy = d.spendGap()
	// NO TURN COUNT ([sandbox.Result.Turns]): the session report carries none,
	// and OpenCode 2 has printed `step_start` for the first step and rarely
	// for the later ones, so a count off them would be right only by luck. None
	// reported counts as the one call the engine asked for.
	if !success {
		res.Error, res.Event = d.errText, d.errEvent
		if d.countLost {
			res.Error = openCodeCountLostWords
		}
		if res.Error == "" {
			res.Error = "the harness produced no answer"
		}
		res.ContextExhausted = d.overflowed
	}
	return res
}

// openCodeOverflowError is the name OpenCode gives the error of a conversation
// past its model's context (read from the 2.2.6 bundle).
const openCodeOverflowError = "ContextOverflowError"

// openCodeContextOverflow reports whether an error event's payload is that
// error, BY ITS NAME: the message beside it quotes the vendor's own words,
// which a run's tool output can repeat.
func openCodeContextOverflow(raw json.RawMessage) bool {
	var named struct {
		Name string `json:"name"`
	}
	return json.Unmarshal(raw, &named) == nil && named.Name == openCodeOverflowError
}

// tool adds one tool event's lines ([activityline]): call, input and result at
// once, as OpenCode reports a call once it has ended. Never the tool's output, only a
// failed call's first line and what others said in a meet ([meetTool.hears]).
func (d *openCodeEvents) tool(seq int, ev openCodeEvent) {
	name := firstNonBlank(ev.Part.Tool, ev.Tool, ev.Name, "tool")
	raw := ev.Part.State.Input
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		raw = ev.Part.Input
	}
	// Loose, as the event is: a retyped field leaves the others named.
	var input openCodeInput
	_ = json.Unmarshal(raw, &input)
	subject := firstNonBlank(input.Command, input.FilePath, input.Path, input.Pattern, input.Description)
	if subject == "" {
		subject = compactInput(raw)
	}
	d.transcript.call(seq, name, subject, raw)

	state := ev.Part.State
	var took activityline.Took
	if t := state.Time; t.Start > 0 && t.End >= t.Start {
		took = activityline.Took{D: time.Duration(t.End-t.Start) * time.Millisecond, Known: true}
	}
	failure := firstNonBlank(state.Error)
	if failure == "" && state.Status == "error" {
		failure = firstNonBlank(state.Output, "failed")
	}
	switch {
	case failure != "":
		d.transcript.failed(seq, failure, took)
	case state.Metadata.Metadata.Status == "running" && state.Metadata.Metadata.ShellID != "":
		// Asked for in the background, or past its time there (2.3.2).
		d.transcript.left(seq, state.Metadata.Metadata.ShellID)
	case state.Status == "completed":
		printed := state.Output
		if printed == openCodeNoOutput {
			printed = ""
		}
		if at := strings.LastIndex(printed, "\n\n[showing lines "); at >= 0 && state.Metadata.Metadata.Truncated {
			// OpenCode's own words after it: which lines these are, and the file
			// that holds them all (2.3.2, past 2,000 lines or 50 KB).
			printed = printed[:at]
		}
		d.transcript.exited(seq, state.Metadata.Metadata.Exit, printed, took)
		if meetToolOf(name).hears {
			d.transcript.answeredInMeet(printed)
		}
	}
}

// shellEnded reads how a shell ended ([openCodeShellEvent]): one a call left
// running has its call's result.
func (d *openCodeEvents) shellEnded(line []byte) {
	var end struct {
		Shell  string `json:"shell"`
		Status string `json:"status"`
		Exit   *int   `json:"exit"`
	}
	if json.Unmarshal(line, &end) != nil {
		return
	}
	switch {
	case end.Status == "timeout":
		d.transcript.ended(end.Shell, "timed out")
	case end.Exit != nil:
		d.transcript.ended(end.Shell, exitFailure(*end.Exit, ""))
	default:
		// ENDED BY A SIGNAL, as the model ends its own.
		d.transcript.cut(end.Shell)
	}
}

// openCodeNoOutput is what OpenCode has for what a command printed that printed
// nothing (measured on 2.3.2).
const openCodeNoOutput = "(no output)"

// compactInput is a tool's input as compact JSON, for a tool with no subject
// field of its own; "" for an empty object, no object, or one past
// [compactInputLimit].
func compactInput(raw json.RawMessage) string {
	if !wireObject(raw) || len(raw) > compactInputLimit {
		return ""
	}
	var out bytes.Buffer
	if json.Compact(&out, raw) != nil || out.String() == "{}" {
		return ""
	}
	return out.String()
}

// compactInputLimit bounds the input compacted for a subject: the subject keeps
// [activityline.InputLimit] of it, so a larger input is a body, not an argument.
const compactInputLimit = 8 * activityline.InputLimit

func errorText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	// An object: its JSON, compacted.
	var compacted bytes.Buffer
	if json.Compact(&compacted, raw) == nil {
		return compacted.String()
	}
	return string(raw)
}

// firstNonBlank is the first value that is not blank.
func firstNonBlank(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// firstLine is s's first line as a preview, redacted whole before it is cut
// ([activityline.Preview]).
func firstLine(s string, limit int) string { return activityline.Preview(s, limit) }

// openCodeChargeBytes is the fewest bytes OpenCode's own estimate counts as a
// token: round(UTF-16 length / 4) of any text, and a string's UTF-8 bytes are
// never fewer than its UTF-16 units.
const openCodeChargeBytes sandbox.Charge = 4

// threadTraits is what OpenCode's main-thread read settles: its export, taken
// as its script ends, may lack what a cut-off copy holds, so such a copy is
// not counted; its plugin's serves confirm themselves, so it asks no receipts.
func (OpenCode) threadTraits() sandbox.ThreadTraits {
	return sandbox.ThreadTraits{Reads: true, Summaries: true}
}

// sessionTraits is how a relaunch judges an OpenCode session: at the point its
// box says (opencodepoint.go), its calls keyed by their place in the round's
// log, a brief at [openCodeChargeBytes].
func (OpenCode) sessionTraits() sandbox.SessionTraits {
	return sandbox.SessionTraits{CallKeying: sandbox.CallKeyingByLogPlace, Charge: openCodeChargeBytes}
}

// exportsTelemetry: OpenCode's server exports its traces and logs to
// OTEL_EXPORTER_OTLP_ENDPOINT wherever it is set, under
// OTEL_RESOURCE_ATTRIBUTES (2.3.2's bundle).
func (OpenCode) exportsTelemetry() bool { return true }

// notesOffWhy is what switches OpenCode's reading of notes off.
func (OpenCode) notesOffWhy() string {
	return "a plugin OpenCode failed to load, which its own log names"
}

// artifactFiles is the files an OpenCode run leaves in its box of its own.
func (OpenCode) artifactFiles(p Paths) []string {
	return []string{p.OpenCodeConfig(), p.OpenCodeDatabase() + ".next", p.OpenCodeRenewExport(), p.OpenCodeCount(), p.OpenCodeCount() + ".next",
		p.OpenCodeCountLost(), p.OpenCodeRequestLost(), p.OpenCodeWebUsed(), p.OpenCodeOver(), p.OpenCodeOver() + ".next", p.OpenCodeOver() + ".ended",
		p.OpenCodeOver() + ".jobs", p.OpenCodeOver() + ".shells", p.OpenCodeSpent(), p.OpenCodeSpent() + ".next", p.OpenCodeServer(),
		p.OpenCodeVersionRead(), p.OpenCodeAnswer(),
		p.OpenCodeContext(), p.OpenCodePlugins(), p.CredentialDocument() + ".next", p.CredentialDocument() + ".sync"}
}

// artifactDirs is the directories an OpenCode run leaves in its box of its
// own.
func (OpenCode) artifactDirs(p Paths) []string {
	return []string{p.OpenCodeValues(), p.OpenCodeValuesFresh(), p.OpenCodeSteerPlugin(), p.OpenCodeSkills(),
		p.OpenCodeSkillsPlugin(), p.OpenCodeToolEnvPlugin(), p.OpenCodeCheckouts(), p.OpenCodeCheckoutsPlugin(),
		p.OpenCodeCountPlugin(), p.OpenCodeOverPlugin(), p.OpenCodeSessionsPlugin(), p.OpenCodePoint()}
}
