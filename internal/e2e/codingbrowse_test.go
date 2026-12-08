package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"

	"github.com/crewlet/crewlet/internal/e2e/standintest"
	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
	"github.com/crewlet/crewlet/internal/shellword"
)

// THE STAND-IN IN A BROWSER SEAT'S CONTAINER BOX: [standintest.ModeBrowse],
// run as internal/e2e/standintest/standin built static, since the box's libc
// is its image's ([boxStandIns]).

// boxStandInMount is where a container box holds [boxStandIns]' directory,
// read-only: the stand-in and the `claude` its setup step installs.
const boxStandInMount = "/opt/crewlet-e2e"

// The stand-in's file in that directory, and its shim's.
const (
	boxStandInFile = "standin"
	boxShimFile    = "claude"
)

// browseNoModel is the model a box's shim names: a browse run asks none, and
// nothing on the host's loopback answers a box, so a call to it fails.
const browseNoModel = "http://127.0.0.1:9/no-model"

// boxStandIns builds the stand-in for a box once a test binary, with its shim,
// and answers the directory both are in. Built static (helperbuild.StaticEnv),
// as the box's other programs are: `make test` builds this binary with -race,
// which on Linux links the building host's glibc, so whether it starts in a box
// would depend on which symbol versions that host's linker chose. It is the
// small ./standintest/standin rather than this package's test binary, whose
// static build compiled the whole engine a second time. TestMain removes the
// directory at exit ([removeBoxStandIns]).
var boxStandIns = sync.OnceValues(buildBoxStandIns)

// builtStandIns is the directory [buildBoxStandIns] made, "" before it made
// one.
var builtStandIns struct {
	sync.Mutex
	dir string
}

// buildBoxStandIns is [boxStandIns]' build.
func buildBoxStandIns() (string, error) {
	dir, err := os.MkdirTemp("", "crewlet-e2e-standin-")
	if err != nil {
		return "", err
	}
	builtStandIns.Lock()
	builtStandIns.dir = dir
	builtStandIns.Unlock()
	cmd := exec.Command(helperbuild.GoCommand(), "build", "-buildvcs=false", "-o", //nolint:gosec // the caller's go, building the stand-in
		filepath.Join(dir, boxStandInFile), "github.com/crewlet/crewlet/internal/e2e/standintest/standin")
	cmd.Env = append(os.Environ(), helperbuild.StaticEnv(runtime.GOARCH)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("building the stand-in for a box with %s: %w\n%s", helperbuild.GoCommand(), err, out)
	}
	shim := "#!/bin/sh\n# The executor's harness in a container box: internal/e2e's stand-in,\n" +
		"# built static. See internal/e2e/codingbrowse_test.go.\n" +
		"exec env " + standintest.HarnessEnv + "=" + shellword.Quote(browseNoModel) + " " +
		shellword.Quote(boxStandInMount+"/"+boxStandInFile) + " \"$@\"\n"
	return dir, os.WriteFile(filepath.Join(dir, boxShimFile), []byte(shim), 0o755) //nolint:gosec // a shim the box runs
}

// removeBoxStandIns removes what [buildBoxStandIns] built, if it built
// anything.
func removeBoxStandIns() {
	builtStandIns.Lock()
	defer builtStandIns.Unlock()
	if builtStandIns.dir != "" {
		_ = os.RemoveAll(builtStandIns.dir)
	}
}
