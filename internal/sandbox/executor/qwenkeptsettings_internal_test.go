package executor

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// qwenRequest is a launch that sets a variable of its company's, signs in with a key, names a model, and hands its run
// a skill, one server of the engine's and one of the seat's.
var qwenRequest = sandbox.RunRequest{Model: "qwen3-coder-plus", Env: map[string]string{"TEAM": "company", "OPENAI_API_KEY": "k"},
	Skills: []sandbox.Skill{{Name: "deploy", Description: "How to deploy.", Body: "Deploy."}},
	MCPServers: map[string]sandbox.MCPServer{"engines": {URL: "http://127.0.0.1:9/mcp", AlwaysLoaded: true},
		"tracker": {Command: "true"}}}

// qwenRefusals is settings by why a launch by [qwenRequest] gives its run nothing of each, "" those it gives it: each
// measured on 0.28.4 and 0.35.1, or read there. OWNHOOK stands for the key of the run's own hook.
var qwenRefusals = map[executorkeep.LeftOutReason][]string{
	executorkeep.LeftOverrules: {
		`{"proxy":"http://127.0.0.1:9"}`, `{"modelFallbacks":"qwen3-max"}`, `{"security":{"auth":{"selectedType":"openai"}}}`,
		`{"modelProviders":{"openai":[{"id":"x"},{"id":"qwen3-coder-plus"}]}}`,
		`{"modelProviders":{"mine":{"protocol":"openai","models":[{"id":"qwen3-coder-plus"}]}}}`,
		`{"model":{"generationConfig":{"customHeaders":{"Authorization":"Bearer x"}}}}`,
		`{"model":{"generationConfig":{"extra_body":{"model":"x"}}}}`,
		`{"model":{"generationConfig":{"contextWindowSize":19999}}}`, `{"model":{"generationConfig":{"contextWindowSize":33001}}}`,
		`{"model":{"generationConfig":{"contextWindowSize":49999}}}`,
		`{"model":{"generationConfig":{"timeout":119999}}}`, `{"model":{"generationConfig":{"streamIdleTimeoutMs":1}}}`,
		`{"model":{"generationConfig":{"streamMaxLifetimeMs":900000}}}`,
		`{"model":{"maxSessionTurns":1}}`, `{"model":{"sessionTokenLimit":1000}}`, `{"model":{"maxToolCallsPerTurn":999}}`,
		`{"tools":{"sandbox":true}}`, `{"tools":{"sandbox":"docker"}}`, `{"tools":{"sandbox":"FALSE"}}`,
		`{"tools":{"sandbox":"1"}}`, `{"tools":{"executionSandbox":{}}}`,
		`{"tools":{"executionSandbox":{"backend":"auto","filesystem":"workspace-write","network":"open"}}}`,
		`{"advanced":{"runtimeOutputDir":"/x"}}`, `{"disableAllHooks":true}`, `{"disableAllHooks":"false"}`,
		`{"disableAllHooks":[]}`,
		`{"disableAllHooks":1}`, `{"hooks":{"disabled":["OWNHOOK"]}}`,
		`{"skills":{"disabled":[" Crewlet-Deploy "]}}`, `{"skills":{"defaultDisabled":["crewlet-deploy"]}}`,
		`{"skills":{"disabledLevels":["user"]}}`,
		`{"mcp":{"excluded":["crewlet"]}}`, `{"mcp":{"excluded":["*"]}}`, `{"mcp":{"excluded":["c?ewlet"]}}`,
		`{"mcp":{"excluded":["eng*"]}}`,
		`{"mcp":{"allowed":["docs"]}}`, `{"mcp":{"allowed":[]}}`, `{"mcp":{"allowed":["crewlet","docs"]}}`,
		`{"mcp":{"allowed":["CREWLET","engines"]}}`,
		`{"permissions":{"deny":["mcp__crewlet"]}}`, `{"permissions":{"deny":["mcp__crewlet__say"]}}`,
		`{"permissions":{"deny":["mcp__crewlet__*"]}}`,
		`{"permissions":{"deny":["mcp__crew*"]}}`, `{"permissions":{"deny":["mcp__*"]}}`,
		`{"permissions":{"deny":[" mcp__crewlet "]}}`,
		`{"permissions":{"deny":["mcp__crewlet__say()"]}}`, `{"permissions":{"deny":["mcp__engines"]}}`,
		`{"permissions":{"deny":["Skill"]}}`, `{"permissions":{"deny":[" skill "]}}`, `{"permissions":{"deny":["Skill()"]}}`,
		`{"permissions":{"deny":["SkillTool(crewlet-deploy)"]}}`, `{"permissions":{"deny":["Skill(skill:*)"]}}`,
		`{"permissions":{"deny":["Skill(skill: CREWLET-*)"]}}`, `{"permissions":{"deny":["Skill(skill:cr*)"]}}`,
		`{"permissions":{"deny":["Skill(skill:crewlet-deploy)"]}}`, `{"permissions":{"deny":["Skill(skill:crewlet-dep*)"]}}`,
		`{"permissions":{"deny":["Skill() "]}}`, `{"permissions":{"deny":["Skill (crewlet-deploy)"]}}`,
		`{"permissions":{"deny":["Skill(skill:crewlet-*,)"]}}`, `{"permissions":{"deny":["Skill(skill:*,crewlet-deploy)"]}}`,
		`{"tools":{"exclude":["SkillTool"]}}`, `{"tools":{"exclude":["mcp__crewlet()"]}}`,
		`{"tools":{"disabled":[" skill "]}}`, `{"tools":{"disabled":["mcp__crewlet__say"]}}`,
		`{"env":{"TEAM":"mine"}}`, `{"env":{"PATH":"/x"}}`, `{"env":{"HOME":"/x"}}`, `{"env":{"TMPDIR":"/x"}}`,
		`{"env":{"XDG_CONFIG_HOME":"/x"}}`,
		`{"env":{"CREWLET_RUN":"x"}}`, `{"env":{"GIT_CONFIG_COUNT":"0"}}`, `{"env":{"QWEN_CODE_SAFE_MODE":"0"}}`,
		`{"env":{"QWEN_CODE_SIMPLE":"1"}}`,
		`{"env":{"QWEN_HOME":"/x"}}`, `{"env":{"QWEN_CODE_SYSTEM_SETTINGS_PATH":"/x"}}`,
		`{"env":{"QWEN_CODE_TRUSTED_FOLDERS_PATH":"/x"}}`,
		`{"env":{"QWEN_SANDBOX":"docker"}}`, `{"env":{"QWEN_CODE_TOOL_EXECUTION_TIMEOUT_MS":"600000"}}`,
		`{"env":{"QWEN_DEBUG_LOG_FILE":"0"}}`, `{"env":{"QWEN_CODE_SYSTEM_DEFAULTS_PATH":"/x"}}`,
		`{"env":{"QWEN_CODE_HOOK_APPROVALS_PATH":"/x"}}`, `{"env":{"QWEN_USAGE_STATISTICS_ENABLED":"1"}}`,
		`{"env":{"NO_PROXY":""}}`, `{"env":{"https_proxy":"http://127.0.0.1:9"}}`, `{"env":{"OPENAI_API_KEY":"x"}}`,
		`{"env":{"OPENAI_WIRE_API":"x"}}`,
		`{"env":{"QWEN_MODEL":"x"}}`, `{"env":{"NODE_TLS_REJECT_UNAUTHORIZED":"0"}}`, `{"env":{"QWEN_TLS_INSECURE":"1"}}`,
		`{"env":{"QWEN_DEFAULT_AUTH_TYPE":"openai"}}`, `{"env":{"DASHSCOPE_PROXY_BASE_URL":"http://127.0.0.1:9"}}`,
		`{"env":{"QWEN_CODE_API_TIMEOUT_MS":" 1 "}}`,
		`{"env":{"QWEN_STREAM_IDLE_TIMEOUT_MS":"1000"}}`, `{"env":{"QWEN_STREAM_MAX_LIFETIME_MS":"1000"}}`,
		`{"mcpServers":{"crewlet":{"command":"x"}}}`, `{"mcpServers":{"engines":{"command":"x"}}}`,
		`{"mcpServers":{"crewlet__say":{"command":"x"}}}`,
		// An older release's names, which a start moves to today's.
		`{"excludeTools":["mcp__crewlet"]}`, `{"allowMCPServers":["docs"]}`, `{"excludeMCPServers":["crewlet"]}`,
		`{"maxSessionTurns":3}`,
		`{"sessionTokenLimit":3}`, `{"contentGenerator":{"timeout":1}}`, `{"sandbox":"docker"}`,
		`{"selectedAuthType":"openai"}`,
		`{"enforcedAuthType":"openai"}`, `{"useExternalAuth":true}`,
	},
	executorkeep.LeftInvalid: {
		`{"tools":true}`, `{"env":"x"}`, `{"hooks":["x"]}`, `{"permissions":{"deny":"Bash"}}`,
		`{"skills":{"disabled":{"x":true}}}`,
		`{"hooks":{"Stop":{"command":"x"}}}`, `{"visionModel":true}`, `{"fastModel":5}`,
		`{"model":{"generationConfig":{"contextWindowSize":"x"}}}`, `{"model":{"generationConfig":{"timeout":"x"}}}`,
	},
	"": {
		`{"$version":4}`, `{"ui":{"theme":"Ayu"}}`, `{"general":{"outputStyle":"terse"}}`, `{"made":"up"}`,
		`{"theme":"Ayu"}`, `{"folderTrust":true}`,
		`{"proxy":""}`, `{"modelFallbacks":""}`, `{"modelFallbacks":[]}`, `{"visionModel":"qwen-vl-max"}`, `{"visionModel":null}`,
		`{"advisorModel":"qwen3-max"}`,
		`{"security":{"folderTrust":{"enabled":true}}}`, `{"security":{"allowedHttpHookUrls":["https://example.com"]}}`,
		`{"modelProviders":{"openai":[{"id":"qwen3-max"}]}}`, `{"modelProviders":{"openai":"x"}}`,
		`{"model":{"name":"qwen3-max"}}`,
		`{"model":{"generationConfig":{"samplingParams":{"temperature":0.2}}}}`,
		`{"model":{"generationConfig":{"contextWindowSize":20000}}}`, `{"model":{"generationConfig":{"contextWindowSize":33000}}}`,
		`{"model":{"generationConfig":{"contextWindowSize":50000}}}`,
		`{"model":{"generationConfig":{"timeout":0,"streamIdleTimeoutMs":240000,"customHeaders":{},"contextWindowSize":null}}}`,
		`{"model":{"maxSessionTurns":-1}}`, `{"model":{"sessionTokenLimit":0}}`, `{"model":{"maxToolCallsPerTurn":1000}}`,
		`{"model":{"maxToolCallsPerTurn":0}}`, `{"model":{"maxWallTimeSeconds":5}}`,
		`{"tools":{"sandbox":false}}`, `{"tools":{"sandbox":"0"}}`, `{"tools":{"sandbox":"false"}}`, `{"tools":{"sandbox":""}}`,
		`{"tools":{"core":["ReadFile"]}}`, `{"tools":{"mode":"code_mode"}}`, `{"advanced":{"runtimeOutputDir":""}}`,
		`{"disableAllHooks":false}`, `{"disableAllHooks":0}`, `{"disableAllHooks":""}`, `{"disableAllHooks":null}`,
		`{"hooks":{"disabled":["*"]}}`, `{"hooks":{"disabled":["v1:PostToolUse:skill:0123456789abcdef"]}}`,
		`{"hooks":{"disabled":[" OWNHOOK"]}}`,
		`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"x"}]}]}}`,
		`{"skills":{"disabled":["deploy"]}}`, `{"skills":{"disabled":["crewlet*"]}}`,
		`{"skills":{"disabledLevels":["project"]}}`,
		`{"mcp":{"excluded":["docs"]}}`, `{"mcp":{"excluded":["CREWLET"]}}`, `{"mcp":{"excluded":["crewlet["]}}`,
		`{"mcp":{"excluded":["[c]rewlet"]}}`, `{"mcp":{"excluded":["\\crewlet"]}}`,
		`{"mcp":{"allowed":["*"]}}`,
		`{"mcp":{"allowed":["crew*","engines","docs"]}}`,
		`{"permissions":{"deny":["Bash"]}}`, `{"permissions":{"deny":["*"]}}`, `{"permissions":{"deny":["mcp__docs"]}}`,
		`{"permissions":{"deny":["mcp__crewlet(x)"]}}`, `{"permissions":{"deny":["mcp__crewlet ( )"]}}`,
		`{"permissions":{"deny":["MCP__crewlet"]}}`,
		`{"permissions":{"deny":["mcp__crewlet_docs"]}}`, `{"permissions":{"deny":["mcp__crewlet ("]}}`,
		`{"permissions":{"deny":["Skill(deploy)"]}}`,
		`{"permissions":{"deny":["Skill(CREWLET-deploy)"]}}`, `{"permissions":{"deny":["Skill( crewlet-deploy )"]}}`,
		`{"permissions":{"deny":["Skill(crewlet-deploy"]}}`, `{"permissions":{"deny":["Skill(skill:deploy-*)"]}}`,
		`{"permissions":{"deny":["Skill(skill:crewlet-*,args:x)"]}}`, `{"permissions":{"deny":["Skills"]}}`,
		`{"permissions":{"deny":["Skill(args:crewlet-*)"]}}`, `{"permissions":{"deny":["Skill(skill:crewlet-*,deploy)"]}}`,
		`{"permissions":{"allow":["mcp__crewlet"]}}`,
		`{"permissions":{"ask":["Skill"]}}`, `{"tools":{"exclude":["Skill(other, crewlet-deploy)"]}}`,
		`{"tools":{"disabled":["Skill"]}}`,
		`{"tools":{"disabled":["mcp__crewlet"]}}`, `{"tools":{"disabled":["mcp__crewlet__*"]}}`,
		`{"env":{"MINE":"1"}}`, `{"env":{"TEAM":5}}`, `{"env":{"PATHS":"x"}}`, `{"env":{"QWEN_CODE_API_TIMEOUT_MS":"120000"}}`,
		`{"env":{"QWEN_CODE_API_TIMEOUT_MS":"0"}}`, `{"env":{"QWEN_STREAM_IDLE_TIMEOUT_MS":"soon"}}`,
		`{"env":{"QWEN_CODE_MAX_OUTPUT_TOKENS":"100"}}`,
		`{"mcpServers":{"docs":{"command":"x"}}}`, `{"mcpServers":{"tracker":{"command":"x"}}}`,
		`{"mcpServers":{"crewlet2":{"command":"x"}}}`,
		`{"excludeTools":["Bash"]}`, `{"maxSessionTurns":-1}`, `{"sandbox":false}`, `{"contentGenerator":{"timeout":600000}}`,
	},
}

// qwenOwnHook is the key of the hook that reports [qwenRequest]'s skill loads from a box at home.
func qwenOwnHook(home string) string { return qwenHookKey("skill", qwenSkillReport(Paths{Home: home})) }

// refusesQwenSetting is why a launch by req in a box at home gives its run nothing of the one setting in settings, ""
// where it gives it.
func refusesQwenSetting(t *testing.T, req sandbox.RunRequest, home, settings string) executorkeep.LeftOutReason {
	t.Helper()
	entries, err := executorkeep.QwenSettings.Split(settings)
	if err != nil || len(entries) != 1 {
		t.Fatalf("%s holds %d settings (%v), want one", settings, len(entries), err)
	}
	r, paths := NewQwenCode(), Paths{Home: home}
	why, does := qwenSettingRefused(entries[0], layeredIn{paths: paths, own: r.launchOwn(t.Context(), req, paths, memoryPlacing{})})
	if (why == "") != (does == "") {
		t.Errorf("%s is refused as %q, saying %q", settings, why, does)
	}
	return why
}

// WHAT A LAUNCH GIVES ITS QWEN CODE RUN NO SETTING OF THE SEAT'S DECIDES, OR TAKES AWAY: its model, how it signs in
// and is reached, how long a run goes on, its own server, skills and hooks, and where its session is. NOR DOES ONE
// COST THE SEAT ITS OTHERS: what Qwen Code puts in the place of a whole object or list, or fails each turn for.
// EVERYTHING ELSE IS THE SEAT'S, as it is a person's.
//
// Mutations, each red: drop any one case of qwenOverrules, qwenMisshapen or one they call; refuse a switch that is off,
// a limit that is none, or any rule on a server or a skill of the seat's; read an older name as nobody's.
func TestWhatALaunchGivesItsQwenCodeRunNoSettingDecides(t *testing.T) {
	t.Parallel()
	const home = "/home/crewlet"
	for why, settings := range qwenRefusals {
		for _, one := range settings {
			one = strings.ReplaceAll(one, "OWNHOOK", qwenOwnHook(home))
			if got := refusesQwenSetting(t, qwenRequest, home, one); got != why {
				t.Errorf("%s\nis refused as %q, want %q", one, got, why)
			}
		}
	}
	const any = `{"modelProviders":{"openai":[{"id":""},{"name":"x"}]}}`
	if got := refusesQwenSetting(t, sandbox.RunRequest{}, home, any); got != "" {
		t.Errorf("a launch that names no model refuses %s as %q", any, got)
	}
}

// NO HOOK OF A RUN'S OWN IS SWITCHED OFF BY A SETTING THE SEAT KEEPS: each is known by the key its launch's own
// settings give it, which Qwen Code makes of them (measured, 0.35.1: its `qwen hooks disable` wrote the one below).
//
// Mutations, each red: leave the checkouts' hook out; digest the command alone, or with what JSON may escape escaped.
func TestNoKeptSettingSwitchesAHookOfARunsOwnOff(t *testing.T) {
	t.Parallel()
	if got := qwenHookKey("x", "true"); got != "v1:PostToolUse:x:93a7a10d8916832d" {
		t.Errorf("the key of a hook is %q", got)
	}
	// As Qwen Code makes it: the digest of what JSON.stringify writes, which escapes neither & nor <.
	if got := qwenHookKey("", "make lint && echo <ok>"); got != "v1:PostToolUse:*:ace76a724c19f670" {
		t.Errorf("the key of a hook on every tool is %q", got)
	}
	const home = "/home/a&b"
	settings := qwenSettings(qwenRequest, Paths{Home: home}, true, false)
	raw, err := json.Marshal(settings["hooks"])
	if err != nil {
		t.Fatal(err)
	}
	var hooks map[string][]struct {
		Matcher string
		Hooks   []struct{ Command string }
	}
	if err = json.Unmarshal(raw, &hooks); err != nil || len(hooks) != 1 || len(hooks["PostToolUse"]) != 2 {
		t.Fatalf("the launch's hooks are %s (%v), want two after a tool call", raw, err)
	}
	for _, h := range hooks["PostToolUse"] {
		one := `{"hooks":{"disabled":["` + qwenHookKey(h.Matcher, h.Hooks[0].Command) + `"]}}`
		if got := refusesQwenSetting(t, qwenRequest, home, one); got != executorkeep.LeftOverrules {
			t.Errorf("%s, of the run's hook on %q, is refused as %q", one, h.Matcher, got)
		}
	}
}

// qwenAskedStandIn is a Qwen Code that says its release, and is asked of a seat's settings as a launch asks it
// ([qwenReadsCommand]): it writes into each file it reads, as Qwen Code does, and ends with another status for
// `nonsense` in one and for an `advisorModel` where neither names a model, and by a signal for `dies`. In the directory
// ASKED it keeps each home it was asked in, by its number, and how the last question was put in `env`, `in` and `told`.
const qwenAskedStandIn = `#!/bin/sh
[ "$*" = --acp ] || { echo RELEASE; exit 0; }
cat > ASKED/told; n=$(ls ASKED/homes | wc -l); cp -R "$HOME" "ASKED/homes/$((n+100))"
env > ASKED/env; { pwd -P; ls -A; } > ASKED/in
set -- "$HOME/.qwen/settings.json" .qwen/settings.json
for f; do [ ! -e "$f" ] || echo >> "$f"; done
! grep -qs dies "$@" || kill -KILL $$
! grep -qs nonsense "$@" || exit 52
! grep -qs advisorModel "$@" || grep -qs modelProviders "$@" || exit 52
exit 0
`

// qwenSettingsBox is [qwenFolderBox] whose `qwen` is that one, whose setup left setups as the home's settings, "" for
// none; asked is where it keeps what it was asked.
func qwenSettingsBox(t *testing.T, setups string) (r *Runner, box sandbox.Sandbox, home, asked string) {
	t.Helper()
	r, box, home = qwenFolderBox(t)
	asked = t.TempDir()
	if err := os.Mkdir(filepath.Join(asked, "homes"), 0o700); err != nil {
		t.Fatal(err)
	}
	program := strings.NewReplacer("RELEASE", shellword.Quote(qwenRelease()), "ASKED", asked).Replace(qwenAskedStandIn)
	writeHostProgram(t, filepath.Join(PathsFor(box).BinDir(), "qwen"), []byte(program), 0o755)
	if setups != "" {
		put(t, home, qwenSettingsStored, setups)
	}
	return r, box, home, asked
}

// qwenAbout is the file at rel of the nth home Qwen Code was asked in, as it stood before, "" for none there.
func qwenAbout(asked string, n int, rel string) string {
	return readAt(filepath.Join(asked, "homes", strconv.Itoa(99+n), rel))
}

// qwenSettingsSay fails t where got, what's settings, says another thing than want.
func qwenSettingsSay(t *testing.T, what, got, want string) {
	t.Helper()
	if order := executorkeep.QwenSettings.(executorkeep.AnyOrder).AnyOrder; order(got) != order(want) {
		t.Errorf("%s has\n%s\nwant\n%s", what, got, want)
	}
}

// QWEN CODE IS ASKED OF THE SEAT'S SETTINGS OVER THE SETUP'S, IN A HOME OF THEIR OWN, WITH NO WAY OUT AND NO MESSAGE;
// of those of the directory a run starts in beside the home's, whose models they may name. Nothing of a question is
// left in the box, and no file it stands in is changed, though Qwen Code writes into each it reads. Each setting that
// ends a start is found, and no other. WHERE IT DOES NOT ANSWER, or is killed, none is at fault, and that is said.
//
// Mutations, each red: ask it in the run's home; leave its way out open; send it a message; ask without the setup's
// part, or with `${BOX_HOME}` as it is stored; ask of the start directory's alone, or of the home's beside those; leave
// trust to the home's settings; leave the home it was asked in; take a status a signal leaves for a fault.
func TestQwenCodeIsAskedOfTheSeatsSettingsInAHomeOfTheirOwn(t *testing.T) {
	t.Parallel()
	const homes, works = `{"modelProviders":{"openai":[{"id":"there"}]}}`, `{"ui":{"theme":"works"}}`
	_, box, home, asked := qwenSettingsBox(t, homes)
	paths := PathsFor(box)
	put(t, home, qwenWorkSettingsStored, works)
	split := func(settings string) []executorkeep.Entry {
		t.Helper()
		entries, err := executorkeep.QwenSettings.Split(settings)
		if err != nil {
			t.Fatal(err)
		}
		return entries
	}
	row, _ := memoryOf(QwenCodeName)
	ask := func(at, settings string) ([]string, error) {
		t.Helper()
		faults, err := row.Layered[at].Faults(t.Context(), box, layeredAsk{layeredIn: layeredIn{at: at, paths: paths},
			switches: "export ASKED_UNDER=switches;", setups: split(`{"ui":{"theme":"setups","spare":true}}`), seats: split(settings)})
		if _, stands := os.Lstat(paths.qwenAskedHome()); !os.IsNotExist(stands) {
			t.Errorf("the home %s was asked about in stands (%v)", settings, stands)
		}
		return faults, err
	}
	if faults, err := ask(qwenSettingsStored, `{"ui":{"theme":"${BOX_HOME}/mine"}}`); err != nil || len(faults) != 0 {
		t.Fatalf("settings Qwen Code reads are at fault: %q (%v)", faults, err)
	}
	qwenSettingsSay(t, "Qwen Code's home", qwenAbout(asked, 1, qwenSettingsStored),
		`{"ui":{"theme":"`+paths.qwenAskedHome()+`/mine","spare":true}}`)
	qwenSettingsSay(t, "what holds over it", qwenAbout(asked, 1, qwenAskedSystem), `{"security":{"folderTrust":{"enabled":false}}}`)
	if about := qwenAbout(asked, 1, qwenWorkSettingsStored); about != "" {
		t.Errorf("Qwen Code was asked of the home's settings beside those of the directory a run starts in\n%s", about)
	}
	env := "\n" + readBoxFile(asked, "env")
	for _, line := range []string{"HOME=" + paths.qwenAskedHome(), "QWEN_CODE_NO_RELAUNCH=true", "ASKED_UNDER=switches",
		"QWEN_CODE_SYSTEM_SETTINGS_PATH=" + paths.qwenAskedHome() + "/" + qwenAskedSystem,
		"HTTPS_PROXY=http://127.0.0.1:9", "https_proxy=http://127.0.0.1:9", "HTTP_PROXY=http://127.0.0.1:9",
		"http_proxy=http://127.0.0.1:9", "NO_PROXY=", "no_proxy="} {
		if !strings.Contains(env, "\n"+line+"\n") {
			t.Errorf("Qwen Code was asked without %s", line)
		}
	}
	if in := strings.Fields(readBoxFile(asked, "in")); len(in) != 1 || !strings.HasSuffix(in[0], "/qwen-settings-ask/workspace") {
		t.Errorf("Qwen Code was asked from %q, want an empty directory of its own", in)
	}
	if told, err := os.ReadFile(filepath.Join(asked, "told")); err != nil || len(told) != 0 {
		t.Errorf("Qwen Code was told %q (%v), want nothing", told, err)
	}

	if faults, err := ask(qwenWorkSettingsStored, `{"advisorModel":"there"}`); err != nil || len(faults) != 0 {
		t.Errorf("beside the home's settings, which define its model, %q are at fault (%v)", faults, err)
	}
	qwenSettingsSay(t, "the home beside the start directory's", qwenAbout(asked, 2, qwenSettingsStored), homes)
	qwenSettingsSay(t, "the directory it was asked from", qwenAbout(asked, 2, qwenWorkSettingsStored),
		`{"ui":{"theme":"setups","spare":true},"advisorModel":"there"}`)

	const faulty = `{"advisorModel":"there","general":{"language":"nonsense"},"ui":{"theme":"mine"},"made":"nonsense"}`
	if faults, err := ask(qwenSettingsStored, faulty); err != nil ||
		!slices.Equal(slices.Sorted(slices.Values(faults)), []string{"advisorModel", "general.language", "made"}) {
		t.Errorf("of three settings Qwen Code can't read %q are at fault (%v)", faults, err)
	}
	if faults, err := ask(qwenSettingsStored, `{"ui":{"theme":"dies"}}`); err == nil || len(faults) != 0 {
		t.Errorf("where Qwen Code is killed %q are at fault (%v), want none and an error", faults, err)
	}
	for _, at := range [][2]string{{qwenSettingsStored, homes}, {qwenWorkSettingsStored, works}} {
		if now := readBoxFile(home, at[0]); now != at[1] {
			t.Errorf("the questions left %s as %q, was %q", at[0], now, at[1])
		}
	}
	if err := os.Remove(filepath.Join(paths.BinDir(), "qwen")); err != nil {
		t.Fatal(err)
	}
	if faults, err := ask(qwenSettingsStored, faulty); err == nil || len(faults) != 0 {
		t.Errorf("without a Qwen Code %q are at fault (%v), want none and an error", faults, err)
	}
}

// WHAT A QWEN CODE RUN SETS IN ITS HOME IS SET IN THE SEAT'S LATER RUNS, over what the box's setup sets there, a
// setting at a time: a theme in the place of the setup's, a hook and a rule beside the setup's, a server its
// `qwen mcp add` adds, a path in its home at that box's, and the version its Qwen Code writes, by which a later one
// knows an older name. The set holds the seat's alone, the setup's file is as it was where there is none, and a run
// that changes none changes nothing. ONE THAT IS NOT KEPT COSTS THE SEAT NOTHING ELSE, each named for why.
//
// Mutations, each red: keep the file whole, or none of it; lay the seat's in the place of the setup's file; keep the
// setup's with the seat's; leave the whole file out for one of them; drop the version.
func TestWhatAQwenCodeRunSetsInItsHomeIsSetInTheSeatsLaterRuns(t *testing.T) {
	t.Parallel()
	const setups = "// the image's\n" + `{"ui":{"theme":"setups","spare":true},"permissions":{"deny":["WebSearch"]},` +
		`"hooks":{"Stop":[{"hooks":[{"type":"command","command":"setups"}]}]}}`
	r, box, home, _ := qwenSettingsBox(t, setups)
	last := launchSettings(t, r, box, "", newBox)
	if got := readBoxFile(home, qwenSettingsStored); got != setups {
		t.Fatalf("with nothing of the seat's, the launch left\n%s", got)
	}
	if got, left := taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Fatalf("a run that set nothing hands back %v and leaves out %+v", keysOf(got), left)
	}
	const secret = "sk-test-handed-to-the-job-0123456789"
	put(t, home, qwenSettingsStored, `{"$version":4,"ui":{"theme":"runs"},"general":{"language":"nonsense","outputStyle":"terse"},`+
		`"disableAllHooks":true,"permissions":{"deny":["WebSearch","Skill","WebFetch"]},`+
		`"hooks":{"Stop":[{"hooks":[{"type":"command","command":"setups"}]},`+
		`{"hooks":[{"type":"command","command":"`+home+`/runs.sh"}]}]},"mcpServers":{"docs":{"httpUrl":"https://example.com/mcp"},`+
		`"keyed":{"command":"x","env":{"KEY":"`+secret+`"}},"crewlet":{"command":"x"}}}`)
	got, left := taken(t, r, box, secret)
	stored := keptAfter(t, r, "", got)
	const seats = `{"$version":4,"ui":{"theme":"runs"},"general":{"outputStyle":"terse"},"permissions":{"deny":["WebFetch"]},` +
		`"hooks":{"Stop":[{"hooks":[{"type":"command","command":"${BOX_HOME}/runs.sh"}]}]},` +
		`"mcpServers":{"docs":{"httpUrl":"https://example.com/mcp"}}}`
	if qwenSettingsSay(t, "the set", stored, seats); len(got) != 1 {
		t.Errorf("the take hands back %v, want the settings alone", keysOf(got))
	}
	if said, want := leftSettings(t, r, left), []string{"disableAllHooks overrules_launch", "general.language invalid",
		"mcpServers.crewlet overrules_launch", "mcpServers.keyed holds_secret", "permissions.deny overrules_launch",
		"ui.spare delivered"}; !slices.Equal(said, want) {
		t.Errorf("left out are %q, want %q", said, want)
	}

	launchSettings(t, r, box, stored, sandbox.RunRequest{MemorySetup: sandbox.MemorySetup{From: last}})
	qwenSettingsSay(t, "the seat's next run in the box", readBoxFile(home, qwenSettingsStored),
		`{"$version":4,"ui":{"theme":"runs","spare":true},"general":{"outputStyle":"terse"},`+
			`"permissions":{"deny":["WebSearch","WebFetch"]},"hooks":{"Stop":[{"hooks":[{"type":"command","command":"setups"},`+
			`{"type":"command","command":"`+home+`/runs.sh"}]}]},"mcpServers":{"docs":{"httpUrl":"https://example.com/mcp"}}}`)
	if got, left = taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Errorf("a run that left its settings alone hands back %v and leaves out %+v", keysOf(got), left)
	}

	r, box, home, _ = qwenSettingsBox(t, `{"ui":{"theme":"others"}}`)
	launchSettings(t, r, box, stored, newBox)
	qwenSettingsSay(t, "the seat's run in another box", readBoxFile(home, qwenSettingsStored), strings.ReplaceAll(seats, "${BOX_HOME}", home))
	put(t, home, qwenSettingsStored, `{"$version":4,"ui":{"theme":"runs"},"general":{"outputStyle":"terse"}}`)
	got, left = taken(t, r, box)
	if qwenSettingsSay(t, "the set without what the run took out", keptAfter(t, r, stored, got),
		`{"$version":4,"ui":{"theme":"runs"},"general":{"outputStyle":"terse"}}`); !left.Empty() {
		t.Errorf("%+v is left out", left)
	}
}

// THE SETTINGS OF THE DIRECTORY A RUN STARTS IN ARE THE SEAT'S TOO, each file's its own, with the servers of its
// `.mcp.json`; but in a repository's checkout, whose own they are. They are asked about once the home's are laid,
// whatever order the set comes in, since they may name a model those define.
//
// Mutations, each red: keep those of the home alone; ask of the two in the order they come; lay them in a checkout.
func TestWhatAQwenCodeRunSetsWhereItStartsIsSetInTheSeatsLaterRuns(t *testing.T) {
	t.Parallel()
	const homes, works = `{"modelProviders":{"openai":[{"id":"mine"}]}}`, `{"advisorModel":"mine","made":"nonsense"}`
	const servers = `{"mcpServers":{"docs":{"command":"docs"}}}`
	set := memoryOfFiles(sandbox.HarnessMemoryFile{Path: qwenWorkSettingsStored, Content: works},
		sandbox.HarnessMemoryFile{Path: qwenSettingsStored, Content: homes},
		sandbox.HarnessMemoryFile{Path: claudeWorkServersStored, Content: servers})
	r, box, home, _ := qwenSettingsBox(t, "")
	put(t, home, qwenWorkSettingsStored, `{"ui":{"theme":"setups"}}`)
	launchMemory(t, r, box, set, sandbox.MemorySetup{Made: true})
	qwenSettingsSay(t, "the run's home", readBoxFile(home, qwenSettingsStored), homes)
	qwenSettingsSay(t, "the directory the run starts in", readBoxFile(home, qwenWorkSettingsStored),
		`{"ui":{"theme":"setups"},"advisorModel":"mine"}`)
	qwenSettingsSay(t, "its list of servers", readBoxFile(home, claudeWorkServersStored), servers)
	put(t, home, qwenWorkSettingsStored, `{"ui":{"theme":"runs"},"advisorModel":"mine","tools":{"sandbox":"docker"}}`)
	put(t, home, claudeWorkServersStored, `{"mcpServers":{"docs":{"command":"docs"},"more":{"command":"more"},"crewlet":{"command":"x"}}}`)
	got, left := taken(t, r, box)
	if want := []string{claudeWorkServersStored, qwenWorkSettingsStored}; !slices.Equal(keysOf(got), want) {
		t.Errorf("the take hands back %v, want %v", keysOf(got), want)
	}
	qwenSettingsSay(t, "the set of that directory", keptOf(t, executorkeep.QwenSettings, qwenWorkSettingsStored, works, got),
		`{"advisorModel":"mine","made":"nonsense","ui":{"theme":"runs"}}`)
	qwenSettingsSay(t, "the set of its servers", keptOf(t, executorkeep.ClaudeServers, claudeWorkServersStored, servers, got),
		`{"mcpServers":{"docs":{"command":"docs"},"more":{"command":"more"}}}`)
	if said, want := leftEntries(left), []string{claudeWorkServersStored + " mcpServers.crewlet overrules_launch",
		qwenWorkSettingsStored + " made invalid", qwenWorkSettingsStored + " tools.sandbox overrules_launch"}; !slices.Equal(said, want) {
		t.Errorf("left out are %q, want %q", said, want)
	}

	r, box, home, _ = qwenSettingsBox(t, "")
	repositoryWorkspace(t, box)
	launchMemory(t, r, box, set, sandbox.MemorySetup{Made: true})
	qwenSettingsSay(t, "the home of a run that starts in a repository", readBoxFile(home, qwenSettingsStored), homes)
	for _, at := range []string{qwenWorkSettingsStored, claudeWorkServersStored} {
		if text := readBoxFile(home, at); text != "" {
			t.Errorf("a repository's checkout was given the seat's %s\n%s", at, text)
		}
	}
}

// ONE SETTING QWEN CODE CAN'T READ ENDS EVERY START, SO A LAUNCH ASKS TOO, of the seat's over what this box's setup
// has: a release may stop reading what an earlier one read. The run is given the others, the one stands in the seat's
// set and the run's take names it. A launch whose Qwen Code does not answer is given every one, and one that lays
// none asks nothing.
//
// Mutations, each red: ask at a take alone; drop the setting from the set; give none where nothing answers.
func TestASettingQwenCodeCannotReadIsWithheldFromARunAndStands(t *testing.T) {
	t.Parallel()
	const stored = `{"general":{"language":"nonsense"},"ui":{"theme":"seats"}}`
	r, box, home, _ := qwenSettingsBox(t, `{"ui":{"spare":true}}`)
	launchSettings(t, r, box, stored, newBox)
	qwenSettingsSay(t, "the run", readBoxFile(home, qwenSettingsStored), `{"ui":{"spare":true,"theme":"seats"}}`)
	put(t, home, qwenSettingsStored, `{"ui":{"spare":true,"theme":"runs"}}`)
	got, left := taken(t, r, box)
	qwenSettingsSay(t, "the set", keptAfter(t, r, stored, got), strings.Replace(stored, "seats", "runs", 1))
	if said := leftSettings(t, r, left); !slices.Equal(said, []string{"general.language invalid"}) {
		t.Errorf("left out are %q, want the withheld one alone", said)
	}

	r, box, home, _ = qwenSettingsBox(t, `{"ui":{"spare":"dies"}}`)
	launchSettings(t, r, box, stored, newBox)
	qwenSettingsSay(t, "where Qwen Code does not answer, the run", readBoxFile(home, qwenSettingsStored),
		`{"ui":{"spare":"dies","theme":"seats"},"general":{"language":"nonsense"}}`)

	r, box, _, asked := qwenSettingsBox(t, `{"ui":{"spare":true}}`)
	launchSettings(t, r, box, `{"disableAllHooks":true}`, newBox)
	if about := qwenAbout(asked, 1, qwenSettingsStored); about != "" {
		t.Errorf("a launch that lays none of the seat's settings asks Qwen Code about %s", about)
	}
}

// WHICH SETTINGS MAY MOVE WHERE QWEN CODE COMPACTS, each measured on 0.28.4 and 0.35.1: none but these is asked about
// before a continued session's run, and each of these is.
//
// Mutations, each red: leave one out; take a neighbour in.
func TestWhichSettingsMoveWhereQwenCodeCompacts(t *testing.T) {
	t.Parallel()
	for moves, keys := range map[bool][]string{
		true: {"modelProviders.openai", "contentGenerator", "chatCompression", "context.autoCompactThreshold",
			"context.autoCompactTokenLimit", "model.generationConfig", "model.chatCompression", "env.QWEN_CODE_MODELS_DEV",
			"env.QWEN_COMPACT_SCREENSHOT", "env.QWEN_IMAGE_TOKENS"},
		false: {"~version", "model.name", "model.sessionTokenLimit", "context.fileName", "compactionModel", "env.MINE", "env.QWEN_MODEL",
			"ui.theme", "mcpServers.docs", "modelPricing.x"},
	} {
		for _, key := range keys {
			if got := qwenMovesPoint(key); got != moves {
				t.Errorf("%s moves the point: %t, want %t", key, got, moves)
			}
		}
	}
}

// WHATEVER A LAUNCH REFUSES ITS RUN FOR NO RUN KEEPS: one setting of the kind in a seat's set would refuse every later
// run of it. So the launch's own guard passes every setting of [qwenRefusals] that a run is given, in its home and where
// it starts; and refuses one that is not.
//
// Mutation: keep a setting the guard refuses a run for.
func TestNoKeptSettingIsOneALaunchRefusesItsRunFor(t *testing.T) {
	t.Parallel()
	node := prereqtest.OnPath(t, "node", "a launch's guard runs under it", "install any current node")
	dir := t.TempDir()
	const launchs = "/home/crewlet"
	own, err := json.Marshal(qwenSettings(qwenRequest, Paths{Home: launchs}, true, false))
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, "own.json", string(own))
	helper, err := filepath.Abs("qwen_helper.mjs")
	if err != nil {
		t.Fatal(err)
	}
	guard := func(settings string) (said string, passes bool) {
		t.Helper()
		home := t.TempDir()
		put(t, home, qwenSettingsStored, settings)
		put(t, home, qwenWorkSettingsStored, settings)
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "exec "+shellword.Quote(node)+" "+
			shellword.Quote(helper)+" guard"+qwenGuard(qwenRequest))
		cmd.Dir = filepath.Join(home, sandbox.WorkspaceSubdir)
		cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "QWEN_CODE_SYSTEM_SETTINGS_PATH=" + filepath.Join(dir, "own.json")}
		out, runErr := cmd.CombinedOutput()
		if code := cmd.ProcessState.ExitCode(); code != 0 && code != 3 {
			t.Fatalf("the guard ended with %d (%v): %s", code, runErr, out)
		}
		return string(out), runErr == nil
	}
	var files [][]executorkeep.Entry // the settings, no two of one key in a file
	for _, one := range qwenRefusals[""] {
		entries, splitErr := executorkeep.QwenSettings.Split(strings.ReplaceAll(one, "OWNHOOK", qwenOwnHook(launchs)))
		if splitErr != nil || len(entries) != 1 {
			t.Fatalf("%s holds %d settings (%v), want one", one, len(entries), splitErr)
		}
		without := func(file []executorkeep.Entry) bool {
			return !slices.ContainsFunc(file, func(e executorkeep.Entry) bool { return e.Key == entries[0].Key })
		}
		at := slices.IndexFunc(files, without)
		if at < 0 {
			at, files = len(files), append(files, nil)
		}
		files[at] = append(files[at], entries[0])
	}
	for _, file := range files {
		if said, passes := guard(executorkeep.QwenSettings.Join(file)); !passes {
			t.Errorf("over settings a seat keeps, a launch refuses its run: %s", said)
		}
	}
	if said, passes := guard(`{"permissions":{"deny":["Skill(skill:crewlet-*)"]}}`); passes {
		t.Errorf("the guard passes a run without its skills: %s", said)
	}
}
