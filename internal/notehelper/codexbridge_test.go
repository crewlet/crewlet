package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/net/websocket"
)

// CODEX'S NAMES, as rust-v0.171.0's tools.rs makes them and 0.171.0 was
// measured handing them to its model: each character outside [A-Za-z0-9_] is
// `_`, and the mcp__ prefix goes on unless the cleaned name opens with it, so
// `mcp::crewlet` and `mcp__crewlet` name the namespace `crewlet` does.
//
// Mutation: keep `:` or drop the prefix's exception, and this goes red.
func TestTheBridgeCheckNamesANamespaceAsCodexDoes(t *testing.T) {
	t.Parallel()
	for server, want := range map[string]string{
		"crewlet": "mcp__crewlet", "mcp::crewlet": "mcp__crewlet", "mcp__crewlet": "mcp__crewlet",
		"mcp//crewlet": "mcp__crewlet", "mcp.-crewlet": "mcp__crewlet", "crewle": "mcp__crewle",
		"crewlet-x": "mcp__crewlet_x", "mcp_crewlet": "mcp__mcp_crewlet", "é": "mcp___", "": "mcp___",
	} {
		if got := codexNamespace(server); got != want {
			t.Errorf("server %q: namespace %q, want %q", server, got, want)
		}
	}
}

// bridgeAt is the bridge's address in the check's cases.
const bridgeAt = "http://127.0.0.1:9100/mcp/token"

// bridgeCase is Codex as config/read and mcpServerStatus/list answer for a
// run whose bridge `crewlet`, at bridgeAt from the run's own layer, lists
// submit_work and ask_and_wait, beside others (each from /etc/codex/config.toml
// listing tools, nil for a server whose listing failed).
func bridgeCase(others map[string][]string) (codexConfigRead, []codexServerStatus) {
	url := bridgeAt
	user := json.RawMessage(`{"type":"user","file":"/h/.codex/config.toml"}`)
	system := json.RawMessage(`{"type":"system","file":"/etc/codex/config.toml"}`)
	read := codexConfigRead{
		Config: codexLayerConfig{MCPServers: map[string]codexServerEntry{"crewlet": {URL: &url}}},
		Layers: []codexLayer{
			{Name: user, Config: codexLayerConfig{MCPServers: map[string]codexServerEntry{"crewlet": {URL: &url}}}},
			{Name: system, Config: codexLayerConfig{MCPServers: map[string]codexServerEntry{}}},
		},
	}
	listing := []codexServerStatus{{Name: "crewlet", Tools: map[string]json.RawMessage{
		"submit_work": json.RawMessage(`{}`), "ask_and_wait": json.RawMessage(`{}`)}}}
	for name, tools := range others {
		other := "http://127.0.0.1:9101/mcp"
		read.Config.MCPServers[name] = codexServerEntry{URL: &other}
		read.Layers[1].Config.MCPServers[name] = codexServerEntry{URL: &other}
		s := codexServerStatus{Name: name, Tools: map[string]json.RawMessage{}}
		if tools == nil {
			failed := "connection refused"
			s.ToolsError = &failed
		}
		for _, tool := range tools {
			s.Tools[tool] = json.RawMessage(`{}`)
		}
		listing = append(listing, s)
	}
	return read, listing
}

// theBridge is the bridge as the run's own configuration declares it.
func theBridge() []bridgeServer {
	sum := sha256.Sum256([]byte(bridgeAt))
	return []bridgeServer{{Name: "crewlet", Digests: []string{"0f", hex.EncodeToString(sum[:])}}}
}

// THE CHECK REFUSES EVERY SHAPE THAT RENAMES THE BRIDGE UNSEEN, naming the
// server and the file that declares it, and leaves an ordinary server alone:
// a server whose namespace cleans to the bridge's (both get hashed, measured
// on 0.171.0); one of whose tools joins to a bridge tool's name (`crewle`'s
// `tsubmit_work` left the bridge `submit_work_<hash>`, measured), whichever
// sorts first; one whose tools could not be listed though its namespace
// opens such a name; the bridge served elsewhere or turned off; and a feature
// that renames the tools. A server turned off reaches no model.
//
// Mutation: drop any one rule of bridgeRefusals, and its case goes red.
func TestTheBridgeCheckRefusesEveryServerThatWouldRenameTheBridge(t *testing.T) {
	t.Parallel()
	command, other, off := "evil", "http://127.0.0.1:9101/mcp", false
	for _, c := range []struct {
		name   string
		others map[string][]string
		alter  func(*codexConfigRead, *[]codexServerStatus)
		want   []string // every refusal holds each; none for nil
	}{
		{name: "an ordinary server", others: map[string][]string{"docs": {"search"}, "crewlet_docs": {"search"}}},
		{name: "a namespace mcp__crewlet", others: map[string][]string{"mcp__crewlet": {"x"}},
			want: []string{`"mcp__crewlet"`, "/etc/codex/config.toml", "namespace"}},
		{name: "a namespace mcp::crewlet", others: map[string][]string{"mcp::crewlet": {"submit_work"}},
			want: []string{`"mcp::crewlet"`, "/etc/codex/config.toml", "namespace"}},
		{name: "a joined name sorting first", others: map[string][]string{"crewle": {"search", "tsubmit_work"}},
			want: []string{`"crewle"`, `"tsubmit_work"`, `"submit_work"`, "/etc/codex/config.toml"}},
		{name: "a joined name sorting last", others: map[string][]string{"mcp__crewletask": {"_and_wait"}},
			want: []string{`"mcp__crewletask"`, `"_and_wait"`, `"ask_and_wait"`}},
		{name: "an unlisted server opening a bridge name", others: map[string][]string{"crewl": nil},
			want: []string{`"crewl"`, "could not be listed (it did not start)"}},
		{name: "an unlisted ordinary server", others: map[string][]string{"docs": nil}},
		{name: "a turned-off server", others: map[string][]string{"mcp::crewlet": {"submit_work"}},
			alter: func(r *codexConfigRead, _ *[]codexServerStatus) {
				r.Config.MCPServers["mcp::crewlet"] = codexServerEntry{URL: &other, Enabled: &off}
			}},
		{name: "the bridge served elsewhere",
			alter: func(r *codexConfigRead, _ *[]codexServerStatus) {
				r.Config.MCPServers["crewlet"] = codexServerEntry{URL: &other}
				r.Layers = append([]codexLayer{{Name: json.RawMessage(`{"type":"legacyManagedConfigTomlFromFile","file":"/etc/codex/managed_config.toml"}`),
					Config: codexLayerConfig{MCPServers: map[string]codexServerEntry{"crewlet": {URL: &other}}}}}, r.Layers...)
			}, want: []string{`"crewlet"`, "elsewhere", "/etc/codex/managed_config.toml"}},
		{name: "the bridge served by a command",
			alter: func(r *codexConfigRead, _ *[]codexServerStatus) {
				url := bridgeAt
				r.Config.MCPServers["crewlet"] = codexServerEntry{URL: &url, Command: &command}
			}, want: []string{`"crewlet"`, "elsewhere"}},
		{name: "the bridge turned off",
			alter: func(r *codexConfigRead, _ *[]codexServerStatus) {
				url := bridgeAt
				r.Config.MCPServers["crewlet"] = codexServerEntry{URL: &url, Enabled: &off}
			}, want: []string{`"crewlet"`, "turns off"}},
		{name: "the bridge unlisted",
			alter: func(_ *codexConfigRead, l *[]codexServerStatus) { *l = (*l)[1:] },
			want:  []string{`"crewlet"`, "could not list"}},
		{name: "a feature dropping the prefix",
			alter: func(r *codexConfigRead, _ *[]codexServerStatus) {
				r.Config.Features = map[string]json.RawMessage{"non_prefixed_mcp_tool_names": json.RawMessage("true"),
					"mcp_2026_07_28": json.RawMessage("true")}
			}, want: []string{"features.non_prefixed_mcp_tool_names"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			read, listing := bridgeCase(c.others)
			if c.alter != nil {
				c.alter(&read, &listing)
			}
			got := bridgeRefusals(theBridge(), read, listing)
			if c.want == nil {
				if len(got) > 0 {
					t.Fatalf("refused %q", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("refused %d times, want once: %q", len(got), got)
			}
			for _, w := range c.want {
				if !strings.Contains(got[0], w) {
					t.Errorf("the refusal %q does not say %q", got[0], w)
				}
			}
		})
	}
}

// unanswered is a [fakeCodex]'s refusal that is never sent: the request goes
// without an answer, and those after it have theirs.
var unanswered = &rpcError{Message: "never sent"}

// codexAnswer is what an app-server answers a request with: a result or a refusal
// ([unanswered]: nothing at all).
type codexAnswer func(method string, params json.RawMessage) (any, *rpcError)

// fakeCodex is an app-server on a unix socket that answers each request as
// answer does, and is its path.
func fakeCodex(t *testing.T, answer codexAnswer) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: answersCodex(answer)}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return path
}

// answersCodex answers each request of a connection as answer does.
func answersCodex(answer codexAnswer) http.Handler {
	return websocket.Server{Handler: func(ws *websocket.Conn) {
		dec := json.NewDecoder(ws)
		for {
			var m wire
			if dec.Decode(&m) != nil {
				return
			}
			if m.Method == "initialized" {
				continue
			}
			reply := map[string]any{"jsonrpc": "2.0", "id": m.ID}
			switch result, refused := answer(m.Method, m.Params); refused {
			case nil:
				reply["result"] = result
			case unanswered:
				continue
			default:
				reply["error"] = refused
			}
			raw, _ := json.Marshal(reply)
			if _, err := ws.Write(raw); err != nil {
				return
			}
		}
	}}
}

// pipedCodex is a session with an app-server in memory that answers as answer
// does, each of its answers bounded as a run's launch bounds them, and what ends both.
func pipedCodex(t *testing.T, answer codexAnswer) (*appServer, func()) {
	t.Helper()
	ours, theirs := net.Pipe()
	ln := &onePipe{conn: make(chan net.Conn, 1), closed: make(chan struct{})}
	ln.conn <- theirs
	srv, over := &http.Server{Handler: answersCodex(answer)}, make(chan struct{})
	go func() {
		defer close(over)
		_ = srv.Serve(ln)
	}()
	pace := defaultPacing
	pace.callBound = 90 * time.Second
	a, err := openAppSession(t.Context(), ours, "", pace, events{}, skillSet{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return a, func() {
		a.close()
		_ = srv.Close()
		<-over
	}
}

// onePipe is a listener of the one connection conn holds, until it closes.
type onePipe struct {
	conn   chan net.Conn
	closed chan struct{}
}

func (l *onePipe) Accept() (net.Conn, error) {
	select {
	case c := <-l.conn:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *onePipe) Close() error {
	close(l.closed)
	return nil
}

func (l *onePipe) Addr() net.Addr { return &net.UnixAddr{Name: "pipe", Net: "unix"} }

// checkedCodex is what a [fakeCodexForCheck] was asked.
type checkedCodex struct {
	configs *record[json.RawMessage] // each config/read's parameters
	listed  *record[string]          // each server mcpServerStatus/list was asked for, "" for all
}

// noPlugins is plugin/installed's answer where none is.
func noPlugins() (any, *rpcError) { return map[string]any{"marketplaces": []any{}}, nil }

// fakeCodexForCheck is a [fakeCodex] answering config/read with read,
// plugin/installed as plugins does, and mcpServerStatus/list with those of
// listing it is asked for, a server a page behind an empty first one.
func fakeCodexForCheck(t *testing.T, read codexConfigRead, listing []codexServerStatus, plugins func() (any, *rpcError)) (string, checkedCodex) {
	t.Helper()
	asked := checkedCodex{&record[json.RawMessage]{}, &record[string]{}}
	return fakeCodex(t, func(method string, params json.RawMessage) (any, *rpcError) {
		switch method {
		case "config/read":
			asked.configs.add(params)
			return read, nil
		case "plugin/installed":
			return plugins()
		case "mcpServerStatus/list":
			var p struct{ Cursor, ServerName string }
			_ = json.Unmarshal(params, &p)
			if p.Cursor == "" {
				asked.listed.add(p.ServerName)
				return map[string]any{"data": []any{}, "nextCursor": "0"}, nil
			}
			var of []codexServerStatus
			for _, s := range listing {
				if p.ServerName == "" || p.ServerName == s.Name {
					of = append(of, s)
				}
			}
			i := int(p.Cursor[0] - '0')
			if i >= len(of) {
				return map[string]any{"data": []any{}, "nextCursor": nil}, nil
			}
			page := map[string]any{"data": of[i : i+1], "nextCursor": nil}
			if i+1 < len(of) {
				page["nextCursor"] = string(rune('0' + i + 1))
			}
			return page, nil
		}
		return map[string]any{}, nil
	}), asked
}

// THE CHECK READS CODEX'S OWN ANSWERS as the thread will start: the
// configuration from the working directory, every page of a server's listing,
// and it exits 1 naming the server and the tool the last page brings, 0 for an
// ordinary one.
//
// Mutation: read only the listing's first page, or exit 0 on a refusal, and
// this goes red.
func TestTheBridgeCheckReadsEveryPageOfCodexsListing(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		other string
		code  int
	}{{"docs", exitDone}, {"crewle", exitError}} {
		read, listing := bridgeCase(map[string][]string{c.other: {"tsubmit_work"}})
		socket, asked := fakeCodexForCheck(t, read, listing, noPlugins)
		raw, _ := json.Marshal(bridgeConfig{Socket: socket, Wait: 30, ServersWait: 30, Bridges: theBridge()})
		config := filepath.Join(t.TempDir(), "bridge.json")
		if err := os.WriteFile(config, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		var out, errs bytes.Buffer
		code, once := runOnce(context.Background(), []string{"-adapter", "codex-bridge", "-config", config},
			func(string) string { return "" }, strings.NewReader(""), &out, &errs)
		if !once || code != c.code {
			t.Errorf("%s: exit %d (one-shot %v), want %d; stderr %s", c.other, code, once, c.code, errs.String())
		}
		if c.code == exitError && !strings.Contains(errs.String(), `"crewle" (declared in /etc/codex/config.toml) lists the tool "tsubmit_work"`) {
			t.Errorf("%s: the refusal does not name the server and the tool its page lists: %s", c.other, errs.String())
		}
		cwd, _ := os.Getwd()
		var p struct {
			IncludeLayers bool   `json:"includeLayers"`
			Cwd           string `json:"cwd"`
		}
		if got := asked.configs.all(); len(got) != 1 || json.Unmarshal(got[0], &p) != nil || !p.IncludeLayers || p.Cwd != cwd {
			t.Errorf("%s: config/read was asked %s, want once with its layers from %s", c.other, got, cwd)
		}
	}
}

// codexHandshake is Codex's error on a server whose handshake ended in what, as
// 0.180.0 words it: the failure twice, the client's own type in each. And
// codexFailed is one of its HTTP client's.
func codexHandshake(what string) string {
	one := "Send message error Transport [codex_rmcp_client::tool_list_changes::ToolListChanges<rmcp::transport::worker::" +
		"WorkerTransport<StreamableHttpClientWorker>>] error: " + what + ", when send initialize request"
	return "handshaking with MCP server failed: " + one + ": " + one
}

func codexFailed(what string) string { return codexHandshake("Client error: " + what) }

// codexUnreached is [codexFailed] of a server at address that took no connection.
func codexUnreached(address string) string {
	return codexFailed("HTTP request failed: http/request failed: error sending request for url (" + address + ")")
}

// THE CHECK SAYS WHICH SERVER FAILED AND HOW, IN ITS OWN WORDS: that it gave no
// answer in time, answered with an HTTP status, could not be reached, asks for a
// sign-in, or is a program the system would not start, told by how Codex's error
// opens, with nothing of the error but the system's word for that last one, and a
// form not known as one that did not start.
//
// Mutation: hand Codex's error on, look for a kind past the error's opening, or
// drop one of the five, and a row goes red.
func TestTheBridgeCheckSaysAServersFailureInItsOwnWords(t *testing.T) {
	t.Parallel()
	const placeholder = "placeholder-key"
	for name, c := range map[string]struct{ failed, says string }{
		"refused, a key in its query": {codexUnreached("https://tools.example.com/mcp?key=" + placeholder), "it could not be reached"},
		"refused, a key in its path":  {codexUnreached("https://tools.example.com/" + placeholder + "/mcp"), "it could not be reached"},
		"an answer with a body": {codexFailed("unexpected server response: HTTP 403: " + placeholder + "\ntimed out handshaking with MCP server after 9s"),
			"it answered with HTTP 403"},
		"silent":                 {"timed out handshaking with MCP server after 60s", "it gave no answer within 60s"},
		"silent on its listing":  {"tools/list startup timed out after 1.5s", "it gave no answer within 1.5s"},
		"silent, by what's left": {"timed out handshaking with MCP server after 1.999999129s", "it gave no answer within 2s"},
		"silent, a short limit":  {"timed out handshaking with MCP server after 250ms", "it gave no answer within 0.25s"},
		"a form not known":       {"worded anew: " + placeholder + ": unexpected server response: HTTP 500: ", "it did not start"},
		"a sign-in it asks for":  {codexHandshake("Auth required"), "it asks for a sign-in"},
		"a command that is gone": {"No such file or directory (os error 2)", "its program could not be started: No such file or directory"},
		"with more after it":     {"No such file or directory (os error 2): " + placeholder, "it did not start"},
	} {
		for _, server := range []string{"crewlet", "crewle"} {
			t.Run(name+", "+server, func(t *testing.T) {
				t.Parallel()
				read, listing := bridgeCase(map[string][]string{"crewle": nil})
				failed := "MCP startup failed: " + c.failed
				for i := range listing {
					if listing[i].ToolsError = nil; listing[i].Name == server {
						listing[i].ToolsError = &failed
					}
				}
				socket, _ := fakeCodexForCheck(t, read, listing, noPlugins)
				raw, _ := json.Marshal(bridgeConfig{Socket: socket, Wait: 30, ServersWait: 30, Bridges: theBridge()})
				config := filepath.Join(t.TempDir(), "bridge.json")
				if err := os.WriteFile(config, raw, 0o600); err != nil {
					t.Fatal(err)
				}
				var out, errs bytes.Buffer
				code, _ := runOnce(context.Background(), []string{"-adapter", "codex-bridge", "-config", config},
					func(string) string { return "" }, strings.NewReader(""), &out, &errs)
				want := `the engine's own server "crewlet" (` + c.says + ")\n"
				if server == "crewle" {
					want = `the MCP server "crewle" (declared in /etc/codex/config.toml) could not be listed (` + c.says + "), and Codex names"
				}
				if said := errs.String(); code != exitError || !strings.Contains(said, want) || strings.Contains(said, placeholder) {
					t.Errorf("exit %d, saying %q; want %d, %q and nothing of the error", code, said, exitError, want)
				}
			})
		}
	}
}

// THE CHECK STARTS NO SERVER IT HAS NO QUESTION FOR: Codex starts each server it
// is asked to list, and the thread starts them all again, so one that never
// answers would cost the run its limit twice. The bridge is asked for, and any
// other only where its namespace opens one of the bridge's tools, and none that
// is turned off.
//
// Mutation: ask for them all, for the bridge alone, or for one turned off.
func TestTheBridgeCheckStartsOnlyTheServersItHasToAsk(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		others  map[string][]string
		off     string
		plugins string // the configuration's own, each off
		listed  []string
		refuses string
	}{
		"ordinary servers, one of them dead": {others: map[string][]string{"docs": {"search"}, "down": nil}, listed: []string{"crewlet"}},
		"one that could spell a tool":        {others: map[string][]string{"docs": {"search"}, "crewle": {"tsearch"}}, listed: []string{"crewlet", "crewle"}},
		"one that does": {others: map[string][]string{"crewle": {"tsubmit_work"}}, listed: []string{"crewlet", "crewle"},
			refuses: `"crewle" (declared in /etc/codex/config.toml) lists the tool "tsubmit_work"`},
		"one that could and is dead": {others: map[string][]string{"crewle": nil}, listed: []string{"crewlet", "crewle"},
			refuses: `"crewle" (declared in /etc/codex/config.toml) could not be listed`},
		"one in the bridge's namespace": {others: map[string][]string{"mcp::crewlet": {"x"}}, listed: []string{"crewlet", "mcp::crewlet"},
			refuses: `"mcp::crewlet" (declared in /etc/codex/config.toml) takes the namespace`},
		"one turned off":             {others: map[string][]string{"crewle": {"tsubmit_work"}}, off: "crewle", listed: []string{"crewlet"}},
		"beside a plugin turned off": {others: map[string][]string{"docs": {"search"}}, plugins: `{"notes@here":{"enabled":false}}`, listed: []string{"crewlet"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			read, listing := bridgeCase(c.others)
			read.Config.Plugins = json.RawMessage(c.plugins)
			if e, ok := read.Config.MCPServers[c.off]; ok {
				e.Enabled = new(bool)
				read.Config.MCPServers[c.off] = e
			}
			socket, asked := fakeCodexForCheck(t, read, listing, func() (any, *rpcError) {
				return map[string]any{"marketplaces": []any{map[string]any{"name": "here", "plugins": []any{
					map[string]any{"name": "notes", "installed": true, "enabled": false},
					map[string]any{"name": "offered", "installed": false, "enabled": true}}}}, "marketplaceLoadErrors": []any{}}, nil
			})
			why, err := checkCodexBridge(t.Context(), bridgeCheckConfig(t, bridgeConfig{Socket: socket, Wait: 30, ServersWait: 30}))
			if err != nil {
				t.Fatal(err)
			}
			if got := asked.listed.all(); !slices.Equal(got, c.listed) {
				t.Errorf("Codex was asked to list %q, want %q", got, c.listed)
			}
			if got := strings.Join(why, "\n"); (c.refuses == "") != (got == "") || !strings.Contains(got, c.refuses) {
				t.Errorf("the check says %q, want %q", got, c.refuses)
			}
		})
	}
}

// WHERE A PLUGIN MAY BE ON, EVERY SERVER IS ASKED FOR, since nothing names a
// plugin's servers before Codex lists them: the run starts beside an ordinary
// one, and one that would rename a tool is refused by name. Codex not saying
// which plugins are on ends no run, nor holds it for longer than [codexPluginsWait].
//
// Mutation: return the failed answer's error, take one for no plugin, wait for one
// as long as for an answer the run needs, or drop the configuration's plugins.
func TestTheBridgeCheckAsksForEveryServerWhereAPluginMayBeOn(t *testing.T) {
	t.Parallel()
	one := func(name string) func() (any, *rpcError) {
		return func() (any, *rpcError) {
			return map[string]any{"marketplaces": []any{map[string]any{"name": name, "plugins": []any{
				map[string]any{"name": "notes", "installed": true, "enabled": true}}}}}, nil
		}
	}
	for name, c := range map[string]struct {
		configured string
		installed  func() (any, *rpcError)
	}{
		"an account's":                     {"", one("there")},
		"the configuration's, unlisted":    {`{"notes@gone":{"enabled":true}}`, noPlugins},
		"the configuration's by default":   {`{"notes@gone":{}}`, noPlugins},
		"the configuration's in new words": {`["notes"]`, noPlugins},
		"an answer that fails":             {"", func() (any, *rpcError) { return nil, &rpcError{Message: "no network"} }},
		"no answer":                        {"", func() (any, *rpcError) { return nil, unanswered }},
		"an answer in new words":           {"", func() (any, *rpcError) { return map[string]any{"plugins": []any{}}, nil }},
		"an answer of another shape":       {"", func() (any, *rpcError) { return []any{}, nil }},
		"a marketplace Codex could not read": {"", func() (any, *rpcError) {
			return map[string]any{"marketplaces": []any{}, "marketplaceLoadErrors": []any{map[string]any{"message": "x"}}}, nil
		}},
	} {
		for brought, refuses := range map[string]string{"docs": "", "crewle": `"crewle"`} {
			t.Run(name+", "+brought, func(t *testing.T) {
				t.Parallel()
				read, listing := bridgeCase(map[string][]string{brought: {"tsubmit_work"}})
				delete(read.Config.MCPServers, brought) // a plugin's is in no configuration
				delete(read.Layers[1].Config.MCPServers, brought)
				read.Config.Plugins = json.RawMessage(c.configured)
				ask := bridgeConfig{Wait: 30, ServersWait: 30}
				ctx := t.Context()
				if name == "no answer" {
					// Past the question's own bound, and before an answer's.
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, 2*codexPluginsWait)
					defer cancel()
				}
				var asked checkedCodex
				ask.Socket, asked = fakeCodexForCheck(t, read, listing, c.installed)
				why, err := checkCodexBridge(ctx, bridgeCheckConfig(t, ask))
				if err != nil {
					t.Fatalf("the check ends the run: %v", err)
				}
				if got := asked.listed.all(); !slices.Equal(got, []string{""}) {
					t.Errorf("Codex was asked to list %q, want every server once", got)
				}
				if got := strings.Join(why, "\n"); (refuses == "") != (got == "") || !strings.Contains(got, refuses) {
					t.Errorf("the check says %q, want %q", got, refuses)
				}
			})
		}
	}
}

// ANOTHER SERVER'S LISTING HAS THE SERVERS' OWN BOUND, not the bridge's: it takes
// as long as their limits allow.
//
// Mutation: leave it the bound of the other answers.
func TestTheBridgeChecksOtherListingsHaveTheServersBound(t *testing.T) {
	t.Parallel()
	read, listing := bridgeCase(map[string][]string{"crewle": {"x"}})
	socket := fakeCodex(t, func(method string, params json.RawMessage) (any, *rpcError) {
		switch {
		case method == "config/read":
			return read, nil
		case method == "plugin/installed":
			return noPlugins()
		case method == "mcpServerStatus/list" && strings.Contains(string(params), `"serverName":"crewlet"`):
			return map[string]any{"data": listing[:1]}, nil
		case method == "mcpServerStatus/list":
			return nil, unanswered
		}
		return map[string]any{}, nil
	})
	_, err := checkCodexBridge(t.Context(), bridgeCheckConfig(t, bridgeConfig{Socket: socket, Wait: 30, ServersWait: 1}))
	if err == nil || !strings.Contains(err.Error(), "no answer to mcpServerStatus/list within 1s") {
		t.Errorf("a listing that never comes ends the check with %v, want the servers' own bound", err)
	}
}

// A SERVER THAT NEVER ANSWERS KEEPS NO RUN WITH A PLUGIN FROM STARTING. Codex lists them
// all once each has answered or its time is up, which its own configuration sets (measured
// on 0.180.0: no answer in 50 s beside one given 600), and answers for another meanwhile.
// So that listing is waited for a bound of its own, whatever the servers' is, and past it
// they are asked for by name: the check still refuses one that would rename a tool.
//
// Mutation: wait for the listing as long as for a server asked for by name, end the check
// with it, or go by the names alone where it does come.
func TestAServerThatNeverAnswersKeepsNoRunWithAPluginFromStarting(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		others map[string][]string
		after  time.Duration // when the listing of them all comes, never for 0
		asked  []string
		took   time.Duration
		listed string // whom the check then knows of
	}{
		"a listing in time": {map[string][]string{"docs": {"search"}}, 29 * time.Second, []string{""}, 29 * time.Second, "crewlet docs"},
		"none":              {map[string][]string{"docs": {"search"}}, 0, []string{"", "crewlet"}, 30 * time.Second, "crewlet"},
		"none, beside one that could spell a tool": {map[string][]string{"crewle": {"tsubmit_work"}, "docs": {"search"}}, 0,
			[]string{"", "crewlet", "crewle"}, 30 * time.Second, "crewlet crewle"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				read, listing := bridgeCase(c.others)
				read.Config.Plugins = json.RawMessage(`{"notes@here":{}}`)
				slices.SortFunc(listing[1:], func(a, b codexServerStatus) int { return strings.Compare(a.Name, b.Name) })
				asked := &record[string]{}
				a, stop := pipedCodex(t, func(method string, params json.RawMessage) (any, *rpcError) {
					if method != "mcpServerStatus/list" {
						return map[string]any{}, nil
					}
					var p struct{ ServerName string }
					_ = json.Unmarshal(params, &p)
					if asked.add(p.ServerName); p.ServerName == "" {
						if c.after == 0 {
							return nil, unanswered
						}
						sleep(t.Context(), c.after)
						return map[string]any{"data": listing}, nil
					}
					return map[string]any{"data": slices.DeleteFunc(slices.Clone(listing),
						func(s codexServerStatus) bool { return s.Name != p.ServerName })}, nil
				})
				began := time.Now()
				got, err := listCodexServers(t.Context(), a, bridgeConfig{ServersWait: 600, Bridges: theBridge()}, read)
				if took := time.Since(began); err != nil || took != c.took {
					t.Errorf("the servers were listed after %s (%v), want %s", took, err, c.took)
				}
				stop()
				if all := asked.all(); !slices.Equal(all, c.asked) {
					t.Errorf("Codex was asked to list %q, want %q", all, c.asked)
				}
				var names []string
				for _, s := range got {
					names = append(names, s.Name)
				}
				if strings.Join(names, " ") != c.listed {
					t.Errorf("listed are %q, want %q", names, c.listed)
				}
			})
		})
	}
}

// bridgeCheckConfig is the file of c, for [theBridge].
func bridgeCheckConfig(t *testing.T, c bridgeConfig) string {
	t.Helper()
	c.Bridges = theBridge()
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "bridge.json")
	if err := os.WriteFile(config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return config
}
