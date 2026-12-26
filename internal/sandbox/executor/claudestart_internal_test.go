package executor

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// WHAT A CHECKOUT MAY NOT DECIDE COVERS THE PROFILE'S EVERY WAY TO SIGN IN: each variable of
// each route is held, under the route's switch where it has one and the switch itself always,
// and so are both spellings of the proxy, the certificates and the client's own.
func TestWhatACheckoutMayNotDecideCoversEverySignInRoute(t *testing.T) {
	t.Parallel()
	held := claudeSignInHeld()
	under := map[string][]string{"": held.Env}
	for _, r := range held.Routes {
		if r.Switch == "" {
			t.Errorf("a route held without a switch: %q", r.Env)
		}
		under[r.Switch] = r.Env
	}
	holds := func(names []string, name string) bool {
		return slices.ContainsFunc(names, func(n string) bool {
			family, ok := strings.CutSuffix(n, "*")
			return n == name || ok && strings.HasPrefix(name, family)
		})
	}
	profile, ok := harnessprofile.Builtin(ClaudeCodeName)
	if !ok || len(profile.SignInRoutes) == 0 {
		t.Fatal("no routes in the profile, so nothing here is read")
	}
	switches := map[string]bool{"": true}
	for _, r := range profile.SignInRoutes {
		switches[r.Switch] = true
		for _, name := range slices.Concat(r.Address, r.Place, r.Endpoint, r.Signs, r.MaySign) {
			if !holds(under[r.Switch], name) {
				t.Errorf("a checkout's settings may set %s of the route %s", name, r.ID)
			}
		}
	}
	if got, want := slices.Sorted(maps.Keys(under)), slices.Sorted(maps.Keys(switches)); !slices.Equal(got, want) {
		t.Errorf("the switches held are %q, want the profile's %q", got, want)
	}
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY"} {
		if !holds(held.Env, name) || !holds(held.Env, strings.ToLower(name)) {
			t.Errorf("a checkout's settings may set %s in one of its spellings", name)
		}
	}
	for _, name := range []string{"SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS", "CLAUDE_CODE_CLIENT_CERT", "CLAUDE_CODE_CLIENT_KEY",
		"CLAUDE_CODE_DISABLE_AUTO_MEMORY", claudeRemoteMemory, "CLAUDE_CODE_PROJECT_DIR_NAME", "HOME", "ANTHROPIC_CONFIG_DIR",
		"CLAUDE_CODE_PLUGIN_CACHE_DIR", "CLAUDE_CODE_PLUGIN_SEED_DIR"} {
		if !holds(held.Env, name) {
			t.Errorf("a checkout's settings may set %s", name)
		}
	}
	for mark := range claudeCloudEnv {
		if !slices.ContainsFunc(profile.SignInRoutes, func(r harnessprofile.SignInRoute) bool {
			return slices.Contains(slices.Concat(r.Address, r.Place, r.Endpoint, r.Signs, r.MaySign), mark)
		}) {
			t.Errorf("%s marks no route, so its cloud's own variables are held under none", mark)
		}
	}
}

// THE LAUNCH NAMES EVERY SERVER OF THE RUN'S ONCE, none of which a checkout started in may
// declare again, Crewlet's own among them, which it may not take away either, and its
// plugins by the one prefix they share.
func TestTheClaudeLaunchNamesTheRunsServersAndPlugins(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/home/u"}
	rc := claudeRepoConfig(sandbox.RunRequest{MCPServers: map[string]sandbox.MCPServer{"web": {}, "tools": {AlwaysLoaded: true}},
		RepoConfig: &sandbox.RepoConfigLaunch{}}, p)
	if want := []string{"crewlet", "tools", "web"}; !slices.Equal(rc.Servers, want) {
		t.Errorf("the launch names the servers %q, want %q", rc.Servers, want)
	}
	if want := []string{"crewlet", "tools"}; !slices.Equal(rc.OwnServers, want) {
		t.Errorf("the launch names Crewlet's own servers %q, want %q", rc.OwnServers, want)
	}
	if !strings.HasPrefix(claudeStartPluginName, rc.Plugin) {
		t.Errorf("the plugin %s does not begin with %s, which no checkout may switch off", claudeStartPluginName, rc.Plugin)
	}
	if claudeRepoConfig(sandbox.RunRequest{}, p) != nil {
		t.Error("a run handed no trusts has a repoConfig")
	}
}
