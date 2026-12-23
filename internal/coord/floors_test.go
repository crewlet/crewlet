package coord_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// A FLOOR MAY NOT LICENSE A PURGE PAST WHAT IT TELLS ITS READERS.
//
// Write fences read Floor to decide what may be gone, so a row whose TrimTo is
// above its Floor licenses removing records the fences are told are held,
// clearing a node the purge leaves below the log to publish at an expectation
// of zero. The register refuses the combination, so neither half can drift.
func TestAFloorThatLicensesPastItselfIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		row     coord.TrimFloor
		refused bool
	}{
		"an advancing tick at its own floor": {
			row: coord.TrimFloor{Domain: "tracker", TrimTo: 900, Floor: 900}},
		"a blocked tick carrying an earlier floor": {
			row: coord.TrimFloor{Domain: "tracker", BlockedBy: "backup_floor", Floor: 900}},
		"a conclusion below the floor it carries": {
			row: coord.TrimFloor{Domain: "tracker", TrimTo: 300, Floor: 900}},
		"a licence past the floor": {
			row: coord.TrimFloor{Domain: "tracker", TrimTo: 901, Floor: 900}, refused: true},
		"records removed of a stream it names": {
			row: coord.TrimFloor{Domain: "usage", TrimTo: 900, Floor: 900, Removed: 900, RemovedFrom: time.Unix(1, 0)}},
		"a stream nothing was removed of": {
			row: coord.TrimFloor{Domain: "usage", BlockedBy: "backup_floor", Floor: 900, RemovedFrom: time.Unix(1, 0)}},
		"records removed of no stream": {
			row: coord.TrimFloor{Domain: "usage", TrimTo: 900, Floor: 900, Removed: 900}, refused: true},
		"the newest record removed of some": {
			row: coord.TrimFloor{Domain: "usage", TrimTo: 900, Floor: 900, Removed: 900, RemovedFrom: time.Unix(1, 0), RemovedAt: time.Unix(2, 0)}},
		"the newest record removed of none": {
			row: coord.TrimFloor{Domain: "usage", BlockedBy: "backup_floor", Floor: 900, RemovedFrom: time.Unix(1, 0), RemovedAt: time.Unix(2, 0)}, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := tc.row.Validate(); (err != nil) != tc.refused {
				t.Fatalf("Validate = %v, want refused=%v", err, tc.refused)
			}
		})
	}
}

// THE FLOOR TRAVELS UNDER ITS OWN KEY beside the conclusion: every build in a
// rolling upgrade shares the register, and a field lost in the round trip
// reads as zero, the one value a write fence must never be handed.
func TestTheFloorAndTheConclusionRoundTripSeparately(t *testing.T) {
	t.Parallel()
	row := coord.TrimFloor{Domain: "tracker", Generation: 2, TrimTo: 300, Floor: 900}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(raw), `"floor":900`) ||
		!strings.Contains(string(raw), `"trim_to":300`) {
		t.Fatalf("the row encodes as %s, want both `floor` and `trim_to`", raw)
	}
	var back coord.TrimFloor
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if back.Floor != 900 || back.TrimTo != 300 {
		t.Fatalf("round trip = floor %d, trim_to %d, want 900 and 300",
			back.Floor, back.TrimTo)
	}
}
