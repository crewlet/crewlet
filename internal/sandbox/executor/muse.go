package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/homesettings"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

func init() { Register(Muse{}) }

// MuseName is this runner's config name.
const MuseName = "muse-code"

// Muse drives Muse Code headless (`muse exec --json`), measured on 1.4.25.
//
// Its model is reached through the run ENVIRONMENT (META_API_KEY) or the login
// a local box is seeded with (`.config/muse/auth.json`). It loads what a
// person's `muse exec` loads from the box home and its workspace, its own
// settings over the home's ([museLayer], [museMergeSystem]); its session is a
// directory, packed and restored by its script ([museSessionGate],
// [musePack]). Every run is `--yolo`: approvals and the OS sandbox off and the
// workspace trusted for this run alone, since 1.4.25 loads no MCP server, the
// seat's bridge included, in an untrusted workspace (measured). Its end on
// request is end.go's protocol: SIGTERM flushes the session and exits 143.
type Muse struct{}

var (
	_ Harness           = Muse{}
	_ carrier           = Muse{}
	_ saver             = Muse{}
	_ artifactHolder    = Muse{}
	_ artifactDirHolder = Muse{}
	_ inPlaceGate       = Muse{}
	_ sessionJudge      = Muse{}
	_ mcpDeferrer       = Muse{}
	_ recordTrimmer     = Muse{}
)

// NewMuse returns the runner.
func NewMuse() *Runner { return New(Muse{}) }

// Name is the harness's key in the runner registry.
func (Muse) Name() string { return MuseName }

// MCPCallCeiling is none: `tool_timeout_sec` carries the bridge's own bound
// ([museMCP]). Its calls carry no progress token, so a response is silent until
// its answer, and its client waits it out: a 1040-second call under a
// 1050-second bound was answered whole (measured on 1.4.25).
func (Muse) MCPCallCeiling() time.Duration { return 0 }

// NamesTool is `mcp__<server>_<nonce>__<tool>` ([writeMuseServers]), the server's
// name [underscored]; whether a tool's is was not measured, so both are read. A
// server's name past [museServerNameShown] is shown as a hash, which is none.
func (Muse) NamesTool(name, server, tool string) bool {
	opens := "mcp__" + underscored(server) + "_"
	return noncedTool(name, opens, "__"+tool) || noncedTool(name, opens, "__"+underscored(tool))
}

// ResidentPeak is measured on 1.4.25 (residentpeak.go): MiB at
// one turn, then resuming 16, 64, 128 and 256 MiB of session.
func (Muse) ResidentPeak() ResidentPeak { return measuredPeak("1.4.25", 318, 572, 1207, 2042, 3713) }

// Resumes says Muse Code continues a session it ran: `muse exec --session-id`
// on an id its data directory holds resumes it (measured on 1.4.25).
func (Muse) Resumes() bool { return true }

// museSupported is the Muse Code release this runner is written for, its
// profile's executor floor ([runnerFloor]), every behaviour here measured on
// it. An older box is refused before anything runs; a newer one runs; and it is
// the oldest whose sessions are continued ([Muse.releases]).
func museSupported() string { return runnerFloor(MuseName) }

// museDeferral is how many tools, across a run's MCP servers, make Muse Code
// send none of them and offer each only through its tool_search, the bridge's
// included, and the release that was measured on. On 1.4.25 a run listing 96
// to 99 sent them all, and 77 with one of 200 KB among them; one listing 100
// deferred them all, one-word tools as much as the browser's, and with four of
// Muse's own tools fewer too: only MCP tools count, never their size. No
// setting moves the count or keeps a server loaded. A pin moves only once it
// is measured again (TestMuseDefersAtACountMeasuredOnTheReleaseItRuns).
var museDeferral = struct {
	at      int
	release string
}{at: 100, release: "1.4.25"}

// defersMCPAt is [museDeferral]'s count ([mcpDeferrer]).
func (Muse) defersMCPAt() int { return museDeferral.at }

// museSystemMax is the most bytes of standing instructions Muse Code takes in
// `run.system_prompt_append`: past it, 1.4.25 refuses the run before its model
// ("run.system_prompt_append is 300018 bytes; the limit is 65536 bytes",
// measured). A run whose system text is longer is refused at its launch,
// naming the limit, rather than started to fail in its box.
const museSystemMax = 65536

// Session is the session a Muse Code run works in ([Harness.Session]): the one
// it continues, or a new one under a UUID minted for it, which `--session-id`
// starts a session under; and, for a run that continues one, a second UUID for
// the session it starts instead where its box holds that one neither way.
func (Muse) Session(req sandbox.RunRequest) Session {
	if req.Resume != "" {
		return Session{ID: req.Resume, Continues: true, Fresh: uuid.NewString(),
			Replaces: req.Carried != nil && req.Carried.Replace}
	}
	return Session{ID: uuid.NewString()}
}

// Script is the run as ONE SCRIPT ([museScript]), so the wrapper's
// redirections (the stream, the error file) reach each step.
func (Muse) Script(req sandbox.RunRequest, session Session, paths Paths, _ string) string {
	return museScript(req, session, paths, sandbox.JobStopGrace)
}

// museScript is a Muse Code run's script, giving its harness stop to go once
// asked to end: the end protocol (end.go); the release read and held to
// [museSupported]; the session named, restored where it was carried, and recorded
// ([museSessionGate], [Paths.SessionRecord]); the checkouts below the start
// directory handed ([Muse.checkoutHome]); the harness run under the end
// protocol ([launchHarness]); its subagents' usage added to the stream
// ([museChildUsage]); and its session packed ([museCapture]), exiting with
// the harness's status.
//
// THE BRIEF IS A FILE: `--prompt-file` reads it byte for byte, and stdin is
// not read beside it (measured on 1.4.25).
func museScript(req sandbox.RunRequest, session Session, paths Paths, stop time.Duration) string {
	q := shellword.Quote
	parts := []string{
		"muse", "exec", "--json",
		// Approvals and the OS sandbox off, the workspace trusted for this
		// run alone (not saved): a headless run has nobody to answer a
		// prompt, and an untrusted workspace loads no MCP server at all.
		"--yolo",
		`--session-id "$s"`,
		// The goal-reminder observers are model requests of their own, which
		// a seat's run has no use for and would pay for.
		"--disable-reminders",
		// Exec offers no ask-the-user tool; the flag holds that whatever a
		// later release does. ask_and_wait is on the bridge.
		"--disable-request-user-input",
		// A continued session resumes in the checkout this box has, wherever
		// the box that wrote it had its own (measured; harmless otherwise).
		"--allow-workspace-switch",
	}
	// VERBATIM, as the muse-code entry names it in Muse's own terms.
	if req.Model != "" {
		parts = append(parts, "--model", q(req.Model))
	}
	if req.Effort != "" {
		parts = append(parts, "--reasoning-effort", q(req.Effort))
	}
	// THE TURN CAP AS MUSE'S OWN: past it a run fails "model did not reach a
	// terminal state within N step(s)" ([museEvents.Result]). Each of the
	// exec's runs is capped apart: one exec runs another of its own once a
	// subagent's result arrives after its first ended (measured on 1.4.25), so
	// the collection holds the exec's whole count to the cap ([capVerdict]).
	if req.Limits.MaxTurns > 0 {
		parts = append(parts, "--max-model-steps", strconv.Itoa(req.Limits.MaxTurns))
	}
	parts = append(parts, museLayer, `--prompt-file "$p"`)

	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	b.WriteString(putOnSignal("museput"))
	// THE HOME'S OWN SETTINGS BACK, the checkouts' copies and the run's file gone
	// and what a firing left out said, however the script exits
	// ([checkoutHome.ended]); a run killed outright leaves them to the next
	// run's clear ([Muse.homeRestore]).
	home := Muse{}.checkoutHome(paths)
	// ITS PLUGIN OUT OF A SHARED STORE FIRST, whose approval lies in the settings
	// put back after it ([musePluginRelease]).
	line(`museput() { %s; %s; }; trap museput EXIT`, musePluginRelease(paths), home.ended(Muse{}.homeRestore(paths)))
	b.WriteString(endPrologue(paths, stop))
	b.WriteString(endHarness(""))
	// A TEARDOWN'S SIGNAL ends muse first, then puts the home back.
	line(`musequit() { trap '' USR1; trap - EXIT TERM INT HUP; end "$harness"; harness=; museput; exit "$1"; }`)
	line(`trap 'musequit 143' TERM; trap 'musequit 130' INT; trap 'musequit 129' HUP`)
	b.WriteString(museRelease)
	line(`if ! at %s; then printf 'crewlet: this box runs Muse Code %%s, older than %s, the release this runner is written for\n' "$n" >&2; exit 1; fi`,
		floorArgs(museSupported()), museSupported())
	line(`p=%s`, q(paths.Brief()))
	b.WriteString(museSessionGate(session, paths, freshSessionWiring(req, session) != nil))
	b.WriteString(hookHoldGate(req, session, paths))
	line(`printf 'id %%s\ncontinued %%s\nwhy %%s\nrelease %%s\n' "$s" "$k" "$w" "$v" > %s`,
		q(paths.SessionRecord()))
	// WIRED INTO WHAT THIS RUN'S LAUNCH WROTE, and the file looked at again as
	// Muse starts.
	b.WriteString(launchedStands(paths.museSettings(), paths))
	b.WriteString(saidShell)
	b.WriteString(musePlugged(paths))
	b.WriteString(museWiring(paths))
	line(`ownhome`)
	// THE CHECKOUTS IN THE WORKSPACE ([Muse.checkoutHome]), once the
	// plugin whose hook hands a later one is installed.
	line(`mkdir -p %s %s || exit 1`, q(paths.MuseConfig()), q(paths.MuseSkills()))
	b.WriteString(home.gate())
	before, after := museChildUsage(paths)
	b.WriteString(before)
	counted, traced := museTraces(paths)
	b.WriteString(counted)
	watched, unwatched := musePointer(paths)
	b.WriteString(watched)
	watch := "museshells"
	if own := museOwnServers(req); len(own) > 0 {
		b.WriteString(museGuard(paths, own))
		watch = "museguard; museshells"
	}
	b.WriteString(museHeldOpen(paths))
	b.WriteString(recordsDue())
	b.WriteString(musePluginStands(paths))
	b.WriteString(serversReady(paths, paths.MuseNoteHelper(), req.MCPServers))
	line(`ownhome`)
	b.WriteString(launchWatched(strings.Join(parts, " "), watch, paths))
	// ENDED HELD OPEN, its answer given and every result in it: the run's
	// status is the answer's, never the end's ([museHeldOpen]).
	line(`[ ! -e %s ] || [ -n "$endedas" ] || code=0`, q(paths.MuseHeldOpen()))
	b.WriteString(unwatched)
	b.WriteString(holdStops(paths))
	b.WriteString(traced)
	b.WriteString(museEndedReport())
	// THE HOME'S OWN BACK as soon as muse has stopped, for whoever waits for it; the
	// traps stay on until the script is over, so a stop meanwhile ends as one.
	line(`museput`)
	b.WriteString(after)
	b.WriteString(museMissing(paths))
	b.WriteString(serversSaid(paths, req.MCPServers))
	b.WriteString(museCapture(paths))
	line(`museput; trap - EXIT TERM INT HUP`)
	line(`exit "$code"`)
	return b.String()
}

// museMissing is the part of a run's script that keeps the servers Muse Code
// started without ([Paths.mcpMissing]), by the names the company has them: its
// session's record says each past the lines it held before (mb,
// [museChildUsage], which leaves the record as x), under the run's name for it,
// the session's nonce behind (measured on 1.5.5).
func museMissing(paths Paths) string {
	return `[ -z "$x" ] || [ -z "$mb" ] || [ ! -d ` + shellword.Quote(paths.MCPServers()) + ` ] || ` + linesPast("mb", `"$x/session.jsonl"`) +
		" 2> /dev/null | sed -n 's/.*\"message\":\"Optional MCP server `\\([A-Za-z0-9_-]*\\)-......` was skipped during startup.*/\\1/p' > " +
		shellword.Quote(paths.mcpMissing()) + "\n"
}

// museOwnServers is the run's servers of Crewlet's own ([crewletServers]),
// a fresh session's included, which [museGuard] holds Muse Code to.
func museOwnServers(req sandbox.RunRequest) []string {
	own := crewletServers(req.MCPServers)
	if f := req.FreshWiring; f != nil {
		own = append(own, crewletServers(f.MCPServers)...)
	}
	slices.Sort(own)
	return slices.Compact(own)
}

// museGuard is the part of a run's script that counts the session's lines as
// its harness starts (gb) and defines `museguard`, which [launchWatched] runs
// once it has: at THIS run's first model request, the first
// `model_request_configured` record past gb, it ends the harness unless that
// record offers the model a tool of a server of own, `mcp__<name>__` under the
// name the run added it by ([Paths.MuseServersAdded]), `-` written `_`; saying
// why on the error stream. The request is the run's own whatever the server's
// name: a resumed run writes no new tool catalog where its servers kept their
// names (measured on 1.4.25), and a dropped one offers none of their tools
// (64 configurations measured). A session or request it cannot find, or a
// name past what Muse shows whole, is no verdict.
func museGuard(paths Paths, own []string) string {
	q := shellword.Quote
	sessions := q(paths.MuseSessions())
	settings := q(paths.MuseSettings())
	var names []string
	for _, name := range own {
		if len(name)+len("-")+sessionNonceLen <= museServerNameShown {
			names = append(names, q(name)+"-??????")
		}
	}
	if len(names) == 0 {
		return "museguard() { :; }\n"
	}
	var b strings.Builder
	b.WriteString(`gb=0; for gy in ` + sessions + `/*/*/*/"$s"; do [ -s "$gy/session.jsonl" ] && [ ! -L "$gy" ] && gb=$(wc -l < "$gy/session.jsonl" | tr -d ' '); done
museguard() {
gs= gm=
while [ -z "$endhalted" ] && kill -0 "$harness" 2> /dev/null; do
[ -n "$gs" ] || for gy in ` + sessions + `/*/*/*/"$s"; do [ -s "$gy/session.jsonl" ] && [ ! -L "$gy" ] && gs=$gy/session.jsonl; done
[ -z "$gs" ] || gm=$(` + linesPast("gb", `"$gs"`) + ` 2> /dev/null | grep -n -F '"kind":"model_request_configured"' | head -n 1)
[ -z "$gm" ] || break
sleep 0.1
done
[ -z "$endhalted" ] && [ -n "$gm" ] || return 0
gl=${gm#*:}; gk=; gn=
while IFS= read -r gx; do case "$gx" in ` + strings.Join(names, "|") + `) gk=1; gt=$(printf '%s' "$gx" | tr - _); case "$gl" in *"\"mcp__${gt}__"*) gn=1 ;; esac ;; esac; done < ` + q(paths.MuseServersAdded()) + ` 2> /dev/null
[ -n "$gk" ] && [ -z "$gn" ] || return 0
` + dirUp + `gf=; gd=$(pwd -P); gr=$(git rev-parse --show-toplevel 2> /dev/null)
while :; do [ ! -f "$gd/.mcp.json" ] || gf="$gf${gf:+, }$gd/.mcp.json"; case "$gr" in ''|"$gd") break ;; esac; [ "$gd" != / ] || break; dirup "$gd"; gd=$dru; done
[ ! -f ` + settings + ` ] || gf="$gf${gf:+, }"` + settings + `
gh=$(muse mcp list --user --json < /dev/null 2>&1 | grep -e mcp_configuration_fault -e ' failed (' | ` + saidStart(museSaidMax) + `)
printf 'crewlet: %s%s. The run was ended as it started.\n' "Muse Code started without Crewlet's MCP server, which the run's notes and tools go through: it leaves out every MCP server, saying nothing, where one entry under mcpServers in a file it reads them from is one it does not take (measured on 1.4.25: a type it does not know, a server with no command or url or with both, a field of the wrong kind, a variable it cannot expand in a url or env), or the file is no JSON object, or the home's settings hold mcp_servers beside it, and no setting of the run's undoes that. Fix or remove the entry in ${gf:-the files it reads (each .mcp.json from the root of the repository down to the start directory, and the settings of the home)}" "${gh:+; Muse says of the settings of the home: $gh}" >&2
end "$harness"
}
`)
	return b.String()
}

// museSaidMax is how much of a failure's own words a line of the run's quotes, from
// their start ([saidShell]).
const museSaidMax = 400

// museRelease opens every Muse Code run's script, as [claudeRelease] opens
// Claude Code's: `muse --version` read once as v (`Muse Code 1.4.25
// (1.4.25-R9361.1)`), its first numbers as n, and `at MAJOR MINOR PATCH`. A
// VERSION IT CANNOT READ IS TAKEN FOR A CURRENT RELEASE, and a missing harness
// fails at the run.
const museRelease = `v=$(muse --version < /dev/null 2> /dev/null | head -n 1); n=${v#"${v%%[0-9]*}"}; n=${n%%[!0-9.]*}; n=${n%.}
a=${n%%.*}; r=${n#*.}; b=${r%%.*}; c=${r#*.}; c=${c%%.*}
case "$n" in [0-9]*.[0-9]*.[0-9]*) ;; *) a= ;; esac
[ ${#a} -le 9 ] && [ ${#b} -le 9 ] && [ ${#c} -le 9 ] || a=
at() { [ -z "$a" ] || [ "$a" -gt "$1" ] || { [ "$a" -eq "$1" ] && { [ "$b" -gt "$2" ] || { [ "$b" -eq "$2" ] && [ "$c" -ge "$3" ]; }; }; }; }
`

// museFind is the part of a script that sets x to the directory of the
// session the variable s names under [Paths.MuseSessions], at whatever day it
// is filed under, and e to that directory from the sessions directory down;
// both to nothing where the box holds none with a record.
func museFind(paths Paths) string {
	sessions := shellword.Quote(paths.MuseSessions())
	return `x= e=; for y in ` + sessions + `/*/*/*/"$s"; do [ -s "$y/session.jsonl" ] && [ ! -L "$y" ] && x=$y; done
[ -z "$x" ] || e=${x#` + shellword.Quote(paths.MuseSessions()+"/") + `}
`
}

// museOwn is [museFind] for a read of what the run spent: x is never a
// directory a link leads to ([unreadRecordShell]).
func museOwn(paths Paths) string {
	sessions := shellword.Quote(paths.MuseSessions())
	return `x=; for y in ` + sessions + `/*/*/*/"$s"; do [ -s "$y/session.jsonl" ] && crunder ` + sessions + ` "$y" && x=$y; done
`
}

// museWholeBefore is the shell that sets mu where what the continued session x
// ([museOwn]) held at the launch cannot be listed whole, nor, where none is
// found, the tree it may stand in. A session the run starts held nothing.
func museWholeBefore(paths Paths) string {
	return `mu=; if [ -n "$x" ]; then crwhole "$x" || mu=1; elif [ "$k" = yes ]; then crrootwhole ` +
		shellword.Quote(paths.MuseSessions()) + ` || mu=1; fi
`
}

// museSessionGate is the part of a run's script that names the session its
// harness runs in (s), whether it continues the one asked (k) and, where it
// could not, why (w). As [claudeSessionGate]: the box's copy is continued
// unless a carried archive holds what it does not (a digest not in
// [Paths.SessionDigests]); that archive is restored once it holds the
// session's record, its digest recorded; neither held nor restored, the minted
// session starts and says why, on the brief a new session is handed.
//
// RESTORED UNDER THE DAY IT WAS FILED AT, every other copy removed first, so
// the paths its record names of its tool outputs still hold: Muse resumes a
// session under any day, from another home and workspace, and a torn last
// line as it is (measured on 1.4.25), so NO LINE IS CUT.
func museSessionGate(session Session, paths Paths, rewired bool) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	if !session.Continues {
		line(`s=%s k=no w=`, q(session.ID))
		return b.String()
	}
	staged := paths.SessionStaging()
	carried := q(paths.SessionCarried())
	in := staged + "/in"
	sessions := q(paths.MuseSessions())
	restore := strings.Join([]string{
		"rm -rf " + q(staged),
		"mkdir -p " + q(in),
		"tar -xzf " + carried + " -C " + q(in) + " < /dev/null > /dev/null 2>&1",
		// THE ONE SESSION DIRECTORY the archive holds, under its day.
		`{ y=; for z in ` + q(in) + `/*/*/*/"$s"; do [ -d "$z" ] && [ ! -L "$z" ] && [ -s "$z/session.jsonl" ] && ` +
			`[ ! -L "$z/session.jsonl" ] && y=$z; done; [ -n "$y" ]; }`,
		`e=${y#` + q(in+"/") + `}`,
		// THE BOX'S OWN COPIES GO only now, once the archive is known to
		// hold a conversation.
		`for z in ` + sessions + `/*/*/*/"$s"; do rm -rf "$z"; done`,
		"mkdir -p " + sessions + `/"${e%/*}"`,
		`mv "$y" ` + sessions + `/"$e"`,
	}, " && ")
	line(`s=%s k=yes w= h= d=`, q(session.ID))
	b.WriteString(museFind(paths))
	line(`[ -n "$x" ] && h=1`)
	line(`if [ -s %s ]; then d=$(cksum < %s 2> /dev/null) || d=; fi`, carried, carried)
	if session.Replaces {
		line(`if [ -n "$h" ] && [ -s %s ]; then h=; fi`, carried)
	} else {
		line(`if [ -n "$h" ] && [ -n "$d" ] && ! grep -qxF "$s $d" %s 2> /dev/null; then h=; fi`,
			q(paths.SessionDigests()))
	}
	b.WriteString(Muse{}.releases().gate(session, paths))
	line(`if [ -z "$w" ] && [ -z "$h" ]; then`)
	line(`  if ! command -v tar > /dev/null 2>&1 || ! command -v gzip > /dev/null 2>&1; then w='this box has no tar and gzip to restore its archive with'`)
	line(`  elif ! { %s; }; then w='its archive could not be restored'`, restore)
	// Continued only once its digest is recorded and read back, for
	// [claudeSessionGate]'s reason.
	line(`  elif ! { %s; }; then w=%s`, recordDigest(paths, "s"), q(restoreDigestUnrecorded))
	line(`  fi`)
	line(`  rm -rf %s`, q(staged))
	line(`fi`)
	line(`rm -f %s`, carried)
	line(`if [ -z "$w" ]; then`)
	if rewired {
		line(`  rm -rf %s %s`, q(paths.MuseServersFresh()), q(paths.MuseTakeConfigFresh()))
	} else {
		line(`  :`)
	}
	line(`else`)
	line(`  s=%s k=no`, q(session.Fresh))
	line(`  printf '%%s%%s\n' %s "$w" >&2`, q("crewlet: this run was asked to continue the Muse Code session "+
		session.ID+", and starts a new session, "+session.Fresh+", instead: "))
	line(`  [ ! -s %s ] || p=%s`, q(paths.FreshBrief()), q(paths.FreshBrief()))
	if rewired {
		// THE NEW SESSION WIRED TO ITS OWN TOKEN, or not started:
		// [claudeSessionGate]'s reason.
		line(`  { rm -rf %s && mv -f %s %s; } || { echo 'crewlet: the new session could not be wired to the tools of its seat, so the run does not start' >&2; exit 1; }`,
			q(paths.MuseServers()), q(paths.MuseServersFresh()), q(paths.MuseServers()))
		line(`  if [ -f %s ]; then mv -f %s %s || { echo 'crewlet: the new session could not be wired to its notes, so the run does not start' >&2; exit 1; }; fi`,
			q(paths.MuseTakeConfigFresh()), q(paths.MuseTakeConfigFresh()), q(paths.MuseTakeConfig()))
	}
	line(`fi`)
	return b.String()
}

// museChildUsage is the two parts of a run's script around its harness that
// add to its stream what its subagents spent and requested: before the launch,
// the lines of every subagent's record the session already holds
// ([Paths.MuseChildLines]); after it, the mark ([museChildMark]) and every
// `model_completed` record, trace and compaction candidate past those lines,
// a workflow's agents' included. Muse's `run.usage` counts the main thread
// alone and its stream carries nothing of a child (measured on 1.4.25), so
// these are the rest of the run's spend ([museEvents.runSpend]) and count
// ([museEvents.Requests]). A record that is there and cannot be read is said
// ([unreadRecordShell]), and none is read where the lines held before cannot
// be, or were not counted, as [kimiUsage] reads none.
func museChildUsage(paths Paths) (before, after string) {
	q := shellword.Quote
	lines := q(paths.MuseChildLines())
	before = unreadRecordShell + ": > " + lines + "\n" + museOwn(paths) + museWholeBefore(paths) +
		`if [ -n "$mu" ] || { [ -n "$x" ] && [ -d "$x/subagent" ] && ! ` + shellword.OverFound(`find "$x/subagent" -type f -name session.jsonl -print0`, `wc -l`) + ` > ` +
		lines + " 2> /dev/null; }; then rm -f " + lines + "; fi\n"
	after = unreadRecordShell + lostRequestShell + museOwn(paths) + "printf '%s\\n' " + q(`{"payload_type":"`+museChildMark+`"}`) + "\n" +
		`if [ -n "$x" ] && crrecords "$x/subagent"; then if ! crplain ` + lines + `; then crunread; else ` +
		// A LISTING THAT FAILED IS AN EMPTY LINE, which names no file; a link is
		// listed as a record is, and is none.
		eachWithLines(`find "$x/subagent" \( -name session.jsonl -o -type l \) 2> /dev/null || echo`, lines,
			`crplain "$f" || { crunread; continue; }; crpast "${n:-0}" "$f" | grep -F -e `+q(museCompletedNeedle)+` -e `+q(museTraceNeedle)+` -e `+q(museTerminalNeedle)+` -e `+q(museCandidateNeedle)+` -e `+
				q(unreadRecordMark)+`; crpast "${n:-0}" "$f" | `+museShellsOut()+`; crpast "${n:-0}" "$f" | `+museLost+`; `+
				`crpast "${n:-0}" "$f" | `+museUnanswered, "crunread") + `; fi; fi` + "\n" + recordsRead()
	return before, after
}

// museTraces is the two parts of a run's script around its harness that read
// its model requests off the main thread's session.jsonl ([museTraceKind],
// [museCompactions]): before the launch, the file's lines as the run begins
// (mb); after it, on an end too, the run's own traces, answered requests and
// compaction candidates added to the stream ([museTraceEvent]), or that the file is there
// and cannot be read, or its lines at the launch were not counted (mb empty)
// ([unreadRecordShell]).
func museTraces(paths Paths) (before, after string) {
	q := shellword.Quote
	sessions := q(paths.MuseSessions())
	before = unreadRecordShell + museOwn(paths) + museWholeBefore(paths) +
		`mb=0; [ -z "$x" ] || mb=$(wc -l < "$x/session.jsonl" | tr -d ' '); [ -z "$mu" ] || mb=
`
	after = unreadRecordShell + lostRequestShell + museOwn(paths) + `if [ -n "$x" ]; then if crrecord "$x/session.jsonl"; then crpast "$mb" "$x/session.jsonl" | grep -F -e ` +
		q(museTraceNeedle) + ` -e ` + q(museCandidateNeedle) + ` -e ` + q(museCompletedNeedle) + ` -e ` + q(museBoundNeedle) + ` -e ` + q(museStopNeedle) +
		` -e ` + q(unreadRecordMark) + ` | ` +
		wrapRecordLines(`{"payload_type":"`+museTraceEvent+`","line":`) + `; crpast "$mb" "$x/session.jsonl" | ` + museShellsOut() + `; crpast "$mb" "$x/session.jsonl" | ` + museLost + `; crpast "$mb" "$x/session.jsonl" | ` + museUnanswered + `; fi
elif [ -n "$s" ] && crroot ` + sessions + `; then for y in ` + sessions +
		`/*/*/*/"$s"; do ! crthere "$y" || ! crrecords "$y" || crrecord "$y/session.jsonl" || :; done; crlisted ` + sessions + `; fi
`
	return before, after
}

// musePointer is the two parts of a run's script around its harness that name
// its records for the live count: the main thread's session.jsonl in
// [Paths.CountRecord] once Muse writes it, with its lines as the run began (mb,
// [museTraces]) ([Muse.liveRecord]); then, every [spawnedRecordsPoll] seconds,
// each subagent's record in [Paths.MuseChildRecords] with its lines at the
// launch, those the collection reads it past ([museChildUsage]), or none where
// those were not counted, as the collection reads none ([Muse.threadsCount]). A
// watcher started before the launch, stopped after it.
func musePointer(paths Paths) (start, stop string) {
	q := shellword.Quote
	sessions, pointer := q(paths.MuseSessions()), q(paths.CountRecord())
	start = museChildrenNamed(paths) + `( mf=; while [ -z "$mf" ] && ! gone $$; do for y in ` + sessions + `/*/*/*/"$s"; do if [ -s "$y/session.jsonl" ] && [ ! -L "$y" ]; then printf '%s\n%s\n' "$y/session.jsonl" "$mb" > ` + pointer + `.next && mv -f ` + pointer + `.next ` + pointer + `; mf=$y; break; fi; done; [ -n "$mf" ] || sleep 0.1; done
while ! gone $$; do musechildren "$mf"; sleep ` + spawnedRecordsPoll + `; done ) &
mwp=$!
`
	stop = `kill "$mwp" 2> /dev/null
`
	return start, stop
}

// museChildrenNamed defines the script's `musechildren`: every subagent's
// record under the session directory $1, with its lines at the launch, named
// in [Paths.MuseChildRecords]; none where those lines were not counted, and as
// they stood where this naming could not read them or write a name ([threadsNamed]).
// A find THAT STOPS MIDWAY names what it reached, the next naming the rest: the
// count is only the live one's, and its collection lists them itself.
func museChildrenNamed(paths Paths) string {
	q := shellword.Quote
	children := q(paths.MuseChildRecords())
	lines := q(paths.MuseChildLines())
	return `musechildren() { if crplain ` + lines + `; then ` +
		eachWithLines(`find "$1/subagent" -type f -name session.jsonl 2> /dev/null`, lines, `printf '%s %s\n' "${n:-0}" "$f" || break`, "false") +
		`; fi > ` + children + `.next && mv -f ` + children + `.next ` + children + `; }
`
}

// museArchiveFormat is the layout a Muse Code run packs its session in
// ([musePack]) and the one it restores ([museSessionGate]): one gzipped tar
// of members named from [Paths.MuseSessions] down,
// `<YYYY>/<MM>/<DD>/<session>/`: its session.jsonl (cut past the bound,
// [Muse.trimRecord]), its subagents' records (subagent/) and its tool outputs
// (tool-outputs/), which a resume takes up from any home's data directory
// (measured on 1.4.25). Never cron.db, a binary SQLite file the archive's text
// scrub would corrupt, nor the cli log: Muse writes both afresh on a resume
// (measured). A change is a new format.
const museArchiveFormat = 1

// ArchiveFormat is the layout a Muse Code run packs its session in ([carrier]).
func (Muse) ArchiveFormat() int { return museArchiveFormat }

// VersionCommand prints a box's Muse Code release ([carrier]).
func (Muse) VersionCommand() string { return "muse --version" }

// layout is a Muse Code archive's: a gzipped tar of the session's files.
func (Muse) layout() archiveLayout { return archiveTar }

// ownFields are Muse Code's: the spans of a rules file it admitted
// (`rules_authorization_blocks`), without which it refuses the session's
// resume, and where it keeps its sign-in (`credential_backend`: `file`).
func (Muse) ownFields() ownFields {
	return ownFields{anywhere: []string{"rules_authorization_blocks", "credential_backend"}}
}

// charges is false: its meter counts nothing ([carrier.charges]).
func (Muse) charges(string, string) bool { return false }

// releases is which releases of Muse Code continue a session ([releaseRule]).
func (Muse) releases() releaseRule { return releaseRule{harness: "Muse Code", floor: museSupported()} }

// Continues is the rule of [Muse.releases] on a session carried to box ([carrier]).
func (m Muse) Continues(box, writer string) (bool, string) {
	return m.releases().continues(box, writer)
}

// ContinuesWriter is [Muse.Continues] judged of the writer alone ([carrier]).
func (m Muse) ContinuesWriter(writer string) (bool, string) { return m.releases().writer(writer) }

// meter is the take's meter of a Muse Code archive ([carrier.meter]): no
// figure. This build reads no count or estimate of a Muse session's next
// request off its archive ([Muse.sessionTraits]). The archive is left to the
// caller, which drains it ([startMeter]).
func (Muse) meter(context.Context, io.Reader, string, string, *passBudget) (meterReading, error) {
	return meterReading{}, nil
}

// museCapture is the part of a run's script that packs its session once its
// harness has exited ([musePack]), trimmed by the box's bare release
// ([trimRelVar], read off v as [releaseOf] reads it).
func museCapture(paths Paths) string {
	return bareReleaseShell(trimRelVar) + musePack(paths, packAt{staged: paths.SessionStaging(), dest: paths.SessionCapture()})
}

// musePack is ONE PACK, the run's end's, a pack on demand's and a save's, at
// the bounds a take keeps ([trimAt]): [musePackAt].
func musePack(paths Paths, at packAt) string { return musePackAt(paths, at, trimAt()) }

// musePackedRecord is a pack's record, the first of its members, named from
// [Paths.MuseSessions] down: a shell word.
const musePackedRecord = `"$e/session.jsonl"`

// musePackAt packs the session s names into at.staged and moves it over
// at.dest, its digest kept ([packDigest]) and its trim past trim said beside
// it ([trimTar], [trimMarked]): the members [museArchiveFormat] names, its
// record first and the only one a trim cuts. A pack beside a working harness
// is held to [claudeHeldTar]'s rule, whose lists catch a file rewritten as tar
// reads it and which reads the first member as the session's transcript.
func musePackAt(paths Paths, at packAt, trim trimPoints) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	sessions := paths.MuseSessions()
	b.WriteString(museFind(paths))
	line(`if [ -n "$x" ]; then`)
	line(`  if command -v tar > /dev/null 2>&1 && command -v gzip > /dev/null 2>&1; then`)
	line(`    set -- %s; for y in subagent tool-outputs; do [ ! -d "$x/$y" ] || [ -L "$x/$y" ] || set -- "$@" "$e/$y"; done`,
		musePackedRecord)
	tar := fmt.Sprintf(`{ tar -czf %s -C %s "$@" < /dev/null > /dev/null 2> %s; t=$?; [ "$t" = 0 ] || { [ "$t" = 1 ] && grep -q 'changed as we read it' %s; }; }`,
		q(at.staged+"/capture"), q(sessions), q(at.staged+"/error"), q(at.staged+"/error"))
	if at.working {
		tar = claudeHeldTar(sessions, at.staged)
	}
	tar = trimTar(Muse{}, trim, q(sessions), musePackedRecord, at.staged, tar)
	line(`    rm -rf %s; if mkdir -p %s && %s && %s && %s && mv -f %s %s; then packed=1; %s; else echo "crewlet: the session $s was not packed to be continued in another box: $(cat %s 2> /dev/null)" >&2; fi`,
		q(at.staged), q(at.staged), tar, packDigest(paths, "s", at.staged), packUnmark(at.dest),
		q(at.staged+"/capture"), q(at.dest), trimMarked(at.dest)+"; "+wholeKept(paths, "s", at.staged, at.dest),
		q(at.staged+"/error"))
	line(`    rm -rf %s`, q(at.staged))
	line(`  else`)
	line(`    echo 'crewlet: this box has no tar and gzip, so the session was not packed to be continued in another box' >&2`)
	line(`  fi`)
	line(`fi`)
	return b.String()
}

// Pack packs session now ([carrier]), as a run's script does once its harness
// exits, into staged and over dest: [packNothing] where the box holds no
// record of it, [packFailed] where no archive was made. Held to the rule of a
// pack beside a working harness where working says so.
func (Muse) Pack(paths Paths, session, staged, dest string, working bool) string {
	return museOnDemand(paths, session, packAt{staged: staged, dest: dest, working: working})
}

// PackSave packs a save of rec's session beside a harness that may still be
// working ([saver]), held to the rule of a pack beside a working harness: a
// copy of the directory made beside a running run resumes whole in another
// box (measured on 1.4.25), and a tool output written as it packs refuses
// that save, which the next one retries. The record refuses no save.
func (Muse) PackSave(paths Paths, rec sessionRecord, staged, dest string) (string, error) {
	return museOnDemand(paths, rec.id, packAt{staged: staged, dest: dest, working: true}), nil
}

// museOnDemand is a pack the engine makes of session outside the run's own
// script, at at.
func museOnDemand(paths Paths, session string, at packAt) string {
	return "s=" + shellword.Quote(session) + " packed=\n" + musePack(paths, at) +
		fmt.Sprintf("[ -n \"$x\" ] || exit %d\n[ -n \"$packed\" ] || exit %d\n", packNothing, packFailed)
}

// museSwitchesOff is every variable that moves what a Muse Code run reads or
// adds, removed whatever set it: XDG_CONFIG_HOME and XDG_DATA_HOME move its
// settings, login and sessions away from the paths this runner writes, packs
// and seeds ([Paths.MuseConfig], [Paths.MuseSessions]); and
// TBH_EVAL_APPEND_SYSTEM_PROMPT_FILE appends a file to its system prompt
// beside the seat's (measured on 1.4.25).
var museSwitchesOff = []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "TBH_EVAL_APPEND_SYSTEM_PROMPT_FILE"}

// Output is where a job writes under `--json`: its stream is its result,
// decoded whole or followed ([museEvents]).
func (Muse) Output(paths Paths) Output {
	return Output{Stdout: paths.Result(), Events: true, Unset: museSwitchesOff}
}

// routing answers [router] with nothing: a Muse Code run's calls go where its
// login says (auth.json's providers.meta.api_base_url), never where an entry's
// env does. Measured on 1.4.25 with the login at one stand-in and
// ANTHROPIC_BASE_URL, OPENAI_BASE_URL and OPENROUTER_BASE_URL, which its binary
// names, at another: for muse-stub-1, claude-sonnet-4-5 and gpt-5 every request
// reached the login's.
func (Muse) routing() []routeVar { return nil }

// Pins is the run's posture, over whatever the seat's env, the image or a
// profile set: the launcher's update check and background download off
// (MUSE_NO_AUTO_UPDATE; the bare binary makes none).
func (Muse) Pins(context.Context, sandbox.RunRequest, Paths) []Pinned {
	return []Pinned{{Name: "MUSE_NO_AUTO_UPDATE", Value: "1"}}
}

// Events is a new decoder for one stream, read whole or followed ([Decoder]).
func (Muse) Events() Decoder { return &museEvents{} }

// Parse decodes a whole stream already in hand: the result of a run whose
// result IS its stream.
func (Muse) Parse(stdout []byte) sandbox.Result { return decodeAll(&museEvents{}, stdout) }

// museLayer is the run's telemetry off, set for this run alone over the box
// home's settings (`-c`, measured on 1.4.25: the home's other settings and MCP
// servers load beside it, and the file is not written); 26 connections to
// api.meta.ai over two runs without it, none with it. The standing
// instructions are no `-c`, which would put them on the command line
// ([museMergeSystem]).
const museLayer = `-c telemetry.enabled=false`

// museMergeSystem is the box home's settings at path with `run.system_prompt_append` set,
// which Muse adds at the very end of its own instructions and re-reads on
// every resume (measured on 1.4.25), to the home's own append with system
// after it, held to [museSystemMax] together; every other setting stays as
// the home has it: raw, the home's own as held ([Muse.WriteConfig]). A file
// that is no JSON object, or an append that is no string, is refused, naming
// it. THE RUN'S SCRIPT WRITES THEM, its record first ([launchedStands]).
func museMergeSystem(path string, raw []byte, system string) ([]byte, error) {
	var err error
	settings := map[string]json.RawMessage{"schema_version": json.RawMessage("1")}
	if len(bytes.TrimSpace(raw)) > 0 {
		settings = nil
		if err = json.Unmarshal(raw, &settings); err != nil || settings == nil {
			return nil, fmt.Errorf("executor: the box home's Muse Code settings (%s) are no JSON object (%v): "+
				"fix or remove the file in the box's image", path, err)
		}
	}
	run := map[string]json.RawMessage{}
	if held, ok := settings["run"]; ok {
		if err = json.Unmarshal(held, &run); err != nil || run == nil {
			return nil, fmt.Errorf("executor: the box home's Muse Code settings (%s) hold a `run` that is no "+
				"object (%v): fix or remove it in the box's image", path, err)
		}
	}
	appended := system
	if held, ok := run["system_prompt_append"]; ok {
		var own string
		if err = json.Unmarshal(held, &own); err != nil {
			return nil, fmt.Errorf("executor: the box home's Muse Code settings (%s) hold a "+
				"run.system_prompt_append that is no string (%v): fix it in the box's image", path, err)
		}
		if own != "" {
			appended = own + "\n\n" + system
		}
		if n := len(appended); n > museSystemMax {
			return nil, fmt.Errorf("executor: the box home's run.system_prompt_append (%s, %d bytes) and this "+
				"run's standing instructions (%d bytes) come to %d bytes, and Muse Code takes at most %d: "+
				"shorten the home's or the seat's system prompt or its policies", path, len(own),
				len(system), n, museSystemMax)
		}
	}
	if run["system_prompt_append"], err = json.Marshal(appended); err != nil {
		return nil, fmt.Errorf("executor: encoding the standing instructions for Muse Code: %w", err)
	}
	if settings["run"], err = json.Marshal(run); err != nil {
		return nil, fmt.Errorf("executor: encoding Muse Code's settings: %w", err)
	}
	blob, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("executor: encoding Muse Code's settings: %w", err)
	}
	return blob, nil
}

// museSwitchedOff refuses a run where the box home switches off what carries
// Crewlet's own contract, each silent in 1.4.25 (measured): the notes plugin
// of a run with notes or skill loads, by `plugins.activation` "off", a
// disable in installed.json ([Paths.MuseInstalled]), a note hook's reject or
// an installed.json Muse cannot read; a seat skill, by
// `skills.activation.user` "off" on its file. The nested hook alone never
// refuses: off with the plugin, or rejected alone, it is left out and
// the lines naming why are returned for the run's skip log. The records are
// read before the script's remove and install, which would reset them; a run
// that needs the plugin for nothing else leaves it alone
// ([Paths.MusePluginOff]). raws is the home's settings as held and, over a shared
// store, as they stand: an off on any run's plugin there is one for every run's.
func museSwitchedOff(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, paths Paths,
	raws [][]byte) ([]string, error) {
	path := paths.MuseSettings()
	type museOffs struct {
		Plugins struct {
			Activation map[string]json.RawMessage `json:"activation"`
		} `json:"plugins"`
		Capabilities map[string]struct {
			Enabled *bool `json:"enabled"`
		} `json:"runtime_capabilities"`
		Skills struct {
			Activation struct {
				User map[string]json.RawMessage `json:"user"`
			} `json:"activation"`
		} `json:"skills"`
	}
	settings := make([]museOffs, len(raws))
	for i, raw := range raws {
		_ = json.Unmarshal(raw, &settings[i]) // a value that does not decode switches nothing off
	}
	installed, storeOff, err := museInstalledOff(ctx, box, paths)
	if err != nil {
		return nil, err
	}
	// ONE FOR A PLUGIN THAT IS GONE counts no more: it was another run's, over by now. One
	// for the id every box's run may have, or this box's own, always does.
	counts := func(plugin string) bool {
		return museOwnID().MatchString(plugin) && (plugin == museNotesPlugin || plugin == paths.MuseOwnPlugin() || installed[plugin])
	}
	rejected := func(id string) (whys []string) {
		for _, s := range settings {
			for key, c := range s.Capabilities {
				plugin, hook, _ := strings.Cut(strings.TrimPrefix(key, "plugin:"), ":hook:")
				if hook == id && counts(plugin) && c.Enabled != nil && !*c.Enabled {
					whys = append(whys, fmt.Sprintf("%s sets runtime_capabilities.%q.enabled to false (`muse plugins reject`)", path, key))
				}
			}
		}
		return whys
	}
	var off []string
	for _, s := range settings {
		for plugin, set := range s.Plugins.Activation {
			if counts(plugin) && string(set) == `"off"` {
				off = append(off, fmt.Sprintf(`%s sets plugins.activation.%s to "off"`, path, plugin))
			}
		}
	}
	for _, h := range museNoteHooks {
		off = append(off, rejected(h.id)...)
	}
	off = append(off, rejected(museEndHookID)...)
	off = saidOnce(append(off, storeOff...))
	notes := req.Steer.Set() || req.SkillLoads.Set()
	nestedOff := saidOnce(slices.Concat(off, rejected(museNestedHookID)))
	// A PERSON'S RECORD STAYS: the remove and install would reset it, so a run
	// that needs the plugin for nothing the person left on leaves it alone.
	if err = museMarkPluginOff(ctx, box, paths, len(off) > 0 || len(nestedOff) > 0 && !notes); err != nil {
		return nil, err
	}
	var said []string
	if notes {
		said = off
	}
	for _, s := range req.Skills {
		file := paths.MuseSkills() + "/" + s.Listed() + "/SKILL.md"
		if string(settings[0].Skills.Activation.User[file]) == `"off"` {
			said = append(said, fmt.Sprintf(`%s sets skills.activation.user[%q] to "off", the seat skill %s`,
				path, file, s.Listed()))
		}
	}
	if len(said) > 0 {
		return nil, fmt.Errorf("executor: the box home switches off what the run brings of its own, which Muse "+
			"Code would then go without unseen, and the run never switches back on what a person switched off: "+
			"%s; undo that there (`muse plugins enable` or `approve`, `muse skills enable`), or run without "+
			"notes, skill loads and skills%s", strings.Join(said, "; "), museOffLasts(said))
	}
	return nestedOff, nil
}

// museInstalledOff is the plugins installed.json ([Paths.MuseInstalled]) holds, and what it says
// of the notes plugin, read by the box's shell as Muse reads it: a disable
// (`plugins.<id>.enabled` false), or the file there and unreadable (a link,
// not a regular file, not readable, no JSON object), which leaves Muse with no
// plugin at all (measured on 1.4.25). A missing file says nothing.
func museInstalledOff(ctx context.Context, box sandbox.Sandbox, paths Paths) (map[string]bool, []string, error) {
	file := paths.MuseInstalled()
	q := shellword.Quote(file)
	res, err := box.Exec(ctx, "if [ -L "+q+" ] || { [ -e "+q+" ] && { [ ! -f "+q+" ] || [ ! -r "+q+" ]; }; }; "+
		"then echo unreadable; elif [ -f "+q+" ]; then echo read; cat -- "+q+"; fi; exit 0", sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return nil, nil, fmt.Errorf("executor: reading the box home's Muse Code plugin store (%s): %w", file, err)
	}
	unreadable := []string{file + " is there but no regular file Muse Code can read, which leaves it no plugin"}
	head, body, _ := strings.Cut(res.Stdout, "\n")
	switch head {
	case "unreadable":
		return nil, unreadable, nil
	case "read":
	default:
		return nil, nil, nil
	}
	var store struct {
		Plugins map[string]struct {
			Enabled *bool `json:"enabled"`
		} `json:"plugins"`
	}
	if read := json.Unmarshal([]byte(body), &store) == nil; !read {
		return nil, []string{file + " does not read as JSON, which leaves Muse Code no plugin"}, nil
	}
	installed, off := map[string]bool{}, []string(nil)
	for id, p := range store.Plugins {
		installed[id] = true
		if museOwnID().MatchString(id) && p.Enabled != nil && !*p.Enabled {
			off = append(off, fmt.Sprintf("%s sets plugins.%s.enabled to false (`muse plugins disable`)", file, id))
		}
	}
	return installed, off, nil
}

// museMarkPluginOff records for the run's script whether a person switched the
// notes plugin off ([Paths.MusePluginOff]): present, the script neither
// removes, installs nor approves it, so the person's record stays as it is.
func museMarkPluginOff(ctx context.Context, box sandbox.Sandbox, paths Paths, off bool) error {
	q := shellword.Quote(paths.MusePluginOff())
	cmd := "rm -f -- " + q
	if off {
		cmd = "mkdir -p " + shellword.Quote(paths.WorkDir()) + " && : > " + q
	}
	return execOK(ctx, box, cmd, "recording whether the box home switched the run's notes plugin off")
}

// musePutBack is the shell putting the home's own settings back over the
// run's once Muse has stopped, by its script or the next run's clear
// ([putBackHome]): a whole copy, so the run's MCP servers and the notes
// plugin's approval go with it, and a later run's install and approval of the
// plugin take as well (measured on 1.4.25).
func musePutBack(paths Paths) string {
	return paths.museSettings().putBack()
}

// museMCPServer is one server as Muse's settings read it (1.4.25): an HTTP
// server by its url and headers, a command `type: stdio`; the engine's own
// REQUIRED, so a run that cannot reach it fails before its model ("Required MCP
// server `crewlet` failed during startup", rc 1, measured), where one of the
// company's is left out and said ([museMissing]); and the engine's call wait as
// `tool_timeout_sec`, past which a call answers "tool timed out" (measured),
// where Muse's own is 300 seconds. Both are settings-file fields alone: `-c`
// refuses tool_timeout_sec.
type museMCPServer struct {
	Type              string            `json:"type,omitempty"`
	URL               string            `json:"url,omitempty"`
	Headers           map[string]string `json:"headers,omitempty"`
	Command           string            `json:"command,omitempty"`
	Args              []string          `json:"args,omitempty"`
	Env               map[string]string `json:"env,omitempty"`
	Required          bool              `json:"required"`
	ToolTimeoutSec    int64             `json:"tool_timeout_sec,omitempty"`
	StartupTimeoutSec int               `json:"startup_timeout_sec,omitempty"`
}

// museMCP is s in Muse's own vocabulary ([museMCPServer]).
func museMCP(s sandbox.MCPServer) museMCPServer {
	out := museMCPServer{Required: s.AlwaysLoaded, StartupTimeoutSec: waitSeconds(s.StartTimeout)}
	if s.Transport == sandbox.TransportHTTP {
		out.URL, out.Headers = s.URL, s.Headers
	} else {
		out.Type, out.Command, out.Args, out.Env = "stdio", s.Command, s.Args, s.Env
	}
	if s.CallTimeout > 0 {
		// WHOLE SECONDS, rounded up, so the harness never cancels a call
		// the engine still waits for.
		out.ToolTimeoutSec = int64((s.CallTimeout + time.Second - 1) / time.Second)
	}
	return out
}

// writeMuseServers writes each of servers as dir/<name>-<nonce>.json, which
// the run's script adds to its settings under that name ([museWiring]), the
// model offered its tools as `mcp__<name>_<nonce>__<tool>`, nonce its
// session's ([sessionNonce]), stable across the session's runs; a
// repository's `.mcp.json` naming one refuses the run ([museServersHeld]), and
// the home's makes the add refuse it: refused for a name that is not a
// file's, which `muse mcp add-json` would be handed whole.
func writeMuseServers(ctx context.Context, box sandbox.Sandbox, dir string, servers map[string]sandbox.MCPServer,
	nonce string) error {

	for name, s := range servers {
		full := name + "-" + nonce
		if !museServerName(full) {
			return fmt.Errorf("executor: the MCP server %q is not named as Muse Code reads a server's name: "+
				"letters, digits, '-' and '_' (rename it in the seat's MCP servers)", name)
		}
		if err := writeJSON(ctx, box, dir+"/"+full+".json", museMCP(s)); err != nil {
			return fmt.Errorf("executor: writing the MCP server %q for Muse Code: %w", name, err)
		}
	}
	return nil
}

// museServerNameShown is the longest server name Muse Code shows the model
// as it is: a server's tools come under one entry, `mcp__<name>`, of at most
// 31 characters, and a longer name is shown as a hash of it, which runs all
// the same (measured on 1.4.25, names of up to 70 characters).
const museServerNameShown = 26

// museServerName reports whether name, a server's name with the run's suffix,
// is one a file and a shell word carry as it is: its file, `<name>.json`,
// within the 255 bytes a file's name takes.
func museServerName(name string) bool {
	if name == "" || len(name)+len(".json") > 255 {
		return false
	}
	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

// WriteConfig writes what a Muse Code run reads of its own: its standing
// instructions, told of notes where it reads them, into the home's settings
// ([museMergeSystem]), refused past [museSystemMax]; its MCP servers
// ([writeMuseServers]) with a fresh session's beside them
// ([freshSessionWiring]), each named for its session; its skills; its
// plugin, note helper, take config and checkouts' launch
// ([writeMuseCheckouts]); and its brief, and the brief a new session is handed in a
// continued one's place, which `--prompt-file` names.
func (m Muse) WriteConfig(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, session Session,
	paths Paths) (string, error) {
	box = homeFiles(box)
	if session.ID == "" || (session.Continues && session.Fresh == "") {
		return "", errors.New("executor: a Muse Code run names no session to name its MCP servers for")
	}
	system := req.System
	taken, err := m.checkoutHome(paths).start.look(ctx, box, nil, false)
	if err != nil {
		return "", err
	}
	if taken {
		system = strings.TrimSpace(system + "\n\n" + m.checkoutHome(paths).start.sentence(paths.MuseCheckoutSections()))
	}
	if req.Steer.Set() {
		system = withNoteInstruction(system, m.NoteInstruction())
	}
	system = homesettings.Instructions(system)
	if n := len(system); n > museSystemMax {
		return "", fmt.Errorf("executor: this run's standing instructions are %d bytes, and Muse Code takes "+
			"at most %d (run.system_prompt_append): shorten the seat's system prompt or its policies", n,
			museSystemMax)
	}
	// THE NOTE HELPER IN EVERY BOX ITS MACHINE HAS A BUILD FOR, whose nested
	// hook hands a checkout cloned during the run ([museNestedCommand]); a box
	// with none starts without it, unless notes or loads need the helper. BEFORE
	// THE HOLD, which may give a dead run's back by it ([homeSettings.settle]).
	nested := true
	noHelper := writeNoteHelper(ctx, box, paths.MuseNoteHelper())
	if errors.Is(noHelper, errNoHelperBuild) && !req.Steer.Set() && !req.SkillLoads.Set() && req.Hold == "" {
		nested = false
	} else if noHelper != nil {
		return "", noHelper
	}
	served, err := runServers(ctx, box, paths,
		serversTaken{helper: paths.MuseNoteHelper(), noHelper: noHelper, ahead: true}, req.MCPServers)
	if err != nil {
		return "", err
	}
	// THE HOME'S OWN SETTINGS HELD FIRST, before any other write to the home, and every
	// read of them is of the held bytes, the home's own however another run
	// holding the file left it ([holdHomeAt]); the launch puts them back where
	// the run does not start ([Runner.putBackUnstarted]).
	held, err := holdHomeBytes(ctx, box, paths.museSettings())
	if err != nil {
		return "", err
	}
	// THE RUN'S SKILLS NEXT, before anything else of it is written: another
	// live run may use one's name for another text, which refuses this one.
	if err = writeMuseSkills(ctx, box, req.Skills, paths); err != nil {
		return "", err
	}
	// A STORE OUT OF THE HOME is other boxes' too, and its runs' plugins carry an id
	// each ([Paths.MuseOwnPlugin]). A person's off is read once the dead runs' are out.
	store := museLeasedPlugin(paths).dir
	sides, err := homeSides(ctx, box, paths.Home, map[string]string{store: store})
	if err != nil {
		return "", err
	}
	shared, off := sides[store] == homeOutside, [][]byte{held}
	if shared {
		if err = museLookOver(ctx, box, paths); err != nil {
			return "", err
		}
		live, readErr := museLiveSettings(ctx, box, paths)
		if readErr != nil {
			return "", readErr
		}
		off = append(off, live)
	}
	nestedOff, offErr := museSwitchedOff(ctx, box, req, paths, off)
	if offErr != nil {
		return "", offErr
	}
	notes, loads := req.Steer.Set(), req.SkillLoads.Set()
	settings := held
	if system != "" {
		if settings, err = museMergeSystem(paths.MuseSettings(), held, system); err != nil {
			return "", err
		}
	}
	if err := recordLaunched(ctx, box, paths, settings); err != nil {
		return "", err
	}
	names := museServerNames(req.MCPServers, sessionNonce(session.ID))
	if f := freshSessionWiring(req, session); f != nil {
		names = append(names, museServerNames(f.MCPServers, sessionNonce(session.Fresh))...)
	}
	if err := museServersHeld(ctx, box, names); err != nil {
		return "", err
	}
	if err := writeMuseServers(ctx, box, paths.MuseServers(), served, sessionNonce(session.ID)); err != nil {
		return "", err
	}
	// THE NESTED HOOK SWITCHED OFF is left out, said once in the skip log;
	// where the notes or loads reinstall the plugin, which drops a person's
	// reject of it, the held settings bring it back.
	var skipped []string
	if nested && len(nestedOff) > 0 {
		nested, skipped = false, []string{"a repository cloned during the run is not handed its instructions and " +
			"skills: the box home switches off the hook that hands it, and the run never switches it back on: " +
			strings.Join(nestedOff, "; ")}
	}
	if err := writeMuseCheckouts(ctx, box, req, paths, held, taken, nested, shared, skipped); err != nil {
		return "", err
	}
	if f := freshSessionWiring(req, session); f != nil {
		if err := writeMuseServers(ctx, box, paths.MuseServersFresh(), freshServers(f.MCPServers, served),
			sessionNonce(session.Fresh)); err != nil {
			return "", err
		}
		if notes || loads || req.Hold != "" {
			take, err := hookTakeConfig(f.MCPServers, f.Steer, f.SkillLoads, "")
			if err != nil {
				return "", err
			}
			if err = box.WriteFile(ctx, paths.MuseTakeConfigFresh(), take); err != nil {
				return "", fmt.Errorf("executor: writing the note helper's config for a new session: %w", err)
			}
		}
	}
	if err := writeHookHold(ctx, box, req, session, paths); err != nil {
		return "", err
	}
	if err := box.WriteFile(ctx, paths.Brief(), []byte(req.Brief)); err != nil {
		return "", fmt.Errorf("executor: writing the brief: %w", err)
	}
	if req.Resume != "" && req.FreshBrief != "" {
		if err := box.WriteFile(ctx, paths.FreshBrief(), []byte(req.FreshBrief)); err != nil {
			return "", fmt.Errorf("executor: writing the brief a new session is handed: %w", err)
		}
	}
	return paths.MuseSettings(), nil
}

// museAsks is the Stop hook's flags that ask at the hold route, nil for a run
// with none: its main records named by the run's count ([Paths.CountRecord]),
// and, under the run's cap, the lines its sub-agents' held at the launch
// ([Paths.MuseChildLines]), whose requests since count to it, the hook listing
// them itself; and Muse's stdout, whose size the end's mark records
// ([museEndedReport]).
func museAsks(req sandbox.RunRequest, paths Paths) []string {
	if req.Hold == "" {
		return nil
	}
	return append(append(hookHoldArgs(paths), "-pointer", paths.CountRecord(),
		"-report", Muse{}.Output(paths).Stdout),
		hookCapArgs(req.Limits.MaxTurns, "-child-lines", paths.MuseChildLines())...)
}

// writeMuseCheckouts writes what a run's plugin and its checkouts need, the
// note helper written already: the checkouts' launch config
// ([Muse.checkoutHome]), taken where the start directory is somebody else's
// ([startRules.look]); the take config where the run has notes, loads or a hold route; and the plugin
// ([musePluginManifest]) where it has any hook, the nested one where hooked;
// skipped, lines the launch keeps in the run's skip log. settings is the
// home's own as held. A box with no helper starts without the checkouts, its
// gate saying so.
func writeMuseCheckouts(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, paths Paths,
	settings []byte, taken, hooked, shared bool, skipped []string) error {
	notes, loads, hold := req.Steer.Set(), req.SkillLoads.Set(), req.Hold != ""
	var nested []string
	if hooked {
		nested = museNestedCommand(paths)
	}
	rules, skills := museForeignOn(settings)
	spec := museCheckouts(paths, !taken, rules, skills)
	spec.Skipped = skipped
	launch := Muse{}.checkoutHome(paths).launchConfig(paths, spec, req.ReportedRepos)
	err := box.WriteFile(ctx, paths.MuseCheckoutLaunch(), launch)
	if err != nil {
		return fmt.Errorf("executor: writing what hands the run's repositories their instructions: %w", err)
	}
	if notes || loads || hold {
		var take []byte
		if take, err = hookTakeConfig(req.MCPServers, req.Steer, req.SkillLoads, ""); err != nil {
			return err
		}
		if err = box.WriteFile(ctx, paths.MuseTakeConfig(), take); err != nil {
			return fmt.Errorf("executor: writing the note helper's config: %w", err)
		}
	}
	if !notes && !loads && !hold && nested == nil {
		return nil
	}
	id, through := museNotesPlugin, []string(nil)
	if shared {
		id = paths.MuseOwnPlugin()
		through = []string{paths.MuseOwnHook(), id}
		if err = box.WriteFile(ctx, paths.MuseOwnHook(), []byte(museOwnHook(paths))); err != nil {
			return fmt.Errorf("executor: writing what keeps the run's plugin to its own sessions: %w", err)
		}
		if err = museLeasedPlugin(paths).claim(ctx, box, id+museMarked); err != nil {
			return err
		}
	}
	manifest, err := musePluginManifest(id, through, paths.MuseNoteHelper(), paths.MuseTakeConfig(), notes, loads, nested,
		museAsks(req, paths))
	if err != nil {
		return err
	}
	if err = box.WriteFile(ctx, paths.MuseNotesPlugin()+"/.muse-plugin/plugin.json", manifest); err != nil {
		return fmt.Errorf("executor: writing the run's plugin: %w", err)
	}
	return nil
}

// museWiring is the part of a run's script that wires what its launch wrote
// ([Paths.LaunchedSettings]), in a copy ([museAside]), before the home's file holds it: an
// earlier run's notes plugin removed, and this run's installed and approved where it has
// one; and each of this run's MCP servers recorded ([Paths.MuseServersAdded]) and added whole,
// beside the home's own, an earlier run's gone already ([musePutBack]). `muse mcp add-json`
// drops nothing (measured on 1.4.25 and 1.5.5), so it changes the text itself. A plugin Muse would not take leaves the run without its notes, as
// its error stream says; a server it would not add fails the run.
// The install's answer is kept whole ([Paths.MuseNotesInstall]) for the
// confirm to read the package's digest from, and removed where the approval
// failed.
func museWiring(paths Paths) string {
	q := shellword.Quote
	plugin := paths.MuseNotesPlugin()
	errs := q(paths.MuseWiringError())
	installed := q(paths.MuseNotesInstall())
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	added, wired := q(paths.MuseServersAdded()), q(paths.MuseWired()+"/muse/settings.json")
	// NOT OVER A PERSON'S OFF ([museSwitchedOff]): the remove and install
	// reset a disable and a reject, so where one stands they are skipped.
	off := q(paths.MusePluginOff())
	own := museLeasedPlugin(paths)
	line(`if [ -f %s ]; then mn=%s; else mn=%s; fi`, q(own.record), paths.MuseOwnPlugin(), museNotesPlugin)
	line(`[ -e %s ] || musealone plugins remove "$mn" --json > /dev/null 2>&1; rm -f %s`, off, installed)
	line(`musewired || exit 1`)
	line(`if [ ! -e %s ] && [ -f %s ]; then`, off, q(plugin+"/.muse-plugin/plugin.json"))
	line(`  chmod 0755 %s %s 2> /dev/null`, q(paths.MuseNoteHelper()), q(paths.MuseOwnHook()))
	line(`  museplug || { museunplugged; rm -f %s; musewired || exit 1; }`, installed)
	line(`fi`)
	line(`for f in %s/*.json; do`, q(paths.MuseServers()))
	line(`  [ -f "$f" ] || continue`)
	line(`  n=${f##*/}; n=${n%%.json}`)
	line(`  printf '%%s\n' "$n" >> %s; mj=$(cat "$f")`, added)
	line(`  musealone mcp add-json "$n" "$mj" --user > /dev/null 2> %s && grep -qF "\"$n\"" %s || { echo "crewlet: the MCP server $n could not be added to the run's settings, so the run does not start: $([ ! -f %s ] || %s < %s)" >&2; exit 1; }`,
		errs, wired, errs, saidStart(museSaidMax), errs)
	line(`done`)
	line(`[ ! -f %s ] || { ( umask 077; cat < %s > %s ) && rm -f %s; } || exit 1`, wired, wired, q(paths.LaunchedSettings()), q(paths.LaunchedSettings()+heldNone))
	line(`musealoneover; rm -f %s`, errs)
	return b.String()
}

var _ homeLeaver = Muse{}

// homeLeft places what a Muse Code clear can leave: the home's settings,
// which hold both the servers a run added and its standing instructions.
func (m Muse) homeLeft(paths Paths, kind sandbox.HomeLeftKind) (string, string, bool) {
	if kind == sandbox.HomeLeftSettings {
		return "Muse Code", paths.MuseSettings(), true
	}
	at, ok := checkoutLeft(m.checkoutHome(paths), kind)
	return "Muse Code", at, ok
}

// artifactFiles is the files a Muse Code run leaves in its box of its own
// beside its sessions, which a later run must not find ([artifactHolder]):
// the note helper, its take configs, its answer to the notes plugin's install,
// the count of its subagents' lines its script kept and the names of their
// records it wrote for the live count, the marker of an end a background shell
// made it take ([museHeldOpen]), and its checkouts'
// launch config, sections, foreign rules list and the home rules file's
// opening text ([Muse.checkoutHome]), and the names of the servers it added,
// which its guard reads ([museGuard]). The home's held settings stay for the
// clear to put the home's back by ([Muse.homeRestore]); the home's settings,
// skills, instructions and plugins, its sessions and its login are kept.
func (Muse) artifactFiles(p Paths) []string {
	return append(launchedArtifacts(p), p.MuseChildLines(), p.MuseChildRecords(), p.MuseChildRecords()+".next", p.MuseHeldOpen(), p.MuseTakeConfig(), p.MuseTakeConfigFresh(), p.MuseNoteHelper(),
		p.MuseNotesInstall(), p.MuseCheckoutLaunch(), p.MuseCheckoutSections(), p.MuseStartAsked(),
		p.MusePluginLeased(), p.MuseOwnHook(), p.MusePluginOff(), p.MuseWiringError(), p.MuseServersAdded())
}

// artifactDirs is the directories a Muse Code run leaves of its own
// ([artifactDirHolder]): its MCP servers, a fresh session's, its plugin, and
// the copy of its settings a killed one was wiring.
// Its skills sit beside the home's own, given up as it ends ([releaseRunSkills]).
func (Muse) artifactDirs(p Paths) []string {
	return []string{p.MuseServers(), p.MuseServersFresh(), p.MuseNotesPlugin(), p.MuseWired()}
}

// museChargeBytes is the fewest bytes a Muse Code session's brief is counted
// at a token: one, the most tokens any estimate can make of n bytes, since
// Muse's own estimate was not read.
const museChargeBytes sandbox.Charge = 1

// sessionTraits is how a relaunch judges a Muse Code session, each value the
// one that never under-counts its next request, since Muse compacts at its
// catalogue's window for the model (api.meta.ai's, behind a sign-in), which
// the session's record does not hold (measured on 1.4.25). Its box says no
// point, so the relaunch always hands the summarized telling.
//   - CallKeyingNone: no reading of the session thins a telling;
//   - [museChargeBytes].
func (Muse) sessionTraits() sandbox.SessionTraits {
	return sandbox.SessionTraits{CallKeying: sandbox.CallKeyingNone, Charge: museChargeBytes}
}
