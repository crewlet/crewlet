package executor

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/homesettings"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// madeUp is what stands for a value of the company's in these cases.
const madeUp = "made-up-value"

// valuedServers is a run's servers, each of a kind: the engine's own, a command
// with a variable, an address with a header, one with a reference in it, and one without
// any value.
func valuedServers() map[string]sandbox.MCPServer {
	return map[string]sandbox.MCPServer{
		"crewlet": {Name: "crewlet", Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:7/mcp/tok", AlwaysLoaded: true},
		"local": {Name: "local", Transport: sandbox.TransportStdio, Command: "srv", Args: []string{"-x"},
			Env: map[string]string{"KEY": madeUp + "-1"}},
		"docs": {Name: "docs", Transport: sandbox.TransportHTTP, URL: "https://docs.example.com/mcp",
			Headers: map[string]string{"Authorization": "Bearer " + madeUp + "-2"}},
		"path": {Name: "path", Transport: sandbox.TransportHTTP, URL: "https://mcp.example.com/s/" + madeUp + "-3/mcp",
			Secrets: []string{madeUp + "-3"}},
		"open": {Name: "open", Transport: sandbox.TransportHTTP, URL: "https://open.example.com/mcp"},
	}
}

// A SERVER'S VALUES STAND IN THE RUN'S OWN FILES ALONE, closed to others, and
// the clear before the next launch takes those away; the settings file names
// each server by a program, and one without a value by its address.
//
// Mutations, each red: render the servers as the company has them, for the run's
// session or the fresh one; leave the directory out of [Runner.launchClears].
func TestAServersValuesStandInTheRunsOwnFiles(t *testing.T) {
	t.Parallel()
	for name, h := range map[string]Harness{"codex": Codex{}, "grok": Grok{}, "kimi": Kimi{}, "muse": Muse{}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := shortPathBox(t)
			p := PathsFor(box)
			fresh := valuedServers()
			own := fresh["crewlet"]
			own.URL += "-fresh"
			fresh["crewlet"] = own
			req := sandbox.RunRequest{Brief: "go", MCPServers: valuedServers(), FreshWiring: &sandbox.Wiring{MCPServers: fresh}}
			session := Session{ID: "01a2c581-1ac0-7b93-b557-2e4bfe381d46", Fresh: "01a2c581-1ac0-7b93-b557-2e4bfe381d47", Continues: true}
			if _, err := h.WriteConfig(t.Context(), box, req, session, p); err != nil {
				t.Fatal(err)
			}
			held, open := 0, 0
			err := filepath.WalkDir(box.Home(), func(at string, d fs.DirEntry, err error) error {
				if err != nil || !d.Type().IsRegular() {
					return err
				}
				body, err := os.ReadFile(at)
				if err != nil {
					return err
				}
				if bytes.Contains(body, []byte("open.example.com")) {
					open++
				}
				if !bytes.Contains(body, []byte(madeUp)) {
					return nil
				}
				info, err := d.Info()
				if filepath.Dir(at) != p.MCPServers() || info.Mode().Perm() != 0o600 {
					t.Errorf("%s (%v) holds a server's value", at, info.Mode())
				}
				held++
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if held != 3 || open == 0 {
				t.Errorf("%d files hold a server's value, want 3, and %d the address without one, want some", held, open)
			}
			if _, err = New(h).ClearArtifacts(t.Context(), box); err != nil {
				t.Fatal(err)
			}
			if _, err = os.Stat(p.MCPServers()); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the servers' files are there after the clear: %v", err)
			}
		})
	}
}

// A SERVER LEFT BEHIND IS KNOWN BY THE RUN'S OWN FILE it names, with no launch on record, so it goes from a home's settings as the
// tool bridge does. One that is only an address has no such file, and is named for the person to tell.
//
// Mutation: put the files elsewhere, and they are nobody's.
func TestAServerLeftBehindIsKnownByTheRunsOwnFile(t *testing.T) {
	t.Parallel()
	box := shortPathBox(t)
	p, servers := PathsFor(box), valuedServers()
	delete(servers, "crewlet")
	served, err := runServers(t.Context(), box, p, p.CodexNoteHelper(), nil, false, servers)
	if err != nil {
		t.Fatal(err)
	}
	run, _ := homesettings.For("codex")
	left, err := run.Leave(homesettings.Text{Exists: true, Bytes: []byte(codexConfigTOML(served, ""))}, homesettings.Text{Exists: true}, nil)
	slices.Sort(left.Dropped)
	if want := []string{"mcp_servers.docs", "mcp_servers.local", "mcp_servers.path"}; err != nil || !slices.Equal(left.Dropped, want) || !slices.Equal(left.Strange, []string{"mcp_servers.open"}) {
		t.Errorf("taken out are %q, named %q (%v), want %q out and the open one named", left.Dropped, left.Strange, err, want)
	}
}

// THE HELPER HOLDS A CALL TO THE SERVER'S LIMIT AHEAD OF MUSE, which so never
// gives a call up and with it the server. No other harness's helper has one.
//
// Mutations, each red: hand Muse none; hand another harness one; hold Muse to
// the helper's limit itself.
func TestTheHelpersCallLimitIsAheadOfMuses(t *testing.T) {
	t.Parallel()
	for name, h := range map[string]Harness{"codex": Codex{}, "grok": Grok{}, "kimi": Kimi{}, "muse": Muse{}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := shortPathBox(t)
			p := PathsFor(box)
			servers := valuedServers()
			for server, limit := range map[string]time.Duration{"docs": 5 * time.Minute, "path": 20 * time.Second} {
				s := servers[server]
				s.CallTimeout = limit
				servers[server] = s
			}
			if _, err := h.WriteConfig(t.Context(), box, sandbox.RunRequest{Brief: "go", MCPServers: servers},
				Session{ID: "01a2c581-1ac0-7b93-b557-2e4bfe381d46"}, p); err != nil {
				t.Fatal(err)
			}
			for server, want := range map[string]int{"docs": 300, "path": 20} {
				var file struct {
					Limit int `json:"call_limit_seconds"`
				}
				readJSON(t, box, p.mcpServerFile(server), &file)
				if name != "muse" {
					want = 0
				}
				if file.Limit != want {
					t.Errorf("the helper is told %d s for %s, want %d", file.Limit, server, want)
				}
			}
			if name != "muse" {
				return
			}
			limits := map[string]int64{}
			if err := filepath.WalkDir(box.Home(), func(at string, d fs.DirEntry, err error) error {
				if err != nil || !strings.HasSuffix(at, ".json") || !d.Type().IsRegular() {
					return err
				}
				body, err := os.ReadFile(at)
				var entry museMCPServer
				if err != nil || json.Unmarshal(body, &entry) != nil || len(entry.Args) == 0 {
					return err
				}
				limits[filepath.Base(entry.Args[len(entry.Args)-1])] = entry.ToolTimeoutSec
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if limits["mcp-docs"] != 310 || limits["mcp-path"] != 30 {
				t.Errorf("Muse is held to %v", limits)
			}
		})
	}
}

// AN ADDRESS WITH A VALUE IS REFUSED BY NAME IN A BOX WITHOUT THE HELPER,
// which one without any value, and a command, start in all the same.
//
// Mutation: go on without the helper, and the harness is handed a program that isn't there.
func TestAnAddressWithAValueNeedsTheHelper(t *testing.T) {
	t.Parallel()
	box := sandbox.NewFakeSandbox("b")
	servers := valuedServers()
	delete(servers, "path")
	_, err := runServers(t.Context(), box, PathsFor(box), "/h", errNoHelperBuild, false, servers)
	if !errors.Is(err, errNoHelperBuild) || !strings.Contains(err.Error(), `"docs"`) || strings.Contains(err.Error(), madeUp) {
		t.Errorf("the refusal is %v", err)
	}
	delete(servers, "docs")
	if _, err = runServers(t.Context(), box, PathsFor(box), "/h", errNoHelperBuild, false, servers); err != nil {
		t.Errorf("servers that need no helper: %v", err)
	}
}

// EVERY CHARACTER OF A VALUE AND AN ARGUMENT REACHES THE COMMAND, in every
// shell a box may have, whatever the variable is called, and the command runs
// in the script's own place, so a stop reaches it.
//
// Mutations, each red: quote a value with "…"; export every name; drop the `exec`.
func TestAServersScriptHandsEveryValueOver(t *testing.T) {
	t.Parallel()
	odd := "a'b\"c $HOME `id` \\n\\ * ~ #\n\tline two \u00e9 "
	env := map[string]string{"PLAIN": odd, "lower_1": "'", "EMPTY": "", "a-b": odd, "a.b": "x y", "UID": "77",
		"RANDOM": "7", "PPID": "78", "SHELLOPTS": "s"}
	for _, sh := range boxShellsHere(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			at := filepath.Join(t.TempDir(), "mcp-srv")
			script := serverScript(sandbox.MCPServer{Command: "python3", Env: env, Args: []string{"-c",
				"import os,sys,json; print(json.dumps([os.getpid(), dict(os.environ), sys.argv[1:]]))", odd, "", "-x"}}, at+".outcome")
			if err := os.WriteFile(at, []byte(script), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), sh.argv[0], append(slices.Clone(sh.argv[1:]), at)...)
			var said bytes.Buffer
			cmd.Stderr = &said
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%v: %s", err, &said)
			}
			var pid int
			got, args := map[string]string{}, []string{}
			if err = json.Unmarshal(out, &[]any{&pid, &got, &args}); err != nil {
				t.Fatal(err)
			}
			if pid != cmd.Process.Pid {
				t.Errorf("the command ran as %d beside its script, %d", pid, cmd.Process.Pid)
			}
			maps.DeleteFunc(got, func(name, _ string) bool { _, ok := env[name]; return !ok })
			if !maps.Equal(got, env) {
				t.Errorf("the command's variables are %q\nwant %q", got, env)
			}
			if !slices.Equal(args, []string{odd, "", "-x"}) {
				t.Errorf("the command's arguments are %q", args)
			}
			if _, err = os.Stat(at + ".outcome"); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a command that started left an outcome: %v", err)
			}
		})
	}
}

// NO VARIABLE OF A SHELL'S OWN IS KEPT FROM THE COMMAND: every name the shell's
// program holds, and so every one it may treat its own way, arrives as it was set.
//
// Mutations, each red: export without the unset; leave HISTSIZE out of shellOwn.
func TestAServersScriptHandsOverTheShellsOwnNames(t *testing.T) {
	t.Parallel()
	env := prereqtest.OnPath(t, "env", "the server's script starts a command with it", "it is in coreutils")
	for _, sh := range boxShellsHere(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			program, err := os.ReadFile(sh.argv[0])
			if err != nil {
				t.Fatal(err)
			}
			names := slices.Clone(shellOwn)
			for _, name := range regexp.MustCompile(`[A-Z_][A-Z0-9_]*`).FindAll(program, -1) {
				// PATH finds env, and the loader's own names keep the command from running.
				if text := string(name); text != "PATH" && !strings.HasPrefix(text, "LD_") {
					names = append(names, text)
				}
			}
			slices.Sort(names)
			names = slices.Compact(names)
			if len(names) < 100 {
				t.Fatalf("%s holds %d names", sh.argv[0], len(names))
			}
			for some := range slices.Chunk(names, 100) {
				want := map[string]string{}
				for _, name := range some {
					want[name] = "a-7 x" // no number, which a shell may want
				}
				at := filepath.Join(t.TempDir(), "mcp-srv")
				script := serverScript(sandbox.MCPServer{Command: env, Args: []string{"-0"}, Env: want}, at+".outcome")
				if err := os.WriteFile(at, []byte(script), 0o600); err != nil {
					t.Fatal(err)
				}
				cmd := exec.CommandContext(t.Context(), sh.argv[0], append(slices.Clone(sh.argv[1:]), at)...)
				var said bytes.Buffer
				cmd.Stderr = &said
				out, err := cmd.Output()
				if err != nil {
					t.Errorf("%v: %s", err, &said)
				}
				got := map[string]string{}
				for one := range strings.SplitSeq(string(out), "\x00") {
					if name, value, ok := strings.Cut(one, "="); ok {
						got[name] = value
					}
				}
				for _, name := range some {
					if value, there := got[name]; value != want[name] {
						t.Errorf("%s reached the command as %q (%v)", name, value, there)
					}
				}
			}
		})
	}
}

// THE RUN'S LOG NAMES EACH SERVER IT WENT WITHOUT, as the server's own file or
// the harness's record says it, once each, and never a word of theirs: a harness's reason
// may quote what the server printed.
//
// Mutations, each red: print the outcome as it stands; take a server the harness named for
// none; leave out the look at the command; take the harness's word on a server that was reached.
func TestARunNamesTheServersItWentWithout(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsHere(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			p := Paths{Home: t.TempDir(), Box: "b"}
			servers := map[string]sandbox.MCPServer{"crewlet": {AlwaysLoaded: true}}
			for _, name := range []string{"bare", "file", "dir", "fine", "down", "reached", "said", "odd", "both", "mute"} {
				servers[name] = sandbox.MCPServer{Command: "true"}
			}
			// One of the seat's own over the engine's bridge, which stays an address.
			servers["said"] = sandbox.MCPServer{Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:1/said"}
			if err := os.MkdirAll(p.MCPServers(), 0o700); err != nil {
				t.Fatal(err)
			}
			write := func(at, text string) {
				if err := os.WriteFile(at, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			outcome := func(name string) string { return p.mcpServerFile(name) + ".outcome" }
			run := func(script string) string {
				out, _ := exec.CommandContext(t.Context(), sh.argv[0], append(slices.Clone(sh.argv[1:]), "-c", script)...).CombinedOutput()
				return string(out)
			}
			for name, command := range map[string]string{"bare": "no-such-command-of-ours", "file": p.MCPServers() + "/none",
				"dir": p.MCPServers(), "fine": "true"} {
				run(serverScript(sandbox.MCPServer{Command: command}, outcome(name)))
			}
			write(outcome("down"), "could not be reached")
			write(outcome("mute"), "did not answer")
			write(outcome("reached"), "answered")
			write(outcome("odd"), madeUp)
			write(outcome("both"), "refused the sign-in")
			write(p.mcpMissing(), "said\nboth\nreached\ncrewlet\n"+madeUp+"\n")
			want := ""
			for _, line := range []string{"bare could not be started", "both refused the sign-in", "dir could not be started",
				"down could not be reached", "file could not be started", "mute did not answer", "said did not start"} {
				want += "crewlet: the MCP server " + line + ", so the run went without its tools\n"
			}
			if got := run(serversSaid(p, servers)); got != want {
				t.Errorf("the run says\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// HOW THE HARNESS REACHES THE NETWORK IS RECORDED FOR ITS SERVERS, each variable
// the helper reads one by, as it stood, in a file of the box's user alone; and the
// helper is made one they can run.
//
// Mutation: leave a name out of networkNames.
func TestTheHarnesssWayToTheNetworkIsRecorded(t *testing.T) {
	t.Parallel()
	names := []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy",
		"NO_PROXY", "no_proxy", "NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "SSL_CERT_DIR"}
	for _, sh := range boxShellsHere(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			p := Paths{Home: t.TempDir(), Box: "b"}
			helper := filepath.Join(p.Home, "helper")
			if err := os.WriteFile(helper, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			script := serversReady(p, helper, map[string]sandbox.MCPServer{"srv": {Command: "true"}})
			cmd := exec.CommandContext(t.Context(), sh.argv[0], append(slices.Clone(sh.argv[1:]), "-c", script)...)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SOME_KEY=" + madeUp}
			want := []string{}
			for _, name := range names {
				line := name + `=a 'b' "$HOME" \n %s=` + strings.ToLower(name)
				cmd.Env, want = append(cmd.Env, line), append(want, line)
			}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			got, err := os.ReadFile(p.mcpNetwork())
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSuffix(string(got), "\n"), "\n")
			slices.Sort(lines)
			slices.Sort(want)
			if !slices.Equal(lines, want) {
				t.Errorf("the file holds\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
			}
			for at, mode := range map[string]os.FileMode{p.mcpNetwork(): 0o600, helper: 0o755} {
				if info, err := os.Stat(at); err != nil {
					t.Error(err)
				} else if info.Mode().Perm() != mode {
					t.Errorf("%s has %v, want %v", at, info.Mode().Perm(), mode)
				}
			}
		})
	}
}

// WHAT MUSE CODE RECORDS OF A SERVER IT STARTED WITHOUT is read by its
// name alone, past what the session held before the run, whatever its reason quotes.
//
// Mutation: read the lines before the run too, or a name out of the reason.
func TestMusesWordOnAServerIsItsName(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsHere(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			p := Paths{Home: t.TempDir(), Box: "b"}
			x := t.TempDir()
			if err := os.MkdirAll(p.MCPServers(), 0o700); err != nil {
				t.Fatal(err)
			}
			line := func(name, why string) string {
				return `{"schema_version":1,"payload":{"event":{"kind":"status","message":"Optional MCP server ` + "`" + name +
					"` was skipped during startup: " + why + `"}}}` + "\n"
			}
			if err := os.WriteFile(x+"/session.jsonl", []byte(line("before-0a1b2c", "x")+`{"kind":"other"}`+"\n"+
				line("my-srv-0a1b2c", madeUp)), 0o600); err != nil {
				t.Fatal(err)
			}
			script := "x=" + shellword.Quote(x) + "; mb=1\n" + museMissing(p) + "cat " + shellword.Quote(p.mcpMissing())
			out, err := exec.CommandContext(t.Context(), sh.argv[0], append(slices.Clone(sh.argv[1:]), "-c", script)...).CombinedOutput()
			if err != nil || string(out) != "my-srv\n" {
				t.Errorf("Muse Code's record reads as %q, %v", out, err)
			}
		})
	}
}

// A SERVER KIMI CODE LOST LATER is none the run went without: only what its main
// agent recorded before the run's first step is, by its name alone, whatever its
// reason quotes. Under every awk a box may carry.
//
// Mutation: read past the first step, or a subagent's word.
func TestKimisWordOnAServerIsOfItsStart(t *testing.T) {
	t.Parallel()
	failed := func(agent, name, why string) string {
		return `{"type":"mcp.server_failed","agentId":"` + agent + `","serverName":"` + name + `","transport":"stdio","error":"` + why + `","time":1}` + "\n"
	}
	wire := failed("main", "first", `stderr: {\"serverName\":\"`+madeUp+`\"}`) + failed("agent-z", "other", "x") +
		`{"type":"turn.prompt","text":"mcp.server_failed \"serverName\":\"no\" \"event\":{\"type\":\"step.begin\""}` + "\n" +
		failed("main", "second", "Timed out after 3000ms") +
		`{"type":"context.append_loop_event","agentId":"main","event":{"type":"step.begin","uuid":"s1","turnId":"1","step":1},"time":2}` + "\n" +
		failed("main", "lost", `MCP server \"lost\" closed unexpectedly`)
	forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
		read := exec.CommandContext(t.Context(), "sh", "-c", awk.with("awk "+shellword.Quote(kimiServerFailed)))
		read.Stdin = strings.NewReader(wire)
		if out, err := read.CombinedOutput(); err != nil || string(out) != "first\nsecond\n" {
			t.Errorf("it reads %q, %v", out, err)
		}
	})
}
