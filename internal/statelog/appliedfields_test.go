package statelog_test

import (
	"database/sql"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// appliedFields is the probe log's checkpoint's applied fields.
func appliedFields(t *testing.T, h *applyHarness) []string {
	t.Helper()
	cursors, err := statelog.Cursors(t.Context(), h.estate)
	if err != nil {
		t.Fatalf("read the checkpoint row: %v", err)
	}
	return cursors[probeStream].AppliedFields
}

// THE CHECKPOINT KEEPS EVERY FIELD ITS ROWS WERE APPLIED FROM — and not one of
// a record it could not read, or one a gate dropped, that wrote no row.
//
// A snapshot states them, and a joiner whose build does not read one refuses
// it: its rows would sit past a record the joiner cannot apply. So the set grows
// with every record applied (the live loop's, and a later build's reprocess of
// a retained record, which moves no checkpoint) and with nothing else, or a
// rolling upgrade's older nodes refuse every upgraded donor over records never
// applied.
func TestTheCheckpointKeepsTheFieldsItsRowsWereAppliedFrom(t *testing.T) {
	t.Parallel()
	h := newApplyHarness(t, probeDomain{})
	h.fetch.offer(1, env(1, "edit", "a", "op-1", nil))
	// NOT READ BY THIS BUILD, so retained: in no row yet.
	h.fetch.offer(2, env(2, "edit", "b", "op-2", needsLater))
	if err := h.run(2); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := appliedFields(t, h); len(got) != 0 {
		t.Fatalf("the checkpoint says its rows were applied from %q, want none — "+
			"the record at 2 was retained, not applied", got)
	}

	// THE UPGRADE applies it, without moving the checkpoint.
	h.upgrade(upgradedDomain{reads: needsLater})
	if err := h.boot(0); err != nil {
		t.Fatalf("the upgraded build's boot: %v", err)
	}
	if got := appliedFields(t, h); !slices.Equal(got, needsLater) {
		t.Fatalf("after the reprocess the checkpoint says %q, want %q — the rows "+
			"now hold a record only a build reading it can apply", got, needsLater)
	}

	// A LATER RECORD IN THE BASE FORMAT TAKES NOTHING BACK, and one needing
	// another field joins it.
	h.upgrade(upgradedDomain{reads: append(slices.Clone(needsLater), needsLatest...)})
	h.fetch.offer(3, env(3, "edit", "c", "op-3", nil))
	h.fetch.offer(4, env(4, "edit", "d", "op-4", needsLatest))
	if err := h.run(4); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got, want := appliedFields(t, h), []string{needsLater[0], needsLatest[0]}; !slices.Equal(got, want) {
		t.Fatalf("the checkpoint says %q, want both fields its rows were applied from: %q", got, want)
	}
}

// A GATED RECORD WROTE NO ROW, SO IT ADDS NOTHING.
func TestARecordAGateDroppedAddsNoAppliedField(t *testing.T) {
	t.Parallel()
	h := newApplyHarness(t, upgradedDomain{reads: needsLater})
	h.fetch.offer(1, env(1, "edit", "a", "op-1", nil))
	// A FIELD THIS BUILD READS, whose writer the domain's gate holds:
	// consumed, and written into no row.
	h.applier.mu.Lock()
	h.applier.gate, h.applier.gated[2] = statelog.ReasonEvicted, true
	h.applier.mu.Unlock()
	h.fetch.offer(2, env(2, "edit", "b", "op-2", needsLater))
	if err := h.run(2); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := appliedFields(t, h); len(got) != 0 {
		t.Fatalf("the checkpoint says %q, want none — the record needing it was "+
			"gated and wrote nothing", got)
	}
}

// A SNAPSHOT STATES WHAT ITS ROWS HOLD, NOT WHAT ITS DONOR'S BUILD COULD READ.
func TestASnapshotStatesTheFieldsItsRowsHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		applied string
		want    []string
	}{
		{"rows applied from the base format alone", `[]`, nil},
		{"rows applied from a field the build does not read", `["object.Later"]`, needsLater},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newSnapHarness(t)
			if err := h.estate.Tx(t.Context(), func(tx *sql.Tx) error {
				_, err := tx.ExecContext(t.Context(),
					`UPDATE statelog_cursor SET applied_fields = ?`, tc.applied)
				return err
			}); err != nil {
				t.Fatalf("stage the applied fields: %v", err)
			}
			m, err := h.snap.Take(t.Context())
			if err != nil {
				t.Fatalf("Take: %v", err)
			}
			if got := m.Domains["probe"].RecordFields; !slices.Equal(got, tc.want) {
				t.Fatalf("the manifest states the fields %q, want %q", got, tc.want)
			}
		})
	}
}
