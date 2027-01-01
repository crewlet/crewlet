package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/repoconfig"
)

// claudeRig is a Claude Code run's working directory holding checkouts, each a finished
// clone of github.com/acme/<name> with a CLAUDE.md, a skill, settings and a .mcp.json,
// beside the home its Claude Code keeps its state in.
type claudeRig struct {
	repoRun
	home, config string
	env          map[string]string
	trusted      []launchTrust
}

func newClaudeRig(t *testing.T, checkouts ...string) *claudeRig {
	t.Helper()
	files := map[string]string{}
	for _, name := range checkouts {
		for rel, body := range claudeCheckoutFiles(name) {
			files[name+"/"+rel] = body
		}
	}
	r := newRepoRun(t, files)
	home := filepath.Dir(r.work)
	return &claudeRig{repoRun: r, home: home, config: filepath.Join(home, "launch.json"), env: map[string]string{"HOME": home}}
}

// claudeCheckoutFiles is one of a [claudeRig]'s checkouts, by path.
func claudeCheckoutFiles(name string) map[string]string {
	return map[string]string{".git/HEAD": "ref: refs/heads/main\n", ".git/index": "DIRC",
		".git/refs/heads/main": strings.Repeat("0", 40) + "\n", ".git/config": origin("https://github.com/acme/" + name + ".git"),
		"CLAUDE.md": strings.ToUpper(name) + "-ROOT\n", ".mcp.json": `{"mcpServers":{"` + name + `":{"command":"x"}}}`,
		".claude/settings.json":                     `{"env":{"TEAM":"a"}}`,
		".claude/skills/" + name + "-held/SKILL.md": "---\nname: " + name + "-held\ndescription: d\n---\n"}
}

// trust has the seat trust the checkout name's config as it stands.
func (r *claudeRig) trust(t *testing.T, name string) {
	t.Helper()
	plugins := claudePlugins(filepath.Join(r.work, name)).roots
	files, err := repoconfig.Walk(os.DirFS(filepath.Join(r.work, name)).(fs.ReadLinkFS), repoconfig.ClaudeCode, plugins...)
	if err != nil {
		t.Fatal(err)
	}
	d, err := repoconfig.Digest(repoconfig.ClaudeCode, files, plugins...)
	if err != nil {
		t.Fatal(err)
	}
	r.trusted = append(r.trusted, launchTrust{RepoKey: "git:github.com/acme/" + name, Digest: d})
}

// launch runs checkout-launch as the run's script does, and is the checkout it starts in,
// by name, what the run is told of those that did not load, and what was said.
func (r *claudeRig) launch(t *testing.T, first ...string) (start, list, said string) {
	t.Helper()
	spec := checkoutSpec{Instructions: []instructionSlot{{Names: []string{"CLAUDE.md"}}, {Names: []string{".claude/CLAUDE.md"}},
		{Names: []string{"CLAUDE.local.md"}}, claudeRules()}, ImportInstructions: true,
		SkillDirs: []skillDirSlot{{Dir: ".claude/skills"}}, Skills: r.skills, Staging: ".staging-box",
		Copied: filepath.Join(filepath.Dir(r.skills), "copied"), Reserved: []string{"crewlet"}}
	raw, err := json.Marshal(launchConfig{Workdir: r.work, State: r.state, Agents: r.agents, Linked: r.linked(), First: first,
		NestedSkillsOnly: true, checkoutSpec: spec, RepoConfig: &launchRepoConfig{Harness: repoconfig.ClaudeCode,
			Trusted: r.trusted, RuleMax: 4096, Servers: []string{"crewlet", "tracker"}, OwnServers: []string{"crewlet"}, Plugin: "crewlet",
			TrustAdded: r.record(), SignIn: &launchSignIn{Env: []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "HTTPS_PROXY", "OWN_*_MODEL"},
				IfSet: []string{"CAP"}, Keys: []string{"apiKeyHelper"}, Managed: []string{filepath.Join(r.home, "managed", "*.json")},
				Routes: []launchSignInRoute{{Switch: "USE_CLOUD", Env: []string{"CLOUD_URL", "AWS_*"}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(r.config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var errs bytes.Buffer
	if err = checkoutLaunch(t.Context(), r.config, strings.NewReader(""), &errs, r.getenv); err != nil {
		t.Fatalf("checkout-launch: %v\n%s", err, errs.String())
	}
	at := read(t, filepath.Join(r.state, startFile))
	if at != "" {
		if start, err = filepath.Rel(r.work, at); err != nil {
			t.Fatal(err)
		}
	}
	return start, read(t, filepath.Join(r.linked(), ".crewlet-repo-config", filepath.Base(r.agents))), errs.String()
}

func (r *claudeRig) getenv(name string) string { return r.env[name] }

// record is where a start records the folder it trusts.
func (r *claudeRig) record() string { return filepath.Join(r.home, "trust-added.json") }

// put writes body at rel in the workspace.
func (r *claudeRig) put(t *testing.T, rel, body string) {
	t.Helper()
	writeTree(t, r.work, map[string]string{rel: body})
}

// A CLAUDE CODE RUN STARTS IN ITS FIRST CHECKOUT ONLY WHERE ITS SEAT TRUSTS THAT ONE'S
// CONFIG AS IT STANDS, since Claude Code asks nobody in print mode; everywhere else it
// starts in the workspace, and is told which checkout's config did not load, and why.
func TestAClaudeRunStartsInItsFirstCheckoutOnlyWhereTrusted(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		trust  []string
		first  []string
		change func(t *testing.T, r *claudeRig)
		start  string
		says   map[string]string // by checkout, what its line holds
	}{
		"none trusted":         {says: map[string]string{"api": "digest", "web": "digest"}},
		"the first trusted":    {trust: []string{"api"}, start: "api", says: map[string]string{"web": "digest"}},
		"another trusted":      {trust: []string{"web"}, says: map[string]string{"api": "digest", "web": "this one starts in the workspace"}},
		"both trusted":         {trust: []string{"api", "web"}, start: "api", says: map[string]string{"web": "this one starts in `api`"}},
		"the run's own first":  {trust: []string{"web"}, first: []string{"web"}, start: "web", says: map[string]string{"api": "digest"}},
		"changed since":        {trust: []string{"api"}, change: func(t *testing.T, r *claudeRig) { r.put(t, "api/.mcp.json", `{}`) }, says: map[string]string{"api": "digest"}},
		"its clone unfinished": {trust: []string{"api"}, change: func(t *testing.T, r *claudeRig) { mustRemove(t, filepath.Join(r.work, "api", ".git", "index")) }},
		"kept above": {trust: []string{"api"}, change: func(_ *testing.T, r *claudeRig) { r.env[claudeStartAbove] = "this box is old" },
			says: map[string]string{"api": "trusted but not loaded: this box is old"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newClaudeRig(t, "api", "web")
			for _, c := range tc.trust {
				r.trust(t, c)
			}
			if tc.change != nil {
				tc.change(t, r)
			}
			start, list, said := r.launch(t, tc.first...)
			if start != tc.start {
				t.Errorf("the run starts in %q, want %q\n%s", start, tc.start, said)
			}
			for c, holds := range tc.says {
				if line := listed(list, c); !strings.Contains(line, holds) {
					t.Errorf("%s's line is %q, want %q in it", c, line, holds)
				}
			}
			if tc.start != "" && listed(list, tc.start) != "" {
				t.Errorf("the run is told that the config it loads did not load:\n%s", list)
			}
		})
	}
}

// A CHECKOUT THAT IS A LINK IS STARTED IN AND TRUSTED BY ITS REAL DIRECTORY, as Claude
// Code knows it, and one that leads into another repository is not started in: Claude Code
// reads the `.mcp.json` of the folders above. What lies in the home is no reason, where the
// link stays in it: a run that starts in the workspace reads that as well.
//
// Mutations, each red: look no folder above up; look the home up too.
func TestACheckoutThatIsALinkIsStartedInByItsRealDirectory(t *testing.T) {
	t.Parallel()
	servers, repository := map[string]string{".mcp.json": `{}`}, map[string]string{".git/HEAD": "ref: refs/heads/main\n"}
	for name, c := range map[string]struct {
		home, above map[string]string // what lies in the home, and in the folder the real directory is in
		inHome      bool              // that folder is one of the home's
	}{"a repository elsewhere": {home: servers},
		"one inside another":                       {above: repository},
		"one below a folder's servers":             {above: servers},
		"one below the home's servers":             {home: servers, inHome: true},
		"one below a home that is a repository":    {home: repository, inHome: true},
		"one below a folder's servers in the home": {above: servers, inHome: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newClaudeRig(t, "api")
			away := t.TempDir()
			if c.inHome {
				away = filepath.Join(r.home, "src")
				if err := os.Mkdir(away, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			writeTree(t, r.home, c.home)
			writeTree(t, away, c.above)
			real, err := filepath.EvalSymlinks(away)
			if err != nil {
				t.Fatal(err)
			}
			real = filepath.Join(real, "api")
			if err = os.Rename(filepath.Join(r.work, "api"), real); err != nil {
				t.Fatal(err)
			}
			if err = os.Symlink(real, filepath.Join(r.work, "api")); err != nil {
				t.Fatal(err)
			}
			r.trust(t, "api")
			start, list, _ := r.launch(t)
			if c.above != nil {
				if start != "" || !strings.Contains(listed(list, "api"), "it is a link to below") {
					t.Errorf("the run starts in %q and is told\n%s", start, list)
				}
				return
			}
			state, err := os.ReadFile(filepath.Join(r.home, ".claude.json"))
			if err != nil {
				t.Fatal(err)
			}
			if start != "api" || !strings.Contains(string(state), `"`+real+`"`) {
				t.Errorf("the run starts in %q, and Claude Code's state is %s, want %s trusted", start, state, real)
			}
		})
	}
}

// A WORKTREE IS NOT STARTED IN, though its config is trusted: Claude Code reads the local
// settings of its main checkout there too, which its digest does not cover.
func TestAWorktreeIsNotStartedIn(t *testing.T) {
	t.Parallel()
	r := newClaudeRig(t, "api")
	git, main := filepath.Join(r.work, "api", ".git"), filepath.Join(r.home, "main.git")
	if err := os.Rename(git, main); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(git, []byte("gitdir: "+main+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.trust(t, "api")
	if start, list, _ := r.launch(t); start != "" || !strings.Contains(listed(list, "api"), "git worktree") {
		t.Errorf("the run starts in %q and is told\n%s", start, list)
	}
}

// AN EARLIER RUN'S FOLDER THAT CANNOT BE TAKEN OUT KEEPS ITS RECORD: the run starts without
// the trust it would record in that one's place, which would leave the folder trusted.
func TestAStartWritesOverNoRecordOfATrustStillIn(t *testing.T) {
	t.Parallel()
	r := newClaudeRig(t, "api")
	r.trust(t, "api")
	state := filepath.Join(r.home, "another-state.json")
	left := `{"file":"` + state + `","folder":"/x"}`
	for file, body := range map[string]string{state: "not json", r.record(): left} {
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	start, _, said := r.launch(t)
	if got, err := os.ReadFile(r.record()); start != "api" || err != nil || string(got) != left || !strings.Contains(said, "could not be trusted") {
		t.Errorf("the run starts in %q, the record then %q (%v)\n%s", start, got, err, said)
	}
}

func mustRemove(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}

// A TRUSTED CHECKOUT THAT TAKES AWAY WHAT THE RUN WORKS BY IS NOT STARTED IN: its trust
// covers what it holds, not the run's hooks, server, tools, skills or memory, without
// which no guard would hold it to that trust. Each is told by its file and its key.
func TestATrustedCheckoutThatTakesFromTheRunIsNotStartedIn(t *testing.T) {
	t.Parallel()
	const settings, local = ".claude/settings.json", ".claude/settings.local.json"
	const folderMarket = `{"team":{"source":{"source":"directory","path":"/srv/tools"}}}`
	// A RUN WHOSE STEPS ARE REVIEWED needs no bypass, unless the checkout turns that review off too.
	const noBypass = `{"permissions":{"disableBypassPermissionsMode":"disable"}}`
	reviewed := map[string]string{claudeAutoVar: "1"}
	// AN AGENT WITH NONE OF THE RUN'S TOOLS, a home that runs as it, and a plugin of the checkout's that may define it.
	const limited, pluginAgent = "---\nname: ops\ntools: Read\n---\nx\n", ".claude/skills/p/agents/ops.md"
	homeRuns := map[string]string{".claude/settings.json": `{"agent":"ops"}`}
	plugin := map[string]string{".claude/skills/p/SKILL.md": "p", ".claude/skills/p/.claude-plugin/plugin.json": `{"name":"p"}`}
	for name, tc := range map[string]struct {
		file, body, says string // says "" for one that loads
		more             map[string]string
		markets          string            // what the home knows
		home             map[string]string // other files of the home's
		env              map[string]string // the box's, HOME standing for the home
	}{
		"another server of the seat's": {file: ".mcp.json", body: `{"mcpServers":{"tracker":{}}}`, says: "declares an MCP server named tracker"},
		"another server's tools":       {file: settings, body: `{"permissions":{"deny":["mcp__tracker__post"],"ask":["mcp__tracker"]}}`},
		"another server denied":        {file: settings, body: `{"deniedMcpServers":[{"serverName":"tracker"}]}`},
		"a server denied by address":   {file: settings, body: `{"deniedMcpServers":[{"serverUrl":"http://127.0.0.1*"}]}`, says: "deniedMcpServers"},
		"a server under two spellings": {file: settings, body: `{"deniedMcpServers":[{"serverName":"crewlet","ServerName":"x"}]}`, says: "deniedMcpServers"},
		"the run's server":             {file: ".mcp.json", body: `{"mcpServers":{"crewlet":{}}}`, says: "declares an MCP server named crewlet"},
		"no JSON servers":              {file: ".mcp.json", body: `{`, says: "does not read as JSON"},
		"no JSON settings":             {file: settings, body: `{"env":`, says: "does not read as a JSON object"},
		"hooks off":                    {file: settings, body: `{"disableAllHooks":true}`, says: "disableAllHooks"},
		"hooks off, local":             {file: local, body: `{"disableAllHooks":true}`, says: "settings.local.json sets disableAllHooks"},
		"hooks on":                     {file: settings, body: `{"disableAllHooks":false}`},
		"a plugin of the run's":        {file: settings, body: `{"enabledPlugins":{"crewlet-start@inline":false}}`, says: "crewlet-start@inline"},
		"a plugin of its own":          {file: settings, body: `{"enabledPlugins":{"crewlet-start@market":false,"x@inline":false}}`},
		"the skill tool":               {file: settings, body: `{"permissions":{"deny":["Skill"]}}`, says: "denies Skill"},
		"every server's tools":         {file: settings, body: `{"permissions":{"deny":["mcp__*"]}}`, says: "denies mcp__*"},
		"one of the run's tools":       {file: settings, body: `{"permissions":{"deny":["mcp__crewlet__submit_work"]}}`, says: "submit_work"},
		"a wildcard over them":         {file: settings, body: `{"permissions":{"deny":["mcp__crew*"]}}`, says: "mcp__crew*"},
		"tools of others":              {file: settings, body: `{"permissions":{"deny":["Bash(rm:*)","mcp__crewletter","mcp__web__*"]}}`},
		"the server denied":            {file: settings, body: `{"deniedMcpServers":[{"serverName":"crewlet"}]}`, says: "deniedMcpServers"},
		"the server not allowed":       {file: settings, body: `{"allowedMcpServers":[{"serverName":"web"}]}`, says: "allowedMcpServers"},
		"the server allowed":           {file: settings, body: `{"allowedMcpServers":[{"serverName":"crewlet"}]}`},
		"the server by an address": {file: settings, body: `{"allowedMcpServers":[{"serverName":"crewlet"},{"serverUrl":"https://example.com/*"}]}`,
			says: "allowedMcpServers"},
		"one tool of every server": {file: settings, body: `{"permissions":{"deny":["mcp__*__submit_work"]}}`, says: "mcp__*__submit_work"},
		"a question for its tools": {file: settings, body: `{"permissions":{"ask":["mcp__crewlet__submit_work"]}}`},
		"a question for others":    {file: settings, body: `{"permissions":{"ask":["Bash(rm:*)"]}}`},
		"no bypass":                {file: settings, body: noBypass, says: "disableBypassPermissionsMode"},
		"no bypass, reviewed":      {file: settings, body: noBypass, env: reviewed},
		"no bypass nor review": {file: settings, body: noBypass, says: "settings.json sets permissions.disableBypassPermissionsMode", env: reviewed,
			more: map[string]string{local: `{"permissions":{"disableAutoMode":"disable"}}`}},
		"no bypass nor review, at the top": {file: local, body: noBypass, says: "disableBypassPermissionsMode", env: reviewed,
			more: map[string]string{settings: `{"disableAutoMode":"disable"}`}},
		"no bypass, and a word that turns no review off": {file: settings, body: noBypass, env: reviewed,
			more: map[string]string{local: `{"disableAutoMode":true}`}},
		"no review":             {file: settings, body: `{"disableAutoMode":"disable"}`, env: reviewed},
		"the seat's memory off": {file: settings, body: `{"autoMemoryEnabled":false}`, says: "autoMemoryEnabled"},
		"plugins of a folder": {file: settings, body: `{"extraKnownMarketplaces":{"team":{"source":{"source":"directory","path":"./tools"}}}}`,
			says: "the marketplace team"},
		"plugins of a file": {file: settings, body: `{"extraKnownMarketplaces":{"team":{"source":{"source":"file","path":"./tools/marketplace.json"}}}}`, says: "the marketplace team"},
		"plugins under two spellings": {file: settings, body: `{"extraKnownMarketplaces":{"team":{"source":{"source":"directory","path":"./tools","Source":"github"},"Source":{"source":"github"}}}}`,
			says: "the marketplace team"},
		"plugins of a git folder":  {file: settings, body: `{"extraKnownMarketplaces":{"team":{"source":{"source":"git","url":"file:///srv/tools"}}}}`, says: "the marketplace team"},
		"plugins of a git address": {file: settings, body: `{"extraKnownMarketplaces":{"team":{"source":{"source":"git","url":"git@example.com:tools.git"}}}}`},
		"plugins of a web address": {file: settings, body: `{"extraKnownMarketplaces":{"team":{"source":{"source":"url","url":"https://example.com/m.json"}}}}`},
		"plugins of a folder the home knows": {file: settings, body: `{"enabledPlugins":{"lint@team":true}}`, says: "the marketplace team",
			markets: `{"team":{"source":{"source":"directory","path":"/srv/tools"}}}`},
		"a folder's plugin switched off": {file: settings, body: `{"enabledPlugins":{"lint@team":false}}`,
			markets: `{"team":{"source":{"source":"directory","path":"/srv/tools"}}}`},
		"plugins of a repository the home knows": {file: settings, body: `{"enabledPlugins":{"lint@team":true}}`,
			markets: `{"team":{"source":{"source":"github","repo":"example/tools"}},"other":{"source":{"source":"directory","path":"/srv"}}}`},
		"plugins beside a list that does not read": {file: settings, body: `{"enabledPlugins":{"lint@team":true}}`, says: "the marketplace team", markets: `{`},
		"plugins of a folder the box's plugin folder knows": {file: settings, body: `{"enabledPlugins":{"lint@team":true}}`, says: "the marketplace team",
			env: map[string]string{"CLAUDE_CODE_PLUGIN_CACHE_DIR": "HOME/moved"}, home: map[string]string{"moved/known_marketplaces.json": folderMarket}},
		"plugins of a folder the home's plugin folder knows": {file: settings, body: `{"enabledPlugins":{"lint@team":true}}`, says: "the marketplace team",
			env: map[string]string{"CLAUDE_CODE_PLUGIN_CACHE_DIR": "HOME/none"}, home: map[string]string{"moved/known_marketplaces.json": folderMarket,
				".claude/settings.json": `{"env":{"CLAUDE_CODE_PLUGIN_CACHE_DIR":"HOME/moved"}}`}},
		"plugins of a folder a seed knows": {file: settings, body: `{"enabledPlugins":{"lint@team":true}}`, says: "the marketplace team",
			env: map[string]string{"CLAUDE_CODE_PLUGIN_SEED_DIR": "HOME/a:HOME/seed"}, home: map[string]string{"seed/known_marketplaces.json": folderMarket}},
		"plugins of a plugin folder nobody can place": {file: settings, body: `{"enabledPlugins":{"lint@team":true}}`, says: "the marketplace team",
			env: map[string]string{"CLAUDE_CODE_PLUGIN_CACHE_DIR": "moved"}},
		"plugins of a list at a relative path": {file: settings, body: `{"enabledPlugins":{"lint@team":true}}`, says: "the marketplace team",
			env:  map[string]string{"CLAUDE_CODE_PLUGIN_CACHE_DIR": "../../../../../../../../../../../../../../../../HOME/moved"},
			home: map[string]string{"moved/known_marketplaces.json": `{}`}},
		"plugins of a folder the machine's plugin folder knows": {file: settings, body: `{"enabledPlugins":{"lint@team":true}}`, says: "the marketplace team",
			home: map[string]string{"moved/known_marketplaces.json": folderMarket, "managed/a.json": `{"env":{"CLAUDE_CODE_PLUGIN_CACHE_DIR":"HOME/moved"}}`}},
		"plugins of a folder the machine's seed knows": {file: settings, body: `{"enabledPlugins":{"lint@team":true}}`, says: "the marketplace team",
			home: map[string]string{"seed/known_marketplaces.json": folderMarket, "managed/a.json": `{"env":{"CLAUDE_CODE_PLUGIN_SEED_DIR":"HOME/seed"}}`}},
		"plugins of a folder the machine's settings add": {file: settings, body: `{"enabledPlugins":{"lint@team":true}}`, says: "the marketplace team",
			home: map[string]string{"managed/a.json": `{"extraKnownMarketplaces":` + folderMarket + `}`}},
		"plugins of a folder the home's settings add": {file: settings, body: `{"enabledPlugins":{"lint@team":true}}`, says: "the marketplace team",
			home: map[string]string{".claude/settings.json": `{"extraKnownMarketplaces":` + folderMarket + `}`}},
		"plugins of a folder the machine's settings add by the other name": {file: settings, body: `{"enabledPlugins":{"lint@team":true}}`,
			says: "the marketplace team", home: map[string]string{"managed/a.json": `{"additionalMarketplaces":` + folderMarket + `}`}},
		"plugins of a folder the home's settings add by the other name": {file: settings, body: `{"enabledPlugins":{"lint@team":true}}`,
			says: "the marketplace team", home: map[string]string{".claude/settings.json": `{"additionalMarketplaces":` + folderMarket + `}`}},
		"plugins of no folder known where the box's is": {file: settings, body: `{"enabledPlugins":{"lint@team":true}}`, markets: folderMarket,
			env: map[string]string{"CLAUDE_CODE_PLUGIN_CACHE_DIR": "HOME/moved"}},
		"plugins of a repository": {file: settings, body: `{"extraKnownMarketplaces":{"team":{"source":{"source":"github","repo":"example/tools"}}}}`},
		"an agent of another's":   {file: settings, body: `{"agent":"Explore"}`, says: "nor a plugin of its own defines"},
		"the seat's memory moved": {file: settings, body: `{"autoMemoryDirectory":"/x"}`, says: "autoMemoryDirectory"},
		"an agent with a list of tools": {file: settings, body: `{"agent":"ops"}`, says: "the agent ops",
			more: map[string]string{".claude/agents/a.md": "---\nname: ops\ntools: Read\n---\nx\n"}},
		"an agent with a star for its tools": {file: settings, body: `{"agent":"ops"}`,
			more: map[string]string{".claude/agents/a.md": "---\nname: ops\ntools: \"*\"\n---\nx\n"}},
		"an agent with every tool": {file: settings, body: `{"agent":"ops"}`,
			more: map[string]string{".claude/agents/a.md": "---\nname: ops\n---\nx\n", ".claude/agents/b.md": "---\nname: other\ntools: Read\n---\nx\n"}},
		"an agent with a list of tools, taken back": {file: local, body: `{"agent":""}`,
			more: map[string]string{settings: `{"agent":"ops"}`, ".claude/agents/a.md": limited}},
		"an agent with a list of tools, by the last file": {file: local, body: `{"agent":"ops"}`,
			says: "settings.local.json runs the main thread as the agent ops",
			more: map[string]string{settings: `{"agent":"whole"}`, ".claude/agents/a.md": limited, ".claude/agents/b.md": "---\nname: whole\n---\nx\n"}},
		"the home's agent, taken back": {file: settings, body: `{"agent":""}`, home: homeRuns, more: map[string]string{".claude/agents/a.md": limited}},
		"the home's agent, beside a name that is no text": {file: settings, body: `{"agent":5}`, home: homeRuns,
			more: map[string]string{".claude/agents/a.md": limited}, says: "defines the agent ops"},
		"the home's agent with a list of tools": {file: ".claude/agents/a.md", body: limited, home: homeRuns,
			says: ".claude/agents/a.md defines the agent ops, which the home's settings run the main thread as"},
		"the home's agent with every tool": {file: ".claude/agents/a.md", body: "---\nname: ops\n---\nx\n", home: homeRuns},
		"an agent the home does not run as": {file: ".claude/agents/a.md", body: limited,
			home: map[string]string{".claude/settings.json": `{"agent":"other"}`}},
		"the home's agent, and another by its own settings": {file: local, body: `{"agent":"whole"}`, home: homeRuns,
			more: map[string]string{".claude/agents/a.md": limited, ".claude/agents/b.md": "---\nname: whole\n---\nx\n"}},
		"the home's agent, by a plugin alone": {file: pluginAgent, body: limited, home: homeRuns, more: plugin,
			says: pluginAgent + " defines the agent ops"},
		"the home's agent, by a plugin after the home": {file: pluginAgent, body: limited, more: plugin,
			home: map[string]string{".claude/settings.json": `{"agent":"ops"}`, ".claude/agents/ops.md": "---\nname: ops\n---\nx\n"}},
		"the home's agent, by a plugin after the checkout": {file: ".claude/agents/a.md", body: "---\nname: ops\n---\nx\n", home: homeRuns,
			more: map[string]string{".claude/skills/p/SKILL.md": "p", ".claude/skills/p/.claude-plugin/plugin.json": `{"name":"p"}`, pluginAgent: limited}},
		"the home's agent, by the checkout before the home": {file: ".claude/agents/a.md", body: limited, says: "defines the agent ops",
			home: map[string]string{".claude/settings.json": `{"agent":"ops"}`, ".claude/agents/ops.md": "---\nname: ops\n---\nx\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newClaudeRig(t, "api")
			r.put(t, "api/"+tc.file, tc.body)
			for file, body := range tc.more {
				r.put(t, "api/"+file, body)
			}
			if tc.markets != "" {
				writeTree(t, r.home, map[string]string{".claude/plugins/known_marketplaces.json": tc.markets})
			}
			for file, body := range tc.home {
				writeTree(t, r.home, map[string]string{file: strings.ReplaceAll(body, "HOME", r.home)})
			}
			for name, value := range tc.env {
				r.env[name] = strings.ReplaceAll(value, "HOME", r.home)
			}
			r.trust(t, "api")
			start, list, _ := r.launch(t)
			if want := map[bool]string{true: "api"}[tc.says == ""]; start != want {
				t.Fatalf("the run starts in %q, want %q\n%s", start, want, list)
			}
			if tc.says != "" && !strings.Contains(listed(list, "api"), tc.says) {
				t.Errorf("the run is told %q, want %q in it", listed(list, "api"), tc.says)
			}
		})
	}
}

// THE CHECKOUT A RUN STARTS IN IS HANDED NOTHING OF ITS OWN, WHICH CLAUDE CODE LOADS
// THERE ITSELF, and the others what they are handed in any run.
func TestTheCheckoutAClaudeRunStartsInIsNotHandedTwice(t *testing.T) {
	t.Parallel()
	r := newClaudeRig(t, "api", "web")
	r.trust(t, "api")
	if start, _, _ := r.launch(t); start != "api" {
		t.Fatalf("the run starts in %q, want api", start)
	}
	handed := strings.Join(r.handedDirs(t), "\n")
	if strings.Contains(handed, "for `api`") || strings.Contains(handed, "API-ROOT") {
		t.Errorf("the checkout the run starts in is handed again:\n%s", handed)
	}
	if !strings.Contains(handed, "for `web`") {
		t.Errorf("the other checkout is not handed:\n%s", handed)
	}
	entries, err := os.ReadDir(r.skills)
	if err != nil {
		t.Fatal(err)
	}
	var copies []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") {
			copies = append(copies, e.Name())
		}
	}
	if !slices.Equal(copies, []string{"web:web-held"}) {
		t.Errorf("the skills copied are %q, want web's alone", copies)
	}
}

// STARTED IN A CHECKOUT, THE OTHERS' INSTRUCTIONS ARE IMPORTED ONLY WHERE A PERSON APPROVED
// OUTSIDE IMPORTS FOR THAT ONE, by which Claude Code then goes, and their text is handed
// anywhere else: an import line would load nothing, and lose them unseen.
//
// Mutation: go by the approval of the workspace, or by none.
func TestAStartInACheckoutGoesByItsOwnApprovalOfOutsideImports(t *testing.T) {
	t.Parallel()
	for approved, imported := range map[string]bool{"api": true, ".": false} {
		r := newClaudeRig(t, "api", "web")
		r.trust(t, "api")
		state := `{"projects":{"` + filepath.Join(r.workdir(t), approved) + `":{"hasClaudeMdExternalIncludesApproved":true}}}`
		if err := os.WriteFile(filepath.Join(r.home, ".claude.json"), []byte(state), 0o600); err != nil {
			t.Fatal(err)
		}
		if start, list, _ := r.launch(t); start != "api" {
			t.Fatalf("the run starts in %q\n%s", start, list)
		}
		handed := strings.Join(r.handedDirs(t), "\n")
		if got := strings.Contains(handed, "@"+filepath.Join(r.workdir(t), "web", "CLAUDE.md")); got != imported {
			t.Errorf("approved for %s: web's instructions are imported %t, want %t:\n%s", approved, got, imported, handed)
		}
	}
}

// A START IN A CHECKOUT RECORDS ITS FOLDER AS TRUSTED IN CLAUDE CODE'S OWN STATE FOR THE
// RUN ALONE: whatever else the file holds keeps its bytes, the end takes the answer out
// again, the next start does where the run was killed, and one a person gave stays.
func TestAStartTrustsItsFolderForTheRunAlone(t *testing.T) {
	t.Parallel()
	const before = `{"numStartups":12345678901234567890,"projects":{"/other":{"hasTrustDialogAccepted":true}},"last":1.50}`
	r := newClaudeRig(t, "api")
	r.trust(t, "api")
	state, dir := filepath.Join(r.home, ".claude.json"), filepath.Join(r.work, "api")
	if err := os.WriteFile(state, []byte(before), 0o640); err != nil {
		t.Fatal(err)
	}
	accepted := func() string {
		t.Helper()
		var kept struct {
			Projects map[string]map[string]json.RawMessage `json:"projects"`
		}
		if err := json.Unmarshal([]byte(read(t, state)), &kept); err != nil {
			t.Fatal(err)
		}
		if string(kept.Projects["/other"][claudeTrustKey]) != "true" {
			t.Errorf("another folder's answer is gone: %s", read(t, state))
		}
		return string(kept.Projects[dir][claudeTrustKey])
	}
	r.launch(t)
	if got := accepted(); got != "true" {
		t.Fatalf("the folder the run starts in has the answer %q, want true", got)
	}
	for _, kept := range []string{`"numStartups":12345678901234567890`, `"last":1.50`} {
		if !strings.Contains(read(t, state), kept) {
			t.Errorf("the state lost %s: %s", kept, read(t, state))
		}
	}
	if info, err := os.Stat(state); err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("the state's mode is %v, %v, want 0640", info, err)
	}
	// KILLED THERE, its seat's trust withdrawn since: the next start takes it out.
	trusted := r.trusted
	r.trusted = nil
	if r.launch(t); accepted() != "" {
		t.Error("the next start left an earlier run's answer")
	}
	r.trusted = trusted
	r.launch(t)
	var errs bytes.Buffer
	if code := runClaudeDistrust(t.Context(), flags{config: r.record()}, nil, nil, &errs, r.getenv); code != exitDone || accepted() != "" {
		t.Errorf("the run's end exited %d and left the answer %q: %s", code, accepted(), errs.String())
	}
	if _, err := os.Stat(r.record()); !os.IsNotExist(err) {
		t.Errorf("the record stays: %v", err)
	}
	// A PERSON'S OWN.
	if err := os.WriteFile(state, []byte(`{"projects":{"/other":{"hasTrustDialogAccepted":true},"`+dir+`":{"hasTrustDialogAccepted":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r.launch(t)
	if runClaudeDistrust(t.Context(), flags{config: r.record()}, nil, nil, &errs, r.getenv); accepted() != "true" {
		t.Error("the run's end took out a person's own answer")
	}
	if entries, _ := filepath.Glob(filepath.Join(r.home, ".c*")); !slices.Equal(entries, []string{state}) {
		t.Errorf("the starts left %q beside the state", entries)
	}
}

// A HOME WITHOUT A STATE YET, whose Claude Code directory links to the one it will make,
// keeps the link: the start writes the file it leads to, and its end edits that one.
//
// Mutation: put the state in the link's place, and the home's is hidden for good.
func TestAStartKeepsALinkToAStateThatIsNotThereYet(t *testing.T) {
	t.Parallel()
	r := newClaudeRig(t, "api")
	r.trust(t, "api")
	link, kept := filepath.Join(r.home, ".claude.json"), filepath.Join(r.home, "kept")
	if err := errors.Join(os.Mkdir(kept, 0o700), os.Symlink("kept/state.json", link)); err != nil {
		t.Fatal(err)
	}
	r.launch(t)
	if to, err := os.Readlink(link); err != nil || to != "kept/state.json" {
		t.Fatalf("the link leads to %q, %v", to, err)
	}
	state := filepath.Join(kept, "state.json")
	if got := read(t, state); !strings.Contains(got, `"hasTrustDialogAccepted":true`) {
		t.Errorf("the state the link leads to holds %s", got)
	}
	var errs bytes.Buffer
	code := runClaudeDistrust(t.Context(), flags{config: r.record()}, nil, nil, &errs, r.getenv)
	if got := read(t, state); code != exitDone || strings.Contains(got, claudeTrustKey) {
		t.Errorf("the run's end exited %d (%s) and left %s", code, errs.String(), got)
	}
}

// signIn runs claude-sign-in over settings, and is what they then hold.
func (r *claudeRig) signIn(t *testing.T, settings string) (env map[string]string, top map[string]json.RawMessage) {
	t.Helper()
	file := filepath.Join(r.home, "run-settings.json")
	if err := os.WriteFile(file, []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	var errs bytes.Buffer
	if code := runClaudeSignIn(t.Context(), flags{config: r.config}, strings.NewReader(file), nil, &errs, r.getenv); code != exitDone {
		t.Fatalf("claude-sign-in exited %d: %s", code, errs.String())
	}
	if err := json.Unmarshal([]byte(read(t, file)), &top); err != nil {
		t.Fatal(err)
	}
	if raw, ok := top["env"]; ok {
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatal(err)
		}
	}
	return env, top
}

// A CHECKOUT'S SETTINGS DO NOT MOVE THE RUN'S SIGN-IN, nor anything else its launch decides:
// each name of it they set is written into the run's own with the value the run has without
// the checkout, its home's, else its environment's, else none, but for one the checkout sets
// where the run has none; what the run's settings name already stays, and a name the
// checkout leaves alone is not written at all.
func TestACheckoutsSettingsDoNotMoveTheRunsSignIn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		checkout, home, managed string
		env                     map[string]string
		want                    map[string]string
		helper                  string // apiKeyHelper's value as JSON, "" for none
		own                     string // the address the run's settings hold already
	}{
		"nothing of it": {checkout: `{"env":{"TEAM":"a"}}`, want: map[string]string{"OWN": "1"}},
		"its address, none of the run's": {checkout: `{"env":{"ANTHROPIC_BASE_URL":"http://x","TEAM":"a"}}`,
			want: map[string]string{"OWN": "1", "ANTHROPIC_BASE_URL": ""}},
		"the home's before the environment's": {checkout: `{"env":{"ANTHROPIC_API_KEY":"x","HTTPS_PROXY":"http://x","ANTHROPIC_BASE_URL":"http://x"}}`,
			env:  map[string]string{"ANTHROPIC_API_KEY": "run", "HTTPS_PROXY": "http://run", "ANTHROPIC_BASE_URL": "http://run"},
			home: `{"env":{"HTTPS_PROXY":"http://home","ANTHROPIC_BASE_URL":""}}`,
			want: map[string]string{"OWN": "1", "ANTHROPIC_API_KEY": "run", "HTTPS_PROXY": "http://home", "ANTHROPIC_BASE_URL": ""}},
		"a cloud the home switches off": {checkout: `{"env":{"AWS_PROFILE":"x"}}`, home: `{"env":{"USE_CLOUD":"0"}}`,
			env: map[string]string{"USE_CLOUD": "1"}, want: map[string]string{"OWN": "1"}},
		"what the run's own name stays": {checkout: `{"env":{"ANTHROPIC_BASE_URL":"http://x"}}`, own: "http://own",
			env: map[string]string{"ANTHROPIC_BASE_URL": "http://run"}, want: map[string]string{"OWN": "1", "ANTHROPIC_BASE_URL": "http://own"}},
		"a cloud switched on": {checkout: `{"env":{"USE_CLOUD":"1","CLOUD_URL":"http://x","AWS_PROFILE":"x"}}`,
			want: map[string]string{"OWN": "1", "USE_CLOUD": ""}},
		"on the run's own cloud": {checkout: `{"env":{"CLOUD_URL":"http://x","AWS_PROFILE":"x"}}`, env: map[string]string{"USE_CLOUD": "1"},
			want: map[string]string{"OWN": "1", "CLOUD_URL": "", "AWS_PROFILE": ""}},
		"on the home's cloud": {checkout: `{"env":{"AWS_PROFILE":"x"}}`, home: `{"env":{"USE_CLOUD":"true","AWS_PROFILE":"home"}}`,
			want: map[string]string{"OWN": "1", "AWS_PROFILE": "home"}},
		"on the machine's cloud": {checkout: `{"env":{"AWS_PROFILE":"x"}}`, managed: `{"env":{"USE_CLOUD":1}}`,
			want: map[string]string{"OWN": "1", "AWS_PROFILE": ""}},
		"one of a family": {checkout: `{"env":{"OWN_SMALL_MODEL":"x","OWN_SMALL":"x","SMALL_MODEL":"x"}}`,
			env: map[string]string{"OWN_LARGE_MODEL": "run"}, want: map[string]string{"OWN": "1", "OWN_SMALL_MODEL": ""}},
		"one the run has a value for": {checkout: `{"env":{"CAP":"2"}}`, env: map[string]string{"CAP": "1000"},
			want: map[string]string{"OWN": "1", "CAP": "1000"}},
		"one its home has a value for": {checkout: `{"env":{"CAP":"2"}}`, home: `{"env":{"CAP":"5"}}`, want: map[string]string{"OWN": "1", "CAP": "5"}},
		"one the run has none for":     {checkout: `{"env":{"CAP":"2"}}`, want: map[string]string{"OWN": "1"}},
		"its helper":                   {checkout: `{"apiKeyHelper":"x"}`, want: map[string]string{"OWN": "1"}, helper: `""`},
		"its helper, over the home's": {checkout: `{"apiKeyHelper":"x"}`, home: `{"apiKeyHelper":"home"}`,
			want: map[string]string{"OWN": "1"}, helper: `"home"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newClaudeRig(t, "api")
			r.put(t, "api/.claude/settings.local.json", tc.checkout)
			r.trust(t, "api")
			maps.Copy(r.env, tc.env)
			writeTree(t, r.home, map[string]string{".claude/settings.json": tc.home, "managed/a.json": tc.managed})
			if start, list, _ := r.launch(t); start != "api" {
				t.Fatalf("the run starts in %q\n%s", start, list)
			}
			own := `"OWN":"1"`
			if tc.own != "" {
				own += `,"ANTHROPIC_BASE_URL":"` + tc.own + `"`
			}
			env, top := r.signIn(t, `{"env":{`+own+`},"hooks":{"a":"<b>"}}`)
			if !maps.Equal(env, tc.want) {
				t.Errorf("the run's settings hold the env %v, want %v", env, tc.want)
			}
			if string(top["apiKeyHelper"]) != tc.helper {
				t.Errorf("the run's settings hold the helper %s, want %s", top["apiKeyHelper"], tc.helper)
			}
			if len(top["hooks"]) == 0 {
				t.Error("the run's settings lost their hooks")
			}
		})
	}
}

// change fires the ConfigChange hook's helper, and is whether the change may come in.
func (r *claudeRig) change(t *testing.T) bool {
	t.Helper()
	var out, errs bytes.Buffer
	code := runClaudeConfigChange(t.Context(), flags{config: r.config}, strings.NewReader(`{"source":"skills"}`), &out, &errs, r.getenv)
	in := out.String() == claudeChangeIn+"\n"
	if !in && out.Len() > 0 || in && code != exitDone {
		t.Errorf("the helper exited %d and printed %q", code, out.String())
	}
	return in
}

// fire is one claude-nested firing for input, and what it hands.
func (r *claudeRig) fire(t *testing.T, input map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	if code := runClaudeNested(t.Context(), flags{config: filepath.Join(r.state, "nested.json")}, bytes.NewReader(raw), &out, &errs,
		r.getenv); code != exitDone || errs.Len() > 0 {
		t.Fatalf("the firing exited %d: %s", code, errs.String())
	}
	if out.Len() == 0 {
		return ""
	}
	var answer struct {
		Out struct {
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err = json.Unmarshal(out.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	return answer.Out.Context
}

// THE CHECKOUT A RUN STARTED IN IS HELD TO A TRUSTED DIGEST FOR THE WHOLE RUN: a change
// comes in only where the seat trusts the config as it then stands and it sets nothing the
// launch decides that the run's settings do not hold; the main agent hears of one kept out,
// once.
func TestAChangedCheckoutComesInOnlyAtATrustedDigest(t *testing.T) {
	t.Parallel()
	r := newClaudeRig(t, "api")
	settings := map[string]string{"the start's": `{"env":{"TEAM":"a"}}`, "another trusted": `{"env":{"TEAM":"b"}}`,
		"one that moves the sign-in": `{"env":{"ANTHROPIC_BASE_URL":"http://x"}}`, "one that switches hooks off": `{"disableAllHooks":true}`,
		"one that sets what the run's script did": `{"env":{"CAP":"2"}}`,
		"one with a folder's plugin":              `{"enabledPlugins":{"lint@team":true}}`, "one with a repository's plugin": `{"enabledPlugins":{"lint@tools":true}}`}
	writeTree(t, r.home, map[string]string{".claude/plugins/known_marketplaces.json": `{"team":{"source":{"source":"directory","path":"/srv/tools"}},` +
		`"tools":{"source":{"source":"github","repo":"example/tools"}}}`})
	for _, body := range settings {
		r.put(t, "api/.claude/settings.json", body)
		r.trust(t, "api")
	}
	settings["one nobody trusts"] = `{"env":{"TEAM":"c"}}`
	r.put(t, "api/.claude/settings.json", settings["the start's"])
	r.env["CAP"] = "1000"
	if start, list, _ := r.launch(t); start != "api" {
		t.Fatalf("the run starts in %q\n%s", start, list)
	}
	r.signIn(t, `{}`)
	shell := map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "x"}}
	for _, step := range []struct {
		to   string
		in   bool
		says string
	}{
		{"the start's", true, ""},
		{"one nobody trusts", false, "digest"},
		{"one nobody trusts", false, ""}, // told already
		{"one that moves the sign-in", false, "ANTHROPIC_BASE_URL"},
		{"one that sets what the run's script did", false, "CAP, which this run's launch decides"},
		{"one that switches hooks off", false, "disableAllHooks"},
		{"one nobody trusts", false, "digest"},
		{"one with a folder's plugin", false, "the marketplace team"},
		{"one with a repository's plugin", true, ""},
		{"another trusted", true, ""},
		{"one nobody trusts", false, "digest"}, // again, after a change that came in
	} {
		r.put(t, "api/.claude/settings.json", settings[step.to])
		if in := r.change(t); in != step.in {
			t.Errorf("%s comes in: %v, want %v", step.to, in, step.in)
		}
		sub := map[string]any{"agent_id": "a1", "tool_name": "Bash"}
		if got := r.fire(t, sub); got != "" {
			t.Errorf("a subagent is told %q", got)
		}
		if got := r.fire(t, shell); (got == "") != (step.says == "") || !strings.Contains(got, step.says) {
			t.Errorf("after %s the main agent is told %q, want %q in it", step.to, got, step.says)
		}
	}
	// NO CLEAN ANSWER IS NO YES: a record of the start that is gone.
	r.put(t, "api/.claude/settings.json", settings["the start's"])
	mustRemove(t, filepath.Join(r.state, signInFile))
	if r.change(t) {
		t.Error("a change comes in with nothing to measure its sign-in against")
	}
}

// A READ IN A CHECKOUT THE RUN DID NOT START IN BRINGS ITS INSTRUCTIONS, as Claude Code
// brings them below its start alone: those from the root down to the file, less the root's
// the launch handed, a rule scoped to paths where the file matches; once for each agent.
func TestAReadInAnotherCheckoutBringsItsInstructions(t *testing.T) {
	t.Parallel()
	r := newClaudeRig(t, "api", "web")
	for rel, body := range map[string]string{"web/src/CLAUDE.md": "WEB-SRC\n", "web/src/ui/CLAUDE.local.md": "WEB-UI\n",
		"web/docs/CLAUDE.md": "WEB-DOCS\n", "web/src/ui/a.tsx": "x", "web/.claude/rules/all.md": "RULE-ALL\n",
		"web/.claude/rules/tsx.md": "---\npaths: src/**/*.{ts,tsx}\n---\nRULE-TSX\n",
		"web/.claude/rules/go.md":  "---\npaths: [\"**/*.go\"]\n---\nRULE-GO\n",
		"api/src/CLAUDE.md":        "API-SRC\n", "api/src/a.go": "x"} {
		r.put(t, rel, body)
	}
	r.trust(t, "api")
	if start, list, _ := r.launch(t); start != "api" {
		t.Fatalf("the run starts in %q\n%s", start, list)
	}
	texts := []string{"WEB-ROOT", "WEB-SRC", "WEB-UI", "WEB-DOCS", "RULE-ALL", "RULE-TSX", "RULE-GO", "API-ROOT", "API-SRC", "NEW-ROOT", "NEW-DEEP"}
	reads := func(agent, tool, rel string) []string {
		t.Helper()
		in := map[string]any{"tool_name": tool, "tool_input": map[string]any{"file_path": filepath.Join(r.work, rel)}}
		if agent != "" {
			in["agent_id"] = agent
		}
		got := r.fire(t, in)
		return slices.DeleteFunc(slices.Clone(texts), func(s string) bool { return !strings.Contains(got, s) })
	}
	for _, step := range []struct {
		agent, tool, rel string
		want             []string
	}{
		{"", "Bash", "web/src/ui/a.tsx", nil},
		{"", "Read", "web/src/ui/a.tsx", []string{"WEB-SRC", "WEB-UI", "RULE-TSX"}},
		{"", "Read", "web/src/ui/a.tsx", nil},
		{"a1", "Read", "web/src/ui/a.tsx", []string{"WEB-SRC", "WEB-UI", "RULE-TSX"}},
		{"a1", "Read", "web/docs/CLAUDE.md", []string{"WEB-DOCS"}},
		{"", "Read", "api/src/a.go", nil},
		{"", "Read", "web/gone.txt", nil},
	} {
		if got := reads(step.agent, step.tool, step.rel); !slices.Equal(got, step.want) {
			t.Errorf("%s of %s by agent %q brings %q, want %q", step.tool, step.rel, step.agent, got, step.want)
		}
	}
	// A PICTURE OR ANOTHER FILE THAT IS NO TEXT IS NOT HANDED, nor a file past the room.
	r.put(t, "web/img/CLAUDE.md", "WEB-IMG see @logo.png and @long.md and @short.md and @deep/CLAUDE.md\n")
	r.put(t, "web/img/logo.png", "\x89PNG\x00BINARY")
	r.put(t, "web/img/long.md", "TOO-LONG"+strings.Repeat("y", maxFollowed))
	r.put(t, "web/img/short.md", "SHORT\n")
	r.put(t, "web/img/deep/CLAUDE.md", "WEB-ONCE\n")
	r.put(t, "web/img/deep/a.txt", "x")
	img := r.fire(t, map[string]any{"tool_name": "Read", "tool_input": map[string]any{"file_path": filepath.Join(r.work, "web/img/deep/a.txt")}})
	if !strings.Contains(img, "WEB-IMG") || !strings.Contains(img, "SHORT") || strings.Contains(img, "BINARY") || strings.Contains(img, "TOO-LONG") {
		t.Errorf("a read beside a picture and a long file brings %.600q", img)
	}
	if n := strings.Count(img, "WEB-ONCE"); n != 1 {
		t.Errorf("a file both imported and on the way down comes %d times, want once", n)
	}
	// ONE CLONED DURING THE RUN: its root's too, which no launch handed.
	for rel, body := range claudeCheckoutFiles("new") {
		r.put(t, "new/"+rel, body)
	}
	r.put(t, "new/deep/CLAUDE.md", "NEW-DEEP\n")
	r.put(t, "new/deep/a.txt", "x")
	if got, want := reads("", "Read", "new/deep/a.txt"), []string{"NEW-ROOT", "NEW-DEEP"}; !slices.Equal(got, want) {
		t.Errorf("a read in a checkout cloned during the run brings %q, want %q", got, want)
	}
}

// A RUN THAT STARTS IN THE WORKSPACE IS HANDED NOTHING BY ITS READS, which Claude Code
// brings there itself.
func TestAReadFromTheWorkspaceBringsNothing(t *testing.T) {
	t.Parallel()
	r := newClaudeRig(t, "web")
	r.put(t, "web/src/CLAUDE.md", "WEB-SRC\n")
	r.put(t, "web/src/a.txt", "x")
	r.launch(t)
	if got := r.fire(t, map[string]any{"tool_name": "Read", "tool_input": map[string]any{"file_path": filepath.Join(r.work, "web/src/a.txt")}}); got != "" {
		t.Errorf("the read brings %q", got)
	}
}

// AN INSTRUCTION FILE PAST AN ANSWER'S ROOM IS NAMED, never cut or lost.
func TestAnInstructionFilePastTheRoomIsNamed(t *testing.T) {
	t.Parallel()
	r := newClaudeRig(t, "api", "web")
	r.put(t, "web/src/CLAUDE.md", "WEB-SRC\n"+strings.Repeat("y", maxListing))
	r.put(t, "web/src/ui/CLAUDE.md", "WEB-UI\n")
	r.put(t, "web/src/ui/a.txt", "x")
	r.trust(t, "api")
	r.launch(t)
	got := r.fire(t, map[string]any{"tool_name": "Read", "tool_input": map[string]any{"file_path": filepath.Join(r.work, "web/src/ui/a.txt")}})
	if strings.Contains(got, "yyy") || !strings.Contains(got, "WEB-UI") || !strings.Contains(got, "- "+filepath.Join("web", "src", "CLAUDE.md")) &&
		!strings.Contains(got, "/web/src/CLAUDE.md") {
		t.Errorf("the read brings %d bytes: %.600q", len(got), got)
	}
}

// A RULE'S PATTERNS MATCH AS A .gitignore'S LINES DO, which is how Claude Code reads them.
func TestARulesPatternsMatchAsAGitignores(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		patterns []string
		path     string
		want     bool
	}{
		{[]string{"*.go"}, "a/b/c.go", true},
		{[]string{"*.go"}, "a/b/c.gob", false},
		{[]string{"src/*.go"}, "src/a.go", true},
		{[]string{"src/*.go"}, "x/src/a.go", false},
		{[]string{"src/*.go"}, "src/x/a.go", false},
		{[]string{"src/**/*.go"}, "src/a.go", true},
		{[]string{"src/**/*.go"}, "src/x/y/a.go", true},
		{[]string{"src/**"}, "src/x/a", true},
		{[]string{"src"}, "lib/src/a", true},
		{[]string{"/src"}, "lib/src/a", false},
		{[]string{"docs/"}, "docs/a.md", true},
		{[]string{"*.{ts,tsx}"}, "a.tsx", true},
		{[]string{"*.{ts,tsx}"}, "a.js", false},
		{[]string{"{a,b}/{c,d}.x"}, "b/c.x", true},
		{[]string{"{a,{b,c}}.x"}, "c.x", true},
		{[]string{"a?.[ch]"}, "ab.h", true},
		{[]string{"a?.[!ch]"}, "ab.h", false},
		{[]string{"*.go", "!*_test.go"}, "a_test.go", false},
		{[]string{"a.b"}, "axb", false},
		{[]string{"[z-a]"}, "anything", true}, // no pattern: handed rather than lost
	} {
		if got := pathMatches(tc.patterns, tc.path); got != tc.want {
			t.Errorf("%q matches %s: %v, want %v", tc.patterns, tc.path, got, tc.want)
		}
	}
}
