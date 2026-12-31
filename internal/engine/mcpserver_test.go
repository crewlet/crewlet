package engine_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailserver"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/jobsupervisor"
	"github.com/crewlet/crewlet/internal/mcprelay"
	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
	"github.com/crewlet/crewlet/internal/sandbox/kubetest"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// A REAL MCP server, run as a REAL child process, for the ENGINE's wiring.
//
// internal/mcp certifies the protocol and the supervision; the engine's half
// (which servers spawn, which seat's credentials go into which child, whose
// surface the result lands in) cannot be checked with a fake bridge: the
// property is that TWO CHILDREN OF ONE TEMPLATE hold two different seats'
// identities, and a fake would only assert it was called with them. So the
// test binary re-executes itself as a minimal MCP server whose tool
// DESCRIPTION echoes named environment variables: a test reads back the
// credential the child actually received, not what the engine meant to send.

// The server's environment, declared inside the package (export_test.go),
// because a case there launches this same server and cannot read this file.
const (
	toolServerModeEnv = engine.ToolServerModeEnv
	// toolServerToolEnv names the tools this server publishes,
	// comma-separated, with launchToken in each replaced by the launch's
	// number, so a server can list a different tool after a restart.
	toolServerToolEnv = engine.ToolServerToolEnv
	// toolServerEchoEnv names the environment variables, comma separated,
	// whose values are reported back in the tool's description.
	toolServerEchoEnv = engine.ToolServerEchoEnv

	// toolServerRequireEnv names an environment variable the server
	// REFUSES TO START without: empty, it exits non-zero before speaking
	// MCP, as a vendor's server does when its token is empty.
	toolServerRequireEnv = engine.ToolServerRequireEnv

	// toolServerHoldEnv is a path. A server about to refuse for want of its
	// required variable first writes <path>.started and then waits for
	// <path> to exist, so a case can land an apply while the start that is
	// going to fail is still in flight.
	toolServerHoldEnv = engine.ToolServerHoldEnv

	// toolServerReadyEnv is a path the server refuses to start without,
	// standing for a vendor that is not up yet: the failure passes when
	// the file appears, with nothing about the server's spec changing.
	toolServerReadyEnv = engine.ToolServerReadyEnv

	// toolServerLaunchesEnv is a directory every launch records itself in,
	// before anything else, so a case can count the starts the engine made
	// and the server can number its own launch (recordLaunch).
	toolServerLaunchesEnv = engine.ToolServerLaunchesEnv

	// toolServerFailLaunchesEnv lists launch numbers, comma-separated, on
	// which the server exits 1 before speaking MCP: a vendor down for them.
	// Numbered by toolServerLaunchesEnv's directory, which the case must name.
	toolServerFailLaunchesEnv = engine.ToolServerFailLaunchesEnv

	// toolServerCrashLaunchesEnv lists launch numbers, comma-separated,
	// whose process exits with toolServerCrashCode once it has answered its
	// first tools/call: a child that dies after a successful start, while
	// its replacement stays up for the case to read.
	toolServerCrashLaunchesEnv = engine.ToolServerCrashLaunchesEnv

	// toolServerCrashCode is the status a server that dies on purpose exits
	// with, so a case can find it in what the engine reports.
	toolServerCrashCode = engine.ToolServerCrashCode

	// launchToken in toolServerToolEnv is replaced by the launch's number.
	launchToken = engine.ToolServerLaunchToken
)

// thisLaunch is this server process's launch number, zero when unrecorded.
var thisLaunch int

func TestMain(m *testing.M) {
	// A direct box's job runs under this binary as its supervisor.
	jobsupervisor.DispatchIfSupervisor()
	// And an email is taken and opened in processes of this binary.
	mailserver.DispatchIfWorker()
	// And a pod of the cluster that stands in for one runs its commands below it.
	kubetest.RunReaper()
	// GITLET'S HOOK FIRST: an engine test that pushes for real names this
	// binary as its proc-receive hook (gitlettest.HookCommand).
	if status, ok := gitlettest.RunHookIfAsked(); ok {
		os.Exit(status)
	}
	// FIRST: a phase serves its tools to its harness through `<this binary>
	// mcp-relay <socket>`, and under `go test` this binary is the engine.
	mcprelay.DispatchIfRelay()
	if os.Getenv(toolServerModeEnv) != "" {
		os.Exit(runToolServer())
	}
	// A SECOND PROCESS asking whether a store is locked: the only kind of
	// asker a store lock refuses (restore_internal_test.go).
	if path := os.Getenv(engine.ProbeStoreEnv); path != "" {
		os.Exit(engine.RunStoreProbe(path))
	}
	// The memory limits a case asserts are the engine's own, and a shell's
	// GOMEMLIMIT, an empty one too, has it set none. This process keeps the
	// limit its runtime started with.
	if err := os.Unsetenv("GOMEMLIMIT"); err != nil {
		panic(err)
	}
	// A launch of a real runner writes the note helper into its box, which a
	// test binary finds only where helperbuild names it.
	os.Exit(helperbuild.WithHelpers(func() int { return sandboxtest.WithBoxRoot(m.Run) }))
}

// runToolServer speaks newline-delimited JSON-RPC until stdin closes, or
// refuses to start the way the environment asks it to.
func runToolServer() int {
	launch := recordLaunch()
	thisLaunch = launch
	if listsLaunch(toolServerFailLaunchesEnv, launch) {
		fmt.Fprintf(os.Stderr, "refusing launch %d\n", launch)
		return 1
	}
	crashes := listsLaunch(toolServerCrashLaunchesEnv, launch)
	if key := os.Getenv(toolServerRequireEnv); key != "" && os.Getenv(key) == "" {
		if hold := os.Getenv(toolServerHoldEnv); hold != "" {
			holdUntil(hold)
		}
		fmt.Fprintf(os.Stderr, "%s is required and is empty\n", key)
		return 1
	}
	if ready := os.Getenv(toolServerReadyEnv); ready != "" {
		if _, err := os.Stat(ready); err != nil {
			fmt.Fprintln(os.Stderr, "the service this server fronts is not up")
			return 1
		}
	}
	in := bufio.NewReaderSize(os.Stdin, 1<<20)
	for {
		line, err := in.ReadString('\n')
		if trimmed := strings.TrimSpace(line); trimmed != "" && answerRPC(trimmed) && crashes {
			// AFTER the answer is written: the engine must still read the
			// reply of a server that exits on the spot.
			return toolServerCrashCode
		}
		if err != nil {
			return 0
		}
	}
}

// recordLaunch records this launch in toolServerLaunchesEnv's directory, before
// anything else, and returns its number counting from one — zero when no
// directory is named. Two launches racing may read the same number, which is
// why a case names every launch it means to fail or crash.
func recordLaunch() int {
	dir := os.Getenv(toolServerLaunchesEnv)
	if dir == "" {
		return 0
	}
	f, err := os.CreateTemp(dir, "launch-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "launch counter:", err)
		return 0
	}
	_ = f.Close()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	return len(entries)
}

// listsLaunch reports whether the comma-separated launch numbers in env name
// this launch. An unrecorded launch is number zero, which no list names.
func listsLaunch(env string, launch int) bool {
	if launch == 0 {
		return false
	}
	for field := range strings.SplitSeq(os.Getenv(env), ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(field)); err == nil && n == launch {
			return true
		}
	}
	return false
}

// holdUntil announces that this start is in flight and waits for the case to
// let it go. Bounded, so a case that never does cannot strand a child.
func holdUntil(path string) {
	if err := os.WriteFile(path+".started", nil, 0o600); err != nil {
		return
	}
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// answerRPC answers one request, reporting whether it was a tools/call.
func answerRPC(line string) bool {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal([]byte(line), &req); err != nil || len(req.ID) == 0 {
		// Unparseable, or a notification, which a reply would violate.
		return false
	}
	switch req.Method {
	case "server/discover":
		// Refused, so the client falls back to the legacy handshake, as with
		// most servers in the wild.
		reply(req.ID, "", `{"code":-32601,"message":"unsupported"}`)
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		reply(req.ID, fmt.Sprintf(
			`{"protocolVersion":%q,"capabilities":{"tools":{"listChanged":false}},`+
				`"serverInfo":{"name":"crewlet-engine-test","version":"0.0.1"}}`,
			p.ProtocolVersion), "")
	case "ping":
		reply(req.ID, `{}`, "")
	case "tools/list":
		name := strings.ReplaceAll(os.Getenv(toolServerToolEnv), launchToken, strconv.Itoa(thisLaunch))
		if name == "" {
			name = "probe"
		}
		// THE ECHO: what this child's environment actually holds, the only
		// way a test tells one seat's child from another's from outside.
		desc := "a test tool"
		if keys := os.Getenv(toolServerEchoEnv); keys != "" {
			echoed := []string{}
			for key := range strings.SplitSeq(keys, ",") {
				echoed = append(echoed, key+"="+os.Getenv(key))
			}
			desc = strings.Join(echoed, ",")
		}
		// A DEFINITION THAT CHANGES UNDER A RUNNING SERVER: the description
		// is read from the named file at each listing, for the tool
		// ToolServerDescribedEnv names, else every tool.
		described := desc
		if path := os.Getenv(engine.ToolServerDescribeEnv); path != "" {
			if raw, err := os.ReadFile(path); err == nil {
				described = strings.TrimSpace(string(raw))
			}
		}
		only := os.Getenv(engine.ToolServerDescribedEnv)
		listed := make([]string, 0, 1)
		for _, one := range strings.Split(name, ",") {
			said := desc
			if only == "" || only == one {
				said = described
			}
			listed = append(listed, fmt.Sprintf(
				`{"name":%q,"description":%q,"inputSchema":{"type":"object"}}`, one, said))
		}
		ttl := ""
		if ms := os.Getenv(engine.ToolServerTTLEnv); ms != "" {
			ttl = `,"ttlMs":` + ms
		}
		reply(req.ID, `{"tools":[`+strings.Join(listed, ",")+`]`+ttl+`}`, "")
	case "tools/call":
		reply(req.ID, `{"content":[{"type":"text","text":"ok"}]}`, "")
		return true
	default:
		reply(req.ID, "", `{"code":-32601,"message":"method not found"}`)
	}
	return false
}

// reply writes one JSON-RPC response. Exactly one of result and rpcErr is set.
func reply(id json.RawMessage, result, rpcErr string) {
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, id, result)
	if rpcErr != "" {
		body = fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":%s}`, id, rpcErr)
	}
	fmt.Fprintln(os.Stdout, body)
}
