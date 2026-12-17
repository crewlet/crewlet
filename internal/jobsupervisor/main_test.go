package jobsupervisor_test

import (
	"os"
	"os/signal"
	"testing"

	"github.com/crewlet/crewlet/internal/jobsupervisor"
)

// undispatchedEnv starts this binary as one that dispatches no supervisor: it
// exits, or holds on, at once, as a suite run in a supervisor's place would in
// its own time.
const undispatchedEnv = "CREWLET_TEST_UNDISPATCHED"

// TestMain runs this binary as the supervisor a case starts it as.
func TestMain(m *testing.M) {
	switch os.Getenv(undispatchedEnv) {
	case "exits":
		os.Exit(0)
	case "holds on":
		never := make(chan os.Signal, 1)
		signal.Notify(never, os.Interrupt)
		<-never
	}
	jobsupervisor.DispatchIfSupervisor()
	os.Exit(m.Run())
}
