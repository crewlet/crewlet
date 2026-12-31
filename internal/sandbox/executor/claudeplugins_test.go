package executor_test

import (
	"cmp"
	"encoding/json"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// claudePluginsView is a stand-in `claude` whose init event names the plugins of
// $HOME/plugins, after a start hook's, and which then answers, or, where $HOME/waits is,
// waits for good, so that only the script ends it. Where $HOME/blinds is, what the start
// judged is gone by then; where $HOME/gone is, the note helper; where $HOME/breaks is, that
// one fails when it is asked for the init event; and where $HOME/mute is, there is none.
//
// Nor is there one where $HOME/breaks is: a look that began before the helper was swapped may
// still be reading, and would find the event and call the start good. The start hook's line,
// written after the swap, has the script ask the helper that fails.
const claudePluginsView = `#!/bin/sh
case "$1" in --version) echo '2.1.358 (Claude Code)'; exit 0;; esac
cat > /dev/null
[ ! -f "$HOME/blinds" ] || find "$HOME/.crewlet" -name start-plugins.json -exec rm {} +
[ ! -f "$HOME/gone" ] || find "$HOME/.crewlet" -name claude-notehelper -exec rm {} +
[ ! -f "$HOME/breaks" ] || { h=$(find "$HOME/.crewlet" -name claude-notehelper); cp -p "$h" "$h.real"
printf '%s\n' '#!/bin/sh' 'case "$*" in *claude-init*) exit 1;; esac' 'exec "$0.real" "$@"' > "$h.next"; chmod 700 "$h.next"; mv "$h.next" "$h"; }
printf '%s\n' '{"type":"system","subtype":"hook_started","hook_event":"SessionStart"}'
[ -f "$HOME/mute" ] || [ -f "$HOME/breaks" ] || printf '{"type":"system","subtype":"init","cwd":"/w","session_id":"s","tools":["Bash"],"mcp_servers":[],"model":"m","plugins":%s}\n' "$(cat "$HOME/plugins")"
while [ -f "$HOME/waits" ]; do sleep 1; done
echo '{"type":"result","subtype":"success","is_error":false,"result":"done"}'
`

// A CLAUDE CODE RUN IN A CHECKOUT ENDS WHERE IT LOADED A PLUGIN FROM A FOLDER ITS SEAT DID
// NOT TRUST, its failure naming both; one that lacks a plugin the checkout switches on says
// so in its transcript and works on; one whose plugins could not be looked at ends too, but
// for one whose stream does not say, which says that; and a run started in the workspace is
// asked nothing.
//
// Mutations, each red: leave the look at the plugins out of the run's script; take one that
// says nothing for a yes, or a helper that fails; end a run whose stream has no event, or
// say nothing of it; have the helper name no plugin in the stream.
func TestAClaudeRunEndsOnAPluginItsSeatDidNotTrust(t *testing.T) {
	t.Parallel()
	const settings = `{"extraKnownMarketplaces":{"team":{"source":{"source":"directory","path":"./tools"}}},"enabledPlugins":{"lint@team":true}}`
	for name, tc := range map[string]struct {
		plugins    string // HERE standing for the checkout, HOME for the box's home
		untrusted  bool
		with       string // the file of the box's home that has the stand-in do otherwise
		fails, say string
		notes      string // in the transcript
	}{
		"the trusted folder's": {plugins: `[{"name":"lint","path":"HERE/tools/lint","source":"lint@team"}]`},
		"another folder's": {plugins: `[{"name":"lint","path":"HOME/old/lint","source":"lint@team"}]`,
			fails: `it loaded the plugin "lint@team" from "HOME/old/lint"`},
		"a look that fails": {plugins: `[{"name":"lint","path":"HERE/tools/lint","source":"lint@team"}]`, with: "/blinds",
			fails: "the plugins Claude Code started with could not be held to the trusted config"},
		"a helper that is gone": {plugins: `[{"name":"lint","path":"HERE/tools/lint","source":"lint@team"}]`, with: "/gone",
			fails: "could not be held to the trusted config of the checkout it starts in: "},
		"a helper that fails": {plugins: `[{"name":"lint","path":"HERE/tools/lint","source":"lint@team"}]`, with: "/breaks",
			fails: "Crewlet's helper could not read what it started with"},
		"no init event": {plugins: `[]`, with: "/mute",
			say: "could not tell which plugins Claude Code started with: no init event was read in its stream"},
		"none": {plugins: `[]`, notes: "[note] the plugin lint@team, which ~/workspace/app/.claude/settings.json switches on, " +
			"did not load: Claude Code does not say why\n"},
		"a run in the workspace": {plugins: `[{"name":"lint","path":"HOME/old/lint","source":"lint@team"}]`,
			untrusted: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := standInBox(t, executor.NewClaudeCode(), map[string]string{"claude": claudePluginsView})
			app := box.Home() + "/workspace/app"
			plantFile(t, app+"/.claude/settings.json", settings)
			plantFile(t, app+"/tools/.claude-plugin/marketplace.json", `{"name":"team","plugins":[{"name":"lint","source":"./lint"}]}`)
			plantFile(t, app+"/tools/lint/.claude-plugin/plugin.json", `{"name":"lint"}`)
			plantCopilotClone(t, app)
			at := strings.NewReplacer("HERE", app, "HOME", box.Home()).Replace
			plantFile(t, box.Home()+"/plugins", at(tc.plugins))
			if tc.fails != "" {
				plantFile(t, box.Home()+"/waits", "")
			}
			if tc.with != "" {
				plantFile(t, box.Home()+tc.with, "")
			}
			trusts := &sandbox.RepoConfigLaunch{RepoConfigTrusts: sandbox.RepoConfigTrusts{Harness: repoconfig.ClaudeCode}}
			if !tc.untrusted {
				trusts.Trusted = []sandbox.RepoConfigTrusted{{RepoKey: "git:github.com/acme/app", Digest: pluginsDigest(t, app, "tools")}}
			}
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", RepoConfig: trusts})
			said := boxFileIfAny(executor.PathsFor(box).Err())
			if res.Success != (tc.fails == "") || !strings.Contains(res.Error, at(tc.fails)) {
				t.Errorf("the run ended %t with %q, want %q in it\n%s", res.Success, res.Error, at(tc.fails), said)
			}
			if tc.say == "" && strings.Contains(said, "lint@team") && tc.fails == "" || !strings.Contains(said, tc.say) {
				t.Errorf("the run says %q, want %q in it", said, tc.say)
			}
			if tc.notes == "" && strings.Contains(res.Transcript, "did not load") || !strings.HasPrefix(res.Transcript+"\n", tc.notes) {
				t.Errorf("the transcript is %q, want it to begin with %q", res.Transcript, tc.notes)
			}
			// By which a run whose harness printed nothing is told from one whose harness did.
			if stream := boxFile(t, box, executor.PathsFor(box).Stream()); !tc.untrusted && !strings.HasPrefix(stream, `{"type":"crewlet.`) {
				t.Errorf("the run's own line does not begin its stream as one: %.200q", stream)
			}
		})
	}
}

// EVERY CLAUDE CODE RUN HAS ITS PLUGINS FROM ITS FIRST REQUEST AND IS NO PLUGIN'S AGENT: its script
// has Claude Code fetch them before it, where its box says nothing of that, and its settings name
// an agent nobody defines, whichever of their files the run is handed, and hold what they held. In
// a repository its seat trusts too, whose settings may name one of their own.
//
// Mutations, each red: leave the step out; set the variable over the box's; hold an agent the
// repository's settings name; hold it before the file is chosen; look at the workspace alone.
func TestAClaudeRunHasItsPluginsAndIsNoneOfTheirAgents(t *testing.T) {
	t.Parallel()
	bridge := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:9/mcp", AlwaysLoaded: true}}
	for name, tc := range map[string]struct {
		settings   string // the checkout's, which the seat trusts where it is set
		env        map[string]string
		servers    map[string]sandbox.MCPServer
		sync, runs string
	}{
		"in the workspace": {sync: "1", runs: "crewlet:none"},
		"by a box that has them come beside it": {env: map[string]string{"CLAUDE_CODE_SYNC_PLUGIN_INSTALL": "0"}, sync: "0",
			runs: "crewlet:none"},
		"with the bridge's guard":              {servers: bridge, sync: "1", runs: "crewlet:none"},
		"in a trusted repository":              {settings: `{"env":{"TEAM":"a"}}`, sync: "1", runs: "crewlet:none"},
		"in one that names an agent it has":    {settings: `{"agent":"lead"}`, sync: "1"},
		"in one that names one, by its bridge": {settings: `{"agent":"lead"}`, servers: bridge, sync: "1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, app := claudeStartBox(t, "2.1.358", cmp.Or(tc.settings, "{}"))
			plantFile(t, app+"/.claude/agents/lead.md", "---\nname: lead\ndescription: d\n---\nLead.\n")
			req := sandbox.RunRequest{Brief: "go", Env: tc.env, MCPServers: tc.servers, RepoConfig: claudeTrusts(t, app, cmp.Or(tc.settings, "{}"))}
			if tc.settings == "" {
				req.RepoConfig.Trusted = nil
			}
			runObserved(t, runner, box, req)
			seen := func(name string) string { return boxFileIfAny(box.Home() + "/seen/" + name) }
			if got, inside := strings.TrimSpace(seen("pwd")), tc.settings != ""; (got == app) != inside {
				t.Fatalf("the run started in %q\n%s", got, boxFileIfAny(executor.PathsFor(box).Err()))
			}
			if got := envOf(seen("env"))["CLAUDE_CODE_SYNC_PLUGIN_INSTALL"]; got != tc.sync {
				t.Errorf("Claude Code is told %q of fetching the plugins first, want %q", got, tc.sync)
			}
			var settings struct {
				Agent   string            `json:"agent"`
				Cleanup int               `json:"cleanupPeriodDays"`
				Env     map[string]string `json:"env"`
			}
			if err := json.Unmarshal([]byte(seen("settings")), &settings); err != nil {
				t.Fatal(err)
			}
			if settings.Agent != tc.runs || settings.Cleanup == 0 {
				t.Errorf("the run's settings are %s, want the agent %q and what they held", seen("settings"), tc.runs)
			}
			if mode := seen("settings.mode"); !strings.HasPrefix(mode, "-rw-------") {
				t.Errorf("the run's settings are left as %s", mode)
			}
		})
	}
}

// WHAT DID NOT LOAD OF A RUN'S PLUGINS IS SAID ONCE, AS IT BEGINS, by the file that switches each on
// and why as far as Claude Code says: in its words where it states a fault, a part of one that did
// load among them, or why it could not fetch the marketplace; that nothing adds it, where nothing
// does; and that it says nothing, where it doesn't. An event that does not name what it started with
// is no word on any.
//
// Mutations, each red: say it at every turn; name one that loaded; take a fault of one for another's;
// leave the reason out, or keep one that no longer holds; say of an event without the list, or of an
// entry without its id, that nothing loaded; put no bound on the notes.
func TestAClaudeRunsTranscriptSaysWhatDidNotLoad(t *testing.T) {
	t.Parallel()
	const home = `"by":"~/.claude/settings.json"`
	event := func(on ...string) string {
		return `{"type":"crewlet.claude_plugins","on":[` + strings.Join(on, ",") + `]}`
	}
	on := func(plugin, more string) string { return `{"plugin":"` + plugin + `",` + home + more + `}` }
	failed := func(market, why string) string {
		return `{"type":"system","subtype":"plugin_install","status":"failed","name":"` + market + `","error":"` + why + `"}`
	}
	init := func(more string) string { return `{"type":"system","subtype":"init","session_id":"s"` + more + `}` }
	const own = `{"name":"crewlet","path":"/p","source":"crewlet@inline"}`
	var many []string
	for i := range 7 {
		many = append(many, `{"plugin":"p@m`+strconv.Itoa(i)+`","by":"/etc/`+strconv.Itoa(i)+`"}`)
	}
	for name, tc := range map[string]struct {
		stream []string
		want   []string
	}{
		"all loaded": {stream: []string{event(on("lint@team", "")), init(`,"plugins":[` + own + `,{"name":"x","source":"lint@team"}]`)}},
		"none on":    {stream: []string{init(`,"plugins":[` + own + `]`)}},
		"no word": {stream: []string{event(on("lint@team", "")), init(`,"plugins":[` + own + `]`)},
			want: []string{"the plugin lint@team, which ~/.claude/settings.json switches on, did not load: Claude Code does not say why"}},
		"a marketplace that failed": {stream: []string{event(on("a@far", ""), on("b@far", ""), on("c@near", "")),
			failed("far", "fatal: unable to access"), failed("elsewhere", "not ours"), init(`,"plugins":[]`)},
			want: []string{"the plugins a@far and b@far, which ~/.claude/settings.json switches on, did not load: the marketplace far could not be fetched: fatal: unable to access",
				"the plugin c@near, which ~/.claude/settings.json switches on, did not load: Claude Code does not say why"}},
		"one fetched after all": {stream: []string{event(on("a@far", "")), failed("far", "timed out"),
			`{"type":"system","subtype":"plugin_install","status":"installed","name":"far"}`, init(`,"plugins":[]`)},
			want: []string{"the plugin a@far, which ~/.claude/settings.json switches on, did not load: Claude Code does not say why"}},
		"one that nothing adds": {stream: []string{event(on("a@gone", `,"unknown":true`)), init(`,"plugins":[]`)},
			want: []string{"the plugin a@gone, which ~/.claude/settings.json switches on, did not load: no settings that count here add the marketplace gone " +
				"(a folder's own do only where Claude Code trusts it)"}},
		"what Claude Code states": {stream: []string{event(on("a@team", ""), on("b@team", "")), init(`,"plugins":[{"name":"b","source":"b@team"},{"name":"c","source":"c@skills-dir"}],` +
			`"plugin_errors":[{"plugin":"a@team","type":"dependency-unsatisfied","message":"Dependency x is not installed"},` +
			`{"plugin":"c@skills-dir","type":"hook","message":"its hooks do not read"}]`)},
			want: []string{"the plugin a@team did not load: Dependency x is not installed", "the plugin c@skills-dir loaded without a part of it: its hooks do not read"}},
		"an event without the list": {stream: []string{event(on("a@team", "")), init("")},
			want: []string{"the plugin a@team, which ~/.claude/settings.json switches on, may not have loaded: Claude Code does not say which it started with"}},
		"an entry without its id": {stream: []string{event(on("a@team", "")), init(`,"plugins":[{"name":"a","path":"/a"}]`)},
			want: []string{"the plugin a@team, which ~/.claude/settings.json switches on, may not have loaded: Claude Code does not say which it started with"}},
		"more than a transcript names": {stream: []string{event(many...), init(`,"plugins":[]`)},
			want: []string{"the plugin p@m0, which /etc/0 switches on, did not load: Claude Code does not say why",
				"the plugin p@m1, which /etc/1 switches on, did not load: Claude Code does not say why",
				"the plugin p@m2, which /etc/2 switches on, did not load: Claude Code does not say why",
				"the plugin p@m3, which /etc/3 switches on, did not load: Claude Code does not say why",
				"the plugin p@m4, which /etc/4 switches on, did not load: Claude Code does not say why", "2 more notes like these left out here"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			decoder := claude().Events()
			for _, line := range append(tc.stream, tc.stream[len(tc.stream)-1]) { // a second turn begins as the first
				decoder.Line([]byte(line))
			}
			want := make([]string, 0, len(tc.want))
			for _, note := range tc.want {
				want = append(want, "[note] "+note)
			}
			if got := decoder.Entries(true); !slices.Equal(got, want) {
				t.Errorf("the transcript says %q, want %q", got, want)
			}
		})
	}
}

// A HARNESS THAT PRINTED NOTHING IS SAID TO HAVE, though the run's own line of its plugins stands in
// the stream.
func TestAClaudeRunThatPrintedNothingIsReadAsOne(t *testing.T) {
	t.Parallel()
	res := claude().Parse([]byte(`{"type":"crewlet.claude_plugins","on":[{"plugin":"lint@team","by":"~/.claude/settings.json"}]}` + "\n"))
	if want := claude().Parse(nil); res.Success || res.Error != want.Error {
		t.Errorf("the run ended %t with %q, want %q", res.Success, res.Error, want.Error)
	}
}

// pluginsDigest is the digest of the Claude Code config of the checkout at root, with the
// folders of plugins its settings add.
func pluginsDigest(t *testing.T, root string, plugins ...string) string {
	t.Helper()
	files, err := repoconfig.Walk(os.DirFS(root).(fs.ReadLinkFS), repoconfig.ClaudeCode, plugins...)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := repoconfig.Digest(repoconfig.ClaudeCode, files, plugins...)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}
