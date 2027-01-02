package statelog

import (
	"slices"
	"strings"
	"testing"
)

// WHAT A REANCHOR HERE GIVES UP ONCE A NODE IS EVICTED IS SAID OF THAT NODE ALONE, with whoever else has to be evicted for it, and apart from
// what goes with the eviction itself. Nothing is said where no reanchor waits for the node, or where one gives nothing up.
//
// Mutations: say it of any node; name only the one that is asked about; keep what the log lost in it; say it though nothing goes.
func TestWhatAReanchorGivesUpOnceANodeIsEvicted(t *testing.T) {
	t.Parallel()
	lost := []GoesToo{{LostRecord: LostRecord{Held: HeldRecord{Seq: 9}}}}
	held := SkippedRecords{Records: 3, Writers: []string{"node-b"}, Newest: &TailRecord{Seq: 41}}
	in := ReanchorInputs{Node: "node-a", Stream: "LOG", ClaimsIdentity: true, ReanchoredPeers: []string{"node-b", "node-d"},
		AfterEviction: VoidedBy{SkippedRecords: held, Lost: lost}}
	then := in.ReanchorOnce("node-b")
	if then == nil || len(then.Void.Lost) > 0 || then.Void.Records != 3 || !slices.Equal(then.Evicts, in.ReanchoredPeers) {
		t.Fatalf("once node-b is evicted it gives up %+v, want the three records that the log holds", then)
	}
	said := then.String()
	for _, want := range []string{`Once "node-b" and "node-d" are evicted, a re-anchor of LOG on "node-a" gives up 3 records that the log holds`, "up to record 41. The eviction itself gives up none"} {
		if !strings.Contains(said, want) {
			t.Errorf("it says %q, want %q", said, want)
		}
	}
	if other := in.ReanchorOnce("node-c"); other != nil {
		t.Errorf("of a node that it doesn't wait for it says %q", other)
	}
	in.AfterEviction = VoidedBy{Lost: lost}
	if nothing := in.ReanchorOnce("node-b"); nothing != nil {
		t.Errorf("where the log holds nothing that goes it says %q", nothing)
	}
	in.AfterEviction = VoidedBy{Uncounted: true}
	if uncounted := in.ReanchorOnce("node-b"); uncounted == nil || !strings.Contains(uncounted.String(), "isn't counted yet") {
		t.Errorf("where that isn't counted it says %v, want so", uncounted)
	}
}
