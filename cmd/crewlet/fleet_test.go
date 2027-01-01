package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// fakeBrokerNode answers the broker routes with the ENGINE'S OWN renderings:
// the listing is the committed answer internal/api's test writes from an
// engine.BrokerView, and a refusal is api.RenderBrokerRefusal's. A fixture
// spelling this command's idea of the shape would agree with the command
// whatever a node sends.
type fakeBrokerNode struct {
	server *httptest.Server
	answer []byte

	mu      sync.Mutex
	refuse  error
	unread  string   // what a removal's answer says of it
	removed []string // the path each removal was posted to
	forced  []bool
}

func newFakeBrokerNode(t *testing.T) *fakeBrokerNode {
	t.Helper()
	answer, err := os.ReadFile(filepath.Join(sourcetree.Root(t), "internal", "api",
		"testdata", "fleet_broker_answer.json"))
	if err != nil {
		t.Fatalf("read the engine's broker answer: %v", err)
	}
	n := &fakeBrokerNode{answer: answer}
	n.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/fleet/broker":
			_, _ = w.Write(n.answer)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/fleet/broker/remove"):
			done := engine.BrokerRemoved{By: "node-a", Unread: n.unread,
				Group: &jetstream.MetaGroup{Cluster: "acme", Leader: "node-a",
					Peers: []jetstream.MetaPeer{{Name: "node-a"}, {Name: "node-b"}}}}
			switch {
			case strings.HasPrefix(r.URL.Path, "/fleet/broker/remove-peer/"):
				done.Peer = strings.TrimPrefix(r.URL.Path, "/fleet/broker/remove-peer/")
			default:
				http.NotFound(w, r)
				return
			}
			n.mu.Lock()
			defer n.mu.Unlock()
			if refusal, ok := api.RenderBrokerRefusal(n.refuse); ok {
				refusal.Write(w)
				return
			}
			n.removed = append(n.removed, r.URL.Path)
			n.forced = append(n.forced, r.URL.Query().Get("force") == "true")
			_ = json.NewEncoder(w).Encode(done)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(n.server.Close)
	return n
}

// THE LISTING PUTS WHAT EACH NODE ADVERTISES BESIDE WHAT THE GROUP COUNTS, and
// says in words what disagrees and what to do: a dead member gets the exact
// command that removes its node, and a voter with no live node is
// still a row — the member an operator is looking for. And it names the
// answering member's loopback client listener, whose port the OS chose at the
// broker's start.
func TestFleetBrokerListNamesTheDeadMemberAndTheRemedy(t *testing.T) {
	t.Parallel()
	node := newFakeBrokerNode(t)
	out, stderr, err := cli(t, "fleet", "broker", "list", bootstrapForURL(t, node.server.URL))
	if err != nil {
		t.Fatalf("fleet broker list: %v\n%s", err, stderr)
	}
	for _, want := range []string{
		"Metadata group of acme, as node-a reports it: 4 voters, led by node-a.",
		"NODE", "ADVERTISES", "VOTER", "PEER",
		"old-1", "unknown",
		"sat-eu-1", "leaf",
		"node-c", "offline, last heard 1h30m ago", raftpeer.IDOf("node-c"),
		"DEAD MEMBER node-c",
		"crewlet fleet remove node-c -confirm node-c",
		"UNKNOWN old-1",
		// NOR IS A VOTER WHOSE NODE IS RESTARTING ONE TO REMOVE.
		"AWAY node-d: it is restarting (down now). The group goes on counting it, and there is nothing to remove.",
		// THE ANSWERING NODE'S CLIENT LISTENER, where `crewlet fleet broker
		// credential` points the nats tool from that node's own host.
		"node-a's client listener (its own host only): 127.0.0.1:41234",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the listing does not say %q:\n%s", want, out)
		}
	}
}

// A VOTER NOBODY CAN NAME IS LISTED BY ITS PEER ID, and the command printed for
// it is the one that works: by -peer, since it has no node id to give. The
// answer is the engine's own, as a member answers once it has restarted since
// node-c died and never heard its name — and a live node the group counts
// under a name the answer does not carry is still that node's row, matched
// by the peer id its node id hashes to.
func TestFleetBrokerListNamesAVoterNobodyCanNameByItsPeerID(t *testing.T) {
	t.Parallel()
	node := newFakeBrokerNode(t)
	var answer map[string]any
	if err := json.Unmarshal(node.answer, &answer); err != nil {
		t.Fatal(err)
	}
	group := answer["group"].(map[string]any)
	for _, p := range group["peers"].([]any) {
		peer := p.(map[string]any)
		if peer["name"] == "node-c" || peer["name"] == "node-b" {
			peer["name"] = ""
		}
	}
	for _, f := range answer["findings"].([]any) {
		finding := f.(map[string]any)
		if finding["node"] == "node-c" {
			finding["node"] = ""
		}
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	node.answer = raw
	out, _, err := cli(t, "fleet", "broker", "list", bootstrapForURL(t, node.server.URL))
	if err != nil {
		t.Fatal(err)
	}
	gone := raftpeer.IDOf("node-c")
	for _, want := range []string{
		"(name unknown)",
		"DEAD MEMBER (peer " + gone + ")",
		"crewlet fleet broker remove -peer " + gone + " -confirm " + gone,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the listing does not say %q:\n%s", want, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "node-b ") && !strings.Contains(line, "current") {
			t.Errorf("node-b is live and counted under a name the answer lost, and its "+
				"row reads %q", line)
		}
	}
}

// AN EXTERNAL CLUSTER'S FLEET IS TOLD WHOSE MEMBERSHIP IT IS, and shown no
// table of a broker this fleet does not run.
func TestFleetBrokerListOnAnExternalCluster(t *testing.T) {
	t.Parallel()
	node := newFakeBrokerNode(t)
	node.answer = []byte(`{"node":"node-a","kind":"client","external":true,"nodes":[],"findings":[]}`)
	out, _, err := cli(t, "fleet", "broker", "list", bootstrapForURL(t, node.server.URL))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "external NATS cluster") || strings.Contains(out, "ADVERTISES") {
		t.Fatalf("an external cluster's fleet was answered:\n%s", out)
	}
}

// A VOTER IS TAKEN OUT BY ITS PEER ID, repeated, and forced only when asked. A refusal reaches the
// operator with the node's own detail and hint, and one that isn't confirmed is refused before
// anything is sent.
//
// Mutation: send one that names no voter, or another than -confirm does; force each.
func TestFleetBrokerRemoveConfirmsForcesOnlyOnAskAndRelaysRefusals(t *testing.T) {
	t.Parallel()
	node := newFakeBrokerNode(t)
	conf := bootstrapForURL(t, node.server.URL)
	peer := raftpeer.IDOf("node-e")
	for _, args := range [][]string{{"-peer", peer}, {"-peer", peer, "-confirm", "node-e"}, {"-confirm", peer}, {}} {
		_, _, err := cli(t, append([]string{"fleet", "broker", "remove", conf}, args...)...)
		if err == nil || !strings.Contains(err.Error(), "-confirm") || len(node.removed) != 0 {
			t.Errorf("a removal with %v = %v, and reached the node %d times", args, err, len(node.removed))
		}
	}
	out, stderr, err := cli(t, "fleet", "broker", "remove", "-peer", peer, "-confirm", peer, conf)
	if err != nil {
		t.Fatalf("remove: %v\n%s", err, stderr)
	}
	if !strings.Contains(out, "Peer "+peer+" is no longer a voter") || !strings.Contains(out, "node-a's system account") {
		t.Errorf("the removal's answer:\n%s", out)
	}
	if _, _, err := cli(t, "fleet", "broker", "remove", conf, "-peer", peer, "-confirm", peer, "-force"); err != nil {
		t.Fatal(err)
	}
	if len(node.forced) != 2 || node.forced[0] || !node.forced[1] {
		t.Fatalf("forced %v, want only the second removal forced", node.forced)
	}
	if strings.Contains(out, "couldn't be read") {
		t.Errorf("the answer says that something couldn't be read:\n%s", out)
	}
	node.unread = "Whether it still runs couldn't be read."
	if out, _, err = cli(t, "fleet", "broker", "remove", conf, "-peer", peer, "-confirm", peer, "-force"); err != nil || !strings.Contains(out, node.unread) {
		t.Errorf("an answer that it couldn't be read is printed as (%v):\n%s", err, out)
	}
	node.refuse = &engine.BrokerMemberLive{Node: "node-b"}
	_, _, err = cli(t, "fleet", "broker", "remove", "-peer", peer, "-confirm", peer, conf)
	if err == nil || !strings.Contains(err.Error(), "member_live") ||
		!strings.Contains(err.Error(), "Stop the node first") {
		t.Fatalf("a live member's refusal reached the operator as %v", err)
	}
}

// THE COMMAND WAITS PAST THE NODE'S READ OF THE GROUP. A listing's node may
// spend [engine.BrokerReadWait] asking members before it answers; a call that
// gave up first would report an unreachable node for a fleet whose broker had
// a member wedged inside its lease — the fleet the command exists for.
func TestTheListingWaitsPastTheNodesReadOfTheGroup(t *testing.T) {
	t.Parallel()
	if nodeRequestTimeout <= engine.BrokerReadWait() {
		t.Errorf("the command waits %s for a listing the node may spend %s reading the "+
			"group for", nodeRequestTimeout, engine.BrokerReadWait())
	}
}
