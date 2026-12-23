package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/copilottrust"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

func init() { Register(Copilot{}) }

// CopilotName is this runner's config name.
const CopilotName = "copilot"

// Copilot drives GitHub Copilot CLI headless (`copilot`, prompt mode, the brief
// on stdin, `--output-format json`), measured on 1.0.129. Its model is reached through the run ENVIRONMENT (COPILOT_GITHUB_TOKEN, or a
// provider's COPILOT_PROVIDER_* variables), never a file the run writes. Its
// state is the box home's `.copilot` ([Paths.CopilotHome]), where WriteConfig
// writes the run's settings, standing instructions and notes extension; its
// session is `session-state/<id>/`, packed and restored ([copilotSessionGate],
// [copilotPack]). Every tool is approved (`--yolo`), and
// the checkout it starts in trusted where its seat trusts it
// ([copilotRepoConfig]), so the home's own configuration and that repository's
// load beside the run's, as in a person's session, short of what would switch
// the run's own off ([copilotGuard]). Its end on request is end.go's protocol.
type Copilot struct {
	// policy is the managed policy file the guard reads; the zero value is
	// the machine's ([copilotPolicy]).
	policy copilotPolicy
}

var (
	_ Harness           = Copilot{}
	_ carrier           = Copilot{}
	_ saver             = Copilot{}
	_ inboxDelivery     = Copilot{}
	_ artifactHolder    = Copilot{}
	_ artifactDirHolder = Copilot{}
	_ inPlaceGate       = Copilot{}
	_ notesOffExplainer = Copilot{}
	_ sessionJudge      = Copilot{}
	_ recordConfirmer   = Copilot{}
	_ threadHarness     = Copilot{}
	_ mainThreadHarness = Copilot{}
	_ recordTrimmer     = Copilot{}
)

// NewCopilot returns the runner.
func NewCopilot() *Runner { return New(Copilot{}) }

// Name is the harness's key in the runner registry.
func (Copilot) Name() string { return CopilotName }

// MCPCallCeiling is none: the server's `timeout` carries the bridge's own
// bound ([copilotMCP]), and a 1040-second call under a 1050-second one was
// answered whole (measured on 1.0.129).
func (Copilot) MCPCallCeiling() time.Duration { return 0 }

// ResidentPeak is measured on 1.0.129 (residentpeak.go): MiB at
// one turn, then resuming 16, 64, 128 and 256 MiB of session.
func (Copilot) ResidentPeak() ResidentPeak {
	return measuredPeak("1.0.129", 465, 551, 1027, 1663, 3027)
}

// Resumes says Copilot continues a session it reported: `--session-id` on an
// id its home holds resumes it (measured on 1.0.129).
func (Copilot) Resumes() bool { return true }

// NoteInstruction is the standing instruction about notes: a run takes a
// person's notes between its steps through its extension (copilot_steer.js),
// which [Copilot.WriteConfig] writes where the run is wired to them.
func (Copilot) NoteInstruction() string { return CopilotSteerInstruction }

// copilotFloor is the one Copilot release supported, the newest measured, its
// profile's executor floor ([runnerFloor]): every behaviour here was measured
// on it. A run is started on no older one, and a session, the box's own copy
// as much as a carried one, continues only on exactly it. A release moved to
// re-reads its loader's environment (sea-loader.js) for every variable that
// runs other code than the pinned package ([copilotSwitchesOff]).
func copilotFloor() string { return runnerFloor(CopilotName) }

// copilotSessionState is the directory under the run's home that Copilot files
// each session's directory in.
const copilotSessionState = "session-state"

// copilotWorkspace and copilotCheckpoints are what a resume keeps beside
// events.jsonl: the summaries its compactions saved, which its system prompt
// tells the model to read through checkpoints/index.md, listing none itself,
// and the count it numbers the next from (measured on 1.0.129). Carried
// together or not at all: a resume without the workspace resets the index and
// writes its next checkpoint over the first.
const (
	copilotWorkspace   = "workspace.yaml"
	copilotCheckpoints = "checkpoints"
)

// Session is the session a Copilot run works in ([Harness.Session]): the one it
// continues, or a new one under a UUID minted for it — `--session-id` starts a
// session under a UUID it is handed — and, for a run that continues one, a
// second UUID for the session it starts instead where its box holds that one
// neither way.
func (Copilot) Session(req sandbox.RunRequest) Session {
	if req.Resume != "" {
		return Session{ID: req.Resume, Continues: true, Fresh: uuid.NewString(),
			Replaces: req.Carried != nil && req.Carried.Replace}
	}
	return Session{ID: uuid.NewString()}
}

// Script is the run as ONE SCRIPT ([copilotScript]), so the wrapper's
// redirections (the brief on stdin, the stream, the error file) reach each step.
func (Copilot) Script(req sandbox.RunRequest, session Session, paths Paths, configPath string) string {
	return copilotScript(req, session, paths, configPath, sandbox.JobStopGrace)
}

// copilotWorkflowTools is Copilot's own multi-agent workflows, which start many
// agents at once: the tool that writes them and the one that runs them, off in a
// run they are not on for ([sandbox.RunRequest.WorkflowsOn]).
// Excluded, neither is offered and a call is answered "does not exist". ON,
// THEIR AGENTS ARE THE RUN'S (measured on 1.0.129 through the runner's own
// launch; TestACopilotWorkflowRunIsChargedItsAgentsAndHeldByTheEnginesCap): the
// run's records charge and count them, a stop ends them, and the engine's watch
// holds them to the turn cap, which Crewlet's extension, stopping the main
// session at it and refusing the prompt a settling workflow wakes it with
// (copilot_steer.js, STOPPED IS STOPPED), does not.
var copilotWorkflowTools = []string{"dynamic_workflows_manage", "run_dynamic_workflow"}

// copilotPosture is every flag a run starts Copilot with whatever the run,
// in its order; the guard asks Copilot about the person's settings under them
// too ([copilotAskPrologue]).
var copilotPosture = []string{
	"--output-format", "json",
	// Every tool, path and URL approved: a headless run has nobody to answer
	// a prompt. A `--deny-tool` rule, an organisation's policy and the home's
	// disableBypassPermissionsMode still win ([copilotGuard]).
	"--yolo",
	// ask_user is not offered in prompt mode; the flag holds that whatever a
	// later release does. ask_and_wait is on the bridge.
	"--no-ask-user",
	"--no-auto-update", "--disable-client-telemetry",
	// The extension loads only under experimental (1.0.129, measured), and
	// the flag sets it however the home's settings do, `false` included, so
	// the run never writes them; Copilot saves it there itself, and the script
	// puts the home's file back ([Copilot.homeRestore]).
	"--experimental",
	// The GitHub MCP server Copilot starts on its own is no tool of the
	// seat's: the seat's tools are its bridge's.
	"--disable-builtin-mcps",
	// The session stays in the box: synced, it would sit on the account's
	// history too.
	"--sync-session=off",
}

// copilotScript is a Copilot run's script, giving its harness stop to go once
// asked to end: the end protocol (end.go); the release read and held to
// [copilotFloor]; the provider variables the entry did not set removed
// ([copilotProviderOff]); its GitHub sign-in handed under one name
// ([copilotSignIn]); the session named and recorded ([copilotSessionGate],
// [Paths.SessionRecord]); the harness run under the end protocol
// ([launchHarness]); the run's own usage records added to the stream
// ([copilotUsage]); and its session packed ([copilotCapture]), exiting with the
// harness's status.
//
// THE BRIEF IS NOT ON ITS COMMAND LINE: prompt mode with no `-p` reads stdin,
// which the wrapper points at the brief's file, as Claude Code's does.
func copilotScript(req sandbox.RunRequest, session Session, paths Paths, configPath string,
	stop time.Duration) string {
	q := shellword.Quote
	parts := append([]string{"copilot"}, copilotPosture...)
	if configPath != "" {
		// No `--enable-mcp-server`: a server is on unless a person's
		// `disabledMcpServers` switches it off, which [copilotGuard] refuses for
		// the bridge rather than undoing (measured on 1.0.129).
		parts = append(parts, "--additional-mcp-config", q("@"+configPath))
	}
	// VERBATIM, as the copilot entry names it in Copilot's own terms.
	if req.Model != "" {
		parts = append(parts, "--model", q(req.Model))
	}
	if req.Effort != "" {
		parts = append(parts, "--reasoning-effort", q(req.Effort))
	}
	// ITS WORKFLOWS OFF unless they are on ([sandbox.RunRequest.WorkflowsOn]).
	// THE ENTRY'S WEB TOOLS OFF where it denies them ([sandbox.RunRequest.WebDenied]),
	// and GitHub's two code searches, the other tools that reach the network:
	// excluded, they are offered to no agent of the run. Measured on 1.0.129
	// under --yolo: a call was answered "does not exist" in the run, in its
	// general-purpose and research subagents, in a repository's own agent
	// listing them and in a workflow's agents. --deny-tool would not do: --yolo
	// allows every URL, and a denied web_fetch still fetched. Each value after a
	// flag of its own.
	var excluded []string
	if !req.WorkflowsOn() {
		excluded = slices.Clone(copilotWorkflowTools)
	}
	if req.WebDenied {
		excluded = append(excluded, "web_fetch", "web_search", "semantic_code_search", "lexical_code_search")
	}
	for _, tool := range excluded {
		parts = append(parts, "--excluded-tools", tool)
	}
	parts = append(parts, `"$@"`)

	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	b.WriteString(putOnSignal("cput"))
	// THE HOME'S OWN SETTINGS AND INSTRUCTIONS BACK however the script exits;
	// a run killed first leaves them to the next run's clear ([homeKeeper]).
	// AND WHAT THE RUN'S HANDING LEFT OUT SAID first ([checkoutHome.saySkipped]),
	// once per run, whatever its attempts.
	line(`cput() { %s; %s; }; trap cput EXIT`, Copilot{}.checkoutHome(paths).saySkipped(), Copilot{}.homeRestore(paths))
	b.WriteString(endPrologue(paths, stop))
	b.WriteString(copilotEndHarness(paths))
	// A TEARDOWN'S SIGNAL ends copilot first, then puts the home back: dash and
	// busybox run no EXIT trap on one.
	line(`copilotquit() { trap '' USR1; trap - EXIT TERM INT HUP; end "$harness"; harness=; cput; exit "$1"; }`)
	line(`trap 'copilotquit 143' TERM; trap 'copilotquit 130' INT; trap 'copilotquit 129' HUP`)
	b.WriteString(copilotRelease)
	line(`if ! at %s; then printf 'crewlet: this box runs GitHub Copilot CLI %%s, older than %s, the oldest a run is started on\n' "$n" >&2; exit 1; fi`,
		floorArgs(copilotFloor()), copilotFloor())
	b.WriteString(copilotRunEnv(req))
	// THE CAP NAMED IN THE STREAM, for the decoder to fail a run whose
	// extension, which enforces it, never ran ([copilotEvents]).
	if req.Limits.MaxTurns > 0 {
		line(`printf '%%s\n' %s`, q(copilotCapLine(req.Limits.MaxTurns)))
	}
	// AND THE GUARD, for the same reason, where the run has a bridge.
	if configPath != "" && len(crewletServers(req.MCPServers)) > 0 {
		line(`printf '%%s\n' %s`, q(`{"type":"`+copilotBridgeGuardMark+`"}`))
	}
	line(`set --`)
	// COPILOT MEMORY ON, as in a person's session: prompt mode starts it off.
	// Not where the person's settings turn it off ([copilotMemoryOff]), which
	// the flag would outrank. GitHub keeps it, so nothing is carried.
	line(`[ -e %s ] || set -- "$@" --enable-memory`, q(paths.CopilotMemoryOff()))
	// THE HOME'S SETTINGS HELD ASIDE, said on the run's error stream.
	line(`[ ! -s %[1]s ] || cat %[1]s >&2`, q(paths.CopilotSettingsAside()))
	b.WriteString(copilotSessionGate(session, paths, req.FreshWiring != nil && configPath != ""))
	line(`printf 'id %%s\ncontinued %%s\nwhy %%s\nrelease %%s\n' "$s" "$k" "$w" "$v" > %s`,
		q(paths.SessionRecord()))
	line(`ev=%s/"$s"/events.jsonl`, q(paths.CopilotHome()+"/"+copilotSessionState))
	b.WriteString(copilotJournalAtLaunch())
	// THE JOURNAL AND ITS LINES AS THE RUN BEGINS, for the live count
	// ([Copilot.liveRecord]).
	line(`printf '%%s\n%%s\n' "$ev" "$el" > %s.next && mv -f %s.next %s`, q(paths.CountRecord()),
		q(paths.CountRecord()), q(paths.CountRecord()))
	// THE CHECKOUTS BELOW THE START DIRECTORY ([Copilot.checkoutHome]), beside the
	// person's own instruction directories (pi, ps).
	line(`pi=${COPILOT_CUSTOM_INSTRUCTIONS_DIRS-}; ps=${COPILOT_CUSTOM_INSTRUCTIONS_DIRS+1}`)
	b.WriteString(Copilot{}.checkoutHome(paths).prepare())
	b.WriteString(recordsDue())
	b.WriteString(copilotAttempts(paths, strings.Join(parts, " "), req.GitHubMirrors))
	b.WriteString(copilotUsage())
	b.WriteString(copilotCapture(paths))
	// THE HOME'S BACK BEFORE THE SCRIPT EXITS, not by its EXIT trap: in one,
	// busybox runs no trap of the put-back's own ([heldFree]).
	line(`cput; trap - EXIT TERM INT HUP`)
	line(`exit "$code"`)
	return b.String()
}

// copilotRelease opens every Copilot run's script, as [claudeRelease] opens
// Claude Code's: `copilot --version` read once as v (`GitHub Copilot CLI
// 1.0.129.`), its numbers as n, and `at MAJOR MINOR PATCH`. A VERSION IT CANNOT
// READ IS TAKEN FOR A CURRENT RELEASE, and a missing harness fails at the run.
const copilotRelease = `v=$(copilot --version < /dev/null 2> /dev/null | head -n 1); n=${v#"${v%%[0-9]*}"}; n=${n%%[!0-9.]*}; n=${n%.}
a=${n%%.*}; r=${n#*.}; b=${r%%.*}; c=${r#*.}; c=${c%%.*}
case "$n" in [0-9]*.[0-9]*.[0-9]*) ;; *) a= ;; esac
[ ${#a} -le 9 ] && [ ${#b} -le 9 ] && [ ${#c} -le 9 ] || a=
at() { [ -z "$a" ] || [ "$a" -gt "$1" ] || { [ "$a" -eq "$1" ] && { [ "$b" -gt "$2" ] || { [ "$b" -eq "$2" ] && [ "$c" -ge "$3" ]; }; }; }; }
`

// copilotProviders is every variable that routes Copilot's model calls to a
// provider of the box's own (`copilot help environment`, 1.0.129): set, it
// replaces the entry's sign-in. COPILOT_PROVIDERS_CONFIG is a file's path (a
// document in its place is not read, measured): a providers file is the box's
// own; its path is the entry's identity, and its contents may change under it.
// An Azure project's path is part of the route, so two projects on one host
// are two routes. COPILOT_PROVIDER_HEADERS can carry routing, and is left out
// of the route as a sign variable, since it carries sign-in. The transport
// shapes calls to the same endpoint (`help environment`).
var copilotProviders = slices.Concat(
	routes(roleEndpoint, "COPILOT_PROVIDERS_CONFIG", "COPILOT_PROVIDER_BASE_URL", "COPILOT_PROVIDER_TYPE",
		"COPILOT_PROVIDER_WIRE_API"),
	routes(roleSigns, "COPILOT_PROVIDER_API_KEY", "COPILOT_PROVIDER_API_KEY_COMMAND",
		"COPILOT_PROVIDER_BEARER_TOKEN", "COPILOT_PROVIDER_HEADERS"),
	routes(roleShapes, "COPILOT_PROVIDER_TRANSPORT", "COPILOT_PROVIDER_AZURE_API_VERSION",
		"COPILOT_PROVIDER_MODEL_ID", "COPILOT_PROVIDER_WIRE_MODEL", "COPILOT_PROVIDER_MAX_PROMPT_TOKENS",
		"COPILOT_PROVIDER_MAX_OUTPUT_TOKENS", "COPILOT_PROVIDER_VISION"),
)

// copilotHosts is where Copilot's GitHub sign-in and API requests go
// (`copilot help environment`, 1.0.129), left as the box or the entry sets
// them: the agent's gh reads GH_HOST too.
var copilotHosts = routes(roleEndpoint, "COPILOT_GH_HOST", "GH_HOST")

// routing answers [router] with [copilotProviders] and [copilotHosts].
func (Copilot) routing() []routeVar { return slices.Concat(copilotProviders, copilotHosts) }

// copilotProviderOff is every provider variable ([copilotProviders]) the run's
// own environment (env, the entry's) does not set, which the script unsets:
// one from the image or a login profile would send the seat's model calls to a
// provider its entry never named. UNSET IN THE SCRIPT, not by [Output.Unset],
// which cannot tell the entry's from the profile's, and never pinned, which
// would write a key into the script.
func copilotProviderOff(env map[string]string) []string {
	var off []string
	for _, v := range copilotProviders {
		if _, set := env[v.Name]; !set {
			off = append(off, v.Name)
		}
	}
	return off
}

// copilotRunEnv is the part of a run's script, and of its guard's asks
// ([copilotAskPrologue]), that sets the environment Copilot starts in: each
// provider variable the run's own does not set unset ([copilotProviderOff]),
// then its sign-in ([copilotSignIn]).
func copilotRunEnv(req sandbox.RunRequest) string {
	unset := ""
	if off := copilotProviderOff(req.Env); len(off) > 0 {
		unset = "unset " + strings.Join(off, " ") + "\n"
	}
	return unset + copilotSignIn()
}

// copilotSignInNames is every variable Copilot signs in to GitHub by, in the
// order it takes them (`copilot help environment`, 1.0.129).
var copilotSignInNames = []string{"COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN"}

// copilotHeldToken is Copilot's own names for the GitHub token it holds, which
// it sets itself and no entry is given.
var copilotHeldToken = []string{"GITHUB_COPILOT_GITHUB_TOKEN", "GITHUB_COPILOT_AGENT_GITHUB_TOKEN"}

// copilotSignIn is the part of a run's script that hands Copilot its GitHub
// sign-in under COPILOT_GITHUB_TOKEN: the first of [copilotSignInNames] set,
// in Copilot's own order, so the same token signs it in, with
// [copilotHeldToken] unset. The other two names stay as the run set them, so
// the model's shell holds them as a person's would.
func copilotSignIn() string {
	return "gt=${COPILOT_GITHUB_TOKEN:-${GH_TOKEN:-$GITHUB_TOKEN}}\n" +
		"unset " + strings.Join(copilotHeldToken, " ") + "\n" +
		`if [ -n "$gt" ]; then COPILOT_GITHUB_TOKEN=$gt; export COPILOT_GITHUB_TOKEN; fi; unset gt` + "\n"
}

// copilotSessionGate is the part of a run's script that names the session its
// harness runs in (s), whether it continues the one asked (k) and, where it
// could not, why (w), adding `--session-id`, which starts or resumes it. As
// [claudeSessionGate]: the box's copy is continued unless a carried archive
// holds what it does not (a digest not in [Paths.SessionDigests]); that archive
// is restored once it holds an events.jsonl, its digest recorded; neither held
// nor restored, the minted session starts and says why.
//
// NO LINE IS CUT: Copilot repairs a torn last line of events.jsonl itself,
// keeping a backup (measured on 1.0.129), and `--session-id` resumes in the
// launch's working directory whatever workspace.yaml recorded.
func copilotSessionGate(session Session, paths Paths, rewired bool) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	if !session.Continues {
		line(`s=%s k=no w= bf=%s`, q(session.ID), q(paths.Brief()))
		line(`set -- "$@" --session-id %s`, q(session.ID))
		return b.String()
	}
	home := paths.CopilotHome()
	held := paths.CopilotSessionDir(session.ID)
	staged := paths.SessionStaging()
	carried := q(paths.SessionCarried())
	in := staged + "/in"
	from := in + "/" + copilotSessionState + "/" + session.ID
	restore := strings.Join([]string{
		"rm -rf " + q(staged),
		"mkdir -p " + q(in) + " " + q(home+"/"+copilotSessionState),
		"tar -xzf " + carried + " -C " + q(in) + " < /dev/null > /dev/null 2>&1",
		"[ -f " + q(from+"/events.jsonl") + " ]",
		"[ ! -L " + q(from+"/events.jsonl") + " ]",
		"[ ! -L " + q(from) + " ]",
		// THE BOX'S OWN COPY GOES only now, once the archive is known to hold
		// a conversation.
		"rm -rf " + q(held),
		"mkdir -p " + q(held),
		"mv " + q(from+"/events.jsonl") + " " + q(held+"/events.jsonl"),
		"{ [ ! -f " + q(from+"/"+copilotWorkspace) + " ] || [ -L " + q(from+"/"+copilotWorkspace) + " ] || mv " +
			q(from+"/"+copilotWorkspace) + " " + q(held+"/"+copilotWorkspace) + "; }",
		"{ [ ! -d " + q(from+"/"+copilotCheckpoints) + " ] || [ -L " + q(from+"/"+copilotCheckpoints) + " ] || mv " +
			q(from+"/"+copilotCheckpoints) + " " + q(held+"/"+copilotCheckpoints) + "; }",
		"{ [ ! -f " + q(from+"/"+copilotKeptSets) + " ] || [ -L " + q(from+"/"+copilotKeptSets) + " ] || mv " +
			q(from+"/"+copilotKeptSets) + " " + q(held+"/"+copilotKeptSets) + "; }",
	}, " && ")
	line(`s=%s k=yes w= h= d= bf=%s`, q(session.ID), q(paths.Brief()))
	line(`[ -s %s ] && h=1`, q(held+"/events.jsonl"))
	line(`if [ -s %s ]; then d=$(cksum < %s 2> /dev/null) || d=; fi`, carried, carried)
	if session.Replaces {
		line(`if [ -n "$h" ] && [ -s %s ]; then h=; fi`, carried)
	} else {
		line(`if [ -n "$h" ] && [ -n "$d" ] && ! grep -qxF "$s $d" %s 2> /dev/null; then h=; fi`,
			q(paths.SessionDigests()))
	}
	// THE BOX'S RELEASE, for the copy it holds as for an archive, held as the
	// engine's check holds it ([Copilot.continuesInPlace]): the bare release
	// (rv, [bareReleaseShell]) exactly [copilotFloor], else nothing continues.
	line(`%s[ "$rv" = %s ] || w="this box runs GitHub Copilot CLI ${rv:-a release it could not read}, and a session continues only on %s, the release supported, the box's own copy included"`,
		bareReleaseShell("rv"), copilotFloor(), copilotFloor())
	line(`if [ -z "$w" ] && [ -z "$h" ]; then`)
	line(`  if [ ! -s %s ]; then w='it is not in this box, and no archive of it was carried here'`, carried)
	line(`  elif ! command -v tar > /dev/null 2>&1 || ! command -v gzip > /dev/null 2>&1; then w='this box has no tar and gzip to restore its archive with'`)
	line(`  elif ! { %s; }; then w='its archive could not be restored'`, restore)
	// Continued only once its digest is recorded and read back, for
	// [claudeSessionGate]'s reason.
	line(`  elif ! { %s; }; then w=%s`, recordDigest(paths, "s"), q(restoreDigestUnrecorded))
	line(`  fi`)
	line(`  rm -rf %s`, q(staged))
	line(`fi`)
	line(`rm -f %s`, carried)
	line(`if [ -z "$w" ]; then`)
	line(`  set -- "$@" --session-id %s`, q(session.ID))
	if rewired {
		line(`  rm -f %s %s`, q(paths.MCPConfigFresh()), q(paths.CopilotExtensionFresh()))
	}
	line(`else`)
	line(`  s=%s k=no`, q(session.Fresh))
	line(`  printf '%%s%%s\n' %s "$w" >&2`, q("crewlet: this run was asked to continue the Copilot session "+
		session.ID+", and starts a new session, "+session.Fresh+", instead: "))
	line(`  set -- "$@" --session-id %s`, q(session.Fresh))
	line(`  [ ! -s %[1]s ] || { exec < %[1]s; bf=%[1]s; }`, q(paths.FreshBrief()))
	if rewired {
		// THE NEW SESSION WIRED TO ITS OWN TOKEN, the bridge's and the notes
		// route's alike, or not started: [claudeSessionGate]'s reason.
		line(`  mv -f %s %s || { echo 'crewlet: the new session could not be wired to the tools of its seat, so the run does not start' >&2; exit 1; }`,
			q(paths.MCPConfigFresh()), q(paths.MCPConfig()))
		line(`  if [ -f %s ]; then mv -f %s %s || { echo 'crewlet: the new session could not be wired to its notes, so the run does not start' >&2; exit 1; }; fi`,
			q(paths.CopilotExtensionFresh()), q(paths.CopilotExtensionFresh()), q(paths.CopilotExtension()+"/extension.mjs"))
	}
	line(`fi`)
	return b.String()
}

// copilotUsageMark is the type of the line a run's script adds to its stream
// once its harness exits, after which every line is one of the run's own
// `session.usage_record`s ([copilotUsage]).
const copilotUsageMark = "crewlet.usage"

// copilotCompactionMark is the type of a line the script adds after its
// [copilotUsageMark] for each `session.compaction_complete` this process
// wrote: `{"type":"crewlet.compaction","data":{"compactionTokensUsed":{…}}}`,
// the usage alone, since the line it comes from carries the whole summary
// and can pass the stream's line bound ([copilotUsage]).
const copilotCompactionMark = "crewlet.compaction"

// copilotJournalAtLaunch is the part of a run's script that keeps, before its
// harness starts, what the session's journal "$ev" then held, which the usage
// after it is read past ([copilotUsage]): its events.jsonl's line count (el) and
// its highest rotated file (en, [copilotLastRotated]). The count is read by
// awk, or compared by its digits ([sizeBelow]), never summed in the shell.
func copilotJournalAtLaunch() string {
	return unreadRecordShell + `el=0; if [ -f "$ev" ]; then el=$(wc -l < "$ev" | tr -d ' '); elif crthere "$ev"; then el=; fi; case $el in *[!0-9]*) el=;; esac` +
		"\n" + copilotLastRotated("en") + "\n"
}

// copilotUsage is the part of a run's script that adds to its stream (the
// script's stdout) the run's own usage, once its harness has exited: the mark
// ([copilotUsageMark]), then every `session.usage_record` and compaction's
// usage ([copilotCompactionMark]) this process wrote. Copilot prints neither to
// its stream, and its result states no tokens, so these are the run's spend
// ([copilotEvents.runSpend]). ONLY THIS PROCESS'S: the records past the el
// lines events.jsonl held at launch, in the files a rotation moved them to as
// well ([copilotLastRotated]), so a run whose harness wrote none spent nothing
// rather than a run before it. The el lines are skipped in the file named as
// the launch's head (uh), never in whichever file opens the list. A file of
// them that is there and cannot be read is said ([unreadRecordShell]). A box
// with no awk adds no mark, and says so: its spend is not stated.
func copilotUsage() string {
	return unreadRecordShell + `if command -v awk > /dev/null 2>&1; then
  printf '%s\n' '{"type":"` + copilotUsageMark + `"}'
  ud=${ev%/*}
  if [ -z "$el" ]; then crunread; elif crrecords "${ud%/*}" && crrecords "$ud" && crrecord "$ev"; then
    set -- "$ev"; uh=$ev; ` + copilotLastRotated("i") + `
    [ "$i" -le "$en" ] || uh=${ev%.jsonl}.$((en + 1)).jsonl
    while [ "$i" -gt "$en" ]; do if crrecord "${ev%.jsonl}.$i.jsonl"; then set -- "${ev%.jsonl}.$i.jsonl" "$@"; fi; i=$((i - 1)); done
    uh=$uh awk -v el="$el" 'FILENAME == ENVIRON["uh"] && FNR <= el { next }
      index($0, "{\"type\":\"session.usage_record\"") == 1 { print; next }
      index($0, "{\"type\":\"session.compaction_complete\"") == 1 && match($0, /"compactionTokensUsed":[{][^{}]*[}]/) {
        print "{\"type\":\"` + copilotCompactionMark + `\",\"data\":{" substr($0, RSTART, RLENGTH) "}}" }' "$@" 2> /dev/null || crunread
  fi
  ` + recordsRead() + `else
  echo 'crewlet: this box has no awk, so the run'"'"'s own usage was not read from its session' >&2
fi
`
}

// copilotLastRotated is the shell that sets v to the highest n of the
// `events.<n>.jsonl` beside "$ev", 0 for none. A ROTATION (1.0.129, only where
// COPILOT_SESSION_EVENT_LOG_ROTATION_BYTES is set and events.jsonl has passed
// it, mid-run or as a resume begins) copies events.jsonl whole to a new
// `events.<n>.jsonl` (`.1` in a box that held none) and renames a new head
// over it: a `session.journal_link`, a `"checkpoint":true` copy of every record
// but the usage records, and a `session.usage_checkpoint`. So a run's records
// are in the files numbered past the highest at launch, the first read past
// el, then in events.jsonl: none read twice, none an earlier run's (measured).
// Copilot's other files there never match: a torn line's repair keeps
// `events.jsonl.backup-before-recovery-<hex>`, a rotation writes `.tmp.<uuid>`.
// A number of ten digits or more, which mksh's integers would wrap, is none.
func copilotLastRotated(v string) string {
	return v + `=0; for rf in "${ev%.jsonl}".*.jsonl; do rn=${rf##*/events.}; rn=${rn%.jsonl}; case $rn in ''|*[!0-9]*) ;; *) ` +
		`[ ${#rn} -gt 9 ] || [ "$rn" -le "$` + v + `" ] || ` + v + `=$rn;; esac; done`
}

// copilotArchiveFormat is the layout a Copilot run packs its session in
// ([copilotPack]) and the one it restores ([copilotSessionGate]): one gzipped
// tar of members named relative to the run's home, under
// `session-state/<session>/`: events.jsonl, the conversation, which a resume
// takes up whole on its own, a rotated one's too: its head copies every record
// a resume reads ([copilotLastRotated]); and workspace.yaml, checkpoints/ and
// the kept launch sets ([copilotKeptSets]) where the session has them
// ([copilotWorkspace]), which every reader passes over (measured on 1.0.129).
// A layout an older reader cannot read is a new format.
const copilotArchiveFormat = 1

// ArchiveFormat is the layout a Copilot run packs its session in ([carrier]).
func (Copilot) ArchiveFormat() int { return copilotArchiveFormat }

// VersionCommand prints a box's Copilot release ([carrier]).
func (Copilot) VersionCommand() string { return "copilot --version" }

// layout is a Copilot archive's: a gzipped tar of the session's files.
func (Copilot) layout() archiveLayout { return archiveTar }

// charges is false: its meter counts nothing ([carrier.charges]).
func (Copilot) charges(string, string) bool { return false }

// Continues reports whether a session written by Copilot release writer can be
// continued in a box whose Copilot is release box ([carrier]): only where both
// are [copilotFloor], the one release supported. Any other pair, a release
// that cannot be read included, starts the session fresh.
func (c Copilot) Continues(box, writer string) (bool, string) {
	if !sameRelease(box, copilotFloor()) {
		return false, fmt.Sprintf("this box runs GitHub Copilot CLI %q, and a session carried from another "+
			"box continues only on %s, the release supported", box, copilotFloor())
	}
	return c.ContinuesWriter(writer)
}

// continuesInPlace reports whether a box whose Copilot is release box
// continues a session at all, the copy it holds as much as one carried to it
// ([inPlaceGate]): only on [copilotFloor], as the run's own gate holds it
// ([copilotSessionGate]), so the engine asks before a relaunch hands the
// brief that continues the box's copy.
func (Copilot) continuesInPlace(box string) (bool, string) {
	if !sameRelease(box, copilotFloor()) {
		return false, fmt.Sprintf(copilotBoxRefused, box, copilotFloor())
	}
	return true, ""
}

// copilotBoxRefused is why a box whose Copilot is not [copilotFloor]
// continues no session, its own copy nor a carried one: the engine's check and
// the run's gate say it alike.
const copilotBoxRefused = "this box runs GitHub Copilot CLI %q, and a session continues only on %s, the " +
	"release supported, the box's own copy included"

// ContinuesWriter is [Copilot.Continues] judged of the writer alone
// ([carrier]): only a session [copilotFloor] wrote.
func (Copilot) ContinuesWriter(writer string) (bool, string) {
	if !sameRelease(writer, copilotFloor()) {
		return false, fmt.Sprintf("the session was written by GitHub Copilot CLI %q, and only a session "+
			"%s wrote continues, the release supported", writer, copilotFloor())
	}
	return true, ""
}

// meter is the take's meter of a Copilot archive ([carrier.meter]): no figure.
// This build reads no count or estimate of a Copilot session's next request
// off its archive. The archive is left to the caller, which drains it
// ([startMeter]).
func (Copilot) meter(context.Context, io.Reader, string, string, *passBudget) (meterReading, error) {
	return meterReading{}, nil
}

// sameRelease reports whether version is release, false where it cannot be read.
func sameRelease(version, release string) bool {
	have, ok := releaseNumbers(version)
	want, _ := releaseNumbers(release)
	return ok && have == want
}

// copilotCapture is the part of a run's script that packs its session once its
// harness has exited ([copilotPack]), trimmed by the box's bare release
// ([trimRelVar], read off v as [releaseOf] reads it).
func copilotCapture(paths Paths) string {
	return bareReleaseShell(trimRelVar) + copilotPack(paths, packAt{staged: paths.SessionStaging(), dest: paths.SessionCapture()})
}

// copilotPack is ONE PACK, the run's end's, a pack on demand's and a save's, at
// the bounds a take keeps ([trimAt]): [copilotPackAt].
func copilotPack(paths Paths, at packAt) string { return copilotPackAt(paths, at, trimAt()) }

// copilotPackAt packs the session s names into at.staged and moves it over
// at.dest, its digest kept ([packDigest]) and its trim past trim said beside it
// ([trimTar], [trimMarked]): its events.jsonl, and its workspace.yaml,
// checkpoints/ and kept launch sets where they are ([copilotArchiveFormat]),
// never the files a rotation left. NEVER session.db or its -journal, the sql
// tool's tables, so that tool's data does not carry to a continued session: a
// binary SQLite file cannot pass the archive's text scrub without being
// corrupted. A pack beside a working harness is held to [claudeHeldTar]'s rule.
func copilotPackAt(paths Paths, at packAt, trim trimPoints) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := shellword.Quote
	home := paths.CopilotHome()
	dir := copilotSessionState + `/"$s"`
	line(`if [ -s %s/%s/events.jsonl ]; then`, q(home), dir)
	line(`  if command -v tar > /dev/null 2>&1 && command -v gzip > /dev/null 2>&1; then`)
	line(`    set -- %s/events.jsonl`, dir)
	for _, beside := range []struct{ test, name string }{{"-f", copilotWorkspace}, {"-d", copilotCheckpoints},
		{"-f", copilotKeptSets}} {
		line(`    if [ %[1]s %[2]s/%[3]s/%[4]s ] && [ ! -L %[2]s/%[3]s/%[4]s ]; then set -- "$@" %[3]s/%[4]s; fi`,
			beside.test, q(home), dir, beside.name)
	}
	tar := fmt.Sprintf(`{ tar -czf %s -C %s "$@" < /dev/null > /dev/null 2> %s; t=$?; [ "$t" = 0 ] || { [ "$t" = 1 ] && grep -q 'changed as we read it' %s; }; }`,
		q(at.staged+"/capture"), q(home), q(at.staged+"/error"), q(at.staged+"/error"))
	if at.working {
		tar = claudeHeldTar(home, at.staged)
	}
	tar = trimTar(Copilot{}, trim, q(home), dir+"/events.jsonl", at.staged, tar)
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
// events.jsonl of it, [packFailed] where no archive was made. Held to the rule
// of a pack beside a working harness where working says so.
func (Copilot) Pack(paths Paths, session, staged, dest string, working bool) string {
	return copilotOnDemand(paths, session, packAt{staged: staged, dest: dest, working: working})
}

// PackSave packs a save of rec's session beside a harness that may still be
// working ([saver]), held to the rule of a pack beside a working harness
// ([claudeHeldTar]): events.jsonl is appended to, and a rotation
// ([copilotLastRotated]) renames a new head, written whole, over it (measured on
// 1.0.129), so a save takes one head as it stood, or refuses the head replaced
// as it packed. The record refuses no save.
func (Copilot) PackSave(paths Paths, rec sessionRecord, staged, dest string) (string, error) {
	return copilotOnDemand(paths, rec.id, packAt{staged: staged, dest: dest, working: true}), nil
}

// copilotOnDemand is a pack the engine makes of session outside the run's own
// script, at at.
func copilotOnDemand(paths Paths, session string, at packAt) string {
	return "s=" + shellword.Quote(session) + " packed=\n" +
		fmt.Sprintf("[ -s %s ] || exit %d\n", shellword.Quote(paths.CopilotSessionDir(session)+"/events.jsonl"), packNothing) +
		copilotPack(paths, at) +
		fmt.Sprintf("[ -n \"$packed\" ] || exit %d\n", packFailed)
}

// copilotSwitchesOff is every variable that changes how a Copilot run reaches
// its model, how long it waits or what code runs, removed whatever set it
// (1.0.129): COPILOT_OFFLINE cuts it off its model; the compaction thresholds
// move compaction; COPILOT_ASSISTED_APPROVAL puts a judge before approvals;
// COPILOT_ALLOW_PROCESS_SPAWN=0 starts no shell nor the notes extension; and
// the loader (sea-loader.js) runs code not its own package's where
// COPILOT_CLI_DIST_DIR names a directory whose index.js it runs, or
// COPILOT_SEA_EXTRACT_ONLY has it unpack and exit (all measured). Not
// COPILOT_CLI_VERSION: under COPILOT_AUTO_UPDATE=false and --no-auto-update the
// binary ran its own package whatever it named; nor COPILOT_EXTENSION_PRELOADS,
// which Copilot replaces for its extensions (both measured). A person's
// instruction and skill directories and the loader's cache homes stay.
var copilotSwitchesOff = []string{
	"COPILOT_OFFLINE", "COPILOT_BACKGROUND_COMPACTION_THRESHOLD", "COPILOT_BUFFER_EXHAUSTION_THRESHOLD",
	"COPILOT_ASSISTED_APPROVAL", "COPILOT_ALLOW_PROCESS_SPAWN",
	"COPILOT_CLI_DIST_DIR", "COPILOT_SEA_EXTRACT_ONLY",
}

// Output is where a job writes under `--output-format json`: its stream is its
// result, decoded whole or followed ([copilotEvents]), with the lines the
// script adds after it ([copilotUsage]). The brief on stdin.
func (Copilot) Output(paths Paths) Output {
	return Output{Stdout: paths.Result(), Events: true, BriefOnStdin: true, Unset: slices.Concat(copilotSwitchesOff, copilotTrustSwitches)}
}

// copilotTaskWait is the COPILOT_TASK_WAIT_TIMEOUT_SECONDS every run sets: no
// bound, where Copilot stops waiting for its background agents ten minutes
// after the main agent's turn by default and ends the run without them
// (1.0.129). Thirty thousand years, since at 0 it stops waiting at once.
const copilotTaskWait = "1000000000000"

// copilotTrustSwitches is the variables that trust or load what a repository
// brings whatever the seat trusts: COPILOT_ALLOW_ALL, which at exactly `true`
// trusts the directory Copilot starts in beside approving every tool, as
// `--yolo` does alone; and prompt mode's three (the 1.0.129 bundle). NONE IS
// TAKEN FROM OUTSIDE: a box's image, a seat's env or a profile setting one
// would decide what the seat's trust decides (ADR-0215). The run's script sets
// the last itself ([copilotStartIn]).
var copilotTrustSwitches = []string{"COPILOT_ALLOW_ALL", "GITHUB_COPILOT_PROMPT_MODE_REPO_HOOKS",
	"GITHUB_COPILOT_PROMPT_MODE_WORKSPACE_MCP", copilotExtensionsSwitch}

// Pins is the run's home and posture, over whatever the seat's env, the image
// or a profile set: COPILOT_HOME ([Paths.CopilotHome]); updates, the client's
// telemetry and the MCP tool cache off (a cached list showed the previous run's
// tools, measured); and no bound on the wait for background agents
// ([copilotTaskWait]).
func (Copilot) Pins(_ context.Context, _ sandbox.RunRequest, paths Paths) []Pinned {
	return []Pinned{
		{Name: "COPILOT_HOME", Value: paths.CopilotHome()},
		{Name: "COPILOT_AUTO_UPDATE", Value: "false"},
		{Name: "COPILOT_TELEMETRY_DISABLED", Value: "true"},
		{Name: "COPILOT_MCP_TOOL_CACHE", Value: "false"},
		{Name: "COPILOT_TASK_WAIT_TIMEOUT_SECONDS", Value: copilotTaskWait},
	}
}

// Events is a new decoder for one stream, read whole or followed ([Decoder]).
func (Copilot) Events() Decoder { return &copilotEvents{} }

// Parse decodes a whole stream already in hand: the result of a run whose
// result IS its stream.
func (Copilot) Parse(stdout []byte) sandbox.Result { return decodeAll(&copilotEvents{}, stdout) }

// WriteConfig writes what a Copilot run reads from its home and its work
// directory, once the guard has passed the run ([copilotGuard]): its standing
// instructions ([Paths.CopilotInstructions]), told of notes where it is wired
// to them; its extension where it reads notes, has a turn cap or a bridge to
// guard ([Paths.CopilotExtension]); and its MCP servers, returning the file
// `--additional-mcp-config` names, which Copilot adds to the home's own
// `mcp-config.json`, with a fresh session's copies beside them
// ([sandbox.RunRequest.FreshWiring]). What an earlier run wrote there the
// clear removes first ([Copilot.artifactFiles], [Copilot.artifactDirs]). The
// home's settings.json it never writes: Copilot saves the run's
// `--experimental` there itself, so the file is held and put back
// ([Copilot.homeRestore]).
func (c Copilot) WriteConfig(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, _ Session,
	paths Paths) (_ string, err error) {
	helper, helperErr := noteHelperFor(ctx, box)
	if helperErr != nil && !errors.Is(helperErr, errNoHelperBuild) {
		return "", helperErr
	}
	// HELD FIRST, so the guard asks about the person's own bytes however
	// another run holding the file left it ([holdHomeAt]), and BEFORE ANY OTHER
	// WRITE: a run refused, or failing before its script starts, puts it back
	// at once, leaving the home as it found it and keeping no other run's
	// put-back waiting on it. Copilot saves
	// `--experimental` there itself, whole, through a link where it is one,
	// its comments dropped (measured on 1.0.129).
	if err = holdHome(ctx, box, paths.CopilotSettings(), paths.CopilotHeldSettings()); err != nil {
		return "", err
	}
	defer func() {
		if err == nil {
			return
		}
		err = errors.Join(err, execOK(context.WithoutCancel(ctx), box, putBackHome(paths.CopilotSettings(),
			paths.CopilotHeldSettings(), paths.Box, sandbox.HomeLeftSettings), "putting back "+paths.CopilotSettings()+" for a run that did not start"))
	}()
	// THE HELPER WHERE THE ENGINE HAS A BUILD FOR THE BOX: without one the run
	// starts without its checkouts, as its script says. BEFORE THE GUARD, which
	// asks about the repository the run starts in, as the helper names it.
	if helperErr == nil {
		if err = writeHelperBuild(ctx, box, paths.CopilotNoteHelper(), helper); err != nil {
			return "", err
		}
	}
	launch := c.checkoutHome(paths).launchConfig(copilotCheckouts(copilotRepoConfig(req, paths)), req.ReportedRepos)
	if err = box.WriteFile(ctx, paths.CopilotCheckoutLaunch(), launch); err != nil {
		return "", fmt.Errorf("executor: writing what hands the run's repositories their instructions: %w", err)
	}
	guarded, err := copilotGuard(ctx, box, req, paths, c.policy)
	if err != nil {
		return "", err
	}
	// THE LOGIN READ JUST BEFORE THE FIRST WRITE, after the guard's starts of
	// the box's copilot, so the copy merged is the newest; a file refused
	// still leaves the home untouched.
	login, err := readHomeKept(ctx, box, paths.CopilotConfig())
	if err != nil {
		return "", fmt.Errorf("executor: reading Copilot's config %s: %w", paths.CopilotConfig(), err)
	}
	listed, err := copilottrust.Folders(login)
	if err != nil {
		return "", fmt.Errorf("executor: Copilot's config %s %w", paths.CopilotConfig(), err)
	}
	if len(login) == 0 {
		if err = copilotConfigAstray(ctx, box, paths.CopilotConfig()); err != nil {
			return "", err
		}
	}
	if guarded.memoryOff != "" {
		why := guarded.memoryOff + " sets memory to false, so the run starts without --enable-memory\n"
		if err = box.WriteFile(ctx, paths.CopilotMemoryOff(), []byte(why)); err != nil {
			return "", fmt.Errorf("executor: writing that the person's settings turn Copilot Memory off: %w", err)
		}
	}
	// THE EXTENSION'S CHECKOUT WORK ONLY WHERE IT LOADS: switched off for a run
	// that needs it for nothing else, the run goes on and says so
	// ([copilotExtensionOff]).
	handing := helperErr == nil
	extended := handing && len(guarded.off) == 0
	// THE HELPER SETS THE FOLDERS COPILOT TRUSTS, where it reads the checkout's
	// config; a box without it starts in no checkout and trusts none. The
	// links of an entry are read here only on a direct box, whose files this
	// process sees: no other box keeps one ([copilottrust.Kept]).
	if helperErr != nil {
		config, changed, serr := copilottrust.Set(login, copilottrust.Kept(listed, copilottrust.Run{
			Workspace: sandbox.Workspace(paths.Home), Person: req.Placement == sandbox.Direct}))
		if serr == nil && changed {
			serr = writeHome(ctx, box, paths, paths.CopilotConfig(), config)
		}
		if serr != nil {
			return "", fmt.Errorf("executor: setting the folders Copilot trusts: %w", serr)
		}
	}
	// ASIDE WHERE COPILOT APPLIES NONE OF IT ([copilotSettingsAside]): emptied
	// through a link where it is one, which the put-back above restores.
	if guarded.aside {
		if err = writeHome(ctx, box, paths, paths.CopilotSettings(), nil); err != nil {
			return "", fmt.Errorf("executor: holding Copilot's settings %s aside: %w", paths.CopilotSettings(), err)
		}
	}
	if guarded.asideNote != "" {
		if err = box.WriteFile(ctx, paths.CopilotSettingsAside(), []byte(guarded.asideNote+"\n")); err != nil {
			return "", fmt.Errorf("executor: writing that Copilot's settings are held aside: %w", err)
		}
	}
	system := req.System
	if req.RepoConfig != nil && helperErr == nil {
		system = strings.TrimSpace(system + "\n\n" + copilotRepoConfigInstruction(paths))
	}
	if req.Steer.Set() {
		system = withNoteInstruction(system, c.NoteInstruction())
	}
	if system != "" {
		// THE PERSON'S OWN INSTRUCTIONS STILL LOAD, after the run's, in the one
		// file Copilot reads them from: the script writes both and the
		// checkouts' sections, and puts the home's back as the run ends
		// ([Copilot.checkoutHome]).
		if err = box.WriteFile(ctx, paths.CopilotRunInstructions(), []byte(system)); err != nil {
			return "", fmt.Errorf("executor: writing Copilot's standing instructions: %w", err)
		}
	}
	if helperErr == nil {
		if err = box.WriteFile(ctx, paths.CopilotStoreCheck(), []byte(copilotStoreCheck)); err != nil {
			return "", fmt.Errorf("executor: writing the check of a refused launch: %w", err)
		}
	}
	if handing && !extended {
		if err = box.WriteFile(ctx, paths.CopilotExtensionOff(), []byte(copilotExtensionOff(guarded.off))); err != nil {
			return "", fmt.Errorf("executor: writing why the run's extension hands no checkout: %w", err)
		}
	}
	bridges := crewletServers(req.MCPServers)
	if req.Steer.Set() || req.Limits.MaxTurns > 0 || len(bridges) > 0 || extended {
		// THIS LAUNCH'S OWN KEY, never the session's: a continued session keeps
		// its id across runs, and a state an earlier run left must count nothing.
		settings := copilotExtensionSettings{Cap: req.Limits.MaxTurns, Bridges: bridges,
			State: paths.CopilotNotesState(), Run: uuid.NewString(), Attempt: paths.CopilotAttempt(),
			Ending: paths.CopilotEnding(), GraceMs: sandbox.JobStopGrace.Milliseconds()}
		if extended {
			settings.Helper, settings.Nested = paths.CopilotNoteHelper(), paths.CopilotRepo()+"/nested.json"
			settings.Kept = paths.CopilotRepo() + "/kept"
			settings.Sessions = paths.CopilotHome() + "/" + copilotSessionState
			settings.Armed = paths.CopilotArmed()
			if len(req.GitHubMirrors) > 0 {
				settings.Mapping = copilotMapWatchOf(paths)
			}
		}
		if err := writeCopilotExtension(ctx, box, paths.CopilotExtension()+"/extension.mjs", req.Steer,
			settings); err != nil {
			return "", err
		}
		if f := req.FreshWiring; f != nil {
			fresh := settings
			fresh.Bridges = crewletServers(f.MCPServers)
			if err := writeCopilotExtension(ctx, box, paths.CopilotExtensionFresh(), f.Steer, fresh); err != nil {
				return "", err
			}
		}
	}
	if len(req.MCPServers) == 0 {
		return "", nil
	}
	if err := writeJSON(ctx, box, paths.MCPConfig(), copilotMCPConfig(req.MCPServers)); err != nil {
		return "", fmt.Errorf("executor: writing Copilot's MCP servers: %w", err)
	}
	if f := req.FreshWiring; f != nil {
		if err := writeJSON(ctx, box, paths.MCPConfigFresh(), copilotMCPConfig(f.MCPServers)); err != nil {
			return "", fmt.Errorf("executor: writing Copilot's MCP servers for a new session: %w", err)
		}
	}
	return paths.MCPConfig(), nil
}

// writeCopilotExtension writes the extension with settings, wired to steer's
// notes route where it is set, to file.
func writeCopilotExtension(ctx context.Context, box sandbox.Sandbox, file string, steer sandbox.SteerWiring,
	settings copilotExtensionSettings) error {
	if steer.Set() {
		settings.URL = steer.URL
	}
	source, err := copilotExtension(settings)
	if err != nil {
		return err
	}
	if err := box.WriteFile(ctx, file, []byte(source)); err != nil {
		return fmt.Errorf("executor: writing the Copilot run's notes extension: %w", err)
	}
	return nil
}

// copilotMCPConfig is servers in Copilot's own MCP vocabulary, under
// `mcpServers` ([copilotMCP]).
func copilotMCPConfig(servers map[string]sandbox.MCPServer) map[string]any {
	rendered := make(map[string]any, len(servers))
	for name, s := range servers {
		rendered[name] = copilotMCP(s)
	}
	return map[string]any{"mcpServers": rendered}
}

// copilotMCP is one server as `--additional-mcp-config` reads it (1.0.129): an
// HTTP server `type: http` with its url and headers, a command `type: local`;
// every one with `tools: ["*"]`, since Copilot offers a server only the tools
// it lists; `timeout` in milliseconds where the engine sets a wait (a call is
// cancelled at it, measured). Copilot has no `alwaysLoad`: no server's tools
// were deferred under a provider of the box's own (measured); a hosted model's
// deferral was not measured against GitHub's service.
func copilotMCP(s sandbox.MCPServer) map[string]any {
	var out map[string]any
	if s.Transport == sandbox.TransportHTTP {
		out = map[string]any{"type": string(sandbox.TransportHTTP), "url": s.URL}
		if len(s.Headers) > 0 {
			out["headers"] = s.Headers
		}
	} else {
		out = map[string]any{"type": "local", "command": s.Command, "args": s.Args}
		if len(s.Env) > 0 {
			out["env"] = s.Env
		}
	}
	out["tools"] = []string{"*"}
	if ms := waitMillis(s.CallTimeout); ms > 0 {
		out["timeout"] = ms
	}
	return out
}

// exportsTelemetry: Copilot CLI turns its OpenTelemetry export on where
// OTEL_EXPORTER_OTLP_ENDPOINT is set, and files its spans under
// OTEL_RESOURCE_ATTRIBUTES (`copilot help environment`, 1.0.129).
func (Copilot) exportsTelemetry() bool { return true }

// artifactFiles is the files a Copilot run leaves in its box of its own: a
// fresh session's extension and the notes extension's state beside the work
// directory. Everything in its home (the login, the
// sessions, a person's own settings, instructions, extensions, hooks, MCP
// servers, plugins, skills and agents) is kept, and loads as it would for
// them: the run's settings and instructions are put back to the home's own
// ([Copilot.homeRestore]).
func (Copilot) artifactFiles(p Paths) []string {
	return []string{p.CopilotExtensionFresh(), p.CopilotNotesState(), p.CopilotNotesState() + ".tmp",
		p.CopilotRunInstructions(), p.CopilotNoteHelper(), p.CopilotCheckoutLaunch(),
		p.CopilotRepoInstructions(), p.CopilotAttempt(), p.CopilotStoreCheck(), p.CopilotExtensionOff(), p.CopilotArmed(),
		p.CopilotMemoryOff(), p.CopilotSettingsAside(), p.CopilotEnding(), p.CopilotMapSeen()}
}

// copilotEndHarness is the script's `endharness` ([endHarness]) with the
// engine's end marked before Copilot is signalled: Copilot sends its
// extension SIGTERM as it is ended, and the mark is how the extension tells
// that end from a reload's and stays to refuse the main agent's prompts
// (copilot_steer.js, STOPPED IS STOPPED).
func copilotEndHarness(paths Paths) string {
	return endHarness("{ : > " + shellword.Quote(paths.CopilotEnding()) + "; } 2> /dev/null")
}

var _ homeKeeper = Copilot{}

// homeRestore puts the home's own settings.json back over the run's
// ([putBackHome]) and its checkout home as it was ([checkoutHome.restore]:
// copilot-instructions.md, the copied skills), and drops the skip log no
// script printed ([checkoutHome.dropSkipped]), each whatever came of the
// others ([everyStep]), run by the script as it exits, after it printed that
// log, and by the clear before every run whichever harness it runs.
func (c Copilot) homeRestore(p Paths) string {
	h := c.checkoutHome(p)
	return everyStep(putBackHome(p.CopilotSettings(), p.CopilotHeldSettings(), p.Box, sandbox.HomeLeftSettings), h.restore(), h.dropSkipped())
}

// artifactDirs is the run's own notes extension ([Paths.CopilotExtension]),
// which a later run with neither notes nor a cap must not find, the home's
// other extensions staying beside it; and the guard's scratch home, left only
// where its ask was killed ([Paths.CopilotGuardDir]).
func (Copilot) artifactDirs(p Paths) []string {
	return []string{p.CopilotExtension(), p.CopilotGuardDir(), p.CopilotMirror()}
}

// notesOffWhy is what switches Copilot's reading of notes off once the guard
// passed the run ([copilotGuard]): a policy GitHub serves the account, which no
// file in the box shows, locking extensions or turning --yolo off, or an
// extension Copilot failed to load, which its own log names.
// allowManagedHooksOnly stops no extension on 1.0.129 (measured). A release
// before [copilotFloor] runs nothing.
func (Copilot) notesOffWhy() string {
	return "a policy GitHub serves the account that locks extensions (strictPluginOnlyCustomization) or " +
		"turns --yolo off (disableBypassPermissionsMode), or an extension Copilot failed to load, which its " +
		"own log names"
}

// copilotChargeBytes is the fewest bytes a Copilot session's brief is counted
// at a token: one, the most tokens any estimate can make of n bytes, since
// Copilot's own estimate was not read.
const copilotChargeBytes sandbox.Charge = 1

// sessionTraits is how a relaunch judges a Copilot session, each value the one
// that never under-counts its next request, since Copilot compacts at a share
// of a model window this build cannot read (its catalogue's, behind a
// sign-in). Its box says no point ([Runner.ReadBoxPoint] marks it unread) and
// nothing counts the session, so the relaunch always hands the summarized
// telling, retelling the round's calls from its start.
//   - CallKeyingNone: no reading of the session thins a telling, so every
//     call after the save point is told;
//   - [copilotChargeBytes].
func (Copilot) sessionTraits() sandbox.SessionTraits {
	return sandbox.SessionTraits{CallKeying: sandbox.CallKeyingNone, Charge: copilotChargeBytes}
}
