package executor_test

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// codexKey is the API key a run here holds, in the variable its harness's
// profile hands an entry's key in ([codexKeyIn]).
const codexKey = "sign-in-placeholder"

// codexKeyIn is a run's environment holding key as its entry's API key.
func codexKeyIn(t *testing.T, key string) map[string]string {
	t.Helper()
	profile, ok := harnessprofile.Builtin(executor.CodexName)
	if !ok || profile.APIKeyEnv == "" {
		t.Fatal("the codex profile names no variable for an API key")
	}
	return map[string]string{profile.APIKeyEnv: key}
}

// filesHolding is every file under root that holds word. One gone before it is
// read is no longer there to hold it: a run's hold refresher outlives the script
// by up to a second and drops its own ([executor.Paths.HeldRefresh]).
func filesHolding(t *testing.T, root, word string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() {
			var raw []byte
			if raw, err = os.ReadFile(path); bytes.Contains(raw, []byte(word)) { //nolint:gosec // a file of the case's own box
				found = append(found, path)
			}
		}
		if path != root && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	})
	if err != nil {
		t.Fatalf("reading the box's files: %v", err)
	}
	return found
}

// A CODEX RUN ON AN API KEY IS SIGNED IN WITH THE KEY, WHICH IS SAVED AS NO LOGIN.
// The app-server makes the run's requests and does not read the key, so before
// anything else is asked of it, which of the seat's tools it serves and a
// continued session's load included, it is handed the key, and it keeps it in
// its memory: the launch writes it to no file of this `direct` box and on no
// command line, and a ChatGPT login in the home is neither used nor changed. A
// run on that login alone is handed nothing, and Codex keeps the login where it
// always does.
//
// Mutation: drop the sign-in, ask it after the tools or the thread's load, start
// the server on Codex's own store, or do either for a run with no key, and this
// goes red.
func TestACodexRunOnAnAPIKeyIsSignedInWithIt(t *testing.T) {
	t.Parallel()
	const login = `{"tokens":{"refresh_token":"placeholder-refresh"}}` + "\n"
	const thread = "019a1f00-0000-7000-8000-000000000004"
	signedIn := []string{"config/read", "account/login/start"}
	for name, c := range map[string]struct {
		key, login, resume string
		tools              map[string]sandbox.MCPServer
		asked              []string // what the server was asked before exec began
	}{
		"a key":                           {key: codexKey, asked: signedIn},
		"a key beside a ChatGPT login":    {key: codexKey, login: login, asked: signedIn},
		"a key, with the seat's tools":    {key: codexKey, tools: loadsBridge, asked: append(slices.Clone(signedIn), "config/read", "mcpServerStatus/list")},
		"a key, continuing its session":   {key: codexKey, resume: thread, asked: append(slices.Clone(signedIn), "modelProvider/list", "thread/resume")},
		"a ChatGPT login alone":           {login: login},
		"a login beside an empty key":     {login: login},
		"a login, continuing its session": {login: login, resume: thread, asked: []string{"modelProvider/list", "thread/resume"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, record := codexBox(t, "0.171.0")
			p := executor.PathsFor(box)
			auth := p.CodexHome() + "/auth.json"
			if c.login != "" {
				if err := box.WriteFile(t.Context(), auth, []byte(c.login)); err != nil {
					t.Fatal(err)
				}
			}
			if c.resume != "" {
				if err := box.WriteFile(t.Context(), p.CodexSessions()+"/2026/11/21/rollout-2026-11-21T09-00-00-"+thread+".jsonl",
					[]byte(codexInstructionsLine("an earlier launch's")+"\n")); err != nil {
					t.Fatal(err)
				}
			}
			var env map[string]string
			if c.key != "" || name == "a login beside an empty key" {
				env = codexKeyIn(t, c.key)
			}
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", FreshBrief: "start over", Resume: c.resume, Env: env, MCPServers: c.tools})
			if !res.Success {
				t.Fatalf("the run failed: %s\n%s", res.Error, boxFile(t, box, p.Err()))
			}

			asked := slices.DeleteFunc(strings.Fields(recordedFile(t, record, "methods-before-exec")),
				func(method string) bool { return method == "initialize" })
			if !slices.Equal(asked, c.asked) {
				t.Errorf("before exec the server was asked %q, want %q", asked, c.asked)
			}
			logins := ""
			if c.key != "" {
				logins = `{"apiKey":"` + codexKey + `","type":"apiKey"}` + "\n"
			}
			if got := recordedFile(t, record, "logins"); got != logins {
				t.Errorf("the server was signed in with %q, want %q", got, logins)
			}
			server := recorded(t, record, "server-argv")
			if inMemory := slices.Contains(server, `cli_auth_credentials_store="ephemeral"`); inMemory != (c.key != "") {
				t.Errorf("the server keeps its sign-in in memory: %v, want that for a key alone: %q", inMemory, server)
			}

			if held := filesHolding(t, filepath.Dir(box.Home()), codexKey); len(held) > 0 {
				t.Errorf("the key is in the box's files %q", held)
			}
			for _, argv := range []string{"server-argv", "exec-argv", "guard-argv"} {
				if said := recordedFile(t, record, argv); strings.Contains(said, codexKey) {
					t.Errorf("the key is on a command line (%s): %s", argv, said)
				}
			}
			kept, err := os.ReadFile(auth) //nolint:gosec // the case's own box
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if string(kept) != c.login {
				t.Errorf("the home's login is %q after the run, want %q", kept, c.login)
			}
		})
	}
}

// A CODEX RUN THAT CANNOT BE SIGNED IN WITH ITS KEY DOES NOT START, its error
// saying why: where Codex refuses the key, in Codex's words, and where the
// machine's managed configuration has Codex keep a sign-in on disk, over the
// run's own command line, the key then handed to nobody. Started all the same, it
// would run unsigned, or on whatever login the home holds.
//
// Mutation: start the run whatever the sign-in answered, or hand the key to a
// server that keeps it on disk, and this goes red.
func TestACodexRunItsKeyCannotSignInStartsNothing(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		file, holds string // what the case's record says of the server
		says        string
		handed      bool // the server was handed the key
	}{
		"Codex refuses the key": {file: "login-refused", holds: "API key login is disabled. Use ChatGPT login instead.",
			says: "API key login is disabled. Use ChatGPT login instead.", handed: true},
		"the machine keeps sign-ins on disk": {file: "store", holds: "file", says: "/etc/codex/requirements.toml"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, record := codexBox(t, "0.171.0")
			if err := os.WriteFile(filepath.Join(record, c.file), []byte(c.holds), 0o600); err != nil {
				t.Fatal(err)
			}
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", Env: codexKeyIn(t, codexKey)})
			if res.Success || recordedFile(t, record, "exec-argv") != "" {
				t.Errorf("the run started unsigned (success %v)", res.Success)
			}
			for _, words := range []string{c.says, "Codex was not signed in with the run's API key"} {
				if !strings.Contains(res.Error, words) {
					t.Errorf("the run's error does not say %q: %s", words, res.Error)
				}
			}
			if handed := recordedFile(t, record, "logins") != ""; handed != c.handed {
				t.Errorf("the server was handed the key: %v, want %v", handed, c.handed)
			}
			if held := filesHolding(t, filepath.Dir(box.Home()), codexKey); len(held) > 0 {
				t.Errorf("the key is in the box's files %q", held)
			}
		})
	}
}
