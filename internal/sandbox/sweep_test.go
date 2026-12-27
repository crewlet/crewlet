//go:build unix

package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox/boxscripttest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// sweepProc is one process a case's process table holds.
type sweepProc struct {
	pid, parent, group, session int
	start                       int
	name, state                 string
}

// sweepShells are the shells a box's image runs /bin/sh as, each a
// prerequisite of the suite (ci.yml's "install every awk and shell a box may
// run"): dash (Debian, Ubuntu), bash (Fedora, RHEL, Arch), busybox's (Alpine)
// and mksh, whose integers are 32 bits ([boxscripttest]); and this machine's.
func sweepShells(t *testing.T) map[string][]string {
	t.Helper()
	shells := map[string][]string{"sh": {"/bin/sh"}}
	for _, name := range []string{"dash", "bash", "busybox", "mksh"} {
		at := prereqtest.OnPath(t, name, "a box's image may run its scripts under it",
			"install "+name+", as ci.yml does")
		shells[name] = []string{at}
		if name == "busybox" {
			shells[name] = []string{at, "sh"}
		}
	}
	return shells
}

// A SWEEP TAKES THE JOB'S PROCESSES AND NO OTHER, judged by when each started
// and by its line of parents, over a process table written as the kernel
// writes one.
//
// Mutation: judge by the start alone, and an exec of the engine's, what it
// runs and what a setup command's server started are taken; read a process's
// words from its first line, and one whose name holds a newline
// escapes; drop the check that pid 1 is the box's own, and the host's later
// processes are taken.
func TestASweepTakesTheJobsProcessesAndNoOther(t *testing.T) {
	t.Parallel()
	// The job: its first process, a child, one in a session of its own, and one
	// that named itself to be misread.
	job := []sweepProc{
		{pid: 30, parent: 1, group: 29, session: 29, start: 500},
		{pid: 31, parent: 30, group: 29, session: 29, start: 510},
		{pid: 33, parent: 1, group: 33, session: 33, start: 600},
		{pid: 35, parent: 33, group: 35, session: 35, start: 600, name: "a) S 0 0\n) S 0"},
	}
	others := []sweepProc{
		{pid: 1, parent: 0, group: 1, session: 1, start: 1},
		{pid: 7, parent: 1, group: 7, session: 7, start: 2},
		// A setup command's server, and what it started during the job.
		{pid: 20, parent: 1, group: 20, session: 20, start: 100},
		{pid: 21, parent: 20, group: 20, session: 20, start: 900},
		// An exec of the engine's during the job, and what it runs.
		{pid: 40, parent: 0, group: 40, session: 40, start: 700},
		{pid: 41, parent: 40, group: 40, session: 40, start: 701},
		{pid: 34, parent: 1, group: 34, session: 34, start: 650, state: "Z"},
	}
	own := []sweepProc{{pid: 50, parent: 0, group: 50, session: 50, start: 950}}
	// The box shares the host's pid 1: the exec's line of parents is the
	// container runtime's, down from it.
	shared := []sweepProc{
		{pid: 12, parent: 1, group: 12, session: 12, start: 3},
		{pid: 50, parent: 12, group: 50, session: 50, start: 950},
	}
	recorded := jobStart{start: 500, group: 29}
	for _, tc := range []struct {
		name  string
		job   jobStart
		first int
		table [][]sweepProc
		want  string
	}{
		{"its start recorded", recorded, 30, [][]sweepProc{job, others, own}, "live 30 31 33 35"},
		{"its first process gone", recorded, 30, [][]sweepProc{job[2:], others, own}, "live 33 35"},
		{"its exec led no group", jobStart{start: 500}, 30, [][]sweepProc{job, others, own}, "live 30 31 33 35"},
		{"nothing recorded", jobStart{}, 30, [][]sweepProc{job, others, own}, "live 30 31 33 35"},
		{"nothing recorded and its first process gone", jobStart{}, 30, [][]sweepProc{job[2:], others, own}, sweepUnidentified},
		{"nothing of it left", recorded, 30, [][]sweepProc{others, own}, "live"},
		{"the host's processes shared", recorded, 30, [][]sweepProc{job, others, shared}, "live 30 31"},
		{"the host's processes shared, and no group", jobStart{start: 500}, 30, [][]sweepProc{job, others, shared}, sweepUnidentified},
	} {
		for shell, argv := range sweepShells(t) {
			t.Run(tc.name+"/"+shell, func(t *testing.T) {
				t.Parallel()
				proc := t.TempDir()
				for _, group := range tc.table {
					for _, p := range group {
						writeStat(t, proc, p)
					}
				}
				script := sweepKnown(tc.job, tc.first) + sweepScan + sweepReady + `echo "live$live"`
				for from, to := range map[string]string{"/proc/": proc + "/", `"$$"`: "50"} {
					if !strings.Contains(script, from) {
						t.Fatalf("the premise: the sweep no longer names %s", from)
					}
					script = strings.ReplaceAll(script, from, to)
				}
				out, err := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", script)...).CombinedOutput() //nolint:gosec // the case's own script
				if got := strings.TrimSpace(string(out)); err != nil || got != tc.want {
					t.Fatalf("the sweep found %q (%v), want %q", got, err, tc.want)
				}
			})
		}
	}
}

// writeStat writes p's line as /proc/<pid>/stat holds it, under dir.
func writeStat(t *testing.T, dir string, p sweepProc) {
	t.Helper()
	name, state := p.name, p.state
	if name == "" {
		name = "sh"
	}
	if state == "" {
		state = "S"
	}
	at := filepath.Join(dir, fmt.Sprint(p.pid))
	if err := os.Mkdir(at, 0o700); err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf("%d (%s) %s %d %d %d%s %d 0 0\n", p.pid, name, state, p.parent, p.group, p.session,
		strings.Repeat(" 0", 15), p.start)
	if err := os.WriteFile(filepath.Join(at, "stat"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
}

// WHAT A SWEEP COULD NOT DO IS AN ERROR THAT SAYS SO, and an end that left
// nothing is none.
//
// Mutation: read the exit status alone, and a job left running reads ended.
func TestASweepsAnswerSaysWhatIsLeft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		res  ExecResult
		want string
	}{
		{ExecResult{}, ""},
		{ExecResult{Stdout: "a banner\n" + sweepLeft + " 41 42\n"}, "pids 41 42"},
		{ExecResult{Stdout: sweepUnidentified + "\n"}, ErrJobUnidentified.Error()},
		{ExecResult{ExitCode: 127, Stderr: "no shell"}, "no shell"},
	} {
		err := swept("box-1", 30, tc.res)
		if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("swept(%+v) = %v, want it to say %q", tc.res, err, tc.want)
		}
	}
}

// EVERY SCRIPT THIS PACKAGE RUNS IN A BOX HOLDS ITS NUMBERS IN A SHELL OF
// 32-BIT INTEGERS (go doc ./internal/sandbox/boxscripttest): a sweep's starts
// are clock ticks since boot, past 2³¹ after 248 days.
//
// Mutation: compare a start with -lt or -ge, and the sweep goes red.
func TestEveryBoxScriptOfTheSandboxHoldsItsNumbersInAShellOf32BitIntegers(t *testing.T) {
	t.Parallel()
	scan, _ := kubeKeepScan([]string{"a secret"})
	scripts := map[string]string{
		"a sweep's end":          sweepKnown(jobStart{start: 5, group: 7}, 9) + sweepScan + sweepReady + sweepEnd,
		"a sweep's stop":         sweepScan + sweepReady + sweepTell("STOP"),
		"a pod's sweep":          kubeSweep(sweepEnd),
		"a start's report":       "sleep 1 & " + startReport,
		"a start's gap":          jobGap + "sleep 1 & " + startReport,
		"a pod's write":          kubeWriting("/home/box/f", "/home/box/.s", 5),
		"a pod's streamed write": kubeLanding("/home/box/f", "/home/box/.s", 5),
		"a pod's read":           kubeOpen("/home/box/f", kubeSought),
		"a kept pod's scan":      scan,
		"a home file's resolve":  homeResolveScript,
		"a home write's drop":    homeDropScript,
		"a home writes' clear":   homeClearScript,
		"a home file's judge":    homeWritableScript,
		"a landing's emptying":   landedScript(DefaultHome, []landing{{Path: "/srv/f"}}, nil),
		"a write beyond a home":  writingBy(beyondWalk, "/srv/f", "/srv/.s", 5, true),
		"a stream beyond a home": landingBy(beyondWalk, "/srv/f", "/srv/.s", 5, true),
		"a read beyond a home":   openBy(beyondWalk, "/srv/f", kubeSought),
		"a command's frame":      frameAll,
		"a frame with an input":  frameLines,
	}
	for which, script := range scripts {
		for _, unheld := range boxscripttest.Unheld(script) {
			t.Errorf("%s %s", which, unheld)
		}
	}
	read := map[string]bool{"execframe.go": true, "kube_box.go": true, "kube_kept.go": true, "sweep.go": true}
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	numeric := regexp.MustCompile(`\$\(\(| -(gt|ge|lt|le|eq|ne) |\bwc -[cl]\b`)
	for _, f := range files {
		name := f.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if numeric.Match(src) && !read[name] {
			t.Errorf("%s holds a script reading a number this case does not read", name)
		}
	}
}

// A START PAST 2³¹ IS ORDERED BY ITS DIGITS, in every shell a box runs, up to
// eighteen: a host up 248 days at 100 ticks a second.
//
// Mutation: compare the high digits alone, or the low ones, and a pair goes
// the other way.
func TestAStartPastTwoToTheThirtyFirstIsOrderedByItsDigits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a, b   string
		before bool
	}{
		{"5", "7", true}, {"7", "5", false}, {"7", "7", false},
		{"2147483647", "2147483648", true}, {"2147483648", "2147483647", false},
		{"999999999", "1000000000", true}, {"9999999999", "10000000000", true},
		{"3000000001", "3000000002", true}, {"3000000002", "3000000001", false},
		{"3000000000", "3000000000", false}, {"2999999999", "3000000000", true},
		{"4000000000", "3999999999", false}, {"100000000000000001", "100000000000000002", true},
		{"200000000000000000", "100000000000000009", false},
	} {
		for shell, argv := range sweepShells(t) {
			script := sweepScan + `if before ` + tc.a + ` ` + tc.b + `; then echo yes; else echo no; fi`
			out, err := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", script)...).CombinedOutput() //nolint:gosec // the case's own script
			if got := strings.TrimSpace(string(out)) == "yes"; err != nil || got != tc.before {
				t.Errorf("%s: %s before %s answers %q (%v), want %v", shell, tc.a, tc.b, out, err, tc.before)
			}
		}
	}
}

// A PROCESS BORN WHILE A BOX IS READ IS THE SWEEP'S. The job's pid 30 forks
// 31 and exits after /proc was listed and before 30's record is read, so that
// listing holds nothing of the job and never names 31; the next one does. A
// kill that took the first for nothing left would end while 31 forks on.
//
// Mutation: list /proc once a scan, and the job reads as ended.
func TestAProcessBornWhileABoxIsReadIsSwept(t *testing.T) {
	t.Parallel()
	table := []sweepProc{
		{pid: 1, parent: 0, group: 1, session: 1, start: 1},
		{pid: 20, parent: 1, group: 20, session: 20, start: 100},
		{pid: 30, parent: 1, group: 29, session: 29, start: 500},
		{pid: 50, parent: 0, group: 50, session: 50, start: 950},
	}
	for shell, argv := range sweepShells(t) {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()
			proc, later := t.TempDir(), t.TempDir()
			for _, p := range table {
				writeStat(t, proc, p)
			}
			writeStat(t, later, sweepProc{pid: 31, parent: 1, group: 29, session: 29, start: 510})
			scan := strings.Replace(sweepScan, "words() {", "listed() {", 1)
			fork := `words() { if [ "$1" = 30 ] && ! [ -e /proc/31 ]; then mv ` + shellword.Quote(later+"/31") +
				` /proc/31 && rm -r /proc/30; fi; listed "$1"; }` + "\n"
			script := sweepKnown(jobStart{start: 500, group: 29}, 30) + scan + fork + sweepReady + `echo "live$live"`
			script = strings.ReplaceAll(strings.ReplaceAll(script, "/proc/", proc+"/"), `"$$"`, "50")
			out, err := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", script)...).CombinedOutput() //nolint:gosec // the case's own script
			if got := strings.TrimSpace(string(out)); err != nil || got != "live 31" {
				t.Fatalf("the sweep found %q (%v), want 31, born while /proc was read", got, err)
			}
		})
	}
}

// A JOB PAST 2³¹ TICKS IS JUDGED AS ONE BELOW IT, its line of parents
// included, and A LISTING THAT STAYS TORN LEAVES IT UNIDENTIFIED, whether the
// torn line is a process's or the sweep's own: a /proc that hides a parent
// never reads as nothing to end.
//
// Mutation: take a torn listing as a whole one, and the job reads as ended.
func TestATornListingLeavesTheJobUnidentified(t *testing.T) {
	t.Parallel()
	const late = 3000000000
	job := []sweepProc{
		{pid: 30, parent: 1, group: 29, session: 29, start: late + 500},
		{pid: 31, parent: 30, group: 29, session: 29, start: late + 510},
		{pid: 33, parent: 1, group: 33, session: 33, start: late + 600},
	}
	base := []sweepProc{
		{pid: 1, parent: 0, group: 1, session: 1, start: 1},
		{pid: 20, parent: 1, group: 20, session: 20, start: late + 100},
		{pid: 21, parent: 20, group: 20, session: 20, start: late + 900},
		{pid: 50, parent: 0, group: 50, session: 50, start: late + 950},
	}
	hidden := sweepProc{pid: 36, parent: 99, group: 36, session: 36, start: late + 800}
	ownHidden := []sweepProc{{pid: 1, parent: 0, group: 1, session: 1, start: 1},
		{pid: 50, parent: 99, group: 50, session: 50, start: late + 950}}
	recorded := jobStart{start: late + 500, group: 29}
	for _, tc := range []struct {
		name  string
		table [][]sweepProc
		want  string
	}{
		{"whole, past 2³¹", [][]sweepProc{job, base}, "live 30 31 33"},
		{"a process's parent hidden", [][]sweepProc{job, base, {hidden}}, sweepUnidentified},
		{"the sweep's own parent hidden", [][]sweepProc{job, ownHidden}, sweepUnidentified},
	} {
		for shell, argv := range sweepShells(t) {
			t.Run(tc.name+"/"+shell, func(t *testing.T) {
				t.Parallel()
				proc := t.TempDir()
				for _, group := range tc.table {
					for _, p := range group {
						writeStat(t, proc, p)
					}
				}
				script := sweepKnown(recorded, 30) + sweepScan + sweepReady + `echo "live$live"`
				script = strings.ReplaceAll(strings.ReplaceAll(script, "/proc/", proc+"/"), `"$$"`, strconv.Itoa(50))
				out, err := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", script)...).CombinedOutput() //nolint:gosec // the case's own script
				if got := strings.TrimSpace(string(out)); err != nil || got != tc.want {
					t.Fatalf("the sweep found %q (%v), want %q", got, err, tc.want)
				}
			})
		}
	}
}
