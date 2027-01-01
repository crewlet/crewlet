package kv

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// A NODE THAT A RESTORE LEAVES OUT IS WHERE NO SEAT WAS: each that was last on it
// is free of it, held or not, and nothing else changes. A token that a holder of the
// seat still has stays below the next one's, a seat of another node keeps its own, and
// so does what is no seat. Where nothing was ever claimed it makes no bucket.
//
// Mutations: forget every node, or none; delete the record, or start its counter anew;
// take the names of the nodes' own leases too; make the bucket.
func TestANodeThatIsLeftOutIsWhereNoSeatWas(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	js := jsOf(embeddedNATS(t))
	gone := func(node string) bool { return node == "gone" }
	if err := ForgetPlacements(ctx, js, "absent", false, gone); err != nil {
		t.Fatalf("with no bucket: %v", err)
	}
	for name := range js.StreamNames(ctx).Name() {
		t.Errorf("with no bucket it made %s", name)
	}

	const prefix = "placements"
	s := openStoreAt(t, js, InProcess, time.Minute, prefix)
	claims := func(resource, node, owner string) *coord.Lease {
		t.Helper()
		lease, refusal, err := s.TryAcquire(ctx, resource, coord.AcquireOptions{Owner: owner, Preferred: node, TTL: time.Minute})
		if err != nil || lease == nil {
			t.Fatalf("acquire %s: %v (%v)", resource, err, refusal)
		}
		return lease
	}
	held, let, other := coord.ClassSeat.Resource("held"), coord.ClassSeat.Resource("let-go"), coord.ClassSeat.Resource("other")
	claims(held, "gone", "gone:1")
	was := claims(let, "gone", "gone:1")
	if _, err := s.Release(ctx, let, was.Owner, was.Epoch); err != nil {
		t.Fatal(err)
	}
	ahead := was.Epoch + time.Hour.Milliseconds() // As after a clock that ran ahead: the time alone gives no token above it.
	if _, err := s.counter.Floor(ctx, let, ahead); err != nil {
		t.Fatal(err)
	}
	claims(other, "stays", "stays:1")
	claims(coord.NodeResource("gone"), "gone", "gone:1")

	var asked []string
	if err := ForgetPlacements(ctx, js, prefix, false, func(node string) bool {
		asked = append(asked, node)
		return gone(node)
	}); err != nil {
		t.Fatalf("ForgetPlacements: %v", err)
	}
	if slices.Sort(asked); !slices.Equal(asked, []string{"gone", "gone", "stays"}) {
		t.Errorf("it is asked about %q, want the node of each seat", asked)
	}
	for class, want := range map[coord.Class]map[string]string{
		coord.ClassSeat: {other: "stays"}, coord.ClassNode: {coord.NodeResource("gone"): "gone"}} {
		if last, err := s.PreferredNodes(ctx, class); err != nil || !maps.Equal(last, want) {
			t.Errorf("of class %s the last nodes are %v (%v), want %v", class, last, err, want)
		}
	}
	if next := claims(let, "stays", "stays:1"); next.Epoch <= ahead {
		t.Errorf("the next token is %d, want one above %d, which a run of the seat may still show", next.Epoch, ahead)
	}
}
