package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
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

// A JOB'S START IS RECORDED WHETHER OR NOT ITS FIRST PROCESS OUTLIVES IT, in
// every shell a box runs: later than what was there before its exec, no later
// than the job, in the group its exec's shell leads. One that forks away and
// is over at once is reaped by the starting shell before its words are
// read, and a kill with no start can tell nothing of what it left.
//
// Mutation: read the start or the group off the job's first process, and the
// job over at once has neither.
func TestAJobsStartIsRecordedWhetherOrNotItsFirstProcessOutlivesIt(t *testing.T) {
	t.Parallel()
	for shell, argv := range sweepShells(t) {
		for name, job := range map[string]string{
			// wait reaps it, as the shell may on its own before the report.
			"over at once": `true & wait "$!"; `,
			"running":      "sleep 30 > /dev/null 2>&1 & ",
		} {
			t.Run(shell+"/"+name, func(t *testing.T) {
				t.Parallel()
				before := exec.CommandContext(t.Context(), "sleep", "30")
				if err := before.Start(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = before.Process.Kill(); _ = before.Wait() })
				// Output to a file, no pipe: busybox's sleep holds the stdout its
				// redirection saved ([TestAJobStartsAClockTickAfterWhatWasThere]).
				out, err := os.Create(filepath.Join(t.TempDir(), "out"))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = out.Close() }()
				start := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", jobGap+job+startReport)...) //nolint:gosec // the case's own script
				start.Stdout, start.SysProcAttr = out, &syscall.SysProcAttr{Setpgid: true}
				if err := start.Run(); err != nil {
					t.Fatalf("the start: %v", err)
				}
				said, err := os.ReadFile(out.Name())
				if err != nil {
					t.Fatal(err)
				}
				pid, err := strconv.Atoi(trailingPID(string(said)))
				if err != nil {
					t.Fatalf("the start said %q", said)
				}
				if name == "running" {
					t.Cleanup(func() {
						if proc, err := os.FindProcess(pid); err == nil {
							_ = proc.Kill()
						}
					})
				}
				got, ok := reportedStart(string(said))
				if !ok {
					t.Fatalf("the start said %q, naming no start", said)
				}
				if got.group != uint64(start.Process.Pid) {
					t.Errorf("the start named group %d, want its shell's, %d", got.group, start.Process.Pid)
				}
				if was := startTick(t, before.Process.Pid); got.start <= was {
					t.Errorf("the start named tick %d, and a process there before it started in %d", got.start, was)
				}
				if name == "running" {
					if is := startTick(t, pid); got.start > is {
						t.Errorf("the start named tick %d, and the job started in %d", got.start, is)
					}
				}
			})
		}
	}
}

// startBoxes are the starts of the boxes whose start is a script, by box: the
// pod's with its record at record.
func startBoxes(record string) map[string]func(job string) string {
	return map[string]func(string) string{
		"container": startJob,
		"pod": func(job string) string {
			return strings.ReplaceAll(kubeStart(job), shellword.Quote(kubeJobFile), shellword.Quote(record))
		},
	}
}

// A JOB'S START HANDS IT NOTHING OF ITS OWN, in a container and in a pod, in
// every shell a box runs: no positional parameter, and a variable the run's
// environment names (lowercase names are a run's to choose) as the run set
// it, never what its start learned.
//
// Mutation: set the start in a variable named since, or start the job in the
// shell that holds the start in $1, and the job reads the tick.
func TestAJobsStartHandsItNothingOfItsOwn(t *testing.T) {
	t.Parallel()
	for shell, argv := range sweepShells(t) {
		for box, start := range startBoxes(filepath.Join(t.TempDir(), "job")) {
			t.Run(shell+"/"+box, func(t *testing.T) {
				t.Parallel()
				said := filepath.Join(t.TempDir(), "said")
				script := start(`printf %s "$#:${since-unset}" > `+shellword.Quote(said)) + "; wait"
				run := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", script)...) //nolint:gosec // the case's own script
				run.Env = append(os.Environ(), "since=the run's")
				if out, err := run.CombinedOutput(); err != nil {
					t.Fatalf("the start: %v: %s", err, out)
				}
				got, err := os.ReadFile(said) //nolint:gosec // the case's own file
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != "0:the run's" {
					t.Errorf("the job read $#:since as %q, want 0:the run's", got)
				}
			})
		}
	}
}

// A JOB'S HANDLE IS ITS OWN PROCESS, in a container and in a pod, in every
// shell a box runs: what its start answers is the process running the job's
// command, which Job polls and a kill or an end signals, never a copy of the
// starting shell, whose end would leave the job running.
//
// Mutation: start the job as `{ set --; job; } &`, and bash and mksh answer a
// copy of the shell.
func TestAJobsHandleIsItsOwnProcess(t *testing.T) {
	t.Parallel()
	// A program by its path, which every shell execs: busybox runs an applet it
	// finds by name, sleep among them, in the child it forked, so that child is
	// the job yet reads as the shell.
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	job := shellword.Quote(sleep) + " 30 > /dev/null 2>&1"
	for shell, argv := range sweepShells(t) {
		for box, start := range startBoxes(filepath.Join(t.TempDir(), "job")) {
			t.Run(shell+"/"+box, func(t *testing.T) {
				t.Parallel()
				// Output to a file, no pipe, as [TestAJobStartsAClockTickAfterWhatWasThere].
				out, err := os.Create(filepath.Join(t.TempDir(), "out"))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = out.Close() }()
				run := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", start(job))...) //nolint:gosec // the case's own script
				run.Stdout = out
				if err := run.Run(); err != nil {
					t.Fatalf("the start: %v", err)
				}
				said, err := os.ReadFile(out.Name())
				if err != nil {
					t.Fatal(err)
				}
				pid := trailingPID(string(said))
				if pid == "" {
					t.Fatalf("the start said %q", said)
				}
				t.Cleanup(func() {
					if n, err := strconv.Atoi(pid); err == nil {
						if proc, err := os.FindProcess(n); err == nil {
							_ = proc.Kill()
						}
					}
				})
				line, err := os.ReadFile("/proc/" + pid + "/cmdline")
				if err != nil {
					t.Fatal(err)
				}
				// A copy of the starting shell runs the start's script, and so names its report.
				if words := strings.ReplaceAll(string(line), "\x00", " "); !strings.Contains(words, sleep) ||
					strings.Contains(words, startLine) {
					t.Errorf("the start answered %s, running %q, not the job", pid, words)
				}
			})
		}
	}
}

// A POD RECORDS ITS JOB ONLY BY A START ITS EXEC NAMED, in every shell a box
// runs: "start group pid", or no record where the start named none, since a
// record missing its start would hand the sweep the group as one.
//
// Mutation: write the record whatever the start named, and a start with no
// /proc to read leaves one.
func TestAPodRecordsItsJobOnlyByAStartItsExecNamed(t *testing.T) {
	t.Parallel()
	for shell, argv := range sweepShells(t) {
		for name, readable := range map[string]bool{"a start named": true, "none named": false} {
			t.Run(shell+"/"+name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				record := filepath.Join(dir, "job")
				script := kubeStart("true")
				replace := map[string]string{shellword.Quote(kubeJobFile): shellword.Quote(record)}
				if !readable {
					replace["/proc/"] = filepath.Join(dir, "no-proc") + "/"
				}
				for from, to := range replace {
					if !strings.Contains(script, from) {
						t.Fatalf("the premise: a pod's start no longer names %s", from)
					}
					script = strings.ReplaceAll(script, from, to)
				}
				// Output to a file, no pipe, as [TestAJobStartsAClockTickAfterWhatWasThere].
				out, err := os.Create(filepath.Join(dir, "out"))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = out.Close() }()
				start := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", script)...) //nolint:gosec // the case's own script
				start.Stdout, start.SysProcAttr = out, &syscall.SysProcAttr{Setpgid: true}
				if err := start.Run(); err != nil {
					t.Fatalf("the start: %v", err)
				}
				said, err := os.ReadFile(out.Name())
				if err != nil {
					t.Fatal(err)
				}
				reported, named := reportedStart(string(said))
				if named != readable {
					t.Fatalf("the premise: the start said %q", said)
				}
				kept, err := os.ReadFile(record) //nolint:gosec // the case's own file
				if !readable {
					if !os.IsNotExist(err) {
						t.Fatalf("a start that named none recorded %q (%v)", kept, err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				want := fmt.Sprintf("%d %d %s", reported.start, start.Process.Pid, trailingPID(string(said)))
				if got := strings.TrimSpace(string(kept)); got != want {
					t.Errorf("the pod recorded %q, want %q", got, want)
				}
			})
		}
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
