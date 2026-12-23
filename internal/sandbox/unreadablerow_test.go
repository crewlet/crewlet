package sandbox

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/coord/kv/kvtest"
)

// NO BOX GOES ON A ROW NOBODY COULD READ. A server that can't open its files for a
// moment answers "no message" for a run it still holds; read as "this run is
// gone", the kept-box watch and the host's sweep each kill the box a turn is
// working in, with whatever it had not pushed. On a real broker, since the answer
// is the server's own.
//
// Mutation: answer a read that finds nothing with no question to the index
// (jsapi's Leader), and both boxes are killed.
func TestNoBoxGoesOnARowTheServerCouldNotRead(t *testing.T) {
	t.Parallel()
	waiterOf := func(t *testing.T, rig *coordRig, m *Manager) *Waiter {
		t.Helper()
		waiter, err := NewWaiter(WaiterOptions{Fleet: fleetOf(nil), Queue: rig.queue, Pending: rig.coordinator.pending,
			Manager: func() *Manager { return m }, Kept: rig.coordinator,
			Readings: nodeReadings(t, func() *Manager { return m })})
		if err != nil {
			t.Fatalf("NewWaiter: %v", err)
		}
		return waiter
	}
	for name, pass := range map[string]func(*testing.T, *coordRig, *Manager){
		"the kept-box watch": func(t *testing.T, rig *coordRig, _ *Manager) { rig.coordinator.WatchKept(t.Context()) },
		"the host's sweep": func(t *testing.T, rig *coordRig, m *Manager) {
			waiterOf(t, rig, m).sweep(t.Context(), m, nil, "")
		},
		// THE LISTING TOO: what its consumer could not deliver is asked for by
		// key, and a key that can't be read fails the listing.
		"the waiter's whole pass": func(t *testing.T, rig *coordRig, m *Manager) {
			r, err := waiterOf(t, rig, m).pass(t.Context())
			if err != nil {
				return // nothing was decided on a listing nobody could read
			}
			r.tasks.Wait()
			t.Error("a listing short of a run the server holds was answered as whole")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			provider, kept := newKeepingProvider(rig.provider), newKeptStore()
			m, err := NewManager(ManagerOptions{Providers: map[Placement]Provider{Direct: provider},
				Runners: map[string]Runner{"claude-code": rig.runner}, KeptBoxesMaxBytes: 32 << 30, KeptBoxes: kept})
			if err != nil {
				t.Fatalf("NewManager: %v", err)
			}
			rig.coordinator.SetManager(m)
			rig.coordinator.kept.heads, rig.coordinator.kept.meter = headsSpy{}, &keptMeterSpy{}
			run := rig.launch("t2")
			provider.hosts(run.SandboxID, "t2")
			// AS A TAKE RECORDS IT: the turn t2 works in the box t1 left.
			if name == "the kept-box watch" {
				if err := kept.Keep(t.Context(), KeptBox{Box: run.SandboxID, Handle: "swe", Turn: "t1",
					Placement: Direct, TakenBy: "t2"}); err != nil {
					t.Fatalf("Keep: %v", err)
				}
			}
			row, ok, err := rig.pending.runs.SandboxRun(t.Context(), "t2")
			if err != nil || !ok {
				t.Fatalf("the launched run's row = %v, %v", ok, err)
			}
			store, mend := kvtest.Unreadable(t, kvtest.Runs, func(f *kv.FleetStore) {
				if made, err := f.CreateSandboxRun(t.Context(), "t2", row.Value, nil); err != nil || !made {
					t.Fatalf("CreateSandboxRun = %v, %v", made, err)
				}
			})
			rig.coordinator.pending = NewCoordStore(store, fleetOf(nil))

			pass(t, rig, m)
			if slices.Contains(provider.KilledIDs(), run.SandboxID) {
				t.Errorf("the box of a turn at work was killed on a row the server could not read")
			}
			mend()
			if got, found, err := rig.coordinator.pending.Get(t.Context(), "t2"); err != nil || !found ||
				got.SandboxID != run.SandboxID {
				t.Errorf("the row once its file opens = box %q, %v, %v; want %q", got.SandboxID, found, err, run.SandboxID)
			}
		})
	}
}
