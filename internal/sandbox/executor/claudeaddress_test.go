package executor_test

import (
	"encoding/json"
	"errors"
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

// filesIn writes files, each content by its path under the directory it answers; one
// that begins "-> " is a link to the rest.
func filesIn(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o700); err != nil {
			t.Fatal(err)
		}
		err := os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o600)
		if target, link := strings.CutPrefix(content, "-> "); link {
			err = errors.Join(os.Remove(filepath.Join(dir, rel)), os.Symlink(target, filepath.Join(dir, rel)))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// A CLAUDE CODE RUN THE LAUNCH SIGNS IN HAS ITS ADDRESSES IN ITS SETTINGS, AS THE
// LAUNCH'S ENVIRONMENT HOLDS THEM: its own address, Anthropic's where it names
// none; every cloud's switch; and the address of a cloud that is on. A launch
// that brings no sign-in names none of them, so the home's address stands, and a
// cloud's keys that sign no route in are its tools'. A route of AWS's that is on has its
// endpoints too: the launch's, else blank, or, where a file may name one, its
// AWS_ENDPOINT_URL, else its region's. An empty block goes. Under every sh.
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
	names := map[string]string{".aws/config": "endpoint_url = https://elsewhere.example.com\n"}
	aws := func(over map[string]string) map[string]string { // what a run on AWS always holds
		want := map[string]string{"AWS_ENDPOINT_URL": "", "AWS_ENDPOINT_URL_STS": "",
			"AWS_CONFIG_FILE": "~/.aws/config", "AWS_SHARED_CREDENTIALS_FILE": "~/.aws/credentials"}
		maps.Copy(want, over)
		return want
	}
	bedrock := func(over map[string]string) map[string]string {
		want := aws(map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "ANTHROPIC_BEDROCK_BASE_URL": "",
			"AWS_ENDPOINT_URL_BEDROCK": ""})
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
		{name: "a cloud at its own address", env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1",
			"AWS_BEARER_TOKEN_BEDROCK": "b", "ANTHROPIC_BEDROCK_BASE_URL": gateway},
			want: bedrock(map[string]string{"ANTHROPIC_BEDROCK_BASE_URL": gateway})},
		{name: "a cloud, no file naming an endpoint", env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1",
			"AWS_BEARER_TOKEN_BEDROCK": "b", "AWS_REGION": "eu-west-1"}, want: bedrock(nil)},
		{name: "a web identity, no file naming an endpoint", env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1",
			"AWS_WEB_IDENTITY_TOKEN_FILE": "/token", "AWS_REGION": "eu-west-1"}, want: bedrock(nil)},
		{name: "a cloud's keys, no file naming an endpoint", env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1",
			"AWS_ACCESS_KEY_ID": "a", "AWS_REGION": "eu-west-1"}, want: bedrock(nil)},
		{name: "a region whose hosts are not known, no file naming an endpoint", env: map[string]string{
			"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_BEARER_TOKEN_BEDROCK": "b", "AWS_REGION": "us-iso-east-1"}, want: bedrock(nil)},
		{name: "endpoints of its own, no file naming one", env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1",
			"AWS_BEARER_TOKEN_BEDROCK": "b", "AWS_REGION": "eu-west-1", "AWS_ENDPOINT_URL": gateway,
			"AWS_ENDPOINT_URL_BEDROCK": gateway + "/b"},
			want: bedrock(map[string]string{"AWS_ENDPOINT_URL": gateway, "AWS_ENDPOINT_URL_BEDROCK": gateway + "/b"})},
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
			want: bedrock(map[string]string{"AWS_ENDPOINT_URL": gateway, "AWS_ENDPOINT_URL_BEDROCK": gateway,
				"AWS_ENDPOINT_URL_STS": gateway})},
		{name: "a cloud at endpoints of its own", files: names, env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1",
			"AWS_BEARER_TOKEN_BEDROCK": "b", "AWS_REGION": "eu-west-1", "AWS_ENDPOINT_URL": gateway,
			"AWS_ENDPOINT_URL_STS": gateway + "/sts"},
			want: bedrock(map[string]string{"AWS_ENDPOINT_URL": gateway, "AWS_ENDPOINT_URL_BEDROCK": gateway,
				"AWS_ENDPOINT_URL_STS": gateway + "/sts"})},
		{name: "a web identity", files: names, env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_REGION": "eu-west-1",
			"AWS_WEB_IDENTITY_TOKEN_FILE": "/token"},
			want: bedrock(map[string]string{"AWS_ENDPOINT_URL_BEDROCK": "https://bedrock.eu-west-1.amazonaws.com",
				"AWS_ENDPOINT_URL_STS": "https://sts.eu-west-1.amazonaws.com"})},
		{name: "a web identity on another route of AWS's", files: names, env: map[string]string{"CLAUDE_CODE_USE_MANTLE": "1",
			"AWS_REGION": "eu-west-1", "AWS_WEB_IDENTITY_TOKEN_FILE": "/token"},
			want: own(anthropics, aws(map[string]string{"CLAUDE_CODE_USE_MANTLE": "1", "ANTHROPIC_BEDROCK_MANTLE_BASE_URL": "",
				"AWS_ENDPOINT_URL_STS": "https://sts.eu-west-1.amazonaws.com"}))},
		{name: "a web identity for its tools", env: map[string]string{"AWS_REGION": "eu-west-1",
			"AWS_WEB_IDENTITY_TOKEN_FILE": "/token"}},
		{name: "a cloud with no address", env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "true",
			"AWS_ACCESS_KEY_ID": "a"}, want: bedrock(map[string]string{"CLAUDE_CODE_USE_BEDROCK": "true"})},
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
				dir := filesIn(t, tc.files)
				for name, value := range want {
					if at, home := strings.CutPrefix(value, "~"); home {
						want[name] = dir + at
					}
				}
				got := pinnedAddresses(t, sh, dir, tc.seeded, tc.env, string(raw))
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
			got := pinnedAddresses(t, boxShell{}, t.TempDir(), false, env,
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
// named, else its profile's in AWS's own files. WHERE ITS HOSTS ARE NOT KNOWN, the
// environment's own region's, else us-east-1's: never blank, nor a host made of it.
//
// Mutations, each red: read the environment alone; the first file; AWS_DEFAULT_REGION
// first; take a blank for no name; leave one not known blank; pass over the
// environment's then; pass over AWS's files, another profile's or the credentials' among
// them; write no default.
func TestAWSsEndpointsAreTheRegionsARunCalls(t *testing.T) {
	t.Parallel()
	const home, project, local = "home/settings.json", ".claude/settings.json", ".claude/settings.local.json"
	const config, file = ".aws/config", "[default]\nendpoint_url = https://elsewhere.example.com\n"
	none := map[string]string{}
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
		{name: "a region whose hosts are not known", files: map[string]string{home: names("AWS_REGION", "x.example.com/")},
			want: "us-east-1"},
		{name: "one not known, over the environment's", env: map[string]string{"AWS_DEFAULT_REGION": "eu-west-1"},
			files: map[string]string{project: names("AWS_REGION", "bogus-1")}, want: "eu-west-1"},
		{name: "one not known, from a checkout that names the file", env: map[string]string{"AWS_REGION": "eu-west-1"},
			files: map[string]string{project: `{"env":{"AWS_REGION":"bogus-1","AWS_CONFIG_FILE":"x"}}`, "x": file},
			want:  "eu-west-1"},
		{name: "one not known, nor another", env: none, files: map[string]string{home: names("AWS_REGION", "s3")}, want: "us-east-1"},
		{name: "one not known, in the environment", env: map[string]string{"AWS_REGION": "us-iso-east-1"}, want: "us-east-1"},
		{name: "none", env: none, want: "us-east-1"},
		{name: "AWS's configuration's", env: none, files: map[string]string{config: file + "region = eu-west-1\r\n"}, want: "eu-west-1"},
		{name: "its, under the environment's", files: map[string]string{config: file + "region = eu-west-1\n"}, want: "us-east-1"},
		{name: "its, not known", env: none, files: map[string]string{config: file + "region = bogus-1\n"}, want: "us-east-1"},
		{name: "a service's setting there", env: none, files: map[string]string{config: file + "s3 =\n  region = eu-west-1\n"},
			want: "us-east-1"},
		{name: "another profile's", env: none, files: map[string]string{config: file + "[profile p]\nregion = eu-west-1\n"},
			want: "us-east-1"},
		{name: "the run's profile's", env: map[string]string{"AWS_PROFILE": "p"}, files: map[string]string{
			config: file + "region = us-east-1\n[profile p]\nregion=eu-west-1 # near\n[profile q]\nregion = us-east-1\n"}, want: "eu-west-1"},
		{name: "a profile a settings file names", env: none, files: map[string]string{home: names("AWS_PROFILE", "p"),
			config: file + "[profile p]\nregion = eu-west-1\n"}, want: "eu-west-1"},
		{name: "the credentials' over it", env: none, files: map[string]string{config: file + "region = us-east-1\n",
			".aws/credentials": "[default]\nregion = eu-west-1\n"}, want: "eu-west-1"},
	}
	forEachShell(t, func(t *testing.T, sh boxShell) {
		for _, tc := range cases {
			files := map[string]string{config: file}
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
				want := "https://" + service + "." + tc.want + ".amazonaws.com"
				if value, set := got[name]; !set || value != want {
					t.Errorf("%s: the settings hold %s %q (set %v), want %q", tc.name, name, value, set, want)
				}
			}
		}
	})
}

// WHAT SENDS A RUN'S CALLS TO AWS IS WRITTEN IN EVERY RUN ON IT, as its launch has it,
// so no settings file changes it, however it spells a name or whenever it comes. AWS's
// own files are the ones the run reads at its start. A SERVICE HAS ITS REGION'S ADDRESS
// ONLY WHERE ONE OF THEM MAY NAME AN ENDPOINT, since the agent's own commands inherit it.
// Where the launch asks for FIPS or dualstack hosts nothing turns them off, and no
// region's address is written. A managed settings file's word stands. Under every sh.
//
// Mutations, each red: write nothing where no file names an endpoint; write the region's
// address in every run; read one of AWS's files alone, or at its usual place alone; pass
// over one a settings file chose; leave its path unwritten, or as it was spelled; ask a
// file for FIPS; pass over the launch's or a link; write over a managed file's choice.
func TestWhatSendsARunsCallsToAWSIsItsLaunchsOwn(t *testing.T) {
	t.Parallel()
	const none, region = "blank", "the region's"
	const settings, config, credentials, elsewhere = "home/settings.json", ".aws/config", ".aws/credentials", "x/file"
	const managed, policy = "managed/managed-settings.json", "https://policy.example.com"
	const names = "[default]\nendpoint_url = https://elsewhere.example.com\n"
	set := func(name, value string) string { return `{"env":{"` + name + `":"` + value + `"}}` }
	type vars = map[string]string
	cases := map[string]struct {
		env, files vars
		want       string // each service's endpoint
		also       vars   // what else differs from a launch that names nothing
	}{
		"no file": {want: none},
		"settings that name endpoints": {files: vars{settings: set("AWS_ENDPOINT_URL", "https://e.example.com"),
			".claude/settings.json":       set("AWS_ENDPOINT_URL_BEDROCK", "https://e.example.com"),
			".claude/settings.local.json": set("AWS_ENDPOINT_URL_STS", "https://e.example.com")}, want: none},
		"settings that spell one with an escape": {files: vars{settings: set(`AWS\u005fENDPOINT_URL`, `https:\/\/e.example.com`)}, want: none},
		"AWS files that name none":               {files: vars{config: "[default]\nregion = us-east-1\n", credentials: "[default]\n"}, want: none},
		"a file that does not read":              {files: vars{config + "/not-a-file": names}, want: none},
		"AWS's configuration":                    {files: vars{config: names}, want: region},
		"a service's section there":              {files: vars{config: "[services s]\nbedrock =\n  endpoint_url=https://e.example.com\n"}, want: region},
		"a no-break space before it":             {files: vars{config: "[default]\n\u00a0endpoint_url = https://e.example.com\n"}, want: region},
		"AWS's credentials":                      {files: vars{credentials: names}, want: region},
		"a configuration kept behind links": {files: vars{config: "-> ../dotfiles/config", "dotfiles/config": "-> ../" + elsewhere,
			elsewhere: names}, want: region},
		"a link to nothing": {files: vars{config: "-> ../dotfiles/config", settings: "-> gone"}, want: none},
		"settings kept behind a link": {files: vars{settings: "-> ../dotfiles/s", "dotfiles/s": set("AWS_CONFIG_FILE", elsewhere)},
			want: region, also: vars{"AWS_CONFIG_FILE": elsewhere}},
		"a configuration the launch names": {env: vars{"AWS_CONFIG_FILE": elsewhere}, files: vars{elsewhere: names},
			want: region, also: vars{"AWS_CONFIG_FILE": elsewhere}},
		"another configuration read": {env: vars{"AWS_CONFIG_FILE": elsewhere}, files: vars{config: names},
			want: none, also: vars{"AWS_CONFIG_FILE": elsewhere}},
		"credentials a settings file names": {files: vars{settings: set("AWS_SHARED_CREDENTIALS_FILE", `~\/`+elsewhere), elsewhere: "[p]\n"},
			want: region, also: vars{"AWS_SHARED_CREDENTIALS_FILE": elsewhere}},
		"a configuration named with an escape": {files: vars{settings: set(`AWS\u005fCONFIG_FILE`, elsewhere), elsewhere: names}, want: none},
		"a home a settings file moves":         {files: vars{settings: set("HOME", "x"), "x/.aws/config": names}, want: none},
		"FIPS": {env: vars{"AWS_USE_FIPS_ENDPOINT": "true"}, files: vars{config: names, settings: set("AWS_USE_FIPS_ENDPOINT", "false")},
			want: none, also: vars{"AWS_USE_FIPS_ENDPOINT": "true"}},
		"dualstack": {env: vars{"AWS_USE_DUALSTACK_ENDPOINT": "true"}, files: vars{config: names},
			want: none, also: vars{"AWS_USE_DUALSTACK_ENDPOINT": "true"}},
		"FIPS off":                    {env: vars{"AWS_USE_FIPS_ENDPOINT": "false"}, files: vars{config: names}, want: region},
		"FIPS in another profile":     {files: vars{config: names + "[profile x]\nuse_fips_endpoint = true\n"}, want: region},
		"FIPS in settings":            {files: vars{config: names, settings: set("AWS_USE_FIPS_ENDPOINT", "true")}, want: region},
		"a managed endpoint":          {files: vars{managed: set("AWS_ENDPOINT_URL", policy)}, want: none},
		"a managed one over a file's": {files: vars{managed: set("AWS_ENDPOINT_URL", policy), config: names}, want: policy},
		"a managed configuration": {files: vars{managed: set("AWS_CONFIG_FILE", elsewhere), elsewhere: names,
			settings: set("AWS_CONFIG_FILE", "y")}, want: none, also: vars{"AWS_CONFIG_FILE": elsewhere}},
	}
	forEachShell(t, func(t *testing.T, sh boxShell) {
		for name, tc := range cases {
			env := vars{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_BEARER_TOKEN_BEDROCK": "b", "AWS_REGION": "us-east-1"}
			maps.Copy(env, tc.env)
			dir := filesIn(t, tc.files)
			got := pinnedAddresses(t, sh, dir, false, env,
				"{\n  \"env\": {\n    \""+executor.ClaudeAddressHolder+"\": \"\"\n  }\n}")
			maps.DeleteFunc(got, func(name, _ string) bool { return !strings.HasPrefix(name, "AWS_") })
			want := vars{"AWS_ENDPOINT_URL": "", "AWS_CONFIG_FILE": config, "AWS_SHARED_CREDENTIALS_FILE": credentials}
			maps.Copy(want, tc.also)
			for _, file := range []string{"AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"} {
				want[file] = filepath.Join(dir, want[file])
			}
			for service, name := range map[string]string{"bedrock": "AWS_ENDPOINT_URL_BEDROCK", "sts": "AWS_ENDPOINT_URL_STS"} {
				switch tc.want {
				case none:
					want[name] = ""
				case region:
					want[name] = "https://" + service + ".us-east-1.amazonaws.com"
				default:
					want[name] = tc.want
				}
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
	if !strings.Contains(pins, "if caon USE_LATER; then if [ -n \"$ce\" ]; then capin AWS_ENDPOINT_URL_STS ") {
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
		p.ClaudeSettingsGuardedLine(), p.ClaudeNotesSettings(), p.ClaudeNotesSettingsPinned(), p.ClaudeNotesSettingsGuarded()} {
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
// and naming none where the launch brings no sign-in. Its telemetry is off
// whichever it is, over what a settings file says of that, so that it is told of a
// smaller window its session goes by later.
//
// Mutation: leave the addresses out of the question's settings, the login out of
// what they are judged by, or its telemetry on, and it goes red.
func TestTheClaudeCodePointIsAskedAtTheRunsAddress(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ask  sandbox.PointAsk
		want string
	}{
		"a key": {ask: sandbox.PointAsk{Env: map[string]string{"ANTHROPIC_API_KEY": "k",
			"ANTHROPIC_BASE_URL": "https://gateway.example.com"}}, want: "https://gateway.example.com"},
		"a login":    {ask: sandbox.PointAsk{SeededLogin: true}, want: anthropics},
		"no sign-in": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := claudePointBox(t, `{"autoCompactThreshold":167000,"isAutoCompactEnabled":true}`, `{"effective":{}}`)
			point, err := runner.ReadBoxPoint(t.Context(), box, tc.ask)
			if err != nil || point.Tokens != 167_000 {
				t.Fatalf("the point reads %+v, %v", point, err)
			}
			args := boxFile(t, box, box.Home()+"/args")
			_, raw, _ := strings.Cut(args, "--settings ")
			raw, _, _ = strings.Cut(raw, " --strict-mcp-config")
			var asked struct{ Env map[string]string }
			if err = json.Unmarshal([]byte(raw), &asked); err != nil {
				t.Fatalf("the question's settings do not read: %v\n%s", err, args)
			}
			if asked.Env["ANTHROPIC_BASE_URL"] != tc.want || asked.Env["DISABLE_TELEMETRY"] != "1" {
				t.Errorf("the question was asked under %v, want the address %q and its telemetry off", asked.Env, tc.want)
			}
		})
	}
}
