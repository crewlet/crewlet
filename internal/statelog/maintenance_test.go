package statelog_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// NO MODE BUT THE NORMAL ONE PUBLISHES, which is what every gate that asks a node's mode goes by.
func TestNoModeButNormalPublishes(t *testing.T) {
	t.Parallel()
	for _, mode := range statelog.MaintenanceModes {
		if got, want := mode.Publishes(), mode == statelog.ModeNormal; got != want {
			t.Errorf("mode %q publishes = %v, want %v", mode, got, want)
		}
	}
}
