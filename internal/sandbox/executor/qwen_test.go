package executor_test

import (
	"context"
	"encoding/json"
	"os"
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
// managed memory on, its dream off; co-author trailer, statistics and updates
// off, the chat file kept; ask, plan and scheduling tools denied, agent offered; the run's
// skills named, a hook reporting a load; the note instruction last; the helper
// told the routes and the bridge, nothing secret. A run wired to nothing has
// no hook, skills or instruction; one handed no key signs in with the paid login.
//
// Mutations, each red: key to OPENAI_API_KEY (or unset for the shell); drop
// alwaysLoadTools; gitCoAuthor on; drop a denied tool, or deny agent; an
// unwired instruction or hook; the helper handed the key; keyless as openai.
func TestAQwenRunsSettingsAreTheMeasuredShapesAndFollowItsWiring(t *testing.T) {
	t.Parallel()
	settings, helper, b, p := writtenQwen(t, qwenWired())
	raw, _ := json.Marshal(settings)
	for _, want := range []string{
		`"apiKey":"key-placeholder"`,
		`"httpUrl":"http://127.0.0.1:7/mcp/run-token-placeholder"`, `"timeout":300000`, `"alwaysLoadTools":true`,
		`"gitCoAuthor":{"commit":false,"pr":false}`, `"enableManagedAutoMemory":true`,
		`"enableManagedAutoDream":false`, `"enableAutoSkill":false`, `"usageStatisticsEnabled":false`,
		`"enableAutoUpdate":false`,
		`"chatRecording":true`, `"enableFollowupSuggestions":false`,
		`"directories":["` + p.QwenSkills() + `"]`, `"matcher":"skill"`, `"matcher":"^agent$"`, `"timeout":10,"type":"command"`,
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
	if want := []string{"ask_user_question", "enter_plan_mode", "exit_plan_mode", "cron_create", "cron_list", "cron_delete",
		"loop_wakeup"}; !slices.Equal(denied, want) {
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
	want := map[string]any{"authType": "openai", "qwenHome": p.QwenDir(), "servers": []any{"crewlet"},
		"bridge": "crewlet", "mcpWaitMs": float64(60000), "notes": qwenWired().Steer.URL,
		"skills": qwenWired().SkillLoads.URL, "namespace": "crewlet"}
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
	// EVERY RUN KEEPS ITS SUBAGENTS INLINE, wired or not: its one turn is all
	// there is to hear one in.
	inline := `{"PreToolUse":[{"hooks":[{"command":"node '` + p.QwenHelper() +
		`' inline","timeout":10,"type":"command"}],"matcher":"^agent$"}]}`
	if hooks, _ := json.Marshal(settings["hooks"]); string(hooks) != inline {
		t.Errorf("a run wired to nothing has the hooks %s, want %s", hooks, inline)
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

// A QWEN RUN IS ITS HELPER UNDER THE END PROTOCOL, ITS TEXT ADDED TO QWEN
// CODE'S PROMPT. The script publishes its pid and traps an end before it
// starts `node <helper> run <config> <session> <new|load>`, its session the
// one the gate named, so an end request reaches the helper as SIGTERM, which
// it answers with session/cancel; the run's text names QWEN_SYSTEM_IDENTITY_MD,
// the channel that keeps Qwen Code's own prompt; models.dev and the scheduler
// are off; the model is OPENAI_MODEL; memory has its own workspace directory.
//
// Mutations, each red: start the helper outside launchHarness (no end
// protocol); leave the session or its mode off its command line; name a
// session the gate did not; pin QWEN_SYSTEM_MD to a file, which replaces the
// prompt the identity file keeps; drop either memory variable or the cron pin.
func TestAQwenRunIsItsHelperUnderTheEndProtocol(t *testing.T) {
	t.Parallel()
	q := executor.QwenCode{}
	req := qwenWired()
	session := q.Session(req)
	p := executor.Paths{Home: "/home/box"}
	script := scriptOf(t, q.Command(req, session, p, ""))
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
	if pins["QWEN_SYSTEM_IDENTITY_MD"] != p.System() || pins["QWEN_CODE_MODELS_DEV"] != "off" ||
		pins["OPENAI_MODEL"] != "qwen3-coder-plus" || pins["QWEN_SYSTEM_MD"] != "false" ||
		pins["QWEN_CODE_MEMORY_BASE_DIR"] != p.QwenMemoryDir() || pins["QWEN_CODE_MEMORY_PROJECT_SCOPE"] != "workspace" ||
		pins["QWEN_CODE_DISABLE_CRON"] != "1" {
		t.Errorf("the run pins %v", pins)
	}
	if again := q.Session(req); again.ID == session.ID {
		t.Errorf("two runs share the session %s, which Qwen Code refuses to create twice", again.ID)
	}
}

// NO LOWER TIER CAN TURN ON A QWEN SIDE CALL THAT GOES UNCOUNTED. The dream
// and auto-skill's review are requests neither a session/update nor the usage
// file is read for; memory's extraction is one the usage file counts. The
// run's settings are Qwen Code's system tier, which outranks the user's and a
// checkout's .qwen/settings.json. The fixture records what 0.28.4 sent with
// each system tier against a checkout turning every switch on: with the
// memory switches the run writes, memory on or (where its key would end the
// session) off, every side request must be one the usage file counted.
//
// Mutation, red: drop enableAutoSkill or enableManagedAutoDream (the
// checkout's file then made a skill review, measured), or write memory's
// switch as anything but the measured tier.
func TestNoCheckoutTurnsOnAnUncountedQwenRequest(t *testing.T) {
	t.Parallel()
	var measured struct {
		Cases []struct {
			System    map[string]any `json:"system"`
			Workspace map[string]any `json:"workspace"`
			Counted   int            `json:"counted"`
			Side      map[string]int `json:"side"`
			UsageFile int            `json:"usage_file"`
		} `json:"cases"`
	}
	raw, err := os.ReadFile("testdata/qwen/0.28.4/tiers.json")
	if err != nil {
		t.Fatalf("read the tiers fixture: %v", err)
	}
	if err := json.Unmarshal(raw, &measured); err != nil {
		t.Fatalf("the tiers fixture does not decode: %v", err)
	}
	for name, workspace := range map[string]string{"memory on": "/home/user/workspace",
		"memory off": "/" + strings.Repeat("w", 255)} {
		req := qwenWired()
		b := sandbox.NewFakeSandbox("box-1")
		b.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
			if strings.HasSuffix(cmd, "pwd -P") {
				return sandbox.ExecResult{Stdout: workspace + "\n"}, nil
			}
			return sandbox.ExecResult{}, nil
		}
		p := executor.PathsFor(b)
		if _, err := (executor.QwenCode{}).WriteConfig(t.Context(), b, req, executor.Session{}, p); err != nil {
			t.Fatalf("%s: WriteConfig: %v", name, err)
		}
		var settings map[string]any
		if err := json.Unmarshal([]byte(boxFile(t, b, p.QwenSettings())), &settings); err != nil {
			t.Fatalf("%s: the settings do not decode: %v", name, err)
		}
		ours, _ := json.Marshal(settings["memory"])
		found := false
		for _, c := range measured.Cases {
			if c.System == nil || c.Workspace["enableAutoSkill"] != true || c.Workspace["enableManagedAutoMemory"] != true {
				continue
			}
			if system, _ := json.Marshal(c.System); string(system) != string(ours) {
				continue
			}
			found = true
			side := 0
			for _, n := range c.Side {
				side += n
			}
			if side > 0 && c.UsageFile != c.Counted+side {
				t.Errorf("%s: with the memory settings the run writes, %s, a checkout's .qwen/settings.json "+
					"turning every switch on made side requests %v the usage file did not count (%d of %d)",
					name, ours, c.Side, c.UsageFile, c.Counted+side)
			}
		}
		if !found {
			t.Errorf("%s: the run's memory settings %s are not a system tier the fixture measured against a "+
				"checkout turning every switch on: measure them and record the case", name, ours)
		}
	}
}
