package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A JOB STARTS A CLOCK TICK AFTER WHAT WAS THERE BEFORE ITS EXEC, in every
// shell a box runs: a sweep takes what started no earlier than the job's tick,
// so a process sharing it would go with the job.
//
// Mutation: leave the gap out, and the job shares its tick with a process
// started a moment before.
func TestAJobStartsAClockTickAfterWhatWasThere(t *testing.T) {
	t.Parallel()
	for shell, argv := range sweepShells(t) {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()
			for round := range 20 {
				before := exec.CommandContext(t.Context(), "sleep", "30")
				if err := before.Start(); err != nil {
					t.Fatal(err)
				}
				// The pid through a file, no pipe: busybox runs a nofork applet
				// such as sleep in the forked child, holding the stdout its
				// redirection saved, so a read to the end would wait it out.
				said := filepath.Join(t.TempDir(), "job")
				script := jobGap + "sleep 30 > /dev/null 2>&1 & echo $! > " + shellword.Quote(said)
				if err := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", script)...).Run(); err != nil { //nolint:gosec // the case's own script
					t.Fatalf("the start: %v", err)
				}
				out, err := os.ReadFile(said) //nolint:gosec // the case's own file
				if err != nil {
					t.Fatal(err)
				}
				job, err := strconv.Atoi(strings.TrimSpace(string(out)))
				if err != nil {
					t.Fatalf("the start said %q", out)
				}
				was, is := startTick(t, before.Process.Pid), startTick(t, job)
				for _, p := range []int{job, before.Process.Pid} {
					if proc, err := os.FindProcess(p); err == nil {
						_ = proc.Kill()
					}
				}
				_ = before.Wait()
				if is <= was {
					t.Fatalf("round %d: the job started in tick %d, and a process there before it in %d", round, is, was)
				}
			}
		})
	}
}

// startTick is the clock tick the kernel says pid started in.
func startTick(t *testing.T, pid int) uint64 {
	t.Helper()
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		t.Fatal(err)
	}
	words := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	tick, err := strconv.ParseUint(words[19], 10, 64)
	if err != nil {
		t.Fatalf("pid %d's start %q: %v", pid, words[19], err)
	}
	return tick
}
