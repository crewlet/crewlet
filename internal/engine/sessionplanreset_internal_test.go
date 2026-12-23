package engine

import (
	"fmt"
	"strings"
	"testing"

	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// THE RESET GATE WAITS FOR EVERY READER: a person's plan reset is recorded only
// once every node the executor log counts says it reads its record
// (executordomain.PlanResetNeeds), so no older applier defers it and holds the
// log back behind it. A reader that does not is named with what it lacks; one
// that has not said is unknown, never past it; the capture stamps a take's gate
// also reads decide nothing here.
//
// Mutation: gate on another record's field, read one that has not said as reading it, or
// answer whatever the readers say, and a case goes red.
func TestTheResetGateWaitsForEveryReader(t *testing.T) {
	t.Parallel()
	reset := executordomain.PlanResetNeeds()
	data, seats := placement.Roles(placement.RoleData, placement.RoleSeats), placement.Roles(placement.RoleSeats)
	for name, tc := range map[string]struct {
		rows      []fieldReader
		seatStamp int
		want      string
	}{
		"every log reader reads it": {rows: []fieldReader{mediaRow("data-a", reset),
			mediaRow("data-b", readsAll())}, seatStamp: sandbox.MediaStampVersion},
		"every log reader reads it, a stamp reader below the media's": {rows: []fieldReader{
			mediaRow("data-a", reset), mediaRow("data-b", reset)}},
		"a log reader that reads all but it": {rows: []fieldReader{mediaRow("data-a", reset),
			mediaRow("data-b", readsWithout(reset...))}, seatStamp: sandbox.MediaStampVersion,
			want: fmt.Sprintf("node data-b does not read %q", reset[0])},
		"a log reader that has not said": {rows: []fieldReader{mediaRow("data-a", reset),
			mediaRow("data-b", nil)}, seatStamp: sandbox.MediaStampVersion, want: "node data-b has not said"},
		"a live log reader with no row": {rows: []fieldReader{mediaRow("data-a", reset)},
			seatStamp: sandbox.MediaStampVersion, want: "node data-b has not said"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet, leases := &rosterFleet{memoryFleet: coordmemory.NewFleet()}, coordmemory.New()
			for _, row := range tc.rows {
				row.join(t, fleet)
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
