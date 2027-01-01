package sandboxtest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// WithHost runs run on a host as a node's is, and returns its status: the TestMain of a package
// that starts an engine runs its suite on it.
//
// ITS DEFAULT BOX ROOT ([sandbox.BoxRootEnv]) IS ITS OWN. A company that names no state_dir would have
// that of the person who runs the tests, whose waiting sign-in a node's start writes back or deletes,
// and whose boxes its sweep removes.
//
// EVERY HARNESS IS INSTALLED, AND NONE STARTS. A node takes no agent whose harness it is without, and a
// machine that runs the suite has none for certain. First on PATH, so a case starts no real one either:
// each fails to start as one that is missing does, and a case that plays a model names its own.
func WithHost(run func() int) int {
	boxes, err := os.MkdirTemp("", "boxes-")
	defer func() { _ = os.RemoveAll(boxes) }()
	harnesses, binErr := os.MkdirTemp("", "harnesses-")
	defer func() { _ = os.RemoveAll(harnesses) }()
	if err = errors.Join(err, binErr); err == nil {
		err = errors.Join(os.Setenv(sandbox.BoxRootEnv, boxes), installHarnesses(harnesses))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "sandboxtest: a host for the suite:", err)
		return 1
	}
	return run()
}

// installHarnesses has dir hold a program by the name of each harness, and puts it first on PATH.
func installHarnesses(dir string) error {
	for _, name := range harnessprofile.BuiltinNames() {
		profile, _ := harnessprofile.Builtin(name)
		if profile.Binary == "" {
			continue // the custom one's, which each entry names
		}
		// Found as a program, and started by what is not there.
		if err := os.WriteFile(filepath.Join(dir, string(profile.Binary)), []byte("#!/no/interpreter\n"), 0o755); err != nil {
			return err
		}
	}
	return os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}
