package engine

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/configplane"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv/kvtest"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/linktest"
	qmem "github.com/crewlet/crewlet/internal/queue/memory"
)

// postureLinkRate is the pace the case holds a leaf's link to, each way: 640
// KiB a second, about twenty times the slowest a link is allowed. The case
// reads what the link carried, never how long it took, so the pace only has
// to be a real link's.
const postureLinkRate = 640 << 10

// A POSTURE ACROSS A SLOW LINK IS READ, NOT ASSUMED. Every probe and heartbeat
// reads the activation pointer; with the body in it, a node across a leaf's
// link read a company at its bound whole on every probe. Decided on what the
// link carried toward the node while the posture was read: the pointer, the
// status rows and the clock, and none of the body. That the read fits
// [ProbeReadBudget] on a real link is arithmetic, not this case's clock.
//
// Mutation: carry the body in the pointer again, and the link carries it.
func TestAPostureAcrossASlowLinkIsReadNotAssumed(t *testing.T) {
	t.Parallel()
	across := kvtest.SlowLeaf(t, postureLinkRate)
	_, cipher := testKeyring(t)
	at := time.Date(2026, 9, 2, 7, 0, 0, 0, time.UTC)
	r, err := (&Engine{cipher: cipher}).NewReconciler(t.Context(), ReconcilerOptions{
		Store: nodeStore(t), Fleet: across.Leaf, Queue: qmem.New(), NodeID: "node-a",
		Now: func() time.Time { return at },
	})
	if err != nil {
		t.Fatalf("NewReconciler: %v", err)
	}
	body := kvtest.AtTheBound(t, []byte(`{"name":"Acme"}`), 1<<10)
	if _, err := across.Member.Activate(brokertest.LargeWrite(t), coord.ActivationRequest{
		RevisionID: uuid.NewString(), Summary: "a company at its bound", Payload: body, At: at,
		Origin: coord.RevisionOrigin{Author: "maya", AuthorKind: iam.ActorHuman, Source: "api",
			CreatedAt: at.Add(-time.Hour)}}); err != nil {
		t.Fatalf("activate a body at its bound through the member: %v", err)
	}

	before := across.Link.Count(server.DEFAULT_GLOBAL_ACCOUNT, linktest.ToNode).Carried
	// THE POSTURE'S OWN READ, without the probe's budget: under a loaded
	// race build its hops across the rig cost seconds the link does not.
	view, err := r.view(t.Context())
	if err != nil {
		t.Fatalf("the posture across the leaf's link was not read: %v", err)
	}
	carried := across.Link.Count(server.DEFAULT_GLOBAL_ACCOUNT, linktest.ToNode).Carried - before
	if carried >= int64(len(body)) {
		t.Errorf("reading the posture carried %d bytes toward the node, the %d-byte body's worth",
			carried, len(body))
	}
	if got := configplane.DecidePosture(view); got != configplane.PostureWait {
		t.Errorf("a node that has not applied the epoch it just read concludes %s, want %s",
			got, configplane.PostureWait)
	}
}
