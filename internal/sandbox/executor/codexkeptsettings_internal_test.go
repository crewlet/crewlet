package executor

import (
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// codexRequest is a launch that sets two variables of its company's and one that git is reached by, signs in
// with a key, and hands its run one server of the engine's and one of the seat's.
var codexRequest = sandbox.RunRequest{
	Env: map[string]string{"TEAM": "company", "TEAM_KEY": "k", sandbox.WorkspaceVar: "/w", codexKeyEnv: "k"},
	MCPServers: map[string]sandbox.MCPServer{"engines": {URL: "http://127.0.0.1:9/mcp", AlwaysLoaded: true},
		"tracker": {Command: "true"}}}

// refusesCodexSetting is why a launch by req, over a setup that holds each of setups, gives its run nothing of
// the one setting in settings, "" where it gives it.
func refusesCodexSetting(t *testing.T, req sandbox.RunRequest, setups []string, settings string) executorkeep.LeftOutReason {
	t.Helper()
	entries, err := executorkeep.CodexConfig.Split(settings)
	if err != nil || len(entries) != 1 {
		t.Fatalf("%s holds %d settings (%v), want one", settings, len(entries), err)
	}
	r, paths := NewCodex(), Paths{Home: "/home/crewlet"}
	why, does := codexSettingRefused(entries[0], layeredIn{own: r.launchOwn(t.Context(), req, paths, memoryPlacing{}),
		under: func(key string) bool { return slices.Contains(setups, key) }})
	if (why == "") != (does == "") {
		t.Errorf("%s is refused as %q, saying %q", settings, why, does)
	}
	return why
}

// WHAT A LAUNCH GIVES ITS CODEX RUN NO SETTING OF THE SEAT'S DECIDES, OR TAKES AWAY: how it signs in and
// reaches its model, its session, its own server, hook and skills, whether it starts at all, and what its
// commands are started with. EVERYTHING ELSE IS THE SEAT'S, as it is a person's: its servers, its hooks,
// its other variables, a provider no run of its goes by, and what the launch's command line stands above.
// Each measured or read on 0.180.0.
//
// Mutations, each red: drop any one rule of codexSettingRefused, codexOverrules or one they call; refuse
// every provider, thread store or hook's state; judge a variable by the beginning of its name.
func TestWhatALaunchGivesItsCodexRunNoSettingDecides(t *testing.T) {
	t.Parallel()
	const overrules = executorkeep.LeftOverrules
	const policy, set = "[shell_environment_policy]\n", "[shell_environment_policy.set]\n"
	for why, settings := range map[executorkeep.LeftOutReason][]string{
		overrules: {
			`model_provider = "mine"`, `openai_base_url = "https://example.com/v1"`, `chatgpt_base_url = "https://example.com"`,
			`forced_login_method = "api"`, `forced_chatgpt_workspace_id = "w"`, `cli_auth_credentials_store = "keyring"`,
			"[model_providers.openai]\nbase_url = \"https://example.com\"", `profile = "mine"`,
			"[projects.\"/srv/x\"]\ntrust_level = \"trusted\"", "[experimental_thread_store]\ntype = \"in_memory\"",
			"[mcp_servers.crewlet]\ncommand = \"x\"", "[mcp_servers.engines]\nenabled = false", "[mcp_servers.docs]\nrequired = true",
			"[features]\nhooks = false", "[features]\ncodex_hooks = false",
			"[features]\ncode_mode_only_strict_3p_tools = true",
			"[hooks.state.\"" + codexNestedHookKey + "\"]\nenabled = false",
			"[skills]\ninclude_instructions = false", "[skills]\nmax_context_tokens = 100000",
			"[[skills.config]]\nenabled = false\nname = \" crewlet:deploy\"",
			"[[skills.config]]\nenabled = false\npath = \"${BOX_HOME}/.codex/skills/crewlet:deploy/SKILL.md\"",
			"[[skills.config]]\nenabled = false\npath = \"${BOX_HOME}/.codex/skills/x/../crewlet:deploy/SKILL.md\"",
			policy + `inherit = "none"`, policy + `inherit = "core"`, policy + `ignore_default_excludes = false`,
			policy + `exclude = ["te*"]`, policy + `exclude = ["CREWLET_*"]`, policy + `include_only = ["TEAM*", "PATH"]`,
			policy + `exclude = ["path"]`, policy + "[shell_environment_policy.filters]\nTEAM = \"exclude\"",
			policy + "[shell_environment_policy.filters]\nMINE = \"include\"",
			set + `TEAM = "x"`, set + `CODEX_HOME = "/x"`, set + `PATH = "/x"`, set + `HOME = "/x"`, set + `TMPDIR = "/x"`,
			set + `GIT_CONFIG_COUNT = "0"`, set + sandbox.GitURLVar + ` = "x"`,
		},
		"": {
			`model = "gpt-5.6"`, `model_reasoning_effort = "low"`, `approval_policy = "on-request"`, `sandbox_mode = "read-only"`,
			`developer_instructions = "Mine."`, `web_search = "disabled"`, `tool_output_token_limit = 100`, `model = 5`, `made = "up"`,
			"[model_providers.mine]\nname = \"x\"", "[experimental_thread_store]\ntype = \"local\"", "[profiles.mine]\nmodel = \"x\"",
			"[mcp_servers.docs]\ncommand = \"x\"", "[mcp_servers.docs]\nrequired = false", "[mcp_servers.tracker]\ncommand = \"x\"",
			"[marketplaces.m]\nsource = \"https://example.com/m.git\"", "[plugins.\"p@m\"]\nenabled = true", "[features]\nplugins = false",
			"[features]\nhooks = true", "[features]\nshell_tool = false", "[features.code_mode]\nenabled = true",
			"[features]\ncode_mode_only_strict_3p_tools = false", "[features.code_mode]\nexcluded_tool_namespaces = [\"mcp__crewlet\"]",
			"[hooks.state.\"${BOX_HOME}/.codex/hooks.json:stop:0:0\"]\nenabled = false",
			"[[hooks.Stop]]\n\n[[hooks.Stop.hooks]]\ncommand = \"x\"\ntype = \"command\"",
			"[skills]\ninclude_instructions = true", "[skills.bundled]\nenabled = false", "[[skills.config]]\nenabled = false\nname = \"deploy\"",
			"[[skills.config]]\nenabled = false\npath = \"${BOX_HOME}/.codex/skills/old/SKILL.md\"",
			policy + `inherit = "all"`, policy + `ignore_default_excludes = true`, policy + `exclude = ["TEAMS", "MINE*"]`,
			policy + `include_only = ["*"]`, policy + "[shell_environment_policy.filters]\n\"MINE*\" = \"exclude\"", set + `MINE = "1"`,
		},
	} {
		for _, one := range settings {
			if got := refusesCodexSetting(t, codexRequest, nil, one); got != why {
				t.Errorf("%s\nis refused as %q, want %q", one, got, why)
			}
		}
	}
	const mine = "[model_providers.mine]\nname = \"x\""
	if got := refusesCodexSetting(t, codexRequest, []string{"model_provider"}, mine); got != overrules {
		t.Errorf("a run whose setup names the provider it goes by is given the seat's: %q", got)
	}
	// Git's variables a launch hands its commands again but for one a pattern names, and their programs' place never.
	for one, want := range map[string]executorkeep.LeftOutReason{policy + `inherit = "core"`: "",
		policy + `ignore_default_excludes = false`: "", policy + `inherit = "none"`: overrules} {
		if got := refusesCodexSetting(t, sandbox.RunRequest{Env: map[string]string{sandbox.WorkspaceVar: "/w", codexKeyEnv: "k"}},
			nil, one); got != want {
			t.Errorf("%s\nis refused as %q for a launch with no variable it takes, want %q", one, got, want)
		}
	}
}

// A SERVER CODEX COULD TAKE FOR THE RUN'S OWN IS NOT THE SEAT'S: it joins a server's name and a tool's with
// nothing between them, so a launch refuses a run beside one it can't rule that out for, and every later
// run of the seat's would be refused. One whose name only holds the run's is.
//
// Mutations, each red: compare the names whole; leave a shorter one in; refuse each that begins with the
// run's; compare them as they are written.
func TestAServerCodexCouldTakeForTheRunsOwnIsNotTheSeats(t *testing.T) {
	t.Parallel()
	own := []string{"crewlet", "engines", "its-own"}
	for name, want := range map[string]bool{"crewlet": true, "mcp__crewlet": true, "c": true, "crewle": true, "crewletsub": true,
		"engine": true, "crewlet_docs": false, "crewlet-docs": false, "crewlet2": false, "crew-let": false, "docs": false,
		"mcp__docs": false, "my-crewlet": false, "its_own": true, "its-own": true, "its_": true, "its-ow": true, "itsown": false} {
		if got := codexServerOverrules(map[string]any{name: map[string]any{"command": "x"}}, own); (got != "") != want {
			t.Errorf("a server %s is refused: %q, want it %t", name, got, want)
		}
	}
}

// unreadableIn is a harness that reads a set of settings where it holds none of never and, of each in needs,
// what that names too, and fails from its failsAt'th question on, 0 for never. asks counts them.
type unreadableIn struct {
	never         []string
	needs         map[string]string
	failsAt, asks int
}

func (h *unreadableIn) reads(some []executorkeep.Entry) (bool, error) {
	if h.asks++; h.failsAt > 0 && h.asks >= h.failsAt {
		return false, errors.New("no answer")
	}
	has := func(key string) bool {
		return slices.ContainsFunc(some, func(e executorkeep.Entry) bool { return e.Key == key })
	}
	for _, e := range some {
		if needs := h.needs[e.Key]; slices.Contains(h.never, e.Key) || needs != "" && !has(needs) {
			return false, nil
		}
	}
	return true, nil
}

// EACH SETTING A HARNESS CAN'T READ IS FOUND, AND NO OTHER, though it says only whether it reads them: one
// or several, wherever they stand, and one that names such a one. A setting that names another further on
// is no fault, nor is a chain of them, whatever is looked for between. ONE FAULT COSTS SOME TEN QUESTIONS
// of three hundred settings, none costs one. Without an answer it says what was not seen to be read, and
// where the harness reads the file without them no better, that none of them is it.
//
// Mutations, each red: give back none; give back the first first; stop at the first fault; ask of each
// alone; say nothing beside an error; take the setup's fault for theirs.
func TestASettingAHarnessCannotReadIsFoundAmongTheRest(t *testing.T) {
	t.Parallel()
	many := make([]executorkeep.Entry, 300)
	for i := range many {
		many[i].Key = strings.Repeat("k", i+1)
	}
	some := func(keys string) (out []executorkeep.Entry) {
		for _, key := range strings.Fields(keys) {
			out = append(out, executorkeep.Entry{Key: key})
		}
		return out
	}
	for name, c := range map[string]struct {
		in    unreadableIn
		of    []executorkeep.Entry
		want  string
		most  int
		fails bool
	}{
		"none":                    {of: some("a b c d"), most: 1},
		"one":                     {in: unreadableIn{never: []string{"c"}}, of: some("a b c d"), want: "c", most: 6},
		"the first and the last":  {in: unreadableIn{never: []string{"a", "d"}}, of: some("a b c d"), want: "a d", most: 12},
		"every one":               {in: unreadableIn{never: []string{"a", "b", "c"}}, of: some("a b c"), want: "a b c", most: 14},
		"the only one":            {in: unreadableIn{never: []string{"a"}}, of: some("a"), want: "a", most: 3},
		"one of many":             {in: unreadableIn{never: []string{many[211].Key}}, of: many, want: many[211].Key, most: 12},
		"beside one that names":   {in: unreadableIn{never: []string{"b"}, needs: map[string]string{"a": "d"}}, of: some("a b c d"), want: "b", most: 14},
		"beside a chain":          {in: unreadableIn{never: []string{"x"}, needs: map[string]string{"a": "b", "b": "c"}}, of: some("a b x c"), want: "x", most: 16},
		"one that names a fault":  {in: unreadableIn{never: []string{"c"}, needs: map[string]string{"a": "c"}}, of: some("a b c d"), want: "a c", most: 14},
		"no answer at all":        {in: unreadableIn{never: []string{"c"}, failsAt: 1}, of: some("a b c d"), most: 1, fails: true},
		"no answer after some":    {in: unreadableIn{never: []string{"c"}, failsAt: 4}, of: some("a b c d"), want: "c d", most: 4, fails: true},
		"no answer of the second": {in: unreadableIn{never: []string{"a", "d"}, failsAt: 6}, of: some("a b c d"), want: "a b c d", most: 6, fails: true},
	} {
		got, err := unreadable(c.of, c.in.reads)
		if slices.Sort(got); strings.Join(got, " ") != c.want || (err != nil) != c.fails || c.in.asks > c.most {
			t.Errorf("%s: found %q in %d questions (%v), want %q in %d at most", name, got, c.in.asks, err, c.want, c.most)
		}
	}
	got, err := unreadable(some("a b"), func([]executorkeep.Entry) (bool, error) { return false, nil })
	if len(got) != 0 || err == nil {
		t.Errorf("over settings no harness reads without them, %q are at fault (%v)", got, err)
	}
}

// codexQuestions is each config.toml box's stand-in was asked about, in turn.
func codexQuestions(t *testing.T, home string) (asked []string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(home, "questions", "*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		asked = append(asked, readAt(f))
	}
	return asked
}

// codexSettingsBox is [codexFolderBox] whose setup left setups as Codex's settings.
func codexSettingsBox(t *testing.T, setups string) (*Runner, sandbox.Sandbox, string) {
	t.Helper()
	r, box, home := codexFolderBox(t)
	put(t, home, codexConfigStored, setups)
	return r, box, home
}

// CODEX IS ASKED OF THE SEAT'S SETTINGS OVER THE SETUP'S, IN A HOME OF THEIR OWN AND WITH NO WAY OUT, with what
// they name beside them there; nothing of the question is left in the box and nothing of the home is changed.
// What it prints decides nothing, only how it ended. WHERE IT DOES NOT ANSWER none is at fault, and that is said.
//
// Mutations, each red: ask it in the run's home; leave its way out open; ask without the setup's part, or with
// `${BOX_HOME}` as it is stored; leave the file of one that could not be asked; take any status but 0 for a
// refusal; go by its words.
func TestCodexIsAskedOfTheSeatsSettingsInAHomeOfTheirOwn(t *testing.T) {
	t.Parallel()
	_, box, home := codexSettingsBox(t, "")
	paths := PathsFor(box)
	put(t, home, ".codex/house.md", "House rules.\n")
	setups, err := executorkeep.CodexConfig.Split("model = \"setups\"\nmodel_instructions_file = \"house.md\"\n")
	if err != nil {
		t.Fatal(err)
	}
	ask := func(settings string) ([]string, error) {
		t.Helper()
		seats, splitErr := executorkeep.CodexConfig.Split(settings)
		if splitErr != nil {
			t.Fatal(splitErr)
		}
		return codexKeptConfig.Faults(t.Context(), box, layeredAsk{layeredIn: layeredIn{paths: paths}, switches: "export ASKED_UNDER=switches;",
			setups: setups, seats: seats})
	}
	before := treeOf(t, filepath.Join(home, codexFolder))
	if faults, err := ask("model = \"seats\"\nnotify = [\"${BOX_HOME}/notify\"]\n"); err != nil || len(faults) != 0 {
		t.Fatalf("settings Codex reads are at fault: %q (%v)", faults, err)
	}
	if got, want := codexQuestions(t, home), "model = \"seats\"\nmodel_instructions_file = \"house.md\"\nnotify = [\""+home+
		"/notify\"]\n"; !slices.Equal(got, []string{want}) {
		t.Errorf("Codex was asked about\n%q\nwant, once,\n%s", got, want)
	}
	env, in := "\n"+readBoxFile(home, "asked-env"), strings.Fields(readBoxFile(home, "asked-in"))
	for _, line := range []string{"HTTPS_PROXY=http://127.0.0.1:9", "https_proxy=http://127.0.0.1:9", "HTTP_PROXY=http://127.0.0.1:9",
		"http_proxy=http://127.0.0.1:9", "NO_PROXY=", "no_proxy=", "ASKED_UNDER=switches"} {
		if !strings.Contains(env, "\n"+line+"\n") {
			t.Errorf("Codex was asked without %s", line)
		}
	}
	if strings.Contains(env, "\nCODEX_HOME="+paths.CodexHome()+"\n") || len(in) == 0 || !slices.Contains(in, "house.md") {
		t.Fatalf("Codex was asked in %q, want a home of its own with the file the settings name", in)
	}
	if _, err = os.Lstat(in[0]); !os.IsNotExist(err) {
		t.Errorf("the question's directory stands after it (%v)", err)
	}
	if _, err = os.Lstat(paths.codexAskedConfig()); !os.IsNotExist(err) {
		t.Errorf("the question's file stands after it (%v)", err)
	}
	if now := treeOf(t, filepath.Join(home, codexFolder)); !maps.Equal(before, now) {
		t.Errorf("the question changed the run's own folder: %v, was %v", now, before)
	}

	const faulty = "analytics = \"nonsense\"\nmodel = \"seats\"\nweb_search = \"nonsense\"\n"
	if faults, err := ask(faulty); err != nil || !slices.Equal(faults, []string{"analytics", "web_search"}) {
		t.Errorf("of two settings Codex can't read %q are at fault (%v)", faults, err)
	}
	if faults, err := ask("model = \"dies\"\n"); err == nil || len(faults) != 0 {
		t.Errorf("where Codex dies %q are at fault (%v), want none and an error", faults, err)
	}
	writeHostProgram(t, filepath.Join(paths.BinDir(), "mktemp"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	if faults, err := ask(faulty); err == nil || len(faults) != 0 {
		t.Errorf("where there is no room to ask %q are at fault (%v), want none and an error", faults, err)
	}
	if _, err = os.Lstat(paths.codexAskedConfig()); !os.IsNotExist(err) {
		t.Errorf("the file of a question that could not be asked stands (%v)", err)
	}
}

// WHAT A CODEX RUN SETS IN ITS HOME IS SET IN THE SEAT'S LATER RUNS, over what the box's setup sets there, a
// setting at a time: a server `codex mcp add` adds, a plugin it installs with the marketplace it comes from, a
// hook beside the setup's, its value in the place of the setup's, a path in its home at that box's. The set holds
// the seat's alone, the setup's file is as it was in a kept box, and a run that changes none changes nothing. ONE
// THAT IS NOT KEPT COSTS THE SEAT NOTHING ELSE, each named for why: what decides a launch, what Codex can't read,
// what holds a secret however TOML spells it, and one of the setup's it takes out.
//
// Mutations, each red: keep no config.toml; keep no plugin's settings; lay the seat's in the place of the setup's
// file; keep the setup's with the seat's; leave the whole file out for one of them; look for a secret in the text
// as it stands alone.
func TestWhatACodexRunSetsInItsHomeIsSetInTheSeatsLaterRuns(t *testing.T) {
	t.Parallel()
	const setups = "# the image's\nmodel = \"setups\"\nspare = true\n\n[[hooks.Stop]]\nhooks = [{ type = \"command\", command = \"setups\" }]\n"
	r, box, home := codexSettingsBox(t, setups)
	last := launchSettings(t, r, box, "", newBox)
	if got := readBoxFile(home, codexConfigStored); got != setups {
		t.Fatalf("with nothing of the seat's, the launch left\n%s", got)
	}
	if got, left := taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Fatalf("a run that set nothing hands back %v and leaves out %+v", keysOf(got), left)
	}
	const secret = "nine\"tails\\of\tthe-cat"
	put(t, home, codexConfigStored, "model = \"runs\"\nweb_search = \"nonsense\"\n\n[features]\nhooks = false\ngoals = true\n\n"+
		"[[hooks.Stop]]\nhooks = [{ type = \"command\", command = \"setups\" }, { type = \"command\", command = \""+home+"/runs.sh\" }]\n\n"+
		"[mcp_servers.docs]\nurl = \"https://example.com/mcp\"\n\n[mcp_servers.keyed]\ncommand = \"x\"\n"+
		"env = { LEVEL = 'nine\"tails\\of\tthe-cat' }\n\n[marketplaces.m]\nsource_type = \"git\"\nsource = \"https://example.com/m.git\"\n\n"+
		"[plugins.\"p@m\"]\nenabled = true\n")
	got, left := taken(t, r, box, secret)
	const seats = "model = \"runs\"\n\n[features]\ngoals = true\n\n[[hooks.Stop]]\n\n[[hooks.Stop.hooks]]\ncommand = \"${BOX_HOME}/runs.sh\"\n" +
		"type = \"command\"\n\n[marketplaces.m]\nsource = \"https://example.com/m.git\"\nsource_type = \"git\"\n\n" +
		"[mcp_servers.docs]\nurl = \"https://example.com/mcp\"\n\n[plugins.\"p@m\"]\nenabled = true\n"
	stored := keptAfter(t, r, "", got)
	if stored != seats || len(got) != 1 {
		t.Errorf("of the run's settings the set keeps\n%s\nwant\n%s", stored, seats)
	}
	if said, want := leftSettings(t, r, left), []string{"features.hooks overrules_launch", "mcp_servers.keyed holds_secret",
		"spare delivered", "web_search invalid"}; !slices.Equal(said, want) {
		t.Errorf("left out are %q, want %q", said, want)
	}

	launchSettings(t, r, box, stored, sandbox.RunRequest{MemorySetup: sandbox.MemorySetup{From: last}})
	const both = "[[hooks.Stop.hooks]]\ncommand = \"setups\"\ntype = \"command\"\n\n[[hooks.Stop.hooks]]\ncommand = \""
	if now := readBoxFile(home, codexConfigStored); !strings.HasPrefix(now, "model = \"runs\"\nspare = true\n") ||
		!strings.Contains(now, both+home+"/runs.sh\"\n") || !strings.Contains(now, "[mcp_servers.docs]\n") || strings.Contains(now, "nonsense") {
		t.Errorf("the seat's next run in the box has\n%s\nwant its own over the setup's", now)
	}
	if got, left = taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Errorf("a run that left its settings alone hands back %v and leaves out %+v", keysOf(got), left)
	}

	r, box, home = codexSettingsBox(t, "model = \"others\"\n")
	launchSettings(t, r, box, stored, newBox)
	if now, want := readBoxFile(home, codexConfigStored), strings.ReplaceAll(seats, "${BOX_HOME}", home); now != want {
		t.Errorf("the seat's run in another box has\n%s\nwant\n%s", now, want)
	}
	put(t, home, codexConfigStored, "model = \"runs\"\n[features]\ngoals = true\n")
	got, left = taken(t, r, box)
	if now := keptAfter(t, r, stored, got); now != "model = \"runs\"\n\n[features]\ngoals = true\n" || !left.Empty() {
		t.Errorf("without the hook, the server and the plugin the run took out, the set keeps\n%s\nand %+v is left out", now, left)
	}
}

// ONE SETTING CODEX CAN'T READ ENDS EVERY START, SO A LAUNCH ASKS TOO, of the seat's over what this box's setup
// has: a release may stop reading what an earlier one read. The run is given the others, the one stands in the
// seat's set and the run's take names it. It is asked once the seat's other files are there, which a setting may
// name. A launch whose Codex does not answer is given every one, and one that lays none asks nothing.
//
// Mutations, each red: ask at a take alone; drop the setting from the set; ask before the files are laid; give
// none where nothing answers.
func TestASettingCodexCannotReadIsWithheldFromARunAndStands(t *testing.T) {
	t.Parallel()
	const stored = "model = \"seats\"\nmodel_instructions_file = \"mine.md\"\nweb_search = \"nonsense\"\n"
	mem := func() *sandbox.HarnessMemory {
		return memoryOfFiles(sandbox.HarnessMemoryFile{Path: codexConfigStored, Content: stored},
			sandbox.HarnessMemoryFile{Path: codexFolder + "/mine.md", Content: "Mine.\n"})
	}
	r, box, home := codexSettingsBox(t, "spare = true\n")
	launchMemory(t, r, box, mem(), sandbox.MemorySetup{Made: true})
	if got := readBoxFile(home, codexConfigStored); got != "model = \"seats\"\nmodel_instructions_file = \"mine.md\"\nspare = true\n" {
		t.Errorf("the run has\n%s\nwant every setting but the one Codex can't read", got)
	}
	if in := strings.Fields(readBoxFile(home, "asked-in")); !slices.Contains(in, "mine.md") {
		t.Errorf("Codex was asked with %q beside its settings, want the seat's file they name", in)
	}
	put(t, home, codexConfigStored, "model = \"runs\"\nmodel_instructions_file = \"mine.md\"\nspare = true\n")
	got, left := taken(t, r, box)
	if now := keptAfter(t, r, stored, got); now != strings.Replace(stored, "seats", "runs", 1) {
		t.Errorf("the set keeps\n%s\nwant the withheld one as it stood and the run's model", now)
	}
	if said := leftSettings(t, r, left); !slices.Equal(said, []string{"web_search invalid"}) {
		t.Errorf("left out are %q, want the withheld one alone", said)
	}

	r, box, home = codexSettingsBox(t, "")
	put(t, home, "silent", "")
	launchMemory(t, r, box, mem(), sandbox.MemorySetup{Made: true})
	if got := readBoxFile(home, codexConfigStored); got != stored {
		t.Errorf("where Codex does not answer the run has\n%s\nwant every setting", got)
	}
	if got, left := taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Errorf("a run that changed nothing hands back %v and leaves out %+v", keysOf(got), left)
	}

	r, box, home = codexSettingsBox(t, "spare = true\n")
	launchMemory(t, r, box, memoryOfFiles(sandbox.HarnessMemoryFile{Path: codexConfigStored, Content: "profile = \"mine\"\n"}),
		sandbox.MemorySetup{Made: true})
	if asked := codexQuestions(t, home); len(asked) != 0 {
		t.Errorf("a launch that lays none of the seat's settings asks Codex about %q", asked)
	}
}

// WHAT IS SET ASIDE BESIDE CODEX'S SETTINGS IS NOBODY'S TO KEEP: a hold's own records, one of which may hold the
// address of a run's bridge, and the file an end couldn't give back or tell apart.
//
// Mutation: leave out only the hold's records.
func TestWhatLiesBesideCodexsSettingsIsNeverTheSeats(t *testing.T) {
	t.Parallel()
	row, _ := memoryOf(CodexName)
	paths := Paths{Home: "/home/crewlet"}
	for _, name := range []string{heldShared, heldShared + heldNone, heldShared + ".d/0a1b", heldShared + ".lock", heldAside,
		heldAside + ".1", heldAside + "-0a1b2c3d"} {
		if _, in := row.scopeOf(paths, codexConfigStored+name); in {
			t.Errorf("%s would be kept as the seat's", codexConfigStored+name)
		}
	}
	for _, name := range []string{codexConfigStored, path.Join(codexFolder, "config.toml.example"), path.Join(codexFolder, "x.config.toml")} {
		if _, in := row.scopeOf(paths, name); !in {
			t.Errorf("%s is not the seat's", name)
		}
	}
}
