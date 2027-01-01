package speech

import (
	"os"
	"testing"
)

// dispatchProbing runs this process as a worker that tries its own walls, if it
// was started as one, on a platform that has them.
var dispatchProbing = func() {}

func TestMain(m *testing.M) {
	// The engine starts its worker as this binary; under `go test` that is
	// the test binary, which must then be the worker rather than the suite.
	dispatchProbing()
	DispatchIfWorker()
	dispatchScriptedWorker()
	os.Exit(m.Run())
}
