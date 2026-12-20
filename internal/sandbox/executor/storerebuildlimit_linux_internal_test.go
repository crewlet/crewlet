//go:build linux

package executor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// limitedRebuildEnv marks this test binary run again as a rebuild's child
// that has set its limits ([TestARebuildGoesBeforeItsEngineWhenMemoryRunsOut]).
const limitedRebuildEnv = "CREWLET_TEST_REBUILD_LIMITED"

// A REBUILD GOES BEFORE ITS ENGINE WHEN MEMORY RUNS OUT: once the child has
// set its limits, it runs at the oom_score_adj a box beside its engine runs
// at, the engine's plus the kernel's whole scale held to the ceiling, so the
// memory a box's store makes it take is never the engine's to die for. A child
// that cannot raise it sets no limit and rebuilds nothing: it fails closed.
//
// Mutations, each red: raise no OOM score; go on past a raise that failed.
func TestARebuildGoesBeforeItsEngineWhenMemoryRunsOut(t *testing.T) {
	if os.Getenv(limitedRebuildEnv) == "fail" {
		raiseOOMScore = func() (int, error) { return 0, errors.New("planted refusal") }
		err := limitStoreRebuild(storeRebuildRequest{Room: 1 << 20, AddressBytes: 1 << 30, CPUSeconds: 60})
		var fsize syscall.Rlimit
		_ = syscall.Getrlimit(syscall.RLIMIT_FSIZE, &fsize)
		fmt.Printf("REFUSED %v FSIZE %d\n", err, fsize.Cur)
		return
	}
	if os.Getenv(limitedRebuildEnv) != "" {
		if err := limitStoreRebuild(storeRebuildRequest{Room: 1 << 20, AddressBytes: 1 << 30, CPUSeconds: 60}); err != nil {
			fmt.Println("LIMITS", err)
			return
		}
		raw, err := os.ReadFile("/proc/self/oom_score_adj")
		if err != nil {
			fmt.Println("LIMITS", err)
			return
		}
		fmt.Printf("OOM %s\n", strings.TrimSpace(string(raw)))
		return
	}
	t.Parallel()
	cmd := exec.CommandContext(t.Context(), sandbox.SelfExe(),
		"-test.run=^TestARebuildGoesBeforeItsEngineWhenMemoryRunsOut$", "-test.timeout=2m")
	cmd.Env = append(os.Environ(), limitedRebuildEnv+"=1")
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
	failing := exec.CommandContext(t.Context(), sandbox.SelfExe(),
		"-test.run=^TestARebuildGoesBeforeItsEngineWhenMemoryRunsOut$", "-test.timeout=2m")
	failing.Env = append(os.Environ(), limitedRebuildEnv+"=fail")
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
