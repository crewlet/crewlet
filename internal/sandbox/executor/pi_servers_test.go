package executor_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// piStartsServers has [piSettingsStandIn] start each server it is given a command of
// before its first turn, as pi does, with none of its own variables, and ask it for
// its tools where it has answered the handshake.
var piStartsServers = strings.NewReplacer(
	`import { readFileSync } from "node:fs"`, `import { readFileSync } from "node:fs"
import { spawn } from "node:child_process"
const starting = []
const start = (c) => new Promise((over) => {
  const server = spawn(c.command, c.args, { env: {}, stdio: ["pipe", "pipe", "ignore"] })
  const say = (m) => server.stdin.write(JSON.stringify({ jsonrpc: "2.0", ...m }) + "\n")
  server.on("error", over)
  server.on("close", over)
  server.stdout.on("data", (text) => {
    const said = JSON.parse(String(text))
    if (said.id !== 1 || said.error) return server.stdin.end()
    say({ method: "notifications/initialized" })
    say({ id: 2, method: "tools/list", params: {} })
  })
  say({ id: 1, method: "initialize", params: { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "pi", version: "1" } } })
})`,
	`registerMcpServer: (name) => {`, `registerMcpServer: (name, config) => { if (config.command) starting.push(start(config));`,
	`await fire("before_agent_start"`, `await Promise.all(starting)
await fire("before_agent_start"`)

// A SERVER A PI RUN REACHES THROUGH THE HELPER IS REACHED AS THE RUN WOULD REACH IT,
// by the proxy its environment names, and one that can't be is named on the run's
// error stream, once, in our words.
//
// Mutations, each red: leave the way to the network out of Pi's script; leave out
// what it says of its servers once pi has stopped.
func TestAPiRunsHelperReachesAServerAsTheRunWould(t *testing.T) {
	t.Parallel()
	node := prereqtest.OnPath(t, "node", "the Pi stand-in loads the run's extension under it",
		"install any current node, as ci.yml does (CONTRIBUTING.md, \"A skip is not a pass\")")
	var mu sync.Mutex
	var asked []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var said struct {
			ID     *int   `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&said) // no body: a GET, or the session's end
		mu.Lock()
		asked = append(asked, strings.TrimSpace(r.Method+" "+r.URL.String()+" "+said.Method))
		mu.Unlock()
		switch {
		case r.Method != http.MethodPost:
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		case said.ID == nil:
			w.WriteHeader(http.StatusAccepted)
			return
		}
		result := map[string]any{"tools": []any{}}
		if said.Method == "initialize" {
			result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
				"serverInfo": map[string]any{"name": "docs", "version": "1"}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": *said.ID, "result": result})
	}))
	t.Cleanup(proxy.Close)
	runner, box := standInBox(t, executor.NewPi(), nil)
	bin := executor.PathsFor(box).BinDir()
	writeBoxStandIn(t, box, bin+"/pi-standin.mjs", piStartsServers.Replace(piSettingsStandIn))
	writeBoxStandIn(t, box, bin+"/pi", "#!/bin/sh\nexec "+shellword.Quote(node)+" "+
		shellword.Quote(bin+"/pi-standin.mjs")+" \"$@\"\n")
	server := func(name, address string) sandbox.MCPServer {
		return sandbox.MCPServer{Name: name, Transport: sandbox.TransportHTTP, URL: address,
			CallTimeout: 10 * time.Minute, StartTimeout: time.Minute}
	}
	req := sandbox.RunRequest{Brief: "go", Env: map[string]string{"HTTP_PROXY": proxy.URL}, MCPServers: map[string]sandbox.MCPServer{
		"docs": server("docs", "http://docs.example.com/mcp"), "gone": server("gone", "http://127.0.0.1:1/mcp")}}
	if _, res := runToEnd(t, runner, box, req); !res.Success {
		t.Fatalf("the run failed: %s", res.Error)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(asked, "POST http://docs.example.com/mcp tools/list") {
		t.Errorf("the proxy the run's environment names was asked for %q, want the server's tools", asked)
	}
	const gone = "crewlet: the MCP server gone could not be reached, so the run went without its tools\n"
	if said := boxFile(t, box, executor.PathsFor(box).Err()); strings.Count(said, gone) != 1 || strings.Count(said, "crewlet: the MCP server ") != 1 {
		t.Errorf("the run's error stream does not name the one server it went without, once:\n%s", said)
	}
}
