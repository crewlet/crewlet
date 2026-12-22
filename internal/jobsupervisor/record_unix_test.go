//go:build linux || darwin

package jobsupervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup"
)

// leavesEnv starts this binary as a supervisor that ends beside so many of
// [leftBehind], and toldEnv as one that said before it that both refuse: it says
// so on stdout, and goes on until its stdin ends.
const leavesEnv, toldEnv = "CREWLET_TEST_LEAVES", "CREWLET_TEST_TOLD"

var leftBehind = []procgroup.Left{
	{Running: procgroup.Running{PID: 900, Start: "boot:9"}, Program: "daemon", Refused: true},
	{Running: procgroup.Running{PID: 901, Start: "boot:10"}, Program: "two words\n", Sent: true},
}

func init() {
	leaves, err := strconv.Atoi(os.Getenv(leavesEnv))
	if err != nil {
		return
	}
	endUntil = func(_ context.Context, _ func() ([]procgroup.Listed, error), word procgroup.Word, _, _ time.Duration) error {
		if os.Getenv(toldEnv) != "" {
			word.Refused(leftBehind)
			fmt.Println("told")
			_, _ = io.Copy(io.Discard, os.Stdin)
		}
		if leaves == 0 {
			return nil
		}
		return &procgroup.LeftError{Left: leftBehind[:leaves], Err: errors.New("stood in")}
	}
}

// leaving is a supervisor that writes to left, started with env.
func leaving(t *testing.T, left string, env ...string) *exec.Cmd {
	argv := Argv(os.Args[0], time.Second, left, []string{"/bin/sh", "-c", "exit 0"})
	cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), env...)
	procgroup.Detach(cmd)
	return cmd
}

// requireRecord fails unless the file at path holds want, and nothing else.
func requireRecord(t *testing.T, path string, want Record) {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // the case's own file
	if err != nil {
		t.Fatalf("what a supervisor cannot end: %v", err)
	}
	var read Record
	if err := json.Unmarshal(raw, &read); err != nil || !slices.Equal(read.Left, want.Left) || read.Why != want.Why {
		t.Errorf("it wrote %s (%v), want %+v", raw, err, want)
	}
}

// WHAT A SUPERVISOR LEAVES IS IN THE FILE IT WAS GIVEN, whole and with why, since
// its stderr in a box is /dev/null; one that leaves nothing writes none. A file
// that is there is not the supervisor's to open: a job could put a named pipe in
// its place, which would hold the job open for ever.
//
// Mutation: write nothing, and the first case reads no file; write over what is
// there, and the last one's is gone.
func TestWhatASupervisorLeavesIsWrittenDown(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "left")
	if err := leaving(t, path).Run(); err != nil {
		t.Fatalf("a supervisor that left nothing: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a supervisor that left nothing wrote a file (%v)", err)
	}
	if err := leaving(t, path, leavesEnv+"=2").Run(); err == nil {
		t.Error("a supervisor that left something ended as one that did not")
	}
	requireRecord(t, path, Record{Left: leftBehind, Why: "stood in"})
	if err := os.WriteFile(path, []byte("planted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := leaving(t, path, leavesEnv+"=1").Run(); err == nil {
		t.Error("a supervisor that could not write what it left ended as one that left nothing")
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "planted" { //nolint:gosec // the case's own file
		t.Errorf("the file that was there holds %q (%v), want it untouched", raw, err)
	}
}

// WHO REFUSES IS WRITTEN DOWN BEFORE THE SUPERVISOR LEAVES: the engine kills one
// that is not done 2 s past its grace, and it gives a refusal up only a grace
// after it. What it leaves in the end takes that one's place, whole; nothing
// left takes the file away, but never one that a job has put there since.
//
// Mutation: write it only at the end, and the killed one says nothing; write
// after what is there, or leave what a longer list wrote, and it is no record;
// remove the file by its path alone, and the job's is gone.
func TestWhoRefusesASupervisorIsWrittenDownBeforeItLeaves(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		leaves int
		// killed is that it is killed then, and swapped that the job put a file of
		// its own at the path.
		killed, swapped bool
		want            *Record
	}{
		"it is killed":          {killed: true, want: &Record{Left: leftBehind}},
		"it leaves one":         {leaves: 1, want: &Record{Left: leftBehind[:1], Why: "stood in"}},
		"it leaves nobody":      {},
		"the job wrote its own": {swapped: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "left")
			cmd := leaving(t, path, leavesEnv+"="+strconv.Itoa(tc.leaves), toldEnv+"=1")
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			if said, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || said != "told\n" {
				t.Fatalf("the supervisor said %q (%v), want that it told who refused", said, err)
			}
			requireRecord(t, path, Record{Left: leftBehind})
			if tc.swapped {
				if err := errors.Join(os.Remove(path), os.WriteFile(path, []byte("the job's"), 0o600)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.killed {
				err = cmd.Process.Kill()
			} else {
				err = stdin.Close()
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); (err == nil) != (tc.want == nil) {
				t.Errorf("it ended with %v", err)
			}
			switch raw, err := os.ReadFile(path); { //nolint:gosec // the case's own file
			case tc.want != nil:
				requireRecord(t, path, *tc.want)
			case tc.swapped && string(raw) != "the job's":
				t.Errorf("the job's own file holds %q (%v), want it untouched", raw, err)
			case !tc.swapped && !errors.Is(err, fs.ErrNotExist):
				t.Errorf("a supervisor that left nothing kept its file: %q (%v)", raw, err)
			}
		})
	}
}
