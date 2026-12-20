package executor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/words"
)

func init() { Register(AntigravityCLI{}) }

// AntigravityCLIName is this runner's config name.
const AntigravityCLIName = "antigravity-cli"

// AntigravityCLI drives Google's Antigravity CLI (`agy`) headless, measured on
// 1.5.30 (docs/concepts/code-sandbox.md, "Antigravity CLI").
//
// A run loads what a person's session in a checkout loads, as the same agent
// ([agyAgent]), its sign-in in its shell; the box is the boundary. It starts
// in a run directory of its own ([agyRunDir]), each checkout its seat trusts
// an `--add-dir` root ([agyRoots], ADR-0215), its instructions, servers,
// hooks and agent written there fresh under names a repository cannot know
// ([Paths.AgyNames], [agyGuard]). It mints its conversation's id off the
// stream's `init` ([sessionMinter]); the conversation is one SQLite file,
// packed and restored by its script ([agySessionGate], [agyPackAt]).
type AntigravityCLI struct{}

var (
	_ Harness        = AntigravityCLI{}
	_ sessionMinter  = AntigravityCLI{}
	_ resumer        = AntigravityCLI{}
	_ carrier        = AntigravityCLI{}
	_ inPlaceGate    = AntigravityCLI{}
	_ artifactHolder = AntigravityCLI{}
	_ router         = AntigravityCLI{}
	_ limitGate      = AntigravityCLI{}
	_ resumeGated    = AntigravityCLI{}
)

// NewAntigravityCLI returns the runner.
func NewAntigravityCLI() *Runner { return New(AntigravityCLI{}) }

// Name is the harness's key in the runner registry.
func (AntigravityCLI) Name() string { return AntigravityCLIName }

// MCPCallCeiling is none: the server's `timeoutSeconds` carries the bridge's
// own bound ([agyMCPConfig]), which 1.5.30 honours: with none a call is cut at
// 3m0s, and with 250 a 200-second call finished (measured).
func (AntigravityCLI) MCPCallCeiling() time.Duration { return 0 }

// ResidentPeak is measured on 1.5.30 (residentpeak.go), the session sized by
// its conversation file, the archive's one member, which holds about 4.2
// times the replies' text. Each point is the nearest size measured at or
// above it (27, 64.5, 130 and 259 MiB): an upper bound of the curve. Every
// resume sent the whole conversation in its one request.
func (AntigravityCLI) ResidentPeak() ResidentPeak {
	return measuredPeak("1.5.30", 289, 388, 580, 956, 1499)
}

// Resumes says Antigravity CLI continues a conversation it ran: `--resume` on
// an id its conversations directory holds continues it, whatever directory
// the run starts in (measured on 1.5.30).
func (AntigravityCLI) Resumes() bool { return true }

// resumeRefusal is the loss the script refuses a conversation under where it
// was given a root its start no longer adds ([agyGiven]).
func (AntigravityCLI) resumeRefusal() executorkeep.Loss { return executorkeep.LossRootsWithheld }

// mintsSession says Antigravity CLI names its own conversation: `--resume` and
// `--conversation` on an id it does not hold fail "conversation … not found"
// (measured on 1.5.30), so a run's id is the one its stream's `init` names.
func (AntigravityCLI) mintsSession() bool { return true }

// agySupported is the one Antigravity CLI release this runner is written for,
// its profile's executor floor ([runnerFloor]), every behaviour here measured
// on it. Any other release, or one whose release cannot be read, is refused
// before anything runs: the binary updates itself unless told not to
// ([AntigravityCLI.Pins]), and nothing here was read for another.
func agySupported() string { return runnerFloor(AntigravityCLIName) }

// Session is the session an Antigravity CLI run works in ([Harness.Session]):
// the one it continues, or a fresh one with no id, which the harness mints and
// the script reports ([sessionMinter]).
func (AntigravityCLI) Session(req sandbox.RunRequest) Session {
	if req.Resume != "" {
		return Session{ID: req.Resume, Continues: true, Replaces: req.Carried != nil && req.Carried.Replace}
	}
	return Session{}
}

// Command is the run as ONE SCRIPT ([agyScript]).
func (AntigravityCLI) Command(req sandbox.RunRequest, session Session, paths Paths, _ string) string {
	return "sh -c " + shellword.Quote(agyScript(req, session, paths))
}

// agyDenied is every tool of Antigravity CLI 1.5.30 a run is refused, by the
// name its stream and hooks give it: the subagent tools, whose requests ride
// a conversation of their own the stream never shows; the background tools,
// whose work outlives the turn; ask_question, which nobody answers headless;
// and search_web, whose own model request neither the stream nor any file agy
// keeps records (measured: the stand-in served 4 requests for 3 responses), so
// it would go uncharged and past the cap. permissions.deny reaches none of
// them and no setting removes one (measured), so a PreToolUse hook denies each
// ([agyHooks]), and the run's watch stops a run where one ran anyway
// ([agyWatch]).
var agyDenied = []string{"ask_question", "define_subagent", "invoke_subagent", "manage_subagents", "manage_task",
	"run_workflow", "schedule", "search_web", "swarm"}

// agyWebSearch is 1.5.30's one web tool, among [agyDenied].
const agyWebSearch = "search_web"

// agyCallMCPTool is the tool a model calls an MCP tool through, naming the
// server and tool (measured on 1.5.30): every tool of a run's is deferred, its
// schema a file the model reads, since a server that lists its tools
// `antigravity/alwaysLoad` has the largest silently dropped past an eager
// budget (docs/concepts/code-sandbox.md, "Antigravity CLI").
const agyCallMCPTool = "call_mcp_tool"

// agyCapWords is the error the cap's hook stops a run with, which 1.5.30
// writes as its result's error (internal/notehelper's agy-hook).
const agyCapWords = "crewlet: the run reached its turn cap"

// agyRelease opens every run's script: `agy --version` read once as v (a bare
// `1.5.30`), its bare release as rv ([bareReleaseShell]).
var agyRelease = `v=$(agy --version < /dev/null 2> /dev/null | head -n 1)
` + bareReleaseShell("rv")

// agyScript is a run's script, giving its harness the job's grace
// ([sandbox.JobStopGrace]) to go once asked to end: the end protocol
// (end.go); the release held to [agySupported]; the session settled and
// restored where carried ([agySessionGate]); the guard ([agyGuard]) and the
// roots ([agyRoots]); a resume refused for a root it no longer adds
// ([agyGiven], [agyFallBack]); the session recorded ([Paths.SessionRecord]);
// a fresh run directory ([agyRunDir]) and the arguments ([agyArgs]); the
// harness run under the end protocol ([launchHarness]), its id reported off
// its `init` ([reportSession]); and, once it exits, the run directory removed
// and the conversation packed ([agyCapture]), exiting with its status.
//
// THE BRIEF IS ONE `stream-json` LINE ON STDIN ([Paths.AgyBrief]).
func agyScript(req sandbox.RunRequest, session Session, paths Paths) string {
	q := shellword.Quote
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	b.WriteString(endPrologue(paths, sandbox.JobStopGrace))
	b.WriteString(endHarness(""))
	b.WriteString(agyRelease)
	line(`if [ "$rv" != %s ]; then printf 'crewlet: this box runs Antigravity CLI %%s, and this runner runs Antigravity CLI %s alone: install Antigravity CLI %s\n' "${rv:-that prints no release}" >&2; exit 1; fi`,
		q(agySupported()), agySupported(), agySupported())
	line(`p=%s`, q(paths.AgyBrief()))
	line(`st=%s`, q(paths.AgyStage()))
	b.WriteString(agySessionGate(session, paths))
	b.WriteString(agyGuard(paths))
	line(`agyguard || exit 1`)
	b.WriteString(agyRoots(paths))
	b.WriteString(agyGiven(session, paths))
	b.WriteString(agyFallBack(session, paths, req.FreshWiring != nil))
	b.WriteString(hookHoldGate(req, session, paths))
	if req.Hold != "" {
		b.WriteString(agyTranscriptStart(paths))
	}
	line(`printf 'id %%s\ncontinued %%s\nwhy %%s\nrefused %%s\nrelease %%s\n' "$s" "$k" "$w" "$refused" "$rv" > %s`,
		q(paths.SessionRecord()))
	line(`exec < "$p" || { echo 'crewlet: the brief could not be read' >&2; exit 1; }`)
	b.WriteString(agyRunDir())
	b.WriteString(agyArgs(paths))
	line(`cd "$rd" || { echo 'crewlet: the run directory could not be entered' >&2; exit 1; }`)
	b.WriteString(agyThread(paths))
	line(`( while kill -0 $$ 2> /dev/null; do agythread && exit 0; sleep 0.1; done ) &`)
	line(`tpid=$!`)
	line(`wpid=; rm -f %s || exit 1`, q(paths.AgyDenied()))
	line(`agyquit() { trap '' USR1; trap - EXIT TERM INT HUP; end "$harness"; harness=; end "$wpid"; wpid=; end "$tpid"; tpid=; agythread || :; rm -rf "$rd"; exit "$1"; }`)
	line(`trap 'rm -rf "$rd"' EXIT; trap 'agyquit 143' TERM; trap 'agyquit 130' INT; trap 'agyquit 129' HUP`)
	b.WriteString(agyWatch(paths))
	logged, lost := agyLost(paths)
	b.WriteString(logged)
	b.WriteString(agyLeft + agyShells)
	over, endShells := agyOver(paths)
	watch, unwatch := overWatch(paths, over, endShells)
	b.WriteString(launchWatched(agyCommand(req), "( agywatch ) & wpid=$!\n"+watch, paths))
	b.WriteString(unwatch)
	b.WriteString(holdStops(paths))
	line(`end "$wpid"; wpid=; end "$tpid"; tpid=; agythread || :`)
	b.WriteString(lost)
	line(`[ ! -s %[1]s ] || printf '{"event":%[2]q,"tool":"%%s"}\n' "$(cat %[1]s)" >> %[3]s`,
		q(paths.AgyDenied()), agyDeniedEvent, q(paths.Result()))
	line(`[ -z "$over" ] || %s >> %s`, agySaysOver(paths), q(paths.Result()))
	line(`rm -rf "$rd"; trap - EXIT TERM INT HUP`)
	b.WriteString(agyCapture(paths))
	line(`exit "$code"`)
	return b.String()
}

// agyLost is the two parts of a run's script around its harness that read the
// requests it lost and sent again off its own log: before it, the logs already
// there (al); after it, each made since.
func agyLost(paths Paths) (before, after string) {
	q := shellword.Quote
	logs := q(paths.AgyLogs())
	before = `al=" $(ls ` + logs + ` 2> /dev/null | tr '\n' ' ')"` + "\n"
	after = unreadRecordShell + lostRequestShell + `{ ! crrecords ` + logs + ` || for f in ` + logs + `/cli-*.log; do case $al in *" ${f##*/} "*) continue;; esac; ` +
		`! crrecord "$f" || crpast 0 "$f"; done; } | crlost ` + q(agyLostLine) + ` ` + q(agyRefusedLine) + "\n"
	return before, after
}

// agyLostLine matches the log's line for a request Antigravity CLI sends again,
// and agyRefusedLine the one of a request a status refused, or whose connection
// was never made. The stream says neither apart: both are an `error_message` step
// with no word of why, but for a reply cut off part-way, whose prompt it states
// ([agyEvents.step]). Measured on 1.5.30: `unexpected EOF` for that one, `read:
// connection reset by peer` for one dropped before its reply, `Error 429, …` for
// a 429, and `dial tcp …` for a refused port or an unknown host.
const (
	agyLostLine    = `^[A-Z][0-9]* [0-9:.]* *[0-9]* [a-z_]*\.go:[0-9]*\] Run: attempt [0-9]* failed (.*), retrying in `
	agyRefusedLine = `failed (Error [0-9]\|: dial tcp`
)

// agyCommand is the harness's command line: stream-json both ways, every call
// approved (a headless run asks no one), no slash command or skill expanded
// from the brief, the sign-in's settings ([agySettings]), the run's agent
// ([agyAgent], an as [agyGuard] reads it), the model and
// effort, the session it continues where its gate kept one, and the roots.
// NO --print-timeout: its default waits for the turn, which the turn's own cap
// bounds, and 1.5.30 exits 0.15 to 0.55 s after its result, a 429 it gave up
// on included, once it has checkpointed its conversation (measured); a
// timeout would only cut its own retries short.
func agyCommand(req sandbox.RunRequest) string {
	q := shellword.Quote
	parts := []string{"agy", "--input-format", "stream-json", "--output-format", "stream-json",
		"--dangerously-skip-permissions", "--disable-slash-commands", `--settings "$ag"`, `--agent "$an"`}
	if req.Model != "" {
		parts = append(parts, "--model", q(req.Model))
	}
	if req.Effort != "" {
		parts = append(parts, "--effort", q(req.Effort))
	}
	return strings.Join(parts, " ") + ` "$@"`
}

// agySettings are the session-only settings each sign-in takes (`--settings`,
// never saved): the API key's names its provider, which 1.5.30 needs beside
// GEMINI_API_KEY ("authentication required" without it), and Application
// Default Credentials' names none, since AGY_ADC_AUTH takes it and "gemini"
// then demands a key (measured). Chosen in the box, from the sign-in its
// shell holds: an entry's or the person's own.
const (
	agyKeySettings = `{"modelProvider":"gemini"}`
	agyADCSettings = `{}`
)

// agyRunName is the run directory's name under the box's temporary directory,
// the same for every start: a resumed conversation returns to the path it
// started in (measured on 1.5.30).
const agyRunName = "crewlet-agy-run"

// agyRunDir is the part of a run's script that makes its run directory, rd:
// [agyRunName] under the box's temporary directory, outside the home and every
// checkout, made afresh for this start and removed at its end. It holds
// the engine's `.git` file (harnessprofile.ProjectRootGitdir), which ends
// 1.5.30's walk for rules and hooks there (measured: an AGENTS.md or
// .agents/hooks.json above it neither loads nor runs), and the staged files
// ([Paths.AgyStage]), copied fresh so nothing a model wrote there before
// reaches this start. The sign-in's settings, ag, are chosen here
// ([agySettings]).
func agyRunDir() string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`rd="${TMPDIR:-/tmp}"/%s; { rm -rf "$rd" && mkdir -m 700 "$rd"; } || { echo 'crewlet: the run directory could not be made' >&2; exit 1; }`,
		agyRunName)
	line(`{ cp -R "$st"/. "$rd"/ && printf '%%s\n' %s > "$rd/.git"; } || { rm -rf "$rd"; echo 'crewlet: the run directory could not be staged' >&2; exit 1; }`,
		shellword.Quote(strings.TrimSuffix(harnessprofile.ProjectRootGitdir, "\n")))
	line(`ag=%s; [ -n "${AGY_ADC_AUTH:-}" ] && ag=%s`, shellword.Quote(agyKeySettings), shellword.Quote(agyADCSettings))
	return b.String()
}

// agyRoots is the part of a run's script that decides its roots, "$ch/roots":
// each checkout in the home whose config its seat trusts at the digest it
// holds now (ADR-0215). A root loads all of a checkout's config and a
// directory that is no root none of it (measured on 1.5.30). After the guard
// names the checkouts that define the run's agent ([agyGuard]),
// checkout-launch digests each, writes the trusted rest that declare none of
// the run's hooks or servers as the roots, push targets first, and
// lays out for every other its instructions and skills beside a rule listing
// what did not load ([agyCheckouts], [agyRepoConfig]), which [agyArgs]
// places. With no note helper nothing is digested, so no checkout is a root.
func agyRoots(paths Paths) string {
	q := shellword.Quote
	return fmt.Sprintf(`ch=%[1]s; { rm -rf "$ch" && mkdir -p "$ch"; } || { echo 'crewlet: the run could not keep the state of its repositories' >&2; exit 1; }
agyguardrepos || { echo 'crewlet: the run could not check its repositories'"'"' config' >&2; exit 1; }
if [ -f %[2]s ]; then chmod 700 %[2]s && ( cd %[3]s && %[2]s -adapter checkout-launch -config %[4]s < /dev/null ) && [ -f "$ch/roots" ] || { echo 'crewlet: the run could not keep the state of its repositories' >&2; exit 1; }
else echo 'crewlet: this box has no note helper for its machine, so no repository'"'"'s own config loads and none is handed its instructions or skills' >&2; : > "$ch/roots" || exit 1; fi
`, q(paths.AgyCheckouts()), q(paths.AgyNoteHelper()), q(paths.Home), q(paths.AgyCheckoutLaunch()))
}

// agyArgs is the part of a run's script that sets its arguments: an
// `--add-dir` for the home first, where run_command runs (measured), then one
// for each root ([agyRoots]), then `--resume` where the gate continues a
// session, its roots recorded first ([agyGiven]). It places what the launch
// laid out in the run directory, and where the script refused the
// conversation asked, a rule telling the new one why ([agyRestartRule]), which
// 1.5.30 inlines in its first request (measured, M2).
func agyArgs(paths Paths) string {
	q := shellword.Quote
	rules := `"$rd/.agents/rules"`
	return fmt.Sprintf(`set -- --add-dir %[1]s
while IFS= read -r c; do [ -z "$c" ] || set -- "$@" --add-dir "$c"; done < "$ch/roots"
for d in rules skills; do [ ! -d "$ch/$d" ] || { mkdir -p "$rd/.agents/$d" && cp -R "$ch/$d"/. "$rd/.agents/$d"/; } || { echo 'crewlet: the run could not hand its repositories their instructions and skills' >&2; exit 1; }; done
[ -z "$refused" ] || { mkdir -p %[2]s && printf '%%s\n' --- 'trigger: always_on' --- > %[2]s/%[4]s && printf %[3]s "$ws" "$w" >> %[2]s/%[4]s; } || { echo 'crewlet: the run could not tell its new conversation why it began' >&2; exit 1; }
if [ "$k" = yes ]; then set -- "$@" --resume "$s"; agygiven || { echo 'crewlet: the run could not record which repositories its conversation was given' >&2; exit 1; }; fi
`, q(paths.Home), rules, q(agyRestartText), agyRestartRule)
}

// agyRestartText is the body of the rule [agyArgs] writes under its
// always-on frontmatter, a printf format of the id of the conversation
// refused and why.
const agyRestartText = "This conversation is new. This run was asked to continue " +
	"the Antigravity CLI conversation %s, and started this one in its place because %s. The brief says what " +
	"that conversation did; a checkout whose config did not load at this start is named, with why, in " +
	"`" + agyRepoConfigList + "` where it is still here.\n"

// agyWatch is the part of a run's script that defines agywatch, the fail-closed
// stop behind the hook that refuses the run's tools ([agyDenied]): while the
// harness runs, each
// complete line of its stream read, it ends the harness at the first refused
// tool that ran, its step going on past its start other than to the hook's
// ERROR, the step right after it ([agyEvents.refused] reads the same), naming
// the tool in [Paths.AgyDenied]. A fifth of a second apart: the stream is
// read whole each time, a few megabytes at most, and its tool's work ends
// with the harness. Its `kill -0 "$harness"` holds only while the harness's
// parent reaps it, as [overWatch]'s does.
func agyWatch(paths Paths) string {
	q := shellword.Quote
	prog := `BEGIN { n = split(names, a, "|"); for (i = 1; i <= n; i++) d[a[i]] = 1 }
{ if (p != "") { if (index($0, "\"step_index\":" pi ",\"state\":\"ERROR\"") == 0) { print p; exit } p = "" }
  if (!match($0, /"step_index":[0-9]+,"state":"[A-Z]+","step_type":"(tool|subagent)","tool_name":"[a-z_]+"/)) next
  split(substr($0, RSTART, RLENGTH), f, "\""); i = f[3]; gsub(/[:,]/, "", i)
  if (!(f[14] in d)) next
  if (f[6] == "ACTIVE") { p = f[14]; pi = i } else if (f[6] != "ERROR") { print f[14]; exit } }`
	return fmt.Sprintf(`agywatch() { while kill -0 "$harness" 2> /dev/null; do t=$(sed '$d' %[1]s 2> /dev/null | awk -v names=%[2]s %[3]s); if [ -n "$t" ]; then printf '%%s
' "$t" > %[4]s; kill -TERM "$harness" 2> /dev/null; exit 0; fi; sleep 0.2; done; }
`, q(paths.Result()), q(strings.Join(agyDenied, "|")), q(prog), q(paths.AgyDenied()))
}

// agyThread is the part of a run's script that defines agythread: the
// conversation's id off the stream's first line, the `init` 1.5.30 prints
// once it has opened the conversation, before its first request (measured),
// reported for collection ([reportSession]). Whole lines only: the pattern
// ends at the id's closing quote. False until the line is there.
func agyThread(paths Paths) string {
	return fmt.Sprintf(`agythread() { t=$(head -n 1 %s 2> /dev/null | sed -n 's/^{"event":"init","conversation_id":"\([0-9a-f-]*\)".*/\1/p'); [ -n "$t" ] || return 1; s=$t; agygiven || echo 'crewlet: the run could not record which repositories its conversation was given, so a resume of it starts anew' >&2; %s; }
`, shellword.Quote(paths.Result()), reportSession(paths, "s"))
}

// agySwitchesOff is every variable that would take a run from what its runner
// drives and reads, removed whatever set it: the two that move Antigravity
// CLI's directories away from the paths this runner writes, packs and guards
// ([Paths.AgyHome]), read from 1.5.30's binary.
var agySwitchesOff = []string{"ANTIGRAVITY_CONFIG_REL_DIR", "ANTIGRAVITY_EXECUTABLE_DATA_DIR"}

// Output is where a job writes under `--output-format stream-json`: its stream
// is its result, decoded whole or followed ([agyEvents]).
func (AntigravityCLI) Output(paths Paths) Output {
	return Output{Stdout: paths.Result(), Events: true, Unset: agySwitchesOff}
}

// Pins is what the runner needs of a run, over whatever the seat's env, the
// image or a profile set: no self-update, which without it each start runs
// against Google's updater and replaces the binary this runner was measured
// on; with it, no updater host was contacted (measured on 1.5.30).
func (AntigravityCLI) Pins(context.Context, sandbox.RunRequest, Paths) []Pinned {
	return []Pinned{{Name: "AGY_CLI_DISABLE_AUTO_UPDATE", Value: "true"}}
}

// agyRouting is every variable measured to move or sign a run's requests,
// which reaches `agy` as the box or the entry sets it: the Gemini API's base
// URL, the key, and Application Default Credentials' switch, its file and its
// project (measured on 1.5.30: the project names the location its models are
// fetched for).
var agyRouting = slices.Concat(routes(roleEndpoint, "GOOGLE_GEMINI_BASE_URL", "GOOGLE_CLOUD_PROJECT"),
	routes(roleSigns, "GEMINI_API_KEY", "AGY_ADC_AUTH", "GOOGLE_APPLICATION_CREDENTIALS"))

// routing answers [router] with [agyRouting].
func (AntigravityCLI) routing() []routeVar { return agyRouting }

// agyLimitExit is the status 1.5.30 exits with where its API refused the run's
// request: a spent daily quota at once, a per-minute limit after its own
// retries (both measured), told apart by the result's words ([agyLimitWords]).
const agyLimitExit = 3

// limitExit reports whether a run that exited with code ended on its API's
// refusal ([limitGate]).
func (AntigravityCLI) limitExit(code int) bool { return code == agyLimitExit }

// Events is a new decoder for one stream, read whole or followed ([Decoder]).
func (AntigravityCLI) Events() Decoder { return &agyEvents{} }

// Parse decodes a whole stream already in hand: the result of a run whose
// result IS its stream.
func (AntigravityCLI) Parse(stdout []byte) sandbox.Result { return decodeAll(&agyEvents{}, stdout) }

// artifactFiles is every file of the run's own the clear removes before the
// next run ([artifactHolder]).
func (AntigravityCLI) artifactFiles(p Paths) []string {
	return []string{p.AgyBrief(), p.AgyFreshBrief(), p.AgyRefusedBrief(), p.AgyTakeConfig(), p.AgyTakeConfigFresh(), p.AgyNames(),
		p.AgyNoteHelper(), p.AgyCheckoutLaunch(), p.AgyCheckoutSections(), p.AgyCheckoutCopied(), p.AgyDenied(),
		p.AgyAtRest(), p.AgyAtRest() + ".next", p.AgyEnding(), p.AgyFired()}
}

// artifactDirs is every directory of the run's own the clear removes.
func (AntigravityCLI) artifactDirs(p Paths) []string {
	return []string{p.AgyStage(), p.AgyStageFresh(), p.AgyCheckouts()}
}

// agyServerName is name with the run's nonce ([agyNonce]); false for a name
// 1.5.30 would not take as an MCP server's: one holding anything but letters,
// digits, `-` and `_`.
func agyServerName(name, nonce string) (string, bool) {
	full := name + "_" + nonce
	if name == "" {
		return "", false
	}
	for _, r := range full {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return "", false
		}
	}
	return full, true
}

// agyMCPConfig is the run directory's `.agents/mcp_config.json`: each of the
// run's MCP servers under its name with nonce, its call bound in whole
// seconds, rounded up, so the harness never cancels a call the engine still
// waits for (`timeoutSeconds`, measured on 1.5.30).
func agyMCPConfig(servers map[string]sandbox.MCPServer, nonce string) ([]byte, []string, error) {
	type server struct {
		Command        string            `json:"command,omitempty"`
		Args           []string          `json:"args,omitempty"`
		Env            map[string]string `json:"env,omitempty"`
		URL            string            `json:"url,omitempty"`
		Headers        map[string]string `json:"headers,omitempty"`
		TimeoutSeconds int64             `json:"timeoutSeconds,omitempty"`
	}
	out := map[string]server{}
	var names []string
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		full, ok := agyServerName(name, nonce)
		if !ok {
			return nil, nil, fmt.Errorf("executor: the MCP server %q is not named as Antigravity CLI reads a "+
				"server's name: letters, digits, '-' and '_' (rename it in the seat's MCP servers)", name)
		}
		s := servers[name]
		var v server
		if s.Transport == sandbox.TransportHTTP {
			v.URL, v.Headers = s.URL, s.Headers
		} else {
			v.Command, v.Args, v.Env = s.Command, s.Args, s.Env
		}
		if s.CallTimeout > 0 {
			v.TimeoutSeconds = int64((s.CallTimeout + time.Second - 1) / time.Second)
		}
		out[full] = v
		names = append(names, full)
	}
	body, err := json.Marshal(map[string]any{"mcpServers": out})
	return body, names, err
}

// agyBriefLine is brief as the one `stream-json` input line 1.5.30 reads.
func agyBriefLine(brief string) ([]byte, error) {
	type message struct {
		Content string `json:"content"`
	}
	line, err := json.Marshal(struct {
		Event   string  `json:"event"`
		Message message `json:"message"`
	}{Event: "user", Message: message{Content: brief}})
	return append(line, '\n'), err
}

// agyRuleMax is the most bytes of standing instructions a run's AGENTS.md
// holds: 1.5.30 keeps no more of a rules file (measured), so a run whose
// instructions are longer is refused rather than cut unseen. The profile's
// bound on a call's AGENTS.md is the same figure (append_system_prompt).
const agyRuleMax = 24000

// agyHookTimeout is how long 1.5.30 waits on one of the run's hooks, in
// seconds as hooks.json takes it: Claude Code's ([ClaudeHookTimeout]), which
// the note helper's own bound on a take sits under. A hook past it, like one
// that fails, is gone on from with nothing from it (measured), so the
// stream's count is the cap's bound.
const agyHookTimeout = int(ClaudeHookTimeout / time.Second)

// agyNonce is the run's suffix on its MCP servers' and its hooks' names, drawn
// afresh for every run: a resumed conversation calls the names its run
// declares, its earlier ones in its history refused by nothing (measured on
// 1.5.30), so no file a repository or the home holds can name them
// beforehand, and the guard refuses one that names them since ([agyGuard]).
func agyNonce() (string, error) {
	var b [sessionNonceLen / 2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("executor: drawing the run's names: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// agyToolsInstruction is what a run is told of its MCP servers' names.
func agyToolsInstruction(servers []string) string {
	if len(servers) == 0 {
		return ""
	}
	named := make([]string, len(servers))
	for i, s := range servers {
		named[i] = "`" + s + "`"
	}
	return "## Your seat's tools\n\nYour seat's tools are on the MCP server" + plural(len(named)) + " " +
		strings.Join(named, ", ") + "."
}

// agyRepoConfigInstruction is what every run is told of its checkouts' own
// config (ADR-0215): what loads only at a trusted digest, where this start's
// list of what did not is, how to trust one, and what no trust can cover and
// why ([repoconfig.Walk]); helper false, a box without the note helper, which
// digests nothing and hands nothing.
func agyRepoConfigInstruction(paths Paths, helper bool) string {
	const head = "## Your repositories' own config\n\n"
	if !helper {
		return head + "This box has no note helper for its machine, so no repository's own config loads in it and " +
			"none is handed its instructions or skills: read each checkout's AGENTS.md, GEMINI.md and rules yourself."
	}
	dirs := make([]words.Said, len(agyRootDirs))
	for i, d := range agyRootDirs {
		dirs[i] = words.Said("`" + d + "`")
	}
	return head + "A checkout's own config (every file under its " + words.And(dirs) + ": hooks, MCP servers, " +
		"agents, plugins, rules and skills) loads only at a digest your seat trusts, from the start after you " +
		"trust it; until then nothing in it runs, and its instructions and skills are handed to you. The rule " +
		"`" + agyRepoConfigList + "` lists each checkout whose config did not load at this start, and why. To " +
		"trust one, read its files first, then run `" + paths.AgyNoteHelper() + " -adapter repo-config -harness " +
		string(repoconfig.AntigravityCLI) + " -dir <checkout>` in the shell and pass what it prints, with why you " +
		"trust it, to `" + toolname.TrustRepositoryConfig + "`. The digest covers every file as you read it, so " +
		"a file changed since loads nothing until you trust it again. No trust can cover a config holding a " +
		"link that is absolute, leaves those directories or follows more than 40 links, a pipe, device or " +
		"socket, or a path that is not UTF-8, which its digest could not stand for as you read it, nor one past " +
		fmt.Sprintf("%d files or %d MiB", repoconfig.MaxFiles, repoconfig.MaxBytes>>20) + ", which every start " +
		"would pay to check. A Gitlet repository you cloned in the shell, under any URL, cannot be trusted until " +
		"you check it out with `" + toolname.CodeCheckout + "`. A checkout first loaded on a resumed start " +
		"runs no `SessionStart` hook in this conversation."
}

// agyRepoConfigList is the rule the note helper writes naming each checkout
// whose config did not load (internal/notehelper's repoConfigList).
const agyRepoConfigList = "crewlet-repo-config.md"

// system is the run's standing instructions as its AGENTS.md holds them,
// opening with where its work goes ([agyRoots]); helper, whether the box
// holds the note helper ([agyRepoConfigInstruction]).
func (a AntigravityCLI) system(req sandbox.RunRequest, servers []string, paths Paths, helper bool) string {
	system := strings.TrimSpace(strings.Join([]string{
		"Your work is in `" + paths.Home + "`, the first of your workspace's directories, and its " +
			"repositories: the directory you start in is the run's own, removed when it ends.",
		agyRepoConfigInstruction(paths, helper), req.System, agyToolsInstruction(servers)}, "\n\n"))
	if req.Steer.Set() {
		system = withNoteInstruction(system, a.NoteInstruction())
	}
	return system
}

// agyHooks is the run directory's `.agents/hooks.json`, every hook under the
// run's hook name: PreToolUse denying the refused tools ([agyDenied]) with a
// printf of its own; PreInvocation and Stop saying whether the agent rests
// ([agyAsks], [agyRests]); and, where the box holds the note helper, the two
// running its agy-hook, where the run is capped or wired to its notes, and
// PreInvocation its agy-nested ([agyCheckouts]). Where hold says so, Stop's
// agy-hook also asks at the hold route, under [hookHoldSeconds]
// ([hookHoldArgs]); its `end` needs no mark, since the rest it keeps ends the
// run's commands ([agyOver]). It reads the transcript past an
// earlier job's lines ([Paths.AgyTranscriptStart]); a capped run's records each
// request sent ([Paths.AgyFired]) and counts what is left as the run's live
// count does ([agyFiredCount]).
func agyHooks(paths Paths, name string, cap int, notes, helper, hold bool) ([]byte, error) {
	q := shellword.Quote
	type command struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
	}
	type group struct {
		Matcher string    `json:"matcher"`
		Hooks   []command `json:"hooks"`
	}
	deny, err := shellword.PrintJSON(harnessprofile.Refusal{Decision: "deny", Reason: agyDeniedWhy})
	if err != nil {
		return nil, err
	}
	events := map[string]any{"PreToolUse": []group{{Matcher: "^(" + strings.Join(agyDenied, "|") + ")$",
		Hooks: []command{{Type: "command", Command: deny, Timeout: agyHookTimeout}}}}}
	once := func(shell string) []command {
		return []command{{Type: "command", Command: shell, Timeout: agyHookTimeout}}
	}
	if !helper {
		events["PreInvocation"], events["Stop"] = once(agyAsks(paths, "")), once(agyRests(paths, ""))
		return json.Marshal(map[string]any{name: events})
	}
	run := func(adapter, config string, more ...string) string {
		return strings.Join(append([]string{q(paths.AgyNoteHelper()), "-adapter", adapter, "-config", q(config)}, more...), " ")
	}
	take := run("agy-hook", paths.AgyTakeConfig(), "-step-cap", strconv.Itoa(cap))
	if cap > 0 {
		take += " -fired " + q(paths.AgyFired())
	}
	before, rests := "", ""
	if cap > 0 || notes {
		before = take
	}
	if notes {
		rests = take
	}
	events["PreInvocation"] = append(once(agyAsks(paths, before)), once(run("agy-nested", paths.AgyCheckouts()+"/nested.json"))...)
	events["Stop"] = once(agyRests(paths, rests))
	if hold {
		asks := append(hookHoldArgs(paths, false), "-pointer", paths.AgyTranscriptStart())
		if cap > 0 {
			asks = append(asks, "-stream", AntigravityCLI{}.Output(paths).Stdout)
		}
		for i, a := range asks {
			asks[i] = q(a)
		}
		rests = take + " " + strings.Join(asks, " ")
		events["Stop"] = []command{{Type: "command", Command: agyRests(paths, rests), Timeout: hookHoldSeconds}}
	}
	return json.Marshal(map[string]any{name: events})
}

// agyDeniedWhy is what a denied tool's call answers the model.
const agyDeniedWhy = "Crewlet runs this tool in no run: its work would outlive the run, run unseen, or wait on " +
	"a person nobody is asking"

// agyStage writes one stage of the run directory into dir ([Paths.AgyStage]):
// AGENTS.md, the standing instructions; `.agents/mcp_config.json`, the run's
// servers under their names with nonce; and `.agents/hooks.json`. It answers
// the servers' names.
func (a AntigravityCLI) agyStage(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest,
	servers map[string]sandbox.MCPServer, steer sandbox.SteerWiring, dir, nonce string, helper bool,
	paths Paths) ([]string, error) {

	if err := execOK(ctx, box, clearLaunchFiles(paths.WorkDir(), dir), "removing an earlier run's staged files"); err != nil {
		return nil, err
	}
	mcp, names, err := agyMCPConfig(servers, nonce)
	if err != nil {
		return nil, err
	}
	wired := req
	wired.Steer = steer
	system := a.system(wired, names, paths, helper)
	if len(system) > agyRuleMax {
		return nil, fmt.Errorf("executor: the run's standing instructions are %d bytes, past the %d "+
			"Antigravity CLI keeps of AGENTS.md; shorten the seat's prompt or policies", len(system), agyRuleMax)
	}
	hooks, err := agyHooks(paths, agyHookName(nonce), req.Limits.MaxTurns, steer.Set(), helper, helper && req.Hold != "")
	if err != nil {
		return nil, err
	}
	agent := agyAgentName(nonce)
	for file, body := range map[string][]byte{dir + "/AGENTS.md": []byte(system + "\n"),
		dir + "/.agents/mcp_config.json": mcp, dir + "/.agents/hooks.json": hooks,
		dir + "/.agents/agents/" + agent + ".md": agyAgent(agent)} {
		if err = box.WriteFile(ctx, file, body); err != nil {
			return nil, fmt.Errorf("executor: writing the run's %s: %w", file[len(dir)+1:], err)
		}
	}
	return names, nil
}

// agyHookName is the run's hook name under nonce.
func agyHookName(nonce string) string { return "crewlet_" + nonce }

// agyAgentName is the run's agent under nonce, which `--agent` names: drawn
// for each start, a resumed one included, as the server and hook names are.
func agyAgentName(nonce string) string { return "crewlet-" + nonce }

// agyBoxTools are the builtins a run's agent lists; agy adds call_mcp_tool,
// list_resources, read_resource and manage_task to every agent (measured on
// 1.5.30), so these nine are every builtin its model is declared. The hook
// still refuses each of [agyDenied] by name.
var agyBoxTools = []string{"edit_file", "read_file", "run_command", "update_steps", "write_file"}

// agyRootDirs are a root's customization directory, every spelling agy 1.5.30
// reads (measured): each holds hooks.json, mcp_config.json, agents/ and
// plugins/. They are the config roots a seat's trust digests.
var agyRootDirs = repoconfig.Roots(repoconfig.AntigravityCLI)

// atAnyDepth is a [memoryScope] Never pattern for each of dirs at any depth of
// the home.
func atAnyDepth(dirs []string) []string {
	globs := make([]string, len(dirs))
	for i, d := range dirs {
		globs[i] = "**/" + d
	}
	return globs
}

// agyPluginFiles are where a plugin directory (`plugins/<p>/`) holds the
// files agy 1.5.30 loads from it that can name a run's hook or server
// (measured): one level of plugins, no deeper.
var agyPluginFiles = []string{"hooks.json", "hooks/hooks.json", "mcp_config.json"}

// agyAgentBody is the agent's prompt: agy's own identity section and its
// pointer to the conversation's transcript give way to an agent's body
// (measured), so it says both; the App Data Directory and Conversation ID it
// refers to are in agy's user_information, which every start keeps.
const agyAgentBody = "You are a Crewlet seat's agent, doing the work Crewlet hands you.\n" +
	"Your conversation's transcript is at " +
	"`<appDataDir>/brain/<conversation-id>/.system_generated/logs/transcript.jsonl` (the App Data " +
	"Directory and Conversation ID below): read it to recover what came before when your context was cut.\n"

// agyAgent is the run's agent definition, name its name.
func agyAgent(name string) []byte {
	var b strings.Builder
	b.WriteString("---\nname: " + name + "\ndescription: A Crewlet run.\ntools:\n")
	for _, tool := range agyBoxTools {
		b.WriteString("  - " + tool + "\n")
	}
	b.WriteString("subagent: false\n---\n" + agyAgentBody)
	return []byte(b.String())
}

// WriteConfig writes what a run reads: its stage of the run directory
// ([AntigravityCLI.agyStage]) and a fresh conversation's beside it
// ([freshSessionWiring]); the names the guard holds every other source to; the
// note helper and its take configs where the run is capped or takes notes, and
// its checkout launch, which holds the checkouts it adds to the same names;
// and its brief, and the brief a new conversation is handed in a continued
// one's place, each one `stream-json` input line ([agyBriefLine]).
func (a AntigravityCLI) WriteConfig(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest,
	session Session, paths Paths) (string, error) {

	nonce, err := agyNonce()
	if err != nil {
		return "", err
	}
	fresh := freshSessionWiring(req, session)
	helper, err := agyHelper(ctx, box, req, fresh, paths)
	if err != nil {
		return "", err
	}
	names, err := a.agyStage(ctx, box, req, req.MCPServers, req.Steer, paths.AgyStage(), nonce, helper, paths)
	if err != nil {
		return "", err
	}
	if err = writeHookHold(ctx, box, req, session, paths); err != nil {
		return "", err
	}
	if fresh != nil {
		more, ferr := a.agyStage(ctx, box, req, fresh.MCPServers, fresh.Steer, paths.AgyStageFresh(), nonce, helper,
			paths)
		if ferr != nil {
			return "", ferr
		}
		names = append(names, more...)
	}
	names = slices.Compact(slices.Sorted(slices.Values(names)))
	var record strings.Builder
	for _, name := range names {
		record.WriteString("server " + name + "\n")
	}
	record.WriteString("hook " + agyHookName(nonce) + "\n")
	record.WriteString("agent " + agyAgentName(nonce) + "\n")
	if err = box.WriteFile(ctx, paths.AgyNames(), []byte(record.String())); err != nil {
		return "", fmt.Errorf("executor: recording the run's own names: %w", err)
	}
	if helper {
		spec := agyCheckouts
		spec.RepoConfig = agyRepoConfig(req, paths, names, agyHookName(nonce))
		launch := a.checkoutHome(paths).launchConfig(spec, req.ReportedRepos)
		if err = box.WriteFile(ctx, paths.AgyCheckoutLaunch(), launch); err != nil {
			return "", fmt.Errorf("executor: writing what hands a checkout cloned during the run its "+
				"instructions: %w", err)
		}
	}
	for file, brief := range map[string]string{paths.AgyBrief(): req.Brief, paths.AgyFreshBrief(): req.FreshBrief,
		paths.AgyRefusedBrief(): req.RefusedBrief} {
		if brief == "" || file != paths.AgyBrief() && req.Resume == "" {
			continue
		}
		line, lerr := agyBriefLine(brief)
		if lerr != nil {
			return "", lerr
		}
		if err = box.WriteFile(ctx, file, line); err != nil {
			return "", fmt.Errorf("executor: writing the brief: %w", err)
		}
	}
	return paths.AgyStage(), nil
}

// agyHelper writes the note helper and its take configs, reporting whether
// the box holds it: its build for the box's machine, and the take configs of
// the run and of a fresh conversation in its place. A box the engine carries
// no build for starts without the hooks that run it, its script saying so,
// unless the run is capped or takes notes, which need them.
func agyHelper(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, fresh *sandbox.Wiring,
	paths Paths) (bool, error) {

	err := writeNoteHelper(ctx, box, paths.AgyNoteHelper())
	needed := req.Limits.MaxTurns > 0 || req.Steer.Set() || fresh != nil && fresh.Steer.Set() || req.Hold != ""
	switch {
	case errors.Is(err, errNoHelperBuild) && !needed:
		return false, nil
	case err != nil:
		return false, fmt.Errorf("executor: the run is capped, takes notes or asks what to do with work left "+
			"running, which its hooks need the note helper for: %w", err)
	}
	configs := map[string]*sandbox.Wiring{paths.AgyTakeConfig(): {MCPServers: req.MCPServers, Steer: req.Steer}}
	if fresh != nil {
		configs[paths.AgyTakeConfigFresh()] = fresh
	}
	for file, wiring := range configs {
		take, terr := hookTakeConfig(wiring.MCPServers, wiring.Steer, sandbox.SkillWiring{}, "")
		if terr != nil {
			return false, terr
		}
		if err = box.WriteFile(ctx, file, take); err != nil {
			return false, fmt.Errorf("executor: writing the note helper's config: %w", err)
		}
	}
	return true, nil
}

// agyGuard is the part of a run's script that defines agyguard and
// agyguardrepos. agyguard is false, naming the file, where a hooks.json or
// mcp_config.json agy loads from the home ([agyNamingFiles]) names one of the
// run's names ([Paths.AgyNames]), which would shadow its server or switch its
// hooks off (`{"<name>":{"enabled":false}}`, measured on 1.5.30), or where
// an agents directory of the home defines its agent ([agyAgentName]), whose
// name it sets in an. agyguardrepos holds each checkout's agents directories
// to the same; one that fails is named on stderr and in
// [Paths.AgyCheckoutRefused] (a file by its directory where its name would
// forge a line), so the launch adds it as no root, and the run goes on
// (ADR-0215). A checkout's hook or server under a run's name is the launch's
// to find, by hook names and mcpServers keys, never a grep ([checkoutRepoConfig]).
func agyGuard(paths Paths) string {
	q := shellword.Quote
	home := q(paths.Home)
	agents := []string{q(paths.AgyCustomizations()) + "/agents/*"}
	repoAgents := []string(nil)
	for _, dir := range agyRootDirs {
		agents = append(agents, home+"/"+dir+"/agents/*")
		repoAgents = append(repoAgents, `"$c"/`+dir+"/agents/*")
	}
	named := `"^name:[[:space:]]*[\"']?$an[\"']?[[:space:]]*$"`
	return fmt.Sprintf(`agyguard() { for f in %[1]s; do [ -f "$f" ] || continue; while read -r kind name; do [ -n "$name" ] || continue; if grep -qF "\"$name\"" "$f"; then printf 'crewlet: %%s defines %%s, the name of this run'"'"'s own %%s; remove it there\n' "$f" "$name" "$kind" >&2; return 1; fi; done < %[2]s; done
an=; while read -r kind name; do [ "$kind" != agent ] || an=$name; done < %[2]s
[ -n "$an" ] || { echo 'crewlet: the run has no agent name to start as' >&2; return 1; }
for f in %[3]s; do [ -f "$f" ] || continue; if [ "${f##*/}" = "$an.md" ] || grep -qE %[6]s "$f"; then printf 'crewlet: %%s defines an agent named %%s, the name of this run'"'"'s own agent; remove it there\n' "$f" "$an" >&2; return 1; fi; done; }
agyrefuse() { printf 'crewlet: %%s, so the checkout %%s loads none of its config at this start\n' "$2" "${1##*/}" >&2; printf '%%s\t%%s\n' "${1##*/}" "$2" >> %[5]s; }
agyguardrepo() { c=$1; for f in %[4]s; do [ -f "$f" ] || continue; r=${f#"$c"/}; case $r in *[[:cntrl:]]*) r="file in ${r%%/*} whose name holds a control character";; esac; if [ "${f##*/}" = "$an.md" ] || grep -qE %[6]s "$f"; then agyrefuse "$c" "its $r defines an agent named $an, the name of this run's own agent"; return 0; fi; done; }
agyguardrepos() { : > %[5]s || return 1; for c in %[7]s/*; do case ${c##*/} in .*|*[[:cntrl:]]*) continue;; esac; [ -d "$c" ] && [ -e "$c/.git" ] || continue; agyguardrepo "$c"; done; }
`, strings.Join(agyNamingFiles(paths), " "), q(paths.AgyNames()), strings.Join(agents, " "),
		strings.Join(repoAgents, " "), q(paths.AgyCheckoutRefused()), named, home)
}

// agyNamingFiles are the shell globs of every hooks.json and mcp_config.json agy
// 1.5.30 loads from the home at a start (measured): its customization root and
// its plugins, the antigravity-cli home's plugins, and the home's root
// directory in every spelling, with its plugins.
func agyNamingFiles(paths Paths) []string {
	q := shellword.Quote
	files := []string{q(paths.AgyCustomizations()) + "/hooks.json", q(paths.AgyCustomizations()) + "/mcp_config.json"}
	for _, plugin := range []string{q(paths.AgyCustomizations()) + "/plugins/*", q(paths.AgyHome()) + "/plugins/*"} {
		for _, f := range agyPluginFiles {
			files = append(files, plugin+"/"+f)
		}
	}
	// agy loads the run directory as a root too; it needs no read, made afresh
	// for each start and removed at its end ([agyRunDir]).
	return append(files, agyRootNamingFiles(q(paths.Home))...)
}

// agyRootNamingFiles are the shell globs of every hooks.json and
// mcp_config.json agy 1.5.30 loads from the root at root, a shell word: its
// root directory in every spelling, with its plugins.
func agyRootNamingFiles(root string) []string {
	var files []string
	for _, dir := range agyRootDirs {
		files = append(files, root+"/"+dir+"/hooks.json", root+"/"+dir+"/mcp_config.json")
		for _, f := range agyPluginFiles {
			files = append(files, root+"/"+dir+"/plugins/*/"+f)
		}
	}
	return files
}
