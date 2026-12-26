package issuereport

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/panics"
	"github.com/crewlet/crewlet/internal/store"
)

// The child a crash case runs: this test binary, told which crash to have and
// where the runtime writes it.
const (
	crashChildEnv = "CREWLET_ISSUEREPORT_CRASH_CHILD"
	crashFileEnv  = "CREWLET_ISSUEREPORT_CRASH_FILE"
	crashCanary   = "Acme-Payroll-Corp jane.doe@acme.example"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv(crashChildEnv); mode != "" {
		crashChild(mode, os.Getenv(crashFileEnv))
		return
	}
	os.Exit(m.Run())
}

// crashChild arms the crash output as a node does, and crashes as mode says.
func crashChild(mode, path string) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		os.Exit(3)
	}
	if err := debug.SetCrashOutput(f, debug.CrashOptions{}); err != nil {
		os.Exit(3)
	}
	switch mode {
	case "panic":
		callsWritesNilMap()
	case "explicit":
		panic(crashCanary)
	case "concurrent":
		writesOneMapFromMany()
	case "overflow":
		debug.SetMaxStack(256 << 10)
		os.Exit(recursesForever(0))
	case "sync":
		unlocksAnUnlockedMutex()
	case "wait":
		// Blocked in a read, not asleep to the runtime, so no deadlock is raised
		// while the parent sends the signal it is waiting for.
		fmt.Fprintln(os.Stdout, "armed")
		_, _ = io.ReadAll(os.Stdin)
	}
	os.Exit(4)
}

//go:noinline
func writesOneMapFromMany() {
	shared := map[int]int{}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for i := 0; ; i++ {
				shared[i%64] = i
			}
		})
	}
	wg.Wait()
}

//go:noinline
func recursesForever(n int) int {
	if n < 0 {
		return 0
	}
	return recursesForever(n+1) + 1
}

//go:noinline
func unlocksAnUnlockedMutex() {
	var mu sync.Mutex
	mu.Unlock()
}

// crashed runs the child and reads what the runtime wrote.
func crashed(t *testing.T, mode string) (crash, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "crash")
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), crashChildEnv+"="+mode, crashFileEnv+"="+path)
	var exit *exec.ExitError
	if err := cmd.Run(); !errors.As(err, &exit) {
		t.Fatalf("the child did not crash: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	read, ok := parseCrash(string(raw))
	if !ok {
		t.Fatalf("the crash was not read:\n%s", raw)
	}
	return read, string(raw)
}

// THE CRASH THIS TOOLCHAIN WRITES IS READ, kind and place, from the runtime's
// own output rather than a sample of it: a Go release that changes the trace's
// shape fails here.
func TestTheCrashThisToolchainWritesIsRead(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		mode, site string
		kind       FatalKind
		panicKind  panics.Kind
	}{
		{"panic", "internal/issuereport.writesNilMap", FatalPanic, panics.KindNilMapWrite},
		{"explicit", "internal/issuereport.crashChild", FatalPanic, panics.KindExplicit},
		{"concurrent", "internal/issuereport.writesOneMapFromMany.func1", FatalConcurrentMap, ""},
		{"overflow", "internal/issuereport.recursesForever", FatalStackOverflow, ""},
		{"sync", "internal/issuereport.unlocksAnUnlockedMutex", FatalSyncMisuse, ""},
	} {
		t.Run(c.mode, func(t *testing.T) {
			t.Parallel()
			read, raw := crashed(t, c.mode)
			if read.kind != c.kind || read.panicKind != c.panicKind {
				t.Errorf("read %s/%s, want %s/%s:\n%s", read.kind, read.panicKind, c.kind, c.panicKind, raw)
			}
			signal := crashSignal(read)
			if signal.Location.Site != Site(c.site) || signal.Location.File == "" {
				t.Errorf("site = %+v, want %s and its file", signal.Location, c.site)
			}
			if len(signal.Frames) == 0 || signal.Frames[0].Function != signal.Location.Site || len(signal.Frames) > maxFrames {
				t.Errorf("frames = %+v", signal.Frames)
			}
			if signal.Held {
				t.Errorf("a crash in this package was held")
			}
			body, err := json.Marshal(signal.Facts)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(body), "Acme") || strings.Contains(read.frames[0].File, "Acme") {
				t.Errorf("a value reached the record: %s", body)
			}
		})
	}
}

// signalled runs the child, waits until it is armed and blocked, sends it sig, and
// reads what the runtime wrote. The child must end by that signal.
func signalled(t *testing.T, sig syscall.Signal) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "crash")
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), crashChildEnv+"=wait", crashFileEnv+"="+path)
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
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "armed\n" {
		t.Fatalf("the child did not arm: %q, %v", line, err)
	}
	if err := cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exit) {
		t.Fatalf("the child was not ended by the signal: %v", err)
	}
	_ = stdin.Close()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A SIGNAL ANOTHER PROCESS SENDS IS NO CRASH: a SIGQUIT asks for the goroutines and
// a kill's SIGABRT is SI_USER, so their output goes to stderr and is never reported.
// A native library's abort() is a SIGABRT of its own thread (sigcode -6), a crash.
func TestASignalSentFromOutsideIsNoCrash(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		sig  syscall.Signal
		head string
	}{
		{"a SIGQUIT asking for the goroutines", syscall.SIGQUIT, "SIGQUIT: quit"},
		{"a SIGABRT sent by kill", syscall.SIGABRT, "SIGABRT: abort"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			raw := signalled(t, c.sig)
			if !strings.HasPrefix(raw, c.head+"\n") {
				t.Fatalf("the runtime did not write %q first:\n%s", c.head, raw)
			}
			if read, ok := parseCrash(raw); ok {
				t.Errorf("read a crash %+v from a signal another process sent:\n%s", read, raw)
			}
		})
	}
	for _, c := range []struct {
		name, head string
		read       bool
	}{
		{"a native abort on its own thread", "SIGABRT: abort\nPC=0x1 m=0 sigcode=-6", true},
		{"a kill's abort", "SIGABRT: abort\nPC=0x1 m=0 sigcode=0", false},
		{"a quit with a sigcode", "SIGQUIT: quit\nPC=0x1 m=0 sigcode=-6", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			read, ok := parseCrash(moduleTrace(c.head, modulePrefix+"internal/x.f"))
			if ok != c.read {
				t.Fatalf("read %v, want %v: %+v", ok, c.read, read)
			}
		})
	}
}

// moduleTrace is a crash's output as the runtime writes it, the crashing
// goroutine's frames given.
func moduleTrace(head string, frames ...string) string {
	var b strings.Builder
	b.WriteString(head + "\n\ngoroutine 7 gp=0x1 m=0 mp=0x2 [running]:\n")
	for _, fn := range frames {
		b.WriteString(fn + "(0x140001, {0x2a, 0x3})\n\t/srv/acme/build/x.go:42 +0x1c fp=0x1 sp=0x2 pc=0x3\n")
	}
	b.WriteString("created by github.com/crewlet/crewlet/internal/x.start in goroutine 1\n\t/srv/acme/build/x.go:9 +0x9\n")
	return b.String()
}

// A CRASH IS READ BY ITS SHAPE AND THE RUNTIME'S FRAME NAMES, a host that ran out
// of memory or threads is no report at all, and the arguments are never kept.
func TestACrashIsReadByItsShape(t *testing.T) {
	t.Parallel()
	const fault = "[signal SIGSEGV: segmentation violation code=0x2 addr=0xdeadbeef000 pc=0x1045a6f70]"
	cases := []struct {
		name  string
		text  string
		kind  FatalKind
		read  bool
		sites int
	}{
		{"a native fault under the engine", moduleTrace(fault, "runtime.throw", "runtime.sigpanic",
			modulePrefix+"internal/store.(*DB).query"), FatalNativeFault, true, 1},
		{"a native fault on a thread of its own", fault + "\n\ngoroutine 9 [running]:\n" +
			"github.com/tursodatabase/turso-go.call(0x1)\n\t/go/pkg/turso.go:7 +0x1\n", FatalNativeFault, true, 0},
		{"every goroutine asleep", "\ngoroutine 1 [chan receive]:\n" + modulePrefix +
			"internal/x.wait()\n\t/srv/x.go:3 +0x1\n", FatalDeadlock, true, 0},
		{"out of memory", "\nruntime stack:\nruntime.throw({0x1, 0x2})\n\t/go/src/runtime/panic.go:1 +0x1\n" +
			"runtime.(*mcache).refill(0x1)\n\t/go/src/runtime/mcache.go:2 +0x1\n" + moduleTrace("", modulePrefix+"internal/x.f"),
			"", false, 0},
		{"no thread to be had", "\nruntime stack:\nruntime.throw({0x1, 0x2})\n\t/go/src/runtime/panic.go:1 +0x1\n" +
			"runtime.newosproc(0x1)\n\t/go/src/runtime/os_linux.go:2 +0x1\n", "", false, 0},
		{"another fatal error", moduleTrace("", "runtime.throw", modulePrefix+"internal/x.f"), FatalOther, true, 1},
		{"nothing written", "\n\n", "", false, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			read, ok := parseCrash(c.text)
			if ok != c.read || read.kind != c.kind {
				t.Fatalf("read %v %q, want %v %q", ok, read.kind, c.read, c.kind)
			}
			if got := len(read.frames); got != c.sites {
				t.Errorf("%d module frames, want %d: %+v", got, c.sites, read.frames)
			}
			for _, f := range read.frames {
				if strings.Contains(f.Function, "0x") || strings.Contains(f.Function, "(0") {
					t.Errorf("a frame kept its arguments: %q", f.Function)
				}
			}
			if !ok {
				return
			}
			signal := crashSignal(read)
			if c.sites == 0 && signal.Location.Site != "" {
				t.Errorf("a crash with no frame of the engine's named %s", signal.Location.Site)
			}
		})
	}
}

// A CRASH ANYBODY COULD STEER IS HELD: any module frame of the crashing goroutine,
// not only the few a report carries, in code that reads outside input or runs a
// tool call on a model's arguments.
func TestACrashOnAnExposedPathIsHeld(t *testing.T) {
	t.Parallel()
	deep := []string{modulePrefix + "internal/x.a", modulePrefix + "internal/x.b", modulePrefix + "internal/x.c",
		modulePrefix + "internal/x.d", modulePrefix + "internal/x.e", modulePrefix + "internal/x.f"}
	for name, c := range map[string]struct {
		frames []string
		held   bool
	}{
		"the engine's own":           {deep, false},
		"a webhook receiver on top":  {[]string{modulePrefix + "internal/api/webhooks.(*Receiver).github"}, true},
		"a tool call far down":       {slices.Concat(deep, []string{modulePrefix + "internal/agent/toolloop.(*dispatcher).execute"}), true},
		"a tool server's call below": {slices.Concat(deep[:1], []string{modulePrefix + "internal/mcp.(*Tool).Call"}), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			read, ok := parseCrash(moduleTrace("panic: runtime error: index out of range [3] with length 1", c.frames...))
			if !ok {
				t.Fatal("not read")
			}
			if signal := crashSignal(read); signal.Held != c.held {
				t.Errorf("held = %v, want %v", signal.Held, c.held)
			}
		})
	}
}

// A HELD REPORT IS KEPT AND NEVER SENT: the company's record holds it, frames and
// all, for a person to report privately, and the relay hears nothing.
func TestAHeldReportIsKeptAndNeverSent(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	read, _ := parseCrash(moduleTrace("panic: assignment to entry in nil map",
		modulePrefix+"internal/x.parse", modulePrefix+"internal/api/webhooks.(*Receiver).github"))
	signal := crashSignal(read)
	r.report.Observe(context.Background(), signal)
	entry, _ := entryOf(ClassProcessCrashed)
	component, at := entry.placeOf(signal.Location)
	fingerprint := entry.fingerprintOf(component, at.Site, nil, signal.Facts)
	var held coord.IssueReport
	waitFor(t, "the held record", func() bool {
		rec, found, err := r.fleet.IssueReport(context.Background(), string(fingerprint))
		held = rec
		return err == nil && found
	})
	r.idle()
	if held.Status != coord.IssueReportHeld || len(r.relay.received()) != 0 {
		t.Fatalf("record %+v, %d sent", held, len(r.relay.received()))
	}
	rows, err := r.report.List(context.Background())
	if err != nil || len(rows) != 1 || rows[0].Status != string(coord.IssueReportHeld) ||
		!strings.Contains(string(rows[0].Payload), `"frames"`) {
		t.Errorf("rows = %+v, %v", rows, err)
	}
}

// leaves writes files into a node's folder, as a process before this one did.
func leaves(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	kept := filepath.Join(dir, NextStartDir)
	if err := os.MkdirAll(kept, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(kept, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return kept
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// disarmed ends a case that armed the process's crash output.
func disarmed(t *testing.T) {
	t.Cleanup(func() { _ = debug.SetCrashOutput(nil, debug.CrashOptions{}) })
}

// EVERY BUILD KEEPS ITS CRASH, a development one's too, on a fresh file nobody else
// can read, and what the last process left is handed over once and deleted. Not
// parallel: crash output is the process's.
func TestTheLastCrashIsHandedOverOnce(t *testing.T) {
	disarmed(t)
	last := moduleTrace("panic: assignment to entry in nil map", modulePrefix+"internal/x.f")
	for name, origin := range map[string]Origin{"a release": releaseOrigin,
		"a development build": {Build: Build{Version: "dev"}}} {
		dir := t.TempDir()
		kept := leaves(t, dir, map[string]string{crashFile: last})
		n, err := OpenNextStart(dir, origin)
		if err != nil {
			t.Fatal(err)
		}
		armed, err := os.Stat(filepath.Join(kept, crashFile))
		if err != nil || armed.Size() != 0 || armed.Mode().Perm() != 0o600 {
			t.Fatalf("%s: crash output is not a fresh 0600 file: %v %v", name, armed, err)
		}
		left, err := n.Left()
		if err != nil || len(left) != 1 || left[0].Class != ClassProcessCrashed {
			t.Errorf("%s: handed over %+v, %v; want the crash", name, left, err)
		}
		if exists(filepath.Join(kept, leftCrashFile)) || !exists(filepath.Join(kept, crashFile)) {
			t.Errorf("%s: the last crash is still there, or this process's file is not", name)
		}
		if again, err := n.Left(); err != nil || again != nil {
			t.Errorf("%s: handed over again: %+v, %v", name, again, err)
		}
	}
}

// A CRASH NOBODY READ YET OUTLIVES A PROCESS THAT ENDED TOO SOON to apply a revision,
// and a newer crash takes its place. Not parallel: crash output is the process's.
func TestACrashWaitsForAProcessThatReadsIt(t *testing.T) {
	disarmed(t)
	older := moduleTrace("panic: assignment to entry in nil map", modulePrefix+"internal/x.older")
	newer := moduleTrace("panic: assignment to entry in nil map", modulePrefix+"internal/x.newer")
	for name, c := range map[string]struct {
		crash string
		want  Site
	}{
		"a process that did not crash": {"", "internal/x.older"},
		"a process that crashed too":   {newer, "internal/x.newer"},
	} {
		dir := t.TempDir()
		leaves(t, dir, map[string]string{leftCrashFile: older, crashFile: c.crash})
		n, err := OpenNextStart(dir, releaseOrigin)
		if err != nil {
			t.Fatal(err)
		}
		left, err := n.Left()
		if err != nil || len(left) != 1 || left[0].Location.Site != c.want {
			t.Errorf("after %s: handed over %+v, %v; want the crash at %s", name, left, err, c.want)
		}
	}
}

// t0Migration is a failed migration as a node keeps it.
var t0Migration = migrationMark{Estate: store.EstateNode, Version: "0150_a_session_that_ran_out_of_context_is_retired.sql",
	From: 149, Failure: store.MigrationConstraint}

// A FAILED MIGRATION IS KEPT ONLY ON A TAGGED RELEASE, for a failure of the
// engine's own, and handed over once by the next start: its file as the site, the
// two numbers and the driver's class. Not parallel: a start arms the process's
// crash output.
func TestAFailedMigrationIsReportedByTheNextStart(t *testing.T) {
	disarmed(t)
	failed := fmt.Errorf("engine: store: %w", &store.MigrationError{Estate: store.EstateNode,
		Version: t0Migration.Version, From: t0Migration.From, Failure: store.MigrationConstraint,
		Err: errors.New("store: apply schema: constraint failed: acme_payroll")})
	tagged := releaseOrigin
	pseudo := Origin{Build: Build{Version: "v0.1.1-0.20261106203610-4fa80e3baf3d", Commit: CommitHash(strings.Repeat("a", 40))}}
	for name, c := range map[string]struct {
		origin Origin
		err    error
		kept   bool
	}{
		"a tagged release":       {tagged, failed, true},
		"an unreleased build":    {pseudo, failed, false},
		"the host's failure":     {tagged, &store.MigrationError{Failure: store.MigrationEnvironment, Err: errors.New("busy")}, false},
		"no migration's failure": {tagged, errors.New("engine: the keyring is invalid"), false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			kept := leaves(t, dir, nil)
			n, err := OpenNextStart(dir, c.origin)
			if err != nil {
				t.Fatal(err)
			}
			if err := n.MigrationFailed(c.err); err != nil {
				t.Fatal(err)
			}
			if got := exists(filepath.Join(kept, migrationFile)); got != c.kept {
				t.Fatalf("kept = %v, want %v", got, c.kept)
			}
			if !c.kept {
				return
			}
			raw, _ := os.ReadFile(filepath.Join(kept, migrationFile))
			if strings.Contains(string(raw), "acme") {
				t.Errorf("the driver's words were kept: %s", raw)
			}
			next, err := OpenNextStart(dir, c.origin)
			if err != nil {
				t.Fatal(err)
			}
			left, err := next.Left()
			if err != nil || len(left) != 1 || left[0].Class != ClassMigrationFailed ||
				left[0].Location.Site != "internal/store/schema/node/"+Site(t0Migration.Version) {
				t.Fatalf("handed over %+v, %v", left, err)
			}
			if again, _ := next.Left(); len(again) != 0 || exists(filepath.Join(kept, migrationFile)) {
				t.Errorf("the failed migration was kept after it was handed over")
			}
		})
	}
}

// EVERY MIGRATION THIS BUILD CARRIES IS A SITE a failure of it may name: a file
// outside the shape would fall back to the class's own site and lose its issue.
func TestEveryMigrationFileIsASite(t *testing.T) {
	t.Parallel()
	for _, estate := range store.Estates {
		files := store.SchemaVersions(estate)
		if len(files) == 0 {
			t.Fatalf("the %s estate carries no migration", estate)
		}
		for _, file := range files {
			if at := MigrationLocationOf(string(estate), file); at.Site == "" {
				t.Errorf("%s/%s is not a migration site", estate, file)
			}
		}
	}
}
