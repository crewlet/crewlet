package coord_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
)

// AN ENTRY IS FOUND UNDER WHAT IT SAYS: a key's own under the key's name, and a use under its number.
func TestAFleetKeysEntryIsKeptUnderItsName(t *testing.T) {
	t.Parallel()
	for want, k := range map[string]coord.FleetKey{
		"0a1b2c3d4e5f": {ID: "0a1b2c3d4e5f"},
		"use-1":        {ID: "0a1b2c3d4e5f", Use: 1},
		"use-120":      {ID: "0a1b2c3d4e5f", Use: 120},
	} {
		if name, ok := coord.FleetKeyNameOf(coord.FleetKeyKey(k.Name())); name != want || !ok {
			t.Errorf("use %d of %s is kept under %q (%v), want %q", k.Use, k.ID, name, ok, want)
		}
	}
	for _, name := range []string{"the-first-key", "use-", "use-0", "use--1", "use-01", "use-one", "1"} {
		if _, ok := coord.FleetKeyNameOf(coord.FleetKeyKey(name)); ok {
			t.Errorf("%q names an entry of the fleet's keys", name)
		}
	}
	if _, ok := coord.FleetKeyNameOf(coord.DocumentKey("another_class", "use-1")); ok {
		t.Error("a key of another class names an entry of the fleet's keys")
	}
}
