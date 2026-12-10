package kv

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
)

// tapAPI subscribes a connection of its own to every JetStream API request
// ns routes, answering what it has seen since it was last asked: after a
// flush, every request routed before it is already in the tap's queue.
func tapAPI(t *testing.T, ns *server.Server) func() []string {
	t.Helper()
	tap, err := nats.Connect("", nats.InProcessServer(ns))
	if err != nil {
		t.Fatalf("connect the tap: %v", err)
	}
	t.Cleanup(tap.Close)
	sub, err := tap.SubscribeSync("$JS.API.>")
	if err != nil {
		t.Fatalf("subscribe the tap: %v", err)
	}
	if err := tap.Flush(); err != nil {
		t.Fatalf("flush the tap's subscription: %v", err)
	}
	return func() []string {
		t.Helper()
		if err := tap.Flush(); err != nil {
			t.Fatalf("flush the tap: %v", err)
		}
		var seen []string
		for {
			msg, err := sub.NextMsg(50 * time.Millisecond)
			if errors.Is(err, nats.ErrTimeout) {
				return seen
			}
			if err != nil {
				t.Fatalf("read the tap: %v", err)
			}
			seen = append(seen, msg.Subject)
		}
	}
}

// A NODE STATUS LISTING IS ONE PASS, whatever classes it reads: one key index
// read and one consumer, filtered at the broker to the classes asked, where a
// pass per class and the own rows again were four of each in sequence on the
// atlas's read. A class not asked is never handed to the caller. A tap on
// `$JS.API.>` sees every request the listing sends.
//
// Mutation: read the classes one pass each again, and the tap sees a
// consumer per class; read the whole bucket, and the growth rows come back.
func TestANodeStatusListingIsOnePassWhateverItsClasses(t *testing.T) {
	t.Parallel()
	ns, nc := embeddedServer(t)
	fleet := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	ctx := t.Context()
	at := time.Now().UTC()
	for i, node := range []string{"n1", "n2", "n3"} {
		r := coord.NodeStatusRecord{Node: node, Epoch: int64(i + 1), At: at,
			MCP:    []coord.MCPServerStatus{{Server: "github", Started: 1}, {Server: "jira", Started: 1}},
			Models: []coord.ModelStatus{{Key: "default", SignIn: "token"}},
			Growth: &coord.GrowthSignals{ClockSkews: []coord.GrowthClockSkew{{Product: "apple",
				Vendor: "Apple", OffsetSeconds: 300, Since: at}}}}
		if err := coordtest.PutNodeStatus(ctx, fleet, r); err != nil {
			t.Fatalf("PutNodeStatus(%s): %v", node, err)
		}
	}
	requests := tapAPI(t, ns)

	got, err := fleet.NodeStatusRecords(ctx, coord.NodeStatusRead{MCP: true, Models: true})
	if err != nil {
		t.Fatalf("NodeStatusRecords: %v", err)
	}
	var created, indexed int
	sent := requests()
	for _, subject := range sent {
		switch {
		case strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE."):
			created++
		case strings.HasPrefix(subject, "$JS.API.STREAM.INFO."):
			indexed++
		}
	}
	if created != 1 || indexed != 1 {
		t.Errorf("a listing of the own, MCP and model rows created %d consumer(s) and read the key "+
			"index %d time(s), want one of each: %v", created, indexed, sent)
	}
	if len(got) != 3 {
		t.Fatalf("the listing answered %d record(s), want the three nodes': %+v", len(got), got)
	}
	for _, r := range got {
		if len(r.MCP) != 2 || len(r.Models) != 1 || r.Growth != nil {
			t.Errorf("%s was answered with %d MCP row(s), %d model row(s) and growth %+v, "+
				"want its two MCP rows, its model row and no growth, which was not asked",
				r.Node, len(r.MCP), len(r.Models), r.Growth)
		}
	}
}
