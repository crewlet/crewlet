package kv_test

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/coord/kv/kvtest"
)

// A RECORD THE SERVER HOLDS AND CANNOT READ IS UNKNOWN, never absent, asked for by
// its key or listed: the server answers "no message" for it, and a pass over the
// bucket delivers nothing of it and still ends. A key nobody wrote is absent as
// ever, and a create of one the store holds is never answered as made.
//
// Mutation: take the leader's "no message" for an answer ([jsapi.Leader.Confirm]), and
// the record reads as absent and the listing as empty.
func TestARecordTheServerCannotReadIsUnknown(t *testing.T) {
	t.Parallel()
	store, mend := kvtest.Unreadable(t, kvtest.Runs, func(f *kv.FleetStore) {
		for _, turn := range []string{"t1", "t2"} {
			if made, err := f.CreateSandboxRun(t.Context(), turn, []byte(`{"turn_id":"`+turn+`"}`), nil); err != nil || !made {
				t.Fatalf("CreateSandboxRun(%s) = %v, %v", turn, made, err)
			}
		}
	})
	if rec, found, err := store.SandboxRun(t.Context(), "t1"); !errors.Is(err, coord.ErrUnavailable) || found {
		t.Errorf("a record the server cannot read = %q, %v, %v; want ErrUnavailable", rec.Value, found, err)
	}
	if runs, err := store.SandboxRuns(t.Context()); !errors.Is(err, coord.ErrUnavailable) {
		t.Errorf("a listing of two records the server cannot read = %d of them, %v; want ErrUnavailable", len(runs), err)
	}
	if _, found, err := store.SandboxRun(t.Context(), "never"); err != nil || found {
		t.Errorf("a record nobody wrote = %v, %v; want it absent", found, err)
	}
	if made, _ := store.CreateSandboxRun(t.Context(), "t1", []byte(`{}`), nil); made {
		t.Error("a create of a record the store holds was answered as made")
	}
	mend()
	if rec, found, err := store.SandboxRun(t.Context(), "t1"); err != nil || !found || string(rec.Value) != `{"turn_id":"t1"}` {
		t.Errorf("the record once its file opens = %q, %v, %v; want it as written", rec.Value, found, err)
	}
	if runs, err := store.SandboxRuns(t.Context()); err != nil || len(runs) != 2 {
		t.Errorf("the listing once its files open = %d records, %v; want both", len(runs), err)
	}
}
