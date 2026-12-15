package kubetest

import (
	"os"
	"testing"
)

// TestMain runs the test binary as a pod's reaper where the suite started it
// as one ([RunReaper]).
func TestMain(m *testing.M) {
	RunReaper()
	os.Exit(m.Run())
}
