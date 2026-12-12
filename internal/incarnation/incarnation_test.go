package incarnation_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/incarnation"
)

// AN INCARNATION NAMES ONE PROCESS, so a replacement process is never
// mistaken for its predecessor, which is what stops two engines holding one
// seat at the same fencing epoch.
func TestAnIncarnationIsUniquePerCall(t *testing.T) {
	t.Parallel()
	a, b := incarnation.New("node-0"), incarnation.New("node-0")
	if a == b {
		t.Fatal("two incarnations of one node must differ")
	}
	for _, got := range []string{a, b} {
		if !strings.HasPrefix(got, "node-0:") || incarnation.Node(got) != "node-0" {
			t.Fatalf("an incarnation must carry its node id: %q", got)
		}
	}
}

// AN INCARNATION SPLITS ONLY IN THE SHAPE New WRITES: every incarnation it
// mints splits back into its node and a boot, and a value with no separator
// or an empty node or boot is none, where Node would read "node-0" or
// "node-0:" as a boot of node-0.
//
// Mutation: Split answering ok for any node it cuts, red.
func TestAnIncarnationSplitsOnlyInTheShapeNewWrites(t *testing.T) {
	t.Parallel()
	minted := incarnation.New("node-0")
	if node, boot, ok := incarnation.Split(minted); !ok || node != "node-0" || minted != node+":"+boot {
		t.Errorf("Split(%q) = (%q, %q, %v), want node-0 and its boot", minted, node, boot, ok)
	}
	for _, malformed := range []string{"", "node-0", "node-0:", ":boot-1", ":"} {
		if _, _, ok := incarnation.Split(malformed); ok {
			t.Errorf("Split(%q) is ok, want it refused", malformed)
		}
	}
}
