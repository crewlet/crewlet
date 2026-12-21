package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/repoconfig"
)

// homeRefused is the launch's refusal of r's home, nil where it took it.
func homeRefused(t *testing.T, err error) *homeRefusal {
	t.Helper()
	var refused *homeRefusal
	if err != nil && !errors.As(err, &refused) {
		t.Fatalf("the launch failed other than on its home: %v", err)
	}
	return refused
}

// A HOME DECLARING THE RUN'S HOOK OR SERVER REFUSES THE START, naming the
// file, before any checkout is judged: each hooks.json and mcp_config.json
// agy loads from the home (the customization root's, the root spellings',
// and their plugins' and the antigravity-cli home's plugins'), where its hook
// is a top-level key or its server one of `mcpServers`, or where the file
// holds no JSON whose keys can be read. A file agy does not load, a
// checkout's, Crewlet's own server name and the name elsewhere pass.
//
// Mutations, each red: drop a spelling, the customization root or the
// plugin-only directory; take a plugin-only directory's root files; hold the
// home to Crewlet's own name; judge the checkouts first.
func TestAHomeDeclaringTheRunsHookOrServerRefusesTheStart(t *testing.T) {
	t.Parallel()
	const both = `{"crewlet_cd34":{"enabled":false},"mcpServers":{"crewlet_ab12":{}}}`
	const hook, server = "declares a hook named crewlet_cd34", "declares an MCP server named crewlet_ab12"
	type homeCase struct{ file, body, refused string }
	cases := map[string]homeCase{
		"no file":             {},
		"not loaded":          {".gemini/plugins/p/hooks.json", both, ""},
		"too deep":            {".agents/plugins/m/p/hooks.json", both, ""},
		"cli home root":       {".gemini/antigravity-cli/hooks.json", both, ""},
		"cli home servers":    {".gemini/antigravity-cli/mcp_config.json", both, ""},
		"a checkout's":        {"repo/.agents/hooks.json", both, ""},
		"a checkout's plugin": {"repo/.agent/plugins/p/hooks/hooks.json", both, ""},
		"crewlet's own":       {".gemini/config/mcp_config.json", `{"mcpServers":{"crewlet":{}}}`, ""},
		"in a command":        {".agents/mcp_config.json", `{"mcpServers":{"ci":{"command":"crewlet_ab12"}}}`, ""},
		"hook as server":      {".agents/mcp_config.json", `{"mcpServers":{},"crewlet_cd34":{}}`, ""},
		"another hook":        {".gemini/config/hooks.json", `{"ci":{"enabled":false}}`, ""},
		"config hooks":        {".gemini/config/hooks.json", both, hook},
		"config servers":      {".gemini/config/mcp_config.json", both, server},
		"garbled servers": {".gemini/config/mcp_config.json", `{"mcpServers":`,
			"holds no MCP servers the launch can read"},
		"garbled hooks": {".agents/hooks.json", `["crewlet_cd34"]`, "holds no hooks the launch can read"},
	}
	for _, plugins := range []string{".gemini/config/plugins/p/", ".gemini/antigravity-cli/plugins/p/"} {
		for f, what := range map[string]string{"hooks.json": hook, "hooks/hooks.json": hook, "mcp_config.json": server} {
			cases[plugins+f] = homeCase{plugins + f, both, what}
		}
	}
	for _, dir := range repoconfig.Roots(repoconfig.AntigravityCLI) {
		for f, what := range map[string]string{"hooks.json": hook, "mcp_config.json": server,
			"plugins/p/hooks.json": hook, "plugins/p/hooks/hooks.json": hook, "plugins/p/mcp_config.json": server} {
			cases[dir+"/"+f] = homeCase{dir + "/" + f, both, what}
		}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := map[string]string{"repo/.git/": "", ".gemini/config/hooks.json": `{"someone_else":{}}`}
			if tc.file != "" {
				files[tc.file] = tc.body
			}
			r := newRepoRun(t, files)
			_, err := r.launchHome(t, gated(), nil)
			refused := homeRefused(t, err)
			switch {
			case (refused != nil) != (tc.refused != ""):
				t.Errorf("refused the start %v, want %v: %v", refused != nil, tc.refused != "", err)
			case refused == nil:
			case refused.file != filepath.Join(r.work, tc.file) || !strings.HasPrefix(refused.what, tc.refused):
				t.Errorf("the refusal names %q and %q, want %q and %q", refused.file, refused.what,
					filepath.Join(r.work, tc.file), tc.refused)
			default:
				if _, serr := os.Stat(r.state); !errors.Is(serr, fs.ErrNotExist) {
					t.Errorf("the launch went on to its checkouts past a refused home (%v)", serr)
				}
			}
		})
	}
}

// A HOME DEFINING THE RUN'S AGENT REFUSES THE START, naming the file: in the
// customization root's agents directory or a root spelling's, by the file's
// name or its frontmatter's `name:`, quoted or not. Another or a longer name,
// a checkout's definition and the antigravity-cli home's agents pass.
//
// Mutations, each red: drop a spelling; match the file's name alone; take
// agents from a plugin-only directory.
func TestAHomeDefiningTheRunsAgentRefusesTheStart(t *testing.T) {
	t.Parallel()
	named := func(name string) string { return "---\nname: " + name + "\ntools: []\n---\nbody\n" }
	type agentCase struct {
		file, body string
		refused    bool
	}
	cases := map[string]agentCase{
		"config by name":  {".gemini/config/agents/mine.md", named(runAgent), true},
		"config by file":  {".gemini/config/agents/" + runAgent + ".md", "no frontmatter\n", true},
		"quoted name":     {"_agent/agents/mine.md", named(`"` + runAgent + `"`), true},
		"another name":    {".agents/agents/" + "crewlet-000000.md", named("crewlet-000000"), false},
		"a longer name":   {".agents/agents/mine.md", named(runAgent + "0"), false},
		"a checkout's":    {"repo/.agents/agents/" + runAgent + ".md", named(runAgent), false},
		"cli home agents": {".gemini/antigravity-cli/agents/" + runAgent + ".md", named(runAgent), false},
	}
	for _, dir := range repoconfig.Roots(repoconfig.AntigravityCLI) {
		cases[dir+" by file"] = agentCase{dir + "/agents/" + runAgent + ".md", "no frontmatter\n", true}
		cases[dir+" by name"] = agentCase{dir + "/agents/mine.md", named(runAgent), true}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRepoRun(t, map[string]string{"repo/.git/": "", tc.file: tc.body})
			_, err := r.launchHome(t, gated(), nil)
			refused := homeRefused(t, err)
			const what = "defines an agent named " + runAgent + ", the name of this run's own agent"
			switch {
			case (refused != nil) != tc.refused:
				t.Errorf("refused the start %v, want %v: %v", refused != nil, tc.refused, err)
			case refused != nil && (refused.file != filepath.Join(r.work, tc.file) || refused.what != what):
				t.Errorf("the refusal names %q and %q, want %q and %q", refused.file, refused.what,
					filepath.Join(r.work, tc.file), what)
			}
		})
	}
}

// A HOME FILE SWAPPED FOR A FIFO IS NEVER WAITED ON, AND ONE THAT CANNOT BE
// READ REFUSES THE START: where a process in a reused box puts a FIFO at a
// hooks.json the launch found, between its listing and its open, or a
// directory at an agents file between its stat and its read, the open answers
// at once and the start is refused, the launch unable to tell whether the
// file names the run's own. A hang is bounded by the test binary's -timeout.
// Not parallel: it stands in for checkoutFiles.
//
// Mutations, each red: read a home file past checkoutFiles (os.ReadFile:
// nothing is swapped); answer an unreadable file as naming nothing.
func TestAHomeFileSwappedOrUnreadableRefusesTheStartAtOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		file, body, says string
		dir              bool
	}{
		"fifo at hooks.json": {".gemini/config/hooks.json", `{"someone_else":{}}`,
			"holds no hooks the launch can read", false},
		"dir at an agents file": {".agents/agents/a.md", "---\nname: someone-else\n---\n",
			"cannot be read to tell whether it defines this run's own agent", true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepoRun(t, map[string]string{tc.file: tc.body})
			swap := swapAt(t, filepath.Base(r.work), 1, tc.file)
			swap.dir = tc.dir
			_, err := r.launchHome(t, gated(), nil)
			refused := homeRefused(t, err)
			if !swap.swapped || refused == nil || refused.file != filepath.Join(r.work, tc.file) ||
				!strings.HasPrefix(refused.what, tc.says) {
				t.Errorf("swapped %v; the launch answered %v, want the home's %s refused: %s", swap.swapped, err,
					tc.file, tc.says)
			}
		})
	}
}

// A REFUSED HOME FAILS CHECKOUT-LAUNCH ON ONE LINE OF ITS OWN: it exits 1,
// its stderr naming the file quoted, so a plugin directory named with a
// newline forges no line, and what it declares. Not parallel: the adapter
// runs in its working directory.
//
// Mutations, each red: exit 0 on a refused home; write the file unquoted.
func TestARefusedHomeFailsTheLaunchOnALineOfItsOwn(t *testing.T) {
	const plugin = "x\nnotehelper: y"
	r := newRepoRun(t, map[string]string{".gemini/config/plugins/" + plugin + "/hooks.json": `{"crewlet_cd34":{}}`})
	rc := gated()
	rc.Home = agyHome(r.work)
	raw, err := json.Marshal(launchConfig{State: r.state, Agents: r.agents, RepoConfig: rc,
		checkoutSpec: agyLaunchSpec()})
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "launch.json")
	if err = os.WriteFile(config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(r.work)
	var stderr bytes.Buffer
	code := runCheckoutLaunch(t.Context(), flags{config: config}, strings.NewReader(""), &bytes.Buffer{}, &stderr,
		func(string) string { return "" })
	file := filepath.Join(r.work, ".gemini/config/plugins", plugin, "hooks.json")
	want := `notehelper: the home's "` + strings.ReplaceAll(file, "\n", `\n`) + `" declares a hook named ` +
		"crewlet_cd34, a name Crewlet keeps for its own, so the run does not start: change it there\n"
	if code != exitError || stderr.String() != want {
		t.Errorf("checkout-launch exited %d saying\n%q\nwant %d saying\n%q", code, stderr.String(), exitError, want)
	}
}
