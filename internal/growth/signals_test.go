package growth_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/growth"
)

// A DEPRECATION STANDS FOR A DAY AFTER THE VENDOR LAST SAID IT, keyed by its
// product and version, and a node keeps the MaxSignals heard last, their names
// bounded, so its status record stays within its bound.
//
// Mutation: never age a deprecation out and a vendor that withdrew it is
// announced for ever; drop the trim and a vendor naming a version per call
// grows the record without bound.
func TestADeprecationStandsADayAfterItWasLastHeard(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	s := growth.NewSignals(func() time.Time { return at })
	retires := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	s.Deprecated("metaads", "v23.0", retires)
	at = at.Add(growth.DeprecationLife)
	if d := s.Snapshot(); len(d) != 1 || !d[0].Retires.Equal(retires) || d[0].Version != "v23.0" {
		t.Fatalf("a deprecation heard a day ago stands as %+v", d)
	}
	at = at.Add(time.Second)
	if d := s.Snapshot(); len(d) != 0 {
		t.Errorf("a deprecation not heard for over a day stands as %+v", d)
	}
	for i := range growth.MaxSignals + 5 {
		at = at.Add(time.Second)
		s.Deprecated("metaads", fmt.Sprintf("v%02d", i)+strings.Repeat("x", 2*growth.MaxSignalTextBytes), time.Time{})
	}
	d := s.Snapshot()
	if len(d) != growth.MaxSignals || !strings.HasPrefix(d[0].Version, "v05") {
		t.Fatalf("a node keeps %d deprecations from %+v, want the last %d", len(d), d[:1], growth.MaxSignals)
	}
	if len(d[0].Version) > growth.MaxSignalTextBytes {
		t.Errorf("a version of %d bytes is kept", len(d[0].Version))
	}
}
