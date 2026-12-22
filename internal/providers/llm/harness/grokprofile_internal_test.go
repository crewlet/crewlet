package harness

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/programtest"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// The invariants the built-in grok profile keeps, each measured against xAI's
// Grok Build harness 2.0.15 (see the profile's comments): a call offers web
// search and nothing else, a seat's phases keep the harness's own system
// prompt and a side pass replaces it, the transcript reaches the harness in a
// file, the side requests that can be switched off are, and nothing a call
// leaves in the seat's home outlives the calls that share it.

// grok is the shipped profile, which every case here reads.
func grok(t *testing.T) harnessprofile.Profile {
	t.Helper()
	p, ok := harnessprofile.Builtin("grok")
	if !ok {
		t.Fatal("no built-in grok profile")
	}
	return p
}

// grokTools is testdata/grok/2.0.15/tools.json: the tools 2.0.15 offers a
// call, and the names its --disallowed-tools refuses as naming no tool.
type grokTools struct {
	Release     string   `json:"release"`
	Offered     []string `json:"offered"`
	DenyRefused []string `json:"deny_refused"`
}

func grokOffered(t *testing.T) grokTools {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "grok", "2.0.15", "tools.json"))
	if err != nil {
		t.Fatal(err)
	}
	var tools grokTools
	if err := json.Unmarshal(raw, &tools); err != nil {
		t.Fatal(err)
	}
	if want := harnessprofile.Release(grok(t).WrittenFor); tools.Release != want {
		t.Fatalf("tools.json is measured on %s, and the profile is written for %s: measure it again", tools.Release, want)
	}
	return tools
}

// A CALL OFFERS WEB SEARCH AND NOTHING ELSE (local_tools: denied, re-proved on
// 2.0.15). The allowlist names WebSearch alone, which hides five tools whose
// names --disallowed-tools refuses; every other tool 2.0.15 offers is denied
// by the name it offers it under, a denial winning over the allowlist; and NO
// DEAD NAME: each denied name is one 2.0.15 offers and takes. The route with
// tools keeps exactly the two it reaches the seat's server by.
//
// Mutations, each red: Execute dropped from the deny list (offered, uncovered);
// Read added to it (a name 2.0.15 refuses); a 1.0 name (run_terminal_command)
// in place of Shell; GetMcpTools dropped from the route's offer.
func TestGrokOffersWebSearchAndNothingElse(t *testing.T) {
	t.Parallel()
	p, tools := grok(t), grokOffered(t)
	for name, route := range map[string]struct {
		args []string
		want []string
	}{
		"a text function":      {p.CompleteArgs, []string{"WebSearch"}},
		"the route with tools": {p.MCP.CompleteArgs, []string{"WebSearch", "GetMcpTools", "CallMcpTool"}},
	} {
		allowed, ok := flagValues(route.args, "--tools")
		if !ok || !slices.Equal(allowed, []string{"WebSearch"}) {
			t.Errorf("%s: --tools = %q, want WebSearch alone", name, allowed)
		}
		denied, _ := flagValues(route.args, "--disallowed-tools")
		for _, d := range denied {
			if !slices.Contains(tools.Offered, d) || slices.Contains(tools.DenyRefused, d) {
				t.Errorf("%s: --disallowed-tools names %s, which %s does not offer as a name it denies",
					name, d, tools.Release)
			}
		}
		var left []string
		for _, offered := range tools.Offered {
			switch {
			case slices.Contains(denied, offered):
			case offered != "WebSearch" && slices.Contains(tools.DenyRefused, offered):
			case slices.Contains(route.want, offered):
				left = append(left, offered)
			default:
				t.Errorf("%s: %s offers %s, which neither list removes", name, tools.Release, offered)
			}
		}
		slices.Sort(left)
		want := slices.Sorted(slices.Values(route.want))
		if !slices.Equal(left, want) {
			t.Errorf("%s offers %q, want %q", name, left, want)
		}
	}
}

// grokProvider is the shipped profile driven against the fake harness.
func grokProvider(t *testing.T, env map[string]string) *Provider {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() { forgetWorkspace(dir) })
	p, err := New(Config{
		Key: "grok", Model: "grok-4", Harness: "grok", StateDir: dir,
		Overrides: map[string]any{"binary": os.Args[0]},
		Timeout:   20 * time.Second, MaxConcurrent: 1,
		Env:  fakeChildEnv(env),
		Auth: Auth{Mode: AuthSubscription},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return p
}

// A SEAT KEEPS THE HARNESS'S OWN PROMPT AND A SIDE PASS REPLACES IT: --rules lands
// the seat's text after the vendor's static prompt, under the note that says
// which of the two is the role, and --system-prompt-override makes a side
// pass's text the whole system message. Never both flags on one call. Driven
// through Complete, so what is checked is the argv a call is handed.
func TestGrokSeatAppendsAndASidePassReplaces(t *testing.T) {
	t.Parallel()
	const identity = "You are Agent PM at Nimbus."
	for name, tc := range map[string]struct {
		agent      bool
		take, skip string
		want       string
	}{
		"a seat at work": {
			agent: true, take: "--rules", skip: "--system-prompt-override",
			want: harnessNote + "\n\n" + identity,
		},
		"a side pass": {
			agent: false, take: "--system-prompt-override", skip: "--rules",
			want: identity,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := t.TempDir()
			p := grokProvider(t, map[string]string{"FAKE_STDOUT": "ok", "FAKE_RECORD_ARGV": rec})
			comp, err := ask(t, p, llm.Request{Agent: tc.agent, Messages: []llm.Message{
				{Role: llm.RoleSystem, Content: identity},
				{Role: llm.RoleUser, Content: "status?"},
			}})
			if err != nil {
				t.Fatalf("Complete: %v", err)
			}
			if comp.Content != "ok" {
				t.Errorf("content = %q, want the answer the harness printed", comp.Content)
			}
			argv := completionArgv(t, rec)
			got, ok := valueAfter(argv, tc.take)
			if !ok {
				t.Fatalf("argv = %q, want the system prompt on %s", argv, tc.take)
			}
			if got != tc.want {
				t.Errorf("%s carried %q, want %q", tc.take, got, tc.want)
			}
			if slices.Contains(argv, tc.skip) {
				t.Errorf("argv = %q also carries %s — the harness is handed the prompt twice", argv, tc.skip)
			}
		})
	}
}

// THE TRANSCRIPT REACHES THE HARNESS IN A FILE: --prompt-file is a headless single
// turn like -p, with the transcript private in the call's directory rather than
// on argv, where ARG_MAX bounds it and every account on the machine can read
// it. Asked from inside the child, which prints its argv, the file's mode and
// its bytes.
func TestGrokTakesTheTranscriptFromAFile(t *testing.T) {
	t.Parallel()
	p := grokProvider(t, map[string]string{"FAKE_PROMPT_FILE": "--prompt-file"})
	comp, err := ask(t, p, llm.Request{Agent: true, Messages: []llm.Message{
		{Role: llm.RoleSystem, Content: "You are Agent PM at Nimbus."},
		{Role: llm.RoleUser, Content: "what is the status of the launch?"},
	}})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	parts := strings.SplitN(comp.Content, "|", 3)
	if len(parts) != 3 {
		t.Fatalf("the child could not read a prompt file: %s", comp.Content)
	}
	argv, mode, encoded := parts[0], parts[1], parts[2]
	body, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "what is the status of the launch?") {
		t.Errorf("the prompt file holds %q, want the transcript", body)
	}
	if strings.Contains(string(body), "Agent PM") {
		t.Errorf("the prompt file holds %q — the system prompt rides --rules, not the transcript", body)
	}
	if mode != "600" {
		t.Errorf("mode = %s, want 600", mode)
	}
	if strings.Contains(argv, "status of the launch") {
		t.Errorf("argv = %q carries the transcript", argv)
	}
	if slices.Contains(strings.Fields(argv), "-p") {
		t.Errorf("argv = %q carries -p, which takes the next argument as the prompt", argv)
	}
}

// EVERY COMMAND CARRIES THE SWITCHES THAT KEEP A CALL TO ITSELF: no background
// workflows (the list of them left every request), no second model request
// after the answer to summarise the turn, and no cross-session memory whatever
// the account's remote settings say.
func TestGrokCallsCarryTheVendorsSwitches(t *testing.T) {
	t.Parallel()
	env := childEnv(grok(t), &Checkout{Home: t.TempDir(), Cache: t.TempDir(), Work: t.TempDir()}, nil, Auth{})
	for name, want := range map[string]string{
		"GROK_WORKFLOWS":    "0",
		"GROK_TURN_SUMMARY": "0",
		"GROK_MEMORY":       "0",
	} {
		if got := env[name]; got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// NOTHING A CALL LEAVES IN THE SEAT'S HOME OUTLIVES ITS GENERATION: the
// daemon's state with every session's store, the runtime a home unpacks, the
// bundled skills, the prompt history, the log, the agent id and the folders
// --trust records — all measured on 2.0.15.
func TestGrokPrunesWhatACallLeaves(t *testing.T) {
	t.Parallel()
	p := grok(t)
	dir := t.TempDir()
	t.Cleanup(func() { forgetWorkspace(dir) })
	ws, err := Shared(dir, "grok", p)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	left := []string{
		".grok/agent-host/sessions/019a1b2c-0000-7000-8000-000000000000/session.sqlite",
		".grok/agent-host/data.sqlite",
		".grok/agent-host/projects/tmp-call/agent-transcripts/x/subagents/y.jsonl",
		".grok/runtime/044cda11/node/bin/node",
		".grok/bundled/skills/docx/SKILL.md",
		".grok/sessions/%2Ftmp%2Fstate%2Fgrok%2Fwork%2Fcall-1/prompt_history.jsonl",
		".grok/logs/unified.jsonl",
		".grok/agent_id",
		".grok/managed_config.lock",
		".grok/trusted_folders.toml",
	}
	for _, rel := range left {
		path := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := ws.prune(home); err != nil {
		t.Fatalf("prune: %v", err)
	}
	for _, rel := range left {
		if _, err := os.Stat(filepath.Join(home, rel)); !os.IsNotExist(err) {
			t.Errorf("%s outlived the prune (%v): the next call of the seat would find it", rel, err)
		}
	}
}

// grokStandIn is a grok taking exactly the commands the profile names, each as
// 2.0.25 answered it (harnessprofile/testdata/grok/refresh.measured.txt):
// `login` writes the login and the config file the real one leaves beside it,
// `whoami --format json` says whether auth.json holds a session and exits 0
// either way, and `logout` of a session empties auth.json, leaving loggedOut as
// its trace (and, unconfirmed, the line a failed sign-out prints), while with
// none it says "No cached session to log out of." and leaves no trace.
func grokStandIn(t *testing.T, login []byte, loggedOut string, unconfirmed bool) string {
	t.Helper()
	said := ""
	if unconfirmed {
		said = ` && echo "The server sign-out could not be confirmed, so this login's session may stay active until it expires." >&2`
	}
	// In a directory of its own: the entry keeps its state under <StateDir>/grok.
	bin := filepath.Join(t.TempDir(), "grok")
	script := `#!/bin/sh
f="$HOME/.grok/auth.json"
case "$*" in
login) mkdir -p "$HOME/.grok" && printf '%s' '` + string(login) + `' > "$f" &&
	printf 'model = "grok-4"\n' > "$HOME/.grok/config.toml" ;;
"whoami --format json") if grep -q '"key"' "$f" 2>/dev/null; then
	echo '{"status": "authenticated", "isAuthenticated": true, "message": "Logged in (unable to fetch user details)"}'
	else echo '{"status": "unauthenticated", "isAuthenticated": false, "message": "Not logged in"}'; fi ;;
logout) if grep -q '"key"' "$f" 2>/dev/null; then printf '{}' > "$f" && : > '` + loggedOut + `' &&
	echo 'Logged out' >&2` + said + `; else echo 'No cached session to log out of.' >&2; fi ;;
*) echo "grok: unexpected arguments: $*" >&2; exit 2 ;;
esac
`
	if err := programtest.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

// GROK SIGNS IN, SAYS SO AND SIGNS OUT WITH ITS OWN COMMANDS: `grok login`'s
// cursor::session entry is the entry's login and nothing else it leaves is,
// whoami's JSON is read for the answer since it exits 0 signed out, and
// `grok logout` runs before the login goes.
//
// Mutations, each red: drop login_args (the login is refused), add --oauth to
// it or drop whoami's --format json (the stand-in refuses), drop
// status_fields.signed_in (signed in after the logout), drop logout_args or
// remove the login before it runs (Cursor's session is never ended), name
// another login file throughout the profile (nothing left where it is read).
func TestGrokSignsInReportsAndSignsOutWithItsOwnCommands(t *testing.T) {
	t.Parallel()
	p, login, loggedOut := grokEntry(t, false)
	var errOut bytes.Buffer
	if err := p.BrokerLogin(t.Context(), ownTime, nil, &bytes.Buffer{}, &errOut); err != nil {
		t.Fatalf("crewlet llm login: %v\n%s", err, errOut.String())
	}
	creds := filepath.Join(p.ws.CredentialsDir(), "auth.json")
	if kept, err := os.ReadFile(creds); err != nil || !bytes.Equal(kept, login) {
		t.Fatalf("the entry's login is %s (%v), want what grok login wrote, %s", kept, err, login)
	}
	if _, err := os.Stat(filepath.Join(p.ws.CredentialsDir(), "config.toml")); !os.IsNotExist(err) {
		t.Errorf("the harness's config reached credentials/ (%v): only the login is the entry's", err)
	}
	if got, err := p.LoginStatus(t.Context()); err != nil || got.State != LoginSignedIn {
		t.Errorf("signed in, the status is %+v (%v), want signed in", got, err)
	}
	if err := p.Logout(t.Context(), &bytes.Buffer{}, &errOut); err != nil {
		t.Fatalf("crewlet llm logout: %v\n%s", err, errOut.String())
	}
	if _, err := os.Stat(loggedOut); err != nil {
		t.Errorf("grok logout never ended a session (%v): Cursor's session outlives the logout", err)
	}
	if _, err := os.Stat(creds); !os.IsNotExist(err) {
		t.Errorf("the login outlived the logout (%v)", err)
	}
	if got, err := p.LoginStatus(t.Context()); err != nil || got.State != LoginSignedOut {
		t.Errorf("signed out, the status is %+v (%v), want signed out: whoami exits 0 either way", got, err)
	}
}

// A LOGOUT CURSOR NEVER CONFIRMED FAILS: grok 2.0.25 exits 0 then too, saying
// "The server sign-out could not be confirmed" (its record), and a logout
// reported done would leave an operator believing a session revoked that stays
// live until it expires. The login still goes, as for any vendor failure.
//
// Mutations, each red: drop grok's logout_failure_markers, or stop reading
// what the logout said.
func TestAGrokLogoutCursorNeverConfirmedFails(t *testing.T) {
	t.Parallel()
	p, _, loggedOut := grokEntry(t, true)
	var errOut bytes.Buffer
	if err := p.BrokerLogin(t.Context(), ownTime, nil, &bytes.Buffer{}, &errOut); err != nil {
		t.Fatalf("crewlet llm login: %v\n%s", err, errOut.String())
	}
	err := p.Logout(t.Context(), &bytes.Buffer{}, &errOut)
	if err == nil || !strings.Contains(err.Error(), "did not finish") ||
		!strings.Contains(err.Error(), "could not be confirmed") {
		t.Errorf("a logout Cursor never confirmed returned %v, want a vendor logout that did not finish, "+
			"naming grok's line", err)
	}
	if !strings.Contains(errOut.String(), "could not be confirmed") {
		t.Errorf("grok's own line did not reach the operator: %q", errOut.String())
	}
	if _, err := os.Stat(loggedOut); err != nil {
		t.Errorf("grok logout never ran (%v)", err)
	}
	if _, err := os.Stat(filepath.Join(p.ws.CredentialsDir(), "auth.json")); !os.IsNotExist(err) {
		t.Errorf("the login outlived the logout (%v): an unconfirmed revocation still removes it", err)
	}
}

// grokEntry is a grok entry on the built-in profile whose binary is
// [grokStandIn], with the login it writes and the trace its logout leaves.
func grokEntry(t *testing.T, unconfirmed bool) (p *Provider, login []byte, loggedOut string) {
	t.Helper()
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"user_01FAKE","exp":4102444800}`))
	login, err := json.Marshal(map[string]any{"cursor::session": map[string]any{
		"key": "eyJhbGciOiJub25lIn0." + claims + ".c2ln", "auth_mode": "oidc",
		"refresh_token": "fake-refresh", "expires_at": "2100-01-01T00:00:00Z",
		"user_id": "user_01FAKE", "email": "nobody@example.com",
		"oidc_issuer": "https://cursor.com", "api_origin": "https://api2.cursor.sh",
	}})
	if err != nil {
		t.Fatal(err)
	}
	loggedOut = filepath.Join(t.TempDir(), "logged-out")
	dir := t.TempDir()
	t.Cleanup(func() { forgetWorkspace(dir) })
	p, err = New(Config{Key: "grok", Model: "grok-4", Harness: "grok", StateDir: dir,
		Timeout: 20 * time.Second, MaxConcurrent: 1, Auth: Auth{Mode: AuthSubscription},
		Overrides: map[string]any{"binary": grokStandIn(t, login, loggedOut, unconfirmed)}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return p, login, loggedOut
}

// A GROK CALL STARTS WITH NOTHING FROM ITS HOME THAT THE PROFILE DOES NOT WRITE,
// but the login. Each path planted below reached a request, ran, or set the
// model's API base (the grok profile's comment has which, and which were
// measured on 2.0.15): the generation's prune takes each, and the home's
// config.toml turns every cell of the other vendors' sources off.
//
// Mutations, each red: drop .grok/hooks, .grok/hooks-paths,
// .grok/CLAUDE.local.md, .grok/models_cache.json, .agents or .bashrc from
// volatile_paths; drop `skills = false` from the Cursor cell; add .grok to
// volatile_paths (the login goes).
func TestAGrokCallStartsWithNothingItsHomeHeld(t *testing.T) {
	t.Parallel()
	p := grok(t)
	dir := t.TempDir()
	t.Cleanup(func() { forgetWorkspace(dir) })
	ws, err := Shared(dir, "grok", p)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	planted := []string{
		".grok/AGENTS.md",
		".grok/Agents.md",
		".grok/AGENT.md",
		".grok/CLAUDE.md",
		".grok/Claude.md",
		".grok/CLAUDE.local.md",
		".grok/rules/r.md",
		".grok/skills/s/SKILL.md",
		".grok/skills/group/s/SKILL.md",
		".grok/commands/c.md",
		".grok/agents/a.md",
		".grok/workflows/w.rhai",
		".grok/bundled/skills/s/SKILL.md",
		".grok/hooks/hooks.json",
		".grok/hooks/other.json",
		".grok/hooks-paths",
		".grok/requirements.toml",
		".grok/models_cache.json",
		".grok/models_cache.json.lock",
		".agents/skills/s/SKILL.md",
		".agents/commands/c.md",
		".claude/CLAUDE.md",
		".claude/rules/r.md",
		".claude/skills/s/SKILL.md",
		".claude/agents/a.md",
		".claude/settings.json",
		".claude/plugins/installed_plugins.json",
		".cursor/skills/s/SKILL.md",
		".cursor/rules/r.mdc",
		".bash_profile",
		".bash_login",
		".profile",
		".bashrc",
	}
	const login = ".grok/auth.json"
	for _, rel := range append(slices.Clone(planted), login) {
		path := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := ws.prune(home); err != nil {
		t.Fatalf("prune: %v", err)
	}
	for _, rel := range planted {
		if _, err := os.Stat(filepath.Join(home, rel)); !os.IsNotExist(err) {
			t.Errorf("%s outlived the prune (%v): the seat's next call would start with it", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(home, login)); err != nil {
		t.Errorf("the prune took the login %s: %v", login, err)
	}
	var config string
	for _, f := range p.SeedFiles {
		if f.Path == ".grok/config.toml" {
			config = f.Content
		}
	}
	for _, vendor := range []string{"claude", "cursor"} {
		cell := "[compat." + vendor + "]\nmcps = false\nhooks = false\nskills = false\nrules = false\nagents = false\n" +
			"sessions = false\n"
		if !strings.Contains(config, cell) {
			t.Errorf("the home's config.toml seed lacks %q:\n%s", cell, config)
		}
	}
}

// WHAT THE API REFUSED IS NAMED, in the harness's own words as 2.0.15 printed them:
// signed out and a key the API refuses are the login, and a 402 is a spent
// account, which sits the entry out rather than failing every seat on it as a
// server error.
func TestGrokNamesWhatTheAPIRefused(t *testing.T) {
	t.Parallel()
	p := grok(t)
	for name, tc := range map[string]struct {
		stderr string
		want   llm.ErrorKind
	}{
		"signed out": {
			stderr: "Not signed in. To authenticate without a browser, run:\n  grok login --device-code\n\n" +
				"Alternatively, set the XAI_API_KEY environment variable or run `grok login` on a machine with a browser.\n",
			want: llm.KindAuth,
		},
		"a key the API refuses": {
			stderr: "Error: Internal error: {\n  \"message\": \"Unauthorized (401) from https://api.x.ai/v1/responses: " +
				"Client specified an invalid argument: Incorrect API key provided.\",\n  \"http_status\": 401\n}\n",
			want: llm.KindAuth,
		},
		"a spent account": {
			stderr: "Error: Internal error: {\n  \"message\": \"API error (status 402 Payment Required): " +
				"Payment required: out of credits.\",\n  \"http_status\": 402\n}\n",
			want: llm.KindRateLimit,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hit, ok := classifyMarkers(p, harnessOutput{stderr: tc.stderr, failed: true})
			if !ok || hit.Kind != tc.want {
				t.Errorf("classified %+v (matched %v), want %v for:\n%s", hit, ok, tc.want, tc.stderr)
			}
		})
	}
}
