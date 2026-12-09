package engine

import (
	"testing"

	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// EACH SIGNED CHANNEL'S GUARDS COUNT INTO THAT CHANNEL'S GAUGE: every guard a
// channel binds moves one reading, so two guards on one channel read their
// sum and another channel's guards read apart.
//
// Mutation: idsHeld drops the channel attribute: both channels share one
// series, red.
func TestEachSignedChannelsGuardsCountIntoItsOwnGauge(t *testing.T) {
	t.Parallel()
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	meter := idsHeld(rec)
	first, second := meter("estate"), meter("estate")
	first(3)
	second(4)
	second(-2)
	meter("code.search")(1)
	got := map[string]float64{}
	for _, s := range rec.Read() {
		if s.Name == metrics.SignedaskIDsHeld {
			got[s.Attrs["channel"]] = s.Value
		}
	}
	if got["estate"] != 5 || got["code.search"] != 1 || len(got) != 2 {
		t.Errorf("ids_held reads %v, want estate 5 and code.search 1", got)
	}
}
