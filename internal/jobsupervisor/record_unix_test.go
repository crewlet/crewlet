//go:build linux || darwin

package jobsupervisor

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup"
)

// leavesEnv starts this binary as a supervisor that ends beside [leftBehind].
const leavesEnv = "CREWLET_TEST_LEAVES"

var leftBehind = []procgroup.Left{
	{Running: procgroup.Running{PID: 900, Start: "boot:9"}, Program: "daemon", Refused: true},
	{Running: procgroup.Running{PID: 901, Start: "boot:10"}, Program: "two words\n", Sent: true},
}

func init() {
	if os.Getenv(leavesEnv) != "" {
		endUntil = func(context.Context, func() ([]procgroup.Running, error), procgroup.Word, time.Duration, time.Duration) error {
			return &procgroup.LeftError{Left: leftBehind, Err: errors.New("stood in")}
		}
	}
}

// WHAT A SUPERVISOR LEAVES IS IN THE FILE IT WAS GIVEN, whole, since its stderr
// in a box is /dev/null; one that leaves nothing writes none. A file that is
// there is not the supervisor's to open: a job could put a named pipe in its
// place, which would hold the job open for ever.
//
// Mutation: write nothing, and the first case reads no file; write over what is
// there, and the last one's is gone.
func TestWhatASupervisorLeavesIsWrittenDown(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, left string, env ...string) error {
		argv := Argv(os.Args[0], time.Second, left, []string{"/bin/sh", "-c", "exit 0"})
		cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
		cmd.Env = append(os.Environ(), env...)
		procgroup.Detach(cmd)
		return cmd.Run()
	}
	path := filepath.Join(t.TempDir(), "left")
	if err := run(t, path); err != nil {
		t.Fatalf("a supervisor that left nothing: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a supervisor that left nothing wrote a file (%v)", err)
	}
	if err := run(t, path, leavesEnv+"=1"); err == nil {
		t.Error("a supervisor that left something ended as one that did not")
	}
	raw, err := os.ReadFile(path) //nolint:gosec // the case's own file
	if err != nil {
		t.Fatalf("a supervisor that left something: %v", err)
	}
	var read []procgroup.Left
	if err := json.Unmarshal(raw, &read); err != nil || !slices.Equal(read, leftBehind) {
		t.Errorf("it wrote %s (%v), want %+v", raw, err, leftBehind)
	}
	if err := os.WriteFile(path, []byte("planted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(t, path, leavesEnv+"=1"); err == nil {
		t.Error("a supervisor that could not write what it left ended as one that left nothing")
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "planted" { //nolint:gosec // the case's own file
		t.Errorf("the file that was there holds %q (%v), want it untouched", raw, err)
	}
}
