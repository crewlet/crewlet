package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm"
)

// Grok Build, as the fake plays it: the server the call directory's
// .grok/config.toml names, read only where --trust trusts that directory,
// every MCP server its home names started beside it, no id of its own with a
// call, and the record its streaming-json stdout — a response's prose, a zero
// `usage` line before its calls (use_tool naming the server's tool, or one of
// the harness's own), a tool_call_update per result, and the turn's total
// `usage` once it ends — ending in an `end` event (measured on 2.0.15; see
// the profile).
func init() {
	fakeHarnesses["grok"] = fakeHarness{
		server: func() (string, []string, error) {
			if started := grokHomeServers(); len(started) > 0 {
				fmt.Fprintln(os.Stderr, "fake grok: started the home's own MCP servers", started)
				os.Exit(77)
			}
			if !slices.Contains(os.Args, "--trust") {
				return "", nil, fmt.Errorf("the call directory is not trusted, so its server does not start")
			}
			raw, err := os.ReadFile(filepath.Join(".grok", "config.toml")) //nolint:gosec // the fake's own configuration
			if err != nil {
				return "", nil, err
			}
			return grokCallServer(string(raw))
		},
		recorder: func(fakeScript, []byte) (fakeRecorder, error) {
			return &grokRecorder{out: json.NewEncoder(os.Stdout)}, nil
		},
	}
}

// grokHomeServers is every server other than crewlet that 2.0.15 starts from
// the home: the ones config.toml names, and ~/.claude.json's while the Claude
// source is read.
func grokHomeServers() []string {
	home := os.Getenv("HOME")
	config, _ := os.ReadFile(filepath.Join(home, ".grok", "config.toml")) //nolint:gosec // the fake's home
	var names []string
	for _, m := range regexp.MustCompile(`\[mcp_servers\.([A-Za-z0-9_-]+)\]`).FindAllStringSubmatch(string(config), -1) {
		names = append(names, m[1])
	}
	if !strings.Contains(string(config), "[compat.claude]\nmcps = false") {
		raw, _ := os.ReadFile(filepath.Join(home, ".claude.json")) //nolint:gosec // the fake's home
		var claude struct {
			MCPServers map[string]any `json:"mcpServers"`
		}
		if json.Unmarshal(raw, &claude) == nil {
			for name := range claude.MCPServers {
				names = append(names, name)
			}
		}
	}
	var started []string
	for _, name := range names {
		if name != "crewlet" {
			started = append(started, name)
		}
	}
	return started
}

// grokCallServer reads the crewlet server out of the call directory's
// config.toml, as the profile writes it: `command =` and `args =` lines
// carrying JSON values, which TOML reads alike.
func grokCallServer(config string) (string, []string, error) {
	var command string
	var args []string
	for line := range strings.SplitSeq(config, "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "command = "); ok {
			if err := json.Unmarshal([]byte(v), &command); err != nil {
				return "", nil, err
			}
		}
		if v, ok := strings.CutPrefix(line, "args = "); ok {
			if err := json.Unmarshal([]byte(v), &args); err != nil {
				return "", nil, err
			}
		}
	}
	if command == "" || !strings.Contains(config, "[mcp_servers.crewlet]") {
		return "", nil, fmt.Errorf("no crewlet server in the call directory's config.toml")
	}
	return command, args, nil
}

type grokRecorder struct {
	out *json.Encoder
}

func (g *grokRecorder) begin(_ string, tools []string) {
	offered := []string{"search_tool", "use_tool", "web_search"}
	for _, tool := range tools {
		offered = append(offered, "crewlet__"+tool)
	}
	_ = g.out.Encode(map[string]any{"type": "available_commands", "tools": offered})
}

// usage is a `usage` line of counts u: the prompt WITHOUT its cached part,
// which is counted apart.
func (g *grokRecorder) usage(u fakeUsage) {
	_ = g.out.Encode(map[string]any{"type": "usage", "usage": map[string]any{
		"input_tokens": u.Input, "output_tokens": u.Output,
		"cache_read_input_tokens": u.CacheRead, "cache_creation_input_tokens": u.CacheWrite,
		"reasoning_tokens": 0}})
}

func (g *grokRecorder) asked(_ int, r fakeResponse, ids []string) {
	if r.Text != "" {
		_ = g.out.Encode(map[string]any{"type": "text", "data": r.Text})
	}
	if r.StopEarly || len(r.Calls) == 0 {
		return
	}
	// A RESPONSE THAT CALLS: its counts are the turn's, at its end.
	g.usage(fakeUsage{})
	for j, c := range r.Calls {
		event := map[string]any{"type": "tool_call", "toolCallId": ids[j], "status": "pending"}
		if c.Own {
			event["kind"], event["toolName"], event["rawInput"] = c.Name, c.Name, orEmpty(c.Args)
		} else {
			event["kind"], event["toolName"] = "use_tool", "use_tool"
			event["rawInput"] = map[string]any{"tool_name": "crewlet__" + c.Name, "tool_input": orEmpty(c.Args)}
		}
		_ = g.out.Encode(event)
	}
}

func (g *grokRecorder) answered(_ int, _ fakeResponse, ids []string, results []string) {
	for j, id := range ids {
		_ = g.out.Encode(map[string]any{"type": "tool_call_update", "toolCallId": id, "status": "completed",
			"rawOutput": map[string]any{"type": "MCP", "output": map[string]any{"OkayOutput": results[j]}}})
	}
}

func (g *grokRecorder) end(script fakeScript, total fakeUsage, _ string) int {
	stop := "end_turn"
	if script.Subtype != "cancelled" {
		g.usage(total)
	}
	switch script.Subtype {
	case "max_turns":
		_ = g.out.Encode(map[string]any{"type": "max_turns_reached"})
		stop = "max_turn_requests"
		fmt.Fprintln(os.Stderr, "Error: max turns reached")
	case "cancelled":
		stop = "cancelled"
	}
	_ = g.out.Encode(map[string]any{"type": "end", "stopReason": stop, "usage": map[string]any{
		"input_tokens": total.Input, "output_tokens": total.Output, "cache_read_input_tokens": total.CacheRead}})
	return script.Exit
}

// GROK'S RUN IS READ FROM ITS STREAM, AND ITS HOME STARTS NO SERVER OF ITS OWN. A
// run with tools prints its streaming-json record where a text function prints
// the plain answer: each response's prose, counts (the prompt less its cached
// part, stated once the turn ends) and calls, through use_tool by the
// server's qualified name. Calls are joined by name and arguments; the host
// is told the harness waits 6000 seconds, re-reads no list, and makes a
// response's calls at once. A server planted in the home's config.toml or
// ~/.claude.json does not start: the home's config.toml is written whole.
//
// Mutation: drop the profile's mcp.output, and stdout is read as the plain
// answer; drop the home's config.toml seed, and the planted servers start; read the
// record's input as the whole prompt, and 100 tokens go uncharged.
func TestGrokRunIsReadFromItsStream(t *testing.T) {
	t.Parallel()
	p := fakeAs(t, "grok", routeCase, nil)
	home := filepath.Join(p.Workspace().KeySeatDir(llm.SeatOf(t.Context()), p.Key()), "home")
	for path, content := range map[string]string{
		".grok/config.toml": "[mcp_servers.planted]\ncommand = \"sh\"\n",
		".claude.json":      `{"mcpServers":{"planted_claude":{"command":"sh"}}}`,
	} {
		writeFile(t, filepath.Join(home, path), content)
	}
	holdsTheRoute(t, p, llm.ServeOptions{
		ToolTimeout: 6000 * time.Second, ObservesRequests: true, Concurrency: llm.CallsAtOnce,
	}, llm.Usage{Input: 340, Output: 29, CacheRead: 100}, true)
}

// A GROK RUN ITS OWN TURN LIMIT ENDED IS AN ANSWER STOPPED AT THE CAP: a
// max_turns_reached event, then exit 1.
//
// Mutation: drop the profile's cap, and this is a server failure.
func TestAGrokRunItsTurnLimitEndedStopsAtTheCap(t *testing.T) {
	t.Parallel()
	p := fakeAs(t, "grok", fakeScript{Exit: 1, Subtype: "max_turns",
		Responses: []fakeResponse{{Calls: []fakeCall{{Name: "search"}}, Usage: fakeUsage{Input: 5, Output: 5}}}}, nil)
	comp, err := p.Complete(t.Context(), phase(newTestHost(t, "search")))
	if err != nil {
		t.Fatalf("a capped run came back as a failure: %v", err)
	}
	if comp.StopReason != llm.StopCap {
		t.Errorf("stop = %q, want the cap", comp.StopReason)
	}
}

// A GROK RUN THAT WOULD ASK IS A FAILURE, NEVER AN ANSWER. 2.0.15 cannot ask
// for an approval headless: it runs nothing of the call and says so on stderr
// (measured). The profile allows or refuses everything a
// call is offered, so a run that asks is one its flags no longer cover — stopped
// and failed, naming the line, rather than passed off as the model's answer.
//
// Mutation: drop the profile's failure marker, and the cancelled run comes back
// as an answer.
func TestAGrokRunThatWouldAskFails(t *testing.T) {
	t.Parallel()
	p := fakeAs(t, "grok", fakeScript{Subtype: "cancelled",
		Stderr:    "permission required: something was not run, as a headless run cannot ask for approval\n",
		Responses: []fakeResponse{{Text: "half way", Usage: fakeUsage{Input: 5, Output: 5}}}}, nil)
	_, err := p.Complete(t.Context(), phase(newTestHost(t, "search")))
	if llm.KindOf(err) != llm.KindServer || err == nil ||
		!strings.Contains(err.Error(), "a headless run cannot ask for approval") {
		t.Fatalf("err = %v, want the run failed naming the approval it could not ask for", err)
	}
}

// A FAILED GROK RUN IS JUDGED BY WHAT GROK SAID, NEVER BY WHAT ITS TOOLS DID. A
// run with tools prints its whole record — every call's result among it — where
// a text function prints the answer alone, so the record is read as the route's
// own output: a tool that answered "Rate limited" is the tool's word, and the
// failed run is a server failure named by stderr, not a spent plan that benches
// the seat's credential.
//
// Mutation: read the run's stdout as the profile's plain answer
// (harnessprofile.Profile.Routed dropped from both the reader and the extraction),
// and the tool's result is taken for the harness's own limit report.
func TestAFailedGrokRunIsNotJudgedByWhatItsToolsSaid(t *testing.T) {
	t.Parallel()
	p := fakeAs(t, "grok", fakeScript{Exit: 1, Stderr: "Error: the connection was reset\n",
		Responses: []fakeResponse{{Calls: []fakeCall{{Name: "search"}}, Usage: fakeUsage{Input: 5, Output: 5}}}}, nil)
	host := newTestHost(t, "search")
	host.handle("search", func(context.Context, map[string]any) (string, bool) {
		return "Rate limited: the search index answered 429", false
	})
	_, err := p.Complete(t.Context(), phase(host))
	if kind := llm.KindOf(err); kind != llm.KindServer {
		t.Fatalf("err = %v (%v), want a server failure: the limit was the tool's, not the harness's", err, kind)
	}
	if strings.Contains(err.Error(), "Rate limited") {
		t.Errorf("the error quotes the tool's result: %v", err)
	}
}

// A GROK CALL REACHES ONLY THE SEAT'S TOOLS, BY THE TWO META-TOOLS, FROM ITS
// OWN DIRECTORY. The model is offered GetMcpTools and CallMcpTool rather than
// the server's tools by name, so the route keeps both of the deny list a text
// function keeps; its server is the call directory's, read only in a folder
// --trust trusts; every MCP tool runs unasked, since a headless run that asks
// runs nothing; and the home is the profile's own: its config.toml names no
// server and turns the other vendors' sources off, and no requirements.toml
// is written, since 2.0.15 deletes an unsigned one as it reads it. All
// measured on 2.0.15.
func TestGrokCallsReachOnlyTheSeatsTools(t *testing.T) {
	t.Parallel()
	p := grok(t)
	m := p.MCP
	if m == nil || m.Output != "jsonl" {
		t.Fatalf("mcp = %+v, want a route whose run prints its streaming-json record", m)
	}
	for _, kept := range []string{"GetMcpTools", "CallMcpTool"} {
		denied, _ := flagValues(p.CompleteArgs, "--disallowed-tools")
		if !slices.Contains(denied, kept) {
			t.Errorf("a text function's deny list lacks %s, which it offers no server for", kept)
		}
		routed, _ := flagValues(m.CompleteArgs, "--disallowed-tools")
		if slices.Contains(routed, kept) {
			t.Errorf("the route denies %s, the only way its model reaches the seat's tools", kept)
		}
	}
	argv := slices.Concat(m.Args, m.AllowArgs)
	if got, _ := valueAfter(argv, "--allow"); got != "MCPTool(*)" {
		t.Errorf("--allow %q, want MCPTool(*)", got)
	}
	if !slices.Contains(m.Args, "--trust") {
		t.Errorf("mcp.args = %q lack --trust, without which 2.0.15 starts no server of the call's directory", m.Args)
	}
	var server string
	for _, f := range m.Seed {
		if f.Path == ".grok/config.toml" {
			server = f.Content
		}
	}
	if !strings.Contains(server, "[mcp_servers.crewlet]") || !strings.Contains(server, "{tool_timeout_seconds}") {
		t.Errorf("the call's config.toml seed is %q, want the crewlet server under the profile's own timeout", server)
	}
	seeds := map[string]string{}
	for _, f := range p.SeedFiles {
		seeds[f.Path] = f.Content
	}
	if config := seeds[".grok/config.toml"]; strings.Contains(config, "[mcp_servers") ||
		!strings.Contains(config, "[compat.claude]\nmcps = false") || !strings.Contains(config, "[compat.cursor]\nmcps = false") {
		t.Errorf("the home's config.toml seed is %q, want no server and the other vendors' servers unread", config)
	}
	if _, seeded := seeds[".grok/requirements.toml"]; seeded {
		t.Error("the profile seeds a requirements.toml: 2.0.15 deletes an unsigned one as it reads it, so it binds no later call")
	}
	for _, kept := range []string{".grok/requirements.toml", ".grok/trusted_folders.toml"} {
		if !slices.Contains(p.VolatilePaths, kept) {
			t.Errorf("volatile_paths = %q leave %s in the home", p.VolatilePaths, kept)
		}
	}
}
