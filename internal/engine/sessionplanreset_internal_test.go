package engine

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// THE RESET GATE WAITS FOR EVERY READER: a person's plan reset is recorded only
// once every node the executor log counts reads its record
// (executordomain.PlanResetRecordVersion), so no older applier defers it and
// holds the log back behind it. A reader below it is named with its version; one
// that has not said is unknown, never past it; the capture stamps a take's gate
// also reads decide nothing here.
//
// Mutation: gate on the version before, read a reader at zero as reading it, or
// answer whatever the readers say, and a case goes red.
func TestTheResetGateWaitsForEveryReader(t *testing.T) {
	t.Parallel()
	reset := executordomain.PlanResetRecordVersion
	data, seats := placement.Roles(placement.RoleData, placement.RoleSeats), placement.Roles(placement.RoleSeats)
	for name, tc := range map[string]struct {
		rows      []coord.NodePositions
		seatStamp int
		want      string
	}{
		"every log reader at the version": {rows: []coord.NodePositions{mediaRow("data-a", reset),
			mediaRow("data-b", reset+1)}, seatStamp: sandbox.MediaStampVersion},
		"every log reader at it, a stamp reader below the media's": {rows: []coord.NodePositions{
			mediaRow("data-a", reset), mediaRow("data-b", reset)}},
		"a log reader at the version before": {rows: []coord.NodePositions{mediaRow("data-a", reset),
			mediaRow("data-b", reset-1)}, seatStamp: sandbox.MediaStampVersion,
			want: "node data-b reads the executor log to record version"},
		"a log reader that has not said": {rows: []coord.NodePositions{mediaRow("data-a", reset)},
			seatStamp: sandbox.MediaStampVersion, want: "node data-b has not said"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet, leases := &rosterFleet{memoryFleet: coordmemory.NewFleet()}, coordmemory.New()
			for _, row := range tc.rows {
				if err := fleet.PutPositions(t.Context(), row); err != nil {
					t.Fatal(err)
				}
			}
			sayStamp(t, leases, "data-a", data, sandbox.MediaStampVersion)
			sayStamp(t, leases, "data-b", data, sandbox.MediaStampVersion)
			sayStamp(t, leases, "seats-c", seats, tc.seatStamp)
			e := mediaNode(t, fleet, leases)
			e.backends.Fleet = mediaFleet{rosterFleet: fleet}
			got := e.planResetReaders(t.Context())
			if (got == "") != (tc.want == "") || !strings.Contains(got, tc.want) {
				t.Errorf("the reset gate answers %q, want %q", got, tc.want)
			}
		})
	}
}
