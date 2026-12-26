package settingsfile

import (
	"os"
	"path/filepath"
	"testing"
)

// WHAT WAS MOUNTED RIGHT WHERE A FILE LIES is told from a file in a mounted folder.
//
// Mutation: call everything a mount, or nothing.
func TestAMountIsToldFromWhatIsInOne(t *testing.T) {
	t.Parallel()
	in := filepath.Join(t.TempDir(), "crewlet.yaml")
	if err := os.WriteFile(in, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !mountedAlone("/proc") || mountedAlone("/proc/version") || mountedAlone(in) {
		t.Errorf("mounted: /proc %t, /proc/version %t, a file of its own %t, want only the first",
			mountedAlone("/proc"), mountedAlone("/proc/version"), mountedAlone(in))
	}
}
