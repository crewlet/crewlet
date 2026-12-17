package jobsupervisor_test

import (
	"os"
	"testing"

	"github.com/crewlet/crewlet/internal/jobsupervisor"
)

// TestMain runs this binary as the supervisor a case starts it as.
func TestMain(m *testing.M) {
	jobsupervisor.DispatchIfSupervisor()
	os.Exit(m.Run())
}
