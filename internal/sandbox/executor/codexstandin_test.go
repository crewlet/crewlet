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
	"os/exec"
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
	"github.com/crewlet/crewlet/internal/prereqtest"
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
const (
	codexStandInSocket = "CREWLET_TEST_CODEX_SOCKET"
	codexStandInRecord = "CREWLET_TEST_CODEX_RECORD"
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
	// Every launch here writes the note helper, which a test binary finds
	// only where helperbuild names it (go doc ./internal/notehelper/helperbuild).
	os.Exit(helperbuild.WithHelpers(m.Run))
}

// codexStandInTurn is the turn the stand-in says is in flight.
const codexStandInTurn = "turn-standin"

// standInDatabases is where the stand-in says its databases are: record/sqlite
// where a case made any, else nowhere of its own.
func standInDatabases(record string) any {
	if dir := filepath.Join(record, "sqlite"); isDir(dir) {
		return dir
	}
	return nil
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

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
		Handler: websocket.Handler(func(ws *websocket.Conn) { answerCodexStandIn(ws, record) })}
	_ = server.Serve(ln)
	return 0
}

// answerCodexStandIn answers one client, each method called recorded to
// record/methods: record/threads' threads ([standInThreads]), each listed and read;
// initialize; experimentalFeature/list, its memory on where record/memory stands (its jobs in record/sqlite),
// whose files its exec adds to it; account/login/start ([standInSignIn]);
// thread/resume, recorded to record/resumes, refused in record/resume-refused's words;
// thread/turns/list with a turn in flight, then as many token-usage updates as
// record/steps says (each a model response); turn/steer, recorded to record/steers;
// turn/interrupt, recorded to record/interrupted. Where record/server-dies exists,
// the first thread/backgroundTerminals/list ends the server, as a crash would.
// Where record/idle exists no turn is in flight, where record/final does it ended
// before the interrupt came: that is refused as Codex does, to record/interrupt-refused.
// A thread's commands left running are record/shells-<id>'s `<item> <command>` lines.
func answerCodexStandIn(ws *websocket.Conn, record string) {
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
		case "thread/turns/list":
			result = map[string]any{"data": turns}
		case "config/read":
			servers, file := standInServers()
			result = map[string]any{"config": map[string]any{"mcp_servers": servers,
				"cli_auth_credentials_store": standInStore(record), "sqlite_home": standInDatabases(record)},
				"layers": []any{map[string]any{"name": map[string]string{"type": "user", "file": file},
					"config": map[string]any{"mcp_servers": servers}}}}
		case "experimentalFeature/list":
			_, err := os.Stat(filepath.Join(record, "memory"))
			result = map[string]any{"data": []any{map[string]any{"name": "memories", "enabled": err == nil}}}
		case "account/login/start":
			result, refusal = standInSignIn(record, call.Params)
		case "mcpServerStatus/list":
			result = map[string]any{"data": standInStatuses(record), "nextCursor": nil}
		case "thread/loaded/list":
			result = map[string]any{"data": slices.Collect(maps.Keys(standInThreads(record)))}
			standInNote(record, "listed", []byte("thread/loaded/list"))
		case "thread/read":
			var p struct {
				ThreadID string `json:"threadId"`
			}
			_ = json.Unmarshal(call.Params, &p)
			status := "idle"
			if _, err := os.Stat(filepath.Join(record, "active-"+p.ThreadID)); err == nil {
				status = "active"
			}
			result = map[string]any{"thread": map[string]any{"id": p.ThreadID, "preview": "task of " + p.ThreadID,
				"parentThreadId": standInThreads(record)[p.ThreadID], "status": map[string]string{"type": status}}}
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

// standInThreads is the threads the stand-in app-server holds, by id, each
// with its parent ("" for none): record/threads' `<id> <parent>` lines. A
// thread is active while record/active-<id> exists, else idle.
func standInThreads(record string) map[string]string {
	raw, _ := os.ReadFile(filepath.Join(record, "threads")) //nolint:gosec // the case's own file
	threads := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if id, parent, _ := strings.Cut(line, " "); id != "" {
			threads[id] = parent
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
// run's skills as the turn sees them are kept in record/skills.
const codexStandInClone = `  if [ -e "$rec/clone-src" ]; then
    cp -R "$(cat "$rec/clone-src")" "$(cat "$rec/clone-dst")"
    hc=$(sed -n 's/^hooks\.PostToolUse=.*command="\([^"]*\)".*/\1/p' "$rec/server-argv")
    for i in 1 2; do printf '%s\n' '{"hook_event_name":"PostToolUse","tool_name":"exec_command"}' | sh -c "$hc" > "$rec/nested-$i" 2> "$rec/nested-$i.err"; done
  fi
  cp -R "${CODEX_HOME:-$HOME/.codex}/skills" "$rec/skills" 2> /dev/null || :`

// codexRepliesAwk prints the line Codex's server logs of each reply a rollout
// records (the form measured on 0.171.0), but for one of a session other than s, "" for any.
const codexRepliesAwk = `function num(k, u) { return match(u, "\"" k "\":[0-9]+") ? substr(u, RSTART + length(k) + 3, RLENGTH - length(k) - 3) : 0 }
function id(k) { return match($0, "\"" k "\":\"[^\"]*\"") ? substr($0, RSTART + length(k) + 4, RLENGTH - length(k) - 5) : "" }
/"type":"token_usage_record"/ && id("response_id") != "" && (at = index($0, "\"usage\":{")) && (s == "" || id("session_id") == "" || id("session_id") == s) {
  u = substr($0, at); u = substr(u, 1, index(u, "}"))
  printf "{\"timestamp\":\"2026-12-22T07:27:33.257035Z\",\"level\":\"INFO\",\"fields\":{\"event.name\":\"codex.sse_event\",\"event.kind\":\"response.completed\",\"input_token_count\":\"%d\",\"output_token_count\":\"%d\",\"cached_token_count\":%d,\"cache_write_token_count\":%d,\"conversation.id\":\"%s\",\"model\":\"gpt-test\",\"slug\":\"gpt-test\"},\"target\":\"codex_otel.trace_safe\"}\n", num("input_tokens", u), num("output_tokens", u), num("cached_input_tokens", u), num("cache_write_input_tokens", u), id("thread_id")
}`

// codexRepliesLogged is what Codex's server logs of the replies rollout records,
// for one recorded before a launch asked for that log.
func codexRepliesLogged(t *testing.T, rollout string) string {
	t.Helper()
	prereqtest.OnPath(t, "awk", "the server's lines are made from the rollout with awk", "install any POSIX awk")
	cmd := exec.CommandContext(t.Context(), "awk", codexRepliesAwk)
	cmd.Stdin = strings.NewReader(rollout)
	logged, err := cmd.Output()
	if err != nil || len(logged) == 0 {
		t.Fatalf("the rollout's replies came to %q (%v), want a line of each", logged, err)
	}
	return string(logged)
}

// codexStandInLogs is the stand-in's part of the server's log, which a run's
// memory is counted by: `marks`, as a server starts, passes over what the rollouts
// hold, and `logs` adds each reply they gained since, while the log stands.
const codexStandInLogs = `rollouts() { find "${CODEX_HOME:-$HOME/.codex}/sessions" -name 'rollout-*.jsonl' 2> /dev/null; }
marks() { rm -rf "$rec/logged"; mkdir "$rec/logged"; rollouts | while IFS= read -r f; do wc -l < "$f" > "$rec/logged/${f##*/}"; done; }
logs() { [ ! -e "$slog" ] || rollouts | while IFS= read -r f; do n=$(cat "$rec/logged/${f##*/}" 2> /dev/null || echo 0); wc -l < "$f" > "$rec/logged/${f##*/}"; tail -n "+$((n+1))" "$f" | awk -v s="$tid" '` + codexRepliesAwk + `' >> "$slog"; done; }`

// codexStandInThread is the thread the stand-in `codex exec` reports for a
// session it starts.
const codexStandInThread = "019a1f62-fbda-7aa2-af57-6c0abeb8e50b"

// codexStandIn is a box's stand-in `codex`: `--version` prints release;
// `app-server` over stdio (the guard) records argv, directory, home, environment and
// requests (none under the box's own home) and prints record/config-read, else the run's layers; `--listen`
// records argv and runs this binary as the server; `exec` appends its argv to
// record/execs and its environment to record/env-every, the first records argv,
// stdin and environment, clones ([codexStandInClone]), answers `done` on its
// thread (or [codexStandInThread]), appends one turn's rollout (300 in, 200
// cached, 40 out, a 258400 window, two plan windows; else record/turn-lines) and
// record/spawn's `thread|line` lines (SESSION the run's, `thread!|line` torn), waits
// for record/wait-steer's steer or record/final's refused interrupt; record/block
// works until interrupted (exit 1, turn_aborted), its server stops or SIGTERM,
// once (record/order), or stand-one's second. [codexStandInLogs]; [codexSubAgentBox].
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
	script := "#!/bin/sh\nif [ \"$1\" = app-server ]; then " + executor.CodexStandInFlags + "fi\n" + fmt.Sprintf(`rec=%[1]s slog=%[13]s tid=
%[14]s
dies() { [ ! -e "$rec/await-guard" ] || { i=0; until [ -s "$rec/resumes" ] || [ "$i" -ge 200 ]; do sleep 0.05; i=$((i+1)); done; [ -s "$rec/resumes" ] || : > "$rec/helper-unjoined"; }; sp=$(cat "$rec/server-pid"); kill -9 "$sp"; i=0; while kill -0 "$sp" 2> /dev/null && [ "$i" -lt 200 ]; do sleep 0.05; i=$((i+1)); done; ! kill -0 "$sp" 2> /dev/null || : > "$rec/server-outlived-kill"; [ ! -e "$rec/await-guard" ] || { i=0; until [ -e %[10]s ] || [ -e %[11]s ] || [ "$i" -ge 200 ]; do sleep 0.05; i=$((i+1)); done; [ -e %[10]s ] || [ -e %[11]s ] || : > "$rec/guard-unseen"; }; }
if [ "$1" = app-server ] && [ "$2" != --listen ] && [ "$CODEX_HOME" = %[12]s ]; then
  i=0; while [ "$i" -lt 3 ] && IFS= read -r l; do i=$((i+1)); done
  printf '%%s\n' '{"id":2,"result":{"config":{},"layers":[{"name":{"type":"user","file":"/h/config.toml"},"config":{}}]}}'; exit 0
fi
if [ "$1" = app-server ] && [ "$2" != --listen ]; then
  printf '%%s\n' "$@" > "$rec/guard-argv"; pwd -P > "$rec/guard-cwd"; printf '%%s\n' "$CODEX_HOME" > "$rec/guard-home"; env > "$rec/guard-env"
  cp "$CODEX_HOME/config.toml" "$rec/guard-config.toml" 2> /dev/null
  i=0; while [ "$i" -lt 3 ] && IFS= read -r l; do printf '%%s\n' "$l" >> "$rec/guard-stdin"; i=$((i+1)); done
  if [ -e "$rec/config-read" ]; then cat "$rec/config-read"; else printf '%%s\n' '{"id":2,"result":{"config":{},"layers":[{"name":{"type":"sessionFlags"},"config":{}},{"name":{"type":"user","file":"/h/config.toml"},"config":{}}]}}'; fi; exit 0
fi
case "$1" in
--version) echo 'codex-cli %[2]s'; exit 0;;
app-server)
  marks; printf '%%s\n' "$@" > "$rec/server-argv"; pwd > "$rec/server-cwd"
  cp "$CODEX_HOME/config.toml" "$rec/config.toml" 2> /dev/null; cp "$CODEX_HOME/AGENTS.md" "$rec/AGENTS.md" 2> /dev/null; stat -c %%a "$CODEX_HOME/config.toml" > "$rec/config-mode" 2> /dev/null
  for a; do case "$a" in unix://*) s=${a#unix://};; esac; done; echo "$$" > "$rec/server-pid"
  %[3]s="$s" %[4]s="$rec" exec %[5]s;;
exec)
  tid=%[6]s; [ "$5" != resume ] || tid=$6; trap logs EXIT
  printf '%%s\n' "$*" >> "$rec/execs"; env >> "$rec/env-every"; cat > "$rec/stdin.in"
  if grep -q '^HOLDNOTE' "$rec/stdin.in"; then cat "$rec/stdin.in" >> "$rec/stdin-note"; rm "$rec/stdin.in"; printf '{"type":"thread.started","thread_id":"%%s"}\n{"type":"turn.started"}\n' "$6"
    if [ -e "$rec/await-beat" ]; then i=0; until [ -e "$rec/beat" ] || [ "$i" -ge 200 ]; do sleep 0.05; i=$((i+1)); done; fi
    if [ -e "$rec/note-server-dies" ]; then dies; printf '%%s\n' '{"type":"turn.failed","error":{"message":"stream disconnected"}}'; exit 1; fi
    if [ -e "$rec/note-fails" ]; then printf '%%s\n' '{"type":"turn.failed","error":{"message":"stream disconnected"}}'; exit 1; fi
    f=$(find "$CODEX_HOME/sessions" -name "rollout-*-$6.jsonl" | head -n 1); [ ! -e "$rec/note-notifies" ] || cat "$rec/note-notifies" >> "$f"
    printf '%%s\n' '{"timestamp":"2026-11-22T09:00:06.000Z","ordinal":96,"type":"token_usage_record","payload":{"turn_id":"tn","response_id":"resp_n","usage":{"input_tokens":1,"output_tokens":1}}}' >> "$f"
    printf '%%s\n' '{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"after-note"}}' '{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}'; exit 0; fi
  if grep -q '^Your sub-agents have finished' "$rec/stdin.in"; then mv "$rec/stdin.in" "$rec/stdin-follow"; printf '{"type":"thread.started","thread_id":"%%s"}\n{"type":"turn.started"}\n' "$6"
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
  printf '{"type":"thread.started","thread_id":"%%s"}\n{"type":"turn.started"}\n' "$tid"
  if [ -e "$rec/wait-steer" ]; then i=0; until [ -s "$rec/steers" ] || [ "$i" -ge 200 ]; do sleep 0.05; i=$((i+1)); done; fi
  if [ -e "$rec/final" ]; then i=0; until [ -s "$rec/interrupt-refused" ] || [ "$i" -ge 400 ]; do sleep 0.05; i=$((i+1)); done; fi
  f=$(find "$CODEX_HOME/sessions" -name "rollout-*-$tid.jsonl" | head -n 1)
  [ -z "$f" ] || cp "$f" "$rec/rollout-resumed"
  [ -n "$f" ] || { mkdir -p "$CODEX_HOME/sessions/2026/11/22"; f="$CODEX_HOME/sessions/2026/11/22/rollout-2026-11-22T09-00-00-$tid.jsonl"; printf '%%s\n' %[8]s > "$f"; }
  [ ! -e "$rec/notify-first" ] || cat "$rec/notify-first" >> "$f"
  { cat <<'EOF'
%[7]s
EOF
  } | { if [ -e "$rec/turn-lines" ]; then cat "$rec/turn-lines"; elif [ -e "$rec/no-usage" ]; then grep -v token_usage_record; else cat; fi; } >> "$f"
  [ ! -e "$rec/notify-after" ] || cat "$rec/notify-after" >> "$f"
  [ ! -e "$rec/spawn" ] || mkdir -p "$CODEX_HOME/sessions/2026/11/22"
  [ ! -e "$rec/spawn" ] || sed "s/SESSION/$tid/" "$rec/spawn" | while IFS='|' read -r name body; do case "$name" in *!) printf '%%s' "$body" >> "$CODEX_HOME/sessions/2026/11/22/rollout-2026-11-22T09-00-01-${name%%!}.jsonl";; *) printf '%%s\n' "$body" >> "$CODEX_HOME/sessions/2026/11/22/rollout-2026-11-22T09-00-01-$name.jsonl";; esac; done
  [ ! -d "$rec/memory" ] || { mkdir -p "$CODEX_HOME/memories_v2" && cp -R "$rec/memory/." "$CODEX_HOME/memories_v2"; }
  logs
  if [ -e "$rec/first-fails" ]; then printf '%%s\n' '{"type":"turn.failed","error":{"message":"refused"}}'; exit 1; fi
  if [ -e "$rec/block" ]; then stood=; [ -e "$rec/stand-one" ] || stood=1; trap 'if [ -z "$stood" ]; then stood=1; else trap "" TERM; echo exec >> "$rec/order"; exit 143; fi' TERM; : > "$rec/working"; until [ -s "$rec/interrupted" ] || grep -qx server "$rec/order" 2> /dev/null; do sleep 0.05; done; [ ! -s "$rec/interrupted" ] || printf '%%s\n' '{"timestamp":"2026-11-22T09:00:03.000Z","ordinal":93,"type":"event_msg","payload":{"type":"turn_aborted","turn_id":"t9","reason":"interrupted"}}' >> "$f"; exit 1; fi
  printf '%%s\n' '{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"done"}}' '{"type":"turn.completed","usage":{"input_tokens":9999,"cached_input_tokens":0,"output_tokens":9999}}'
  exit 0;;
esac
exit 2
`, shellword.Quote(record), release, codexStandInSocket, codexStandInRecord, shellword.Quote(bin), codexStandInThread, rollout,
		shellword.Quote(codexInstructionsLine("the stand-in's first launch")), codexStandInClone,
		shellword.Quote(p.CodexHelperLost()), shellword.Quote(p.CodexHelperEnded()), shellword.Quote(p.CodexHome()),
		shellword.Quote(p.CodexServerLog()), codexStandInLogs)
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
	codexStandIn(t, box, release, record)
	return runner, box, record
}
