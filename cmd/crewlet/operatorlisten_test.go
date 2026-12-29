package main

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// AN ASSISTANT LISTENING IS TOLD WHEN AN APPLY CHANGES ITS TOOLS, with no
// request of its own in between.
//
// The MCP transport keeps no session, so the only thing reaching a connected
// assistant between requests is the stream it opened at connect
// (`subscriptions/listen`). The server advertises `tools.listChanged`, so
// `crewlet run` tells every stream when a published company moves what a call
// is served (api.App.OperatorToolsMoved, wired in serveNodeWith). Twice,
// because the stream stays parked on the catalogue it connected to.
//
// Mutation: drop app.OperatorToolsMoved from the company-published hook in
// serveNodeWith, and neither move is told.
func TestAListeningAssistantIsToldWhenAnApplyChangesItsTools(t *testing.T) {
	t.Parallel()
	n := bootUnconfigured(t, "a-test-token-long-enough-for-tier-a")
	n.reconcile()
	if err := n.settle(n.put(companyYAML + noKnowledgeYAML)); err != nil {
		t.Fatalf("the company: %v", err)
	}
	sess, changed := n.listen(t)
	if listed := toolNames(t, sess); !slices.Contains(listed, builtin.CreateWorkItemTool) ||
		slices.Contains(listed, builtin.SearchKnowledgeTool) {
		t.Fatalf("the premise: a company with a tracker and no knowledge base is offered %v", listed)
	}

	if err := n.settle(n.put(companyYAML + n.itsWikiYAML(t))); err != nil {
		t.Fatalf("the knowledge base: %v", err)
	}
	told(t, changed, "the revision that added a knowledge base")
	if listed := toolNames(t, sess); !slices.Contains(listed, builtin.SearchKnowledgeTool) {
		t.Errorf("after the revision that added a knowledge base the assistant is offered %v, "+
			"want %s among it", listed, builtin.SearchKnowledgeTool)
	}

	if err := n.settle(n.put(companyYAML + noKnowledgeYAML)); err != nil {
		t.Fatalf("the knowledge base retired: %v", err)
	}
	told(t, changed, "the revision that retired the knowledge base")
	if listed := toolNames(t, sess); slices.Contains(listed, builtin.SearchKnowledgeTool) {
		t.Errorf("after the revision that retired the knowledge base the assistant is offered "+
			"%v, still with %s", listed, builtin.SearchKnowledgeTool)
	}
}

// noKnowledgeYAML is a company's knowledge base switched off, appended to
// [companyYAML]: its tracker is the engine's own and nothing is searched.
const noKnowledgeYAML = `knowledge:
  backend: none
`

// startsAndEnds is the smallest program that a node takes, which compiles one before a company
// installs its module: a memory, and a _start that does nothing.
const startsAndEnds = "\x00asm\x01\x00\x00\x00" +
	"\x01\x04\x01\x60\x00\x00" + // the type of a function from nothing to nothing
	"\x03\x02\x01\x00" + // one function of it
	"\x05\x03\x01\x00\x01" + // a memory of a page
	"\x07\x13\x02\x06_start\x00\x00\x06memory\x02\x00" + // both exported
	"\x0a\x04\x01\x02\x00\x0b" // the function's body, empty

// itsWikiYAML keeps the company's knowledge base in a wiki that a module connects, appended
// to [companyYAML], with the module's package in the node's own folder. It comes and goes
// with a revision, where a node keeps serving Doclet until it restarts. Nobody asks its
// program anything: the search is offered by the connection alone.
func (n *unconfiguredNode) itsWikiYAML(t *testing.T) string {
	t.Helper()
	archive, err := pack.Write(pack.Files{Definition: []byte(moduletest.Shelf), Program: []byte(startsAndEnds),
		Logo: []byte("<svg/>"), Readme: []byte("# Shelf\n"), Licence: []byte("MIT\n")})
	if err != nil {
		t.Fatal(err)
	}
	digest, _, _, err := n.e.Modules().Add(archive)
	if err != nil {
		t.Fatal(err)
	}
	return "modules:\n  shelf: {version: 1.0.0, digest: \"" + digest + "\"}\n" +
		"integrations:\n  shelf: {settings: {site: acme, key: a-key-for-the-wiki}}\n" +
		"knowledge: {backend: shelf}\n"
}

// A PEER'S REBUILD REACHES AN ASSISTANT LISTENING HERE, through the engine's
// own queue. An assistant's listing may reach any ingress node, so a node that
// told its listeners only of its own rebuilds left one that listed from a peer
// before the peer applied holding the peer's old tools: every node's rebuild
// is announced to the fleet (`operator_tools_changed`) and each node tells its
// own listeners of it. The two-node rule is held in internal/api over a shared
// broker; this holds that `crewlet run` wires it to the queue its peers
// publish on — on a node with its company, the only one serving an operator
// surface to listen on.
func TestAPeersRebuildReachesAnAssistantListeningHere(t *testing.T) {
	t.Parallel()
	n := bootUnconfigured(t, "a-test-token-long-enough-for-tier-a")
	n.reconcile()
	if err := n.settle(n.put(companyYAML)); err != nil {
		t.Fatalf("the company: %v", err)
	}
	_, changed := n.listen(t)

	ev := events.New(types.OperatorToolsChanged{}, events.TraceContext{})
	// ANOTHER NODE'S, which a node's own client would otherwise stamp as
	// this one's.
	ev.Node, ev.Source = "a-peer", "a-peer"
	if err := n.e.Backends().Queue.Publish(t.Context(),
		topics.Event(ev.Type), ev); err != nil {
		t.Fatalf("publish a peer's rebuild: %v", err)
	}
	told(t, changed, "a peer rebuilt its operator tools")
}

// A LISTENING ASSISTANT DOES NOT HOLD THE LISTENER'S SHUTDOWN. Its stream is
// one request held open, and the API listener's graceful shutdown waits for
// every request: an assistant listening held every stop of its node for the
// whole shutdown grace, which then cut it and logged api_shutdown_failed — on
// every restart of a node an assistant was connected to, burying the warning
// that means a request was stuck. The listener ends every stream as its
// shutdown begins.
func TestAListeningAssistantDoesNotHoldTheListenersShutdown(t *testing.T) {
	t.Parallel()
	n := bootUnconfigured(t, "a-test-token-long-enough-for-tier-a")
	n.reconcile()
	if err := n.settle(n.put(companyYAML)); err != nil {
		t.Fatalf("the company: %v", err)
	}
	n.listen(t)

	ctx, cancel := context.WithTimeout(t.Context(), apiShutdownGrace/2)
	defer cancel()
	if err := n.surface.server.server.Shutdown(ctx); err != nil {
		t.Errorf("the API listener's shutdown with an assistant listening: %v — "+
			"the stream held it", err)
	}
}

// listen connects an assistant to the node's /operator/mcp as the MCP client
// this repository ships does when it is handed a tool-list handler — at the
// 2026-07-28 protocol, opening a `subscriptions/listen` stream at connect —
// and answers the session and a channel that receives once per notification
// that the tools changed. It returns once the stream has been told the once a
// stream is told as it opens, so nothing a case does next can race the
// subscription and the channel starts quiet.
func (n *unconfiguredNode) listen(t *testing.T) (*mcp.ClientSession, <-chan struct{}) {
	t.Helper()
	changed := make(chan struct{}, 16)
	client := mcp.NewClient(&mcp.Implementation{Name: "assistant", Version: "1"},
		&mcp.ClientOptions{
			ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
				changed <- struct{}{}
			},
		})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	sess, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   n.base + operator.MCPPath,
		HTTPClient: &http.Client{Transport: bearer{token: n.token, base: n.client.Transport}},
	}, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	select {
	case <-changed:
	case <-ctx.Done():
		t.Fatal("the assistant's stream was never told the tools changed as it opened")
	}
	return sess, changed
}

// told waits for one notification that the tools changed, failing the case
// where none arrives.
func told(t *testing.T, changed <-chan struct{}, after string) {
	t.Helper()
	select {
	case <-changed:
	case <-time.After(15 * time.Second):
		t.Fatalf("after %s the listening assistant was never told its tools changed", after)
	}
}

// toolNames is what the node offers the session now.
func toolNames(t *testing.T, sess *mcp.ClientSession) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	listed, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list the tools: %v", err)
	}
	names := make([]string, 0, len(listed.Tools))
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// bearer sends every request with the operator's token, as an assistant
// configured with one does.
type bearer struct {
	token string
	base  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}
