package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// deskServers is the desk with two MCP servers of its own beside its file's
// tools, and one that is not for this desk. longTool is a tool of the first that
// no model can call.
var (
	longTool    = strings.Repeat("find_everything_", 4)
	deskServers = strings.Replace(moduletest.Desk, "agent:\n", `agent:
  servers:
    wiki: {url: "{company.url}/wiki"}
    articles: {url: "{company.url}/articles"}
    cloud: {url: "{company.url}/cloud", only: {company.url: https://desk.example}}
`, 1) + deskTools
)

// deskMCP is the desk's own servers, for whoever's token it takes. Each answers
// with the name of the server and the token it was asked with, which no agent is
// to be shown.
type deskMCP struct {
	mu    sync.Mutex
	takes map[string]bool
	asked map[string][]string // by path, each token a request came with, but to listen
}

func (v *deskMCP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token := r.Header.Get("Authorization")
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	v.mu.Lock()
	takes := v.takes[token]
	// A client listens for changes on a goroutine of its own once it is connected,
	// so that request may come after whoever connected has gone on.
	if !bytes.Contains(body, []byte(`"subscriptions/listen"`)) {
		v.asked[r.URL.Path] = append(v.asked[r.URL.Path], token)
	}
	v.mu.Unlock()
	if !takes {
		w.Header().Set("WWW-Authenticate", "Bearer")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	server := sdk.NewServer(&sdk.Implementation{Name: "desk", Version: "1.0.0"}, nil)
	add := func(name string, reads bool) {
		tool := &sdk.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}
		if reads {
			tool.Annotations = &sdk.ToolAnnotations{ReadOnlyHint: true}
		}
		server.AddTool(tool, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: r.URL.Path + " for " + token}}}, nil
		})
	}
	if r.URL.Path == "/wiki" {
		add("search", true)
		add("write", false)
		add("close", false)
		add(longTool, true)
	} else {
		add("search", true)
		add("read", true)
	}
	sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server },
		&sdk.StreamableHTTPOptions{Stateless: true}).ServeHTTP(w, r)
}

func (v *deskMCP) take(tokens ...string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.takes = map[string]bool{}
	for _, t := range tokens {
		v.takes["Bearer "+t] = true
	}
}

// askedWith is each token a request came with since it was last asked.
func (v *deskMCP) askedWith() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	var out []string
	for _, tokens := range v.asked {
		out = append(out, tokens...)
	}
	v.asked = map[string][]string{}
	slices.Sort(out)
	return slices.Compact(out)
}

// at is each server that was asked something since then.
func (v *deskMCP) at() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Sorted(maps.Keys(v.asked))
}

// deskServed is the company of [deskCompany] at a desk with servers of its own,
// and pass reads each agent's servers as the node that holds it does.
func deskServed(t *testing.T) (e *Engine, vendor *deskMCP, settings string, pass func(handles ...string)) {
	t.Helper()
	vendor = &deskMCP{asked: map[string][]string{}}
	vendor.take("pat-ada", "pat-bob", "pat-cleo", "pat-dana")
	srv := httptest.NewServer(vendor)
	t.Cleanup(srv.Close)
	settings = fmt.Sprintf(`integrations: {desk: {settings: {url: %q, key: "${DESK_KEY}"}}}
roles:
  - {name: Ada, integrations: {desk: {enabled: true}}}
  - {name: Bob, integrations: {desk: {enabled: false}}}
  - {name: Cleo, integrations: {desk: {enabled: true}}, mcp_limits: {desk: {enabled: false}}}
  - {name: Dana, integrations: {desk: {enabled: true}}, mcp_limits: {desk: {tools: {write: approve, search: blocked}}}}
  - {name: Eve, integrations: {desk: {enabled: true}}}
`, srv.URL)
	e = connectedEngine(t, settings)
	for _, handle := range []string{"ada", "bob", "cleo", "dana"} {
		sealToken(t, e, handle, "pat-"+handle)
	}
	onDesk(t, e, settings)
	held := map[string]*seatChildren{}
	// A SEALED VALUE STARTS A PASS OF ITS OWN, which another only asks to go again:
	// what a pass did is read once the seat is idle.
	pass = func(handles ...string) {
		t.Helper()
		for _, handle := range handles {
			if held[handle] == nil {
				held[handle] = e.claimSeatChildren(t.Context(), handle)
				e.runSeatPasses(t.Context(), held[handle])
				t.Cleanup(func() { e.stopSeatServers(context.WithoutCancel(t.Context()), handle) })
				continue
			}
			s := held[handle]
			e.convergeSeat(t.Context(), s, true)
			s.mu.Lock()
			for s.running {
				s.idle.Wait()
			}
			s.mu.Unlock()
		}
	}
	return e, vendor, settings, pass
}

func sealToken(t *testing.T, e *Engine, handle, token string) {
	t.Helper()
	sink, err := e.SetupSink(testParty)
	if err != nil {
		t.Fatal(err)
	}
	name := "MODULE_DESK__TOKEN__" + strings.ToUpper(handle)
	if err := errors.Join(sink.Record(t.Context(), name, token), sink.Flush(t.Context())); err != nil {
		t.Fatal(err)
	}
}

func onDesk(t *testing.T, e *Engine, settings string) {
	t.Helper()
	runs(t, e, settings, deskServers)
	if err := e.fileModuleTools(t.Context(), e.Company()); err != nil {
		t.Fatal(err)
	}
}

// deskToolsOf is each tool of the desk's that handle has.
func deskToolsOf(e *Engine, handle string) []string {
	names := slices.DeleteFunc(slices.Clone(e.ToolsFor(handle).Names()), func(name string) bool { return !strings.HasPrefix(name, "desk_") })
	slices.Sort(names)
	return names
}

// AN AGENT HAS THE TOOLS OF THE VENDOR'S OWN SERVERS BESIDE THE FILE'S, under the
// connection's name and called with its own token and no other's. The file's tool
// keeps a name both have, and so does the server that stands first in the file.
// One that the file has for other desks is asked nothing.
func TestAnAgentUsesTheVendorsOwnServers(t *testing.T) {
	t.Parallel()
	e, vendor, _, pass := deskServed(t)
	pass("ada")
	if got := vendor.at(); !slices.Equal(got, []string{"/articles", "/wiki"}) {
		t.Errorf("Ada's servers are at %q", got)
	}
	if got := vendor.askedWith(); !slices.Equal(got, []string{"Bearer pat-ada"}) {
		t.Errorf("Ada's servers were asked with %q", got)
	}
	if got, want := deskToolsOf(e, "ada"), []string{"desk_close", "desk_find", "desk_read", "desk_report", "desk_search", "desk_write"}; !slices.Equal(got, want) {
		t.Fatalf("Ada has %q, want %q", got, want)
	}
	reg := e.ToolsFor("ada")
	for name, reads := range map[string]mcp.Hint{"desk_search": mcp.Yes, "desk_write": mcp.Unknown} {
		entry, _ := reg.Lookup(name)
		if server, _ := entry.FromMCP(); server != "desk" || entry.NeedsApproval || entry.Annotations.ReadOnly != reads {
			t.Errorf("%s is filed as %+v", name, entry)
		}
	}
	if entry, _ := reg.Lookup("desk_close"); served(entry) {
		t.Error("the server took the name of a tool the file writes down")
	}

	_, call := uses(t, e, "ada")
	res := call("desk_search", `{}`)
	if res.Failed || !strings.Contains(res.Output, "/wiki for Bearer [withheld]") {
		t.Errorf("the search both servers have answers %+v", res)
	}
	if got := vendor.askedWith(); !slices.Equal(got, []string{"Bearer pat-ada"}) {
		t.Errorf("Ada's call was made with %q", got)
	}
}

// WHO HAS THEM IS WHO HAS THE FILE'S TOOLS, less an agent that has yet to be
// given its token, for whom nothing is even asked.
func TestWhoHasTheVendorsOwnServers(t *testing.T) {
	t.Parallel()
	e, vendor, _, pass := deskServed(t)
	pass("bob", "cleo", "eve")
	if got := vendor.askedWith(); len(got) != 0 {
		t.Errorf("the desk's servers were asked with %q for agents that have none", got)
	}
	for _, handle := range []string{"bob", "cleo"} {
		if got := deskToolsOf(e, handle); len(got) != 0 {
			t.Errorf("%s, who is off at the desk or held from it, has %q", handle, got)
		}
	}
	if got, want := deskToolsOf(e, "eve"), []string{"desk_close", "desk_find", "desk_report"}; !slices.Equal(got, want) {
		t.Errorf("Eve, who has no token, has %q, want %q", got, want)
	}
	pass("dana")
	reg := e.ToolsFor("dana")
	if _, ok := reg.Lookup("desk_search"); ok {
		t.Error("a limit holds the search back from Dana, and Dana has it")
	}
	if entry, ok := reg.Lookup("desk_write"); !ok || !entry.NeedsApproval {
		t.Errorf("a person allows Dana's writing: %+v", entry)
	}
	sealToken(t, e, "eve", "pat-dana")
	pass("eve")
	if got := deskToolsOf(e, "eve"); !slices.Contains(got, "desk_search") {
		t.Errorf("Eve, given a token, has %q", got)
	}
}

// A NEW TOKEN IS A NEW SESSION AND AN AGENT TURNED OFF HAS NONE, and a pass where
// nothing changed leaves the one there is.
func TestTheVendorsServersFollowTheAgentsAccount(t *testing.T) {
	t.Parallel()
	e, vendor, settings, pass := deskServed(t)
	pass("ada")
	vendor.askedWith()
	onDesk(t, e, settings+"\n# the next revision\n")
	pass("ada")
	if got := vendor.askedWith(); len(got) != 0 {
		t.Errorf("with nothing changed the servers were connected to again, with %q", got)
	}

	vendor.take("pat-new")
	sealToken(t, e, "ada", "pat-new")
	pass("ada")
	if got := vendor.askedWith(); !slices.Contains(got, "Bearer pat-new") {
		t.Errorf("after a new token the servers were asked with %q", got)
	}
	_, call := uses(t, e, "ada")
	if res := call("desk_search", `{}`); res.Failed {
		t.Errorf("a call after a new token: %+v", res)
	}

	onDesk(t, e, strings.Replace(settings, "{name: Ada, integrations: {desk: {enabled: true}}}", "{name: Ada, integrations: {desk: {enabled: false}}}", 1))
	// AT ONCE, while her servers still run: no pass has let them go yet.
	e.refileSeatSurfaces(t.Context())
	if got := deskToolsOf(e, "ada"); len(got) != 0 {
		t.Errorf("Ada was turned off, and has %q", got)
	}
	pass("ada")
	if res := call("desk_search", `{}`); !res.Failed || !strings.Contains(res.Output, "desk_search") || strings.Contains(res.Output, "wiki") {
		t.Errorf("a call through a server that was let go: %+v", res)
	}
}

// A SERVER THAT IS DOWN COSTS THE AGENT ITS TOOLS AND NO OTHER, and the
// connection's page says so, and what no agent has and why.
func TestTheConnectionSaysWhatItsServersDoNotGive(t *testing.T) {
	t.Parallel()
	e, vendor, _, pass := deskServed(t)
	e.backends.Coord = coordmem.New()
	vendor.take("pat-dana")
	pass("ada", "dana")
	if got, want := deskToolsOf(e, "ada"), []string{"desk_close", "desk_find", "desk_report"}; !slices.Equal(got, want) {
		t.Errorf("Ada, whom the servers refuse, has %q, want %q", got, want)
	}
	if got := deskToolsOf(e, "dana"); !slices.Contains(got, "desk_read") {
		t.Errorf("Dana, whom they take, has %q", got)
	}
	rows := e.mcpStatus(t.Context())
	var wiki coord.MCPServerStatus
	for _, row := range rows {
		if name, ofModule := row.Connection(); !ofModule || name != "desk" {
			t.Errorf("%q is a server of %q", row.Server, name)
		}
		if row.Server == "desk/wiki" {
			wiki = row
		}
	}
	if wiki.Failed != 1 || wiki.Started != 1 || wiki.ErrorClass != string(mcp.FailCredentialRejected) || strings.Contains(wiki.Error, "pat-ada") {
		t.Errorf("the first server stands as %+v", wiki)
	}
	if listed := e.nodeMCPListings("n1", 1, time.Now()); len(listed) != 0 {
		t.Errorf("a module's servers are listed among the company's: %v", listed)
	}

	desk, err := connection.Of(e.Company().Config, "desk")
	if err != nil {
		t.Fatal(err)
	}
	bob, _ := e.Company().Org.AgentIDFor(e.Company().Org.AgentSeatByHandle("bob"))
	// WHAT A NODE SAID COUNTS WHILE IT LIVES, and no longer once it is gone.
	fleetOf(t, e, map[string]*coord.NodeStatusRecord{"n2": {MCP: append(slices.Clone(rows),
		coord.MCPServerStatus{Server: "desk", Failed: 1}, coord.MCPServerStatus{Server: "other/wiki", Failed: 1})}})
	gone := coord.NodeStatusRecord{Node: "n3", Epoch: 1, MCP: []coord.MCPServerStatus{{Server: "desk/wiki", Failed: 1, ErrorSeat: bob}}}
	if err := coordtest.PutNodeStatus(t.Context(), e.backends.Fleet, gone); err != nil {
		t.Fatal(err)
	}
	got := e.moduleServerFindings(t.Context(), desk)
	if len(got) != 3 {
		t.Fatalf("the connection says %+v", got)
	}
	if got[0].Detail != "Ada can't use the tools Acme Desk serves itself: its server refuses how the agent signs in. Crewlet tries again on its own" ||
		got[0].Remedy != "Check the agent's credential at Acme Desk" {
		t.Errorf("of a server that is down it says %q, %q", got[0].Detail, got[0].Remedy)
	}
	later := coord.MCPServerStatus{Server: "desk/wiki", Failed: 1, ErrorSeat: bob, DownSince: time.Now().Add(time.Hour)}
	if two := e.serversOf(desk, []coord.NodeStatusRecord{{MCP: rows}, {MCP: []coord.MCPServerStatus{later}}}); !strings.HasPrefix(two[0].Detail, "Ada and others can't use") {
		t.Errorf("of a server down for two agents it says %q", two[0].Detail)
	}
	if !slices.Equal(got[1].Subjects, []string{"desk_" + longTool}) || got[1].Remedy != "" {
		t.Errorf("of a name too long it says %+v", got[1])
	}
	if !slices.Equal(got[2].Subjects, []string{"desk_close", "desk_search"}) {
		t.Errorf("of two tools with one name it says %+v", got[2])
	}
}
