package executor

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// QwenCodeName is this runner's config name.
const QwenCodeName = "qwen-code"

// QwenCode drives Qwen Code (`qwen`) over ACP, its Agent Client Protocol
// mode, from a helper in the box (qwen_helper.mjs), measured on 0.28.4
// against a stub of an OpenAI-compatible API
// (docs/concepts/code-sandbox.md, "Qwen Code", says what a run does). ACP
// rather than `-p`: only ACP has a mid-run route for a note that Qwen Code
// records out of tool output (craft/drainMidTurnQueue; ruling N3' of #1818).
type QwenCode struct{}

func init() { Register(QwenCode{}) }

// NewQwenCode is a runner driving Qwen Code.
func NewQwenCode() *Runner { return New(QwenCode{}) }

// Name is this runner's config name.
func (QwenCode) Name() string { return QwenCodeName }

// MCPCallCeiling is none: the server's `timeout` carries the bridge's own
// bound ([qwenMCP]), and a 1040-second call under a 1050-second one was
// answered whole (measured on 0.28.4).
func (QwenCode) MCPCallCeiling() time.Duration { return 0 }

// NamesTool is `mcp__<server>__<tool>` (measured on 0.28.4), cut past
// [qwenProviderNameMax].
func (QwenCode) NamesTool(name, server, tool string) bool { return name == mcpToolName(server, tool) }

// ResidentPeak is measured on 0.28.4 (residentpeak.go): MiB at
// one turn, then resuming 16, 64, 128 and 256 MiB of session.
func (QwenCode) ResidentPeak() ResidentPeak { return measuredPeak("0.28.4", 283, 372, 699, 1159, 2045) }

// resumesOnLaunchRoute: measured on 0.28.4 ([launchRouted]): created over ACP
// with OPENAI_BASE_URL at stub A, `session/load` and `session/prompt` with it
// at stub B; all three resumed requests (61873 bytes the first, the first run's
// prompt in each) reached B.
func (QwenCode) resumesOnLaunchRoute() bool { return true }

// Session is the session a Qwen Code run works in ([Harness.Session]): the one
// it continues, or a new one under a uuid minted for it — Qwen Code takes the
// id a new ACP session is created under (session/new's `_meta`
// `qwen-code/sessionId`) and refuses one it already holds
// (session_id_conflict, measured on 0.28.4) — and, for a run that continues
// one, a second uuid for the session it starts instead where its box holds
// that one neither way.
func (QwenCode) Session(req sandbox.RunRequest) Session {
	if req.Resume != "" {
		return Session{ID: req.Resume, Continues: true, Fresh: uuid.NewString(),
			Replaces: req.Carried != nil && req.Carried.Replace}
	}
	return Session{ID: uuid.NewString()}
}

// Script is the run's script: the end protocol (end.go), then the helper as
// the run's harness, reading the brief on stdin ([QwenCode.Output]). An end
// request reaches the helper as SIGTERM, which it answers with
// session/cancel, never passing the signal to Qwen Code (qwen_helper.mjs).
func (QwenCode) Script(req sandbox.RunRequest, session Session, paths Paths, _ string) string {
	return qwenScript(req, session, paths, sandbox.JobStopGrace)
}

// qwenRelease is the Qwen Code release this build drives, its profile's
// executor floor ([runnerFloor]): the newest, whose ACP messages, chat file
// and session/load it was measured against (testdata/qwen/0.28.4). An older
// one is refused at the run's start ([releaseGate]), a newer one runs, and it is
// the oldest whose sessions are continued ([releaseRule]).
func qwenRelease() string { return runnerFloor(QwenCodeName) }

// qwenScript is a Qwen Code run's script, giving its helper stop to go once
// asked to end: the end protocol, the box's release read and gated
// ([releaseGate]), the session named and recorded ([chatSessionGate],
// [Paths.SessionRecord]), the helper run on it, loading a session the run
// continues and creating one it starts, and the session packed to be
// continued in another box ([chatPack]). The session goes on the helper's
// command line, as the gate settles it; an id is no secret.
func qwenScript(req sandbox.RunRequest, session Session, paths Paths, stop time.Duration) string {
	var b strings.Builder
	line := func(text string) { b.WriteString(text + "\n") }
	q := shellword.Quote
	var fresh []freshCopy
	if req.FreshWiring != nil {
		fresh = qwenFreshCopies(paths)
	}
	b.WriteString(endPrologue(paths, stop))
	b.WriteString(endHarness(""))
	// THE RELEASE, read once for the gate, the record and the session's: an
	// older one never runs ([releaseGate]).
	line(releaseRead(QwenCode{}.VersionCommand()))
	line(releaseGate("Qwen Code", qwenRelease()))
	// THE CHECKOUTS' INSTRUCTIONS AND SKILLS, and hk where the helper ran
	// ([qwenCheckoutsGate]).
	b.WriteString(qwenCheckoutsGate(paths))
	// NOTHING OF CREWLET'S OWN SWITCHED OFF by a list no tier undoes
	// ([qwenGuard]), checked before Qwen Code starts; the checkouts' hook
	// switched off only said in the skip log.
	line("qk=" + q(qwenCheckoutsHook) + "; qs=" + q(QwenCode{}.checkoutHome(paths).skipped()))
	line("node " + q(paths.QwenHelper()) + " guard" + qwenGuard(req) +
		` ${hk:+--checkouts "$qk" --skipped "$qs"} < /dev/null || exit 1`)
	b.WriteString(chatSessionGate(session, paths, qwenGate(paths, fresh)))
	// AND THE SEAT'S EARLIER SESSIONS, for its dream, after the gate, which
	// would take one for the box's own copy ([qwenSearched]).
	b.WriteString(qwenSearched(paths, session, req.Memory, req.Env, req.Searched))
	// WHERE THE RUN BEGINS IN ITS SESSION, its lines and their digest
	// ([chatRunStartFrom]), which its notes are confirmed past too: a continued
	// session holds an earlier job's records of notes, which a note of the
	// same text this run is handed was never delivered as.
	line(chatRunStartFrom())
	// AND IN ITS RECORDS OF REQUESTS, wherever this release keeps them
	// ([qwenRequestsFrom]).
	b.WriteString(qwenRequestsFrom())
	// THE USAGE FILE'S SIZE, past which its run's line is read ([qwenUsageBefore]).
	line(qwenUsageBefore(paths))
	// THE RECORD, before the harness starts ([parseSessionRecord]).
	line(`{ printf 'id %s\ncontinued %s\nwhy %s\n' "$s" "$k" "$w"; ` + chatRecordFrom +
		`; printf 'searched %s\nrelease %s\n' "$srch" "$v"; } > ` + q(paths.SessionRecord()))
	line(`printf '%s %s\n' "$s" "$n" > ` + q(paths.QwenRunStart()))
	line(`if [ "$k" = yes ]; then m=load; else m=new; fi`)
	// THE EXTENSIONS THE BOX LACKS, before Qwen Code starts ([qwenExtensionsBring]).
	b.WriteString(endBefore(paths))
	b.WriteString(qwenExtensionsBring(paths))
	// ITS DEBUG LOG KEPT, for its memory recall ([qwenRecallStart]).
	b.WriteString(qwenRecallStart(paths))
	// THE FILE ITS REQUESTS ARE RECORDED IN, named for the count ([qwenPointer]).
	named, unnamed := qwenPointer(paths)
	b.WriteString(named)
	b.WriteString(launchHarness("node "+q(paths.QwenHelper())+" run "+q(paths.QwenHelperConfig())+` "$s" "$m"`, paths))
	b.WriteString(unnamed)
	line(qwenOwn(paths))
	b.WriteString(qwenLost())
	b.WriteString(qwenRecallRead())
	b.WriteString(chatCapture(paths, paths.QwenDir(), QwenCode{}))
	line(`qrestore; trap - EXIT TERM INT HUP`)
	line(`exit "$code"`)
	return b.String()
}

// WHERE A SESSION'S REQUESTS ARE RECORDED IS READ OFF THE BOX, never off its
// release: Qwen Code 0.28.4 writes each as lines of the session's chat file,
// 0.31.0 the same lines in a file beside it and none in the chat file
// (measured). So the count is named whichever of the two the run's first is
// written to ([qwenPointer]), and what the script itself reads of the run's
// requests it reads of both ([qwenNewLines]).

// qwenTelemetryExt ends that file's name, `<session>.telemetry.json` beside
// `<session>.jsonl`: one JSON object a line, whatever the name says.
const qwenTelemetryExt = ".telemetry.json"

// qwenRequestsFrom is the shell, run once the session's chat file "$cf" is gated
// ([chatRunStartFrom]), that sets where the run's own records of requests begin:
// qwtn, the lines of the session's telemetry file, and qwcb, the byte the chat
// file ends at, 1 where there is none.
func qwenRequestsFrom() string {
	return unreadRecordShell + `qwtn=0 qwcb=1; if [ -n "$cf" ]; then qwcb=$(wc -c < "$cf" | tr -d ' '); qwf=${cf%.jsonl}` +
		qwenTelemetryExt + `; ! crplain "$qwf" || qwtn=$(wc -l < "$qwf" | tr -d ' '); fi` + "\n"
}

// qwenPointer is the [watcher] that names in [Paths.CountRecord], for the count
// ([qwenChatRecord]), the file the run's requests are recorded in and its lines
// as the run began: the telemetry file once it holds another, else the chat
// file, as [qwenLocate] finds it, once it gained such a record. A request's
// start is recorded as it is sent, before its answer. A run whose harness is
// over and recorded none made none, and its chat file is named.
func qwenPointer(paths Paths) (start, stop string) {
	pointer := shellword.Quote(paths.CountRecord())
	start, stop = watcher("qwp", `while ! gone $$; do if qwname; then break; fi; sleep 0.1; done; `+
		watcherIdle)
	return `qwname() { ` + qwenOwn(paths) + `; [ -n "$cf" ] || return 1; qwf=${cf%.jsonl}` + qwenTelemetryExt + ` qwl=$qwtn
if ! crplain "$qwf" || [ "$(wc -l < "$qwf" | tr -d ' ')" = "$qwl" ]; then qwf=$cf qwl=$n
[ -n "${1-}" ] || [ "$(tail -c +"$qwcb" "$cf" | grep -a -c '"subtype":"ui_telemetry"')" != 0 ] || return 1; fi
printf '%s\n%s\n' "$qwf" "$qwl" > ` + pointer + `.next && mv -f ` + pointer + `.next ` + pointer + `; }
` + start, stop + `[ -s ` + pointer + ` ] || qwname over || :` + "\n"
}

// qwenNewLines is the shell function qwnew: the lines the session's chat file
// (cf, [qwenLocate]) gained past those it held as the run began (n,
// [chatRunStartFrom]), then those its telemetry file did (past qwtn,
// [qwenRequestsFrom]), saying one of the two it cannot read.
const qwenNewLines = `qwnew() { [ -n "$cf" ] || return 0; ! crrecord "$cf" || crpast "${n:-0}" "$cf"; echo
qwf=${cf%.jsonl}` + qwenTelemetryExt + `; ! crrecord "$qwf" || crpast "${qwtn:-0}" "$qwf"; }
`

// qwenLost is the part of a run's script that reads, once its harness is over,
// the run's records of its requests ([qwenNewLines]) for one Qwen Code lost and
// sent again, the main agent's or a subagent's: an `api_error` record naming no
// `status_code` whose prompt a later request is started for, its connection
// made. Its notifications end a lost request and a refused one alike (measured
// on 0.28.4). A record's own text escapes its quotes, so none matches. It reads
// there too for a request with no answer ([qwenUnanswered]).
func qwenLost() string {
	q := shellword.Quote
	const id = `function id(k) { return match($0, "\"" k "\":\"[^\"]*\"") ? substr($0, RSTART + length(k) + 4, RLENGTH - length(k) - 5) : "" } `
	return unreadRecordShell + lostRequestShell + qwenNewLines + `qwnew | awk ` +
		q(id+`/`+unreadRecordERE+`/ { print } `+
			`/"event.name":"qwen-code.api_error"/ && !/"status_code":/ && !/ECONNREFUSED|ENOTFOUND|EAI_AGAIN/ { lost[id("prompt_id")] = 1 } `+
			`/"event.name":"request_lifecycle"/ && /"phase":"started"/ && (id("promptId") in lost) { print "lost" }`) +
		` | crlost '^lost$'` + "\n" + `qwnew 2> /dev/null | ` + qwenUnanswered + "\n"
}

// qwenUnanswered reads those records for a request begun and not ended, or ended
// `cancelled` ([unansweredMark]). THE STREAM SHOWS NONE OF A SUB-AGENT'S THAT
// WORKS IN THE BACKGROUND, the records each one (measured on 0.28.4).
var qwenUnanswered = `awk ` + shellword.Quote(
	`/^[{].*"kind":"request",.*"event.name":"request_lifecycle"/ && match($0, /"executionId":"[^"]*"/) { i = substr($0, RSTART, RLENGTH); `+
		`if (/"phase":"started"/) o[i] = 1; else if (!/"outcome":"cancelled"/) delete o[i] } `+
		`END { for (i in o) u = 1; if (u) print "\n" `+awkString(unansweredMark)+` }`)

// Output is the helper's stream on stdout, which is also the result: the
// session/update lines Qwen Code sent and the helper's own, ending with how
// the turn ended ([qwenEndEvent]); the brief goes on stdin. Unset is what
// would move what the run depends on (each measured on 0.28.4): another home
// (QWEN_HOME, QWEN_RUNTIME_DIR) hides the settings and the session from the
// helper, QWEN_CODE_UNATTENDED_RETRY retries a refused request for up to six
// hours, and QWEN_CODE_SAFE_MODE switches every hook off ([claudeSwitchesOff]).
// A `.env` or a settings `env` turning safe mode on is refused where it takes
// effect ([qwenGuard]); the prompt's variables are pinned ([QwenCode.Pins]).
func (QwenCode) Output(paths Paths) Output {
	return Output{Stdout: paths.Result(), Events: true, BriefOnStdin: true,
		Unset: []string{"QWEN_HOME", "QWEN_RUNTIME_DIR", "QWEN_CODE_UNATTENDED_RETRY", "QWEN_CODE_SAFE_MODE"}}
}

// qwenDashScope is the endpoint Qwen Code's OpenAI-compatible sign-in sends a
// key to when OPENAI_BASE_URL names none (measured on 0.28.4).
const qwenDashScope = "https://dashscope.aliyuncs.com/compatible-mode/v1"

// Pins are what a run needs whatever the image says (measured on 0.28.4):
// the run's text in place of Qwen Code's opening identity sentence, the rest
// of its prompt kept (QWEN_SYSTEM_IDENTITY_MD); the entry's model as
// OPENAI_MODEL, for a `qwen` the run starts itself (its own is on it by flag,
// [qwenHelperConfig.Model]); and, set whatever the entry names, since Qwen Code
// fills each variable its environment lacks from an `.env` file, the variables
// that move the key or replace the prompt: OPENAI_BASE_URL the entry's or Qwen
// Code's own (its subscription sign-in reads none), the prompt files off, the
// run's settings as its system tier ([Paths.QwenSettings]) with the list of
// directories it trusts ([Paths.QwenTrusted]), and its managed memory in a
// directory of its own, keyed by the working directory however a `.git` above
// it lies (s0-qwen16, s0-qwen18; [qwenProjectKey]).
func (QwenCode) Pins(_ context.Context, req sandbox.RunRequest, paths Paths) []Pinned {
	pins := []Pinned{{Name: "QWEN_SYSTEM_IDENTITY_MD", Value: paths.System()},
		{Name: "QWEN_SYSTEM_MD", Value: "false"}, {Name: "QWEN_WRITE_SYSTEM_MD", Value: "false"},
		{Name: "OPENAI_BASE_URL", Value: cmp.Or(req.Env["OPENAI_BASE_URL"], qwenDashScope)},
		{Name: "QWEN_CODE_SYSTEM_SETTINGS_PATH", Value: paths.QwenSettings()},
		{Name: "QWEN_CODE_TRUSTED_FOLDERS_PATH", Value: paths.QwenTrusted()},
		{Name: qwenMemoryBase, Value: paths.QwenMemoryDir()},
		{Name: "QWEN_CODE_MEMORY_PROJECT_SCOPE", Value: "workspace"}}
	if req.Model != "" {
		pins = append(pins, Pinned{Name: "OPENAI_MODEL", Value: req.Model})
	}
	return pins
}

// routing answers [router] with the endpoint [QwenCode.Pins] fills from the
// entry's env.
func (QwenCode) routing() []routeVar { return routes(roleEndpoint, "OPENAI_BASE_URL") }

// Events is a new decoder for one stream ([qwenEvents]).
func (QwenCode) Events() Decoder { return &qwenEvents{} }

// Parse decodes a whole stream: the result of a run whose result is its
// stream.
func (QwenCode) Parse(stdout []byte) sandbox.Result { return decodeAll(&qwenEvents{}, stdout) }

// readsCommands marks Qwen Code as running a prompt that begins with `/` as one
// of its commands (`/init` wrote a QWEN.md over ACP, measured on 0.28.4).
func (QwenCode) readsCommands() {}

var (
	_ artifactHolder    = QwenCode{}
	_ artifactDirHolder = QwenCode{}
	_ finisher          = QwenCode{}
)

// artifactFiles is what a Qwen Code run leaves in a box beside the shared
// artefacts ([artifactHolder]): its settings ([Paths.QwenSettings], in its
// work directory, never the home's own), which hold its key, Crewlet's
// defaults, the helper, the hold client it imports and its configuration, a
// fresh session's copies of both, where the run began in its session, and the
// record of its dream's sessions while it is written. The
// defaults outlive no launch: each writes them anew, and the helper merges a
// box's own into them from that box's file, not from an earlier merge.
func (QwenCode) artifactFiles(p Paths) []string {
	return []string{p.QwenSettings(), p.QwenSettings() + ".fresh", p.QwenSystemDefaults(), p.QwenHelper(),
		p.HoldClient(), p.QwenHelperConfig(), p.QwenHelperConfig() + ".fresh", p.QwenRunStart(), p.QwenUsageBefore(),
		p.QwenNoteHelper(), p.QwenCheckoutLaunch(), p.QwenCheckoutSections(), p.QwenContextFile(),
		p.QwenDreamNext(), p.QwenTrusted(), p.qwenPointSettings()}
}

// artifactDirs is the directories a Qwen Code run leaves of its own
// ([artifactDirHolder]), removed whole: its skills, its checkouts'
// instructions, the home its kept settings were asked about in and those its
// extensions were fetched in.
func (QwenCode) artifactDirs(p Paths) []string {
	return []string{p.QwenSkills(), p.QwenInstructions(), p.qwenAskedHome(), p.qwenExtensionsDir()}
}

// WriteConfig writes what a run's helper and harness read: the run's system
// text, the helper and its configuration, the run's settings
// ([Paths.QwenSettings]) and its skills, all in its work directory, so the
// home is the person's and the image's as it stands. It returns "": Qwen Code
// finds its settings by a variable, and the helper hands it no MCP servers.
func (q QwenCode) WriteConfig(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, _ Session,
	paths Paths) (string, error) {
	box = homeFiles(box)
	system := req.System
	if req.Steer.Set() {
		system = withNoteInstruction(system, q.NoteInstruction())
	}
	files := map[string][]byte{
		paths.mcpStart():   []byte(pidScript),
		paths.System():     []byte(system),
		paths.QwenHelper(): qwenHelperScript,
		paths.HoldClient(): holdClient,
	}
	// A FRESH WIRING THAT CHANGES WHAT THE RUN IS WIRED FOR would need settings
	// the script did not choose, so it is refused, before anything touches the
	// box.
	if f := req.FreshWiring; f != nil && (f.Steer.Set() != req.Steer.Set() || f.SkillLoads.Set() != req.SkillLoads.Set()) {
		return "", errors.New("executor: the run's two wirings, for the session it continues and for " +
			"one of its own, are not wired alike, so the run cannot be wired to whichever session its " +
			"box starts")
	}
	for _, s := range req.Skills {
		file, fileErr := skillFile(qwenSkillName(s), s.Description, s.Body)
		if fileErr != nil {
			return "", fileErr
		}
		files[paths.QwenSkills()+"/"+qwenSkillName(s)+"/SKILL.md"] = file
	}
	// THE NOTE HELPER'S WRITE IS THE FIRST COMMAND, after every refusal above.
	helped, err := writeQwenCheckouts(ctx, box, req, paths)
	if err != nil {
		return "", err
	}
	// MEMORY ON BUT WHERE ITS PATH IS TOO LONG TO KEY ([qwenMemoryFits]).
	realpath, err := boxWorkspace(ctx, box, paths)
	if err != nil {
		return "", err
	}
	memory := qwenMemoryFits(realpath)
	defaults, err := json.MarshalIndent(qwenDefaults(), "", "  ")
	if err != nil {
		return "", fmt.Errorf("executor: rendering Qwen Code's defaults: %w", err)
	}
	files[paths.QwenSystemDefaults()] = defaults
	if err = qwenWired(files, req, paths, paths.QwenSettings(), paths.QwenHelperConfig(), helped, memory); err != nil {
		return "", err
	}
	// AND THE SAME FILES UNDER THE JOB'S OTHER BRIDGE TOKEN, for a session the
	// script starts in place of the continued one, beside the first
	// ([sandbox.RunRequest.FreshWiring], [chatSessionGate]).
	if f := req.FreshWiring; f != nil {
		rewired := req
		rewired.MCPServers, rewired.Steer, rewired.SkillLoads, rewired.Hold = f.MCPServers, f.Steer, f.SkillLoads, f.Hold
		if err = qwenWired(files, rewired, paths, paths.QwenSettings()+".fresh",
			paths.QwenHelperConfig()+".fresh", helped, memory); err != nil {
			return "", err
		}
	}
	for _, path := range slices.Sorted(maps.Keys(files)) {
		if err = box.WriteFile(ctx, path, files[path]); err != nil {
			return "", fmt.Errorf("executor: writing %s for Qwen Code: %w", path, err)
		}
	}
	return "", nil
}

// qwenWired puts into files the two files of req's wiring: its settings, at
// settingsPath, and its helper's configuration, at helperPath.
func qwenWired(files map[string][]byte, req sandbox.RunRequest, paths Paths, settingsPath, helperPath string,
	helped, memory bool) error {
	helper, err := json.Marshal(qwenHelperConfigOf(req, paths))
	if err != nil {
		return fmt.Errorf("executor: rendering the Qwen Code helper's configuration: %w", err)
	}
	settings, err := json.MarshalIndent(qwenSettings(req, paths, helped, memory), "", "  ")
	if err != nil {
		return fmt.Errorf("executor: rendering Qwen Code's settings: %w", err)
	}
	files[helperPath], files[settingsPath] = helper, settings
	return nil
}

// qwenSkillName is the name a run's skill is written and listed under:
// [sandbox.Skill.Listed] with its colon a dash, a name of the shape Qwen Code
// was measured listing and loading (0.28.4); the helper maps it back as it
// reports a load.
func qwenSkillName(s sandbox.Skill) string { return sandbox.SkillNamespace + "-" + s.Name }

// qwenDenied is every tool of Qwen Code's a headless run must not reach,
// each removed outright by `permissions.deny` (measured under ACP on 0.28.4:
// none offered): ask_user_question, which asks nobody, and plan mode, which
// stops the run to wait for an approval nobody gives.
//
// NOT `agent`: a seat fans out with its harness's own subagents. What that
// costs is a note's wait: Qwen Code asks for notes only between the main
// agent's tool batches, never inside a subagent's loop, so a note handed to
// the run waits while a subagent runs. Its requests are the run's
// ([qwenEvents.Requests]).
var qwenDenied = []string{"ask_user_question", "enter_plan_mode", "exit_plan_mode"}

// qwenSettings is the run's settings, Qwen Code's system tier ([Paths.QwenSettings]): the key, read by the OpenAI
// sign-in (OPENAI_API_KEY stays in the run's environment too); every MCP server, each tool offered from the start
// ([qwenMCP]); off: Qwen Code's own co-author trailer (the run's git hook credits a commit), the follow-up
// suggestion, usage statistics and the update check; managed memory on, its requests counted off the usage file
// ([markTotal]), off where its path is too long to key ([qwenMemoryFits]); the chat file kept, since a note is
// confirmed by its record there; the tools denied ([qwenDenied]); the round cap, as model.maxSessionTurns; the run's
// skills beside every other level's, with the hook reporting each load; and trust in directories off, until the
// helper switches it on (qwen_helper.mjs, trustStart). The dream and the skill review are Crewlet's
// defaults ([qwenDefaults]), for a home or a repository to decide.
func qwenSettings(req sandbox.RunRequest, paths Paths, helped, memory bool) map[string]any {
	settings := map[string]any{
		"general": map[string]any{
			"gitCoAuthor":      map[string]any{"commit": false, "pr": false},
			"enableAutoUpdate": false,
			"chatRecording":    true,
		},
		// MANAGED MEMORY AT THIS TIER, which outranks the home's and a
		// checkout's .qwen/settings.json: on, the store the seat's memory is
		// carried in, or off where its key would end the session. Its
		// extraction's, recall's, the dream's and the skill review's requests
		// are counted off the usage file (measured on 0.28.4 and 0.30.9,
		// testdata/qwen/<release>/dream/measured.json). Structured recall and
		// team memory are not stated here: Qwen Code has both off by default,
		// and a person's setting for either stands.
		"memory": map[string]any{"enableManagedAutoMemory": memory},
		// No follow-up suggestion: over ACP, 0.28.4 sends one more request
		// after a finished turn to suggest the user's next prompt, whose
		// counts no session/update carries (measured against the stub).
		"ui":          map[string]any{"enableFollowupSuggestions": false},
		"privacy":     map[string]any{"usageStatisticsEnabled": false},
		"permissions": map[string]any{"deny": qwenDenied},
		// NO TIMER OF ITS OWN ON A CALL, which gives up one that has said nothing
		// for five minutes, or for as long as the home's settings have it, however
		// long the server may take (measured on 0.35.1, read on 0.28.4): each
		// server's `timeout` holds its calls ([qwenMCP]), and ten minutes those of
		// one that states none (read).
		"mcp": map[string]any{"toolIdleTimeoutMs": 0},
		// A SUBAGENT ANSWERS INLINE UNLESS ITS CALL ASKS FOR THE BACKGROUND,
		// where the run waits for it to report (qwen_helper.mjs, settle).
		"agents": map[string]any{"defaultBackground": false},
		// A 429 reaches the run's end in about a minute (seven attempts, the
		// SDK's own backoff), as the text phases set it (the qwen-code
		// profile): Qwen Code's own policy holds a refused request for most
		// of an hour.
		"model": map[string]any{"generationConfig": map[string]any{"maxRetries": 0}},
	}
	// THE RUN'S ROUND CAP, as Qwen Code caps a session's model requests: at
	// the cap the turn ends with ACP's stopReason max_turn_requests (measured
	// on 0.28.4: a cap of 2 and of 3 ended after 2 and 3 requests, a run done
	// in 3 under a cap of 5 ended end_turn). A run is a session of its own, so
	// the session's count is the run's.
	if req.Limits.MaxTurns > 0 {
		settings["model"].(map[string]any)["maxSessionTurns"] = req.Limits.MaxTurns
	}
	// NOT LEFT TO THE HOME'S SETTINGS: with it on there, and no list naming the
	// directory a run starts in, a run had neither its tools nor its documents
	// (measured, 0.28.4 and 0.35.1).
	security := map[string]any{"folderTrust": map[string]any{"enabled": false}}
	if key := req.Env["OPENAI_API_KEY"]; key != "" {
		security["auth"] = map[string]any{"apiKey": key}
	}
	settings["security"] = security
	if len(req.MCPServers) > 0 {
		servers := make(map[string]any, len(req.MCPServers))
		for name, s := range req.MCPServers {
			if s.Transport == sandbox.TransportStdio {
				s.Command, s.Args = "/bin/sh", slices.Concat([]string{paths.mcpStart(), paths.mcpServerPid(name), s.Command}, s.Args)
			}
			servers[name] = qwenMCP(s)
		}
		settings["mcpServers"] = servers
	}
	// THE CHECKOUTS' INSTRUCTIONS FROM A DIRECTORY OF THE RUN'S OWN
	// ([Paths.QwenInstructions]), read after the home's context file at a start, a
	// resume and after a compaction (measured on 0.31.1). Qwen Code unions the
	// directories across its tiers, so one a person's settings list has its context
	// files read too.
	if helped {
		settings["context"] = map[string]any{"includeDirectories": []string{paths.QwenInstructions()},
			"loadFromIncludeDirectories": true}
	}
	// THE RUN'S SKILLS BESIDE EVERY OTHER LEVEL'S: Qwen Code unions skill
	// directories across its tiers, so the home's own stay listed.
	var used []any
	if len(req.Skills) > 0 {
		settings["skills"] = map[string]any{"directories": []string{paths.QwenSkills()}}
		used = append(used, qwenHook("skill", qwenSkillReport(paths)))
	}
	if helped {
		used = append(used, qwenHook("", qwenCheckoutsReport(paths)))
	}
	if len(used) > 0 {
		settings["hooks"] = map[string]any{"PostToolUse": used}
	}
	return settings
}

// qwenHook is the PostToolUse entry that runs command after each call of the tool
// matcher names, "" for every tool.
func qwenHook(matcher, command string) map[string]any {
	return map[string]any{"matcher": matcher, "hooks": []any{map[string]any{
		"type": "command", "timeout": int(qwenHookTimeout / time.Second), "command": command}}}
}

// qwenSkillReport is the command of the run's hook on the tool that loads its
// skills, the helper's.
func qwenSkillReport(paths Paths) string {
	return "node " + shellword.Quote(paths.QwenHelper()) + " skill " + shellword.Quote(paths.QwenHelperConfig())
}

// qwenHookTimeout bounds one firing of the skill hook, in Qwen Code's whole
// seconds: the ten a hook is given in every runner, far past one POST to the
// skill route; Qwen Code goes on past a hook it kills.
const qwenHookTimeout = 10 * time.Second

// qwenDefaults is Crewlet's defaults for a run ([Paths.QwenSystemDefaults]),
// below the home's and the working directory's settings, so an explicit
// setting there wins as in a person's own session (measured on 0.28.4 and
// 0.30.9, testdata/qwen/<release>/dream/measured.json): the dream on, as their
// own default has it, and the skill review on, unconfirmed. Both default
// enableAutoSkill off and autoSkillConfirm on (read, each bundle's
// DEFAULT_QWEN_MEMORY_SETTINGS), and a confirmed review stages its skills
// under .qwen/pending-skills for a person who never answers a headless run.
func qwenDefaults() map[string]any {
	return map[string]any{"memory": map[string]any{"enableManagedAutoDream": true, "enableAutoSkill": true,
		"autoSkillConfirm": false}}
}

// qwenMCP is one server in Qwen Code's settings vocabulary: `httpUrl` and
// `headers` for streamable HTTP (`url` is its SSE form, which never
// connected), `command`, `args` and `env` for stdio; `timeout` in
// milliseconds where the engine sets a wait, so a question the seat parks on
// is held to the engine's hold rather than Qwen Code's ten minutes; and
// `alwaysLoadTools` for a server whose tools are offered on every request,
// which 0.28.4 otherwise hides behind its tool search (a request offered
// tool_search and tool_call, none of the server's tools; measured).
func qwenMCP(s sandbox.MCPServer) map[string]any {
	var out map[string]any
	if s.Transport == sandbox.TransportHTTP {
		out = map[string]any{"httpUrl": s.URL}
		if len(s.Headers) > 0 {
			out["headers"] = s.Headers
		}
	} else {
		out = map[string]any{"command": s.Command, "args": s.Args}
		if len(s.Env) > 0 {
			out["env"] = s.Env
		}
	}
	if ms := waitMillis(s.CallTimeout); ms > 0 {
		out["timeout"] = ms
	}
	if ms := waitMillis(s.StartTimeout); ms > 0 {
		out["discoveryTimeoutMs"] = ms
	}
	if s.AlwaysLoaded {
		out["alwaysLoadTools"] = true
	}
	return out
}

// qwenHelperConfig is what the helper reads ([Paths.QwenHelperConfig]).
type qwenHelperConfig struct {
	// AuthType is the sign-in Qwen Code is started with (`--auth-type`), Model
	// the model it is started with and a session it loads is put on, "" for none.
	AuthType string `json:"authType"`
	Model    string `json:"model,omitempty"`
	// QwenHome is where Qwen Code records the session.
	QwenHome string `json:"qwenHome"`
	// Record is the run's record of its session, and FreshBrief the brief of a
	// run that starts one: what the helper says, and tells the agent, where Qwen
	// Code lost part of the session it loads.
	Record     string `json:"record"`
	FreshBrief string `json:"freshBrief"`
	// Servers are the run's MCP servers, waited for before the prompt; Bridge
	// is the one without which the run is not started.
	Servers []string `json:"servers"`
	Bridge  string   `json:"bridge,omitempty"`
	// BridgeURL is the only address Bridge may be served from: Qwen Code
	// 0.28.4 merges servers by name, a system or repository settings file's
	// over the home's, so another `crewlet` would serve the bridge's names
	// unseen. Its status answer gives the connected server's configuration
	// and origin, which the helper holds to this before the prompt (its
	// `mcp__<server>__<tool>` grammar lets no other name take a bridge
	// tool's, [harnessprofile.BridgeToolName]).
	BridgeURL string `json:"bridgeURL,omitempty"`
	MCPWaitMs int64  `json:"mcpWaitMs"`
	// Starts is how the helper waits for each server with a start limit; any
	// other, the bridge among them, is given MCPWaitMs.
	Starts map[string]qwenStart `json:"starts,omitempty"`
	// Notes is the run's notes route, Skills its skill route, each "" for none.
	Notes     string `json:"notes,omitempty"`
	Skills    string `json:"skills,omitempty"`
	Namespace string `json:"namespace"`
	// Kept is where the helper adds each note a hook kept from the model, a
	// `kept <inbox id>` line past where the run began ([Paths.QwenRunStart]).
	Kept string `json:"kept"`
	// Hold is where the helper asks the engine how the run ends, nil for a
	// run that asks nothing ([holdSettings]); TurnCap the run's cap on its
	// model requests (0 none), off which the helper tells the steps left: a
	// report's, and whether a turn Qwen Code opens itself has enough.
	Hold    *holdSettings `json:"hold,omitempty"`
	TurnCap int           `json:"turnCap,omitempty"`
	// Defaults is Crewlet's defaults file ([Paths.QwenSystemDefaults]), which
	// the helper hands Qwen Code under the keys of a defaults file the box
	// names itself (QWEN_CODE_SYSTEM_DEFAULTS_PATH), 0.28.4 reading only one.
	Defaults string `json:"defaults"`
	// Checkouts is where a launch records the directories of the workspace it found
	// to be a repository's checkout ([Paths.memoryCheckouts]): a run that starts in
	// one trusts no directory's hooks (the helper's trustStart).
	Checkouts string `json:"checkouts"`
	// Extensions is how the helper has Qwen Code install the extensions the box lacks
	// ([qwenExtensionsBring]).
	Extensions qwenFetch `json:"extensions"`
	// MemoryChainMs and MemoryAnswerMs make the helper's bound on its wait for
	// memory's own agents past the turn, with Qwen Code's own limit on them
	// ([qwenMemoryChain], [qwenMemoryAnswer]).
	MemoryChainMs  int64 `json:"memoryChainMs"`
	MemoryAnswerMs int64 `json:"memoryAnswerMs"`
	// MemoryExtractMs is the helper's bound on its wait for an extraction Qwen
	// Code makes as a plain request, its own limit unset ([qwenMemoryExtract]).
	MemoryExtractMs int64 `json:"memoryExtractMs"`
	// Rewriting is the notes structured recall is to rewrite ([qwenNotesWaiting]),
	// which the helper waits for as the turn ends, NoteRewriteMs past the last one
	// done ([qwenNoteRewrite]).
	Rewriting     qwenWaiting `json:"rewriting,omitzero"`
	NoteRewriteMs int64       `json:"noteRewriteMs"`
	// PassIdleMs and PassRetryMs are how long after an agent's last request it
	// is taken as done, the request answered ([qwenPassIdle]) or failed
	// ([qwenPassRetry]); PassBoundMs the most that wait may be ([qwenPassBound])
	// and PassExitMs the room past it ([qwenPassExit]); Finishing and PassesEnded
	// where the helper says the wait began ([Paths.Finishing]) and how each pass
	// ended ([Paths.PassesEnded]).
	PassIdleMs  int64  `json:"passIdleMs"`
	PassRetryMs int64  `json:"passRetryMs"`
	PassBoundMs int64  `json:"passBoundMs"`
	PassExitMs  int64  `json:"passExitMs"`
	Finishing   string `json:"finishing"`
	PassesEnded string `json:"passesEnded"`
	// LimitRecordMs is how long the helper waits for the record of the request a
	// 429 failed the turn on ([qwenLimitRecord]).
	LimitRecordMs int64 `json:"limitRecordMs"`
}

// qwenMCPWait bounds the wait for the bridge to connect before the run's prompt
// goes in, each other server's wait being its own limit's (Starts): it
// connected 0.3 s after session/new (measured on 0.28.4), and sixty seconds is
// the least an OpenCode run gives the same bridge (openCodeMCPWait), short of
// holding a seat for a bridge that is not coming.
const qwenMCPWait = 60 * time.Second

// qwenStart is how the helper waits for one server to start: WaitMs at the
// most, and no longer than the process whose id is in the file Pid runs, "" for
// a server at an address.
type qwenStart struct {
	WaitMs int64  `json:"waitMs"`
	Pid    string `json:"pid,omitempty"`
}

// qwenStartMost is the most Qwen Code gives a server to start, whatever its
// discoveryTimeoutMs says (read: 0.35.0's clamp), and qwenStartRoom the time
// past a server's limit for Qwen Code to begin its start and to say it is
// connected (0.5 s, measured on 0.35.1).
const (
	qwenStartMost = 5 * time.Minute
	qwenStartRoom = 2 * time.Second
)

// qwenMemoryChain is the longest Qwen Code's memory agents run past the turn,
// which a closed stdin cuts off (measured on 0.28.4 and 0.30.9), where its
// memory.agentTimeoutMinutes is unset: each agent's own limit is its
// maxTimeMinutes default (read: 0.28.4's chunk-SDZQBXJZ.js, 0.30.9's
// chunk-2C6M7G4D.js), the extraction's and the skill review's 2
// (DEFAULT_AUTO_SKILL_TIMEOUT_MS), the dream's and the user dream's 5
// (MAX_TIME_MINUTES); they run side by side (measured), but an extraction that
// writes user memory starts the user dream as it ends (runExtract,
// scheduleUserDream), so 2 + 5. The helper takes 2T for a limit T set, and
// [qwenPassBound] for 0, Qwen Code's none (qwen_helper.mjs, memoryBoundMs).
const qwenMemoryChain = 7 * time.Minute

// qwenMemoryExtract is the longest an extraction runs that Qwen Code makes as a
// plain request of its own, which no update announces, where its
// memory.agentTimeoutMinutes is unset (read: 0.32.0's getExtractTimeoutMs). ITS OWN
// LIMIT AND NO LESS: one the run did not wait for is lost, and 2 s, the wait for an
// agent to start, lost every one a real model took longer over. One that failed ends
// the wait where the helper can tell (qwen_helper.mjs, extracted). A run whose
// extraction Qwen Code skipped, short of memory, is held for all of it, since nothing
// tells: its answer is out by then, and a message that waits ends it after 30 s.
const qwenMemoryExtract = 2 * time.Minute

// qwenLimitRecord is how long a turn that failed on a 429 waits for Qwen Code's
// record of that request, which alone tells a spent account from a passing rate
// limit. It came 2 to 10 ms after the answer where it came late (measured on
// 0.31.1): a hundred times that, on a run that is over and failed anyway.
const qwenLimitRecord = time.Second

// qwenPassIdle is how long after its last request was answered an agent of Qwen
// Code's memory is taken as done, its end being told nowhere. What lies between
// two is a local tool, 0.36 s at most (measured over 38 runs on 0.28.4 and
// 0.30.9), or a dream's search of all the sessions a launch hands it, 1.7 s at
// most over 256 MiB read from disk for ONE search a command, each more in it
// adding its own (measured on 0.28.4 and 0.31.0, a word on every line). The
// conversation's next message waits this out, so room on a
// slower box and no more.
const qwenPassIdle = 5 * time.Second

// qwenPassRetry is [qwenPassIdle] after a request that failed, which Qwen Code
// may send again: a 429 after 15, 30 and then 60 s and up to a quarter more, any
// other after 30 s or so at most, a stream limited on its way after 60 s first
// (read: 0.30.9's HTTP_429_ESTABLISHMENT_MAX_DELAY_MS, DEFAULT_RETRY_OPTIONS,
// RATE_LIMIT_RETRY_OPTIONS). That last one's later waits, up to five minutes,
// cut the pass: an account limited that long loses it until the next one.
const qwenPassRetry = 90 * time.Second

// qwenPassBound is the most a box's own limit on Qwen Code's memory agents may
// hold its passes to: the hour after which Qwen Code itself takes a dream's
// lock for a dead dream's (read: 0.30.9's DREAM_LOCK_STALE_MS), so none it
// still counts as alive is cut. A box nobody waits on needs some end.
const qwenPassBound = time.Hour

// qwenPassExit is the room past the wait's bound for the helper to record how
// the passes ended and Qwen Code to go: the ten seconds it is given to exit
// (qwen_helper.mjs, exitWaitMs), three times over for a busy box, so the
// engine's bound never ends a helper that is ending itself.
const qwenPassExit = 30 * time.Second

// passBound implements [finisher].
func (QwenCode) passBound() time.Duration { return qwenPassBound + qwenPassExit }

// qwenMemoryAnswer is room past an agent's limit for its last request's
// answer, which the limit does not cut short. A request cut off by the bound
// is marked interrupted.
const qwenMemoryAnswer = 30 * time.Second

// qwenNoteRewrite is how long past the last note structured recall rewrote, or
// past the turn, the helper waits for the next: one rewrite, whose refused answer
// Qwen Code asks for once more (read: 0.30.9's runMemoryMetadataMigration), each
// answer given [qwenMemoryAnswer]. At 8 s a rewrite a run that waited for none got
// none of three done, in every box again (measured on 0.28.4 and 0.31.0). A note
// never rewritten costs every turn this once, so it is one rewrite and no more.
const qwenNoteRewrite = 2 * qwenMemoryAnswer

// qwenHelperConfigOf is req's [qwenHelperConfig].
func qwenHelperConfigOf(req sandbox.RunRequest, paths Paths) qwenHelperConfig {
	c := qwenHelperConfig{
		AuthType:   qwenSignIn(req.Env),
		Model:      req.Model,
		QwenHome:   paths.QwenDir(),
		Record:     paths.SessionRecord(),
		FreshBrief: paths.FreshBrief(),
		Servers:    slices.Sorted(maps.Keys(req.MCPServers)),
		MCPWaitMs:  qwenMCPWait.Milliseconds(),
		Namespace:  sandbox.SkillNamespace,
		Kept:       paths.QwenRunStart(),
		Defaults:   paths.QwenSystemDefaults(),
		Checkouts:  paths.memoryCheckouts(),
		Extensions: qwenFetch{Dir: paths.qwenExtensionsDir(), AtOnce: qwenExtensionsAtOnce,
			BoundMs: qwenExtensionsFetch.Milliseconds()},
		MemoryChainMs:   qwenMemoryChain.Milliseconds(),
		MemoryAnswerMs:  qwenMemoryAnswer.Milliseconds(),
		MemoryExtractMs: qwenMemoryExtract.Milliseconds(),
		Rewriting:       qwenNotesWaiting(req.Memory, req.Env, paths.Home),
		NoteRewriteMs:   qwenNoteRewrite.Milliseconds(),
		PassIdleMs:      qwenPassIdle.Milliseconds(),
		PassRetryMs:     qwenPassRetry.Milliseconds(),
		PassBoundMs:     qwenPassBound.Milliseconds(),
		PassExitMs:      qwenPassExit.Milliseconds(),
		LimitRecordMs:   qwenLimitRecord.Milliseconds(),
		Finishing:       paths.Finishing(),
		PassesEnded:     paths.PassesEnded(),
	}
	for name, s := range req.MCPServers {
		limit := min(s.StartTimeout, qwenStartMost)
		if limit <= 0 || s.AlwaysLoaded {
			continue
		}
		if c.Starts == nil {
			c.Starts = map[string]qwenStart{}
		}
		start := qwenStart{WaitMs: (limit + qwenStartRoom).Milliseconds()}
		if s.Transport == sandbox.TransportStdio {
			start.Pid = paths.mcpServerPid(name)
		}
		c.Starts[name] = start
	}
	if bridge, ok := req.MCPServers[config.ToolServerName]; ok {
		c.Bridge, c.BridgeURL = config.ToolServerName, bridge.URL
	}
	if req.Steer.Set() {
		c.Notes = req.Steer.URL
	}
	if req.SkillLoads.Set() {
		c.Skills = req.SkillLoads.URL
	}
	c.Hold = holdSettingsOf(req.Hold, paths.QwenNoteHelper(), paths)
	c.TurnCap = max(req.Limits.MaxTurns, 0)
	return c
}

// qwenWiredToHold is whether the run asks the engine how it ends, under
// either of its job's bridge tokens ([sandbox.RunRequest.FreshWiring]).
func qwenWiredToHold(req sandbox.RunRequest) bool {
	return req.Hold != "" || req.FreshWiring != nil && req.FreshWiring.Hold != ""
}

// asksHold implements [holdAsker]: the helper asks, where the run has a hold
// route (qwen_helper.mjs, through hold_client.mjs).
func (QwenCode) asksHold() {}

// Qwen Code's two sign-ins a run takes: its OpenAI-compatible one, the key
// from the settings and the endpoint from OPENAI_BASE_URL, as the profile's
// text phases sign in; and its paid login, read from the home's
// subscription_credentials.json, its endpoint a constant of the bundle (the
// names 0.28.4 and 0.30.9 run on against a stand-in, harnessprofile's
// testdata/qwen-code/refresh.measured.txt; NOT MEASURED against Qwen's service).
const (
	qwenAuthOpenAI       = "openai"
	qwenAuthSubscription = "qwen-subscription"
)

// qwenSignIn is the sign-in a run handed env takes: the key where it is handed
// one, else the login the box holds. THE ONE RULE the run's settings and its
// box's point read ([QwenCode.readBoxPoint]) share.
func qwenSignIn(env map[string]string) string {
	if env["OPENAI_API_KEY"] != "" {
		return qwenAuthOpenAI
	}
	return qwenAuthSubscription
}

// qwenHelperScript is qwen_helper.mjs. Embedded so the box runs the helper
// this build tests.
//
//go:embed qwen_helper.mjs
var qwenHelperScript []byte
