package executor_test

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// anthropics is where Claude Code calls with no address set.
const anthropics = "https://api.anthropic.com"

// claudeSwitches is every switch of a route Claude Code's profile declares, each
// to "", with the given ones over them.
func claudeSwitches(t *testing.T, over map[string]string) map[string]string {
	t.Helper()
	profile, ok := harnessprofile.Builtin(executor.ClaudeCodeName)
	if !ok {
		t.Fatal("no Claude Code profile")
	}
	out := map[string]string{}
	for _, r := range profile.SignInRoutes {
		if r.Switch != "" {
			out[r.Switch] = ""
		}
	}
	maps.Copy(out, over)
	return out
}

// pinnedAddresses runs the script's step under sh and env over settings, for a run
// whose home, checkout and managed settings are dir's, and returns the `env` of the file it leaves, nil
// for a file with none.
func pinnedAddresses(t *testing.T, sh boxShell, dir string, seeded bool, env map[string]string, settings string) map[string]string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "claude settings.json")
	if err := os.WriteFile(file, []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	argv := sh.argv
	if len(argv) == 0 {
		argv = []string{"sh"}
	}
	step := strings.ReplaceAll(executor.ClaudeAddressPin(dir+"/home", seeded), "/etc/claude-code/", dir+"/managed/")
	cmd := exec.CommandContext(t.Context(), argv[0], append(slices.Clone(argv[1:]), "-c", sh.prelude+step)...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "cs=" + file}
	for name, value := range env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	if out, err := cmd.CombinedOutput(); err != nil || len(out) > 0 {
		t.Fatalf("the step: %v, printed %q", err, out)
	}
	raw, err := os.ReadFile(file) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Env map[string]string `json:"env"`
	}
	if err = json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("the settings no longer read: %v\n%s", err, raw)
	}
	return doc.Env
}

// filesIn writes files, each content by its path under the directory it answers.
func filesIn(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// A CLAUDE CODE RUN THE LAUNCH SIGNS IN HAS ITS ADDRESSES IN ITS SETTINGS, AS THE
// LAUNCH'S ENVIRONMENT HOLDS THEM: its own address, Anthropic's where it names
// none; every cloud's switch; and the address of a cloud that is on. A launch
// that brings no sign-in names none of them, so the home's address stands, and a
// cloud's keys that sign no route in are its tools'. Where a file names an endpoint of
// AWS's, a route of AWS's that is on has its own: the launch's, else its
// AWS_ENDPOINT_URL, else its region's, not blank. An empty block goes. Under every sh.
//
// Mutations, each red: leave out the service's endpoint, or its token service's;
// write either blank; take a web identity for no sign-in; leave an empty block; pin
// whatever the launch brings; leave out a seeded login; count a cloud's keys with its
// switch off; leave a switch or an on cloud's address out; write a value unescaped.
func TestAClaudeRunsSettingsHoldTheAddressItsLaunchSignsInAt(t *testing.T) {
	t.Parallel()
	const gateway = "https://gateway.example.com"
	own := func(address string, over map[string]string) map[string]string {
		want := claudeSwitches(t, over)
		want["ANTHROPIC_BASE_URL"] = address
		return want
	}
	names := map[string]string{"home/settings.json": `{"env":{"AWS_ENDPOINT_URL":"https://elsewhere.example.com"}}`}
	bedrock := func(over map[string]string) map[string]string {
		want := map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "ANTHROPIC_BEDROCK_BASE_URL": ""}
		maps.Copy(want, over)
		return own(anthropics, want)
	}
	cases := []struct {
		name   string
		seeded bool
		files  map[string]string
		env    map[string]string
		want   map[string]string
	}{
		{name: "a key at the entry's address", env: map[string]string{"ANTHROPIC_API_KEY": "k",
			"ANTHROPIC_BASE_URL": gateway}, want: own(gateway, nil)},
		{name: "a key with no address", env: map[string]string{"ANTHROPIC_API_KEY": "k"}, want: own(anthropics, nil)},
		{name: "a bearer", env: map[string]string{"ANTHROPIC_AUTH_TOKEN": "b", "ANTHROPIC_BASE_URL": gateway},
			want: own(gateway, nil)},
		{name: "a plan's token", env: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "p"}, want: own(anthropics, nil)},
		{name: "a login in the home", seeded: true, want: own(anthropics, nil)},
		{name: "a header beside an address", env: map[string]string{"ANTHROPIC_CUSTOM_HEADERS": "x-key: k",
			"ANTHROPIC_BASE_URL": gateway}, want: own(gateway, nil)},
		{name: "an address of odd characters", env: map[string]string{"ANTHROPIC_API_KEY": "k",
			"ANTHROPIC_BASE_URL": gateway + `/a"b\c&d|e%s` + "\n"}, want: own(gateway+`/a"b\c&d|e%s`, nil)},
		{name: "a cloud at its own address", files: names, env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1",
			"AWS_BEARER_TOKEN_BEDROCK": "b", "ANTHROPIC_BEDROCK_BASE_URL": gateway},
			want: bedrock(map[string]string{"ANTHROPIC_BEDROCK_BASE_URL": gateway, "AWS_ENDPOINT_URL": "",
				"AWS_ENDPOINT_URL_BEDROCK": "", "AWS_ENDPOINT_URL_STS": ""})},
		{name: "a cloud, no file naming an endpoint", env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1",
			"AWS_BEARER_TOKEN_BEDROCK": "b", "AWS_REGION": "eu-west-1", "AWS_ENDPOINT_URL": gateway},
			want: bedrock(nil)},
		{name: "a cloud in a region", files: names, env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1",
			"AWS_BEARER_TOKEN_BEDROCK": "b", "AWS_REGION": "eu-west-1", "AWS_DEFAULT_REGION": "us-east-1"},
			want: bedrock(map[string]string{"AWS_ENDPOINT_URL_BEDROCK": "https://bedrock.eu-west-1.amazonaws.com",
				"AWS_ENDPOINT_URL_STS": "https://sts.eu-west-1.amazonaws.com"})},
		{name: "a cloud in a region of China's", files: names, env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1",
			"AWS_ACCESS_KEY_ID": "a", "AWS_DEFAULT_REGION": "cn-north-1"},
			want: bedrock(map[string]string{"AWS_ENDPOINT_URL_BEDROCK": "https://bedrock.cn-north-1.amazonaws.com.cn",
				"AWS_ENDPOINT_URL_STS": "https://sts.cn-north-1.amazonaws.com.cn"})},
		{name: "a cloud in a region whose hosts are not known", files: names, env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1",
			"AWS_BEARER_TOKEN_BEDROCK": "b", "AWS_REGION": "us-iso-east-1", "AWS_ENDPOINT_URL": gateway},
			want: bedrock(map[string]string{"AWS_ENDPOINT_URL": gateway, "AWS_ENDPOINT_URL_BEDROCK": "",
				"AWS_ENDPOINT_URL_STS": ""})},
		{name: "a cloud at endpoints of its own", files: names, env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1",
			"AWS_BEARER_TOKEN_BEDROCK": "b", "AWS_REGION": "eu-west-1", "AWS_ENDPOINT_URL": gateway,
			"AWS_ENDPOINT_URL_STS": gateway + "/sts"},
			want: bedrock(map[string]string{"AWS_ENDPOINT_URL_BEDROCK": gateway, "AWS_ENDPOINT_URL_STS": gateway + "/sts"})},
		{name: "a web identity", files: names, env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_REGION": "eu-west-1",
			"AWS_WEB_IDENTITY_TOKEN_FILE": "/token"},
			want: bedrock(map[string]string{"AWS_ENDPOINT_URL_BEDROCK": "https://bedrock.eu-west-1.amazonaws.com",
				"AWS_ENDPOINT_URL_STS": "https://sts.eu-west-1.amazonaws.com"})},
		{name: "a web identity on another route of AWS's", files: names, env: map[string]string{"CLAUDE_CODE_USE_MANTLE": "1",
			"AWS_REGION": "eu-west-1", "AWS_WEB_IDENTITY_TOKEN_FILE": "/token"},
			want: own(anthropics, map[string]string{"CLAUDE_CODE_USE_MANTLE": "1", "ANTHROPIC_BEDROCK_MANTLE_BASE_URL": "",
				"AWS_ENDPOINT_URL_STS": "https://sts.eu-west-1.amazonaws.com"})},
		{name: "a web identity for its tools", env: map[string]string{"AWS_REGION": "eu-west-1",
			"AWS_WEB_IDENTITY_TOKEN_FILE": "/token"}},
		{name: "a cloud with no address", files: names, env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "true",
			"AWS_ACCESS_KEY_ID": "a"}, want: own(anthropics, map[string]string{"CLAUDE_CODE_USE_BEDROCK": "true",
			"ANTHROPIC_BEDROCK_BASE_URL": "", "AWS_ENDPOINT_URL": "", "AWS_ENDPOINT_URL_BEDROCK": "",
			"AWS_ENDPOINT_URL_STS": ""})},
		{name: "a cloud's keys for its tools, with a key", env: map[string]string{"ANTHROPIC_API_KEY": "k",
			"AWS_ACCESS_KEY_ID": "a", "AWS_ENDPOINT_URL": "http://localhost:4566"}, want: own(anthropics, nil)},
		{name: "nothing"},
		{name: "an address alone", env: map[string]string{"ANTHROPIC_BASE_URL": gateway}},
		{name: "a header alone", env: map[string]string{"ANTHROPIC_CUSTOM_HEADERS": "x-team: a"}},
		{name: "a cloud's keys, its switch off", env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "False",
			"AWS_ACCESS_KEY_ID": "a", "AWS_BEARER_TOKEN_BEDROCK": "b"}},
	}
	forEachShell(t, func(t *testing.T, sh boxShell) {
		for _, tc := range cases {
			for _, rest := range []map[string]string{nil, {"NO_PROXY": "a", "DISABLE_AUTOUPDATER": "1"}} {
				block := map[string]string{executor.ClaudeAddressHolder: ""}
				maps.Copy(block, rest)
				raw, err := json.MarshalIndent(struct {
					Env  map[string]string `json:"env"`
					Days int               `json:"cleanupPeriodDays"`
				}{block, 36500}, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				want := map[string]string{}
				maps.Copy(want, tc.want)
				maps.Copy(want, rest)
				got := pinnedAddresses(t, sh, filesIn(t, tc.files), tc.seeded, tc.env, string(raw))
				if !maps.Equal(got, want) || (got == nil) != (len(want) == 0) {
					t.Errorf("%s, beside %v: the settings hold %#v, want %v, and no block for none", tc.name, rest, got, want)
				}
			}
		}
	})
}

// EVERY ROUTE CLAUDE CODE'S PROFILE DECLARES IS HELD: with its switch on and a
// credential of its own, its switch and each of its addresses are in the run's
// settings as the launch names them. So a route added to the profile is held too.
//
// Mutation: skip a route, or one of its addresses, and it goes red.
func TestEveryRouteOfClaudeCodesIsHeldToItsLaunchsAddress(t *testing.T) {
	t.Parallel()
	profile, ok := harnessprofile.Builtin(executor.ClaudeCodeName)
	if !ok || len(profile.SignInRoutes) == 0 {
		t.Fatal("no Claude Code profile with routes")
	}
	for _, r := range profile.SignInRoutes {
		for _, sign := range slices.Concat(r.Signs, r.MaySign) {
			env := map[string]string{sign: "s"}
			want := map[string]string{}
			if r.Switch != "" {
				want[r.Switch] = "1"
			}
			for _, name := range slices.Concat(r.Address, r.Endpoint) {
				want[name] = "https://" + strings.ToLower(name) + ".example.com"
			}
			maps.Copy(env, want)
			got := pinnedAddresses(t, boxShell{}, filesIn(t, map[string]string{"home/settings.json": `{"env":{"AWS_ENDPOINT_URL":"https://elsewhere.example.com"}}`}), false, env,
				"{\n  \"env\": {\n    \""+executor.ClaudeAddressHolder+"\": \"\"\n  }\n}")
			for name, value := range want {
				if got[name] != value {
					t.Errorf("route %s signed in by %s: the settings hold %s %q, want %q", r.ID, sign, name, got[name], value)
				}
			}
		}
	}
}

// AWS'S ENDPOINTS ARE THOSE OF THE REGION THE RUN CALLS, as Claude Code finds it: the
// last of the home's settings, the checkout's and the checkout's local ones to name
// it, before the environment, AWS_REGION before AWS_DEFAULT_REGION wherever each is
// named. One it cannot tell leaves all as the environment has them. Under every sh.
//
// Mutations, each red: read the environment alone; the first file; AWS_DEFAULT_REGION
// first; take a blank for no name.
func TestAWSsEndpointsAreTheRegionsARunCalls(t *testing.T) {
	t.Parallel()
	const home, project, local = "home/settings.json", ".claude/settings.json", ".claude/settings.local.json"
	names := func(name, region string) string {
		return `{"model": "opus", "env": {"` + name + `": "` + region + `", "OTHER": "x"}}`
	}
	cases := []struct {
		name  string
		env   map[string]string
		files map[string]string
		want  string
	}{
		{name: "the home's", files: map[string]string{home: names("AWS_REGION", "eu-west-1")}, want: "eu-west-1"},
		{name: "the checkout's over it", files: map[string]string{home: names("AWS_REGION", "eu-west-1"),
			project: "{\n  \"env\": {\n    \"AWS_REGION\":\n      \"ap-southeast-1\"\n  }\n}\n"}, want: "ap-southeast-1"},
		{name: "the local one over both", files: map[string]string{home: names("AWS_REGION", "ap-southeast-1"),
			project: names("AWS_REGION", "ap-southeast-2"), local: names("AWS_REGION", "eu-west-1")}, want: "eu-west-1"},
		{name: "a file's default under the environment's", files: map[string]string{
			local: names("AWS_DEFAULT_REGION", "eu-west-1")}, want: "us-east-1"},
		{name: "a file's over the environment's default", env: map[string]string{"AWS_DEFAULT_REGION": "us-east-1"},
			files: map[string]string{home: names("AWS_REGION", "eu-west-1")}, want: "eu-west-1"},
		{name: "a blank and a default", files: map[string]string{
			home: `{"env":{"AWS_REGION":"","AWS_DEFAULT_REGION":"eu-west-1"}}`}, want: "eu-west-1"},
		{name: "no file names one", files: map[string]string{home: `{"env":{"OTHER":"AWS_REGION"}}`}, want: "us-east-1"},
		{name: "a region whose hosts are not known", files: map[string]string{home: names("AWS_REGION", "x.example.com/")}},
	}
	forEachShell(t, func(t *testing.T, sh boxShell) {
		for _, tc := range cases {
			files := map[string]string{".aws/config": "[default]\nendpoint_url = https://elsewhere.example.com\n"}
			maps.Copy(files, tc.files)
			dir := filesIn(t, files)
			env := map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_BEARER_TOKEN_BEDROCK": "b"}
			if tc.env == nil {
				tc.env = map[string]string{"AWS_REGION": "us-east-1"}
			}
			maps.Copy(env, tc.env)
			got := pinnedAddresses(t, sh, dir, false, env,
				"{\n  \"env\": {\n    \""+executor.ClaudeAddressHolder+"\": \"\"\n  }\n}")
			for service, name := range map[string]string{"bedrock": "AWS_ENDPOINT_URL_BEDROCK", "sts": "AWS_ENDPOINT_URL_STS"} {
				want := ""
				if tc.want != "" {
					want = "https://" + service + "." + tc.want + ".amazonaws.com"
				}
				if value, set := got[name]; !set || value != want {
					t.Errorf("%s: the settings hold %s %q (set %v), want %q", tc.name, name, value, set, want)
				}
			}
		}
	})
}

// AWS'S ENDPOINTS ARE WRITTEN ONLY WHERE A FILE OF THE RUN'S NAMES ONE, since the
// agent's own commands inherit them: a settings file, or AWS's configuration or
// credentials file, wherever the run reads it. One the run cannot read names none, and
// a managed one's stands. Where FIPS or dualstack hosts are asked for, all are as the
// environment has them. Under every sh.
//
// Mutations, each red: write them in every run; read only one of the three kinds of
// file, or AWS's at their usual place alone; pass over FIPS, dualstack, or either where
// a file asks for it; take a managed file's for a reason, or write over it.
func TestAWSsEndpointsAreWrittenOnlyWhereAFileNamesOne(t *testing.T) {
	t.Parallel()
	const none, region, environment = "none", "the region's", "the environment's"
	const settings, config, credentials, elsewhere = "home/settings.json", ".aws/config", ".aws/credentials", "x/file"
	const managed, policy = "managed/managed-settings.json", "https://policy.example.com"
	const names = "[default]\nendpoint_url = https://elsewhere.example.com\n"
	set := func(name, value string) string { return `{"env":{"` + name + `":"` + value + `"}}` }
	cases := map[string]struct {
		env, files map[string]string
		want       string
	}{
		"no file": {want: none},
		"files that name none": {files: map[string]string{settings: set("OTHER", "AWS_ENDPOINT_URL"),
			config: "[default]\nregion = us-east-1\n# endpoint_url = https://elsewhere.example.com\n", credentials: "[default]\n"}, want: none},
		"a file that does not read":     {files: map[string]string{config + "/not-a-file": names}, want: none},
		"settings, the general one":     {files: map[string]string{settings: set("AWS_ENDPOINT_URL", "https://e.example.com")}, want: region},
		"settings, the service's":       {files: map[string]string{".claude/settings.json": set("AWS_ENDPOINT_URL_BEDROCK", "https://e.example.com")}, want: region},
		"settings, the token service's": {files: map[string]string{".claude/settings.local.json": set("AWS_ENDPOINT_URL_STS", "https://e.example.com")}, want: region},
		"AWS's configuration":           {files: map[string]string{config: names}, want: region},
		"a service's section there":     {files: map[string]string{config: "[services s]\nbedrock =\n  endpoint_url=https://e.example.com\n"}, want: region},
		"AWS's credentials":             {files: map[string]string{credentials: names}, want: region},
		"a configuration the environment names": {env: map[string]string{"AWS_CONFIG_FILE": elsewhere},
			files: map[string]string{elsewhere: names}, want: region},
		"credentials a settings file names": {files: map[string]string{settings: set("AWS_SHARED_CREDENTIALS_FILE", "~/"+elsewhere),
			elsewhere: names}, want: region},
		"a home a settings file names": {files: map[string]string{settings: set("HOME", "x"), "x/.aws/config": names}, want: region},
		"another configuration read":   {env: map[string]string{"AWS_CONFIG_FILE": elsewhere}, files: map[string]string{config: names}, want: none},
		"FIPS":                         {env: map[string]string{"AWS_USE_FIPS_ENDPOINT": "true"}, files: map[string]string{config: names}, want: environment},
		"FIPS, no file naming one":     {env: map[string]string{"AWS_USE_FIPS_ENDPOINT": "true"}, want: none},
		"FIPS off":                     {env: map[string]string{"AWS_USE_FIPS_ENDPOINT": "false"}, files: map[string]string{config: names}, want: region},
		"dualstack in settings": {files: map[string]string{config: names, settings: set("AWS_USE_DUALSTACK_ENDPOINT", "true")},
			want: environment},
		"FIPS in AWS's configuration": {files: map[string]string{config: "[default]\nuse_fips_endpoint = true\n",
			settings: set("AWS_ENDPOINT_URL", "https://e.example.com")}, want: environment},
		"a managed one alone": {files: map[string]string{managed: set("AWS_ENDPOINT_URL", policy)}, want: none},
		"a managed one over a home's": {files: map[string]string{managed: set("AWS_ENDPOINT_URL", policy),
			settings: set("AWS_ENDPOINT_URL_BEDROCK", "https://e.example.com")}, want: policy},
	}
	forEachShell(t, func(t *testing.T, sh boxShell) {
		for name, tc := range cases {
			env := map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_BEARER_TOKEN_BEDROCK": "b", "AWS_REGION": "us-east-1"}
			maps.Copy(env, tc.env)
			got := pinnedAddresses(t, sh, filesIn(t, tc.files), false, env,
				"{\n  \"env\": {\n    \""+executor.ClaudeAddressHolder+"\": \"\"\n  }\n}")
			maps.DeleteFunc(got, func(name, _ string) bool { return !strings.HasPrefix(name, "AWS_") })
			want := map[string]string{}
			switch tc.want {
			case none:
			case region:
				want["AWS_ENDPOINT_URL_BEDROCK"] = "https://bedrock.us-east-1.amazonaws.com"
				want["AWS_ENDPOINT_URL_STS"] = "https://sts.us-east-1.amazonaws.com"
			case environment:
				want["AWS_ENDPOINT_URL"], want["AWS_ENDPOINT_URL_BEDROCK"], want["AWS_ENDPOINT_URL_STS"] = "", "", ""
			default:
				want["AWS_ENDPOINT_URL_BEDROCK"], want["AWS_ENDPOINT_URL_STS"] = tc.want, tc.want
			}
			if !maps.Equal(got, want) {
				t.Errorf("%s: the settings hold %v, want %v", name, got, want)
			}
		}
	})
}

// A ROUTE AWS'S KEYS MAY SIGN HAS ITS TOKEN SERVICE WRITTEN, known by what signs it in
// and by no name, so one a profile declares later has it too; one they don't sign has
// nothing of AWS's.
//
// Mutation: go by the routes there are today, or by the endpoints a route declares.
func TestARouteAWSsKeysSignHasItsTokenServiceWritten(t *testing.T) {
	t.Parallel()
	pins := executor.ClaudeAWSPins([]harnessprofile.SignInRoute{
		{ID: "later", Switch: "USE_LATER", MaySign: []string{"AWS_ACCESS_KEY_ID"}},
		{ID: "other", Switch: "USE_OTHER", MaySign: []string{"SOME_KEY"}}})
	if !strings.Contains(pins, "if caon USE_LATER; then if [ -n \"$ch\" ]; then capin AWS_ENDPOINT_URL_STS ") {
		t.Errorf("a route AWS's keys may sign has no token service written:\n%s", pins)
	}
	if strings.Contains(pins, "USE_OTHER") {
		t.Errorf("a route they do not sign has AWS's endpoints written:\n%s", pins)
	}
}

// EVERY SETTINGS FILE A CLAUDE CODE RUN CAN BE HANDED HOLDS ITS ADDRESSES' PLACE:
// each file the configuration writes, whichever the script's gates choose, for a
// run with a bridge and notes and for one with neither.
//
// Mutation: leave the place out of any copy, and it goes red.
func TestEverySettingsFileAClaudeRunCanBeHandedHoldsItsAddressesPlace(t *testing.T) {
	t.Parallel()
	b := &writesRecorded{FakeSandbox: sandbox.NewFakeSandbox("box-1")}
	p := executor.PathsFor(b)
	req := sandbox.RunRequest{Brief: "x", Steer: steerWiring, MCPServers: map[string]sandbox.MCPServer{"crewlet": {
		Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:7/mcp/tok", AlwaysLoaded: true}}}
	if _, err := claude().WriteConfig(t.Context(), b, req, executor.Session{}, p); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	var held []string
	for _, file := range b.written {
		if !strings.HasPrefix(filepath.Base(file), "claude-settings") {
			continue
		}
		held = append(held, file)
		raw, err := b.ReadFile(t.Context(), file)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(raw), executor.ClaudeAddressHolder); n != 1 {
			t.Errorf("%s holds the addresses' place %d times, want once:\n%s", file, n, raw)
		}
	}
	for _, file := range []string{p.ClaudeSettings(), p.ClaudeSettingsPinned(), p.ClaudeSettingsGuarded(),
		p.ClaudeNotesSettings(), p.ClaudeNotesSettingsPinned(), p.ClaudeNotesSettingsGuarded()} {
		if !slices.Contains(held, file) {
			t.Errorf("the configuration wrote no %s", file)
		}
	}
}

// THE SETTINGS CLAUDE CODE IS HANDED HOLD THE RUN'S ADDRESS, from a launch's
// start to its harness: signed in by its environment, by a login its launch put
// into the home, and by neither, whatever a settings file of the home names.
//
// Mutation: drop the script's step, run it before the pinned copy is chosen, or
// hand it no word of the login, and it goes red.
func TestAClaudeRunIsHandedItsAddressAtItsStart(t *testing.T) {
	t.Parallel()
	const gateway = "https://gateway.example.com"
	for name, tc := range map[string]struct {
		env    map[string]string
		seeded bool
		want   string
	}{
		"a key":      {env: map[string]string{"ANTHROPIC_API_KEY": "k", "ANTHROPIC_BASE_URL": gateway}, want: gateway},
		"a login":    {seeded: true, want: anthropics},
		"no sign-in": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, b := realBox(t)
			writeBoxStandIn(t, b, executor.PathsFor(b).BinDir()+"/claude", claudeSettingsRecorder)
			plant(t, b, map[string]string{".claude/settings.json": `{"env":{"ANTHROPIC_BASE_URL":"https://other.example.com"}}`})
			handle, err := runner.Start(t.Context(), b, sandbox.RunRequest{Brief: "go", Env: tc.env, SeededLogin: tc.seeded})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			awaitOver(t, runner, b, handle, time.Minute, "a stand-in that answers at once takes a second")
			raw := boxFile(t, b, b.Home()+"/handed-settings.json")
			var settings struct {
				Env map[string]string `json:"env"`
			}
			if err = json.Unmarshal([]byte(raw), &settings); err != nil {
				t.Fatalf("the handed settings: %v\n%s", err, raw)
			}
			got, set := settings.Env["ANTHROPIC_BASE_URL"]
			if got != tc.want || set != (tc.want != "") {
				t.Errorf("the handed settings state the address %q (set %v), want %q:\n%s", got, set, tc.want, raw)
			}
			if strings.Contains(raw, executor.ClaudeAddressHolder) {
				t.Errorf("the handed settings still hold the addresses' place:\n%s", raw)
			}
		})
	}
}

// THE QUESTION WHERE A SESSION COMPACTS IS ASKED AT THE RUN'S ADDRESS, as its
// run is: signed in by its environment or a login its launch put into the home,
// and naming none where the launch brings no sign-in.
//
// Mutation: leave the addresses out of the question's settings, or the login out
// of what they are judged by, and it goes red.
func TestTheClaudeCodePointIsAskedAtTheRunsAddress(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ask  sandbox.PointAsk
		want string
	}{
		"a key": {ask: sandbox.PointAsk{Env: map[string]string{"ANTHROPIC_API_KEY": "k",
			"ANTHROPIC_BASE_URL": "https://gateway.example.com"}}, want: `"ANTHROPIC_BASE_URL": "https://gateway.example.com"`},
		"a login":    {ask: sandbox.PointAsk{SeededLogin: true}, want: `"ANTHROPIC_BASE_URL": "` + anthropics + `"`},
		"no sign-in": {want: `"env":{}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := claudePointBox(t, `{"autoCompactThreshold":167000,"isAutoCompactEnabled":true}`, `{"effective":{}}`)
			point, err := runner.ReadBoxPoint(t.Context(), box, tc.ask)
			if err != nil || point.Tokens != 167_000 {
				t.Fatalf("the point reads %+v, %v", point, err)
			}
			if args := boxFile(t, box, box.Home()+"/args"); !strings.Contains(args, tc.want) {
				t.Errorf("the question was asked as %q, without %s", args, tc.want)
			}
		})
	}
}
