//go:build linux || darwin

package procgroup

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
)

// marked starts argv with entry for its whole environment.
func marked(t *testing.T, entry string, argv ...string) int {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
	cmd.Env = []string{entry}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}

// A PROCESS THAT KEEPS REPLACING ITS PROGRAM IS IN EVERY LISTING, though about
// one reading in six of its environment is empty on Linux, on macOS some
// readings are torn, and on both bash, which runs the script, splits the
// variable at its '=' for a moment as it imports it (#2800).
//
// Mutation: read the environment once; take the split variable for none.
func TestAProcessReplacingItsProgramIsAlwaysListed(t *testing.T) {
	t.Parallel()
	bash := prereqtest.OnPath(t, "bash", "the case's script runs under it, as it imports its environment", "install bash")
	script := filepath.Join(t.TempDir(), "again")
	// Bash reads the script each time, so the kernel never runs a file this
	// process wrote, which a child forked meanwhile may hold open (ETXTBSY).
	if err := os.WriteFile(script, []byte("exec '"+bash+"' \"$0\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	entry := "CREWLET_PROCGROUP_AGAIN=" + strconv.Itoa(os.Getpid())
	pid := marked(t, entry, bash, script)
	for i := range 200 {
		procs, err := WithEnv(entry)
		if err != nil || !slices.ContainsFunc(procs, func(r Running) bool { return r.PID == pid }) {
			t.Fatalf("listing %d = %v, %v; want pid %d in it", i, procs, err, pid)
		}
	}
}

// WHAT END SAYS IS GONE HAS EXITED, found by its environment, which the kernel
// takes first.
//
// Mutation: go by the listing alone.
func TestWhatEndEndedByItsEnvironmentHasExited(t *testing.T) {
	t.Parallel()
	for i := range 40 {
		entry := "CREWLET_PROCGROUP_END=" + strconv.Itoa(os.Getpid()) + "." + strconv.Itoa(i)
		pid := marked(t, entry, "/bin/sh", "-c", "while :; do :; done")
		list := func() ([]Running, error) { return WithEnv(entry) }
		if err := End(t.Context(), list, 0, 30*time.Second); err != nil {
			t.Fatal(err)
		}
		if proc, found, err := Inspect(pid); err != nil || found && !proc.Zombie {
			t.Fatalf("round %d: pid %d is still running (%v)", i, pid, err)
		}
	}
}

// THIS MACHINE'S OWN TABLE HAS THIS PROCESS AND WHAT IT STARTED, told apart by who started which and by the variable, and
// what one that works has had grows from one reading to the next.
//
// Mutation: read what a process has had with what its children had, and this one has had its child's.
func TestThisMachinesProcessesAreRead(t *testing.T) {
	t.Parallel()
	const name = "CREWLET_PROCGROUP_EVERY"
	child := marked(t, name+"=here", "/bin/sh", "-c", "while :; do :; done")
	had := map[int]time.Duration{}
	before, err := AllSpent(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range before {
		had[s.PID] = s.CPU
	}
	if _, there := had[child]; !there || had[os.Getpid()] <= 0 {
		t.Fatalf("what each has had is read as %v, want this process and pid %d in it", had, child)
	}
	var self, busy Seen
	for busy.CPU-had[child] < 50*time.Millisecond {
		seen, err := All(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		at := map[int]Seen{}
		for _, s := range seen {
			at[s.PID] = s
		}
		if self, busy = at[os.Getpid()], at[child]; self.PID == 0 || busy.PID == 0 {
			t.Fatalf("%d processes are read, without this one or pid %d", len(seen), child)
		}
	}
	user := strconv.Itoa(os.Geteuid())
	if busy.Mark != "here" || busy.Parent != os.Getpid() || busy.User != user || busy.Held <= 0 || busy.Exited {
		t.Errorf("what this process started is read as %+v", busy)
	}
	if self.Mark != "" || self.Parent != os.Getppid() || self.User != user || self.Program == "" || self.Kernel {
		t.Errorf("this process is read as %+v", self)
	}
	if now, began := time.Now().Unix(), self.Began.Unix(); began > now+1 || began < now-24*3600 ||
		busy.Began.Before(self.Began) { //fixedwait:stated both are the kernel's word
		t.Errorf("at %d this process is said to have begun at %v, and what it started at %v", now, self.Began, busy.Began)
	}
	if runtime.GOOS == "linux" && (busy.Moved == nil || self.Moved == nil) {
		t.Errorf("of this user's processes it isn't told what they read and wrote: %+v and %+v", self, busy)
	}
	if hides, err := Hides(); err != nil || hides.OtherUsers != (runtime.GOOS == "darwin") {
		t.Errorf("what isn't shown is said to be %+v (%v)", hides, err)
	}
}
