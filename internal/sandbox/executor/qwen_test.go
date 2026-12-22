package executor_test

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// qwenWired is a run handed the bridge, its notes and a skill, signing in
// with a key: everything a Qwen Code run's configuration can carry.
func qwenWired() sandbox.RunRequest {
	const bridge = "http://127.0.0.1:7/mcp/run-token-placeholder"
	return sandbox.RunRequest{System: "SYSTEM", Brief: "x", Model: "qwen3-coder-plus",
		Env: map[string]string{"OPENAI_API_KEY": "key-placeholder", "OPENAI_BASE_URL": "https://example.com/v1"},
		MCPServers: map[string]sandbox.MCPServer{"crewlet": {Name: "crewlet", Transport: sandbox.TransportHTTP,
			URL: bridge, AlwaysLoaded: true, CallTimeout: 5 * time.Minute}},
		Steer:      sandbox.SteerWiring{Server: "crewlet", Tool: "steer_take", URL: bridge + "/steer"},
		SkillLoads: sandbox.SkillWiring{Server: "crewlet", Tool: "skill_loaded", URL: bridge + "/skills"},
		Skills:     []sandbox.Skill{{Name: "probe", Description: "A probe.", Body: "BODY"}},
	}
}

// writtenQwen is what WriteConfig wrote for req: the settings and the
// helper's configuration decoded, and the box.
func writtenQwen(t *testing.T, req sandbox.RunRequest) (settings, helper map[string]any, b *sandbox.FakeSandbox,
	p executor.Paths) {
	t.Helper()
	b = sandbox.NewFakeSandbox("box-1")
	p = executor.PathsFor(b)
	if _, err := (executor.QwenCode{}).WriteConfig(t.Context(), b, req, executor.Session{}, p); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	for path, into := range map[string]*map[string]any{p.QwenSettings(): &settings, p.QwenHelperConfig(): &helper} {
		if err := json.Unmarshal([]byte(boxFile(t, b, path)), into); err != nil {
			t.Fatalf("%s does not decode: %v", path, err)
		}
	}
	return settings, helper, b, p
}

// A QWEN RUN'S SETTINGS ARE THE MEASURED SHAPES, AND ITS HOOK AND SKILLS
// FOLLOW ITS WIRING: the key in the settings and the shell's environment; the
// bridge as `httpUrl` held to the question hold, its tools always offered;
// managed memory on, structured recall and team memory off; co-author trailer,
// statistics and updates off, the chat file kept; ask and plan tools denied,
// agent offered; the run's skills named, a hook reporting a load; the note
// instruction last; the helper told the routes and the bridge, nothing secret.
// A run wired to nothing has no hook, skills or instruction; one handed no key
// signs in with the paid login. Mutations, each red: key to OPENAI_API_KEY (or
// unset for the shell); drop alwaysLoadTools; gitCoAuthor on; drop a denied
// tool or a memory switch, or deny agent; an unwired instruction or hook; the
// helper handed the key; keyless as openai.
func TestAQwenRunsSettingsAreTheMeasuredShapesAndFollowItsWiring(t *testing.T) {
	t.Parallel()
	settings, helper, b, p := writtenQwen(t, qwenWired())
	raw, _ := json.Marshal(settings)
	for _, want := range []string{
		`"apiKey":"key-placeholder"`,
		`"httpUrl":"http://127.0.0.1:7/mcp/run-token-placeholder"`, `"timeout":300000`, `"alwaysLoadTools":true`,
		`"gitCoAuthor":{"commit":false,"pr":false}`, `"enableManagedAutoMemory":true`,
		`"enableStructuredRecall":false`, `"enableTeamMemory":false`, `"usageStatisticsEnabled":false`,
		`"enableAutoUpdate":false`,
		`"chatRecording":true`, `"enableFollowupSuggestions":false`,
		`"directories":["` + p.QwenSkills() + `"]`, `"matcher":"skill"`, `"timeout":10,"type":"command"`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("the settings lack %s:\n%s", want, raw)
		}
	}
	deny, _ := settings["permissions"].(map[string]any)["deny"].([]any)
	var denied []string
	for _, d := range deny {
		denied = append(denied, d.(string))
	}
	if want := []string{"ask_user_question", "enter_plan_mode", "exit_plan_mode"}; !slices.Equal(denied, want) {
		t.Errorf("the settings deny %v, want %v", denied, want)
	}
	if skill := boxFile(t, b, p.QwenSkills()+"/crewlet-probe/SKILL.md"); !strings.Contains(skill, `name: "crewlet-probe"`) {
		t.Errorf("the skill is %q, want it named crewlet-probe", skill)
	}
	if system := boxFile(t, b, p.System()); !strings.HasSuffix(system, executor.QwenCodeSteerInstruction) {
		t.Errorf("the system text does not end with the note instruction:\n%s", system)
	}
	if out := (executor.QwenCode{}).Output(p); slices.Contains(out.Unset, "OPENAI_API_KEY") {
		t.Errorf("the wrapper keeps OPENAI_API_KEY from the run's shell: %v", out.Unset)
	}
	want := map[string]any{"authType": "openai", "model": "qwen3-coder-plus", "qwenHome": p.QwenDir(), "servers": []any{"crewlet"},
		"bridge": "crewlet", "mcpWaitMs": float64(60000), "notes": qwenWired().Steer.URL,
		"skills": qwenWired().SkillLoads.URL, "namespace": "crewlet", "kept": p.QwenRunStart(),
		"defaults": p.QwenSystemDefaults(), "memoryChainMs": float64(420000), "memoryAnswerMs": float64(30000),
		"passIdleMs": float64(5000), "passRetryMs": float64(90000), "passBoundMs": float64(3600000), "passExitMs": float64(30000),
		"finishing": p.Finishing(), "passesEnded": p.PassesEnded()}
	for key, value := range want {
		got, _ := json.Marshal(helper[key])
		if exp, _ := json.Marshal(value); string(got) != string(exp) {
			t.Errorf("the helper's %s is %s, want %s", key, got, exp)
		}
	}
	if config, _ := json.Marshal(helper); strings.Contains(string(config), "key-placeholder") {
		t.Errorf("the helper's configuration holds the key: %s", config)
	}

	bare := sandbox.RunRequest{System: "SYSTEM", Brief: "x"}
	settings, helper, b, p = writtenQwen(t, bare)
	if hooks := settings["hooks"]; hooks != nil {
		t.Errorf("a run wired to nothing has the hooks %v, want none", hooks)
	}
	if agents, _ := json.Marshal(settings["agents"]); string(agents) != `{"defaultBackground":false}` {
		t.Errorf("the run's subagents are set %s, want them inline by default", agents)
	}
	if skills, _ := settings["skills"].(map[string]any); skills["directories"] != nil {
		t.Errorf("a run handed no skills names a skill directory: %v", skills)
	}
	if helper["notes"] != nil || helper["bridge"] != nil {
		t.Errorf("a run wired to nothing hands its helper routes: %v", helper)
	}
	if helper["authType"] != "qwen-subscription" {
		t.Errorf("a run handed no key signs in as %v, want the login the box holds", helper["authType"])
	}
	if system := boxFile(t, b, p.System()); system != "SYSTEM" {
		t.Errorf("a run its notes cannot reach has system text %q, want its own", system)
	}
}

// A QWEN CODE RUN COMPACTS WHERE THE HARNESS AND THE BOX SAY: nothing the
// engine starts it with, its settings, its defaults, its helper's configuration
// or a pin, says a word of a window, a threshold or the catalogue Qwen Code
// reads a model's window from, so a model this build has never heard of runs in
// its whole window, and a box's own setting of any holds.
//
// Mutation: state one of them in any of the four, and it goes red.
func TestAQwenRunCompactsWhereItsHarnessSays(t *testing.T) {
	t.Parallel()
	req := qwenWired()
	req.Model = "qwen-of-next-year"
	_, _, b, p := writtenQwen(t, req)
	said := map[string]string{"its settings": boxFile(t, b, p.QwenSettings()), "its defaults": boxFile(t, b, p.QwenSystemDefaults()),
		"its helper's configuration": boxFile(t, b, p.QwenHelperConfig())}
	for _, pin := range (executor.QwenCode{}).Pins(t.Context(), req, p) {
		said["a pin"] += pin.Name + "=" + pin.Value + "\n"
	}
	if !strings.Contains(said["a pin"], req.Model) || !strings.Contains(said["its helper's configuration"], req.Model) {
		t.Fatalf("the run's model reached neither its pins nor its helper: %v", said)
	}
	for where, text := range said {
		for _, word := range []string{"contextWindowSize", "autoCompactThreshold", "chatCompression", "sessionTokenLimit",
			"modelProviders", "QWEN_CODE_MODELS_DEV", "QWEN_COMPACT", "QWEN_IMAGE"} {
			if strings.Contains(text, word) {
				t.Errorf("the engine starts Qwen Code with a %s of its own, in %s:\n%s", word, where, text)
			}
		}
	}
}

// A QWEN RUN IS ITS HELPER UNDER THE END PROTOCOL, ITS TEXT ADDED TO QWEN
// CODE'S PROMPT. The script publishes its pid and traps an end before it
// starts `node <helper> run <config> <session> <new|load>`, its session the
// one the gate named, so an end request reaches the helper as SIGTERM, which
// it answers with session/cancel; the run's text names QWEN_SYSTEM_IDENTITY_MD,
// the channel that keeps Qwen Code's own prompt; its list of models is left to
// it; the model is OPENAI_MODEL; memory has its own directory, keyed by the
// workspace.
//
// Mutations, each red: start the helper outside launchHarness (no end
// protocol); leave the session or its mode off its command line; name a
// session the gate did not; pin QWEN_SYSTEM_MD to a file, which replaces the
// prompt the identity file keeps; pin QWEN_CODE_MODELS_DEV, which takes Qwen
// Code off its own list; drop either memory variable.
func TestAQwenRunIsItsHelperUnderTheEndProtocol(t *testing.T) {
	t.Parallel()
	q := executor.QwenCode{}
	req := qwenWired()
	session := q.Session(req)
	p := executor.Paths{Home: "/home/box"}
	script := q.Script(req, session, p, "")
	for _, want := range []string{"trap endask USR1", "s='" + session.ID + "' k=no w= cf=\n",
		`if [ "$k" = yes ]; then m=load; else m=new; fi`,
		"node '" + p.QwenHelper() + "' run '" + p.QwenHelperConfig() + `' "$s" "$m" <&3 3<&- &`} {
		if !strings.Contains(script, want) {
			t.Errorf("the script lacks %q:\n%s", want, script)
		}
	}
	pins := map[string]string{}
	for _, pin := range q.Pins(t.Context(), req, p) {
		pins[pin.Name] = pin.Value
	}
	_, off := pins["QWEN_CODE_MODELS_DEV"]
	if pins["QWEN_SYSTEM_IDENTITY_MD"] != p.System() || off ||
		pins["OPENAI_MODEL"] != "qwen3-coder-plus" || pins["QWEN_SYSTEM_MD"] != "false" ||
		pins["QWEN_CODE_MEMORY_BASE_DIR"] != p.QwenMemoryDir() || pins["QWEN_CODE_MEMORY_PROJECT_SCOPE"] != "workspace" {
		t.Errorf("the run pins %v", pins)
	}
	if again := q.Session(req); again.ID == session.ID {
		t.Errorf("two runs share the session %s, which Qwen Code refuses to create twice", again.ID)
	}
}

// QWEN CODE'S DREAM AND SKILL REVIEW ARE CREWLET'S DEFAULTS, WHICH EVERY TIER
// OUTRANKS, AND EVERY REQUEST THEY MAKE IS COUNTED. The run writes them in its
// defaults file, below the home's and the workspace's settings, never in its
// system tier, which would outrank a person's own. Each release's fixture,
// 0.28.4's and 0.30.9's, records it with those defaults: a tier setting a
// switch off turns its pass off, none leaves it on, and every request of a
// session not cut off at the turn's end is one the usage file counted.
//
// Mutations, each red: write either switch in the system tier; leave the
// defaults file out; write autoSkillConfirm true (the review only stages);
// read one release's fixture alone.
func TestQwensDreamAndSkillReviewAreDefaultsEveryTierOutranks(t *testing.T) {
	t.Parallel()
	type tier = map[string]any
	type measuredCases struct {
		Cases []struct {
			Name                      string
			Defaults, Home, Workspace tier
			BoxDefaults               tier `json:"box_defaults"`
			Client                    string
			SessionsBefore            *int `json:"sessions_before"`
			Sent, Answered            map[string]int
			UsageFile                 int `json:"usage_file"`
			Skill                     string
		} `json:"cases"`
	}
	files, err := filepath.Glob(filepath.Join("testdata", "qwen", "*", "dream", "measured.json"))
	if err != nil {
		t.Fatal(err)
	}
	measured := map[string]measuredCases{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read the fixture: %v", err)
		}
		var m measuredCases
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("%s does not decode: %v", f, err)
		}
		measured[filepath.Base(filepath.Dir(filepath.Dir(f)))] = m
	}
	for _, release := range []string{"0.28.4", "0.30.9"} {
		if _, ok := measured[release]; !ok {
			t.Fatalf("no dream was measured on %s: the releases measured are %v", release, slices.Sorted(maps.Keys(measured)))
		}
	}
	const offs = `,"enableStructuredRecall":false,"enableTeamMemory":false}`
	for workspace, want := range map[string]string{"/home/user/workspace": `{"enableManagedAutoMemory":true` + offs,
		"/" + strings.Repeat("w", 255): `{"enableManagedAutoMemory":false` + offs} {
		b := sandbox.NewFakeSandbox("box-1")
		b.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
			if strings.HasSuffix(cmd, "pwd -P") {
				return sandbox.ExecResult{Stdout: workspace + "\n"}, nil
			}
			return sandbox.ExecResult{}, nil
		}
		p := executor.PathsFor(b)
		if _, err := (executor.QwenCode{}).WriteConfig(t.Context(), b, qwenWired(), executor.Session{}, p); err != nil {
			t.Fatalf("WriteConfig: %v", err)
		}
		var settings struct{ Memory any }
		if err := json.Unmarshal([]byte(boxFile(t, b, p.QwenSettings())), &settings); err != nil {
			t.Fatalf("the settings do not decode: %v", err)
		}
		if ours, _ := json.Marshal(settings.Memory); string(ours) != want {
			t.Errorf("in %.40s, the run's system tier sets memory %s, want %s alone: a switch there outranks "+
				"the home's and the workspace's", workspace, ours, want)
		}
	}
	_, _, b, p := writtenQwen(t, qwenWired())
	var defaults struct{ Memory tier }
	if err := json.Unmarshal([]byte(boxFile(t, b, p.QwenSystemDefaults())), &defaults); err != nil {
		t.Fatalf("the defaults file does not decode: %v", err)
	}
	ours, _ := json.Marshal(defaults.Memory)
	off := func(c tier, key string) bool { v, set := c[key]; return set && v == false }
	for release, m := range measured {
		cases := 0
		for _, c := range m.Cases {
			if theirs, _ := json.Marshal(c.Defaults); string(theirs) != string(ours) {
				continue
			}
			cases++
			for key, kind := range map[string]string{"enableAutoSkill": "skill-review", "enableManagedAutoDream": "dream"} {
				turnedOff := off(c.Home, key) || off(c.Workspace, key) || off(c.BoxDefaults, key)
				due := kind != "dream" || c.SessionsBefore == nil
				if ran := c.Sent[kind] > 0; ran && turnedOff || !ran && !turnedOff && due {
					t.Errorf("%s, %s: with %s, the %s sent %d requests", release, c.Name, ours, kind, c.Sent[kind])
				}
			}
			if c.Client == "close" {
				continue
			}
			sent := 0
			for _, n := range c.Sent {
				sent += n
			}
			if c.UsageFile != sent {
				t.Errorf("%s, %s: the usage file counted %d of the %d requests sent", release, c.Name, c.UsageFile, sent)
			}
			if c.Sent["skill-review"] > 0 && !strings.HasPrefix(c.Skill, ".qwen/skills/") {
				t.Errorf("%s, %s: the skill review left its skill at %q, not where Qwen Code lists it", release, c.Name,
					c.Skill)
			}
		}
		if cases == 0 {
			t.Errorf("the run's defaults %s are not ones %s's fixture measured: measure them and record the cases",
				ours, release)
		}
	}
}
