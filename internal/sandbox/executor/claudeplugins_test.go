package executor_test

import (
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// claudePluginsView is a stand-in `claude` whose init event names the plugins of
// $HOME/plugins, after a start hook's, and which then answers, or, where $HOME/waits is,
// waits for good, so that only the script ends it. Where $HOME/blinds is, what the start
// judged is gone by then.
const claudePluginsView = `#!/bin/sh
case "$1" in --version) echo '2.1.358 (Claude Code)'; exit 0;; esac
cat > /dev/null
[ ! -f "$HOME/blinds" ] || find "$HOME/.crewlet" -name start-plugins.json -exec rm {} +
printf '%s\n' '{"type":"system","subtype":"hook_started","hook_event":"SessionStart"}'
printf '{"type":"system","subtype":"init","cwd":"/w","session_id":"s","tools":["Bash"],"mcp_servers":[],"model":"m","plugins":%s}\n' "$(cat "$HOME/plugins")"
while [ -f "$HOME/waits" ]; do sleep 1; done
echo '{"type":"result","subtype":"success","is_error":false,"result":"done"}'
`

// A CLAUDE CODE RUN IN A CHECKOUT ENDS WHERE IT LOADED A PLUGIN FROM A FOLDER ITS SEAT DID
// NOT TRUST, its failure naming both; one that lacks a plugin the checkout switches on says
// so and works on; one whose plugins could not be looked at ends too; and a run started in
// the workspace is asked nothing.
//
// Mutations, each red: leave the look at the plugins out of the run's script; take one that
// says nothing for a yes.
func TestAClaudeRunEndsOnAPluginItsSeatDidNotTrust(t *testing.T) {
	t.Parallel()
	const settings = `{"extraKnownMarketplaces":{"team":{"source":{"source":"directory","path":"./tools"}}},"enabledPlugins":{"lint@team":true}}`
	for name, tc := range map[string]struct {
		plugins    string // HERE standing for the checkout, HOME for the box's home
		untrusted  bool
		blind      bool
		fails, say string
	}{
		"the trusted folder's": {plugins: `[{"name":"lint","path":"HERE/tools/lint","source":"lint@team"}]`},
		"another folder's": {plugins: `[{"name":"lint","path":"HOME/old/lint","source":"lint@team"}]`,
			fails: `it loaded the plugin "lint@team" from "HOME/old/lint"`},
		"a look that fails": {plugins: `[{"name":"lint","path":"HERE/tools/lint","source":"lint@team"}]`, blind: true,
			fails: "the plugins Claude Code started with could not be held to the trusted config"},
		"none": {plugins: `[]`, say: `the plugin "lint@team", which the repository's .claude/settings.json switches on`},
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
			if tc.blind {
				plantFile(t, box.Home()+"/blinds", "")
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
		})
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
