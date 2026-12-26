package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// ran is the package set a case says the run covered.
func ran(pkgs ...string) map[string]bool {
	out := map[string]bool{}
	for _, p := range pkgs {
		out[p] = true
	}
	return out
}

// THE UNLISTED DIRECTION. A skip nothing declares is the whole point.
func TestAnUndeclaredSkipIsReported(t *testing.T) {
	t.Parallel()

	unlisted, stale := Judge([]Skip{
		{Package: "internal/nowhere", Test: "TestSomethingQuietlyOff"},
	}, wholeRun("internal/nowhere"))

	if len(unlisted) != 1 || unlisted[0].Test != "TestSomethingQuietlyOff" {
		t.Errorf("unlisted = %v, want the one undeclared skip", unlisted)
	}
	if len(stale) != 0 {
		t.Errorf("stale = %v, want none — no Always entry names that package", stale)
	}
}

// A declared skip passes, whichever When it carries.
func TestADeclaredSkipIsAccepted(t *testing.T) {
	t.Parallel()

	for _, a := range allowed {
		if a.When != Environment {
			continue
		}
		unlisted, _ := Judge([]Skip{{Package: a.Package, Test: a.Test}}, wholeRun(a.Package))
		if len(unlisted) != 0 {
			t.Errorf("%s %s is on the allowlist and was reported unlisted", a.Package, a.Test)
		}
		return
	}
	t.Fatal("no Environment entry to exercise; this case is asserting about nothing")
}

// THE STALENESS DIRECTION, and the scoping that makes it usable.
//
// An Always entry whose test reported nothing is judged only where its
// package PASSED on an unnarrowed run ([coverage]): there every test ran to
// its result, so one that did not is not there to skip. Both halves matter,
// and the second is why this gate was briefly unusable: a run that did not
// cover the package says nothing about the entry. `make test` and
// `make test-solo` each cover one half of the tree, so without the scoping
// each target fails on the other's entries.
func TestAnAlwaysEntryIsJudgedOnlyWhereItsPackagePassedUnnarrowed(t *testing.T) {
	t.Parallel()

	var probe Allowance
	for _, a := range allowed {
		if a.When == Always {
			probe = a
			break
		}
	}
	if probe.Test == "" {
		t.Fatal("no Always entry to exercise; this case is asserting about nothing")
	}

	t.Run("a passing run of every test of its package never ran it", func(t *testing.T) {
		t.Parallel()
		_, stale := Judge(nil, wholeRun(probe.Package))
		if !slices.ContainsFunc(stale, func(s Skip) bool { return s.Test == probe.Test }) {
			t.Errorf("stale = %v, want %s — a passing unnarrowed run of its package "+
				"never ran it, so it was renamed or deleted", stale, probe.Test)
		}
	})

	t.Run("a passing run of its package narrowed away from it", func(t *testing.T) {
		t.Parallel()
		cov := wholeRun(probe.Package)
		cov.narrowed = map[string]bool{probe.Package: true}
		_, stale := Judge(nil, cov)
		if slices.ContainsFunc(stale, func(s Skip) bool { return s.Test == probe.Test }) {
			t.Errorf("%s was called stale by a run of its package that a -run or "+
				"-skip narrowed; the filter left it out", probe.Test)
		}
	})

	t.Run("its package was not in the run", func(t *testing.T) {
		t.Parallel()
		_, stale := Judge(nil, wholeRun("internal/somewhere-else"))
		if slices.ContainsFunc(stale, func(s Skip) bool { return s.Test == probe.Test }) {
			t.Errorf("%s was called stale by a run that did not cover its package; "+
				"each test target covers one half of the tree", probe.Test)
		}
	})
}

// wholeRun is the coverage of a passing run of every test in pkgs that
// reported none of them: what a run covering those packages says when the
// declared tests are not there.
func wholeRun(pkgs ...string) coverage {
	return coverage{passed: ran(pkgs...), reported: map[string]bool{}}
}

// stream renders test2json records, each {Action, Package, Test} with the
// package given as its short path, into the stream read consumes.
func stream(t *testing.T, records ...[3]string) report {
	t.Helper()
	lines := make([]string, 0, len(records))
	for _, rec := range records {
		e := map[string]string{"Action": rec[0], "Package": "github.com/crewlet/crewlet/" + rec[1]}
		if rec[2] != "" {
			e["Test"] = rec[2]
		}
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(b))
	}
	return read(bufio.NewScanner(strings.NewReader(strings.Join(lines, "\n"))), devNull(t))
}

// coverageOf is what main judges a read stream by.
func coverageOf(r report, narrowed bool) coverage {
	cov := coverage{passed: r.passed(), reported: r.reported, narrowed: map[string]bool{}}
	for p := range r.ran {
		cov.narrowed[p] = narrowed
	}
	return cov
}

// firstAlways is an Always entry to exercise, and the case fails rather than
// asserting about nothing when the table has none.
func firstAlways(t *testing.T) Allowance {
	t.Helper()
	for _, a := range allowed {
		if a.When == Always {
			return a
		}
	}
	t.Fatal("no Always entry to exercise; this case is asserting about nothing")
	return Allowance{}
}

// firstMeasured is the same for the measured table.
func firstMeasured(t *testing.T) Measurement {
	t.Helper()
	if len(measured) == 0 {
		t.Fatal("no measured entry to exercise; this case is asserting about nothing")
	}
	return measured[0]
}

// A TEST A -run FILTER LEFT OUT SAYS NOTHING ABOUT ITS ENTRY.
//
// The bug this replaced: `go test -run X ./internal/store` exited 1 on every
// one of the package's Always entries, with every test that ran green,
// because a package that ran was taken to have run every test declared in it.
func TestAnAlwaysSkipItsRunFilteredOutIsNotStale(t *testing.T) {
	t.Parallel()
	probe := firstAlways(t)

	r := stream(t,
		[3]string{"run", probe.Package, "TestSomethingElseEntirely"},
		[3]string{"pass", probe.Package, "TestSomethingElseEntirely"},
		[3]string{"pass", probe.Package, ""},
	)
	_, stale := Judge(r.skipped, coverageOf(r, true))
	if slices.ContainsFunc(stale, func(s Skip) bool { return s.Package == probe.Package }) {
		t.Errorf("stale = %v on a run narrowed to another test of %s; a test that never "+
			"started under a filter says nothing about its entry", stale, probe.Package)
	}
}

// A STRUCTURAL SKIP THAT STOPPED SKIPPING IS STALE, filtered run or not: the
// test reported a result, so the run judged it, and it passed instead of
// skipping.
func TestAnAlwaysSkipThatRanAndPassedIsStale(t *testing.T) {
	t.Parallel()
	probe := firstAlways(t)

	r := stream(t,
		[3]string{"run", probe.Package, probe.Test},
		[3]string{"pass", probe.Package, probe.Test},
		[3]string{"pass", probe.Package, ""},
	)
	for _, narrowed := range []bool{true, false} {
		_, stale := Judge(r.skipped, coverageOf(r, narrowed))
		if !slices.ContainsFunc(stale, func(s Skip) bool {
			return s.Package == probe.Package && s.Test == probe.Test
		}) {
			t.Errorf("narrowed=%v: stale = %v, want %s %s — it started and passed "+
				"instead of skipping", narrowed, stale, probe.Package, probe.Test)
		}
	}
}

// A MEASUREMENT A -run FILTER LEFT OUT HAS NOT STOPPED REPORTING.
func TestAMeasurementItsRunFilteredOutIsNotStale(t *testing.T) {
	t.Parallel()
	m := firstMeasured(t)

	r := stream(t,
		[3]string{"run", m.Package, "TestSomethingElseEntirely"},
		[3]string{"pass", m.Package, "TestSomethingElseEntirely"},
		[3]string{"pass", m.Package, ""},
	)
	if stale := JudgeMeasured(r.measuredSeen, coverageOf(r, true)); len(stale) != 0 {
		t.Errorf("stale = %v on a run narrowed to another test of %s; the filter left "+
			"the measurement out", stale, m.Package)
	}
}

// A DECLARED TEST ITS BINARY DIED UNDER IS NOT STALE, filtered run or not.
//
// It started and never reported: the -timeout panic inside it, a sibling's
// panic, or the race detector's abort while it sat paused under t.Parallel.
// The stream has its `run` record, no result for it, and then the package's
// `fail`. That says nothing about whether it would have skipped or measured,
// and judging it by the `run` told the reader of a measurement that hit the
// timeout to rename or drop its entry — the wrong defect, on a run that is red
// already.
func TestADeclaredTestItsBinaryDiedUnderIsNotStale(t *testing.T) {
	t.Parallel()
	probe, m := firstAlways(t), firstMeasured(t)

	r := stream(t,
		[3]string{"run", probe.Package, probe.Test},
		[3]string{"output", probe.Package, probe.Test},
		[3]string{"fail", probe.Package, ""},
		[3]string{"run", m.Package, m.Test},
		[3]string{"output", m.Package, m.Test},
		[3]string{"fail", m.Package, ""},
	)
	for _, narrowed := range []bool{true, false} {
		cov := coverageOf(r, narrowed)
		if _, stale := Judge(r.skipped, cov); slices.ContainsFunc(stale, func(s Skip) bool {
			return s.Package == probe.Package && s.Test == probe.Test
		}) {
			t.Errorf("narrowed=%v: stale = %v: %s %s was judged although its binary "+
				"died under it", narrowed, stale, probe.Package, probe.Test)
		}
		if stale := JudgeMeasured(r.measuredSeen, cov); len(stale) != 0 {
			t.Errorf("narrowed=%v: stale = %v: a measurement was judged although its "+
				"binary died under it", narrowed, stale)
		}
	}
}

// A DECLARED TEST THAT IS NOT THERE IS STALE on a run of every test of its
// package — the half of the gate that judging only started tests would lose.
//
// Unnarrowed, every test of a package that ran starts, so a declared one that
// did not was renamed or deleted, and the table would otherwise describe a
// test that no longer exists for ever: a measurement printing nothing, an
// Always entry excusing nothing.
func TestADeclaredTestThatNoLongerExistsIsStaleOnARunOfEveryTest(t *testing.T) {
	t.Parallel()
	probe, m := firstAlways(t), firstMeasured(t)

	r := stream(t,
		[3]string{"run", probe.Package, "TestSomethingElseEntirely"},
		[3]string{"pass", probe.Package, "TestSomethingElseEntirely"},
		[3]string{"pass", probe.Package, ""},
		[3]string{"run", m.Package, "TestSomethingElseEntirely"},
		[3]string{"pass", m.Package, "TestSomethingElseEntirely"},
		[3]string{"pass", m.Package, ""},
	)
	cov := coverageOf(r, false)
	if _, stale := Judge(r.skipped, cov); !slices.ContainsFunc(stale, func(s Skip) bool {
		return s.Package == probe.Package && s.Test == probe.Test
	}) {
		t.Errorf("stale = %v, want %s %s — an unnarrowed run of its package never "+
			"started it", stale, probe.Package, probe.Test)
	}
	if stale := JudgeMeasured(r.measuredSeen, cov); !slices.ContainsFunc(stale, func(s Skip) bool {
		return s.Package == m.Package && s.Test == m.Test
	}) {
		t.Errorf("stale = %v, want %s %s — an unnarrowed run of its package never "+
			"started it", stale, m.Package, m.Test)
	}
}

// A PACKAGE THAT FAILED SAYS NOTHING ABOUT THE TESTS IT NEVER STARTED.
//
// A binary that panicked under one test, was stopped by -failfast or hit the
// timeout never reached the rest, so a declared test it did not start is not
// one that was renamed or deleted, and saying so sends the reader after the
// wrong defect on a run that is red already. Unnarrowed, the package ran: only
// its result tells the two apart.
func TestADeclaredTestAPackageDiedBeforeIsNotStale(t *testing.T) {
	t.Parallel()
	probe, m := firstAlways(t), firstMeasured(t)

	r := stream(t,
		[3]string{"run", probe.Package, "TestThatPanicked"},
		[3]string{"fail", probe.Package, ""},
		[3]string{"run", m.Package, "TestThatPanicked"},
		[3]string{"fail", m.Package, ""},
	)
	cov := coverageOf(r, false)
	if _, stale := Judge(r.skipped, cov); slices.ContainsFunc(stale, func(s Skip) bool {
		return s.Package == probe.Package && s.Test == probe.Test
	}) {
		t.Errorf("stale = %v: %s %s was judged in a package that failed before "+
			"starting it", stale, probe.Package, probe.Test)
	}
	if stale := JudgeMeasured(r.measuredSeen, cov); len(stale) != 0 {
		t.Errorf("stale = %v: a measurement was judged in a package that failed "+
			"before starting it", stale)
	}
}

// WHETHER A COMMAND NARROWS ITS PACKAGES' TESTS is read from every spelling
// `go test` accepts, because a missed one fails a targeted run on entries it
// never ran, and a false one stops an unnarrowed run catching a renamed test.
func TestACommandLineThatNamesRunOrSkipNarrowsTheRun(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		args    []string
		goflags string
		want    bool
	}{
		{"every test", []string{"test", "-race", "-json", "./internal/store"}, "-p=1", false},
		{"-run and its value", []string{"test", "-json", "./internal/store", "-run", "TestX"}, "", true},
		{"-run=value", []string{"test", "-run=TestX", "./internal/store"}, "", true},
		{"--run", []string{"test", "--run", "TestX", "./internal/store"}, "", true},
		{"-skip", []string{"test", "-skip", "TestX", "./internal/store"}, "", true},
		{"-test.run after -args", []string{"test", "./internal/store", "-args", "-test.run=TestX"}, "", true},
		{"-run in GOFLAGS", []string{"test", "./internal/store"}, "-p=1 -run=TestX", true},
		{"an empty -run selects every test", []string{"test", "-run", "", "./internal/store"}, "", false},
		{"an empty -run= selects every test", []string{"test", "-run=", "./internal/store"}, "", false},
		{"a bare GOFLAGS -run takes no following word", []string{"test", "./internal/store"}, "-run -p=1", false},
		{"a flag merely ending in run", []string{"test", "-dryrun", "x", "./internal/store"}, "", false},
	} {
		if got := narrows(tc.args, tc.goflags); got != tc.want {
			t.Errorf("%s: narrows(%q, %q) = %v, want %v", tc.name, tc.args, tc.goflags, got, tc.want)
		}
	}
}

// A PACKAGE-LEVEL skip record is not a test skipping.
//
// `go test -json` emits Action "skip" with no Test name for a package that has
// no test files, and this tree has several. Counting those reports a number
// nobody can act on and goes red the day somebody adds a package without tests
// — the trap any naive `jq 'select(.Action=="skip")'` falls into.
func TestAPackageWithNoTestFilesIsNotASkippedTest(t *testing.T) {
	t.Parallel()

	stream := strings.Join([]string{
		`{"Action":"skip","Package":"github.com/crewlet/crewlet/static"}`,
		`{"Action":"skip","Package":"github.com/crewlet/crewlet/internal/x","Test":"TestReal"}`,
	}, "\n")

	r := read(bufio.NewScanner(strings.NewReader(stream)), devNull(t))
	if len(r.skipped) != 1 || r.skipped[0].Test != "TestReal" {
		t.Errorf("skipped = %v, want only the named test", r.skipped)
	}
	if !r.ran["static"] || !r.ran["internal/x"] {
		t.Errorf("ran = %v, want both packages — a package-level record still says it ran", r.ran)
	}
}

// IT RENDERS WHAT PLAIN `go test` RENDERS, and carries the verdict.
//
// Three properties, and each is load-bearing. A FAILING test's output is
// flushed, because that is the only thing anybody debugs from. A PASSING
// test's is not — `-json` implies verbose, so echoing everything would print a
// line per passing subtest and make a CI log tens of times longer than before
// this joined the pipeline, which is how a gate gets taken back out. And a
// failure is REPORTED, because in a pipeline make sees the last command's
// status, so `go test`'s own exit code is gone by the time this runs.
func TestItRendersLikePlainGoTestAndCarriesTheVerdict(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "out")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	const pkg = "github.com/crewlet/crewlet/internal/x"
	stream := strings.Join([]string{
		`{"Action":"output","Package":"` + pkg + `","Test":"TestQuiet","Output":"noise from a passing test\n"}`,
		`{"Action":"pass","Package":"` + pkg + `","Test":"TestQuiet"}`,
		`{"Action":"output","Package":"` + pkg + `","Test":"TestA","Output":"--- FAIL: TestA\n"}`,
		`{"Action":"fail","Package":"` + pkg + `","Test":"TestA"}`,
		`{"Action":"output","Package":"` + pkg + `","Output":"FAIL\tinternal/x\t1.2s\n"}`,
		`not json at all, a toolchain line`,
	}, "\n")

	r := read(bufio.NewScanner(strings.NewReader(stream)), f)
	f.Close()

	if len(r.failed) != 1 {
		t.Errorf("failed = %v, want the one failure", r.failed)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rendered := string(raw)

	if !strings.Contains(rendered, "--- FAIL: TestA") {
		t.Errorf("a failing test's output was not flushed, which is the only "+
			"thing anybody debugs from:\n%s", rendered)
	}
	if strings.Contains(rendered, "noise from a passing test") {
		t.Errorf("a passing test's output was echoed; -json implies verbose, so "+
			"this makes every CI log tens of times longer than plain `go test`:\n%s", rendered)
	}
	if !strings.Contains(rendered, "FAIL\tinternal/x") {
		t.Errorf("the package result line was not rendered:\n%s", rendered)
	}
	if !strings.Contains(rendered, "not json at all") {
		t.Errorf("a non-JSON line was swallowed; go test writes build errors "+
			"around the stream and a gate that ate them hides the one failure "+
			"nobody can debug without them:\n%s", rendered)
	}
}

// A BUILD FAILURE IS A FAILURE, and it looks like nothing from in here.
//
// When a package does not compile, `go test -json` emits a package-level
// `fail` with no per-test record at all — nothing was built, so no test ever
// ran. A gate counting only named tests hands make a zero exit over a tree
// that does not build, and it is the LAST command in the pipeline, so its
// status is the only one make sees. Measured before failedPkgs existed:
// internal/textcut with an undefined symbol in a _test.go file went through
// this program and exited 0.
func TestABuildFailureIsCarried(t *testing.T) {
	t.Parallel()

	const pkg = "github.com/crewlet/crewlet/internal/x"
	stream := strings.Join([]string{
		`{"Action":"output","Package":"` + pkg + `","Output":"# ` + pkg + ` [test]\n"}`,
		`{"Action":"output","Package":"` + pkg + `","Output":"./x_test.go:5:1: undefined: nope\n"}`,
		`{"Action":"fail","Package":"` + pkg + `"}`,
	}, "\n")

	r := read(bufio.NewScanner(strings.NewReader(stream)), devNull(t))

	if len(r.failed) != 0 {
		t.Errorf("failed = %v, want none — nothing compiled, so no test ran", r.failed)
	}
	if len(r.failedPkgs) != 1 || r.failedPkgs[0] != "internal/x" {
		t.Errorf("failedPkgs = %v, want the package that would not build", r.failedPkgs)
	}
}

// THE VERDICT, and the two ways a build reports green over a suite that did
// not run. Both were review findings on the shape this replaced.
//
// The gate used to be the LAST command of a shell pipeline, so make saw only
// its status and `go test`'s was gone. A producer killed mid-run — an OOM, a
// signal, a runner going away — emits a truncated stream with no failure
// record in it, and every other check here reads that as a clean pass. And a
// producer that died before its FIRST record left the gate printing "no test
// skipped" and exiting 0, certifying nothing.
func TestARunThatDidNotFinishIsNotAPass(t *testing.T) {
	t.Parallel()

	killed := errors.New("signal: killed")

	cases := []struct {
		name     string
		r        report
		producer error
		broken   bool
		code     int
		says     string
	}{
		{
			name:     "killed after some packages, no failure recorded",
			r:        report{ran: ran("internal/a", "internal/b"), tests: 3},
			producer: killed,
			code:     1,
			says:     "did not finish",
		},
		{
			name:     "died before emitting anything",
			r:        report{ran: map[string]bool{}},
			producer: killed,
			code:     1,
			says:     "did not finish",
		},
		{
			name: "exited 0 having reported no package at all",
			r:    report{ran: map[string]bool{}},
			code: 1,
			says: "no suite ran",
		},
		{
			name:     "a real failure is reported as one, not as an unfinished run",
			r:        report{ran: ran("internal/a"), tests: 4, failed: []string{"internal/a TestX"}},
			producer: errors.New("exit status 1"),
			code:     1,
			says:     "1 test(s) failed",
		},
		{
			name:     "a build failure, which has no failing test in it",
			r:        report{ran: ran("internal/a"), tests: 0, failedPkgs: []string{"internal/a"}},
			producer: errors.New("exit status 2"),
			code:     1,
			says:     "in 1 package(s)",
		},
		{
			name:   "declarations disagree",
			r:      report{ran: ran("internal/a"), tests: 7},
			broken: true,
			code:   1,
			says:   "disagree",
		},
		{
			name: "a clean run",
			r:    report{ran: ran("internal/a", "internal/b"), tests: 12},
			code: 0,
			says: "12 test(s), none skipped",
		},
		{
			name: "a clean run with declared skips",
			r: report{
				ran:     ran("internal/a"),
				tests:   5,
				skipped: []Skip{{Package: "internal/a", Test: "TestT"}},
			},
			code: 0,
			says: "1 skip(s) of 5 test(s)",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			code, note := Verdict(c.r, c.producer, c.broken)
			if code != c.code {
				t.Errorf("exit = %d, want %d (%s)", code, c.code, note)
			}
			if !strings.Contains(note, c.says) {
				t.Errorf("note = %q, want it to mention %q", note, c.says)
			}
		})
	}
}

// EVERY ENTRY CARRIES A REASON, and the reason has a job.
//
// An allowlist whose entries say "backend cannot" is a list of excuses; the
// ones worth having say where the coverage lives instead. This cannot check
// that a sentence is true, so it checks the two things it can: that somebody
// wrote one, and that the When is a value this program acts on.
func TestEveryAllowanceIsWellFormed(t *testing.T) {
	t.Parallel()

	seen := map[Skip]bool{}
	for _, a := range allowed {
		key := Skip{Package: a.Package, Test: a.Test}
		switch {
		case a.Package == "" || a.Test == "":
			t.Errorf("an allowance names no test: %+v", a)
		case a.When != Always && a.When != Environment:
			t.Errorf("%s %s has When %q, which this gate does not act on",
				a.Package, a.Test, a.When)
		case len(a.Why) < 40:
			t.Errorf("%s %s has no real reason (%q); an entry must say what is "+
				"NOT being checked and where that coverage lives instead",
				a.Package, a.Test, a.Why)
		case seen[key]:
			t.Errorf("%s %s is listed twice", a.Package, a.Test)
		}
		seen[key] = true
	}
	if len(allowed) == 0 {
		t.Fatal("the allowlist is empty; this guard is asserting about nothing")
	}
	t.Logf("%d declared skips", len(allowed))
}

// THE TIMINGS TIME WHAT PASSED, AND NOTHING ELSE.
//
// internal/solo/partition reads this file to decide which packages start
// first, so a FAILED package's elapsed time would teach the next run that it
// is short because it broke, and start it late; its passed tests go with it.
// A package cut off mid-run has no result to time. A package with no test
// files is timed (as a zero) rather than left out, where it would weigh the
// half's median.
//
// Under each passed package, its TOP-LEVEL tests that passed or skipped, in
// name order: a subtest is inside its parent's seconds, so its own line would
// count it twice.
func TestTheTimingsTimeWhatPassed(t *testing.T) {
	t.Parallel()

	const (
		passed    = "github.com/crewlet/crewlet/internal/a"
		noTests   = "github.com/crewlet/crewlet/static"
		failed    = "github.com/crewlet/crewlet/internal/c"
		truncated = "github.com/crewlet/crewlet/internal/d"
	)
	stream := strings.Join([]string{
		`{"Action":"start","Package":"` + passed + `"}`,
		`{"Action":"run","Package":"` + passed + `","Test":"TestX"}`,
		`{"Action":"run","Package":"` + passed + `","Test":"TestX/sub"}`,
		`{"Action":"pass","Package":"` + passed + `","Test":"TestX/sub","Elapsed":4}`,
		`{"Action":"pass","Package":"` + passed + `","Test":"TestX","Elapsed":12.1}`,
		`{"Action":"run","Package":"` + passed + `","Test":"TestSkipped"}`,
		`{"Action":"skip","Package":"` + passed + `","Test":"TestSkipped","Elapsed":0.004}`,
		`{"Action":"run","Package":"` + passed + `","Test":"TestB"}`,
		`{"Action":"pass","Package":"` + passed + `","Test":"TestB","Elapsed":0.5}`,
		`{"Action":"pass","Package":"` + passed + `","Elapsed":12.5}`,
		`{"Action":"skip","Package":"` + noTests + `","Elapsed":0}`,
		`{"Action":"run","Package":"` + failed + `","Test":"TestY"}`,
		`{"Action":"fail","Package":"` + failed + `","Test":"TestY","Elapsed":3}`,
		`{"Action":"fail","Package":"` + failed + `","Elapsed":3.25}`,
		// Cut off mid-package: records, and no result of its own.
		`{"Action":"start","Package":"` + truncated + `"}`,
		`{"Action":"run","Package":"` + truncated + `","Test":"TestZ"}`,
	}, "\n")

	r := read(bufio.NewScanner(strings.NewReader(stream)), devNull(t))
	var got strings.Builder
	if err := writeTimings(&got, r, nil); err != nil {
		t.Fatal(err)
	}
	want := passed + "\t12.500\t0.000\n" +
		passed + "\tTestB\t0.500\n" +
		passed + "\tTestSkipped\t0.004\n" +
		passed + "\tTestX\t12.100\n" +
		noTests + "\t0.000\t0.000\n"
	if got.String() != want {
		t.Errorf("timings =\n%s\nwant\n%s", got.String(), want)
	}
}

// runMain is the environment variable that makes this test binary run
// skipgate's own main, so a case can drive the program the Makefile runs
// rather than the functions it is made of.
const runMain = "SKIPGATE_TEST_RUN_MAIN"

// emitStream, as this binary's first argument under runMain, makes it the
// PRODUCER instead: it prints the file the next argument names, as a stream,
// and ignores the rest — so a case can hand skipgate a command line carrying
// whatever go test flags it is judging. An argument rather than a variable,
// because skipgate's own process and the producer it starts share one
// environment, and only the producer is handed this.
const emitStream = "-skipgate-test-emit"

// burnAndExit makes this test binary, started with no exec argument, burn a
// fixed amount of CPU and exit with the code it names: the test binary the
// wrapper's case runs.
const burnAndExit = "SKIPGATE_TEST_BURN_AND_EXIT"

func TestMain(m *testing.M) {
	if code := os.Getenv(burnAndExit); code != "" && (len(os.Args) < 2 || os.Args[1] != execMode) {
		buf := make([]byte, 1<<20)
		for range 64 {
			_ = sha256.Sum256(buf)
		}
		n, _ := strconv.Atoi(code)
		os.Exit(n)
	}
	if os.Getenv(runMain) == "1" {
		if len(os.Args) > 2 && os.Args[1] == emitStream {
			b, err := os.ReadFile(os.Args[2])
			if err != nil {
				os.Exit(2)
			}
			os.Stdout.Write(b)
			return
		}
		main()
		return
	}
	os.Exit(m.Run())
}

// THE PROGRAM READS THE NARROWING FROM THE COMMAND IT RUNS, end to end.
//
// One stream, two command lines: a package that ran, a test of it that is
// not the declared one, and nothing else. Handed a -run, skipgate passes it —
// the targeted run this fix exists for. Handed none, the declared test's
// absence is a fact about the test, and the gate fails naming it as renamed
// or deleted rather than as a skip that stopped firing.
func TestTheGateJudgesTheCommandItRuns(t *testing.T) {
	t.Parallel()
	probe := firstAlways(t)

	pkg := "github.com/crewlet/crewlet/" + probe.Package
	gate := gateOver(t,
		`{"Action":"run","Package":"`+pkg+`","Test":"TestSomethingElseEntirely"}`,
		`{"Action":"pass","Package":"`+pkg+`","Test":"TestSomethingElseEntirely"}`,
		`{"Action":"pass","Package":"`+pkg+`"}`,
	)

	if out, err := gate("-run", "TestSomethingElseEntirely"); err != nil {
		t.Errorf("a run narrowed with -run failed on an entry whose test it never "+
			"started (%v):\n%s", err, out)
	}
	out, err := gate()
	if err == nil {
		t.Fatalf("a run of every test of %s passed without the declared %s:\n%s",
			probe.Package, probe.Test, out)
	}
	if !strings.Contains(out, probe.Test+" is allowed as When: Always and NEVER RAN") {
		t.Errorf("the missing test was not named as one that never ran:\n%s", out)
	}
}

// THE PROGRAM JUDGES A NEVER-STARTED TEST BY ITS PACKAGE'S RESULT, end to
// end: a package whose binary died under another test fails the run, and the
// gate names no declared test of it as renamed or deleted, since the binary
// never reached it.
func TestTheGateNamesNoMissingTestInAPackageThatDied(t *testing.T) {
	t.Parallel()
	probe := firstAlways(t)

	pkg := "github.com/crewlet/crewlet/" + probe.Package
	gate := gateOver(t,
		`{"Action":"run","Package":"`+pkg+`","Test":"TestThatPanicked"}`,
		`{"Action":"output","Package":"`+pkg+`","Test":"TestThatPanicked","Output":"panic: boom\n"}`,
		`{"Action":"fail","Package":"`+pkg+`"}`,
	)

	out, err := gate()
	if err == nil {
		t.Fatalf("a run whose package failed passed:\n%s", out)
	}
	if strings.Contains(out, probe.Test+" is allowed as When: Always") {
		t.Errorf("a declared test of a package that died before reaching it was "+
			"judged stale:\n%s", out)
	}
}

// THE PROGRAM CALLS NO TEST ITS BINARY DIED UNDER STALE, end to end: the
// measurement hit the -timeout, so the stream has its `run`, its output and
// then the package's `fail`. The run fails on that, and the gate tells nobody
// to rename or drop the entry, nor that a structural skip stopped firing.
func TestTheGateCallsNoTestItsBinaryDiedUnderStale(t *testing.T) {
	t.Parallel()
	probe, m := firstAlways(t), firstMeasured(t)

	var lines []string
	for _, d := range [][2]string{{probe.Package, probe.Test}, {m.Package, m.Test}} {
		pkg := "github.com/crewlet/crewlet/" + d[0]
		lines = append(lines,
			`{"Action":"run","Package":"`+pkg+`","Test":"`+d[1]+`"}`,
			`{"Action":"output","Package":"`+pkg+`","Test":"`+d[1]+`","Output":"panic: test timed out\n"}`,
			`{"Action":"fail","Package":"`+pkg+`"}`,
		)
	}
	out, err := gateOver(t, lines...)()
	if err == nil {
		t.Fatalf("a run whose packages failed passed:\n%s", out)
	}
	for _, wrong := range []string{
		probe.Test + " is allowed as When: Always",
		m.Test + " is declared in the measured table",
	} {
		if strings.Contains(out, wrong) {
			t.Errorf("a declared test its binary died under was judged stale (%q):\n%s",
				wrong, out)
		}
	}
}

// gateOver writes a test2json stream of lines and returns a function that runs
// skipgate's main over a producer that prints it, handing that producer the
// given go test flags — so a case controls both the stream and the command
// line skipgate reads its narrowing from.
func gateOver(t *testing.T, lines ...string) func(producerFlags ...string) (string, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stream.json")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return func(producerFlags ...string) (string, error) {
		args := append([]string{"--", os.Args[0], emitStream, path}, producerFlags...)
		cmd := exec.CommandContext(t.Context(), os.Args[0], args...)
		// GOFLAGS emptied, so the runner's own cannot narrow a case.
		cmd.Env = append(os.Environ(), runMain+"=1", "GOFLAGS=")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
}

// UNDER -every-package A PACKAGE THAT RAN NO TEST FAILS THE RUN BY NAME, end
// to end, and without it the same stream passes: a half of the suite holds
// packages with no test files, and `make test-gates` holds none. Mutation: drop
// the flag's reading in main, or the verdict's case, and the run passes.
func TestAGateThatRanNoTestFailsTheRun(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "stream.json")
	if err := os.WriteFile(path, []byte(`{"Action":"run","Package":"github.com/crewlet/crewlet/internal/judge","Test":"TestTheTree"}
{"Action":"pass","Package":"github.com/crewlet/crewlet/internal/judge","Test":"TestTheTree"}
{"Action":"pass","Package":"github.com/crewlet/crewlet/internal/judge"}
{"Action":"output","Package":"github.com/crewlet/crewlet/internal/hollow","Output":"testing: warning: no tests to run\n"}
{"Action":"pass","Package":"github.com/crewlet/crewlet/internal/hollow"}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	gate := func(flags ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), os.Args[0], append(flags, "--", os.Args[0], emitStream, path)...)
		cmd.Env = append(os.Environ(), runMain+"=1", "GOFLAGS=")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := gate(); err != nil {
		t.Errorf("a half with a package of no tests failed (%v):\n%s", err, out)
	}
	out, err := gate("-every-package")
	if err == nil {
		t.Fatalf("a gate that ran no test passed:\n%s", out)
	}
	if want := "1 package(s) ran no test, and -every-package says each must: internal/hollow"; !strings.Contains(out, want) {
		t.Errorf("the verdict does not say %q:\n%s", want, out)
	}
}

// A -timings PATH THAT CANNOT BE WRITTEN FAILS BEFORE THE SUITE RUNS.
//
// The file is the run's last product, so a path that cannot take it — a
// directory that does not exist, a typo in TEST_TIMINGS — used to be found
// only once every package had run: a quarter of an hour of race suite, then
// an exit that said nothing about which tests had failed. So the file is
// created before the test command starts, and the command here would leave a
// mark if it ever did.
func TestATimingsPathThatCannotBeWrittenFailsBeforeTheSuiteRuns(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	mark := filepath.Join(dir, "the suite ran")
	cmd := exec.CommandContext(t.Context(), os.Args[0],
		"-timings", filepath.Join(dir, "no such directory", "timings.tsv"),
		"--", "sh", "-c", `touch "$0"`, mark)
	cmd.Env = append(os.Environ(), runMain+"=1")
	out, err := cmd.CombinedOutput()

	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 {
		t.Fatalf("skipgate exited %v, want 2 (a usage error):\n%s", err, out)
	}
	if !strings.Contains(string(out), "TEST_TIMINGS") {
		t.Errorf("the refusal does not name the make variable to change:\n%s", out)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Errorf("the test command ran before the -timings path was refused")
	}
}

// A PREVIOUS RUN'S TIMINGS DO NOT OUTLIVE A RUN THAT MEASURED NOTHING.
//
// A path reused across runs — the one CONTRIBUTING.md shows — is read by the
// next run as this one's measurement, so a run that never produced a stream
// (here, a command that does not exist) must leave the file empty rather
// than leave the last run's numbers to be trusted.
func TestAPreviousRunsTimingsDoNotOutliveARunThatMeasuredNothing(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "timings.tsv")
	if err := os.WriteFile(path, []byte("github.com/crewlet/crewlet/internal/old\t99.000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0],
		"-timings", path, "--", filepath.Join(t.TempDir(), "no such command"))
	cmd.Env = append(os.Environ(), runMain+"=1")
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("skipgate exited 0 over a command that could not start:\n%s", out)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("the previous run's timings survived a run that measured nothing:\n%s", got)
	}
}

func devNull(t *testing.T) *os.File {
	t.Helper()
	f, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// A PACKAGE THAT DIED UNDER A TEST SAYS WHAT THAT TEST WAS SAYING.
//
// A test that never reports a result (a panic, the race detector, a TestMain
// that exits) leaves its buffered output dropped, and the package fails with a
// bare `FAIL pkg 103s` and NOT ONE WORD about why. Asserted: the OUTPUT, not
// the count nobody could act on, and the header, because a name is how a
// reader scanning a hundred-package log finds the one that stopped.
func TestAPackageThatDiedUnderATestPrintsWhatItWasSaying(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "out")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	const pkg = "github.com/crewlet/crewlet/internal/x"
	const later = "github.com/crewlet/crewlet/internal/z"
	// THE SHAPE A DEAD BINARY LEAVES: a test running, its output, and then
	// the package's own failure with no terminal record for the test.
	stream := strings.Join([]string{
		`{"Action":"run","Package":"` + pkg + `","Test":"TestQuiet"}`,
		`{"Action":"output","Package":"` + pkg + `","Test":"TestQuiet","Output":"noise from a passing test\n"}`,
		`{"Action":"pass","Package":"` + pkg + `","Test":"TestQuiet"}`,
		`{"Action":"run","Package":"` + pkg + `","Test":"TestDies"}`,
		`{"Action":"output","Package":"` + pkg + `","Test":"TestDies","Output":"panic: send on closed channel\n"}`,
		`{"Action":"output","Package":"` + pkg + `","Test":"TestDies","Output":"goroutine 41 [running]:\n"}`,
		`{"Action":"output","Package":"` + pkg + `","Output":"FAIL\tinternal/x\t103.4s\n"}`,
		`{"Action":"fail","Package":"` + pkg + `","Elapsed":103.4}`,
		// A PACKAGE AFTER IT, because the suite runs 120 of them and the
		// flush has to happen where the reader is looking.
		`{"Action":"output","Package":"` + later + `","Output":"ok  \tinternal/z\t1.0s\n"}`,
		`{"Action":"pass","Package":"` + later + `"}`,
	}, "\n")

	r := read(bufio.NewScanner(strings.NewReader(stream)), f)
	f.Close()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rendered := string(raw)

	if !strings.Contains(rendered, "panic: send on closed channel") {
		t.Errorf("the dead test's own output was dropped, which leaves a bare "+
			"FAIL line and nothing to debug from:\n%s", rendered)
	}
	if !strings.Contains(rendered, "goroutine 41 [running]") {
		t.Errorf("only part of the dead test's output was flushed:\n%s", rendered)
	}
	if !strings.Contains(rendered, "TestDies") {
		t.Errorf("the output was printed without naming the test it came from, "+
			"so nothing in a hundred-package log points at it:\n%s", rendered)
	}
	// AND THE PASSING TEST IS STILL QUIET. The fix must not turn `-json`'s
	// implied verbosity back on — that is the thing that makes somebody take
	// this gate back out of the pipeline, after which the skips are invisible
	// again.
	if strings.Contains(rendered, "noise from a passing test") {
		t.Errorf("a passing test's output came back with the fix:\n%s", rendered)
	}
	if r.orphaned != 1 {
		t.Errorf("orphaned = %d, want the one test that never reported", r.orphaned)
	}
	// AND IT IS FLUSHED WHERE THE READER IS LOOKING — beside its own
	// package's FAIL line, not at the bottom of a stream carrying 120 other
	// packages. Both flush sites print it; only the one on the package's own
	// `fail` record puts it here, and a suite this size is exactly the
	// difference between a diagnosis and a search.
	panicAt := strings.Index(rendered, "panic: send on closed channel")
	nextPkg := strings.Index(rendered, "ok  \tinternal/z")
	if panicAt < 0 || nextPkg < 0 {
		t.Fatalf("the fixture did not render both packages:\n%s", rendered)
	}
	if panicAt > nextPkg {
		t.Errorf("the dead test's output was flushed only at the end of the "+
			"stream, so in a real run it lands after every other package "+
			"rather than beside its own FAIL line:\n%s", rendered)
	}
}

// AND A STREAM THAT JUST STOPS STILL SAYS WHERE IT GOT TO.
//
// The package flush above needs a package-level `fail` record to hang off. A
// TRUNCATED stream has none — a producer killed by an OOM, a signal or a
// runner going away, which is the case [Verdict]'s first branch exists for —
// so the last test's buffered output is the only evidence of where the run
// reached, and dropping it leaves "the test command exited signal: killed"
// over a log that names no test at all.
func TestATruncatedStreamStillPrintsTheTestItStoppedUnder(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "out")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	const pkg = "github.com/crewlet/crewlet/internal/x"
	// No package record of any kind: the producer died mid-test.
	stream := strings.Join([]string{
		`{"Action":"run","Package":"` + pkg + `","Test":"TestSlow"}`,
		`{"Action":"output","Package":"` + pkg + `","Test":"TestSlow","Output":"holding 3 of 4 leases\n"}`,
	}, "\n")

	r := read(bufio.NewScanner(strings.NewReader(stream)), f)
	f.Close()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "holding 3 of 4 leases") {
		t.Errorf("a truncated stream's last output was dropped, so the run "+
			"that did not finish names no test at all:\n%s", raw)
	}
	if !strings.Contains(string(raw), "TestSlow") {
		t.Errorf("the output was not attributed to the test it stopped "+
			"under:\n%s", raw)
	}
	if r.orphaned != 1 {
		t.Errorf("orphaned = %d, want the one test that never reported", r.orphaned)
	}
}

// AND THE VERDICT NAMES THE PACKAGE AND SAYS WHAT KIND OF FAILURE IT IS.
//
// `0 test(s) failed in 1 package(s)` is the line that shipped, over a stream
// covering 120 packages. It refuses to say which one, and it leaves the reader
// to work out that a package failing with no failing test is three different
// things — it did not build, its binary stopped under a test, or it failed
// after its last test finished. The orphan count is what separates the first
// from the rest, so the sentence turns on it.
func TestTheVerdictNamesAPackageThatFailedWithNoFailingTest(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		r    report
		want []string
	}{
		"a binary that stopped under a test": {
			r: report{
				failedPkgs: []string{"internal/engine"},
				tests:      812,
				orphaned:   1,
				ran:        ran("internal/engine"),
			},
			want: []string{"internal/engine", "ORPHANED", "1 test(s) had output"},
		},
		"a package that would not build": {
			r: report{
				failedPkgs: []string{"internal/x"},
				tests:      812,
				ran:        ran("internal/x"),
			},
			want: []string{"internal/x", "did not build", "all there is"},
		},
		// A NAMED FAILURE STILL READS AS ONE. The extra sentence is for the
		// case with no failing test, and adding it to every red run would
		// bury the test name that is already the answer.
		"an ordinary failing test": {
			r: report{
				failed:     []string{"internal/x TestA"},
				failedPkgs: []string{"internal/x"},
				tests:      812,
				ran:        ran("internal/x"),
			},
			want: []string{"1 test(s) failed", "internal/x"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			code, note := Verdict(tc.r, nil, false)
			if code != 1 {
				t.Fatalf("code = %d, want a failure", code)
			}
			for _, want := range tc.want {
				if !strings.Contains(note, want) {
					t.Errorf("the verdict does not say %q:\n%s", want, note)
				}
			}
			if len(tc.r.failed) > 0 && strings.Contains(note, "did not build") {
				t.Errorf("a named failing test got the no-failing-test "+
					"explanation, which buries the name that is the answer:\n%s", note)
			}
		})
	}
}

// THE CPU LINE SAYS WHAT THE COMMAND USED, AND SAYS SO WHEN IT CANNOT.
//
// The line is how a CI log tells a CPU-bound shard from one that waits: the
// CPU used over the wall time is the average number of busy CPUs, printed
// against the CPUs the run had. A command that never exited must not print a
// zero, which reads as a run that sat idle, and a run too short to have a wall
// time must not divide by it.
func TestTheCPULineSaysWhatTheCommandUsed(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		used, wall time.Duration
		cpus       int
		want       string
	}{
		{3612 * time.Second, 1057 * time.Second, 4,
			"skipgate: the run used 3612 CPU-seconds in 1057 s, 3.4 of 4 CPUs busy on average"},
		{300 * time.Second, 1200 * time.Second, 4,
			"skipgate: the run used 300 CPU-seconds in 1200 s, 0.2 of 4 CPUs busy on average"},
		{0, 0, 2,
			"skipgate: the run used 0 CPU-seconds in 0 s, 0.0 of 2 CPUs busy on average"},
	} {
		if got := cpuLine(c.used, c.wall, c.cpus); got != c.want {
			t.Errorf("cpuLine(%v, %v, %d) =\n%q\nwant\n%q", c.used, c.wall, c.cpus, got, c.want)
		}
	}
	if got, want := cpuUse(false, 0, time.Minute, 4), "skipgate: the command did not exit, so the CPU it used is unknown"; got != want {
		t.Errorf("cpuUse of a command that did not exit = %q, want %q", got, want)
	}
}

// THE SLOWEST LIST IS THE LONGEST FIRST, SUBTESTS INCLUDED, AND NO MORE.
//
// A suite run as subtests of one test spends its time in those subtests,
// and the -timings file stops at the top level, so the list is where they
// are seen: it must rank them beside top-level tests, cut at n, break ties
// by name so two runs of one measurement print one list, and print nothing
// for a run that timed nothing rather than a header over an empty list.
func TestTheSlowestListIsTheLongestFirst(t *testing.T) {
	t.Parallel()

	timed := []timedTest{
		{"internal/a", "TestShort", 0.5},
		{"internal/b", "TestSuite/case_two", 40},
		{"internal/a", "TestTie", 7},
		{"internal/b", "TestSuite", 61.25},
		{"internal/a", "TestAlsoTie", 7},
		{"internal/c", "TestSkipped", 0},
	}
	got := slowest(timed, 4)
	want := "skipgate: the 4 slowest tests and subtests:\n" +
		"     61.250s  internal/b TestSuite\n" +
		"     40.000s  internal/b TestSuite/case_two\n" +
		"      7.000s  internal/a TestAlsoTie\n" +
		"      7.000s  internal/a TestTie\n"
	if got != want {
		t.Errorf("slowest(…, 4) =\n%s\nwant\n%s", got, want)
	}
	if got := slowest(timed[:2], 25); !strings.HasPrefix(got, "skipgate: the 2 slowest") {
		t.Errorf("slowest of 2 timed tests, asked for 25, =\n%s\nwant a list of the 2", got)
	}
	if got := slowest(nil, 25); got != "" {
		t.Errorf("slowest of nothing = %q, want nothing printed", got)
	}
}

// A TEST IS TIMED BY WHEN SOME PART OF IT RAN, NOT BY ITS OWN ELAPSED, AND
// NOT BY HOW LONG IT WAITED; THE TIMINGS GIVE IT ITS SHARE OF THE WALL.
//
// Its own Elapsed stops when its body returns, before its parallel subtests
// run, and run-to-result counts the time they sat queued. Its busy time, which
// the slowest list prints, is the union of the stretches some part of it ran;
// a `=== CONT` that only marks switched output is no resume. The -timings file
// divides each second among the tests and subtests running in it ([shares]):
// 64 of these 202 s had one running, so the shares sum to 64.
func TestATestIsTimedByWhenSomePartOfItRan(t *testing.T) {
	t.Parallel()

	const pkg = "github.com/crewlet/crewlet/internal/a"
	at := func(seconds int) string {
		return time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC).Add(time.Duration(seconds) * time.Second).
			Format(time.RFC3339Nano)
	}
	ev := func(action, test string, seconds int, elapsed float64) string {
		return `{"Time":"` + at(seconds) + `","Action":"` + action + `","Package":"` + pkg +
			`","Test":"` + test + `","Elapsed":` + strconv.FormatFloat(elapsed, 'f', -1, 64) + `}`
	}
	stream := strings.Join([]string{
		// A suite: its body returns at once, its one parallel case runs a
		// minute.
		ev("run", "TestSuite", 0, 0),
		ev("run", "TestSuite/case", 0, 0),
		ev("pause", "TestSuite/case", 0, 0),
		ev("cont", "TestSuite/case", 0, 0),
		ev("pass", "TestSuite/case", 60, 60),
		ev("pass", "TestSuite", 60, 0.25),
		// A parallel test held thirty seconds for a slot, then ten running,
		// with a CONT in the middle that only marks switched output.
		ev("run", "TestWaited", 0, 0),
		ev("pause", "TestWaited", 1, 0),
		ev("cont", "TestWaited", 31, 0),
		ev("cont", "TestWaited", 35, 0),
		ev("pass", "TestWaited", 41, 11),
		// A table whose two parallel cases queued behind the package, a
		// hundred and two hundred seconds, and ran a second each: two
		// seconds of it ran, whatever its result's stamp says.
		ev("run", "TestQueued", 0, 0),
		ev("run", "TestQueued/x", 0, 0),
		ev("pause", "TestQueued/x", 0, 0),
		ev("run", "TestQueued/y", 0, 0),
		ev("pause", "TestQueued/y", 0, 0),
		ev("cont", "TestQueued/x", 100, 0),
		ev("pass", "TestQueued/x", 101, 1),
		ev("cont", "TestQueued/y", 200, 0),
		ev("pass", "TestQueued/y", 201, 1),
		ev("pass", "TestQueued", 201, 0),
		// A table whose cases' own names hold a slash, as t.Run(mode+"/"+name)
		// makes them: each is ONE subtest of the table, never one of a
		// "TestSlashed/normal" that never ran. They queued 120 s and ran a
		// second each.
		ev("run", "TestSlashed", 0, 0),
		ev("run", "TestSlashed/normal/a", 0, 0),
		ev("pause", "TestSlashed/normal/a", 0, 0),
		ev("run", "TestSlashed/seal/a", 0, 0),
		ev("pause", "TestSlashed/seal/a", 0, 0),
		ev("cont", "TestSlashed/normal/a", 120, 0),
		ev("pass", "TestSlashed/normal/a", 121, 1),
		ev("cont", "TestSlashed/seal/a", 121, 0),
		ev("pass", "TestSlashed/seal/a", 122, 1),
		ev("pass", "TestSlashed", 122, 0),
		// Sequential cases with the body's own work around them: all of it
		// ran, eight seconds.
		ev("run", "TestInTurn", 0, 0),
		ev("run", "TestInTurn/a", 1, 0),
		ev("pass", "TestInTurn/a", 3, 2),
		ev("run", "TestInTurn/b", 4, 0),
		ev("pass", "TestInTurn/b", 6, 2),
		ev("pass", "TestInTurn", 8, 8),
		`{"Time":"` + at(202) + `","Action":"pass","Package":"` + pkg + `","Elapsed":202}`,
	}, "\n")

	r := read(bufio.NewScanner(strings.NewReader(stream)), devNull(t))
	var got strings.Builder
	if err := writeTimings(&got, r, nil); err != nil {
		t.Fatal(err)
	}
	// [0,1] three ran (TestSuite's case, TestWaited, TestInTurn's body); then
	// two at a time, the case beside TestInTurn's body or a case of it, to 8;
	// the case alone to 31, beside TestWaited to 41, alone to 60; then each
	// queued case alone for its second.
	want := pkg + "\t202.000\t0.000\n" +
		pkg + "\tTestInTurn\t3.833\n" +
		pkg + "\tTestQueued\t2.000\n" +
		pkg + "\tTestSlashed\t2.000\n" +
		pkg + "\tTestSuite\t50.833\n" +
		pkg + "\tTestWaited\t5.333\n"
	if got.String() != want {
		t.Errorf("timings =\n%s\nwant\n%s", got.String(), want)
	}
	for _, busy := range []string{"60.000s  internal/a TestSuite/case", "11.000s  internal/a TestWaited", "8.000s  internal/a TestInTurn"} {
		if list := slowest(r.timed, 10); !strings.Contains(list, busy) {
			t.Errorf("the slowest list does not time each test by when it ran (%q):\n%s", busy, list)
		}
	}
}

// A TEST IS NEVER CREDITED WITH A SILENCE THAT FOLLOWS IT. test2json holds a
// result back until the binary's next `===` or `---` line and stamps it then,
// so the last test to finish before a long quiet one is stamped at the quiet
// one's end. Its Elapsed says it ended sooner; Elapsed is rounded, so a test
// ends no more than elapsedSlack past it.
//
// Mutation: end a test at its stamp, count a table's Elapsed from its start,
// not take off what its body used, drop the slack, or forget what a test ran
// before t.Parallel held it, and a case goes red.
func TestASilenceIsCreditedToTheTestThatRanThroughIt(t *testing.T) {
	t.Parallel()

	const pkg = "github.com/crewlet/crewlet/internal/a"
	at := func(seconds float64) string {
		return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC).
			Add(time.Duration(seconds * float64(time.Second))).Format(time.RFC3339Nano)
	}
	ev := func(action, test string, stamp float64, elapsed ...float64) string {
		e := map[string]any{"Time": at(stamp), "Action": action, "Package": pkg, "Test": test}
		if len(elapsed) > 0 {
			e["Elapsed"] = elapsed[0]
		}
		line, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		return string(line)
	}
	for _, tc := range []struct {
		name   string
		events []string
		shares map[string]float64
		// busy is what the slowest list times each test and subtest at.
		busy map[string]float64
	}{
		{
			// Three run at once. TestLast ends at 2 s, and its result comes
			// with TestQuiet's, 98 s later.
			name: "a quiet test between two short ones",
			events: []string{
				ev("run", "TestFirst", 0), ev("pause", "TestFirst", 0),
				ev("run", "TestQuiet", 0), ev("pause", "TestQuiet", 0),
				ev("run", "TestLast", 0), ev("pause", "TestLast", 0),
				ev("cont", "TestFirst", 0), ev("cont", "TestQuiet", 0), ev("cont", "TestLast", 0),
				ev("pass", "TestFirst", 1, 1),
				ev("pass", "TestLast", 100, 2),
				ev("pass", "TestQuiet", 100, 100),
			},
			// [0,1] shared by three, to 2.005 by two, the rest TestQuiet's.
			shares: map[string]float64{"TestFirst": 0.333, "TestLast": 0.836, "TestQuiet": 98.831},
			busy:   map[string]float64{"TestFirst": 1, "TestLast": 2.005, "TestQuiet": 100},
		},
		{
			// Held a minute by t.Parallel after a second of its own: its
			// Elapsed counts both stretches, so three seconds were left.
			name: "a test that had run before it was held",
			events: []string{
				ev("run", "TestHeld", 0), ev("pause", "TestHeld", 1),
				ev("run", "TestQuiet", 1), ev("pause", "TestQuiet", 1),
				ev("cont", "TestQuiet", 1), ev("cont", "TestHeld", 61),
				ev("pass", "TestHeld", 161, 4),
				ev("pass", "TestQuiet", 161, 160),
			},
			shares: map[string]float64{"TestHeld": 1 + 1.5025, "TestQuiet": 160 - 1.5025},
			busy:   map[string]float64{"TestHeld": 4.005, "TestQuiet": 160},
		},
		{
			// A table whose parallel case ends at 3 s: its body returned at
			// once, and nothing of its Elapsed is left for the silence.
			name: "a table of parallel cases",
			events: []string{
				ev("run", "TestQuiet", 0), ev("pause", "TestQuiet", 0),
				ev("run", "TestTable", 0), ev("pause", "TestTable", 0),
				ev("cont", "TestQuiet", 0), ev("cont", "TestTable", 0),
				ev("run", "TestTable/a", 0), ev("pause", "TestTable/a", 0), ev("cont", "TestTable/a", 0),
				ev("pass", "TestTable/a", 3, 3),
				ev("pass", "TestTable", 100, 0),
				ev("pass", "TestQuiet", 100, 100),
			},
			shares: map[string]float64{"TestTable": 1.5025, "TestQuiet": 98.4975},
			busy:   map[string]float64{"TestTable": 3.005, "TestTable/a": 3, "TestQuiet": 100},
		},
		{
			// A second of body, a case that runs one more before it is
			// parallel, and two of cleanups once the case ends at 10 s: the
			// cleanups are the table's own, and end at 12 s.
			name: "a table whose cleanups run after its parallel cases",
			events: []string{
				ev("run", "TestTable", 0), ev("run", "TestTable/a", 1), ev("pause", "TestTable/a", 2),
				ev("cont", "TestTable/a", 2),
				ev("pass", "TestTable/a", 10, 9),
				ev("pass", "TestTable", 50, 4),
			},
			shares: map[string]float64{"TestTable": 12.005},
			busy:   map[string]float64{"TestTable": 12.005, "TestTable/a": 9},
		},
		{
			// A table whose cases run in turn: t.Run waited for each, so its
			// Elapsed runs from its start, through them, to its end at 5 s.
			name: "a table of cases in turn",
			events: []string{
				ev("run", "TestQuiet", 0), ev("pause", "TestQuiet", 0),
				ev("run", "TestTable", 0), ev("pause", "TestTable", 0),
				ev("cont", "TestQuiet", 0), ev("cont", "TestTable", 0),
				ev("run", "TestTable/a", 1), ev("pass", "TestTable/a", 2, 1),
				ev("run", "TestTable/b", 2), ev("pass", "TestTable/b", 5, 2),
				ev("pass", "TestTable", 100, 5),
				ev("pass", "TestQuiet", 100, 100),
			},
			shares: map[string]float64{"TestTable": 2.5025, "TestQuiet": 97.4975},
			busy:   map[string]float64{"TestTable": 5.005, "TestTable/a": 1, "TestTable/b": 2.005, "TestQuiet": 100},
		},
		{
			// A body that works on in silence after its case: the silence is
			// the table's, not the case's.
			name: "a body quiet after its case",
			events: []string{
				ev("run", "TestTable", 0),
				ev("run", "TestTable/a", 0), ev("pass", "TestTable/a", 60, 1),
				ev("pass", "TestTable", 60, 60),
			},
			shares: map[string]float64{"TestTable": 60},
			busy:   map[string]float64{"TestTable": 60, "TestTable/a": 1.005},
		},
		{
			// Four milliseconds print as 0.00 s: a thousand such tests are
			// four seconds of the binary, not none.
			name: "a test shorter than Elapsed can say",
			events: []string{
				ev("run", "TestShort", 0), ev("pass", "TestShort", 0.004, 0),
			},
			shares: map[string]float64{"TestShort": 0.004},
			busy:   map[string]float64{"TestShort": 0.004},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stream := strings.Join(append(tc.events,
				`{"Time":"`+at(200)+`","Action":"pass","Package":"`+pkg+`","Elapsed":200}`), "\n")
			r := read(bufio.NewScanner(strings.NewReader(stream)), devNull(t))
			busy := map[string]float64{}
			for _, test := range r.timed {
				busy[test.test] = test.elapsed
			}
			for what, sides := range map[string][2]map[string]float64{
				"share of the wall": {r.topLevel[pkg], tc.shares},
				"busy time":         {busy, tc.busy},
			} {
				got, want := sides[0], sides[1]
				if len(got) != len(want) {
					t.Errorf("%s: timed %v, want %v", what, got, want)
				}
				for test, w := range want {
					if d := got[test] - w; d > 0.001 || d < -0.001 {
						t.Errorf("%s's %s = %.4f s, want %.4f", test, what, got[test], w)
					}
				}
			}
		})
	}
}

// THE TIMINGS NAME EACH PACKAGE'S CPU AS ITS BINARY USED IT, and a package
// whose binary never ran (no test files) none; a failed package's line is
// never written, its CPU with it.
func TestTheTimingsNameEachPackagesCPU(t *testing.T) {
	t.Parallel()

	r := report{
		packageCPU: map[string]float64{"x/heavy": 90, "x/broke": 7.5},
		topLevel:   map[string]map[string]float64{"x/heavy": {"TestA": 40, "TestB": 20}},
		finished: map[string]finish{
			"x/heavy": {action: "pass", elapsed: 30},
			"x/broke": {action: "fail", elapsed: 3},
			"x/empty": {action: "skip"},
		},
	}
	var lines strings.Builder
	if err := writeTimings(&lines, r, nil); err != nil {
		t.Fatal(err)
	}
	want := "x/empty\t0.000\t0.000\n" +
		"x/heavy\t30.000\t90.000\n" +
		"x/heavy\tTestA\t40.000\n" +
		"x/heavy\tTestB\t20.000\n"
	if lines.String() != want {
		t.Errorf("timings =\n%s\nwant\n%s", lines.String(), want)
	}
}

// THE TIMINGS CLOSE WITH THE RUN'S OWN LINE, `-`, its wall and its binaries'
// CPU, which internal/solo/partition's measure reads a shard's busy CPUs
// from; and a run with no whole account writes none rather than a part.
func TestTheTimingsCloseWithTheRunsOwnLine(t *testing.T) {
	t.Parallel()

	r := report{
		packageCPU: map[string]float64{"x/a": 12},
		finished:   map[string]finish{"x/a": {action: "pass", elapsed: 4}},
	}
	var lines strings.Builder
	if err := writeTimings(&lines, r, &runTotal{wall: 61500 * time.Millisecond, cpu: 200.25}); err != nil {
		t.Fatal(err)
	}
	if want := "x/a\t4.000\t12.000\n-\t61.500\t200.250\n"; lines.String() != want {
		t.Errorf("timings =\n%s\nwant\n%s", lines.String(), want)
	}
	lines.Reset()
	if err := writeTimings(&lines, r, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(lines.String(), "-\t") {
		t.Errorf("a run with no whole account wrote a run line:\n%s", lines.String())
	}
}

// THE WRAPPER RECORDS ITS BINARY'S CPU AND EXITS AS IT DID.
//
// go test starts each package's test binary through the gate's exec mode in
// the package's directory; the mode must run the binary, append that
// directory and the CPU the binary used to the gate's file, and answer the
// binary's own exit status — a wrapper that answered 0 would pass every
// failing package. The binary here is this test binary burning a known
// amount of CPU and exiting 3.
func TestTheWrapperRecordsItsBinarysCPUAndExitsAsItDid(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	file := filepath.Join(t.TempDir(), "cpu")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], execMode, os.Args[0])
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), runMain+"=1", burnAndExit+"=3", cpuFileVar+"="+file)
	err := cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("the wrapper exited %v, want its binary's 3", err)
	}
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	where, secs, ok := strings.Cut(strings.TrimSuffix(string(got), "\n"), "\t")
	cpu, perr := strconv.ParseFloat(secs, 64)
	if !ok || perr != nil || where != dir || cpu <= 0 {
		t.Errorf("the wrapper recorded %q, want the binary's directory %s and the CPU it burned", got, dir)
	}
}

// -timings HANDS THE GO TEST IT RUNS THIS PROGRAM AS ITS -exec, right after
// `test`, its path quoted as go test splits the flag; and refuses a command
// that is no go test, or one with an -exec of its own, rather than write a
// CPU it never read.
func TestTimingsHandGoTestTheWrapper(t *testing.T) {
	t.Parallel()

	got, err := withExec([]string{"/usr/local/go/bin/go", "test", "-json", "./x"}, "/tmp/it's here/skipgate")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/usr/local/go/bin/go", "test", "-exec", `'/tmp/it'\''s here/skipgate' exec`, "-json", "./x"}
	if !slices.Equal(got, want) {
		t.Errorf("withExec = %q, want %q", got, want)
	}
	for _, argv := range [][]string{
		{"make", "test"},
		{"go", "vet", "./x"},
		{"go", "test", "-exec", "other", "./x"},
		{"go", "test", "-exec=other", "./x"},
	} {
		if _, err := withExec(argv, "/s"); err == nil {
			t.Errorf("withExec(%q) was not refused", argv)
		}
	}
}

// THE WRAPPER'S LINES ARE READ BY IMPORT PATH, under the module the gate runs
// at the root of: a package's lines summed, and a line the wrapper could not
// have written refused.
func TestTheWrappersLinesAreReadByImportPath(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/m\n\ngo 1.27\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	module, err := moduleAt(root)
	if err != nil || module != "example.com/m" {
		t.Fatalf("moduleAt = %q, %v", module, err)
	}
	file := filepath.Join(t.TempDir(), "cpu")
	lines := root + "/internal/a\t1.500\n" + root + "\t0.250\n" + root + "/internal/a\t2.000\n"
	if err := os.WriteFile(file, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readCPU(file, root, module)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]float64{"example.com/m/internal/a": 3.5, "example.com/m": 0.25}; !maps.Equal(got, want) {
		t.Errorf("readCPU = %v, want %v", got, want)
	}
	for _, bad := range []string{"no tab\n", root + "\tslow\n", "/elsewhere\t1\n"} {
		if err := os.WriteFile(file, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readCPU(file, root, module); err == nil {
			t.Errorf("readCPU over %q was not refused", bad)
		}
	}
	if _, err := moduleAt(t.TempDir()); err == nil {
		t.Error("moduleAt of a directory without go.mod was not refused")
	}
}

// EACH STRETCH OF A BINARY'S WALL IS SHARED AMONG WHAT RAN IN IT, and each
// share credits its top-level test: a serial test alone weighs its whole run,
// a parallel table with three cases running beside one other test three
// quarters of that stretch, a test waiting on its running case nothing, and a
// stretch nothing ran in nobody. The shares are what the partition splits a
// package by, so a package's tests sum to its wall less the time no test ran.
func TestEachStretchOfTheWallIsSharedAmongWhatRanInIt(t *testing.T) {
	t.Parallel()

	at := func(seconds int) time.Time { return time.Unix(int64(seconds), 0) }
	iv := func(from, to int) interval { return interval{at(from), at(to)} }
	nodes := []node{
		// Alone, serially, before the parallel tests are released.
		{name: "TestSerial", ran: []interval{iv(0, 10)}},
		// A table whose three cases run at once, 20 to 30, beside TestOther.
		{name: "TestTable", ran: []interval{iv(10, 11)}},
		{name: "TestTable/a", parent: "TestTable", ran: []interval{iv(20, 30)}},
		{name: "TestTable/b", parent: "TestTable", ran: []interval{iv(20, 30)}},
		{name: "TestTable/c", parent: "TestTable", ran: []interval{iv(20, 30)}},
		{name: "TestOther", ran: []interval{iv(10, 11), iv(20, 30)}},
		// Its body runs 40 to 50 and waits, blocked in t.Run, on a case
		// running 42 to 48, which has a case of its own running 44 to 46.
		{name: "TestNested", ran: []interval{iv(40, 50)}},
		{name: "TestNested/x", parent: "TestNested", ran: []interval{iv(42, 48)}},
		{name: "TestNested/x/y", parent: "TestNested/x", ran: []interval{iv(44, 46)}},
	}
	got := shares(nodes)
	want := map[string]float64{
		"TestSerial": 10,
		"TestTable":  0.5 + 7.5, // half of 10-11, three quarters of 20-30
		"TestOther":  0.5 + 2.5,
		"TestNested": 10, // 40-50 is all its own, whatever ran in it
	}
	for name, w := range want {
		if abs := got[name] - w; abs > 1e-9 || abs < -1e-9 {
			t.Errorf("%s's share = %.3f s, want %.3f", name, got[name], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("shares = %v, want only the top-level tests %v", got, slices.Sorted(maps.Keys(want)))
	}
	var sum float64
	for _, v := range got {
		sum += v
	}
	if sum != 10+1+10+10 {
		t.Errorf("the shares sum to %.3f, want the 31 s some test ran (none ran 11 to 20 or 30 to 40)", sum)
	}
}

// UNITS RUN AT MOST N AT ONCE, EACH STARTED IN ORDER: the runner holds as
// many test binaries as `go test -p N` would, and a unit starts only once one
// before it has ended, the next in the list.
func TestUnitsRunAtMostNAtOnceInOrder(t *testing.T) {
	t.Parallel()

	const n, atOnce = 7, 3
	var mu sync.Mutex
	inFlight, most := 0, 0
	release := make([]chan struct{}, n)
	for i := range release {
		release[i] = make(chan struct{})
	}
	started := make(chan int, n)
	done := make(chan []unitRun)
	go func() {
		done <- runUnits(n, atOnce, func(i int) unitRun {
			mu.Lock()
			inFlight++
			most = max(most, inFlight)
			mu.Unlock()
			started <- i
			<-release[i]
			mu.Lock()
			inFlight--
			mu.Unlock()
			return unitRun{r: report{tests: i}}
		})
	}()
	first := []int{<-started, <-started, <-started}
	slices.Sort(first)
	if !slices.Equal(first, []int{0, 1, 2}) {
		t.Errorf("the first %d units to start were %v, want the first %d listed", atOnce, first, atOnce)
	}
	for next := atOnce; next < n; next++ {
		close(release[next-atOnce])
		if got := <-started; got != next {
			t.Errorf("once unit %d ended, unit %d started, want %d", next-atOnce, got, next)
		}
	}
	for i := n - atOnce; i < n; i++ {
		close(release[i])
	}
	runs := <-done
	if most > atOnce {
		t.Errorf("%d units ran at once, more than the %d allowed", most, atOnce)
	}
	for i, r := range runs {
		if r.r.tests != i {
			t.Errorf("run %d holds unit %d's result", i, r.r.tests)
		}
	}
}

// A UNIT LIST IS READ WHOLE OR REFUSED: it comes down a pipe from the
// partition, whose status the pipe discards, so the closing line is the only
// sign the partition finished.
func TestAUnitListIsReadWholeOrRefused(t *testing.T) {
	t.Parallel()

	write := func(text string) string {
		path := filepath.Join(t.TempDir(), "units")
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	got, err := readUnits(write("x/a\n-run\t^(?:TestA)$\tx/b\n# 2 units\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]string{{"x/a"}, {"-run", "^(?:TestA)$", "x/b"}}; !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("read %q, want %q", got, want)
	}
	for name, c := range map[string]struct{ text, says string }{
		"no closing line":   {"x/a\n", "no closing `# N units` line"},
		"nothing":           {"", "no closing `# N units` line"},
		"a count off":       {"x/a\n# 3 units\n", "does not close a list of 1 units"},
		"no unit":           {"# 0 units\n", "names no unit"},
		"a line after":      {"x/a\n# 1 units\nx/b\n", "follows the closing line"},
		"an empty argument": {"-run\t\tx/b\n# 1 units\n", "empty argument"},
	} {
		if _, err := readUnits(write(c.text)); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: readUnits = %v, want an error saying %q", name, err, c.says)
		}
	}
}

// THE PROGRAM JUDGES EACH UNIT BY ITS OWN COMMAND, end to end: two units, the
// declared test's package narrowed by its unit's -run, the other's not. The
// declared test that did not run is the filter's doing, and the run passes;
// without the -run it is a test that is not there, and the run fails. Both
// units' streams reach the verdict.
func TestTheGateJudgesEachUnitByItsOwnCommand(t *testing.T) {
	t.Parallel()
	probe := firstAlways(t)

	dir := t.TempDir()
	write := func(name string, lines ...string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	pkg := "github.com/crewlet/crewlet/" + probe.Package
	declared := write("declared.json",
		`{"Action":"run","Package":"`+pkg+`","Test":"TestSomethingElseEntirely"}`,
		`{"Action":"pass","Package":"`+pkg+`","Test":"TestSomethingElseEntirely"}`,
		`{"Action":"pass","Package":"`+pkg+`"}`)
	other := write("other.json",
		`{"Action":"run","Package":"github.com/crewlet/crewlet/internal/zz","Test":"TestZ"}`,
		`{"Action":"pass","Package":"github.com/crewlet/crewlet/internal/zz","Test":"TestZ"}`,
		`{"Action":"pass","Package":"github.com/crewlet/crewlet/internal/zz"}`)
	gate := func(units string) (string, error) {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-p", "2", "-units", "-", "--", os.Args[0], emitStream)
		cmd.Env = append(os.Environ(), runMain+"=1", "GOFLAGS=")
		cmd.Stdin = strings.NewReader(units)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	out, err := gate(declared + "\t-run\tTestSomethingElseEntirely\n" + other + "\n# 2 units\n")
	if err != nil {
		t.Errorf("a unit narrowed with -run failed on an entry whose test it never started (%v):\n%s", err, out)
	}
	if !strings.Contains(out, "2 test(s)") || !strings.Contains(out, "across 2 package(s)") {
		t.Errorf("the verdict does not count both units' tests and packages:\n%s", out)
	}
	out, err = gate(declared + "\n" + other + "\t-run\tTestZ\n# 2 units\n")
	if err == nil || !strings.Contains(out, probe.Test+" is allowed as When: Always and NEVER RAN") {
		t.Errorf("a unit running every test of %s passed without the declared %s (%v):\n%s", probe.Package, probe.Test, err, out)
	}
	mark := filepath.Join(dir, "a unit ran")
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-units", "-", "--", "sh", "-c", `touch "$0"`)
	cmd.Env = append(os.Environ(), runMain+"=1")
	cmd.Stdin = strings.NewReader(mark + "\n")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "no closing") {
		t.Errorf("a list cut short was not refused (%v):\n%s", err, out)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Errorf("a unit of a list cut short ran")
	}
}
