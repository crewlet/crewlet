package executor

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// EVERY HARNESS WITH A SETTING FOR A SERVER'S START IS TOLD ITS LIMIT, for a
// command as for an address, in its own setting and unit, and nothing where the
// server has none.
//
// Mutation: write any one harness's setting for an address alone, or always.
func TestEveryHarnessIsToldAServersStartLimit(t *testing.T) {
	t.Parallel()
	const nonce = "abcd1234"
	written := func(v any) string {
		t.Helper()
		out, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	for transport, s := range map[string]sandbox.MCPServer{
		"command": {Name: "files", Transport: sandbox.TransportStdio, Command: "mcp-files"},
		"address": {Name: "files", Transport: sandbox.TransportHTTP, URL: "https://mcp.example.com/mcp"},
	} {
		for _, limit := range []time.Duration{0, 45 * time.Second} {
			s.StartTimeout = limit
			servers := map[string]sandbox.MCPServer{"files": s}
			req := sandbox.RunRequest{MCPServers: servers}
			grok, err := grokConfig(servers, nonce, "/rules", "", false)
			if err != nil {
				t.Fatal(err)
			}
			hermes, err := hermesOverlay(servers, false, nil)
			if err != nil {
				t.Fatal(err)
			}
			for harness, c := range map[string]struct{ text, limit string }{
				"Claude Code":            {"MCP_TIMEOUT=" + claudeServersWait(req), "MCP_TIMEOUT=45000"},
				"Codex":                  {codexConfigTOML(servers, ""), "startup_timeout_sec = 45\n"},
				"Codex, before its turn": {strings.Join(codexPosture(req), " "), "mcp_optional_startup_grace_ms=0"},
				"Qwen Code":              {written(qwenMCP(s)), `"discoveryTimeoutMs":45000`},
				"Qwen Code's helper":     {written(qwenHelperConfigOf(req, Paths{}).Starts), `"waitMs":47000`},
				"OpenCode":               {written(openCodeMCP(servers, &openCodeValueFiles{dir: "/values"})), `"timeout":{"catalog":45000,"startup":45000}`},
				"Grok Build":             {grok, "startup_timeout_sec = 45\n"},
				"Muse Code":              {written(museMCP(s)), `"startup_timeout_sec":45`},
				"Kimi Code":              {written(kimiMCP(s)), `"startupTimeoutMs":45000`},
				"Hermes Agent":           {string(hermes), `"connect_timeout":45`},
			} {
				if got := strings.Contains(c.text, c.limit); got != (limit > 0) {
					t.Errorf("%s's entry for a server at a %s with the limit %s holds %q: %v:\n%s", harness, transport, limit, c.limit, got, c.text)
				}
			}
		}
	}
}

// EVERY SERVER OF AN OPENCODE RUN STATES HOW LONG IT MAY TAKE TO START AND TO LIST ITS
// TOOLS, its own limit or OpenCode's default. One unstated would be what an `mcp.timeout`
// of the box's own documents says: 1 ms there left a run without its tools (measured on
// 2.3.2 and 2.7.0).
//
// Mutation: state neither where the server has no limit, or one of the two.
func TestEveryServerOfAnOpenCodeRunStatesItsStartLimits(t *testing.T) {
	t.Parallel()
	values := &openCodeValueFiles{dir: "/values"}
	for name, entry := range openCodeMCP(map[string]sandbox.MCPServer{
		"crewlet": {URL: "http://127.0.0.1:9100/mcp/x", Transport: sandbox.TransportHTTP, AlwaysLoaded: true, CallTimeout: time.Minute},
		"files":   {Command: "mcp-files", StartTimeout: 45 * time.Second},
	}, values) {
		timeout, _ := entry.(map[string]any)["timeout"].(map[string]any)
		want := map[string]int64{"crewlet": 30_000, "files": 45_000}[name]
		if timeout["startup"] != want || timeout["catalog"] != want {
			t.Errorf("%s states the limits %v, want %d ms to start and to list its tools", name, timeout, want)
		}
	}
}

// CLAUDE CODE'S ONE BOUND IS THE LONGEST LIMIT, never under what the run's own
// server needs, and never over one the entry's environment sets.
//
// Mutation: take the shortest, drop the least, or write over the entry's.
func TestClaudeCodesOneBoundHoldsEveryServersLimit(t *testing.T) {
	t.Parallel()
	of := func(limits ...time.Duration) map[string]sandbox.MCPServer {
		servers := map[string]sandbox.MCPServer{"crewlet": {AlwaysLoaded: true}}
		for i, limit := range limits {
			servers[string(rune('a'+i))] = sandbox.MCPServer{Command: "x", StartTimeout: limit}
		}
		return servers
	}
	for name, c := range map[string]struct {
		req  sandbox.RunRequest
		want string
	}{
		"none set":         {sandbox.RunRequest{MCPServers: of()}, ""},
		"the longest":      {sandbox.RunRequest{MCPServers: of(50*time.Second, 2*time.Minute, time.Second)}, "120000"},
		"a small one":      {sandbox.RunRequest{MCPServers: of(5 * time.Second)}, "30000"},
		"the entry's own":  {sandbox.RunRequest{MCPServers: of(time.Minute), Env: map[string]string{"MCP_TIMEOUT": "90000"}}, ""},
		"the entry's none": {sandbox.RunRequest{MCPServers: of(time.Minute), Env: map[string]string{"MCP_TIMEOUT": ""}}, ""},
	} {
		if got := claudeServersWait(c.req); got != c.want {
			t.Errorf("%s: MCP_TIMEOUT is %q, want %q", name, got, c.want)
		}
	}
}

// A SCRIPT WAITS AS LONG AS ITS HARNESS MAY, a limit for the handshake and one for
// the tools, and never as long as its clock cannot read. Codex's resume, and its check's
// listing of other servers, wait four and half a minute more: it holds each of a server's
// setting up, two handshakes and its listing to the whole limit. OpenCode's waits a
// minute at the least, and Qwen Code's helper one limit, cut at Qwen Code's five minutes.
//
// Mutation: wait one limit, leave a long one uncut, bound either of Codex's by the bridge's,
// or OpenCode's by its least.
func TestARunsScriptWaitsForBothHalvesOfAStart(t *testing.T) {
	t.Parallel()
	const most = sinceMostSeconds * time.Second / 2
	for limit, want := range map[time.Duration]struct{ script, codex, openCode, qwen time.Duration }{
		0:               {0, 90 * time.Second, time.Minute, 0},
		5 * time.Second: {20 * time.Second, 90 * time.Second, time.Minute, 7 * time.Second},
		2 * time.Minute: {250 * time.Second, 520 * time.Second, 250 * time.Second, 122 * time.Second},
		240 * time.Hour: {most, most + 30*time.Second, most, 302 * time.Second},
	} {
		servers := map[string]sandbox.MCPServer{"files": {Command: "x", StartTimeout: limit}, "docs": {Command: "x"},
			"crewlet": {URL: "http://127.0.0.1:9100/mcp/x", AlwaysLoaded: true}}
		if got := startsWait(servers); got != want.script {
			t.Errorf("a script waits %s for a limit of %s, want %s", got, limit, want.script)
		}
		room := `wait_seconds":` + strconv.Itoa(int(want.codex/time.Second))
		paths := Paths{Home: "/home/user"}
		if resume := codexResume(paths, "th", servers); !strings.Contains(resume, `"`+room+"}") {
			t.Errorf("a resumed Codex thread with a limit of %s is not given %s to load:\n%s", limit, want.codex, resume)
		}
		if check := codexBridgeCheck(sandbox.RunRequest{MCPServers: servers}, paths); !strings.Contains(check, `"servers_`+room+",") ||
			!strings.Contains(check, `"wait_seconds":90}`) {
			t.Errorf("Codex's check with a limit of %s does not give its other listings %s:\n%s", limit, want.codex, check)
		}
		req := sandbox.RunRequest{MCPServers: servers}
		waits := `"$ce" -ge ` + strconv.Itoa(int(want.openCode/time.Second)) + " ]; then\n    if [ -n \"$own\" ]; then lost='still connecting"
		if script := (OpenCode{}).Script(req, Session{}, paths, ""); !strings.Contains(script, waits) {
			t.Errorf("OpenCode's script with a limit of %s does not wait %s for the servers:\n%s", limit, want.openCode, script)
		}
		if got := time.Duration(qwenHelperConfigOf(req, paths).Starts["files"].WaitMs) * time.Millisecond; got != want.qwen {
			t.Errorf("Qwen Code's helper waits %s for a limit of %s, want %s", got, limit, want.qwen)
		}
	}
}

// A SERVER'S PROCESS ID IS ITS COMMAND'S OWN, so that a look at it says whether
// the server runs and a stop reaches it: the script that leaves it is gone, in every
// shell a box may run it with. One it cannot write leaves the server its start.
//
// Its environment is its own too.
//
// Mutation: start the command as a child, drop its arguments, or keep the file's
// name in a variable `at`.
func TestTheProcessIDLeftIsTheServersOwn(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsHere(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			start := filepath.Join(dir, "start")
			if err := os.WriteFile(start, []byte(pidScript), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, at := range []string{filepath.Join(dir, "a server.pid"), filepath.Join(dir, "none", "x")} {
				args := append(slices.Clone(sh.argv[1:]), start, at, "sh", "-c", `echo "$$ $1 $2$at"`, "x", "a b", "")
				cmd := exec.CommandContext(t.Context(), sh.argv[0], args...)
				cmd.Env = append(os.Environ(), "at=its own")
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				pid, rest, _ := strings.Cut(string(out), " ")
				if rest != "a b its own\n" {
					t.Errorf("the command was given %q, its environment's variable last", rest)
				}
				if left, err := os.ReadFile(at); err == nil && string(left) != pid+"\n" {
					t.Errorf("the file holds %q, and the command's own id is %s", left, pid)
				} else if missing := os.IsNotExist(err); missing != strings.Contains(at, "none") {
					t.Errorf("%s: %v", at, err)
				}
			}
		})
	}
}

// WHAT CODEX'S LOG SAYS OF A SERVER IT GAVE UP is read by the server's name and
// the time alone, over midnight too, from the thread's start to the run's first answer: what
// fails before is a start of the bridge check's, and what fails later a sub-agent's, or a
// server the run had. Its error, which may quote what the server printed, is never read.
//
// Mutation: read from the log's start or past the first answer, take the name out of the
// error, cut one at a space, or drop either form.
func TestCodexsWordOnAServerIsOfItsStart(t *testing.T) {
	t.Parallel()
	line := func(at, message, name, why string) string {
		return `{"timestamp":"2026-12-31T` + at + `.123456Z","level":"WARN","fields":{"message":"` + message + `","error":"` + why +
			`","server_name":"` + name + `"},"target":"codex_mcp::rmcp_client"}` + "\n"
	}
	checked := line("23:58:01", "MCP server startup failed", "docs", "x") + line("23:58:02", "MCP server startup failed", "had", "x")
	log := line("23:59:58", "MCP server startup failed", "docs", `said \"server_name\":\"`+madeUp+`\"`) +
		line("23:59:59", "MCP server is slow", "slow", "x") + "a line of no form\n" +
		line("00:01:09", "MCP server startup failed", "files", "timed out") +
		line("00:01:09", "MCP server startup failed", "docs  old", "timed out") +
		`{"timestamp":"2026-12-31T00:01:10.1Z","level":"WARN","fields":{"message":"MCP server unavailable","server_name":"\"web\"","reason":"startup timed out"},"target":"codex_mcp_startup"}` + "\n" +
		`{"timestamp":"2026-12-31T00:01:20.1Z","level":"TRACE","fields":{"message":"post sampling token estimate"},"target":"x"}` + "\n" +
		line("00:02:09", "MCP server startup failed", "later", "x")
	servers := map[string]sandbox.MCPServer{"docs": {Command: "x"}}
	for _, sh := range boxShellsHere(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			p := Paths{Home: t.TempDir(), Box: "b"}
			if err := os.MkdirAll(p.MCPServers(), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p.CodexServerLog(), []byte(checked), 0o600); err != nil {
				t.Fatal(err)
			}
			script := codexThreadStarts(p) + "printf %s " + shellword.Quote(log) + " >> " + shellword.Quote(p.CodexServerLog()) +
				"\nmf='23 59 08'\n" + codexServersMissing(p, servers) + "cat " + shellword.Quote(p.mcpMissing())
			out, err := exec.CommandContext(t.Context(), sh.argv[0], append(slices.Clone(sh.argv[1:]), "-c", script)...).CombinedOutput()
			if want := "docs\t50\nfiles\t121\ndocs  old\t121\nweb\t122\n"; err != nil || string(out) != want {
				t.Errorf("Codex's log reads as %q, %v, want %q", out, err, want)
			}
		})
	}
	if script := codexServersMissing(Paths{}, map[string]sandbox.MCPServer{"crewlet": {AlwaysLoaded: true}}); script != "" {
		t.Errorf("a run with no server of the company's reads the log: %s", script)
	}
}

// A RUN READS ITS OWN SERVER'S LOG ALONE, AND FROM ITS THREAD'S START: the log is begun
// anew by each launch, an earlier run's of the same session lost, and the start is taken
// after the bridge check and before a session taken up again loads its servers.
//
// Mutation: add to the log, or take the start after the resume or before the check.
func TestACodexRunsThreadStartsAfterItsCheckAndBeforeItsResume(t *testing.T) {
	t.Parallel()
	p := Paths{Home: t.TempDir(), Box: "b"}
	servers := map[string]sandbox.MCPServer{"docs": {Command: "x"}, "crewlet": {URL: "http://127.0.0.1:9100/mcp/x", AlwaysLoaded: true}}
	for _, continues := range []bool{false, true} {
		script := codexScript(sandbox.RunRequest{Brief: "x", MCPServers: servers}, Session{ID: "s", Continues: continues}, p, codexRunTimes())
		steps := []string{" > " + shellword.Quote(p.CodexServerLog()) + " 2>&1 &\n", "-adapter codex-bridge", codexThreadStarts(p)}
		if continues {
			steps = append(steps, "-adapter codex-resume")
		}
		at := -1
		for _, step := range append(steps, codexServersMissing(p, servers)) {
			i := strings.Index(script, step)
			if i <= at || strings.Count(script, step) != 1 {
				t.Errorf("a run (continued: %t) has %q %d times, first at %d, want it once and after %d", continues, step, strings.Count(script, step), i, at)
			}
			at = i
		}
	}
}

// CLAUDE CODE'S WORD ON A SERVER IS ITS INIT EVENT'S: one it reports failed is kept with
// the seconds from the harness's start, in every shell a box may run the script with, and none
// of the script's own names changes. One still connecting, or connected with no tool listed, is
// said apart, since it may still come, and only where Claude Code waited for it. One refused a
// sign-in, or not there, is not judged.
//
// Mutation: take any status but `connected` for failed, say one late that wasn't waited for, take
// another server's tool for its own, or read the clock in the script's own shell.
func TestClaudeCodesWordOnAServerIsItsInitEvents(t *testing.T) {
	t.Parallel()
	const event = `{"tools":["Bash","mcp__fine__x","mcp__mute-not__y"],"mcp_servers":[{"name":"crewlet","status":"failed"},` +
		`{"name":"docs","status":"failed","source":"dynamic"},{"name":"it's","status":"failed"},{"name":"slow","status":"pending"},` +
		`{"name":"web","status":"needs-auth"},{"name":"fine","status":"connected"},{"name":"mute","status":"connected"}]}`
	servers := map[string]sandbox.MCPServer{"crewlet": {AlwaysLoaded: true}}
	for _, name := range []string{"docs", "it's", "slow", "web", "fine", "mute", "absent"} {
		servers[name] = sandbox.MCPServer{Command: "x"}
	}
	for _, sh := range boxShellsHere(t) {
		for waited, late := range map[int]string{
			29: "",
			30: "crewlet: the MCP server mute had listed no tools after 30s, so the run began without its tools\n" +
				"crewlet: the MCP server slow had not started after 30s, so the run began without its tools\n",
		} {
			t.Run(sh.name+" "+strconv.Itoa(waited), func(t *testing.T) {
				t.Parallel()
				p := Paths{Home: t.TempDir(), Box: "b"}
				// A clock that moves on by that many seconds while the event is waited for.
				script := "gt=" + shellword.Quote(p.Home+"/gone") + "\n" + `date() { if [ -f "$gt" ]; then echo ` +
					strconv.Itoa(1798686700+waited) + `; else echo 1798686700; fi; }
claudeinit() { : > "$gt"; gl=` + shellword.Quote(event) + "; }\n" + `ca=1 cb=2 cn=3 ce=4
` + claudeServersMissing(p, servers) + `claudemissing; echo "$ca$cb$cn$ce"; cat ` + shellword.Quote(p.mcpMissing())
				out, err := exec.CommandContext(t.Context(), sh.argv[0], append(slices.Clone(sh.argv[1:]), "-c", script)...).CombinedOutput()
				secs := strconv.Itoa(waited)
				if want := late + "1234\ndocs\t" + secs + "\nit's\t" + secs + "\n"; err != nil || string(out) != want {
					t.Errorf("the event reads as %q, %v, want %q", out, err, want)
				}
			})
		}
	}
	if script := claudeServersMissing(Paths{}, map[string]sandbox.MCPServer{"crewlet": {AlwaysLoaded: true}}); script != "" {
		t.Errorf("a run with no server of the company's reads the event for one: %s", script)
	}
}

// WHAT COPILOT'S STREAM SAYS OF A SERVER is its last word before the first answer, with
// the seconds since the server's first start, over midnight too, in every awk a box
// may have: one that came up at its second try is not missing, nor one of an agent's own,
// nor one lost later; and its reason, which may quote the server, is never read.
//
// Mutation: take the first word, read past the first answer, count an agent's server,
// or time a server from its second start.
func TestCopilotsWordOnAServerIsOfItsStart(t *testing.T) {
	t.Parallel()
	line := func(at, name, status, more string) string {
		return `{"type":"session.mcp_server_status_changed","data":{"serverName":"` + name + `","status":"` + status + `"` + more +
			`},"ephemeral":true,"id":"x","timestamp":"2026-12-31T` + at + `.827Z","parentId":"y"}` + "\n"
	}
	stream := line("23:59:30", "docs", "pending", "") + line("23:59:30", "files", "pending", "") +
		line("23:59:31", "docs", "failed", `,"error":"said \"timestamp\":\"2026-12-31T11:11:11Z\",\"status\":\"connected\""`) +
		line("23:59:32", "docs", "pending", "") + line("23:59:33", "files", "failed", "") + line("23:59:34", "files", "connected", "") +
		"a line of no form\n" + `{"type":"session.info","data":{"serverName":"none","status":"failed"},"timestamp":"2026-12-31T23:59:35.1Z"}` + "\n" +
		line("23:59:40", "own", "failed", `},"agentId":"sub-1","x":{"y":"z"`) + line("00:01:32", "docs", "failed", "") +
		`{"type":"assistant.message","data":{},"timestamp":"2026-12-31T00:02:00.1Z"}` + "\n" + line("00:02:09", "late", "failed", "")
	servers := map[string]sandbox.MCPServer{"docs": {Command: "x"}}
	forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
		p := Paths{Home: t.TempDir(), Box: "b"}
		read := filepath.Join(p.Home, "stream")
		if err := os.WriteFile(read, []byte(stream), 0o600); err != nil {
			t.Fatal(err)
		}
		got := string(runSh(t, awk.with("fresh() { cat "+shellword.Quote(read)+"; }\n"+
			copilotServersMissing(p, servers)+"cat "+shellword.Quote(p.mcpMissing()))))
		if want := "docs\t122\n"; got != want {
			t.Errorf("the stream reads as %q, want %q", got, want)
		}
	})
	if script := copilotServersMissing(Paths{}, map[string]sandbox.MCPServer{"crewlet": {AlwaysLoaded: true}}); script != "" {
		t.Errorf("a run with no server of the company's reads the stream: %s", script)
	}
}
