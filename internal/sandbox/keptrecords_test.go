package sandbox

import (
	"context"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/configplane"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// selfRecordingProvider is a [keepingProvider] whose cell records the boxes it
// keeps itself ([SelfRecording]), where every node reads them.
type selfRecordingProvider struct {
	*keepingProvider
	own       *keptStore
	activated time.Time
	// losses is why each box a turn left went once no record of it is left.
	losses map[string]executorkeep.BoxLoss
}

var _ SelfRecording = (*selfRecordingProvider)(nil)

func (p *selfRecordingProvider) KeptLoss(_ context.Context, turn string) (executorkeep.BoxLoss, error) {
	return p.losses[turn], nil
}

func (p *selfRecordingProvider) KeptRecords() KeptBoxes { return p.own }

func (p *selfRecordingProvider) TakeRecords() KeptBoxes { return p.own }

func (p *selfRecordingProvider) GiveBack(ctx context.Context, _, back KeptBox, _ string) error {
	back.TakenBy = ""
	return p.own.Keep(ctx, back)
}

func (p *selfRecordingProvider) Activated() time.Time { return p.activated }

// A BOX WHOSE CELL RECORDS IT ITSELF IS KEPT, FOUND, TAKEN AND DROPPED IN ITS
// CELL'S RECORDS, never the host's own: the turn's end names no node, since
// every node reaches it, and the next turn's take wins it there.
//
// Mutation: have recordsOf, keptOf or keptOn ignore a cell's own records, and
// the record lands in the host's own, the lead is unwritten, or the end names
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
			t.Fatalf("the host records %+v, want nothing of a box its cell records", records)
		}
		if on := rig.coordinator.keptOn(t.Context(), run); on != "" {
			t.Errorf("the kept turn's end names node %q, want none: every node reaches the box", on)
		}
		provider.hosts(box, "t2")
		if kept, err := rig.coordinator.KeepsBox(t.Context(), m,
			HostBox{SandboxID: box, TurnID: "t2", Placement: Direct}, PendingRun{}); err != nil || !kept {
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
		if _, gone := rig.coordinator.dropKept(t.Context(), rig.coordinator.mgr(), r, ""); !gone {
			t.Fatal("the kept box was not dropped")
		}
		if _, ok := own.record(box); ok {
			t.Error("a dropped box's record stayed in its cell's records")
		}
	})
}

// A CELL'S OWN RECORD IS DROPPED FOR A SETUP CHANGE ONLY BY A LATER REVISION'S
// KEY: every node watches the fleet's records, and one still on an older
// revision than the record's keeper makes another key for the same seat; its
// watch leaves the record waiting, as one on a later revision does where the
// key matches, and one on a later revision drops it where it differs.
//
// Mutation: drop the revision comparison in watchKept, or compare it the
// other way, and this goes red.
func TestACellsOwnRecordIsDroppedForASetupChangeOnlyByALaterRevision(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		own := newKeptStore()
		keptUnder := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
		rig, logbook, _, _, _, m := keepingNodeOf(t, 32<<30, func(p *keepingProvider) Provider {
			return &selfRecordingProvider{keepingProvider: p, own: own, activated: keptUnder.Add(-time.Hour)}
		})
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run := settled(rig, "t2")
		if !rig.coordinator.keepBox(t.Context(), run) {
			t.Fatal("the box was not kept")
		}
		logbook.endedTurn(t, "t2", "s-t2", "t2's")
		r, _ := own.record(run.SandboxID)
		rig.coordinator.kept.mu.Lock()
		launched := rig.coordinator.kept.keys[r.Handle]
		rig.coordinator.kept.mu.Unlock()
		if want := configplane.ActivationStamp(keptUnder.Add(-time.Hour)); launched.activated != want {
			t.Fatalf("the launch's key was made under %d, want its cell's revision %d", launched.activated, want)
		}
		r.activated = configplane.ActivationStamp(keptUnder)
		_ = own.Keep(t.Context(), r)
		for _, tc := range []struct {
			name    string
			under   time.Time
			key     string
			dropped bool
		}{
			{"an older revision's other key", keptUnder.Add(-time.Minute), r.SetupKey + "-changed", false},
			{"its own revision's other key", keptUnder, r.SetupKey + "-changed", false},
			{"a later revision's same key", keptUnder.Add(time.Hour), r.SetupKey, false},
			{"a later revision's other key", keptUnder.Add(time.Millisecond), r.SetupKey + "-changed", true},
		} {
			rig.coordinator.kept.mu.Lock()
			rig.coordinator.kept.keys[r.Handle] = launchKey{key: tc.key,
				activated: configplane.ActivationStamp(tc.under)}
			rig.coordinator.kept.mu.Unlock()
			rig.coordinator.WatchKept(t.Context())
			got, ok := own.record(run.SandboxID)
			if dropped := !ok || got.Gone == executorkeep.BoxMismatch; dropped != tc.dropped {
				t.Fatalf("with %s the record = %+v (%v): dropped %v, want %v", tc.name, got, ok, dropped,
					tc.dropped)
			}
		}
	})
}
