package sandbox

import (
	"testing"
)

// selfRecordingProvider is a [keepingProvider] whose cell records the boxes it
// keeps itself ([selfRecording]), where every node reads them.
type selfRecordingProvider struct {
	*keepingProvider
	own *keptStore
}

func (p *selfRecordingProvider) KeptRecords() KeptBoxes { return p.own }

// A BOX WHOSE CELL RECORDS IT ITSELF IS KEPT, FOUND, TAKEN AND DROPPED IN ITS
// CELL'S RECORDS, never the node's file: the turn's end names no node, since
// every node reaches it, and the next turn's take wins it there.
//
// Mutation: have recordsOf, keptOf or keptOn ignore a cell's own records, and
// the record lands in the node's file, the lead is unwritten, or the end names
// this node.
func TestABoxWhoseCellRecordsItIsKeptAndTakenInItsCellsRecords(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		own := newKeptStore()
		rig, logbook, provider, node, _, m := keepingNodeOf(t, 32<<30, func(p *keepingProvider) Provider {
			return &selfRecordingProvider{keepingProvider: p, own: own}
		})
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run0 := rig.get("t2")
		if stamped, err := rig.pending.StampCapture(t.Context(), "t2",
			SessionCapture{LaunchSeq: run0.LaunchSeq, CaptureSeq: 1, Launch: run0.LaunchID,
				State: CaptureLanded, Final: true}); err != nil || !stamped {
			t.Fatalf("StampCapture = %v, %v", stamped, err)
		}
		run := rig.get("t2")
		box := run.SandboxID
		if !rig.coordinator.settleNoted(t.Context(), run, nil) || !rig.gone("t2") {
			t.Fatal("the turn's settled ending did not finish")
		}
		if r, ok := own.record(box); !ok || r.Turn != "t2" || !r.waiting() {
			t.Fatalf("the cell's own record of the kept box = %+v (%v)", r, ok)
		}
		if records, _ := node.List(t.Context()); len(records) != 0 {
			t.Fatalf("the node's file records %+v, want nothing of a box its cell records", records)
		}
		if on := rig.coordinator.keptOn(t.Context(), run); on != "" {
			t.Errorf("the kept turn's end names node %q, want none: every node reaches the box", on)
		}
		provider.hosts(box, "t2")
		if kept, err := rig.coordinator.KeepsBox(t.Context(),
			HostBox{SandboxID: box, TurnID: "t2", Placement: Direct}); err != nil || !kept {
			t.Fatalf("KeepsBox = %v, %v; want the kept box held from the sweeps", kept, err)
		}

		launchBase(t, rig, m, logbook, "t3", logbook.endedTurn(t, "t2", "s-t2", "t2's"), nil)
		if got := rig.get("t3").SandboxID; got != box {
			t.Fatalf("the next turn ran in %s, want the kept box %s", got, box)
		}
		r, _ := own.record(box)
		if r.TakenBy != "t3" {
			t.Fatalf("the cell's record names taker %q, want t3", r.TakenBy)
		}
		if !rig.coordinator.dropKept(t.Context(), r, "") {
			t.Fatal("the kept box was not dropped")
		}
		if _, ok := own.record(box); ok {
			t.Error("a dropped box's record stayed in its cell's records")
		}
	})
}
