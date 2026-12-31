package executor

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// claudeHomesFiles are the files of a home beside its settings: an agent with every tool, one with
// few, and the same two in a skill that is a plugin.
var claudeHomesFiles = map[string]string{
	inFolder("agents/any.md"):                     "---\nname: lead\n---\nLead.\n",
	inFolder("agents/deep/few.md"):                "---\nname: reader\ntools: Read\n---\nRead.\n",
	inFolder("skills/s/agents/lead.md"):           "---\nname: head\n---\nLead.\n",
	inFolder("skills/s/agents/few.md"):            "---\nname: eyes\ntools: Read\n---\nRead.\n",
	inFolder("skills/s/references/agents/odd.md"): "---\nname: odd\n---\nNo agent.\n",
}

// settingsRequest is a launch that sets a variable of its company's, signs in with a key, and hands its
// run one server of the engine's and one of the seat's.
var settingsRequest = sandbox.RunRequest{Env: map[string]string{"TEAM": "company", "ANTHROPIC_API_KEY": "k"},
	MCPServers: map[string]sandbox.MCPServer{"engines": {Command: "true", AlwaysLoaded: true}, "tracker": {Command: "true"}}}

// refusesSetting is why a launch by req, over a setup that turned each of ons on, gives its run
// nothing of the one setting in settings, "" where it gives it.
func refusesSetting(t *testing.T, req sandbox.RunRequest, ons []string, settings string) executorkeep.LeftOutReason {
	t.Helper()
	entries, err := executorkeep.ClaudeSettings.Split(settings)
	if err != nil || len(entries) != 1 {
		t.Fatalf("%s holds %d settings (%v), want one", settings, len(entries), err)
	}
	r, paths := NewClaudeCode(), Paths{Home: "/home/crewlet"}
	in := layeredIn{own: r.launchOwn(t.Context(), req, paths, memoryPlacing{}), files: claudeHomesFiles,
		under: func(key string) bool { return slices.Contains(ons, key) }}
	why, does := claudeSettingRefused(entries[0], in)
	if (why == "") != (does == "") {
		t.Errorf("%s is refused as %q, saying %q", settings, why, does)
	}
	return why
}

// WHAT A LAUNCH GIVES ITS RUN NO SETTING OF A SEAT'S DECIDES, OR TAKES AWAY: how it signs in and which
// model answers, its effort and its turns, its permission mode, its own server, skills, hooks, memory
// and instructions, and the places in its box. EVERYTHING ELSE IS THE SEAT'S, as it is a person's: its
// hooks, its rules, its other variables, a value that says what the launch's does not. Each measured on
// 2.1.358.
//
// Mutations, each red: drop any one rule of claudeSettingRefused, claudeDecides, claudeMisshapen or
// claudeRunsAs; drop a name of claudeHomeEnv; hold a cloud's names while its route is off; refuse a
// variable for the beginning of its name; hold every server of the launch, or only those it hands.
func TestWhatALaunchGivesItsRunNoSettingDecides(t *testing.T) {
	t.Parallel()
	const overrules, invalid, never = executorkeep.LeftOverrules, executorkeep.LeftInvalid, executorkeep.LeftNeverCarried
	for why, refused := range map[executorkeep.LeftOutReason][]string{
		overrules: {
			`{"apiKeyHelper":"echo k"}`, `{"customHeadersHelper":"echo h"}`, `{"forceLoginMethod":"console"}`,
			`{"disableAllHooks":true}`, `{"autoMemoryEnabled":false}`, `{"autoMemoryDirectory":"~/notes"}`,
			`{"permissions":{"deny":["Skill"]}}`, `{"permissions":{"deny":["mcp__*"]}}`, `{"permissions":{"deny":["mcp__crewlet"]}}`,
			`{"permissions":{"deny":["mcp__engines__ask"]}}`, `{"deniedMcpServers":[{"serverName":"engines"}]}`,
			`{"allowedMcpServers":[]}`,
			`{"availableModels":["haiku"]}`, `{"enforceAvailableModels":true}`, `{"modelOverrides":{"opus":"x"}}`,
			`{"maxEffortLevel":"low"}`, `{"modelSettings":{"opus":{"maxEffortLevel":"low"}}}`,
			`{"permissions":{"disableBypassPermissionsMode":"disable"}}`, `{"disableAutoMode":"disable"}`,
			`{"permissions":{"denyInsteadOfPrompting":true}}`, `{"disableWorkflows":true}`, `{"enableWorkflows":false}`,
			`{"sandbox":{"enabled":true,"failIfUnavailable":true}}`,
			`{"agent":"reader"}`, `{"agent":"s:eyes"}`, `{"agent":"eyes"}`, `{"agent":"Explore"}`, `{"agent":"odd"}`,
			`{"env":{"MCP_TIMEOUT":"50"}}`, `{"env":{"MCP_TIMEOUT":"50s"}}`, `{"env":{"MCP_TIMEOUT":-1}}`,
		},
		invalid: {`{"env":["A"]}`, `{"permissions":"x"}`, `{"hooks":[]}`, `{"hooks":{"Stop":{}}}`,
			`{"permissions":{"allow":"Bash"}}`, `{"permissions":{"deny":[5]}}`, `{"permissions":{"additionalDirectories":[{}]}}`},
		never: {`{"enabledPlugins":{"p@m":true}}`, `{"enabledPlugins":["p@m"]}`, `{"extraKnownMarketplaces":{"m":{}}}`},
		"": {
			`{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"x"}]}]}}`, `{"hooks":{"Stop":[5]}}`,
			`{"permissions":{"deny":["Bash(rm *)"]}}`, `{"permissions":{"deny":["mcp__tracker"]}}`, `{"permissions":{"ask":["*"]}}`,
			`{"permissions":{"allow":["Bash(npm:*)"]}}`, `{"permissions":{"defaultMode":"plan"}}`,
			`{"permissions":{"additionalDirectories":["~/data"]}}`, `{"disableAllHooks":false}`, `{"model":"haiku"}`,
			`{"effortLevel":"low"}`, `{"modelSettings":{"opus":{"effortLevel":"low"}}}`, `{"outputStyle":"short"}`,
			`{"sandbox":{"enabled":true}}`, `{"autoMode":{"allow":["x"]}}`, `{"statusLine":{"type":"command","command":"x"}}`,
			`{"agent":"lead"}`, `{"agent":"s:head"}`, `{"agent":"head"}`, `{"otelHeadersHelper":"echo {}"}`, `{"made":{"up":[1]}}`,
			`{"env":{"MCP_TIMEOUT":"60000"}}`, `{"env":{"MCP_TIMEOUT":0}}`, `{"env":{"TEAMS":"1"}}`, `{"env":{"NODE_OPTIONS":"x"}}`,
			`{"env":{"ANTHROPIC_MODEL":"haiku"}}`, `{"env":{"ANTHROPIC_DEFAULT_MODEL":"haiku"}}`, `{"env":{"AWS_PROFILE":"dev"}}`,
			`{"env":{"CLAUDE_CODE_SUBAGENT_MODEL":"haiku"}}`, `{"env":{"MAX_THINKING_TOKENS":"0"}}`,
			`{"env":{"CLAUDE_CODE_SHELL_PREFIX":"/opt/audit"}}`,
		},
	} {
		for _, settings := range refused {
			if got := refusesSetting(t, settingsRequest, nil, settings); got != why {
				t.Errorf("%s is refused as %q, want %q", settings, got, why)
			}
		}
	}
	for _, name := range []string{"TEAM", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "ANTHROPIC_CUSTOM_HEADERS",
		"CLAUDE_CODE_USE_BEDROCK", "HTTPS_PROXY", "no_proxy", "NODE_EXTRA_CA_CERTS", "CLAUDE_CONFIG_DIR", "HOME", "XDG_DATA_HOME",
		"TMPDIR", "CLAUDE_CODE_TMPDIR", "PATH", "CREWLET_WORKSPACE", "GIT_CONFIG_PARAMETERS", "ANTHROPIC_DEFAULT_OPUS_MODEL",
		"CLAUDE_CODE_EFFORT_LEVEL", "CLAUDE_CODE_EXTRA_BODY", "CLAUDE_CODE_MAX_TURNS", "CLAUDE_CODE_SIMPLE", "CLAUDE_CODE_SAFE_MODE",
		"CLAUDE_CODE_REMOTE", "CLAUDE_CODE_DISABLE_CLAUDE_MDS", "CLAUDE_CODE_DISABLE_ATTACHMENTS",
		"CLAUDE_CODE_SUBPROCESS_ENV_SCRUB", "CLAUDE_CODE_SKIP_PROMPT_HISTORY", "CLAUDE_CODE_DISABLE_AUTO_MEMORY",
		"CLAUDE_CODE_DISABLE_WORKFLOWS", "DISABLE_AUTOUPDATER", "CLAUDE_CODE_RESUME_INTERRUPTED_TURN"} {
		if got := refusesSetting(t, settingsRequest, nil, `{"env":{"`+name+`":"1"}}`); got != overrules {
			t.Errorf("the variable %s is refused as %q, want %q", name, got, overrules)
		}
	}
	const cloud = `{"env":{"AWS_PROFILE":"dev"}}`
	bedrock := sandbox.RunRequest{Env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"}}
	if got := refusesSetting(t, bedrock, nil, cloud); got != overrules {
		t.Errorf("a run on a cloud's route is given its profile: %q", got)
	}
	if got := refusesSetting(t, settingsRequest, []string{"env.CLAUDE_CODE_USE_BEDROCK"}, cloud); got != overrules {
		t.Errorf("a run whose setup turned a cloud's route on is given its profile: %q", got)
	}
	bedrock.Env["CLAUDE_CODE_USE_BEDROCK"] = "0"
	if got := refusesSetting(t, bedrock, nil, cloud); got != "" {
		t.Errorf("a run whose launch turned a cloud's route off is given no profile: %q", got)
	}
}

// WHAT A RUN'S SCRIPT SETS ITSELF NO SETTING OF A SEAT'S SAYS, since Claude Code puts a home's over
// what it is started with: every variable the script exports, or takes away, is refused one, but the
// one it sets only where the box says nothing.
//
// Mutation: export one more in the script, or drop one of its own from claudeHomeEnv.
func TestWhatARunsScriptSetsNoSettingSays(t *testing.T) {
	t.Parallel()
	req := settingsRequest
	req.Brief, req.Hold, req.AutoMode = "x", "http://127.0.0.1/hold", &sandbox.AutoMode{}
	paths := Paths{Home: "/home/crewlet"}
	script := claudeScript(req, Session{ID: "s"}, paths, paths.MCPConfig(), sandbox.JobStopGrace)
	// What a shell of its own sets for a look at the run's files is never Claude Code's.
	for _, own := range []string{"( LC_ALL=C; export LC_ALL;", "$(export LC_ALL=C;"} {
		if !strings.Contains(script, own) {
			t.Fatalf("no shell of the script opens with %q: this case passes over one that is gone", own)
		}
		script = strings.ReplaceAll(script, own, "(")
	}
	set := map[string]bool{}
	for _, m := range regexp.MustCompile(`\b(?:export|unset) ([^;\n&|)]+)`).FindAllStringSubmatch(script, -1) {
		for word := range strings.FieldsSeq(m[1]) {
			if name, _, _ := strings.Cut(word, "="); regexp.MustCompile(`^[A-Z][A-Z0-9_]+$`).MatchString(name) {
				set[name] = true
			}
		}
	}
	const ifUnset = "BASH_MAX_TIMEOUT_MS"
	if len(set) < 8 || !set[ifUnset] {
		t.Fatalf("the script sets %v, which is not all of it", keysOf(set))
	}
	for name := range set {
		if got := refusesSetting(t, settingsRequest, nil, `{"env":{"`+name+`":"1"}}`); (got == "") != (name == ifUnset) {
			t.Errorf("a setting of the seat's for %s, which the run's script sets, is refused as %q", name, got)
		}
	}
}

// CLAUDE CODE IS ASKED OF THE SEAT'S SETTINGS ALONE, IN A HOME OF THEIR OWN AND WITH NO WAY OUT: it
// writes there, and calls its vendor, npm and whatever a proxy leads to. Its answer names every
// setting it can't read, by where the setting stands, and nothing of the question is left in the box.
//
// Mutations, each red: ask it in the run's home; leave its way out open; leave the question's home;
// read a line that names no setting; ask outside the switches a run starts under.
func TestClaudeCodeIsAskedOfTheSettingsInAHomeOfTheirOwn(t *testing.T) {
	t.Parallel()
	const measured = "testdata/claude/2.1.358/settings/"
	content, err := os.ReadFile(measured + "settings.json")
	if err != nil {
		t.Fatal(err)
	}
	said, err := os.ReadFile(measured + "doctor.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, box, dir, asked := settingsBox(t, "", string(said))
	paths := PathsFor(box)
	switches, err := unrequestedSwitches(t.Context(), ClaudeCode{}, paths)
	if err != nil {
		t.Fatal(err)
	}
	home := treeOf(t, dir)
	faults, err := claudeFaults(t.Context(), box, paths, switches, string(content))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(faults)
	var names []string
	for _, key := range slices.Compact(faults) { // it says some twice
		names = append(names, executorkeep.EntryName(executorkeep.ClaudeSettings, key))
	}
	if want := []string{"hooks.PreToolUse", "hooks.PreToolUse", "hooks.PreToolUse", "hooks.Stop", "model",
		"permissions.defaultMode", "sandbox", "statusLine"}; !slices.Equal(names, want) {
		t.Errorf("Claude Code's answer names %q, want %q", names, want)
	}
	if about := readBoxFile(asked, "about"); about != string(content) {
		t.Errorf("Claude Code was asked about\n%s", about)
	}
	env := "\n" + readBoxFile(asked, "env")
	ask := paths.claudeFaultsHome()
	for _, line := range []string{"HOME=" + ask, "CLAUDE_CONFIG_DIR=" + ask, "HTTPS_PROXY=http://127.0.0.1:9", "https_proxy=http://127.0.0.1:9",
		"HTTP_PROXY=http://127.0.0.1:9", "NO_PROXY=", "DISABLE_AUTOUPDATER=1"} {
		if !strings.Contains(env, "\n"+line+"\n") {
			t.Errorf("Claude Code was asked without %s", line)
		}
	}
	if _, err = os.Lstat(ask); !os.IsNotExist(err) {
		t.Errorf("the question's home stands after it (%v)", err)
	}
	if now := treeOf(t, dir); !maps.Equal(home, now) {
		t.Errorf("the question changed the run's own folder: %v, was %v", now, home)
	}
}

// A SKILL THAT WOULD RUN EVERY SESSION AS AN AGENT OF FEWER TOOLS IS LEFT OUT WHOLE, as the home's own
// such setting is: Claude Code takes the `agent` of a skill that is a plugin too, from its settings or
// its manifest's. Nothing of it changes in the set, a file the run took out of it included, and the
// seat's other skills are kept, one whose agent has every tool among them. The setup's own is the
// setup's. So it is of the home's skills and of those of the directory a run starts in.
//
// Mutations, each red: judge neither; leave out its manifest alone; send its removals; name one the
// setup left; leave out every plugin; judge the home's alone.
func TestASkillThatRunsEverySessionAsLessIsLeftOutWhole(t *testing.T) {
	t.Parallel()
	for _, folder := range []string{claudeFolder, claudeWorkFolder} {
		t.Run(folder, func(t *testing.T) {
			t.Parallel()
			r, box, _ := folderBox(t)
			home := PathsFor(box).Home
			in := func(rel string) string { return folder + "/skills/" + rel }
			plugin := func(name, manifest, settings, tools string) {
				put(t, home, in(name+"/SKILL.md"), hermesSkill(name))
				put(t, home, in(name+"/.claude-plugin/plugin.json"), `{"name":"`+name+`"`+manifest+`}`)
				put(t, home, in(name+"/settings.json"), settings)
				put(t, home, in(name+"/agents/a.md"), "---\nname: of-"+name+"\n"+tools+"---\nWork.\n")
			}
			plugin("setups", "", `{"agent":"of-setups"}`, "tools: Read\n")
			launchMemory(t, r, box, memoryOfFiles(sandbox.HarnessMemoryFile{Path: in("settled/SKILL.md"), Content: hermesSkill("settled")},
				sandbox.HarnessMemoryFile{Path: in("settled/old.md"), Content: "old\n"}), sandbox.MemorySetup{Made: true})
			plugin("settled", "", `{"agent":"of-settled"}`, "tools: Read\n")
			if err := os.Remove(filepath.Join(home, in("settled/old.md"))); err != nil {
				t.Fatal(err)
			}
			plugin("declared", `,"settings":{"agent":"declared:of-declared"}`, "{}", "tools: [Read, Skill]\n")
			plugin("whole", "", `{"agent":"of-whole"}`, "")
			put(t, home, in("plain/SKILL.md"), hermesSkill("plain"))
			put(t, home, in("plain/settings.json"), `{"agent":"of-settled"}`)
			got, left := taken(t, r, box)
			want := []string{in("plain/SKILL.md"), in("plain/settings.json"), in("whole/.claude-plugin/plugin.json"),
				in("whole/SKILL.md"), in("whole/agents/a.md"), in("whole/settings.json")}
			if !slices.Equal(keysOf(got), want) {
				t.Errorf("the take hands back %q, want the two others", keysOf(got))
			}
			named := []executorkeep.LeftOut{{Path: in("declared"), Why: executorkeep.LeftOverrules},
				{Path: in("settled"), Why: executorkeep.LeftOverrules}}
			if !slices.Equal(left.Files, named) || left.More != 0 {
				t.Errorf("left out are %+v, want %+v", left, named)
			}
		})
	}
}
