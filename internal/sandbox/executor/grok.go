package executor

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/BurntSushi/toml"
	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

func init() { Register(Grok{}) }

// GrokName is this runner's config name.
const GrokName = "grok"

// Grok drives xAI's Grok Build headless (`grok --prompt-file
// --output-format streaming-json`), measured on 2.0.15, which runs Cursor's
// agent harness underneath (docs/concepts/code-sandbox.md, "Grok Build").
//
// A run loads what a person's Grok loads, its sign-in in its shell; the box
// is the boundary. Its settings are the box's with its own tables laid in
// ([grokMergeConfig]), its standing instructions a rule file they name
// ([grokConfig]). Its session is a store under agent-host/sessions, packed
// with its subagents' and restored by its script ([grokSessionGate],
// [grokPackAt]), read through grok_helper.mjs. Every run is
// `--always-approve`; SIGTERM ends it with 143, its session kept (end.go).
type Grok struct{}

var (
	_ Harness        = Grok{}
	_ carrier        = Grok{}
	_ saver          = Grok{}
	_ artifactHolder = Grok{}
	_ sessionJudge   = Grok{}
	_ inPlaceGate    = Grok{}
	_ storeCounted   = Grok{}
	_ trimmer        = Grok{}
)

// NewGrok returns the runner.
func NewGrok() *Runner { return New(Grok{}) }

// Name is the harness's key in the runner registry.
func (Grok) Name() string { return GrokName }

// MCPCallCeiling is none: `tool_timeout_sec` carries the bridge's own bound
// ([grokConfig]), which 2.0.15 honours: a 3-second bound cut a 6-second call
// off, and with none an 8-second call finished (measured).
func (Grok) MCPCallCeiling() time.Duration { return 0 }

// ResidentPeak is measured on 2.0.15 (residentpeak.go) as its whole tree:
// the agent-host daemon a run starts is summed with grok's own process, and
// the daemon holds the most (2,374 of 2,505 MiB at 256 MiB). Each resume sent
// the whole padded session in its one request (268,651,311 bytes at 256 MiB),
// so 2.0.15 resumes every session a take keeps.
func (Grok) ResidentPeak() ResidentPeak { return measuredPeak("2.0.15", 489, 570, 982, 1499, 2534) }

// Resumes says Grok Build continues a session it ran: `-r` on an id its
// sessions directory holds resumes it, whatever directory the run starts in
// (measured on 2.0.15).
func (Grok) Resumes() bool { return true }

// grokSupported is the one Grok Build release this runner is written for, its
// profile's executor floor ([runnerFloor]), every behaviour here measured on
// it. An older box, or one whose release cannot be read, is refused before
// anything runs; a newer one runs a session of its own and never continues
// one; and a session continues only where its writer and the box both run it
// exactly ([Grok.Continues], [grokSessionGate]).
func grokSupported() string { return runnerFloor(GrokName) }

// Session is the session a Grok Build run works in ([Harness.Session]): the one
// it continues, or a new one under a UUID minted for it, which `-s` starts a
// session under; and, for a run that continues one, a second UUID for the
// session it starts instead where its box holds that one neither way.
func (Grok) Session(req sandbox.RunRequest) Session {
	if req.Resume != "" {
		return Session{ID: req.Resume, Continues: true, Fresh: uuid.NewString(),
			Replaces: req.Carried != nil && req.Carried.Replace}
	}
	return Session{ID: uuid.NewString()}
}

// Script is the run as ONE SCRIPT ([grokScript]), so the wrapper's
// redirections (the stream, the error file) reach each step.
func (Grok) Script(req sandbox.RunRequest, session Session, paths Paths, _ string) string {
	return grokScript(req, session, paths, sandbox.JobStopGrace)
}

// grokDenied is every tool of Grok Build 2.0.15 a run removes by name, each one
// it offers a run and takes as a `--disallowed-tools` name (measured;
// TestGrokDeniesOnlyToolsItIsOffered): SwitchMode, into plan mode, which waits
// on an approval a headless run cannot give; Execute, whose background runs
// outlive the turn and skip the run's hooks; AskQuestion, answered only "No user
// is available"; and CreateGoal and UpdateGoal, capped or not, as 2.0.15
// continues a goal with no bound that stops it cleanly: `--max-turns` holds each
// turn alone and its hooks fire at a tool's end and after the goal loop, never
// at a request (measured: 387 requests in 54 s uncapped, 276 in 40 s at a cap
// of 3, still going). Every other tool stays, Task's subagents included.
var grokDenied = []string{"AskQuestion", "SwitchMode", "Execute", "CreateGoal", "UpdateGoal"}

// grokShellWait is the seconds Grok Build leaves a run's background shells once
// its latest turn has ended: a year, past any run's length, as it would stop
// them under a sub-agent still at work ([grokOver] ends the run instead).
const grokShellWait = "31536000"

// grokWebTools are Grok Build's own web tools, removed where the entry denies
// web ([sandbox.RunRequest.WebDenied]): `--disable-web-search`, after which
// 2.0.15 offered a run no web tool (measured), and it ships no fetch.
const grokWebOff = "--disable-web-search"

// grokRouting is every variable measured to move or sign a Grok run's
// requests, which reaches `grok` as the box or the entry sets it
// (TestAGrokRunsRequestsGoWhereAPersonsWould).
var grokRouting = slices.Concat(routes(roleEndpoint, "GROK_XAI_API_BASE_URL", "GROK_MODELS_BASE_URL"),
	routes(roleSigns, "GROK_CODE_XAI_API_KEY", "GROK_AUTH_PROVIDER_COMMAND"))

// routing answers [router] with [grokRouting].
func (Grok) routing() []routeVar { return grokRouting }

// grokScript is a Grok Build run's script, giving its harness stop to go once
// asked to end: the end protocol (end.go); the release read and held to
// [grokSupported]; the session named, restored where it was carried, and
// recorded ([grokSessionGate], [Paths.SessionRecord]); the harness run in the
// box home under the end protocol ([launchHarness]); and, once it exits, the
// requests its daemon logs gained ([grokDaemonUsage]) and its main record
// ([grokMainRecord]) added to the stream, and its session packed
// ([grokCapture]), exiting with the harness's status.
//
// THE BRIEF IS A FILE: `--prompt-file` reads it byte for byte.
func grokScript(req sandbox.RunRequest, session Session, paths Paths, stop time.Duration) string {
	q := shellword.Quote
	parts := []string{
		"grok", "--output-format", "streaming-json",
		// No run asks: a headless one that would is refused the call.
		"--always-approve", "--no-auto-update",
		// MEMORY-V2 CAPTURED BEFORE THE RUN ENDS: 2.0.15 captures a turn once it
		// is over, and cancels a capture still out as it exits, so without the
		// flag one slower than the exit saved nothing (measured: 5 s). Memory is
		// on by the run's settings file ([grokMergeConfig]).
		"--memory-flush",
		// A SUBAGENT ALWAYS HOLDS A RUN: with this flag Grok waits on its
		// subagents with no limit, in place of one wait for them and the shells,
		// ten minutes, that a subagent was cut at.
		"--background-shell-timeout", grokShellWait,
		"--disallowed-tools", q(strings.Join(grokDenied, ",")),
	}
	if req.WebDenied {
		parts = append(parts, grokWebOff)
	}
	if req.Model != "" {
		parts = append(parts, "-m", q(req.Model))
	}
	if req.Effort != "" {
		parts = append(parts, "--reasoning-effort", q(req.Effort))
	}
	// THE TURN CAP AS GROK'S OWN: past it a `max_turns_reached` event, then
	// exit 1 ([grokEvents.Result]), measured on 2.0.15.
	if req.Limits.MaxTurns > 0 {
		parts = append(parts, "--max-turns", strconv.Itoa(req.Limits.MaxTurns))
	}
	parts = append(parts, `--prompt-file "$p" "$sf" "$s"`)

	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	b.WriteString(endPrologue(paths, stop))
	b.WriteString(endHarness(""))
	b.WriteString(grokRelease)
	line(`if [ -z "$n" ] || ! at %s; then printf 'crewlet: this box runs Grok Build %%s, and this runner runs Grok Build %s or newer (a release it cannot read counts as older): install Grok Build %s\n' "${r:-that prints no release}" >&2; exit 1; fi`,
		floorArgs(grokSupported()), grokSupported(), grokSupported())
	line(`p=%s`, q(paths.Brief()))
	b.WriteString(grokSessionGate(session, paths, freshSessionWiring(req, session) != nil))
	b.WriteString(hookHoldGate(req, session, paths))
	line(`printf 'id %%s\ncontinued %%s\nwhy %%s\nrelease %%s\n' "$s" "$k" "$w" "$v" > %s`,
		q(paths.SessionRecord()))
	// THE MAIN SESSION NAMED for the note hooks, which fire in a subagent's
	// session too and take or report only in this one ([Paths.GrokThread]).
	if req.Steer.Set() || req.SkillLoads.Set() || req.Hold != "" {
		line(`printf '%%s\n' "$s" > %s || echo 'crewlet: the session could not be named to the note hooks, so the run takes no notes, reports no skill load and asks nothing at its finish' >&2`,
			q(paths.GrokThread()))
		// THE NOTE HELPER EXECUTABLE, which every hook runs by its path: the
		// box writes it as a plain file ([writeNoteHelper]).
		line(`chmod 0755 %s || echo 'crewlet: the note helper could not be made executable, so the run takes no notes, reports no skill load and asks nothing at its finish' >&2`,
			q(paths.GrokNoteHelper()))
	}
	// IN THE BOX HOME, the run's working directory.
	line(`cd %s || { echo 'crewlet: the box home could not be entered' >&2; exit 1; }`, q(paths.Home))
	// THE GUARD, in the run's directory and environment, before Grok starts: a
	// refused run puts the box's settings back as an ended one does.
	b.WriteString(grokGuard(paths))
	b.WriteString(`grokguard || { ` + strings.TrimSuffix(grokRestoreConfig(paths), "\n") + "; exit 1; }\n")
	// THE CHECKOUTS BELOW THE START DIRECTORY ([Grok.checkoutHome]), and once
	// grok has stopped, on a failure before and on a teardown's signal,
	// ~/.grok/AGENTS.md back, the copies gone, what a firing left out said
	// and the box's own settings back ([grokRestoreConfig]), each whatever
	// came of the others ([everyStep]); a run killed outright leaves the
	// put-back to the next run's clear ([homeKeeper]) and the settings to the
	// next run, which starts from the box's own kept copy.
	home := Grok{}.checkoutHome(paths)
	line(`grokput() { %s; }`, everyStep(home.restore(), home.saySkipped(),
		strings.TrimSuffix(grokRestoreConfig(paths), "\n")))
	line(`grokquit() { trap '' USR1; trap - EXIT TERM INT HUP; end "$harness"; harness=; grokput; exit "$1"; }`)
	line(`trap grokput EXIT; trap 'grokquit 143' TERM; trap 'grokquit 130' INT; trap 'grokquit 129' HUP`)
	line(`mkdir -p %s || exit 1`, q(paths.GrokHome()))
	b.WriteString(home.gate())
	b.WriteString(grokNestedOff())
	// THE DAEMON LOGS AS THE RUN BEGINS, for its spend and count ([grokRunStart]).
	b.WriteString(grokRunStart(paths))
	b.WriteString(recordsDue())
	b.WriteString(grokAgents(paths))
	b.WriteString(grokTurns(paths))
	b.WriteString(sinceShell(openCodeClock))
	watch, unwatch := overWatch(paths, grokOver(paths), overInterrupt)
	b.WriteString(launchWatched(strings.Join(parts, " "), watch, paths))
	b.WriteString(unwatch)
	b.WriteString(grokFlushSkipped(paths))
	b.WriteString(holdStops(paths))
	line(`grokput; trap - EXIT TERM INT HUP`)
	// BEFORE THE DAEMON LINES' MARK, after which every line is a log's.
	b.WriteString(grokMemoryWritten(paths))
	b.WriteString(grokShells(paths))
	b.WriteString(grokAgentsEnded())
	line(`! grokturn | grep -qF '"outcome":"Completed"' || printf '\n%%s\n' %s`, q(`{"type":"`+grokTurnDone+`"}`))
	line(`[ -z "$over" ] || printf '\n%%s\n' %s`, q(`{"type":"`+grokOverEvent+`"}`))
	b.WriteString(grokDaemonUsage(paths))
	b.WriteString(grokNode(paths))
	b.WriteString(grokMainRecord(paths))
	b.WriteString(grokCapture(paths))
	line(`exit "$code"`)
	return b.String()
}

// grokRestoreConfig is the part of a run's script that puts the box's own
// ~/.grok/config.toml back once its harness has exited ([grokBoxConfig]): the
// file kept written into it, through the link the home may keep it as, or
// none where it is empty, and the kept copy then removed, so no
// table of the run's stays in the box's settings and an edit to them between
// runs stands. A run cut off before it leaves the kept copy, which the next
// run starts from.
func grokRestoreConfig(paths Paths) string {
	q := shellword.Quote
	return fmt.Sprintf(`if [ -f %[1]s ]; then { if [ -s %[1]s ]; then cat %[1]s > %[2]s; else rm -f %[2]s; fi; } && rm -f %[1]s %[3]s; fi
`, q(paths.GrokConfigBox()), q(paths.GrokConfig()), q(paths.GrokConfigOurs()))
}

// grokNode is the part of a run's script, and of a pack made on demand, that
// finds, as gn, the node Grok Build's runtime ships, which its helper runs on
// (grok_helper.mjs): where GROK_AGENT_HOST_RUNTIME_DIR names a runtime
// unpacked ahead (an image's), or else under ~/.grok/runtime, where a home's
// first run unpacks one (`<runtime>/<build>/node/bin/node`, node 22 with its
// SQLite, measured on 2.0.15). "" where neither holds one.
func grokNode(paths Paths) string {
	return fmt.Sprintf(`gn=; for gq in "${GROK_AGENT_HOST_RUNTIME_DIR:-%s/runtime}"/*/node/bin/node; do [ -x "$gq" ] && { gn=$gq; break; }; done
`, paths.GrokHome())
}

// grokMainRecord is the part of a run's script that adds to its stream, once
// its harness has exited, the mark ([grokRecordMark]) and the main session's
// record lines its answer is read from ([grokEvents.record]): each message but
// a tool's result, exported by the helper. The stream's lines carry no agent, so a
// background subagent's words there can stand last (measured on 2.0.15); the
// record is the main agent's alone. Nothing where the session left no store
// or no node reads it; the mark on a line of its own, after a stream a killed
// harness left mid-line.
func grokMainRecord(paths Paths) string {
	q := shellword.Quote
	return fmt.Sprintf(`x=%s/"$s"
if [ -n "$gn" ] && [ -s "$x/session.sqlite" ] && [ ! -L "$x" ] && "$gn" --no-warnings %s export "$x/session.sqlite" %s 2> /dev/null; then printf '\n%%s\n' %s; grep -v '^{"tool":' %s 2> /dev/null; fi
`, q(paths.GrokSessions()), q(paths.GrokHelper()), q(paths.GrokRecord()), q(`{"type":"`+grokRecordMark+`"}`),
		q(paths.GrokRecord()))
}

// grokRelease opens every Grok Build run's script: `grok --version` read once
// as v (`grok 2.0.15 (f5c6f2a85b5a, public 1.0.106) [unified]`), its second
// word as r, the numbers that open r as n, and `at MAJOR MINOR PATCH`, true
// where n is that release or newer. A suffix after the numbers is a
// pre-release's, older than its release, so `at` holds n with one to the next
// release down. n is empty where r opens with no MAJOR.MINOR.PATCH.
const grokRelease = `v=$(grok --version < /dev/null 2> /dev/null | head -n 1); r=${v#grok }; r=${r%% *}
n=${r%%[!0-9.]*}; a=${n%%.*}; t=${n#*.}; b=${t%%.*}; c=${t#*.}
case "$n" in [0-9]*.[0-9]*.[0-9]*) ;; *) n= ;; esac
for z in "$a" "$b" "$c"; do case "$z" in ''|*[!0-9]*) n= ;; esac; done
[ ${#a} -le 9 ] && [ ${#b} -le 9 ] && [ ${#c} -le 9 ] || n=
at() { [ "$a" -gt "$1" ] || { [ "$a" -eq "$1" ] && { [ "$b" -gt "$2" ] || { [ "$b" -eq "$2" ] && { [ "$c" -gt "$3" ] || { [ "$c" -eq "$3" ] && [ "$r" = "$n" ]; }; }; }; }; }; }
`

// grokSessionGate is the part of a run's script that names the session its
// harness runs in (s), with `-s` for one it starts or `-r` for one it
// continues (sf), whether it continues the one asked (k) and, where it could
// not, why (w). As [museSessionGate]: the box's copy is continued unless a
// carried archive holds what it does not (a digest not in
// [Paths.SessionDigests]); that archive is restored into [Paths.GrokSessions]
// once it holds the session's store and no link, its digest recorded; neither
// held nor restored, the minted session starts and says why, on the brief a
// new session is handed. The standing instructions need no renewal: 2.0.15
// reads its rule files afresh on every launch, a resumed session's too
// ([grokRuleFile]).
func grokSessionGate(session Session, paths Paths, rewired bool) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	if !session.Continues {
		line(`s=%s sf=-s k=no w=`, q(session.ID))
		return b.String()
	}
	staged := paths.SessionStaging()
	carried := q(paths.SessionCarried())
	in := staged + "/in"
	sessions, projects := q(paths.GrokSessions()), q(paths.GrokProjects())
	restore := strings.Join([]string{
		"rm -rf " + q(staged),
		"mkdir -p " + q(in) + " " + sessions,
		"tar -xzf " + carried + " -C " + q(in) + " < /dev/null > /dev/null 2>&1",
		`y=` + q(in) + `/"$s"`,
		`[ -d "$y" ]`, `[ ! -L "$y" ]`, `[ -s "$y/session.sqlite" ]`, `[ -f "$y/meta.json" ]`,
		// NO LINK ANYWHERE IN IT: the session's files are moved into the home
		// and written by the harness, so one could reach past it.
		`[ -z "$(find ` + q(in) + ` -type l 2> /dev/null)" ]`,
		// THE BOX'S OWN COPY GOES only now, once the archive is known to hold
		// a session; then each subagent's session it carries ([grokPackAt]).
		`rm -rf ` + sessions + `/"$s"`,
		`mv "$y" ` + sessions + `/"$s"`,
		`ge=`,
		`for gc in ` + q(in) + `/*; do [ -d "$gc" ] || continue; gn=${gc##*/}; ` +
			`case $gn in projects) continue;; .*|*[!0-9A-Za-z_-]*) ge=1; break;; esac; ` +
			`{ rm -rf ` + sessions + `/"$gn" && mv "$gc" ` + sessions + `/"$gn"; } || { ge=1; break; }; done`,
		// THE SESSION'S TRANSCRIPTS replace the box's, each under the slug
		// it was filed by, where a compaction's summary names it.
		`rm -rf ` + projects + `/*/agent-transcripts/"$s"`,
		`for gt in ` + q(in) + `/projects/*/agent-transcripts/"$s"; do [ -d "$gt" ] || continue; ` +
			`gl=${gt%/agent-transcripts/*}; gl=${gl##*/}; { mkdir -p ` + projects + `/"$gl"/agent-transcripts && ` +
			`mv "$gt" ` + projects + `/"$gl"/agent-transcripts/"$s"; } || { ge=1; break; }; done`,
		`[ -z "$ge" ]`,
	}, " && ")
	line(`s=%s sf=-r k=yes w= h= d=`, q(session.ID))
	line(`x=%s/"$s"; [ -s "$x/session.sqlite" ] && [ -f "$x/meta.json" ] && [ ! -L "$x" ] && h=1`, sessions)
	// A SESSION CONTINUES ON THE SUPPORTED RELEASE ALONE, read bare as the
	// engine reads it ([releaseOf]): any other, or none that reads, starts a
	// session of its own, saying so as [Grok.continuesInPlace] does.
	line(`%s[ "$rv" = %s ] || w="this box runs Grok Build ${rv:-a release it could not read}, and a session continues only on %s, the release this runner is written for"`,
		bareReleaseShell("rv"), q(grokSupported()), grokSupported())
	line(`if [ -s %s ]; then d=$(cksum < %s 2> /dev/null) || d=; fi`, carried, carried)
	if session.Replaces {
		line(`if [ -n "$h" ] && [ -s %s ]; then h=; fi`, carried)
	} else {
		line(`if [ -n "$h" ] && [ -n "$d" ] && ! grep -qxF "$s $d" %s 2> /dev/null; then h=; fi`,
			q(paths.SessionDigests()))
	}
	line(`if [ -z "$w" ] && [ -z "$h" ]; then`)
	line(`  if [ ! -s %s ]; then w='it is not in this box, and no archive of it was carried here'`, carried)
	line(`  elif ! command -v tar > /dev/null 2>&1 || ! command -v gzip > /dev/null 2>&1; then w='this box has no tar and gzip to restore its archive with'`)
	line(`  elif ! { %s; }; then w='its archive could not be restored'`, restore)
	line(`  elif ! { %s; }; then w=%s`, recordDigest(paths, "s"), q(restoreDigestUnrecorded))
	line(`  fi`)
	line(`  rm -rf %s`, q(staged))
	line(`fi`)
	line(`rm -f %s`, carried)
	line(`if [ -z "$w" ]; then`)
	if rewired {
		line(`  rm -rf %s %s %s`, q(paths.GrokConfigFresh()), q(paths.GrokTakeConfigFresh()), q(paths.GrokRulesFresh()))
	} else {
		line(`  :`)
	}
	line(`else`)
	line(`  s=%s sf=-s k=no`, q(session.Fresh))
	line(`  printf '%%s%%s\n' %s "$w" >&2`, q("crewlet: this run was asked to continue the Grok Build session "+
		session.ID+", and starts a new session, "+session.Fresh+", instead: "))
	line(`  [ ! -s %s ] || p=%s`, q(paths.FreshBrief()), q(paths.FreshBrief()))
	if rewired {
		// THE NEW SESSION WIRED TO ITS OWN TOKEN, or not started:
		// [claudeSessionGate]'s reason.
		// The settings written into the home's file, never moved over it,
		// which may be a link the home keeps (a dotfiles checkout).
		line(`  { cat %[1]s > %[2]s && rm -f %[1]s && rm -rf %[3]s && mv -f %[4]s %[3]s; } || { echo 'crewlet: the new session could not be wired to the tools of its seat, so the run does not start' >&2; exit 1; }`,
			q(paths.GrokConfigFresh()), q(paths.GrokConfig()), q(paths.GrokRules()), q(paths.GrokRulesFresh()))
		line(`  if [ -f %s ]; then mv -f %s %s || { echo 'crewlet: the new session could not be wired to its notes, so the run does not start' >&2; exit 1; }; fi`,
			q(paths.GrokTakeConfigFresh()), q(paths.GrokTakeConfigFresh()), q(paths.GrokTakeConfig()))
	}
	line(`fi`)
	return b.String()
}

// grokArchiveFormat is the layout a Grok Build run packs its session in
// ([grokPackAt]) and restores ([grokSessionGate]): one gzipped tar, first
// `<session>.jsonl`, the record the helper exports, which the transcript
// reads; then `<session>/`, its directory, its store the helper's snapshot
// beside every other regular file but locks and the store's journal; then
// each subagent's record and directory alike; then
// `projects/<slug>/agent-transcripts/<session>/`, which a compaction's summary
// names to the model and the next pack finds the subagents by. A resume needs
// no other file, its meta.json among them (measured on 2.0.15: a store
// without it is "No session found"). A layout an older reader cannot read is a
// new format, and no reader of an earlier one remains.
const grokArchiveFormat = 3

// ArchiveFormat is the layout a Grok Build run packs its session in ([carrier]).
func (Grok) ArchiveFormat() int { return grokArchiveFormat }

// VersionCommand prints a box's Grok Build release ([carrier]), `grok 2.0.15
// (f5c6f2a85b5a, public 1.0.106) [unified]`, read bare as [releaseOf] reads it.
func (Grok) VersionCommand() string { return "grok --version" }

// layout is a Grok Build archive's: a gzipped tar of the session's files.
func (Grok) layout() archiveLayout { return archiveTar }

// charges is false: its meter counts nothing ([carrier.charges]).
func (Grok) charges(string, string) bool { return false }

// Continues reports whether a session written by Grok Build release writer can
// be continued in a box whose Grok Build is release box ([carrier]): only where
// the box continues any session ([Grok.continuesInPlace]) and the writer is as
// [Grok.ContinuesWriter] holds it.
func (g Grok) Continues(box, writer string) (bool, string) {
	if ok, why := g.continuesInPlace(box); !ok {
		return false, why
	}
	return g.ContinuesWriter(writer)
}

// continuesInPlace reports whether a box whose Grok Build is release box
// continues a session at all, the copy it holds as much as one carried to it
// ([inPlaceGate]): only on [grokSupported], as the run's own gate holds it
// ([grokSessionGate]), so the engine asks before a relaunch hands the brief
// that continues the box's copy.
func (Grok) continuesInPlace(box string) (bool, string) {
	if box == grokSupported() {
		return true, ""
	}
	if box == "" {
		box = "a release it could not read"
	}
	return false, fmt.Sprintf(grokBoxRefused, box, grokSupported())
}

// grokBoxRefused is why a box whose Grok Build is not [grokSupported]
// continues no session, its own copy nor a carried one: the engine's check
// and the run's gate say it alike.
const grokBoxRefused = "this box runs Grok Build %.64s, and a session continues only on %s, the release this " +
	"runner is written for"

// ContinuesWriter is [Grok.Continues] judged of the writer alone ([carrier]):
// only a session [grokSupported] wrote; one written by any other release, or
// by one that named no release this build reads, is refused, saying so.
func (Grok) ContinuesWriter(writer string) (bool, string) {
	switch writer {
	case grokSupported():
		return true, ""
	case "":
		return false, writerNamedNoRelease("Grok Build")
	}
	return false, fmt.Sprintf("the session was written by Grok Build %.64s, and only a session %s wrote "+
		"continues, the release this runner is written for", writer, grokSupported())
}

// meter is the take's meter of a Grok Build archive ([carrier.meter]): no
// figure. This build reads no count or estimate of a Grok session's next
// request off its archive ([Grok.sessionTraits]). The archive is left to the
// caller, which drains it ([startMeter]).
func (Grok) meter(context.Context, io.Reader, string, string, *passBudget) (meterReading, error) {
	return meterReading{}, nil
}

// grokCapture is the part of a run's script that packs its session once its
// harness has exited ([grokPackAt]).
func grokCapture(paths Paths) string {
	return bareReleaseShell(trimRelVar) + grokPack(paths, packAt{staged: paths.SessionStaging(), dest: paths.SessionCapture()})
}

// grokPack is ONE PACK for a run's script and a pack on demand, at the bounds
// a take keeps ([trimAt]): [grokPackAt].
func grokPack(paths Paths, at packAt) string { return grokPackAt(paths, at, trimAt()) }

// trimRelease is the release Grok Build's trim was measured on ([trimmer]):
// the one release a session continues on ([grokSupported]).
func (Grok) trimRelease() string { return grokSupported() }

// grokPackAt packs the session s names into at.staged and moves it over
// at.dest, its digest kept ([packDigest]) and its trim said beside it
// ([trimMarked]): the members [grokArchiveFormat] names, the session's first,
// then each subagent its transcripts directory names
// (`agent-transcripts/<session>/subagents/<child>.jsonl`, measured on
// 2.0.15), by an id of Grok's own characters, once, where its store is in the
// box, then the session's transcripts. THE STORE IS COPIED, NEVER TARRED: the
// helper's snapshot is whole beside a harness still writing it, so a pack
// beside a working one is the same pack. One the helper refuses, or a box with
// no node to run it on, packs nothing and says why. Past trim, on the release
// the trim was measured on ([trimRelVar]), the main store's copy is the
// helper's cut ([grokTrimmed]).
func grokPackAt(paths Paths, at packAt, trim trimPoints) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	sessions, in, errFile := q(paths.GrokSessions()), q(at.staged+"/in"), q(at.staged+"/error")
	projects, capture := q(paths.GrokProjects()), q(at.staged+"/capture")
	helper := `"$gn" --no-warnings ` + q(paths.GrokHelper())
	// ONE SESSION's members, gs its id: the record, the store's copy, then
	// every other regular file directly in it or one level down.
	one := `{ mkdir -p ` + in + `/"$gs" && ` + helper + ` export ` + sessions + `/"$gs"/session.sqlite ` + in + `/"$gs".jsonl 2>> ` + errFile +
		` && ` + helper + ` snapshot ` + sessions + `/"$gs"/session.sqlite ` + in + `/"$gs"/session.sqlite 2>> ` + errFile +
		` && ( cd ` + sessions + `/"$gs" && find . -maxdepth 2 -type f ! -name '*.lock' ! -name 'session.sqlite*' ) > ` + q(at.staged+"/files") +
		` && while IFS= read -r gf; do gf=${gf#./}; case $gf in */*) mkdir -p ` + in + `/"$gs/${gf%/*}" || exit 1;; esac; ` +
		`cp ` + sessions + `/"$gs/$gf" ` + in + `/"$gs/$gf" || exit 1; done < ` + q(at.staged+"/files") + `; }`
	// THE SESSION'S TRANSCRIPTS, each working directory's, their regular
	// files alone, under the slug Grok filed them by.
	transcripts := `for gt in ` + projects + `/*/agent-transcripts/"$s"; do [ -d "$gt" ] && [ ! -L "$gt" ] || continue; ` +
		`gl=${gt%/agent-transcripts/*}; gl=projects/${gl##*/}/agent-transcripts/$s; ` +
		`( cd "$gt" && find . -type f ) > ` + q(at.staged+"/files") + ` && while IFS= read -r gf; do gf=${gf#./}; ` +
		`mkdir -p ` + in + `/"$gl/$(dirname "$gf")" && cp "$gt/$gf" ` + in + `/"$gl/$gf" || exit 1; done < ` + q(at.staged+"/files") +
		` || exit 1; done`
	tar := `tar -czf ` + capture + ` -C ` + in + ` $gm < /dev/null > /dev/null 2>> ` + errFile
	line(`x=%s/"$s"`, sessions)
	line(`if [ -s "$x/session.sqlite" ] && [ ! -L "$x" ]; then`)
	line(`  if [ -z "$gn" ]; then`)
	line(`    echo "crewlet: the session $s was not packed to be continued in another box: this box holds no node of Grok Build's runtime, which reads its store" >&2`)
	line(`  elif command -v tar > /dev/null 2>&1 && command -v gzip > /dev/null 2>&1; then`)
	line(`    rm -rf %s; ge=; gs=$s; if mkdir -p %s && ( %s ) && gm="$s.jsonl $s" && for gp in %s/*/agent-transcripts/"$s"/subagents/*.jsonl; do [ -f "$gp" ] || continue; gs=${gp##*/}; gs=${gs%%.jsonl}; case $gs in ''|"$s"|*[!0-9A-Za-z_-]*) continue;; esac; case " $gm " in *" $gs "*) continue;; esac; [ -s %s/"$gs"/session.sqlite ] && [ ! -L %s/"$gs" ] || continue; ( %s ) || { ge=1; break; }; gm="$gm $gs.jsonl $gs"; done && [ -z "$ge" ] && ( %s ) && { [ ! -d %s ] || gm="$gm projects"; } && %s && { %s; } && %s && %s && %s && mv -f %s %s; then packed=1; %s; else echo "crewlet: the session $s was not packed to be continued in another box: $(cat %s 2> /dev/null)" >&2; fi`,
		q(at.staged), q(at.staged+"/in"), one, projects, sessions, sessions, one, transcripts, q(at.staged+"/in/projects"),
		grokTrimStaged(trim, helper, in, at.staged), tar, grokTrimPacked(trim, helper, in, at.staged, capture, tar),
		packDigest(paths, "s", at.staged), packUnmark(at.dest), capture, q(at.dest),
		trimMarked(at.dest)+"; "+wholeKept(paths, "s", at.staged, at.dest), errFile)
	line(`    rm -rf %s`, q(at.staged))
	line(`  else`)
	line(`    echo 'crewlet: this box has no tar and gzip, so the session was not packed to be continued in another box' >&2`)
	line(`  fi`)
	line(`fi`)
	return b.String()
}

// grokTrimmed is the shell that cuts the staged copy of the main session's
// store under the shell word in to what a resume reads (the helper's `cut`,
// on a copy moved over it only once whole) and says so in trw: the staged
// members' bytes before and after ([trimMarked]). A cut the helper refuses
// leaves the copy whole, for the take to refuse, and a cut whose bytes were not
// counted is put back whole, never tarred unsaid. Measured on 2.0.15: a store
// cut so, restored in another home, sent every request the whole one did,
// through a resume, a compaction asked for and one a turn ran into.
func grokTrimmed(helper, in, staged string) string {
	sz := `$(` + stagedBytes(in) + ` 2> /dev/null)`
	store, cut, whole := in+`/"$s"/session.sqlite`, shellword.Quote(staged+"/cut.sqlite"), shellword.Quote(staged+"/whole.sqlite")
	return `{ trz=` + sz + ` && cp ` + store + ` ` + cut + ` && ` + helper + ` cut ` + cut +
		` 2> /dev/null && mv -f ` + store + ` ` + whole + ` && { mv -f ` + cut + ` ` + store + ` && trk=` + sz +
		` && ` + sizeBelow("trk", "trz") + ` && trw="$trz $trk" || mv -f ` + whole + ` ` + store + `; }; rm -f ` + cut + ` ` + whole + `; }`
}

// stagedBytes is a command printing the bytes of every file under the shell word
// in, and failing where it did not count each, so no trim is judged by less.
func stagedBytes(in string) string {
	return shellword.OverFoundInto(`find `+in+` -type f -print0`, `cat`, `wc -c | tr -d ' '`)
}

// grokTrimStaged is the shell a pack runs once its members are staged under
// the shell word in and before it tars them: where the release in
// [trimRelVar] is Grok's and the members are past at.plain bytes, the store's
// copy is cut ([grokTrimmed]). It sets trw, "" where nothing was cut, and
// twy to say a cut here keeps no whole archive ([sandbox.WholePlain]), and is
// always true. ONLY PAST A POINT, so every other pack is the one it was.
func grokTrimStaged(at trimPoints, helper, in, staged string) string {
	return fmt.Sprintf(`{ trw= twk= twy=%s; if [ "$%s" = %s ] && tsz=$(%s 2> /dev/null) && %s 2> /dev/null; then %s; fi; }`,
		sandbox.WholePlain, trimRelVar, shellword.Quote(Grok{}.trimRelease()), stagedBytes(in), sizePast("tsz", at.plain),
		grokTrimmed(helper, in, staged))
}

// grokTrimPacked is the shell a pack runs once tar has made its archive at
// the shell word capture: where the store is not cut yet, the release is
// Grok's and the archive is past at.packed bytes, the store's copy is cut and
// tar run again, the archive it cut kept aside where a take at the kept bound
// reads it whole ([wholeCheck], its count over every member staged under in).
// True unless that tar fails.
func grokTrimPacked(at trimPoints, helper, in, staged, capture, tar string) string {
	return fmt.Sprintf(`{ [ -n "$trw" ] || [ "$%s" != %s ] || { tsz=$(wc -c < %s | tr -d ' ') && %s; } 2> /dev/null || { %s; %s; [ -z "$trw" ] || { %s; %s; }; }; }`,
		trimRelVar, shellword.Quote(Grok{}.trimRelease()), capture, sizeWithin("tsz", at.packed), wholeCheck(at, capture, mediaLowFound(in, "$gm")),
		grokTrimmed(helper, in, staged), wholeAside(staged), wholeRepack(staged, tar))
}

// Pack packs session now ([carrier]), as a run's script does once its harness
// exits, into staged and over dest: [packNothing] where the box holds no
// store of it, [packFailed] where no archive was made. A pack beside a
// working harness is the same pack ([grokPackAt]).
func (Grok) Pack(paths Paths, session, staged, dest string, _ bool) string {
	return grokOnDemand(paths, session, packAt{staged: staged, dest: dest})
}

// PackSave packs a save of rec's session beside a harness that may still be
// working ([saver]): the helper's copy of its store is whole as it stands.
// The record refuses no save.
func (Grok) PackSave(paths Paths, rec sessionRecord, staged, dest string) (string, error) {
	return grokOnDemand(paths, rec.id, packAt{staged: staged, dest: dest}), nil
}

// grokOnDemand is a pack the engine makes of session outside the run's own
// script, at at.
func grokOnDemand(paths Paths, session string, at packAt) string {
	return "s=" + shellword.Quote(session) + " packed=\n" + grokNode(paths) + grokPack(paths, at) +
		fmt.Sprintf("[ -s \"$x/session.sqlite\" ] || exit %d\n[ -n \"$packed\" ] || exit %d\n",
			packNothing, packFailed)
}

// grokSwitchesOff is every variable that would take a Grok Build run from what
// its runner drives and reads, removed whatever set it: GROK_HOME moves its
// settings and sessions away from the paths this runner writes, packs and
// seeds ([Paths.GrokHome]); GROK_CONFIG and GROK_CONFIG_PATH lay settings
// over the file that holds the run's bridge and hooks; and
// GROK_AUTO_PERMISSION_MODE and GROK_LEADER_SOCKET change who decides a call,
// which a headless run cannot ask, and which process runs it (the harness's
// user guide, 2.0.15).
var grokSwitchesOff = []string{"GROK_HOME", "GROK_CONFIG", "GROK_CONFIG_PATH", "GROK_AUTO_PERMISSION_MODE",
	"GROK_LEADER_SOCKET"}

// Output is where a job writes under `--output-format streaming-json`: its
// stream is its result, decoded whole or followed ([grokEvents]).
func (Grok) Output(paths Paths) Output {
	return Output{Stdout: paths.Result(), Events: true, Unset: grokSwitchesOff}
}

// Pins is what the runner needs of a run, over whatever the seat's env, the
// image or a profile set: no update, since a session continues only on the
// release that wrote it ([grokSupported]); no turn summary, a model request
// after the answer whose spend the stream states nowhere (measured on 1.0;
// 2.0.15 still reads the switch, and its runs measured made no such request
// with it off). Not GROK_MEMORY, which outranks the person's own settings:
// memory-v2 is turned on in the run's settings file ([grokMergeConfig]).
func (Grok) Pins(context.Context, sandbox.RunRequest, Paths) []Pinned {
	return []Pinned{{Name: "GROK_DISABLE_AUTOUPDATER", Value: "1"}, {Name: "GROK_TURN_SUMMARY", Value: "0"}}
}

// Events is a new decoder for one stream, read whole or followed ([Decoder]).
func (Grok) Events() Decoder { return &grokEvents{} }

// Parse decodes a whole stream already in hand: the result of a run whose
// result IS its stream.
func (Grok) Parse(stdout []byte) sandbox.Result { return decodeAll(&grokEvents{}, stdout) }

// grokServerName is name with its session's nonce ([sessionNonce]), which no
// file a repository or image holds can name beforehand, so none stands in for
// it, as Grok Build names a server's tools (`<server>__<tool>`, measured on
// 2.0.15), and false for a
// name it would skip: one that opens with neither a letter nor `_`, holds
// anything but letters, digits, `-` and `_`, or holds `__`, which would split
// the catalogue key twice.
func grokServerName(name, nonce string) (string, bool) {
	full := name + "_" + nonce
	if name == "" || strings.Contains(full, "__") {
		return "", false
	}
	for i, r := range full {
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_'
		if i == 0 && !letter {
			return "", false
		}
		if !letter && (r < '0' || r > '9') && r != '-' {
			return "", false
		}
	}
	return full, true
}

// grokNames is each of servers' names with nonce, as the run's settings
// write them ([grokServerName]).
func grokNames(servers map[string]sandbox.MCPServer, nonce string) []string {
	var named []string
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		if full, ok := grokServerName(name, nonce); ok {
			named = append(named, full)
		}
	}
	return named
}

// grokToolsInstruction is what a Grok Build run is told of its MCP servers:
// 2.0.15 offers no server's tool by name, only GetMcpTools and CallMcpTool,
// and tells its model no more than that a server connected (measured).
func grokToolsInstruction(servers []string) string {
	if len(servers) == 0 {
		return ""
	}
	var named []string
	for _, s := range servers {
		named = append(named, "`"+s+"`")
	}
	return "## Your seat's tools\n\nYour seat's tools are on the MCP server" + plural(len(named)) + " " +
		strings.Join(named, ", ") + ". Grok Build reaches them through two tools of its own: call `GetMcpTools` " +
		"with the server to read its tools and their input, then `CallMcpTool` with the server, the tool's name " +
		"and its arguments (for instance `{\"server\": \"" + servers[0] + "\", \"toolName\": \"<tool>\", " +
		"\"arguments\": {...}}`)."
}

// plural is "s" for more than one.
func plural(n int) string {
	if n > 1 {
		return "s"
	}
	return ""
}

// grokTOMLString is s as a TOML basic string: a quote, a backslash and every
// control character escaped, the rest as it is.
func grokTOMLString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// grokTOMLList is values as a TOML array of strings.
func grokTOMLList(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = grokTOMLString(v)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// grokConfig is the run's own tables of its ~/.grok/config.toml, which
// [grokMergeConfig] lays into the box's: memory-v2 on where memory is
// ([grokMemoryUnset]); its rules directory, which holds the run's standing
// instructions ([grokRuleFile]); each of the run's MCP servers under its name
// with the run's nonce; and the note hooks ([grokHooks]).
func grokConfig(servers map[string]sandbox.MCPServer, nonce, rules, hooks string, memory bool) (string, error) {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	if memory {
		line("[memory_v2]\nenabled = true\n")
	}
	line("[paths]\nextra_rule_dirs = %s\n", grokTOMLList([]string{rules}))
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		full, ok := grokServerName(name, nonce)
		if !ok {
			return "", fmt.Errorf("executor: the MCP server %q is not named as Grok Build reads a server's name: "+
				"a letter or '_' first, then letters, digits, '-' and '_', never '__' (rename it in the seat's "+
				"MCP servers)", name)
		}
		s := servers[name]
		line("[mcp_servers.%s]", full)
		if s.Transport == sandbox.TransportHTTP {
			line("url = %s", grokTOMLString(s.URL))
		} else {
			line("command = %s", grokTOMLString(s.Command))
			line("args = %s", grokTOMLList(s.Args))
		}
		if s.CallTimeout > 0 {
			// WHOLE SECONDS, rounded up, so the harness never cancels a call
			// the engine still waits for.
			line("tool_timeout_sec = %d", int64((s.CallTimeout+time.Second-1)/time.Second))
		}
		if len(s.Headers) > 0 {
			line("[mcp_servers.%s.headers]", full)
			for _, k := range slices.Sorted(maps.Keys(s.Headers)) {
				line("%s = %s", grokTOMLString(k), grokTOMLString(s.Headers[k]))
			}
		}
		if s.Transport != sandbox.TransportHTTP && len(s.Env) > 0 {
			line("[mcp_servers.%s.env]", full)
			for _, k := range slices.Sorted(maps.Keys(s.Env)) {
				line("%s = %s", grokTOMLString(k), grokTOMLString(s.Env[k]))
			}
		}
		line("")
	}
	b.WriteString(hooks)
	return b.String(), nil
}

// grokBoxConfig is the box's own ~/.grok/config.toml, as it stood before this
// run wrote it, kept at [Paths.GrokConfigBox] (empty where the box had none)
// until the run puts it back ([grokRestoreConfig]). The clear before the
// launch has taken an earlier run's tables out of it and removed that run's
// kept copy ([Grok.mendHome]), so the settings as they stand are the box's
// own: kept afresh, and read where they stand.
func grokBoxConfig(ctx context.Context, box sandbox.Sandbox, paths Paths) ([]byte, error) {
	q := shellword.Quote
	if err := execOK(ctx, box, fmt.Sprintf(`mkdir -p %[3]s && { if [ -f %[4]s ]; then cp %[4]s %[2]s; else : > %[2]s; `+
		`fi; } && mv -f %[2]s %[1]s`, q(paths.GrokConfigBox()), q(paths.GrokConfigBox()+".next"), q(paths.WorkDir()),
		q(paths.GrokConfig())), "keeping the box's own Grok Build settings"); err != nil {
		return nil, err
	}
	own, err := box.ReadFile(ctx, paths.GrokConfig())
	if err != nil {
		return nil, fmt.Errorf("executor: reading the box's own Grok Build settings: %w", err)
	}
	return own, nil
}

var (
	_ homeMender = Grok{}
	_ homeLeaver = Grok{}
)

// mendHome takes a killed run's tables out of the box's ~/.grok/config.toml
// before the next run in the box, whichever harness it runs: the settings as
// they stand less that run's tables ([grokLeftOut]), its servers by the names
// it recorded ([Paths.GrokConfigOurs]) and its rules directories and hooks by
// their paths. Written in that order (kept, names, settings), and put back by
// removing the kept copy and the names together, so no kept copy means the
// put-back ran, and no names that the run added no server. A RECORD A RUN
// LEFT LOST ([shapeLost]) is never read, each said ([sandbox.HomeLeft]):
// without the names the run's servers stay and the kept copy is set aside
// ([heldAside]); without the kept copy the memory switch stays; settings that
// lead to no regular file are the run's, removed, the kept copy written there.
func (Grok) mendHome(ctx context.Context, box sandbox.Sandbox, p Paths) ([]sandbox.HomeLeft, error) {
	shapes, err := shapesOf(ctx, box, p.GrokConfig(), p.GrokConfigBox(), p.GrokConfigOurs())
	if err != nil {
		return nil, err
	}
	kept, ours, live := shapes[0], shapes[1], shapes[2]
	records := clearLaunchFiles(p.WorkDir(), p.GrokConfigBox(), p.GrokConfigOurs())
	if kept == shapeAbsent {
		return nil, execOK(ctx, box, records, "removing the record of a Grok Build run's servers")
	}
	var left []sandbox.HomeLeft
	var own, names []byte
	switch kept {
	case shapeFile:
		if own, err = box.ReadFile(ctx, p.GrokConfigBox()); err != nil {
			return nil, fmt.Errorf("executor: reading the box's own Grok Build settings, kept: %w", err)
		}
	case shapeLost:
		left = append(left, sandbox.HomeLeft{Harness: GrokName, What: sandbox.HomeLeftSettings})
	}
	if ours == shapeFile {
		if names, err = box.ReadFile(ctx, p.GrokConfigOurs()); err != nil {
			return nil, fmt.Errorf("executor: reading the record of a Grok Build run's MCP servers: %w", err)
		}
	}
	var put []byte
	switch live {
	case shapeFile:
		var raw []byte
		if raw, err = box.ReadFile(ctx, p.GrokConfig()); err != nil {
			return nil, fmt.Errorf("executor: reading the box's Grok Build settings: %w", err)
		}
		if put, err = grokLeftOut(own, raw, strings.Fields(string(names)), []string{p.GrokRules(),
			p.GrokRulesFresh()}, p.GrokNoteHelper(), kept == shapeFile); err != nil {
			return nil, err
		}
		if ours == shapeLost {
			left = append(left, sandbox.HomeLeft{Harness: GrokName, What: sandbox.HomeLeftServers})
			if kept == shapeFile {
				if err = setAside(ctx, box, p.GrokConfigBox(), p.GrokConfig()); err != nil {
					return nil, err
				}
				left = append(left, sandbox.HomeLeft{Harness: GrokName, What: sandbox.HomeLeftHeld})
			}
		}
		if len(bytes.TrimSpace(put)) == 0 && kept == shapeFile {
			if err = execOK(ctx, box, "rm -f "+shellword.Quote(p.GrokConfig()), "removing the box's Grok "+
				"Build settings, which held a killed run's tables alone"); err != nil {
				return nil, err
			}
		}
	case shapeLost:
		if err = execOK(ctx, box, clearLaunchFiles(p.WorkDir(), p.GrokConfig()), "removing what a killed "+
			"Grok Build run left in place of the box's settings"); err != nil {
			return nil, err
		}
		put = own
	case shapeAbsent:
		put = own
	}
	if len(bytes.TrimSpace(put)) > 0 {
		if err = writeHome(ctx, box, p, p.GrokConfig(), put); err != nil {
			return nil, fmt.Errorf("executor: putting back the box's own Grok Build settings: %w", err)
		}
	}
	return left, execOK(ctx, box, records, "removing the box's kept Grok Build settings and the record of a "+
		"run's servers")
}

// homeLeft places what a Grok Build clear can leave: the box's settings.
func (g Grok) homeLeft(paths Paths, kind sandbox.HomeLeftKind) (string, string, bool) {
	if kind == sandbox.HomeLeftServers || kind == sandbox.HomeLeftSettings {
		return "Grok Build", paths.GrokConfig(), true
	}
	if kind == sandbox.HomeLeftHeld {
		return "Grok Build", heldAside(paths.GrokConfig()), true
	}
	at, ok := checkoutLeft(g.checkoutHome(paths), kind)
	return "Grok Build", at, ok
}

// grokLeftOut is the box's ~/.grok/config.toml live, as a run cut off before
// its script put the box's own back left it, less that run's tables: each
// server it recorded (names) given back the box's own of that name kept, or
// removed; each of its rules directories (rules) out of paths.extra_rule_dirs;
// and each hook running the note helper (helper) removed, an event left with
// none removed too; and memory-v2's switch, where the box's own settings set
// no memory key ([grokMemorySet]), so the run's was the one there. Every other
// key stands as live holds it, an edit made since included; nothing where live
// is gone. Where the kept copy is not known (keptKnown false), the memory
// switch stays as live holds it: whose it is cannot be told.
func grokLeftOut(kept, live []byte, names, rules []string, helper string, keptKnown bool) ([]byte, error) {
	if strings.TrimSpace(string(live)) == "" {
		return nil, nil
	}
	settings, own := map[string]any{}, map[string]any{}
	if _, err := toml.Decode(string(live), &settings); err != nil {
		return nil, fmt.Errorf("executor: the box's Grok Build settings (~/.grok/config.toml) do not read as TOML%s, "+
			"so a cut-off run's servers cannot be taken out of them; fix the file in the box", harnessprofile.TOMLFault(err))
	}
	if _, err := toml.Decode(string(kept), &own); err != nil {
		return nil, fmt.Errorf("executor: the box's own Grok Build settings kept by a cut-off run do not read as "+
			"TOML%s; remove that run's work directory's grok-config-box.toml", harnessprofile.TOMLFault(err))
	}
	if servers, ok := settings["mcp_servers"].(map[string]any); ok {
		theirs, _ := own["mcp_servers"].(map[string]any)
		for _, name := range names {
			if s, ok := theirs[name]; ok {
				servers[name] = s
			} else {
				delete(servers, name)
			}
		}
		if _, had := own["mcp_servers"]; len(servers) == 0 && !had {
			delete(settings, "mcp_servers")
		}
	}
	if table, ok := settings["paths"].(map[string]any); ok {
		if dirs, ok := table["extra_rule_dirs"].([]any); ok {
			table["extra_rule_dirs"] = slices.DeleteFunc(dirs, func(d any) bool {
				dir, _ := d.(string)
				return slices.Contains(rules, dir)
			})
			theirs, _ := own["paths"].(map[string]any)
			if _, had := theirs["extra_rule_dirs"]; len(table["extra_rule_dirs"].([]any)) == 0 && !had {
				delete(table, "extra_rule_dirs")
			}
		}
		if _, had := own["paths"]; len(table) == 0 && !had {
			delete(settings, "paths")
		}
	}
	if table, ok := settings["memory_v2"].(map[string]any); ok && keptKnown && !grokMemorySet(own) {
		delete(table, "enabled")
		if _, had := own["memory_v2"]; len(table) == 0 && !had {
			delete(settings, "memory_v2")
		}
	}
	if hooks, ok := settings["hooks"].(map[string]any); ok {
		ran := shellword.Quote(helper) + " "
		for event, entries := range hooks {
			list, ok := grokHookList(entries)
			if !ok {
				continue
			}
			list = slices.DeleteFunc(list, func(e map[string]any) bool {
				inner, _ := grokHookList(e["hooks"])
				return slices.ContainsFunc(inner, func(h map[string]any) bool {
					command, _ := h["command"].(string)
					return strings.HasPrefix(command, ran)
				})
			})
			if len(list) == 0 {
				delete(hooks, event)
			} else {
				hooks[event] = list
			}
		}
		if _, had := own["hooks"]; len(hooks) == 0 && !had {
			delete(settings, "hooks")
		}
	}
	var b strings.Builder
	if err := toml.NewEncoder(&b).Encode(settings); err != nil {
		return nil, fmt.Errorf("executor: writing the box's own Grok Build settings: %w", err)
	}
	return []byte(b.String()), nil
}

// grokMergeConfig is a run's ~/.grok/config.toml: the box's own settings (boxOwn,
// [grokBoxConfig]) with the run's tables (own, [grokConfig]) laid in, and the
// ids Grok gives the run's hooks ([Paths.GrokHookIDs]). Each of its servers
// under its own name; its rules directory after the box's own extra ones;
// its hooks after the box's own in each event, whatever their spelling, so an
// id the box's disabled-hooks names keeps naming the box's hook ([grokGuard]).
// Every other key stays as the box wrote it; comments and layout do not.
func grokMergeConfig(boxOwn []byte, own string) ([]byte, []string, error) {
	var ids []string
	merged := map[string]any{}
	if _, err := toml.Decode(string(boxOwn), &merged); err != nil {
		return nil, nil, fmt.Errorf("executor: the box's Grok Build settings (~/.grok/config.toml) do not read as TOML%s, "+
			"so the run's cannot be added to them; fix the file in the box's image", harnessprofile.TOMLFault(err))
	}
	ours := map[string]any{}
	if _, err := toml.Decode(own, &ours); err != nil {
		return nil, nil, fmt.Errorf("executor: the run's own Grok Build settings do not read as TOML: %w", err)
	}
	table := func(m map[string]any, key string) (map[string]any, error) {
		v, ok := m[key]
		if !ok {
			t := map[string]any{}
			m[key] = t
			return t, nil
		}
		t, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("executor: the box's Grok Build settings hold %q as no table; make it one", key)
		}
		return t, nil
	}
	if from, _ := ours["memory_v2"].(map[string]any); len(from) > 0 {
		into, err := table(merged, "memory_v2")
		if err != nil {
			return nil, nil, err
		}
		maps.Copy(into, from)
	}
	if from, _ := ours["mcp_servers"].(map[string]any); len(from) > 0 {
		into, err := table(merged, "mcp_servers")
		if err != nil {
			return nil, nil, err
		}
		maps.Copy(into, from)
	}
	if from, _ := ours["paths"].(map[string]any); len(from) > 0 {
		into, err := table(merged, "paths")
		if err != nil {
			return nil, nil, err
		}
		var dirs []any
		if v, set := into["extra_rule_dirs"]; set {
			if dirs, _ = v.([]any); dirs == nil {
				return nil, nil, errors.New("executor: the box's Grok Build settings hold paths.extra_rule_dirs " +
					"as no list; make it a list of directories")
			}
		}
		theirs, _ := from["extra_rule_dirs"].([]any)
		into["extra_rule_dirs"] = append(slices.Clone(dirs), theirs...)
	}
	if from, _ := ours["hooks"].(map[string]any); len(from) > 0 {
		into, err := table(merged, "hooks")
		if err != nil {
			return nil, nil, err
		}
		for _, event := range slices.Sorted(maps.Keys(from)) {
			var list []map[string]any
			for _, k := range slices.Sorted(maps.Keys(into)) {
				if grokEventKey(k) != grokEventKey(event) {
					continue
				}
				theirs, ok := grokHookList(into[k])
				if !ok {
					return nil, nil, fmt.Errorf("executor: the box's Grok Build settings hold hooks.%s as no list of "+
						"tables; make it one", k)
				}
				list = append(list, theirs...)
				delete(into, k)
			}
			own, _ := grokHookList(from[event])
			for i, entry := range own {
				hooks, _ := grokHookList(entry["hooks"])
				for j := range hooks {
					ids = append(ids, fmt.Sprintf("user:%s[%d].hooks[%d]", grokSnake(event), len(list)+i, j))
				}
			}
			into[event] = append(list, own...)
		}
	}
	var b strings.Builder
	if err := toml.NewEncoder(&b).Encode(merged); err != nil {
		return nil, nil, fmt.Errorf("executor: writing Grok Build's settings: %w", err)
	}
	slices.Sort(ids)
	return []byte(b.String()), ids, nil
}

// grokMemoryUnset reports whether no setting of the box's below the run's
// settings file turns Grok Build's memory either way: neither its own
// config.toml (boxOwn) nor a managed_config.toml, ~/.grok's or /etc/grok's,
// sets a memory key ([grokMemorySet]), each read as the box's user reads it
// ([boxFilesCommand], which reaches /etc on every box); an answer cut short
// may set one, so it reads as set. Only then does the run turn memory-v2 on
// ([grokConfig]), so a person's or an organization's setting either way
// stands, as does every layer above the file, GROK_MEMORY among them
// (harnessMemory's Grok row). The remote managed setting is below the file.
func grokMemoryUnset(ctx context.Context, box sandbox.Sandbox, paths Paths, boxOwn []byte) (bool, error) {
	managed := []string{paths.GrokHome() + "/managed_config.toml", grokSystemManaged}
	res, err := box.Exec(ctx, boxFilesCommand(managed), sandbox.ExecOptions{TimeoutSec: grokManagedWait.Seconds()})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return false, fmt.Errorf("executor: reading the box's managed Grok Build settings: %w", err)
	}
	managedFiles, whole := boxFilesParse(res.Stdout)
	if !whole {
		return false, nil // CUT SHORT, it may set memory: the run leaves it to the box
	}
	files := []boxFileRead{{path: "~/.grok/config.toml", raw: boxOwn}}
	for _, f := range append(files, managedFiles...) {
		settings := map[string]any{}
		if _, err := toml.Decode(string(f.raw), &settings); err != nil {
			return false, fmt.Errorf("executor: the box's Grok Build settings %s do not read as TOML%s, so "+
				"whether they turn its memory on or off is not known; fix the file in the box's image",
				f.path, harnessprofile.TOMLFault(err))
		}
		if grokMemorySet(settings) {
			return false, nil
		}
	}
	return true, nil
}

// grokManagedWait bounds the one exec reading the managed settings files, as
// [claudeHooksOffWait] does Claude Code's: a few small files, read as the run
// starts.
const grokManagedWait = 30 * time.Second

// grokSystemManaged is the machine's managed Grok Build settings, which 2.0.15
// reads below ~/.grok's own (its user guide).
const grokSystemManaged = "/etc/grok/managed_config.toml"

// grokMemorySet reports whether settings turn Grok Build's memory either way:
// `memory_v2.enabled` or `memory.enabled` set, or either table held as no
// table, which is the box's to fix and no run's to cover (2.0.15 reads both
// keys, memory_v2's first; measured).
func grokMemorySet(settings map[string]any) bool {
	for _, key := range []string{"memory_v2", "memory"} {
		v, held := settings[key]
		if !held {
			continue
		}
		table, ok := v.(map[string]any)
		if !ok {
			return true
		}
		if _, set := table["enabled"]; set {
			return true
		}
	}
	return false
}

// grokSnake is a hook event as Grok Build names it in a hook's id: snake case
// (`PostToolUse` as `post_tool_use`; measured on 2.0.15).
func grokSnake(event string) string {
	var b strings.Builder
	for i, r := range event {
		if i > 0 && r >= 'A' && r <= 'Z' {
			b.WriteByte('_')
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// grokEventKey is a hook event's name as Grok Build matches it across
// spellings (`PostToolUse`, `post_tool_use`, `postToolUse`).
func grokEventKey(name string) string { return strings.ToLower(strings.ReplaceAll(name, "_", "")) }

// grokHookList is a hook event's entries as TOML decodes them, a table array
// or an inline array of tables, and false for anything else.
func grokHookList(v any) ([]map[string]any, bool) {
	switch l := v.(type) {
	case []map[string]any:
		return l, true
	case []any:
		out := make([]map[string]any, 0, len(l))
		for _, e := range l {
			m, ok := e.(map[string]any)
			if !ok {
				return nil, false
			}
			out = append(out, m)
		}
		return out, true
	}
	return nil, false
}

// grokRuleName is the file a run's standing instructions are handed in, in its
// rules directory ([Paths.GrokRules]), which the run's settings name in
// paths.extra_rule_dirs: 2.0.15 reads every `*.md` directly in such a
// directory on EVERY launch, a resumed session's included, and hands it the
// model as a user rule (measured: a session resumed twice was handed each
// launch's own file, and none once it was gone), where `--rules` is kept as
// the session first had it and the agent files `--agent` named are refused.
const grokRuleName = "crewlet-seat.md"

// grokRuleFile is the run's rule file: its standing instructions as written.
func grokRuleFile(system string) []byte { return []byte(system + "\n") }

// grokHelperScript is grok_helper.mjs, embedded so the box runs the helper
// this build tests.
//
//go:embed grok_helper.mjs
var grokHelperScript []byte

// WriteConfig writes what a Grok Build run reads beside what its box already
// holds, which Grok loads as a person's would: its helper; its settings, the
// box's own with the run's tables laid in ([grokMergeConfig]), with a fresh
// session's beside them ([freshSessionWiring]), each naming its servers and
// rules for its session; its rule files; its skills; its take config where it
// is wired to its notes or its skills' loads; the note helper and its
// checkouts' launch config ([Grok.checkoutHome]); and, once the box's Grok
// runs the run's servers as they are written ([grokServersHeld]), its brief,
// and the brief a new session is handed in a continued one's place, each as
// words ([briefNotACommand]).
func (g Grok) WriteConfig(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, session Session,
	paths Paths) (string, error) {
	if session.ID == "" || (session.Continues && session.Fresh == "") {
		return "", errors.New("executor: a Grok Build run names no session to name its MCP servers for")
	}
	if err := grokSkillsHidden(ctx, box, req.Skills, paths); err != nil {
		return "", err
	}
	if err := box.WriteFile(ctx, paths.GrokHelper(), grokHelperScript); err != nil {
		return "", fmt.Errorf("executor: writing the Grok Build run's helper: %w", err)
	}
	nonce := sessionNonce(session.ID)
	if err := writeGrokRules(ctx, box, paths.WorkDir(), paths.GrokRules(), g.system(req, req.MCPServers, nonce)); err != nil {
		return "", err
	}
	notes, loads := req.Steer.Set(), req.SkillLoads.Set()
	boxOwn, err := grokBoxConfig(ctx, box, paths)
	if err != nil {
		return "", err
	}
	if err = grokSkillsSwitchedOff(boxOwn, req.Skills, paths); err != nil {
		return "", err
	}
	ours := grokNames(req.MCPServers, nonce)
	if f := freshSessionWiring(req, session); f != nil {
		ours = append(ours, grokNames(f.MCPServers, sessionNonce(session.Fresh))...)
	}
	var record strings.Builder
	for _, name := range slices.Compact(slices.Sorted(slices.Values(ours))) {
		record.WriteString(name + "\n")
	}
	if err = box.WriteFile(ctx, paths.GrokConfigOurs(), []byte(record.String())); err != nil {
		return "", fmt.Errorf("executor: recording the Grok Build run's own MCP servers: %w", err)
	}
	// THE NOTE HELPER IN EVERY BOX ITS MACHINE HAS A BUILD FOR, which hands
	// the checkouts below the start directory theirs ([Grok.checkoutHome]),
	// with the nested hook; a box with none starts without them, its gate
	// saying so, unless notes or loads need it.
	nested := true
	if err = writeNoteHelper(ctx, box, paths.GrokNoteHelper()); errors.Is(err, errNoHelperBuild) && !notes && !loads &&
		req.Hold == "" {
		nested = false
	} else if err != nil {
		return "", err
	}
	launch := g.checkoutHome(paths).launchConfig(grokCheckouts(paths), req.ReportedRepos)
	if err = box.WriteFile(ctx, paths.GrokCheckoutLaunch(), launch); err != nil {
		return "", fmt.Errorf("executor: writing what hands the run's repositories their instructions: %w", err)
	}
	memory, err := grokMemoryUnset(ctx, box, paths, boxOwn)
	if err != nil {
		return "", err
	}
	// MEMORY OFF FOR A START IN A TEMPORARY DIRECTORY, whatever turns it on,
	// recorded for the run's note ([grokFlushSkipped]).
	temp, err := grokTempStart(ctx, box, paths, req.Env)
	if err != nil {
		return "", err
	}
	if err = box.WriteFile(ctx, paths.GrokMemoryTemp(), []byte(map[bool]string{true: "temp"}[temp])); err != nil {
		return "", fmt.Errorf("executor: recording whether Grok Build's memory is off for the box's home: %w", err)
	}
	hold := req.Hold != ""
	contract := grokHooks(paths, notes, loads, hold, req.Limits.MaxTurns, req.Skills)
	own, err := grokConfig(req.MCPServers, nonce, paths.GrokRules(), contract+grokNestedHook(paths, nested),
		memory)
	if err != nil {
		return "", err
	}
	config, all, err := grokMergeConfig(boxOwn, own)
	if err != nil {
		return "", err
	}
	// THE CONTRACT HOOKS' IDS APART FROM THE NESTED HOOK'S: only the former's
	// loss refuses a run ([grokGuard]).
	ownContract, err := grokConfig(req.MCPServers, nonce, paths.GrokRules(), contract, memory)
	if err != nil {
		return "", err
	}
	_, ids, err := grokMergeConfig(boxOwn, ownContract)
	if err != nil {
		return "", err
	}
	nestedIDs := slices.DeleteFunc(slices.Clone(all), func(id string) bool { return slices.Contains(ids, id) })
	if err = writeHome(ctx, box, paths, paths.GrokConfig(), config); err != nil {
		return "", fmt.Errorf("executor: writing Grok Build's settings: %w", err)
	}
	if err = writeGrokSkills(ctx, box, req.Skills, paths); err != nil {
		return "", err
	}
	if notes || loads || hold {
		take, terr := hookTakeConfig(req.MCPServers, req.Steer, req.SkillLoads, paths.GrokSkills())
		if terr != nil {
			return "", terr
		}
		if err = box.WriteFile(ctx, paths.GrokTakeConfig(), take); err != nil {
			return "", fmt.Errorf("executor: writing the note helper's config: %w", err)
		}
	}
	for file, list := range map[string][]string{paths.GrokHookIDs(): ids, paths.GrokNestedHookID(): nestedIDs} {
		if len(list) == 0 {
			continue
		}
		if err = box.WriteFile(ctx, file, []byte(strings.Join(list, "\n")+"\n")); err != nil {
			return "", fmt.Errorf("executor: recording the ids of the Grok Build run's hooks: %w", err)
		}
	}
	var freshNames []string
	if f := freshSessionWiring(req, session); f != nil {
		freshNonce := sessionNonce(session.Fresh)
		freshNames = grokNames(f.MCPServers, freshNonce)
		if err = writeGrokRules(ctx, box, paths.WorkDir(), paths.GrokRulesFresh(), g.system(req, f.MCPServers, freshNonce)); err != nil {
			return "", err
		}
		// THE FRESH SESSION'S SETTINGS NAME THE RULES DIRECTORY ITS FILE IS
		// MOVED INTO ([grokSessionGate]), the run's own.
		freshOwn, ferr := grokConfig(f.MCPServers, freshNonce, paths.GrokRules(),
			grokHooks(paths, notes, loads, hold, req.Limits.MaxTurns, req.Skills)+grokNestedHook(paths, nested), memory)
		if ferr != nil {
			return "", ferr
		}
		fresh, _, ferr := grokMergeConfig(boxOwn, freshOwn)
		if ferr != nil {
			return "", ferr
		}
		if err = box.WriteFile(ctx, paths.GrokConfigFresh(), fresh); err != nil {
			return "", fmt.Errorf("executor: writing Grok Build's settings for a new session: %w", err)
		}
		if notes || loads || hold {
			take, terr := hookTakeConfig(f.MCPServers, f.Steer, f.SkillLoads, paths.GrokSkills())
			if terr != nil {
				return "", terr
			}
			if err = box.WriteFile(ctx, paths.GrokTakeConfigFresh(), take); err != nil {
				return "", fmt.Errorf("executor: writing the note helper's config for a new session: %w", err)
			}
		}
	}
	if err = grokServersHeld(ctx, box, req, paths, grokNames(req.MCPServers, nonce), freshNames); err != nil {
		return "", err
	}
	if err = writeHookHold(ctx, box, req, session, paths); err != nil {
		return "", err
	}
	if err = box.WriteFile(ctx, paths.Brief(), []byte(briefNotACommand(req.Brief))); err != nil {
		return "", fmt.Errorf("executor: writing the brief: %w", err)
	}
	if req.Resume != "" && req.FreshBrief != "" {
		if err = box.WriteFile(ctx, paths.FreshBrief(), []byte(briefNotACommand(req.FreshBrief))); err != nil {
			return "", fmt.Errorf("executor: writing the brief a new session is handed: %w", err)
		}
	}
	return paths.GrokConfig(), nil
}

// writeGrokRules writes dir, a rules directory in within (the work
// directory), holding the rule file of system alone ([grokRuleFile]), an
// earlier run's files gone whatever it left there ([clearLaunchFiles]).
func writeGrokRules(ctx context.Context, box sandbox.Sandbox, within, dir, system string) error {
	if err := execOK(ctx, box, clearLaunchFiles(within, dir), "removing an earlier run's standing instructions"); err != nil {
		return err
	}
	if err := box.WriteFile(ctx, dir+"/"+grokRuleName, grokRuleFile(system)); err != nil {
		return fmt.Errorf("executor: writing the run's standing instructions: %w", err)
	}
	return nil
}

// system is a session's standing instructions: the request's, the tool
// instruction naming servers under nonce ([grokToolsInstruction]), and the
// note instruction where the run takes notes.
func (g Grok) system(req sandbox.RunRequest, servers map[string]sandbox.MCPServer, nonce string) string {
	system := strings.TrimSpace(strings.Join([]string{req.System, grokToolsInstruction(grokNames(servers, nonce))},
		"\n\n"))
	if req.Steer.Set() {
		system = withNoteInstruction(system, g.NoteInstruction())
	}
	return system
}

// readsCommands marks Grok Build as running a brief that begins with `/` as one
// of its commands: `/compact` compacted the session through `--prompt-file`
// (measured on 2.0.15).
func (Grok) readsCommands() {}

// writeGrokSkills writes each of a run's skills as `<skills>/<listed
// name>/SKILL.md` ([Paths.GrokSkills]), once every skill an earlier run wrote
// there (`crewlet:*`) is gone, so the run lists its own alone beside the box's.
func writeGrokSkills(ctx context.Context, box sandbox.Sandbox, skills []sandbox.Skill, paths Paths) error {
	res, err := box.Exec(ctx, "rm -rf "+shellword.Quote(paths.GrokSkills())+"/"+
		shellword.Quote(sandbox.SkillNamespace+":")+"*", sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	if err != nil {
		return fmt.Errorf("executor: removing an earlier run's skills from Grok Build's skills: %w", err)
	}
	for _, s := range skills {
		file, err := skillFile(s.Listed(), s.Description, s.Body)
		if err != nil {
			return err
		}
		if err = box.WriteFile(ctx, paths.GrokSkills()+"/"+s.Listed()+"/SKILL.md", file); err != nil {
			return fmt.Errorf("executor: writing the run's skill %q: %w", s.Listed(), err)
		}
	}
	return nil
}

// artifactFiles is the files a Grok Build run leaves in its box of its own
// beside its sessions, which a later run must not find ([artifactHolder]): a
// fresh session's settings, its take configs, the session it names, the note
// helper, its hooks' ids, its record and its checkouts' launch config and
// sections ([Grok.checkoutHome]). Never ~/.grok/config.toml, the box's own
// settings, which the run puts back ([grokRestoreConfig]), nor the copy kept
// of them while a run runs, nor its sessions and login.
func (Grok) artifactFiles(p Paths) []string {
	return []string{p.GrokConfigFresh(), p.GrokTakeConfig(), p.GrokTakeConfigFresh(), p.GrokThread(),
		p.GrokNoteHelper(), p.GrokHookIDs(), p.GrokNestedHookID(), p.GrokRecord(), p.GrokCheckoutLaunch(),
		p.GrokCheckoutSections(), p.GrokDaemonStart(), p.GrokDaemonStart() + ".next", p.GrokHelper(), p.GrokMemoryTemp(),
		p.GrokConfigBox() + ".next", p.GrokRecord() + ".read"}
}

// artifactDirs is the directories a Grok Build run leaves in its box of its
// own, removed whole: its rules directories, whose file names an earlier
// launch's servers.
func (Grok) artifactDirs(p Paths) []string {
	return []string{p.GrokRules(), p.GrokRulesFresh()}
}

// grokChargeBytes is the fewest bytes a Grok Build session's brief is counted
// at a token: one, the most tokens any estimate can make of n bytes, since
// Grok's own estimate was not read.
const grokChargeBytes sandbox.Charge = 1

// sessionTraits is how a relaunch judges a Grok Build session, each value the
// one that never under-counts its next request, since Grok compacts at a window
// its store does not state (measured on 2.0.15), and its box says no point:
// CallKeyingNone; [grokChargeBytes].
func (Grok) sessionTraits() sandbox.SessionTraits {
	return sandbox.SessionTraits{CallKeying: sandbox.CallKeyingNone, Charge: grokChargeBytes}
}
