package sandbox_test

import (
	"fmt"
	"log/slog"
	"testing"

	"k8s.io/klog/v2"

	"github.com/crewlet/crewlet/internal/logging"
)

// klogAsLoaded is the logger client-go is handed once internal/sandbox is
// loaded: a variable of this package is set after that and before any test runs.
var klogAsLoaded = klog.Background()

// CLIENT-GO LOGS TO THE ENGINE'S LOG BEFORE ANYTHING RUNS: klog keeps one logger
// for the process and sets it with no lock, so one set as the first client is made
// races with whatever else of client-go is at work by then.
//
// Mutation: set it as a client is made, and this fails.
func TestClientGoLogsToTheEnginesLogBeforeAnythingRuns(t *testing.T) {
	t.Parallel()
	sink, ok := klogAsLoaded.GetSink().(interface{ GetUnderlying() slog.Handler })
	if !ok {
		t.Fatalf("client-go logs through a %T as the package loads, want the engine's log",
			klogAsLoaded.GetSink())
	}
	got, want := fmt.Sprintf("%T", sink.GetUnderlying()), fmt.Sprintf("%T", logging.Get("sandbox").Handler())
	if got != want {
		t.Errorf("client-go logs through a %s as the package loads, want the engine's %s", got, want)
	}
}
