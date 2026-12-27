package kv

import (
	"fmt"
	"sync"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/jsapi"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// leafFleetAuth is the keyring this package's leaf-serving members and their
// leaves share: a leaf link is admitted only on a key its member holds. A
// placeholder, never a deployed key.
var leafFleetAuth = sync.OnceValue(func() js.FleetAuth {
	auth, err := js.FleetAuthFrom(runtoken.OneKey("kv-leaf",
		"the coordination store's leaf cases' placeholder key material"))
	if err != nil {
		panic(err)
	}
	return auth
})

// A LEAF'S COORDINATION STORE IS CERTIFIED ON THE SAME SUITES AS A MEMBER'S.
//
// A node without the `data` role is a leaf: its broker runs no JetStream, and
// every bucket its store opens (leases, epochs, the activation pointer,
// secrets) is a member's, across one leaf link. Only running every member case
// against one shows it agrees with the fleet on who holds what. The queue's
// half is internal/queue/jetstream's TestConformanceThroughALeaf.
func TestContractThroughALeaf(t *testing.T) {
	t.Parallel()
	client := leafClient(t)
	coordtest.Run(t, func(t *testing.T) coord.Backend {
		prefix := fmt.Sprintf("t%d", bucketSeq.Add(1))
		dropAtEnd(t, client, prefix)
		return openStoreAt(t, client, AcrossLink, coordtest.LongTTL, prefix)
	})
}

// AND THE FLEET'S SHARED STATE: counters, ledgers, claims and secrets, whose
// every write is a compare-and-set a leaf's request must reach a member's
// stream leader to win or lose.
//
// EVERY NODE A LEAF OF ITS OWN, joined to one member: a leaf's round trip is
// longer than a member's, which defeats a backoff tuned on members, so the
// contention cases put [coordtest.ContendedCharges] charges through each of
// [coordtest.ContendingNodes] leaves at once.
func TestFleetContractThroughALeaf(t *testing.T) {
	t.Parallel()
	port := leafMember(t)
	clients := make([]jetstream.JetStream, coordtest.ContendingNodes)
	for i := range clients {
		clients[i] = leafClientOf(t, port, fmt.Sprintf("leaf-%d", i))
	}
	coordtest.RunFleet(t, func(t *testing.T) func() coord.Fleet {
		prefix := fmt.Sprintf("f%d", bucketSeq.Add(1))
		dropAtEnd(t, clients[0], prefix)
		opened := 0
		return func() coord.Fleet {
			client := clients[opened%len(clients)]
			opened++
			return openFleetVia(t, client, AcrossLink, prefix)
		}
	})
}

// AND THE NODES' STATUS RECORDS, which a node without `data` writes and reads
// across its leaf link like every other fleet record, beside its presence.
func TestNodeStatusRecordContractThroughALeaf(t *testing.T) {
	t.Parallel()
	client := leafClient(t)
	coordtest.RunNodeStatusRecords(t, func(t *testing.T) (coord.Backend, coord.NodeStatusRecords) {
		leases, fleet := fmt.Sprintf("t%d", bucketSeq.Add(1)), fmt.Sprintf("f%d", bucketSeq.Add(1))
		dropAtEnd(t, client, leases)
		dropAtEnd(t, client, fleet)
		return openStoreAt(t, client, AcrossLink, coordtest.LongTTL, leases),
			openFleetVia(t, client, AcrossLink, fleet)
	})
}

// leafClient starts a member serving leaves and a leaf joined to it, and is a
// JetStream client of the LEAF, in the embedded fleet's domain: the only API a
// leaf carries across its link.
func leafClient(t *testing.T) jetstream.JetStream {
	t.Helper()
	return leafClientOf(t, leafMember(t), "leaf")
}

// leafClientOf starts a leaf named name joined to the member serving leaves on
// port, and is a JetStream client of it.
func leafClientOf(t testing.TB, port int, name string) jetstream.JetStream {
	t.Helper()
	return leafClientAt(t, fmt.Sprintf("127.0.0.1:%d", port), name)
}

// leafClientAt is [leafClientOf] for a leaf that dials its member's leaf
// listener at addr — the listener itself, or a link a case put in front of it.
func leafClientAt(t testing.TB, addr, name string) jetstream.JetStream {
	t.Helper()
	leaf, err := js.StartServer(t.Context(), js.Config{ServerName: name,
		LeafURLs:  []string{"nats-leaf://" + addr},
		FleetAuth: leafFleetAuth()})
	if err != nil {
		t.Fatalf("start the leaf: %v", err)
	}
	t.Cleanup(leaf.Shutdown)
	// Before its first request, as a node's boot waits: one sent earlier is
	// answered by the leaf's own server, which runs no JetStream.
	if err := leaf.AwaitLeafReady(t.Context()); err != nil {
		t.Fatalf("the leaf's link: %v", err)
	}
	nc, err := leaf.Conn()
	if err != nil {
		t.Fatalf("connect to the leaf: %v", err)
	}
	t.Cleanup(nc.Close)
	client, err := jsapi.Embedded().Client(nc)
	if err != nil {
		t.Fatalf("a client of the leaf: %v", err)
	}
	return client
}

// leafMember starts a member serving leaves and returns the port its leaf
// listener bound: [js.AnyPort], which the OS binds and the member reports
// ([js.Server.LeafPort]), so no concurrent cluster case can take the port
// between its choosing and its binding.
func leafMember(t testing.TB) int {
	t.Helper()
	return leafMemberAt(t, "")
}

// leafMemberAt is [leafMember] for a member that tells its leaves to dial
// advertise, a link a case put in front of its listener.
func leafMemberAt(t testing.TB, advertise string) int {
	t.Helper()
	// A MEMBER THAT SERVES LEAVES PERSISTS, or it is refused.
	member, err := js.StartServer(t.Context(), js.Config{ServerName: "member",
		LeafHost: "127.0.0.1", LeafPort: js.AnyPort, LeafAdvertise: advertise, StoreDir: brokertest.TempDir(t),
		StoreMaxBytes: brokertest.StoreMaxBytes, FleetAuth: leafFleetAuth()})
	if err != nil {
		t.Fatalf("start a member serving leaves: %v", err)
	}
	t.Cleanup(member.Shutdown)
	return member.LeafPort()
}
