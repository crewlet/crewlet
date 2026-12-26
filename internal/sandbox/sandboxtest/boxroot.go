package sandboxtest

import (
	"fmt"
	"os"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// WithBoxRoot runs run with the default box root ([sandbox.BoxRootEnv]) in a temporary
// directory, and returns its status, removing the directory after: the TestMain of a package
// that starts an engine runs its suite in it. Without, a company that names no state_dir has
// the box root of the person who runs the tests, whose waiting sign-in a node's start writes
// back or deletes, and whose boxes its sweep removes.
func WithBoxRoot(run func() int) int {
	dir, err := os.MkdirTemp("", "boxes-")
	if err == nil {
		defer func() { _ = os.RemoveAll(dir) }()
		err = os.Setenv(sandbox.BoxRootEnv, dir)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "sandboxtest: a box root for the suite:", err)
		return 1
	}
	return run()
}
