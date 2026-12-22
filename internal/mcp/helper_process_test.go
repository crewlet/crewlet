package mcp

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
)

// A REAL MCP server, run as a REAL child process.
//
// Subprocess supervision (environment inheritance, a stderr pipe, a process
// group, a child ignoring SIGTERM, a grandchild outliving its parent) is the
// operating system's, which a fake transport cannot test.
//
// So the test binary re-executes ITSELF in helper mode, speaking
// newline-delimited JSON-RPC by hand rather than through the SDK's server, to
// pin what the CLIENT does with wire shapes an SDK-built server cannot
// produce: an empty or repeated cursor, annotations omitting a hint, a
// content block from a future spec version.

const (
	helperModeEnv = "CREWLET_MCP_TEST_HELPER"

	// helperTools is a JSON array of {name, description, annotations} where
	// annotations is spliced in RAW, so a test can send an object with any
	// subset of the hint keys — including none of them.
	helperToolsEnv = "CREWLET_MCP_TEST_TOOLS"

	// helperPagesEnv selects the pagination shape: "", "two", "empty-cursor",
	// "repeat", "endless", "hang", or "many-N", N tools named tool_0001 on,
	// in pages of helperManyPage.
	helperPagesEnv = "CREWLET_MCP_TEST_PAGES"

	// helperCallEnv selects tools/call behaviour: "", "error", "hang",
	// "empty", "blocks", "die".
	helperCallEnv = "CREWLET_MCP_TEST_CALL"

	// helperCallSeenEnv is a path the helper creates when a tools/call
	// reaches it, before it acts on helperCallEnv: the one sign from outside
	// that a call is in flight at the server rather than still on its way.
	helperCallSeenEnv = "CREWLET_MCP_TEST_CALL_SEEN"

	// helperCallGateEnv is a path a tools/call waits to exist before it
	// answers, off the read loop: a call held in flight, which the helper
	// abandons when its stdin closes, as a stdio server exits then.
	helperCallGateEnv = "CREWLET_MCP_TEST_CALL_GATE"

	// helperStderrEnv is a \n-separated script written to stderr at startup, in
	// base64 ([stderrWords]): a line holding a value of the server's own
	// environment is not kept as it wrote it.
	helperStderrEnv = "CREWLET_MCP_TEST_STDERR"

	// helperEchoEnv names environment variables the helper prints to stderr
	// as KEY=VALUE, so a test can see the child's actual environment.
	helperEchoEnv = "CREWLET_MCP_TEST_ECHO_ENV"

	// helperExitEnv makes the helper exit with this code after writing its
	// stderr script, without ever speaking MCP.
	helperExitEnv = "CREWLET_MCP_TEST_EXIT"

	// helperStartsEnv names a file each helper process appends one line to
	// as it starts, so a test can count the starts a bridge made — the only
	// way to tell from outside that a server was restarted, or that one was
	// NOT.
	helperStartsEnv = "CREWLET_MCP_TEST_STARTS"

	// helperFailStartsEnv makes the helper refuse its first N starts (as
	// counted in helperStartsEnv's file): it exits 1 before speaking MCP, the
	// way a server whose vendor is down at boot fails.
	helperFailStartsEnv = "CREWLET_MCP_TEST_FAIL_STARTS"

	// helperMuteFromEnv makes every start from this one on (as counted in
	// helperStartsEnv's file) hold its pipes and answer nothing: a server
	// whose vendor hangs its handshake, so a start of it lasts until its
	// deadline or until whoever made it gives up.
	helperMuteFromEnv = "CREWLET_MCP_TEST_MUTE_FROM"

	// helperExitAfterEnv makes the helper exit with helperCrashCode once it
	// has answered this many tools/call requests — a server that dies after
	// a successful start, between one call and the next.
	helperExitAfterEnv = "CREWLET_MCP_TEST_EXIT_AFTER"

	// helperHangupAfterEnv makes the helper close its stdout once it has
	// answered this many tools/call requests, and go on running until its
	// stdin closes: a session that ends while the process lives on, which
	// is all an HTTP server's end ever looks like.
	helperHangupAfterEnv = "CREWLET_MCP_TEST_HANGUP_AFTER"

	// helperCrashCode is the status a helper that dies on purpose exits with,
	// so a test can tell its exit from any other.
	helperCrashCode = 3

	// startToken in helperToolsEnv is replaced by the start's number, so a
	// server can list different tools after a restart.
	startToken = "{start}"

	// helperToolsFileEnv names a file each tools/list reads its tools from
	// (helperToolsEnv's payload), so a test can change what a RUNNING
	// server lists by writing it.
	helperToolsFileEnv = "CREWLET_MCP_TEST_TOOLS_FILE"

	// helperTTLEnv is the `ttlMs` every tools/list result states, verbatim;
	// unset states none.
	helperTTLEnv = "CREWLET_MCP_TEST_TTL_MS"

	// helperNotifyEnv makes the helper say its tool list changed
	// (`notifications/tools/list_changed`) after answering each
	// tools/call.
	helperNotifyEnv = "CREWLET_MCP_TEST_NOTIFY"

	// helperListsEnv names a file the helper appends one line to for each
	// tools/list it answers, so a test can count the listings it was asked
	// for.
	helperListsEnv = "CREWLET_MCP_TEST_LISTS"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv(helperModeEnv); mode != "" {
		os.Exit(runHelper(mode))
	}
	os.Exit(m.Run())
}

// helperSpec returns a Spec that launches this test binary in helper mode.
//
// With the race runtime's exit sleep switched off
// ([procgrouptest.StandInRaceOptions]): a race-built helper that exits 0
// otherwise sleeps a second first, which was most of this package's wall
// clock and a floor under every stop it measured. It is set HERE rather than
// left to the GORACE the suite inherits — the child does inherit the parent's
// environment, but a suite should not run at a different speed depending on
// whether whoever ran it exported one. The grandchild modes inherit it with
// the rest of the helper's environment.
func helperSpec(t *testing.T, name, mode string, env map[string]string) Spec {
	t.Helper()
	full := map[string]string{
		helperModeEnv:        mode,
		procgrouptest.GORACE: procgrouptest.StandInRaceOptions(),
	}
	for k, v := range env {
		full[k] = v
	}
	return Spec{
		Name:           name,
		Transport:      TransportStdio,
		Command:        os.Args[0],
		Env:            full,
		StartupTimeout: 20 * time.Second,
		RequestTimeout: 20 * time.Second,
	}
}

// toolsJSON builds the helperToolsEnv payload. annotations is raw JSON or ""
// for a tool with no annotations key at all.
func toolsJSON(tools ...[3]string) string {
	parts := make([]string, len(tools))
	for i, t := range tools {
		name, desc, ann := t[0], t[1], t[2]
		if ann == "" {
			ann = "null"
		}
		parts[i] = fmt.Sprintf(`{"name":%q,"description":%q,"annotations":%s}`, name, desc, ann)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// --- the helper process ----------------------------------------------------

// stderrWords is script as [helperStderrEnv] holds it.
func stderrWords(script string) string { return base64.StdEncoding.EncodeToString([]byte(script)) }

func runHelper(mode string) int {
	start := countStart()
	if limit, _ := strconv.Atoi(os.Getenv(helperFailStartsEnv)); start > 0 && start <= limit {
		fmt.Fprintf(os.Stderr, "refusing start %d of the first %d\n", start, limit)
		return 1
	}
	if from, _ := strconv.Atoi(os.Getenv(helperMuteFromEnv)); from > 0 && start >= from {
		procgrouptest.Hold()
	}
	if script, err := base64.StdEncoding.DecodeString(os.Getenv(helperStderrEnv)); err == nil && len(script) > 0 {
		for line := range strings.SplitSeq(string(script), "\n") {
			fmt.Fprintln(os.Stderr, line)
		}
	}
	if names := os.Getenv(helperEchoEnv); names != "" {
		for k := range strings.SplitSeq(names, ",") {
			fmt.Fprintf(os.Stderr, "ENV %s=%s\n", k, os.Getenv(k))
		}
	}
	if code := os.Getenv(helperExitEnv); code != "" {
		n, _ := strconv.Atoi(code)
		return n
	}

	switch mode {
	case "mute":
		// Connected, holding both pipes open, saying nothing for ever. This
		// is the failure the startup deadline exists for: nothing raises.
		procgrouptest.Hold()
	case "ignore-term":
		// A server that ignores the polite signal but still exits when its
		// stdin closes: the ordinary well-behaved case, kept as a control.
		signal.Ignore(syscall.SIGTERM)
		serve()
	case "stubborn":
		// The expensive case: it neither exits on stdin EOF nor honours
		// SIGTERM, so the transport walks its whole shutdown ladder and only
		// SIGKILL ends it. This is what makes a SEQUENTIAL shutdown strand
		// every server behind the first one.
		signal.Ignore(syscall.SIGTERM)
		serve()
		procgrouptest.Hold()
	case "grandchild":
		// Announce the pid on the INHERITED stderr, then hold it open for
		// ever. This is the descendant that keeps the pipe from reaching EOF
		// after its parent is gone.
		fmt.Fprintf(os.Stderr, "GRANDCHILD %d\n", os.Getpid())
		procgrouptest.Hold()
	case "spawn-grandchild":
		// A stand-in for `uvx`/`npx`: fork something that inherits stderr and
		// outlives us, then serve normally.
		grandchild := exec.Command(os.Args[0])
		grandchild.Env = append(os.Environ(),
			helperModeEnv+"=grandchild",
			helperStderrEnv+"=",
			helperEchoEnv+"=",
			helperExitEnv+"=")
		grandchild.Stderr = os.Stderr
		if err := grandchild.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "grandchild failed:", err)
		}
		serve()
	case "launcher":
		// A package runner whose real server is a child that INHERITS ITS
		// STDOUT and outlives it: when the runner exits, the pipe the engine
		// reads never reaches EOF, so only the runner's own exit says the
		// server is gone.
		grandchild := exec.Command(os.Args[0])
		grandchild.Env = append(os.Environ(),
			helperModeEnv+"=grandchild",
			helperStartsEnv+"=",
			helperStderrEnv+"=",
			helperEchoEnv+"=",
			helperExitEnv+"=")
		grandchild.Stdout = os.Stdout
		grandchild.Stderr = os.Stderr
		if err := grandchild.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "grandchild failed:", err)
		}
		serve()
	case "spawn-grandchild-mute":
		// The same runner, on the one path where a leftover tree is most
		// likely: the server never completes the MCP handshake, so the
		// startup deadline is what ends the connect and the reap runs from
		// the FAILURE path rather than from an orderly stop.
		grandchild := exec.Command(os.Args[0])
		grandchild.Env = append(os.Environ(),
			helperModeEnv+"=grandchild",
			helperStderrEnv+"=",
			helperEchoEnv+"=",
			helperExitEnv+"=")
		grandchild.Stderr = os.Stderr
		if err := grandchild.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "grandchild failed:", err)
		}
		procgrouptest.Hold()
	default:
		serve()
	}
	return 0
}

type rpcRequest struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// countStart appends this process's start to helperStartsEnv's file and
// returns its number, counting from one — or zero when no file is named.
func countStart() int {
	path := os.Getenv(helperStartsEnv)
	if path == "" {
		return 0
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "start counter:", err)
		return 0
	}
	_, _ = fmt.Fprintln(f, os.Getpid())
	_ = f.Close()
	return startsIn(path)
}

// startsIn is how many helper processes have started against a counter file.
func startsIn(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	return strings.Count(string(data), "\n")
}

// serve is a newline-delimited JSON-RPC MCP server, hand-rolled so a test can
// put any wire shape on the pipe.
func serve() {
	in := bufio.NewReaderSize(os.Stdin, 1<<20)
	out := os.Stdout
	page := 0
	exitAfter, _ := strconv.Atoi(os.Getenv(helperExitAfterEnv))
	hangupAfter, _ := strconv.Atoi(os.Getenv(helperHangupAfterEnv))
	calls := 0
	for {
		line, err := in.ReadString('\n')
		if line != "" {
			if handleRPC(out, strings.TrimSpace(line), &page) {
				calls++
				if exitAfter > 0 && calls >= exitAfter {
					// AFTER the answer is written: the engine must read
					// the last reply of a server that exits on the spot.
					os.Exit(helperCrashCode)
				}
				if hangupAfter > 0 && calls >= hangupAfter {
					// Alive, and saying nothing more: whatever arrives
					// from here is read and never answered, until the
					// engine closes stdin.
					_ = out.Close()
				}
			}
		}
		if err != nil {
			return
		}
	}
}

// handleRPC answers one request, reporting whether it was a tools/call.
func handleRPC(out *os.File, line string, page *int) bool {
	if line == "" {
		return false
	}
	var req rpcRequest
	if err := json.Unmarshal([]byte(line), &req); err != nil {
		return false
	}
	if len(req.ID) == 0 {
		return false // a notification: no reply
	}
	switch req.Method {
	case "server/discover":
		// Refuse the modern stateless probe so the client falls back to the
		// legacy initialize handshake, which is what most servers in the wild
		// still do.
		writeError(out, req.ID, -32601, "server/discover not supported")
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &params)
		// Echo the client's version: whatever it asked for is by definition
		// one it supports.
		writeResult(out, req.ID, fmt.Sprintf(
			`{"protocolVersion":%q,"capabilities":{"tools":{"listChanged":false}},`+
				`"serverInfo":{"name":"crewlet-test-helper","version":"0.0.1"}}`,
			params.ProtocolVersion))
	case "ping":
		writeResult(out, req.ID, `{}`)
	case "tools/list":
		result := listToolsResult(req.Params, page)
		if result == "" {
			return false // answer nothing, for ever
		}
		if lists := os.Getenv(helperListsEnv); lists != "" {
			appendLine(lists)
		}
		writeResult(out, req.ID, result)
	case "tools/call":
		if os.Getenv(helperCallGateEnv) != "" {
			go callResult(out, req.ID, req.Params)
			return true
		}
		callResult(out, req.ID, req.Params)
		if os.Getenv(helperNotifyEnv) != "" {
			fmt.Fprintln(out, `{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`)
		}
		return true
	default:
		writeError(out, req.ID, -32601, "method not found: "+req.Method)
	}
	return false
}

// listedTools is the helperToolsEnv payload as this start serves it.
func listedTools() string {
	return strings.ReplaceAll(os.Getenv(helperToolsEnv), startToken,
		strconv.Itoa(startsIn(os.Getenv(helperStartsEnv))))
}

// appendLine appends one line to the file at path.
func appendLine(path string) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "append:", err)
		return
	}
	_, _ = f.WriteString("x\n")
	_ = f.Close()
}

func listToolsResult(params json.RawMessage, page *int) string {
	tools := listedTools()
	if path := os.Getenv(helperToolsFileEnv); path != "" {
		if raw, err := os.ReadFile(path); err == nil {
			tools = string(raw)
		}
	}
	if tools == "" {
		tools = toolsJSON([3]string{"search", "Search for items", ""})
	}
	var p struct {
		Cursor string `json:"cursor"`
	}
	_ = json.Unmarshal(params, &p)
	*page++

	if count, ok := strings.CutPrefix(os.Getenv(helperPagesEnv), "many-"); ok {
		return manyTools(count, p.Cursor)
	}
	switch os.Getenv(helperPagesEnv) {
	case "two":
		if p.Cursor == "" {
			return fmt.Sprintf(`{"tools":%s,"nextCursor":"page-2"}`,
				toolsJSON([3]string{"alpha", "First", ""}))
		}
		return fmt.Sprintf(`{"tools":%s}`, toolsJSON([3]string{"beta", "Second", ""}))
	case "empty-cursor":
		// Out of spec (nextCursor should be omitted) but unambiguous: some
		// serializers emit "" for "no more pages".
		return fmt.Sprintf(`{"tools":%s,"nextCursor":""}`, tools)
	case "hang":
		// Connected, then silent on discovery. The same outage as a server
		// that never connects, arriving after connect has returned.
		return ""
	case "repeat":
		return fmt.Sprintf(`{"tools":%s,"nextCursor":"the-same-cursor"}`, tools)
	case "endless":
		return fmt.Sprintf(`{"tools":%s,"nextCursor":"page-%d"}`,
			toolsJSON([3]string{fmt.Sprintf("t%d", *page), "generated", ""}), *page)
	default:
		if ttl := os.Getenv(helperTTLEnv); ttl != "" {
			return fmt.Sprintf(`{"tools":%s,"ttlMs":%s}`, tools, ttl)
		}
		return fmt.Sprintf(`{"tools":%s}`, tools)
	}
}

// helperManyPage is how many tools a page of "many-N" lists.
const helperManyPage = 500

// manyTools is the page of "many-N" after cursor: the next helperManyPage of
// N tools, each read-only.
func manyTools(count, cursor string) string {
	total, _ := strconv.Atoi(count)
	from, _ := strconv.Atoi(cursor)
	to := min(from+helperManyPage, total)
	page := make([][3]string, 0, to-from)
	for i := from; i < to; i++ {
		page = append(page, [3]string{fmt.Sprintf("tool_%04d", i+1), "Read item " + strconv.Itoa(i+1),
			`{"readOnlyHint":true}`})
	}
	if to < total {
		return fmt.Sprintf(`{"tools":%s,"nextCursor":"%d"}`, toolsJSON(page...), to)
	}
	return fmt.Sprintf(`{"tools":%s}`, toolsJSON(page...))
}

func callResult(out *os.File, id json.RawMessage, params json.RawMessage) {
	var p struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	_ = json.Unmarshal(params, &p)
	if seen := os.Getenv(helperCallSeenEnv); seen != "" {
		if err := os.WriteFile(seen, nil, 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "call seen:", err)
		}
	}

	if gate := os.Getenv(helperCallGateEnv); gate != "" {
		//fixedwait:measure a poll's own deadline, which only ends a gate nobody opens
		for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); {
			if _, err := os.Stat(gate); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond) //fixedwait:liveness
		}
	}

	switch os.Getenv(helperCallEnv) {
	case "die":
		// Dies with the call in flight, answering nothing: the call was
		// delivered, and whether it did anything nobody can say.
		os.Exit(helperCrashCode)
	case "hang":
		// Answer nothing, for ever. The per-call deadline is the only thing
		// between this and a wedged phase.
		return
	case "error":
		writeResult(out, id,
			`{"content":[{"type":"text","text":"permission denied"}],"isError":true}`)
	case "empty":
		writeResult(out, id, `{"content":[]}`)
	case "blocks":
		writeResult(out, id, `{"content":[`+
			`{"type":"text","text":"lead"},`+
			`{"type":"resource","resource":{"uri":"file:///app/main.py",`+
			`"mimeType":"text/x-python","text":"print('hello')\n"}},`+
			`{"type":"resource","resource":{"uri":"file:///app/logo.png",`+
			`"mimeType":"image/png","blob":"QUJD"}},`+
			`{"type":"resource_link","uri":"https://example/file.txt",`+
			`"name":"file.txt","mimeType":"text/plain"},`+
			`{"type":"image","mimeType":"image/png","data":"YWJj"},`+
			`{"type":"audio","mimeType":"audio/wav","data":"YWJj"}]}`)
	default:
		// A real server refuses a tool it does not have, and it refuses it as
		// an MCP tool error rather than a protocol error — so the model can
		// see it and self-correct.
		if !strings.Contains(listedTools()+`"search"`, `"`+p.Name+`"`) {
			writeResult(out, id, fmt.Sprintf(
				`{"content":[{"type":"text","text":%q}],"isError":true}`,
				"no such tool: "+p.Name))
			return
		}
		args, _ := json.Marshal(p.Arguments)
		writeResult(out, id, fmt.Sprintf(
			`{"content":[{"type":"text","text":%q}]}`,
			fmt.Sprintf("Result of %s %s", p.Name, args)))
	}
}

func writeResult(out *os.File, id json.RawMessage, result string) {
	fmt.Fprintf(out, `{"jsonrpc":"2.0","id":%s,"result":%s}`+"\n", id, result)
}

func writeError(out *os.File, id json.RawMessage, code int, message string) {
	fmt.Fprintf(out, `{"jsonrpc":"2.0","id":%s,"error":{"code":%d,"message":%q}}`+"\n",
		id, code, message)
}
