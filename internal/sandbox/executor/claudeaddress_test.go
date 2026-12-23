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

// pinnedAddresses runs the script's step under sh and env over settings, and
// returns the `env` of the file it leaves, nil for a file with none.
func pinnedAddresses(t *testing.T, sh boxShell, seeded bool, env map[string]string, settings string) map[string]string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "claude settings.json")
	if err := os.WriteFile(file, []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	argv := sh.argv
	if len(argv) == 0 {
		argv = []string{"sh"}
	}
	cmd := exec.CommandContext(t.Context(), argv[0], append(slices.Clone(argv[1:]), "-c",
		sh.prelude+executor.ClaudeAddressPin(seeded))...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "cs=" + file}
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

// A CLAUDE CODE RUN THE LAUNCH SIGNS IN HAS ITS ADDRESSES IN ITS SETTINGS, AS THE
// LAUNCH'S ENVIRONMENT HOLDS THEM: its own address, Anthropic's where it names
// none; every cloud's switch; and the address of a cloud that is on. A launch
// that brings no sign-in names none of them, so the home's address stands, and a
// cloud's keys that sign no route in are its tools'. Under every sh a box may have.
//
// Mutations, each red: leave an empty block; pin whatever the launch brings; leave out a seeded login;
// count a cloud's keys with its switch off; leave a switch or an on cloud's
// address out; write a value unescaped.
func TestAClaudeRunsSettingsHoldTheAddressItsLaunchSignsInAt(t *testing.T) {
	t.Parallel()
	const gateway = "https://gateway.example.com"
	own := func(address string, over map[string]string) map[string]string {
		want := claudeSwitches(t, over)
		want["ANTHROPIC_BASE_URL"] = address
		return want
	}
	cases := []struct {
		name   string
		seeded bool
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
			want: own(anthropics, map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "ANTHROPIC_BEDROCK_BASE_URL": gateway})},
		{name: "a cloud with no address", env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "true",
			"AWS_ACCESS_KEY_ID": "a"}, want: own(anthropics, map[string]string{"CLAUDE_CODE_USE_BEDROCK": "true",
			"ANTHROPIC_BEDROCK_BASE_URL": ""})},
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
				got := pinnedAddresses(t, sh, tc.seeded, tc.env, string(raw))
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
			for _, name := range r.Address {
				want[name] = "https://" + strings.ToLower(name) + ".example.com"
			}
			maps.Copy(env, want)
			got := pinnedAddresses(t, boxShell{}, false, env,
				"{\n  \"env\": {\n    \""+executor.ClaudeAddressHolder+"\": \"\"\n  }\n}")
			for name, value := range want {
				if got[name] != value {
					t.Errorf("route %s signed in by %s: the settings hold %s %q, want %q", r.ID, sign, name, got[name], value)
				}
			}
		}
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
