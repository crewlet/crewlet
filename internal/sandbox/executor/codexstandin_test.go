package executor_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"golang.org/x/net/websocket"

	"github.com/crewlet/crewlet/internal/jobsupervisor"
	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/sandbox/kubetest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// The stand-in app-server: this test binary, run by a box's stand-in `codex
// app-server` with codexStandInSocket set, listens on that socket as Codex's
// does and answers the note helper's JSON-RPC over WebSocket, recording what
// it was sent in the case's record directory (codexStandInRecord). A process
// of its own, because the run's script waits for a socket its server made and
// stops that server with it.
//
// codexStandInHooks set, to the record directory, it is the app-server over stdio that the
// helper asks for Codex's hooks, whose first line codexStandInFirst holds ([listCodexStandInHooks]).
const (
	codexStandInSocket = "CREWLET_TEST_CODEX_SOCKET"
	codexStandInRecord = "CREWLET_TEST_CODEX_RECORD"
	codexStandInHooks  = "CREWLET_TEST_CODEX_HOOKS"
	codexStandInFirst  = "CREWLET_TEST_CODEX_FIRST"
)

// TestMain runs this test binary as what a case re-ran it as: a stand-in
// pod's reaper (kubetest), as internal/sandbox's suite does, or the stand-in
// app-server; else the suite, with the note helper built.
func TestMain(m *testing.M) {
	// A direct box's job runs under this binary as its supervisor.
	jobsupervisor.DispatchIfSupervisor()
	kubetest.RunReaper()
	if socket := os.Getenv(codexStandInSocket); socket != "" {
		os.Exit(serveCodexStandIn(socket, os.Getenv(codexStandInRecord)))
	}
	if record := os.Getenv(codexStandInHooks); record != "" {
		os.Exit(listCodexStandInHooks(record, os.Args[1:]))
	}
	// Every launch here writes the note helper, which a test binary finds
	// only where helperbuild names it (go doc ./internal/notehelper/helperbuild).
	os.Exit(helperbuild.WithHelpers(m.Run))
}

// codexStandInTurn is the turn the stand-in says is in flight.
const codexStandInTurn = "turn-standin"

// standInNote appends line to the record's file name.
func standInNote(record, name string, line []byte) {
	f, err := os.OpenFile(filepath.Join(record, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // the case's own file
	if err == nil {
		_, _ = f.Write(append(line, '\n'))
		_ = f.Close()
	}
}

// serveCodexStandIn serves socket until a SECOND SIGTERM, as Codex's
// app-server finishes the turn in flight on the first (measured on 0.171.0),
// then records `server` in record/order and ends with 0.
func serveCodexStandIn(socket, record string) int {
	// Codex refuses a socket in a directory another account may write (0.171.0).
	if parent, err := os.Stat(filepath.Dir(socket)); err == nil && parent.Mode().Perm()&0o022 != 0 {
		fmt.Fprintln(os.Stderr, "Error: socket parent must be owned by the user or root and prevent "+
			"other users from replacing socket entries")
		return 1
	}
	clients := &codexStandInClients{}
	if err := clients.tellWhatIsSaid(record); err != nil {
		fmt.Fprintln(os.Stderr, "stand-in app-server:", err)
		return 1
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		fmt.Fprintln(os.Stderr, "stand-in app-server:", err)
		return 1
	}
	stop := make(chan os.Signal, 2)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-stop
		<-stop
		standInNote(record, "order", []byte("server"))
		_ = ln.Close()
	}()
	server := &http.Server{ReadHeaderTimeout: time.Minute,
		Handler: websocket.Handler(func(ws *websocket.Conn) { answerCodexStandIn(ws, record, clients) })}
	_ = server.Serve(ln)
	return 0
}

// answerCodexStandIn answers one client, each method called recorded to record/methods: the threads
// record/threads holds ([standInThreads]), each listed and read; initialize; account/login/start
// ([standInSignIn]); thread/resume, recorded to record/resumes, refused in record/resume-refused's
// words; thread/items/list, a thread it reads nothing of where record/reads-nothing exists;
// thread/turns/list with a turn in flight, then as many token-usage updates as record/steps says (each
// a model response); turn/steer, recorded to record/steers; turn/interrupt, recorded to
// record/interrupted. Where record/server-dies exists, the first thread/backgroundTerminals/list ends
// the server, as a crash would. Where record/idle exists no turn is in flight, where record/final does
// the turn ended before the interrupt reached it: either way it is refused as of no turn, to
// record/interrupt-refused. record/shells-<id> is a thread's commands left running. A client that
// resumed a thread is told what happens on it ([codexStandInClients]).
func answerCodexStandIn(ws *websocket.Conn, record string, clients *codexStandInClients) {
	dec := json.NewDecoder(ws)
	thread := ""
	_, idleErr := os.Stat(filepath.Join(record, "idle"))
	_, finalErr := os.Stat(filepath.Join(record, "final"))
	idle, final := idleErr == nil, finalErr == nil
	for {
		var call struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if dec.Decode(&call) != nil {
			return
		}
		if len(call.ID) == 0 {
			continue
		}
		standInNote(record, "methods", []byte(call.Method))
		var result any = map[string]any{}
		var refusal map[string]any
		turns := []map[string]string{{"id": codexStandInTurn, "status": "inProgress"}}
		if idle {
			turns[0]["status"] = "completed"
		}
		switch call.Method {
		case "thread/resume":
			var p struct {
				ThreadID string `json:"threadId"`
			}
			_ = json.Unmarshal(call.Params, &p)
			thread = p.ThreadID
			standInNote(record, "resumes", call.Params)
			result = map[string]any{"thread": map[string]any{"turns": turns}}
			if why, err := os.ReadFile(filepath.Join(record, "resume-refused")); err == nil { //nolint:gosec // the case's own file
				refusal = map[string]any{"code": -32600, "message": string(why)}
			}
		case "modelProvider/list":
			result = map[string]any{"defaultProviderId": "openai", "data": []any{}}
		case "thread/items/list":
			if _, err := os.Stat(filepath.Join(record, "reads-nothing")); err == nil {
				result = map[string]any{"data": []any{}}
			}
		case "thread/turns/list":
			result = map[string]any{"data": turns}
		case "config/read":
			servers, file := standInServers()
			result = map[string]any{"config": map[string]any{"mcp_servers": servers,
				"cli_auth_credentials_store": standInStore(record)},
				"layers": []any{map[string]any{"name": map[string]string{"type": "user", "file": file},
					"config": map[string]any{"mcp_servers": servers}}}}
		case "account/login/start":
			result, refusal = standInSignIn(record, call.Params)
		case "mcpServerStatus/list":
			var p struct{ ServerName string }
			_ = json.Unmarshal(call.Params, &p)
			result = map[string]any{"data": slices.DeleteFunc(standInStatuses(record), func(s map[string]any) bool {
				return p.ServerName != "" && s["name"] != p.ServerName
			}), "nextCursor": nil}
		case "plugin/installed":
			result = map[string]any{"marketplaces": []any{}}
		case "thread/loaded/list":
			result = map[string]any{"data": slices.Collect(maps.Keys(standInThreads(record)))}
			standInNote(record, "listed", []byte("thread/loaded/list"))
		case "thread/read":
			var p struct {
				ThreadID string `json:"threadId"`
			}
			_ = json.Unmarshal(call.Params, &p)
			held, ok := standInThreads(record)[p.ThreadID]
			if !ok {
				refusal = map[string]any{"code": -32600, "message": "thread not loaded: " + p.ThreadID}
				break
			}
			status, preview, source := "idle", "task of "+p.ThreadID, any("vscode")
			if _, err := os.Stat(filepath.Join(record, "active-"+p.ThreadID)); err == nil {
				status = "active"
			}
			if held.agent != "" {
				preview, source = "", map[string]any{"subAgent": map[string]any{"thread_spawn": map[string]any{
					"parent_thread_id": held.parent, "depth": 1, "agent_path": held.agent, "agent_role": nil}}}
			}
			files, _ := filepath.Glob(filepath.Join(os.Getenv("CODEX_HOME"), "sessions", "*", "*", "*", "rollout-*-"+p.ThreadID+".jsonl"))
			result = map[string]any{"thread": map[string]any{"id": p.ThreadID, "preview": preview, "source": source,
				"parentThreadId": held.parent, "path": strings.Join(files, ""), "status": map[string]string{"type": status}}}
		case "thread/backgroundTerminals/list":
			if _, err := os.Stat(filepath.Join(record, "server-dies")); err == nil {
				os.Exit(1)
			}
			var p struct {
				ThreadID string `json:"threadId"`
			}
			_ = json.Unmarshal(call.Params, &p)
			raw, _ := os.ReadFile(filepath.Join(record, "shells-"+p.ThreadID)) //nolint:gosec // the case's own file
			data := []map[string]string{}
			for line := range strings.Lines(string(raw)) {
				item, command, _ := strings.Cut(strings.TrimSpace(line), " ")
				data = append(data, map[string]string{"itemId": item, "processId": "7", "command": command})
			}
			result = map[string]any{"data": data, "nextCursor": nil}
		case "turn/steer":
			result = map[string]string{"turnId": codexStandInTurn}
			standInNote(record, "steers", call.Params)
		case "turn/interrupt":
			if idle || final {
				standInNote(record, "interrupt-refused", call.Params)
				refusal = map[string]any{"code": -32600, "message": "no active turn to interrupt"}
				break
			}
			standInNote(record, "interrupted", call.Params)
		}
		reply := map[string]any{"jsonrpc": "2.0", "id": call.ID, "result": result}
		if refusal != nil {
			delete(reply, "result")
			reply["error"] = refusal
		}
		answer, _ := json.Marshal(reply)
		if _, err := ws.Write(answer); err != nil {
			return
		}
		if call.Method != "thread/turns/list" {
			continue
		}
		clients.join(ws)
		raw, _ := os.ReadFile(filepath.Join(record, "steps")) //nolint:gosec // the case's own file
		steps, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
		if steps == 0 || idle {
			continue
		}
		// THE TURN STARTED FIRST, as Codex notifies a subscribed client, so
		// the updates after it read in order are of the turn in flight.
		started, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "turn/started",
			"params": map[string]any{"threadId": thread, "turn": map[string]string{"id": codexStandInTurn}}})
		if _, err := ws.Write(started); err != nil {
			return
		}
		for i := 1; i <= steps; i++ {
			update, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "thread/tokenUsage/updated",
				"params": map[string]any{"threadId": thread, "turnId": codexStandInTurn,
					"tokenUsage": map[string]any{"total": map[string]int{"totalTokens": 100 * i}}}})
			if _, err := ws.Write(update); err != nil {
				return
			}
		}
	}
}

// standInStore is the credential store the stand-in app-server keeps its
// sign-in in: record/store's, as a machine's managed configuration sets one over
// the command line, else the one its own command line names, else Codex's
// default, a file.
func standInStore(record string) string {
	if raw, err := os.ReadFile(filepath.Join(record, "store")); err == nil { //nolint:gosec // the case's own file
		return string(raw)
	}
	argv, _ := os.ReadFile(filepath.Join(record, "server-argv")) //nolint:gosec // the case's own file
	for line := range strings.Lines(string(argv)) {
		if store, ok := strings.CutPrefix(strings.TrimSpace(line), "cli_auth_credentials_store="); ok {
			return strings.Trim(store, `"`)
		}
	}
	return "file"
}

// standInSignIn answers account/login/start, recorded to record/logins, in
// record/login-refused's words where it holds any; and, as Codex does (measured
// on 0.171.0 and 0.179.0), writes the key over CODEX_HOME's auth.json wherever
// its store is not its own memory.
func standInSignIn(record string, params json.RawMessage) (any, map[string]any) {
	standInNote(record, "logins", params)
	if why, err := os.ReadFile(filepath.Join(record, "login-refused")); err == nil { //nolint:gosec // the case's own file
		return nil, map[string]any{"code": -32600, "message": string(why)}
	}
	if standInStore(record) != "ephemeral" {
		_ = os.WriteFile(filepath.Join(os.Getenv("CODEX_HOME"), "auth.json"), params, 0o600) //nolint:gosec // the box's own file
	}
	return map[string]string{"type": "apiKey"}, nil
}

// standInThread is a thread the stand-in app-server holds: its parent, and the path a
// v2 sub-agent goes by among the run's agents; "" for none.
type standInThread struct{ parent, agent string }

// standInThreads is the threads the stand-in app-server holds, by id: record/threads'
// `<id> <parent> <path>` lines. A thread is active while record/active-<id> exists,
// else idle.
func standInThreads(record string) map[string]standInThread {
	raw, _ := os.ReadFile(filepath.Join(record, "threads")) //nolint:gosec // the case's own file
	threads := map[string]standInThread{}
	for line := range strings.Lines(string(raw)) {
		id, of, _ := strings.Cut(strings.TrimSpace(line), " ")
		parent, agent, _ := strings.Cut(of, " ")
		if id != "" {
			threads[id] = standInThread{parent: parent, agent: agent}
		}
	}
	return threads
}

// standInServers is the MCP servers the run's configuration in CODEX_HOME
// declares, each with its url or command, as config/read answers them, and
// that file, read as Codex reads it (TOML).
func standInServers() (map[string]map[string]string, string) {
	file := filepath.Join(os.Getenv("CODEX_HOME"), "config.toml")
	var config struct {
		Servers map[string]map[string]any `toml:"mcp_servers"`
	}
	_, _ = toml.DecodeFile(file, &config)
	servers := map[string]map[string]string{}
	for name, entry := range config.Servers {
		servers[name] = map[string]string{}
		for _, key := range []string{"url", "command"} {
			if v, ok := entry[key].(string); ok {
				servers[name][key] = v
			}
		}
	}
	return servers, file
}

// standInStatuses is mcpServerStatus/list's servers: each one the
// configuration declares, listing record/tools/<server>'s lines, else, for
// `crewlet`, the bridge's submit_work and ask_and_wait.
func standInStatuses(record string) []map[string]any {
	servers, _ := standInServers()
	var out []map[string]any
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		var listed []string
		raw, err := os.ReadFile(filepath.Join(record, "tools", url.PathEscape(name))) //nolint:gosec // the case's own file
		switch {
		case err == nil:
			listed = strings.Fields(string(raw))
		case name == "crewlet":
			listed = []string{"submit_work", "ask_and_wait"}
		}
		tools := map[string]any{}
		for _, tool := range listed {
			tools[tool] = map[string]any{"name": tool, "inputSchema": map[string]string{"type": "object"}}
		}
		out = append(out, map[string]any{"name": name, "tools": tools})
	}
	return out
}

// codexStandInClone is the stand-in `exec`'s clone during its turn: where
// record/clone-src names a directory it is copied to record/clone-dst, and
// the PostToolUse hook the server was declared runs twice, as Codex runs it
// after a tool call, its answers in record/nested-1 and nested-2; then the
// run's skills as the turn sees them are kept in record/skills, in place of
// those the server started on; the directory may be a link, so its entries are
// copied, never it.
const codexStandInClone = `  if [ -e "$rec/clone-src" ]; then
    cp -R "$(cat "$rec/clone-src")" "$(cat "$rec/clone-dst")"
    hc=$(sed -n 's/^hooks\.PostToolUse=.*command="\([^"]*\)".*/\1/p' "$rec/server-argv")
    for i in 1 2; do printf '%s\n' '{"hook_event_name":"PostToolUse","tool_name":"exec_command"}' | sh -c "$hc" > "$rec/nested-$i" 2> "$rec/nested-$i.err"; done
  fi
  rm -rf "$rec/skills"; cp -R "${CODEX_HOME:-$HOME/.codex}/skills/." "$rec/skills" 2> /dev/null || :`

// codexStandInThread is the thread the stand-in `codex exec` reports for a
// session it starts.
const codexStandInThread = "019a1f62-fbda-7aa2-af57-6c0abeb8e50b"

// codexStandIn is a box's stand-in `codex`: `--version` prints release; `features list` ends with 1 for settings
// that hold record/unreadable's text, else 0; `plugin` runs record/plugin; `app-server` over stdio (the guard) records argv, directory, home,
// environment and requests (none under the box's own home) and prints record/config-read, else the run's layers,
// each of those names ending in `-trusted` where it is told to trust a directory; `--listen` records argv and runs
// this binary as the server; `exec` appends its argv to record/execs and its environment to record/env-every, the
// first records argv, stdin and environment, clones ([codexStandInClone]), answers `done` on its thread (or
// [codexStandInThread]), appends one turn's rollout (300 in, 200 cached, 40 out, a 258400 window, two plan windows;
// else record/turn-lines) and record/spawn's `thread|line` lines (SESSION the run's, `thread!|line` torn), waits
// for record/wait-steer's steer or record/final's refused interrupt; record/block works until interrupted (exit 1,
// turn_aborted), its server stops or SIGTERM, once (record/order), or stand-one's second. Its turns' hooks:
// [codexStandInHooked]. Later: [codexSubAgentBox].
func codexStandIn(t *testing.T, box sandbox.Sandbox, release, record string) {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatalf("the test binary: %v", err)
	}
	p := executor.PathsFor(box)
	rollout := strings.Join([]string{
		`{"timestamp":"2026-11-22T09:00:00.000Z","ordinal":90,"type":"turn_context","payload":{"turn_id":"t9","model":"gpt-test"}}`,
		`{"timestamp":"2026-11-22T09:00:01.000Z","ordinal":91,"type":"token_usage_record","payload":{"turn_id":"t9","response_id":"resp_1","usage":{"input_tokens":300,"cached_input_tokens":200,"cache_write_input_tokens":0,"output_tokens":40,"reasoning_output_tokens":4,"total_tokens":340},"turn_token_usage":{"input_tokens":300,"cached_input_tokens":200,"cache_write_input_tokens":0,"output_tokens":40,"reasoning_output_tokens":4,"total_tokens":340}}}`,
		`{"timestamp":"2026-11-22T09:00:02.000Z","ordinal":92,"type":"event_msg","payload":{"type":"token_count","info":{"model_context_window":258400},"rate_limits":{"limit_id":"codex","primary":{"used_percent":37.5,"window_minutes":300,"resets_at":1795287240},"secondary":{"used_percent":12,"window_minutes":10080,"resets_at":1795372440}}}}`,
	}, "\n")
	script := "#!/bin/sh\nif [ \"$1\" = app-server ]; then " + executor.CodexStandInFlags + "fi\n" + fmt.Sprintf(`rec=%[1]s; nh=%[17]s
joined() { [ -s "$rec/resumes" ]; }; gone() { ! kill -0 "$sp" 2> /dev/null; }; marked() { [ -e %[10]s ] || [ -e %[11]s ]; }
beaten() { [ -e "$rec/beat" ]; }; steered() { [ -s "$rec/steers" ]; }; refused() { [ -s "$rec/interrupt-refused" ]; }
await() { echo "$1" > "$rec/awaits"; until "$1" || [ ! -d "$rec" ]; do sleep 0.05; done; }
%[16]s
dies() { [ ! -e "$rec/await-guard" ] || await joined; sp=$(cat "$rec/server-pid"); kill -9 "$sp"; await gone; [ ! -e "$rec/await-guard" ] || await marked; }
if [ "$1" = app-server ] && [ "$2" != --listen ] && [ "$CODEX_HOME" = %[12]s ]; then
  IFS= read -r l; case "$l" in *crewlet-notehelper*) %[14]s="$rec" %[15]s="$l" exec %[5]s "$@";; esac
  i=1; while [ "$i" -lt 3 ] && IFS= read -r l; do i=$((i+1)); done
  printf '%%s\n' '{"id":2,"result":{"config":{},"layers":[{"name":{"type":"user","file":"/h/config.toml"},"config":{}}]}}'; exit 0
fi
if [ "$1" = app-server ] && [ "$2" != --listen ]; then
  as=; case "$*" in *trust_level*) as=-trusted;; esac
  printf '%%s\n' "$@" > "$rec/guard-argv$as"; pwd -P > "$rec/guard-cwd$as"; printf '%%s\n' "$CODEX_HOME" > "$rec/guard-home$as"; env > "$rec/guard-env$as"
  cp "$CODEX_HOME/config.toml" "$rec/guard-config.toml$as" 2> /dev/null
  i=0; while [ "$i" -lt 3 ] && IFS= read -r l; do printf '%%s\n' "$l" >> "$rec/guard-stdin$as"; i=$((i+1)); done
  if [ -e "$rec/config-read$as" ]; then cat "$rec/config-read$as"; else printf '%%s\n' '{"id":2,"result":{"config":{},"layers":[{"name":{"type":"sessionFlags"},"config":{}},{"name":{"type":"user","file":"/h/config.toml"},"config":{}}]}}'; fi; exit 0
fi
case "$1" in
--version) helped; echo 'codex-cli %[2]s'; exit 0;;
features) ! grep -q "$(cat "$rec/unreadable" 2> /dev/null || echo ^$rec)" "$CODEX_HOME/config.toml"; exit;;
plugin) printf '%%s\n' "$*" >> "$rec/plugins-asked"; . "$rec/plugin"; exit;;
app-server)
  printf '%%s\n' "$@" > "$rec/server-argv"; pwd > "$rec/server-cwd"
  cp "$CODEX_HOME/config.toml" "$rec/config.toml" 2> /dev/null; cp "$CODEX_HOME/AGENTS.md" "$rec/AGENTS.md" 2> /dev/null; cat .crewlet-run-*.md > "$rec/start.md" 2> /dev/null; rm -rf "$rec/skills"; cp -R "$CODEX_HOME/skills/." "$rec/skills" 2> /dev/null; stat -c %%a "$CODEX_HOME/config.toml" > "$rec/config-mode" 2> /dev/null
  for a; do case "$a" in unix://*) s=${a#unix://};; esac; done; echo "$$" > "$rec/server-pid"
  %[3]s="$s" %[4]s="$rec" exec %[5]s;;
exec)
  printf '%%s\n' "$*" >> "$rec/execs"; env >> "$rec/env-every"; cat > "$rec/stdin.in"
  if grep -q '^HOLDNOTE' "$rec/stdin.in"; then cat "$rec/stdin.in" >> "$rec/stdin-note"; rm "$rec/stdin.in"; printf '{"type":"thread.started","thread_id":"%%s"}\n{"type":"turn.started"}\n' "$6"; hooked "$6" resume
    [ ! -e "$rec/await-beat" ] || await beaten
    if [ -e "$rec/note-server-dies" ]; then dies; printf '%%s\n' '{"type":"turn.failed","error":{"message":"stream disconnected"}}'; exit 1; fi
    if [ -e "$rec/note-fails" ]; then printf '%%s\n' '{"type":"turn.failed","error":{"message":"stream disconnected"}}'; exit 1; fi
    f=$(find "$CODEX_HOME/sessions" -name "rollout-*-$6.jsonl" | head -n 1)
    [ -z "$f" ] || printf '%%s\n' '{"timestamp":"2026-11-22T09:00:06.000Z","ordinal":96,"type":"token_usage_record","payload":{"turn_id":"tn","response_id":"resp_n","usage":{"input_tokens":1,"output_tokens":1}}}' >> "$f"
    printf '%%s\n' '{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"after-note"}}' '{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}'; exit 0; fi
  if grep -q '^Your sub-agents have finished' "$rec/stdin.in"; then mv "$rec/stdin.in" "$rec/stdin-follow"; printf '{"type":"thread.started","thread_id":"%%s"}\n{"type":"turn.started"}\n' "$6"; hooked "$6" resume
    if [ -e "$rec/follow-server-dies" ]; then dies; printf '%%s\n' '{"type":"turn.failed","error":{"message":"stream disconnected"}}'; exit 1; fi
    if [ -e "$rec/follow-fails" ]; then printf '%%s\n' '{"type":"turn.failed","error":{"message":"stream disconnected"}}'; exit 1; fi
    if [ -e "$rec/follow-silent" ]; then
      if [ -e "$rec/followed" ]; then printf '%%s\n' '{"type":"turn.failed","error":{"message":"turned again"}}'; exit 1; fi
      : > "$rec/followed"; printf '%%s\n' '{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"after-subagents"}}' '{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}'; exit 0; fi
    [ -e "$rec/no-usage" ] || printf '%%s\n' '{"timestamp":"2026-11-22T09:00:05.000Z","ordinal":95,"type":"token_usage_record","payload":{"turn_id":"tf","response_id":"resp_f","usage":{"input_tokens":1,"output_tokens":1}}}' >> "$(find "$CODEX_HOME/sessions" -name "rollout-*-$6.jsonl" | head -n 1)"
    if [ -e "$rec/again" ]; then printf '%%s %%s\n' "$(cat "$rec/again")" "$6" >> "$rec/threads"; : > "$rec/active-$(cat "$rec/again")"; rm "$rec/again"; fi
    printf '%%s\n' '{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"after-subagents"}}' '{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}'; exit 0; fi
  printf '%%s\n' "$@" > "$rec/exec-argv"; pwd > "$rec/exec-cwd"; env > "$rec/env"; mv "$rec/stdin.in" "$rec/stdin"
  cp "$rec/resumes" "$rec/resumed-before-exec" 2> /dev/null || :; cp "$rec/methods" "$rec/methods-before-exec" 2> /dev/null || :
  [ ! -e "$rec/block-follow" ] || mkdir -p -- "$(cat "$rec/block-follow")"
%[9]s
  tid=%[6]s; [ "$5" != resume ] || tid=$6
  printf '{"type":"thread.started","thread_id":"%%s"}\n{"type":"turn.started"}\n' "$tid"; hooked "$tid" "$5"
  [ ! -e "$rec/wait-steer" ] || await steered
  [ ! -e "$rec/final" ] || await refused
  f=$(find "$CODEX_HOME/sessions" -name "rollout-*-$tid.jsonl" | head -n 1)
  [ -z "$f" ] || cp "$f" "$rec/rollout-resumed"
  [ -n "$f" ] || { mkdir -p "$CODEX_HOME/sessions/2026/11/22"; f="$CODEX_HOME/sessions/2026/11/22/rollout-2026-11-22T09-00-00-$tid.jsonl"; printf '%%s\n' %[8]s > "$f"; }
  [ ! -e "$rec/notify-first" ] || cat "$rec/notify-first" >> "$f"
  { cat <<'EOF'
%[7]s
EOF
  } | { if [ -e "$rec/turn-lines" ]; then cat "$rec/turn-lines"; elif [ -e "$rec/no-usage" ]; then grep -v token_usage_record; else cat; fi; } >> "$f"
  [ ! -e "$rec/notify-after" ] || cat "$rec/notify-after" >> "$f"
  [ ! -e "$rec/unfound" ] || rm "$f"
  [ ! -e "$rec/spawn" ] || mkdir -p "$CODEX_HOME/sessions/2026/11/22"
  # EACH OPENED WITH WHOSE IT IS, as Codex opens every rollout: its lines' session, the run's where none names one.
  [ ! -e "$rec/spawn" ] || sed "s/SESSION/$tid/" "$rec/spawn" | while IFS='|' read -r name body; do
    g="$CODEX_HOME/sessions/2026/11/22/rollout-2026-11-22T09-00-01-${name%%!}.jsonl"; of=$tid
    case "$body" in *'"session_id":"'*) of=${body#*'"session_id":"'}; of=${of%%%%\"*};; esac
    [ -e "$g" ] || printf %[13]s "$of" "${name%%!}" > "$g"
    case "$name" in *!) printf '%%s' "$body" >> "$g";; *) printf '%%s\n' "$body" >> "$g";; esac; done
  if [ -e "$rec/first-fails" ]; then printf '%%s\n' '{"type":"turn.failed","error":{"message":"refused"}}'; exit 1; fi
  if [ -e "$rec/block" ]; then stood=; [ -e "$rec/stand-one" ] || stood=1; trap 'if [ -z "$stood" ]; then stood=1; else trap "" TERM; echo exec >> "$rec/order"; exit 143; fi' TERM; : > "$rec/working"; until [ -s "$rec/interrupted" ] || grep -qx server "$rec/order" 2> /dev/null; do sleep 0.05; done; [ ! -s "$rec/interrupted" ] || printf '%%s\n' '{"timestamp":"2026-11-22T09:00:03.000Z","ordinal":93,"type":"event_msg","payload":{"type":"turn_aborted","turn_id":"t9","reason":"interrupted"}}' >> "$f"; exit 1; fi
  printf '%%s\n' '{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"done"}}' '{"type":"turn.completed","usage":{"input_tokens":9999,"cached_input_tokens":0,"output_tokens":9999}}'
  exit 0;;
esac
exit 2
`, shellword.Quote(record), release, codexStandInSocket, codexStandInRecord, shellword.Quote(bin), codexStandInThread, rollout,
		shellword.Quote(codexInstructionsLine("the stand-in's first launch")), codexStandInClone,
		shellword.Quote(p.CodexHelperLost()), shellword.Quote(p.CodexHelperEnded()), shellword.Quote(p.CodexHome()),
		shellword.Quote(executor.CodexMetaLine("%s", "%s")), codexStandInHooks, codexStandInFirst, codexStandInHooked,
		shellword.Quote(p.CodexNoteHelper()))
	writeBoxStandIn(t, box, p.BinDir()+"/codex", script)
}

// codexInstructionsLine is a rollout line as Codex 0.171.0 records a turn's
// standing instructions, text, beside its permissions (measured: the
// developer message a first turn's context opens with).
func codexInstructionsLine(text string) string {
	line, _ := json.Marshal(map[string]any{"timestamp": "2026-11-22T09:00:00.000Z", "ordinal": 2, "type": "response_item",
		"payload": map[string]any{"type": "message", "id": "msg_dev", "role": "developer",
			"content": []map[string]string{{"type": "input_text", "text": text},
				{"type": "input_text", "text": "<permissions instructions>\n[trimmed]\n</permissions instructions>"}},
			"internal_chat_message_metadata_passthrough": map[string]any{
				"content_item_kinds": []string{"generic.developer_instructions", "permissions.instructions"},
				"content_item_metadata": []any{
					map[string]any{"provenance": map[string]any{"type": "developer_instructions", "from_additional_requirements": false}},
					map[string]any{"provenance": map[string]any{"type": "harness", "hook": false}}}}}})
	return string(line)
}

// codexBox is a real `direct` box with the Codex runner installed, and the
// directory its stand-in records to.
func codexBox(t *testing.T, release string) (*executor.Runner, sandbox.Sandbox, string) {
	t.Helper()
	// A STATE DIRECTORY OF ITS OWN under the system's temp root, never the
	// test's, whose name runs the box's socket past the 107 bytes a unix
	// socket's path holds, which the runner rightly refuses.
	state, err := os.MkdirTemp("", "codex") //nolint:usetesting // t.TempDir is named for the test, past a socket path's bound
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(state) })
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: state})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// A teardown's context outlives the test's, which ends before cleanups run.
	t.Cleanup(func() { box.Close(context.WithoutCancel(t.Context())) })
	runner := executor.NewCodex()
	if err = runner.Install(t.Context(), box); err != nil {
		t.Fatalf("Install: %v", err)
	}
	record := t.TempDir()
	// The stand-in's waits have no bound of their own, so no slow machine decides
	// a case: a signal that never comes ends it at its run's, and this names it.
	t.Cleanup(func() {
		if raw, err := os.ReadFile(filepath.Join(record, "awaits")); t.Failed() && err == nil {
			t.Logf("the stand-in's last wait was until %s", strings.TrimSpace(string(raw)))
		}
	})
	codexStandIn(t, box, release, record)
	return runner, box, record
}

// seedCodexThread leaves thread in box as an earlier run on 0.171.0 did: rollout as
// its file, and the run's record, which names the release that wrote it.
func seedCodexThread(t *testing.T, box sandbox.Sandbox, thread, rollout string) {
	t.Helper()
	p := executor.PathsFor(box)
	for file, body := range map[string]string{
		p.CodexSessions() + "/2026/11/21/rollout-2026-11-21T09-00-00-" + thread + ".jsonl": rollout,
		p.SessionRecord(): "id " + thread + "\ncontinued no\nwhy \nrelease codex-cli 0.171.0\n",
	} {
		if err := box.WriteFile(t.Context(), file, []byte(body)); err != nil {
			t.Fatalf("seed the session: %v", err)
		}
	}
}
