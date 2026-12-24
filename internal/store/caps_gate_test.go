package store

import (
	"slices"
	"testing"
)

// A CAPABILITY IS USABLE, GATED OR ABSENT, never two of them: a reading that
// claimed one was reachable AND behind a flag is what [Capabilities]' boolean
// and its Gated list exist to tell apart.
func TestACapabilityIsUsableGatedOrAbsent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		got    gateOutcome
		usable bool
		gated  bool
	}{
		{name: "usable is neither gated nor absent", got: gateUsable, usable: true},
		{name: "behind the flag is gated, not usable", got: gateBehind, gated: true},
		{name: "absent is neither", got: gateAbsent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var caps Capabilities
			if got := record(&caps, capFullText, tc.got); got != tc.usable {
				t.Errorf("usable = %v, want %v", got, tc.usable)
			}
			marked := len(caps.Gated) == 1 && caps.Gated[0] == capFullText.Name
			if marked != tc.gated {
				t.Errorf("gated = %v (%v), want %v", marked, caps.Gated, tc.gated)
			}
		})
	}
}

// THE GATED LIST IS SORTED, whatever order the probes ran in, so a log line and
// the capability matrix can compare it whole.
func TestTheGatedListIsSorted(t *testing.T) {
	t.Parallel()
	var caps Capabilities
	record(&caps, capWithoutRowid, gateBehind)
	record(&caps, capFullText, gateBehind)
	want := []string{capFullText.Name, capWithoutRowid.Name}
	if !slices.Equal(caps.Gated, want) {
		t.Errorf("gated = %v, want %v", caps.Gated, want)
	}
}
