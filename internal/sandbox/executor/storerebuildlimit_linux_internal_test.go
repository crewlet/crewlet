//go:build linux

package executor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// rebuildHoldsData: Linux holds a rebuild to its data ([holdData]).
const rebuildHoldsData = true

// limitedRebuildEnv marks this test binary run again as a rebuild's child
// that has set its limits ([TestARebuildGoesBeforeItsEngineWhenMemoryRunsOut]).
const limitedRebuildEnv = "CREWLET_TEST_REBUILD_LIMITED"

// limitedChild is this test binary run again for one case as a rebuild's child in
// mode, at a rebuild's GOMAXPROCS.
func limitedChild(t *testing.T, test, mode string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), sandbox.SelfExe(), "-test.run=^"+test+"$", "-test.timeout=2m")
	cmd.Env = append(os.Environ(), limitedRebuildEnv+"="+mode, "GOMAXPROCS="+strconv.Itoa(storeRebuildProcs))
	return cmd
}

// childMode is the mode this process was started in as [limitedChild], "" where it
// is no such child. The child goes on under a rebuild's stack limit, as a rebuild does
// before it sets any other: under a host's larger one its threads' stacks alone
// pass the data a rebuild may start with.
func childMode() string {
	mode := os.Getenv(limitedRebuildEnv)
	if mode == "" || strings.HasPrefix(mode, "stack") {
		return mode
	}
	if err := holdStack(); err != nil {
		fmt.Println("LIMITS", err)
		os.Exit(1)
	}
	return mode
}

// A REBUILD GOES BEFORE ITS ENGINE WHEN MEMORY RUNS OUT: once the child has
// set its limits, it runs at the oom_score_adj a box beside its engine runs
// at, the engine's plus the kernel's whole scale held to the ceiling, so the
// memory a box's store makes it take is never the engine's to die for. A child
// that cannot raise it sets no limit and rebuilds nothing: it fails closed.
//
// Its CPU time's hard limit is a grace past the soft one
// ([storeRebuildCPUGraceSeconds]), where the kernel kills it.
//
// Mutations, each red: raise no OOM score; go on past a raise that failed;
// set the CPU time's hard limit at its soft one.
func TestARebuildGoesBeforeItsEngineWhenMemoryRunsOut(t *testing.T) {
	mode := childMode()
	if mode == "fail" {
		raiseOOMScore = func() (int, error) { return 0, errors.New("planted refusal") }
		err := limitStoreRebuild(storeRebuildRequest{Room: 1 << 20, DataBytes: 1 << 30, CPUSeconds: 60})
		var fsize syscall.Rlimit
		_ = syscall.Getrlimit(syscall.RLIMIT_FSIZE, &fsize)
		fmt.Printf("REFUSED %v FSIZE %d\n", err, fsize.Cur)
		return
	}
	if mode == "unenforced" {
		probeData = func(int) error { return nil }
		err := limitStoreRebuild(storeRebuildRequest{Room: 1 << 20, DataBytes: 1 << 30, CPUSeconds: 60})
		fmt.Printf("UNENFORCED %v\n", err)
		return
	}
	if mode != "" {
		if err := limitStoreRebuild(storeRebuildRequest{Room: 1 << 20, DataBytes: 1 << 30, CPUSeconds: 60}); err != nil {
			fmt.Println("LIMITS", err)
			return
		}
		raw, err := os.ReadFile("/proc/self/oom_score_adj")
		if err != nil {
			fmt.Println("LIMITS", err)
			return
		}
		var cpu syscall.Rlimit
		_ = syscall.Getrlimit(syscall.RLIMIT_CPU, &cpu)
		fmt.Printf("CPU %d %d\nOOM %s\n", cpu.Cur, cpu.Max, strings.TrimSpace(string(raw)))
		return
	}
	t.Parallel()
	cmd := limitedChild(t, "TestARebuildGoesBeforeItsEngineWhenMemoryRunsOut", "1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the child: %v\n%s", err, out)
	}
	raw, err := os.ReadFile("/proc/self/oom_score_adj")
	if err != nil {
		t.Fatalf("this host does not report the engine's oom_score_adj: %v", err)
	}
	engine, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	var got int
	line := ""
	for l := range strings.Lines(string(out)) {
		if strings.HasPrefix(l, "OOM ") || strings.HasPrefix(l, "LIMITS ") {
			line = strings.TrimSpace(l)
		}
	}
	if _, scanErr := fmt.Sscanf(line, "OOM %d", &got); scanErr != nil {
		t.Fatalf("the child set its limits and said %q, want its oom_score_adj (output %q)", line, out)
	}
	if want := min(engine+1000, 1000); got != want || (engine < 1000 && got <= engine) {
		t.Errorf("a rebuild beside an engine at %d runs at oom_score_adj %d, want %d", engine, got, want)
	}
	if want := fmt.Sprintf("CPU 60 %d\n", 60+storeRebuildCPUGraceSeconds); !strings.Contains(string(out), want) {
		t.Errorf("the child set its limits and said %q, want its CPU time held %q: killed a grace past it", out,
			strings.TrimSpace(want))
	}
	failing := limitedChild(t, "TestARebuildGoesBeforeItsEngineWhenMemoryRunsOut", "fail")
	out, err = failing.CombinedOutput()
	var fsize syscall.Rlimit
	if gerr := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &fsize); gerr != nil {
		t.Fatal(gerr)
	}
	if want := fmt.Sprintf("FSIZE %d", fsize.Cur); err != nil || !strings.Contains(string(out), "planted refusal") ||
		!strings.Contains(string(out), want) {
		t.Errorf("a child whose raise failed said %q (%v), want it refused with no file size limit set (%s)",
			out, err, want)
	}
}

// A REBUILD THE KERNEL DOES NOT HOLD TO ITS DATA LIMIT REBUILDS NOTHING: once
// set, the limit is probed with a mapping a page past what it leaves, never
// touched, and a kernel that makes it (before Linux 4.7, or with
// ignore_rlimit_data) fails the child closed, naming what it needs. A kernel
// that refuses it lets the child go on, as
// [TestARebuildGoesBeforeItsEngineWhenMemoryRunsOut]'s child and every
// rebuild of the suite do.
//
// Mutation: skip the probe, and the planted kernel's child goes on.
func TestARebuildUnheldByItsDataLimitRebuildsNothing(t *testing.T) {
	if os.Getenv(limitedRebuildEnv) != "" {
		return
	}
	t.Parallel()
	cmd := limitedChild(t, "TestARebuildGoesBeforeItsEngineWhenMemoryRunsOut", "unenforced")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "UNENFORCED ") ||
		!strings.Contains(string(out), "needs Linux 4.7 or later with ignore_rlimit_data unset") {
		t.Errorf("a child whose kernel holds no data limit said %q (%v), want it refused naming the kernel it "+
			"needs", out, err)
	}
}

// A REBUILD IS HELD TO ITS DATA, ABSOLUTE: a release build sets the limit it
// was asked, and holding more than its base before it sets it rebuilds
// nothing, naming both and the constant the base is, as a bug to report; a
// race build, whose detector's shadow is data, is held to what it holds, twice
// the rest and one heap arena's shadow.
//
// Mutations, each red: drop the base's check; take the race build's form
// for a release's.
func TestARebuildIsHeldToItsDataFromItsBase(t *testing.T) {
	t.Parallel()
	base := uint64(executorkeep.StoreRebuildBaseBytes)
	limit := uint64(executorkeep.StoreRebuildDataBytes(1 << 20))
	if got, err := dataLimitOf(limit, base, false); err != nil || got != limit {
		t.Errorf("a release build holding its base is held to %d (%v), want %d", got, err, limit)
	}
	_, err := dataLimitOf(limit, base+1, false)
	if want := fmt.Sprintf("holds %d bytes of data before its limit, past the %d a rebuild's base allows "+
		"(executorkeep.StoreRebuildBaseBytes): this build starts a rebuild heavier than its base was measured "+
		"at, a bug to report", base+1, base); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("a release build past its base came to %v, want refused saying %q", err, want)
	}
	want := 3*base + 2*(limit-base) + 128<<20
	if got, err := dataLimitOf(limit, 3*base, true); err != nil || got != want {
		t.Errorf("a race build holding %d is held to %d (%v), want %d", 3*base, got, err, want)
	}
}

// THE SMALLEST STORE'S REBUILD MAY GROW ITS HEAP BY ONE ARENA, the 64 MiB its
// data is counted with, in a race build too, where the detector maps that arena's
// shadow beside it: a rebuild that did ended without an answer (#3311).
//
// Mutation: give a race build the factor alone, and the detector ends this child.
func TestTheSmallestRebuildMayGrowItsHeapByAnArena(t *testing.T) {
	const arena = 64 << 20
	if mode := childMode(); mode != "" {
		if mode != "arena" {
			return
		}
		before, err := heldData()
		if err == nil {
			err = holdData(uint64(executorkeep.StoreRebuildDataBytes(1)))
		}
		if err != nil {
			fmt.Println("LIMITS", err)
			return
		}
		grown := make([]byte, arena)
		after, err := heldData()
		fmt.Printf("GREW %d %v %v\n", len(grown), after >= before+arena, err)
		return
	}
	t.Parallel()
	cmd := limitedChild(t, "TestTheSmallestRebuildMayGrowItsHeapByAnArena", "arena")
	out, err := cmd.CombinedOutput()
	if want := fmt.Sprintf("GREW %d true <nil>", arena); err != nil || !strings.Contains(string(out), want) {
		t.Errorf("a child held to the smallest store's data grew its heap by an arena and said %q (%v), want %q",
			out, err, want)
	}
}

// stackStartsEnv names a file each start of a stack case's child adds a line
// to ([TestARebuildRunsUnderItsStackLimitWhateverItsEnginesIs]): a child that
// would start itself without end stops at its third.
const stackStartsEnv = "CREWLET_TEST_REBUILD_STACK_STARTS"

// stackChild is a stack case's child: it counts its start, plants the kernel
// its mode names, holds its stack and says the limit it then runs under.
func stackChild(mode string) {
	starts := os.Getenv(stackStartsEnv)
	f, err := os.OpenFile(starts, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = f.WriteString("start\n")
		err = errors.Join(err, f.Close())
	}
	raw, rerr := os.ReadFile(starts)
	if err = errors.Join(err, rerr); err != nil || strings.Count(string(raw), "start\n") > 2 {
		fmt.Println("STARTED A THIRD TIME", err)
		return
	}
	switch mode {
	case "stack-ignored":
		setStack = func(*syscall.Rlimit) error { return nil }
	case "stack-refused":
		setStack = func(*syscall.Rlimit) error { return syscall.EPERM }
	}
	err = holdStack()
	var l syscall.Rlimit
	_ = syscall.Getrlimit(syscall.RLIMIT_STACK, &l)
	fmt.Printf("STACK %d %v\n", l.Cur, err)
}

// A REBUILD RUNS UNDER ITS STACK LIMIT WHATEVER ITS ENGINE'S IS: a child
// started under 16 MiB or no limit at all starts itself again under
// executorkeep.StoreRebuildStackBytes, so its threads' stacks, sized at its
// start, fit its data's base and its main stack is bounded; one started under
// it starts once. A kernel that leaves the limit as it was fails the child
// closed at its second start, never a third, and a refused limit fails it
// closed at once, naming RLIMIT_STACK.
//
// Mutations, each red: set no stack limit before starting again; start again
// without the marker's check; go on past a refused limit.
func TestARebuildRunsUnderItsStackLimitWhateverItsEnginesIs(t *testing.T) {
	if mode := os.Getenv(limitedRebuildEnv); mode != "" {
		if strings.HasPrefix(mode, "stack") {
			stackChild(mode)
		}
		return
	}
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want := uint64(executorkeep.StoreRebuildStackBytes)
	for _, c := range []struct {
		stack, mode string
		starts      int
		says        string
	}{
		{"16384", "stack", 2, fmt.Sprintf("STACK %d <nil>", want)},
		{"unlimited", "stack", 2, fmt.Sprintf("STACK %d <nil>", want)},
		{strconv.FormatUint(want>>10, 10), "stack", 1, fmt.Sprintf("STACK %d <nil>", want)},
		{"16384", "stack-ignored", 2, fmt.Sprintf("STACK %d started again under a stack limit (RLIMIT_STACK) of "+
			"%d bytes, it runs under %d", 16<<20, want, 16<<20)},
		{"16384", "stack-refused", 1, fmt.Sprintf("STACK %d holding the rebuild's stack to %d bytes "+
			"(RLIMIT_STACK): operation not permitted", 16<<20, want)},
	} {
		starts := filepath.Join(t.TempDir(), "starts")
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", `ulimit -s "$1" && exec "$2" "$3" -test.timeout=2m`,
			"sh", c.stack, exe, "-test.run=^TestARebuildRunsUnderItsStackLimitWhateverItsEnginesIs$")
		cmd.Env = append(os.Environ(), limitedRebuildEnv+"="+c.mode, stackStartsEnv+"="+starts)
		out, err := cmd.CombinedOutput()
		raw, _ := os.ReadFile(starts)
		if got := strings.Count(string(raw), "start\n"); err != nil || got != c.starts ||
			!strings.Contains(string(out), c.says) {
			t.Errorf("a %s child under ulimit -s %s started %d times and said %q (%v), want %d starts saying %q",
				c.mode, c.stack, got, out, err, c.starts, c.says)
		}
	}
}

// fileSizeSignalIgnored says whether the kernel ignores SIGXFSZ for this
// process: the SigIgn mask its status reads, bit 25 for signal 25.
func fileSizeSignalIgnored() (bool, error) {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return false, err
	}
	for line := range strings.Lines(string(status)) {
		if mask, ok := strings.CutPrefix(line, "SigIgn:"); ok {
			bits, err := strconv.ParseUint(strings.TrimSpace(mask), 16, 64)
			return bits&(1<<(syscall.SIGXFSZ-1)) != 0, err
		}
	}
	return false, errors.New("/proc/self/status holds no SigIgn")
}
