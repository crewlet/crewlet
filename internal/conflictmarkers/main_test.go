package conflictmarkers_test

import (
	"os"
	"testing"

	"github.com/crewlet/crewlet/internal/solo/treegate"
)

// See [treegate]: this package runs in `make test-gates`.
func TestMain(m *testing.M) { os.Exit(treegate.Run(m)) }
