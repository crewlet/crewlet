package integration

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
)

// connecting is a loop over this build's surfaces and the connections of names
// at each tick, each with the row's own when it is no longer among them.
func connecting(t *testing.T, now time.Time, store Store, connected func() []Registration, regs ...Registration) *Worker {
	t.Helper()
	w, err := New(Options{
		Registrations: regs, Store: store,
		Connections: func(recorded []State) []Registration {
			out := connected()
			for _, state := range recorded {
				if state.Module != "" && !slices.ContainsFunc(out, func(r Registration) bool { return r.kind() == state.Kind }) {
					out = append(out, Registration{
						Reconciler: &fakeReconciler{kind: state.Kind, err: ErrNotConfigured}, Module: state.Module,
					})
				}
			}
			return out
		},
		Now:    func() time.Time { return now },
		Spread: func(d time.Duration) time.Duration { return d },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return w
}

// A CONNECTION IS CONVERGED FROM THE TICK IT IS THERE, with no restart, and its
// row goes with it: the row says it is a connection's, so nobody takes it for a
// surface a newer build has.
func TestAConnectionIsConvergedWhileItIsThere(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	r := &fakeReconciler{kind: "stripe_eu"}
	var connected []Registration
	store := newStore(State{Kind: "newer", Report: Report{Phase: PhaseReady}})
	w := connecting(t, now, store, func() []Registration { return slices.Clone(connected) })

	w.Tick(context.Background())
	if store.has("stripe_eu") {
		t.Fatal("a connection nobody made has a row")
	}
	connected = []Registration{{Reconciler: r, Module: "stripe"}}
	w.Tick(context.Background())
	if row := store.get(t, "stripe_eu"); r.count() != 1 || row.Module != "stripe" || row.Report.Phase != PhaseReady {
		t.Errorf("%d passes left the row %+v", r.count(), row)
	}
	connected = nil
	w.Refresh("stripe_eu")
	w.Tick(context.Background())
	if store.has("stripe_eu") || !store.has("newer") {
		t.Errorf("the rows left are %+v", store.rows)
	}
}

// A CONNECTION CALLED WHAT THIS BUILD HAS ITSELF IS NOT LOOKED AT: the document
// refuses that name, and two passes over one row would each undo the other.
func TestAConnectionNeverTakesABuiltInsPlace(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	own, other := &fakeReconciler{kind: KindConfluence}, &fakeReconciler{kind: KindConfluence}
	store := newStore()
	connecting(t, now, store, func() []Registration {
		return []Registration{{Reconciler: other, Module: "confluence"}}
	}, Registration{Reconciler: own}).Tick(context.Background())
	if row := store.get(t, KindConfluence); own.count() != 1 || other.count() != 0 || row.Module != "" {
		t.Errorf("the build's own ran %d times and the module's %d, leaving %+v", own.count(), other.count(), row)
	}
}

// A DISCONNECT OF A CONNECTION IS CARRIED OUT by the loop, as any other's.
func TestAConnectionsDisconnectIsCarriedOut(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	r, d := &fakeReconciler{kind: "stripe"}, &fakeDisconnector{}
	store := newStore(AskTeardown(State{Module: "stripe"}, "stripe", false, iam.Actor{Name: "ana.admin", Kind: iam.ActorOperator}))
	connecting(t, now, store, func() []Registration {
		return []Registration{{Reconciler: r, Disconnector: d, Module: "stripe"}}
	}).Tick(context.Background())
	if r.count() != 0 || d.count() != 1 || store.has("stripe") {
		t.Errorf("it converged %d times and disconnected %d, leaving %+v", r.count(), d.count(), store.rows)
	}
}

// CONNECTIONS ALONE ARE A REASON TO LOOK, and need somewhere to say it.
func TestALoopOfConnectionsAloneRuns(t *testing.T) {
	r := &fakeReconciler{kind: "stripe"}
	connected := func([]State) []Registration { return []Registration{{Reconciler: r, Module: "stripe"}} }
	if _, err := New(Options{Connections: connected}); err == nil {
		t.Error("connections were taken with nowhere to record what they find")
	}
	w, err := New(Options{Connections: connected, Store: newStore()})
	if err != nil {
		t.Fatal(err)
	}
	w.Start(t.Context())
	defer w.Stop()
	waitForPasses(t, r, 1)
}
