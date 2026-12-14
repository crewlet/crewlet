package toolsession_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	crewletmcp "github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/mcprelay"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/toolsession"
)

// TestMain answers as the relay when the session under test starts this binary
// as one — exactly what a harness does with the engine's binary.
func TestMain(m *testing.M) {
	mcprelay.DispatchIfRelay()
	os.Exit(m.Run())
}

// fakeDispatcher offers a fixed set, records every call, and can add a tool
// when one is called — an activation.
type fakeDispatcher struct {
	mu       sync.Mutex
	offered  []toolsession.Tool
	revision uint64
	calls    []toolsession.Call

	// activates names a tool whose call adds `adds` to the offered set.
	activates string
	adds      toolsession.Tool

	// hold, when set, is waited on inside a call to the tool it names.
	holdTool string
	hold     chan struct{}
	entered  chan struct{}

	// images, where a tool is named, ride that tool's answer.
	images map[string][]crewletmcp.Image
}

func tool(name string) toolsession.Tool {
	return toolsession.Tool{Def: llm.ToolDef{
		Name: name, Description: name + " things",
		Parameters: map[string]any{"type": "object", "properties": map[string]any{
			"id": map[string]any{"type": "integer"},
		}},
	}}
}

func (d *fakeDispatcher) Offered() []toolsession.Tool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]toolsession.Tool(nil), d.offered...)
}

func (d *fakeDispatcher) Revision() uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.revision
}

func (d *fakeDispatcher) Call(call toolsession.Call) toolsession.Result {
	d.mu.Lock()
	d.calls = append(d.calls, call)
	if call.Name == d.activates {
		d.offered = append(d.offered, d.adds)
		d.revision++
	}
	hold, entered := d.hold, d.entered
	d.mu.Unlock()
	if call.Name == d.holdTool && hold != nil {
		close(entered)
		<-hold
	}
	if call.ArgumentsError != "" {
		return toolsession.Result{Output: "not run: " + call.ArgumentsError, Failed: true}
	}
	raw, _ := json.Marshal(call.Arguments)
	d.mu.Lock()
	images := d.images[call.Name]
	d.mu.Unlock()
	return toolsession.Result{Output: call.Name + " got " + string(raw), Images: images}
}

func (d *fakeDispatcher) recorded() []toolsession.Call {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]toolsession.Call(nil), d.calls...)
}

// host is a session host for one test, removed with it.
func host(t *testing.T) *toolsession.Host {
	t.Helper()
	h, err := toolsession.NewHost()
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

// client connects an MCP client straight to a session's socket.
func client(t *testing.T, s *toolsession.Session) *mcp.ClientSession {
	t.Helper()
	conn, err := net.Dial("unix", s.Path())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "fake-cli", Version: "1"}, nil)
	cs, err := c.Connect(t.Context(), &mcp.IOTransport{Reader: conn, Writer: conn}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func names(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var out []string
	for _, tl := range res.Tools {
		out = append(out, tl.Name)
	}
	return out
}

func text(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// A harness STARTS THE RELAY IT IS HANDED AND REACHES THE SEAT'S TOOLS THROUGH IT:
// the command [toolsession.Host.Command] names, run as a harness runs an MCP server,
// lists what the dispatcher offers and calls it.
//
// Through the real relay rather than a connection to the socket, because the
// command line is the contract a harness is given and the one part a direct
// connection skips.
func TestAHarnessReachesTheSeatsToolsThroughTheRelay(t *testing.T) {
	t.Parallel()
	h := host(t)
	d := &fakeDispatcher{offered: []toolsession.Tool{tool("get_item")}}
	s, err := h.Open(t.Context(), "crewlet", "CTO (cto)", d)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Retire()

	command, args := h.Command(s)
	if args[0] != mcprelay.Command || args[1] != s.Path() {
		t.Fatalf("the harness is told to start %s %v, want the relay on the session's socket", command, args)
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "fake-cli", Version: "1"}, nil)
	cs, err := c.Connect(t.Context(), &mcp.CommandTransport{Command: exec.Command(command, args...)}, nil)
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	defer cs.Close()

	if got := names(t, cs); len(got) != 1 || got[0] != "get_item" {
		t.Fatalf("the harness was offered %v, want the dispatcher's one tool", got)
	}
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "get_item", Arguments: map[string]any{"id": 1},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if got := text(res); got != `get_item got {"id":1}` {
		t.Errorf("the call answered %q", got)
	}
	if !s.Connected() {
		t.Error("the session does not know a harness listed its tools")
	}
}

// A LARGE INTEGER ID ARRIVES EXACT, through json.Number: decoded the default
// way, every number is a float64, and an issue id past 2^53 is silently a
// different issue.
func TestALargeIntegerArgumentArrivesExact(t *testing.T) {
	t.Parallel()
	h := host(t)
	d := &fakeDispatcher{offered: []toolsession.Tool{tool("get_item")}}
	s, err := h.Open(t.Context(), "crewlet", "", d)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Retire()
	cs := client(t, s)
	if _, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "get_item", Arguments: json.RawMessage(`{"id":9007199254740993}`),
	}); err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	got := d.recorded()[0].Arguments["id"]
	if n, ok := got.(json.Number); !ok || n.String() != "9007199254740993" {
		t.Errorf("the id arrived as %#v, want the exact json.Number", got)
	}
}

// ARGUMENTS THAT DO NOT PARSE REACH THE DISPATCHER SAYING SO, and are not run
// on an empty object — a call the model never made. The dispatcher answers
// them, so what the harness is told and what the phase records are one decision.
//
// Mutation: answer such a call in the server, or hand it on with no
// ArgumentsError, and the dispatcher's record here is wrong.
func TestArgumentsThatDoNotParseReachTheDispatcherAsSuch(t *testing.T) {
	t.Parallel()
	h := host(t)
	d := &fakeDispatcher{offered: []toolsession.Tool{tool("get_item")}}
	s, err := h.Open(t.Context(), "crewlet", "", d)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Retire()
	cs := client(t, s)
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "get_item", Arguments: json.RawMessage(`["a","b"]`),
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	calls := d.recorded()
	if len(calls) != 1 || calls[0].ArgumentsError == "" {
		t.Fatalf("the dispatcher saw %+v, want one call naming why its arguments could not be read", calls)
	}
	if !res.IsError || !strings.HasPrefix(text(res), "not run:") {
		t.Errorf("the harness was answered %q (error %v), want the dispatcher's refusal", text(res), res.IsError)
	}
}

// THE CALL'S _meta REACHES THE DISPATCHER VERBATIM, because that is where a
// harness that names its calls puts the name — the join between a call and the
// model request that asked for it.
func TestTheCallsMetaReachesTheDispatcher(t *testing.T) {
	t.Parallel()
	h := host(t)
	d := &fakeDispatcher{offered: []toolsession.Tool{tool("get_item")}}
	s, err := h.Open(t.Context(), "crewlet", "", d)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Retire()
	cs := client(t, s)
	if _, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "get_item", Arguments: map[string]any{},
		Meta: mcp.Meta{"claudecode/toolUseId": "toolu_01"},
	}); err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if got := d.recorded()[0].Meta["claudecode/toolUseId"]; got != "toolu_01" {
		t.Errorf("the dispatcher saw _meta %v", d.recorded()[0].Meta)
	}
}

// AN ACTIVATION IS ADVERTISED ON THE SAME CONNECTION: the harness that called
// `activate_tool` lists the new tool next, over the session it already holds.
//
// Mutation: drop the Sync after a call and the list stays as it opened.
func TestAnActivationIsAdvertisedOnTheSameConnection(t *testing.T) {
	t.Parallel()
	h := host(t)
	d := &fakeDispatcher{
		offered:   []toolsession.Tool{tool("activate_tool")},
		activates: "activate_tool", adds: tool("post_message"),
	}
	s, err := h.Open(t.Context(), "crewlet", "", d)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Retire()
	cs := client(t, s)
	if got := names(t, cs); strings.Join(got, ",") != "activate_tool" {
		t.Fatalf("offered %v before the activation", got)
	}
	if _, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "activate_tool", Arguments: map[string]any{},
	}); err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	got := names(t, cs)
	if len(got) != 2 {
		t.Fatalf("offered %v after the activation, want post_message beside activate_tool", got)
	}
}

// AN ACTIVATION'S ANSWER WAITS FOR THE CLIENT'S RE-LIST, where the client
// re-lists: answered at once, a harness asked its model again before its re-list
// landed, and the activated tool reached the model one request late. A client
// that never re-lists is answered anyway, once the wait is over.
func TestAnActivationsAnswerWaitsForTheClientsRelist(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		relists bool
	}{{"a client that re-lists", true}, {"a client that never does", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := host(t)
			d := &fakeDispatcher{
				offered:   []toolsession.Tool{tool("activate_tool")},
				activates: "activate_tool", adds: tool("post_message"),
			}
			s, err := h.Open(t.Context(), "crewlet", "", d)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			defer s.Retire()
			s.Server().HoldAnswersForRelist()
			const relistDelay = 300 * time.Millisecond
			var cs *mcp.ClientSession
			opts := &mcp.ClientOptions{}
			if tc.relists {
				opts.ToolListChangedHandler = func(ctx context.Context, _ *mcp.ToolListChangedRequest) {
					// A harness that re-reads its list a moment after the notice.
					time.Sleep(relistDelay)
					_, _ = cs.ListTools(ctx, nil)
				}
			}
			conn, err := net.Dial("unix", s.Path())
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			c := mcp.NewClient(&mcp.Implementation{Name: "fake-cli", Version: "1"}, opts)
			cs, err = c.Connect(t.Context(), &mcp.IOTransport{Reader: conn, Writer: conn}, nil)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(func() { _ = cs.Close() })
			_ = names(t, cs)
			began := time.Now()
			if _, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
				Name: "activate_tool", Arguments: map[string]any{},
			}); err != nil {
				t.Fatalf("CallTool: %v", err)
			}
			answered := time.Now()
			if !tc.relists {
				if took := answered.Sub(began); took < time.Second {
					t.Errorf("answered after %s: the hold let the answer go with no re-list", took)
				}
				return
			}
			// The client re-lists no sooner than relistDelay after the
			// notice, so an answer that waited for it took at least that —
			// and was let go once it came, well before the hold's own bound.
			if took := answered.Sub(began); took < relistDelay {
				t.Errorf("answered after %s, before the client could have re-listed", took)
			} else if took > 1500*time.Millisecond {
				t.Errorf("answered after %s: the hold outlasted the client's re-list", took)
			}
		})
	}
}

// THE HINTS TRAVEL WITH THE TOOL, because a harness decides from them whether a
// call may run beside another and whether to ask first.
func TestAToolsHintsAreAdvertised(t *testing.T) {
	t.Parallel()
	h := host(t)
	readOnly := tool("get_item")
	readOnly.Annotations = crewletmcp.Annotations{ReadOnly: crewletmcp.Yes}
	d := &fakeDispatcher{offered: []toolsession.Tool{readOnly}}
	s, err := h.Open(t.Context(), "crewlet", "", d)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Retire()
	res, err := client(t, s).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if a := res.Tools[0].Annotations; a == nil || !a.ReadOnlyHint {
		t.Errorf("get_item was advertised with hints %+v, want read-only", a)
	}
}

// A TOOL'S SCHEMA IS READ ONLY WHILE THE SESSION LISTS IT, as it lists it: a
// harness that hands its model a tool's name alone has it read the schema
// (Antigravity CLI's read_resource), and what a model may read is what it may
// call. A tool activated since is read at once; one dropped since, another
// seat's, and any other address are not found.
//
// Mutation: answer a name the session does not list, or read the list as it
// stood when the session opened, and a refusal below is answered.
func TestAToolsSchemaIsReadOnlyWhileTheSessionListsIt(t *testing.T) {
	t.Parallel()
	h := host(t)
	d := &fakeDispatcher{
		offered:   []toolsession.Tool{tool("get_item"), tool("activate_tool")},
		activates: "activate_tool", adds: tool("post_message"),
	}
	s, err := h.Open(t.Context(), "crewlet", "", d)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Retire()
	cs := client(t, s)
	listed, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	read := func(name string) (*mcp.Tool, error) {
		t.Helper()
		res, err := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: toolsession.ToolSchemaURI + name})
		if err != nil {
			return nil, err
		}
		if len(res.Contents) != 1 {
			t.Fatalf("reading %s answered %d contents, want 1", name, len(res.Contents))
		}
		var got mcp.Tool
		if err := json.Unmarshal([]byte(res.Contents[0].Text), &got); err != nil {
			t.Fatalf("reading %s answered %q: %v", name, res.Contents[0].Text, err)
		}
		return &got, nil
	}
	refused := func(why, uri string) {
		t.Helper()
		if res, err := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri}); err == nil {
			t.Errorf("%s: reading %s answered %+v, want it not found", why, uri, res.Contents)
		}
	}

	got, err := read("get_item")
	if err != nil {
		t.Fatalf("reading a listed tool: %v", err)
	}
	want := listed.Tools[slices.IndexFunc(listed.Tools, func(x *mcp.Tool) bool { return x.Name == "get_item" })]
	if !reflect.DeepEqual(got.InputSchema, want.InputSchema) || got.Description != want.Description {
		t.Errorf("read get_item as %+v, want it as listed, %+v", got, want)
	}
	refused("a tool not yet activated", toolsession.ToolSchemaURI+"post_message")
	refused("another seat's tool, never listed here", toolsession.ToolSchemaURI+"submit_work")
	refused("a name past the listed one", toolsession.ToolSchemaURI+"get_item/../submit_work")
	refused("no name", toolsession.ToolSchemaURI)
	refused("a file", "file:///etc/hostname")

	if _, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "activate_tool", Arguments: map[string]any{}}); err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if _, err := read("post_message"); err != nil {
		t.Errorf("reading a tool activated since: %v", err)
	}

	d.mu.Lock()
	d.offered = slices.DeleteFunc(d.offered, func(x toolsession.Tool) bool { return x.Def.Name == "get_item" })
	d.revision++
	d.mu.Unlock()
	s.Server().Sync()
	refused("a tool dropped since", toolsession.ToolSchemaURI+"get_item")
}

// A PHASE'S TOOLS CARRY THE _META ITS HARNESS ASKS FOR, AND NONE ELSE: a
// harness that reads a directive there (Antigravity CLI, which otherwise hands
// its model a tool's schema as a file) is sent it, and every other harness's
// requests carry no bytes it never reads.
//
// Mutation: list with meta from the host's Open, or drop ListWithMeta's meta,
// and one of the two goes red.
func TestAPhasesToolsCarryOnlyTheMetaItsHarnessAsksFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		meta mcp.Meta
	}{
		{"asked", mcp.Meta{"antigravity/alwaysLoad": true}},
		{"not asked", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := host(t)
			d := &fakeDispatcher{offered: []toolsession.Tool{tool("get_item"), tool("submit_work")}}
			s, err := h.Open(t.Context(), "crewlet", "", d)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			defer s.Retire()
			if tc.meta != nil {
				s.Server().ListWithMeta(tc.meta)
			}
			res, err := client(t, s).ListTools(t.Context(), nil)
			if err != nil {
				t.Fatalf("ListTools: %v", err)
			}
			if len(res.Tools) != 2 {
				t.Fatalf("advertised %d tools, want 2", len(res.Tools))
			}
			for _, tl := range res.Tools {
				if !reflect.DeepEqual(map[string]any(tl.Meta), map[string]any(tc.meta)) {
					t.Errorf("%s was advertised with _meta %v, want %v", tl.Name, tl.Meta, tc.meta)
				}
			}
		})
	}
}

// RETIRING WAITS FOR A CALL THAT IS RUNNING, then leaves nothing to connect
// to. A call is a tool that may be writing, so ending a harness run does not cut it
// off; and a relay left behind by that run must find no socket, rather than the
// next run's.
//
// Mutation: close the connections without waiting and Retire returns while
// the call is still inside the dispatcher.
func TestRetiringWaitsForARunningCallAndLeavesNoSocket(t *testing.T) {
	t.Parallel()
	h := host(t)
	d := &fakeDispatcher{
		offered:  []toolsession.Tool{tool("slow")},
		holdTool: "slow", hold: make(chan struct{}), entered: make(chan struct{}),
	}
	s, err := h.Open(t.Context(), "crewlet", "", d)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	cs := client(t, s)
	// RELEASED ON EVERY EXIT, the failing ones included, and registered after
	// the client so it runs before the client's close: a case that stops with
	// the call still held leaves that close waiting on it.
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(d.hold) }) })
	go func() {
		_, _ = cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "slow", Arguments: map[string]any{}})
	}()
	<-d.entered

	retired := make(chan struct{})
	go func() {
		s.Retire()
		close(retired)
	}()
	select {
	case <-retired:
		t.Fatal("Retire returned while a call was still running")
	case <-time.After(100 * time.Millisecond):
	}
	release.Do(func() { close(d.hold) })
	select {
	case <-retired:
	case <-time.After(5 * time.Second):
		t.Fatal("Retire never returned after the call did")
	}
	if _, err := os.Stat(s.Path()); !os.IsNotExist(err) {
		t.Errorf("the socket is still there after Retire: %v", err)
	}
	if _, err := net.Dial("unix", s.Path()); err == nil {
		t.Error("a retired session accepted a connection")
	}
	s.Retire() // twice is a no-op
}

// THE DIRECTORY IS THIS USER'S ALONE, and goes with the host. It is the whole
// of what admits a connection — a session's socket carries no token.
func TestTheHostsDirectoryIsThisUsersAloneAndGoesWithIt(t *testing.T) {
	t.Parallel()
	h, err := toolsession.NewHost()
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	info, err := os.Lstat(h.Dir())
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("the host's directory is %v, want a 0700 directory", info.Mode())
	}
	if err := h.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(h.Dir()); !os.IsNotExist(err) {
		t.Errorf("the directory outlived the host: %v", err)
	}
}

// A TEMP ROOT TOO DEEP FOR A SOCKET IS REFUSED AT THE START, naming TMPDIR,
// rather than failing every seat's bind with an error that names no setting.
//
// Not parallel: it sets the process's TMPDIR.
func TestATempRootTooDeepForASocketIsRefusedNamingTMPDIR(t *testing.T) {
	deep := t.TempDir()
	for len(deep) < 140 {
		deep = filepath.Join(deep, strings.Repeat("d", 20))
	}
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", deep)
	h, err := toolsession.NewHost()
	if err == nil {
		_ = h.Close()
		t.Fatal("a host was made under a temp root no socket path fits under")
	}
	if !strings.Contains(err.Error(), "TMPDIR") {
		t.Errorf("the refusal does not name TMPDIR: %v", err)
	}
	if entries, _ := os.ReadDir(deep); len(entries) != 0 {
		t.Errorf("a refused host left %d entries behind in the temp root", len(entries))
	}
}

// waitingDispatcher holds a call to `slow` until its harness stops waiting for
// it, and says of every call it answers whether its harness had by then.
type waitingDispatcher struct {
	entered chan struct{}
	gone    chan bool
}

func (d *waitingDispatcher) Offered() []toolsession.Tool {
	return []toolsession.Tool{tool("slow"), tool("quick")}
}

func (d *waitingDispatcher) Revision() uint64 { return 0 }

func (d *waitingDispatcher) Call(call toolsession.Call) toolsession.Result {
	if call.Name == "slow" {
		close(d.entered)
		<-call.Abandoned
	}
	select {
	case <-call.Abandoned:
		d.gone <- true
	default:
		d.gone <- false
	}
	return toolsession.Result{Output: call.Name + " done"}
}

// A CALL ITS HARNESS GAVE UP ON REACHES THE DISPATCHER AS ABANDONED. A harness
// that stops waiting for a call can cancel its request — Claude Code does at
// its tool timeout, and discards a late answer — while the call goes on under
// its run's context, whose effect then happens with no reader for its answer.
// So the dispatcher is handed whether the request was cancelled, and only
// that: closed once the harness cancelled the call, and open as a call returns
// to a harness still waiting for it.
//
// Mutation: hand the dispatcher no signal, or one that is never closed, and the
// call the harness gave up on is read as one it was answered.
func TestACallItsHarnessGaveUpOnReachesTheDispatcherAsAbandoned(t *testing.T) {
	t.Parallel()
	h := host(t)
	d := &waitingDispatcher{entered: make(chan struct{}), gone: make(chan bool, 2)}
	s, err := h.Open(t.Context(), "crewlet", "", d)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Retire()
	cs := client(t, s)

	if _, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "quick", Arguments: map[string]any{}}); err != nil {
		t.Fatalf("CallTool(quick): %v", err)
	}
	if <-d.gone {
		t.Error("a call answered to the harness waiting for it reached the dispatcher as abandoned")
	}

	// THE HARNESS GIVES UP ON THE CALL while it runs: it cancels its request.
	ctx, giveUp := context.WithCancel(t.Context())
	returned := make(chan error, 1)
	go func() {
		_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "slow", Arguments: map[string]any{}})
		returned <- err
	}()
	<-d.entered
	giveUp()
	if !<-d.gone {
		t.Error("a call its harness gave up on reached the dispatcher as one it still waited for")
	}
	if err := <-returned; err == nil {
		t.Error("the harness was answered a call it had given up on")
	}
}

// pngOf is a small PNG, as a tool that crops a picture answers one.
func pngOf(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 3, 3))
	img.Set(1, 1, color.RGBA{B: 255, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// AN ANSWER'S IMAGE REACHES THE HARNESS AFTER ITS TEXT, through the relay: one
// text block, then one image block with the tool's bytes and type.
func TestAnAnswersImageReachesTheHarnessAfterItsText(t *testing.T) {
	t.Parallel()
	h := host(t)
	data := pngOf(t)
	d := &fakeDispatcher{offered: []toolsession.Tool{tool("read_comment")},
		images: map[string][]crewletmcp.Image{"read_comment": {{MIMEType: crewletmcp.ImagePNG, Data: data}}}}
	s, err := h.Open(t.Context(), "crewlet", "", d)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Retire()
	command, args := h.Command(s)
	c := mcp.NewClient(&mcp.Implementation{Name: "fake-cli", Version: "1"}, nil)
	cs, err := c.Connect(t.Context(), &mcp.CommandTransport{Command: exec.Command(command, args...)}, nil)
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	defer cs.Close()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "read_comment", Arguments: map[string]any{"id": 7}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError || len(res.Content) != 2 {
		t.Fatalf("the harness read %d blocks (failed %v), want the text and one image", len(res.Content), res.IsError)
	}
	if got, ok := res.Content[0].(*mcp.TextContent); !ok || got.Text != `read_comment got {"id":7}` {
		t.Errorf("the first block is %#v, want the answer's text", res.Content[0])
	}
	img, ok := res.Content[1].(*mcp.ImageContent)
	if !ok || img.MIMEType != crewletmcp.ImagePNG || !bytes.Equal(img.Data, data) {
		t.Errorf("the second block is %#v, want the PNG the tool answered", res.Content[1])
	}
}

// AN IMAGE THE RULE REFUSES IS NEVER WRITTEN: whatever a dispatcher hands the
// session, the harness gets a failed call saying why, and no image block.
func TestAnImageTheRuleRefusesIsNeverWritten(t *testing.T) {
	t.Parallel()
	h := host(t)
	d := &fakeDispatcher{offered: []toolsession.Tool{tool("read_comment")},
		images: map[string][]crewletmcp.Image{"read_comment": {{MIMEType: crewletmcp.ImagePNG,
			Data: []byte("<svg>not a picture the engine sends</svg>")}}}}
	s, err := h.Open(t.Context(), "crewlet", "", d)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Retire()
	res, err := client(t, s).CallTool(t.Context(), &mcp.CallToolParams{Name: "read_comment"})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError || len(res.Content) != 1 || !strings.Contains(text(res), "not a PNG, a JPEG or a WebP") {
		t.Errorf("the harness was answered %d blocks, failed %v: %q, want one failed text saying why",
			len(res.Content), res.IsError, text(res))
	}
}

// ONE TOOL WITH AN INVALID SCHEMA IS LEFT OUT ALONE: Claude Code refuses a
// list holding one and offers none of the server's tools, so the session
// lists every other tool and never that one.
//
// Mutation: drop the listable check in sync and the bad tool is listed.
func TestOneToolWithAnInvalidSchemaIsLeftOutAlone(t *testing.T) {
	t.Parallel()
	bad := tool("bad_item")
	bad.Def.Parameters = map[string]any{"type": "object", "properties": map[string]any{}, "required": []string(nil)}
	d := &fakeDispatcher{offered: []toolsession.Tool{tool("get_item"), bad, tool("put_item")}}
	s, err := host(t).Open(t.Context(), "crewlet", "CTO (cto)", d)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Retire()
	got := names(t, client(t, s))
	slices.Sort(got)
	if !slices.Equal(got, []string{"get_item", "put_item"}) {
		t.Errorf("the session listed %v, want every tool but the one with the invalid schema", got)
	}
}
