// Command skipgate runs a `go test -json` command, renders its stream, and
// fails the run when a test skipped that nobody declared could.
//
//	go run ./internal/skipgate -- go test -json <packages>
//	go run ./internal/solo/partition -p 4 -units parallel | go run ./internal/skipgate -p 4 -units - -- go test -json
//
// IT RUNS THE COMMAND rather than reading a pipe, and that is a correctness
// decision rather than a convenience. As a pipe consumer this program was the
// LAST command in the pipeline, so make saw only ITS status — and `go test`'s
// was gone. A producer killed mid-run (an OOM, a signal, a runner going away)
// emits a truncated stream with no package-level `fail` record in it, and the
// gate then reported a green build over a test run that never finished. Under
// make's default /bin/sh there is no PIPESTATUS to recover it with, and
// $${PIPESTATUS[0]} would have meant changing the shell for every recipe in
// the file. Running the command removes the question: the exit status is
// returned to the process that needs it.
//
// It is the enforcement CONTRIBUTING.md's "A skip is not a pass" section
// promised and nothing supplied. The doctrine named three external
// prerequisites — node, npm and a store cache directory — all of which are
// already covered by preflight guards, and said nothing about the other fifty
// skip sites in the tree. The gate for it was a checkbox in the pull request
// template.
//
// What a convention held by memory decays into is written down one file over,
// at .github/workflows/ci.yml's sign-off job: "Nothing checked this until it
// existed, and 61 of the 361 non-merge commits behind it carry no trailer."
// The skip rule had already decayed the same way, and provably:
//
//   - internal/api/queries' Integrations gate read a dashboard path the React
//     rewrite deleted, so it skipped and certified NOTHING, on every machine
//     and in CI, for the whole of that rewrite and beyond. Its sibling in the
//     same file had already been fixed for the identical bug.
//   - A queue conformance case skipped on BOTH backends and therefore ran
//     nowhere: two per-backend skips, each defensible alone, multiplying into
//     total coverage loss that no single-backend run could show.
//
// Neither is visible in a CI log. `go test` prints nothing about a skipped
// subtest without -v, and the suite job does not pass it.
//
// # Units: one command per package or piece
//
// With `-units FILE` the command runs once per unit the file lists, each
// line's TAB-separated arguments appended: a package, or a piece of one with
// its -run or -skip (internal/solo/partition, whose -units writes the list).
// A filter is per `go test` and test names repeat across packages, so a piece
// cannot share a command with anything else. At most `-p` units run at once,
// each started in the order listed, which is how `go test -p` starts package
// binaries, so a runner holds what it held as one command. Every stream is
// judged together, as one run: one verdict, one CPU line, one -timings file.
// The list arrives through a pipe whose status make's /bin/sh discards, so it
// must end with the partition's `# N units`, or nothing runs.
//
// With `-every-package` a package that ran no test fails the run: `make
// test-gates` names each of its packages for its tests, where a half of the
// suite is every package there is, some with no test files.
//
// # Why an allowlist rather than a count or a ban
//
// A blanket ban is wrong, and CLAUDE.md says so about the tree's best skips:
// internal/store's capability cases "skip DELIBERATELY, and that is the
// mechanism rather than a gap: a feature Turso announces but does not reach Go
// yet turns into a passing test the day it lands." A COUNT is worse than
// either — it goes green when one skip is fixed and another appears, which is
// exactly the swap nobody would notice.
//
// So the allowlist is keyed on the test's own name and carries a reason, in
// allowed.go, and it is TWO-SIDED in the one direction that can be: an entry
// marked [Always] that did not skip is a stale entry and fails, because a
// structural skip that stopped skipping means the thing it described changed.
// An [Environment] entry is only checked in the unlisted direction, since
// whether it fires is a fact about the machine.
//
// # Stale means its test reported, never that its package ran
//
// An entry is judged only where this run says something about ITS TEST, and
// that is decided by [coverage], from three facts: which tests REPORTED a
// result of their own (pass, fail or skip), which packages PASSED, and which
// packages' commands NARROWED their tests (a non-empty -run or -skip, read
// from each unit's own command). A test that reported and did not skip is stale, whatever the
// command. A test that reported nothing is stale only on an unnarrowed run of
// its package that passed, where every test ran to its result, so one that did
// not is a test that was renamed or deleted. On a narrowed run it is a test
// the filter left out. In a package that failed it may be one a panic,
// -failfast or the timeout never reached, or one that STARTED and never
// finished because the binary died under it: the -timeout panic inside it, a
// sibling's panic, the race detector's abort while it sat paused under
// t.Parallel. None of those says anything about the entry, and a failed
// package fails the run already. That is why starting is not enough: a test
// its binary died under has a `run` record and no result (its output is what
// [read] flushes as orphaned), and judging it by the `run` told the reader of
// a measurement that hit the timeout to rename or drop its entry. Judging by
// the package alone, as this gate first did, failed every
// `go test -run X ./internal/store` with every test that ran green, because a
// package that ran was taken to have run every entry declared in it.
//
// # What the runtime says is no test's
//
// A test's output is printed when that test fails. A race report and a dying
// binary's last words name no test, and go test files each line under whichever
// spoke last, so they are read from the package's whole stream and printed
// whole, wherever they were filed (runtimeReports).
//
// # The timings a run leaves behind
//
//	go run ./internal/skipgate -timings FILE -- go test -json <packages>
//
// writes `importpath<TAB>seconds<TAB>cpu` into FILE for every package that
// passed or had no test files — its binary's wall time, read from the
// package-level records this program already reads to reach its verdict, and
// the CPU its binary used, read at the binary through go test's -exec
// (cpu.go) — and under each such package one
// `importpath<TAB>Test<TAB>seconds` line for every TOP-LEVEL test that passed
// or skipped, then `-<TAB>seconds<TAB>cpu` for the run itself: the wall its
// units took, first start to last exit, and the CPU every test binary used, a
// failed one's included. That line is written only when every command exited
// and every binary's CPU was read, so it never accounts for part of a run.
// It is the file internal/solo/partition reads with -weights to deal each
// half across its shards, a heavy package by test (the parallel half by CPU;
// the solo half, which runs one package at a time and mostly waits, by wall
// time), and ci.yml carries main's measurement forward with each shard's file
// (`go doc ./internal/solo/partition`, measure); the measurement is the
// `test-weights` artifact, the one place a person can read which tests a
// package's time goes to. A FAILED package is left out, its tests with it:
// its elapsed time stops wherever the failure stopped it, so it is not a
// measurement of the package.
//
// A test's seconds are its SHARE of its binary's wall ([shares]), read from
// the stamps test2json puts on its events ([span]), a result's held to what the
// test's own Elapsed allows ([span.ended]): every stretch of the run
// is divided equally among the tests and subtests running in it, each
// crediting its top-level test. Running means from `run` or a resuming `cont`
// to `pause` or a result, never the time t.Parallel held a test for a slot,
// nor a test's wait on its own subtests. So a serial test, alone in its
// binary, weighs its whole run; a parallel one its share of what ran beside
// it, however long contention stretched it; and a package's tests sum to its
// wall less the time no test ran (TestMain, shared setup), which is what each
// piece of a package dealt by test runs again. Not the test's busy time,
// which this file held before: a parallel table's busy time grows with all
// that runs beside it, and a test that takes 5 s alone read 883 s. Subtests are
// inside their parent's share and get no line of their own; a record with no
// stamp, which test2json never writes, falls back to the test's own Elapsed.
//
// The file is CREATED before the test command starts, so a path that cannot
// be written fails in a second rather than after the whole suite, and a
// previous run's file at the same path is emptied rather than left to be read
// as this run's. It is FILLED after the verdict has been printed, whatever the
// verdict, so a write that fails can add to the verdict and never hide it.
//
// # What a run used, and where it went
//
// When every command has exited, the gate prints how much CPU they and every
// process they waited for used, against the wall time and the CPUs this
// process may run on (`the run used 3612 CPU-seconds in 1057 s, 3.4 of 4 CPUs busy on
// average`), and then the [slowestShown] longest tests and subtests that
// passed or skipped, each by its busy time: the stretches some part of it
// ran, merged. The first line is how a reader of a CI log tells a shard
// that is CPU-bound, which only another runner makes faster, from one that
// sits waiting, which more parallelism on the same runner would. It is the
// processes' own accounting, read from each exited command (os.ProcessState's
// UserTime and SystemTime, which include its waited-for children: every test
// binary `go test` ran) and summed, never a sampler beside them. The list is the one place
// a subtest's time is seen, since the -timings file stops at the top level.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// event is the slice of test2json's schema this needs.
type event struct {
	Action  string
	Package string
	Test    string
	Output  string
	// Elapsed is the seconds a package's test binary ran, on its
	// package-level pass, fail or skip record (and a test's, on its own).
	Elapsed float64
	// Time is when test2json saw the event, which it stamps on every one.
	Time time.Time
}

// span is one test's BUSY time, from its event stamps: the stretches in which
// it or a subtest ran, never one spent waiting for a slot.
//
// Not Elapsed (the testing package stops it before parallel subtests run) and
// not run-to-result less pauses (a parent's clock runs on while its subtests
// queue). It is the UNION of the test's running stretches (`run` or the
// resuming `cont`, to `pause` or result) and its subtests' busy time, less the
// stretch from its last subtest's `run` to that result: no event marks its body
// returning, so it is waiting there. A `cont` for a test not paused is no
// resume: cmd/go prints `=== CONT` whenever output switches back to a test.
type span struct {
	started time.Time
	running bool
	own     []interval
	// lastChildRun and lastChildEnd bound the stretch the test waited on its
	// subtests: its last subtest's `run`, and the result after it.
	lastChildRun, lastChildEnd time.Time
	children                   []interval
	// parallel is whether it called t.Parallel, so that it runs once its
	// parent's body has returned, and inBody the last moment its own body is
	// known to have been running, which its subtests' events tell.
	parallel bool
	inBody   time.Time
}

// interval is one stretch of wall time.
type interval struct{ from, to time.Time }

// at reads one of the test's own events.
func (s *span) at(action string, now time.Time) {
	switch action {
	case "run", "cont":
		if !s.running {
			s.started = now
			s.running = true
		}
	case "pause", "pass", "fail", "skip":
		s.parallel = s.parallel || action == "pause"
		if s.running {
			s.own = append(s.own, interval{s.started, now})
			s.running = false
		}
	}
}

// elapsedSlack is the most a result's Elapsed can fall short of its test's
// time: the testing package prints it rounded to a hundredth of a second.
const elapsedSlack = 5 * time.Millisecond

// ended is when a test whose result is stamped stamp ended: the stamp, or
// sooner where its Elapsed leaves no time until then. test2json holds a result
// back until the binary's next `===` or `---` line, since the test's output may
// follow it, and stamps it only then: taken at its stamp, the last test to
// finish before a quiet one ran all through the silence.
//
// Elapsed is the time its body ran, subtests run in turn included, stopped
// while t.Parallel held it, and then its cleanups' where it had parallel
// subtests; never its wait on those. So what of it the body is not known to
// have used is what was left once the test last resumed or its last subtest
// ended.
func (s *span) ended(elapsed float64, stamp time.Time) time.Time {
	left := time.Duration(elapsed*float64(time.Second)) + elapsedSlack
	for _, iv := range s.own {
		left -= iv.to.Sub(iv.from)
	}
	left -= max(0, s.inBody.Sub(s.started))
	return minTime(maxTime(s.started, s.lastChildEnd).Add(max(0, left)), stamp)
}

// parentOf is the span of the test test is a direct subtest of: the LONGEST
// prefix of its name, cut at a slash, that names a test still running in pkg.
//
// Not the name up to its last slash: a subtest's own name may hold one —
// `t.Run(mode+"/"+shape, …)` makes ONE subtest, `normal/a_data_node`, under
// the test that ran it — and cut at its last slash it named a parent that
// never ran, so its subtests were credited to nobody and the parent read its
// whole wait for them as its own time (internal/engine's table tests, up to
// 129 s each for nine cases of a millisecond). A test's ancestors are all
// still running while it runs, so the longest running prefix is its parent;
// a name with no running prefix is a top-level test.
func parentOf(spans map[string]*span, pkg, test string) (string, *span) {
	for i := strings.LastIndex(test, "/"); i > 0; i = strings.LastIndex(test[:i], "/") {
		if p := spans[pkg+"\x00"+test[:i]]; p != nil {
			return test[:i], p
		}
	}
	return "", nil
}

// node is one test or subtest that ran in a package's binary: its parent's
// name ("" for a top-level test) and its own running stretches ([span.ran]).
type node struct {
	name, parent string
	ran          []interval
}

// shares gives each top-level test of one binary its share of the binary's
// wall: each stretch is divided equally among the tests and subtests running
// in it, and each credits its top-level test. One waiting on a running
// subtest is not counted, as that subtest holds its slot. A serial test is
// alone in its binary and weighs its whole run; a parallel one, its share.
func shares(nodes []node) map[string]float64 {
	index := make(map[string]int, len(nodes))
	for i, n := range nodes {
		index[n.name] = i
	}
	parent := make([]int, len(nodes))
	for i, n := range nodes {
		parent[i] = -1
		if p, ok := index[n.parent]; ok && n.parent != "" {
			parent[i] = p
		}
	}
	top := make([]string, len(nodes))
	for i := range nodes {
		r := i
		for parent[r] >= 0 {
			r = parent[r]
		}
		top[i] = nodes[r].name
	}
	type edge struct {
		at    time.Time
		node  int
		start bool
	}
	var edges []edge
	for i, n := range nodes {
		for _, iv := range n.ran {
			edges = append(edges, edge{iv.from, i, true}, edge{iv.to, i, false})
		}
	}
	// Ends before starts at one instant, so stretches that touch never overlap.
	slices.SortStableFunc(edges, func(a, b edge) int {
		if c := a.at.Compare(b.at); c != 0 {
			return c
		}
		switch {
		case a.start == b.start:
			return 0
		case b.start:
			return -1
		}
		return 1
	})
	running := make([]bool, len(nodes))
	below := make([]int, len(nodes)) // running descendants
	leaves := map[string]int{}
	total := 0
	out := map[string]float64{}
	leaf := func(i int) bool { return running[i] && below[i] == 0 }
	var last time.Time
	for _, e := range edges {
		if total > 0 && e.at.After(last) {
			d := e.at.Sub(last).Seconds()
			for t, n := range leaves {
				out[t] += d * float64(n) / float64(total)
			}
		}
		last = e.at
		chain := []int{e.node}
		for p := parent[e.node]; p >= 0; p = parent[p] {
			chain = append(chain, p)
		}
		before := make([]bool, len(chain))
		for j, i := range chain {
			before[j] = leaf(i)
		}
		step := 1
		if !e.start {
			step = -1
		}
		running[e.node] = e.start
		for _, p := range chain[1:] {
			below[p] += step
		}
		for j, i := range chain {
			switch after := leaf(i); {
			case after && !before[j]:
				leaves[top[i]]++
				total++
			case !after && before[j]:
				if leaves[top[i]]--; leaves[top[i]] == 0 {
					delete(leaves, top[i])
				}
				total--
			}
		}
	}
	return out
}

// childRun, childPaused and childEnded read a direct subtest's `run`, its
// `pause` and its end, the last handing the parent that subtest's busy
// stretches. t.Run returns to the parent's body at a subtest's pause, or at the
// end of one that never paused.
func (s *span) childRun(now time.Time) { s.lastChildRun = now }

func (s *span) childPaused(now time.Time) { s.inBody = now }

func (s *span) childEnded(now time.Time, child *span) {
	s.lastChildEnd = maxTime(s.lastChildEnd, now)
	if !child.parallel {
		s.inBody = now
	}
	s.children = append(s.children, child.busy()...)
}

// ran is the test's own running stretches, merged, once it has its result:
// never the stretch it waited on its subtests.
func (s *span) ran() []interval {
	own := s.own
	if !s.lastChildRun.IsZero() && s.lastChildEnd.After(s.lastChildRun) {
		own = without(own, interval{s.lastChildRun, s.lastChildEnd})
	}
	return union(slices.Clone(own))
}

// busy is the test's busy stretches, its own and its subtests', merged.
func (s *span) busy() []interval {
	return union(append(s.ran(), s.children...))
}

// seconds is the length of stretches merged by [union].
func seconds(merged []interval) float64 {
	var d time.Duration
	for _, iv := range merged {
		d += iv.to.Sub(iv.from)
	}
	return d.Seconds()
}

// union merges overlapping and touching stretches, in order of their start.
func union(ivs []interval) []interval {
	slices.SortFunc(ivs, func(a, b interval) int { return a.from.Compare(b.from) })
	var out []interval
	for _, iv := range ivs {
		if !iv.to.After(iv.from) {
			continue
		}
		if n := len(out); n > 0 && !iv.from.After(out[n-1].to) {
			if iv.to.After(out[n-1].to) {
				out[n-1].to = iv.to
			}
			continue
		}
		out = append(out, iv)
	}
	return out
}

// without is ivs with the stretch cut out of each.
func without(ivs []interval, cut interval) []interval {
	var out []interval
	for _, iv := range ivs {
		if iv.from.Before(cut.from) {
			out = append(out, interval{iv.from, minTime(iv.to, cut.from)})
		}
		if iv.to.After(cut.to) {
			out = append(out, interval{maxTime(iv.from, cut.to), iv.to})
		}
	}
	return out
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// finish is how one package's test binary ended.
type finish struct {
	// action is the package-level record's: pass, fail, or skip — the last
	// meaning the package has no test files.
	action  string
	elapsed float64
}

// short drops the module prefix, so an allowlist entry reads as a path.
func short(pkg string) string {
	return strings.TrimPrefix(pkg, "github.com/crewlet/crewlet/")
}

// report is what one stream amounted to.
type report struct {
	skipped []Skip
	failed  []string
	// failedPkgs is the PACKAGE-level failures, and it is not redundant with
	// failed. A BUILD failure produces a package-level `fail` record and no
	// per-test record at all — nothing compiled, so no test ever ran — and a
	// gate reading only named tests would hand make a zero exit over a tree
	// that does not build. Measured before this field existed: a package with
	// an undefined symbol in a _test.go file went through here and exited 0.
	failedPkgs []string
	// orphaned is how many tests had output buffered and never reported a
	// result at all, which is what a binary that DIED under a test looks like
	// from here. The output itself is printed; this is the count, so the
	// verdict can say whether a package that failed with no failing test said
	// anything at all.
	orphaned int

	// races is how many data races the race detector reported, each printed
	// whole ([runtimeReports]).
	races int

	// tests is how many NAMED tests reported a result — passed, failed or
	// skipped.
	//
	// Separate from ran, and the separation is the whole vacuous-pass guard.
	// A package with NO TEST FILES still emits a package-level record, so a
	// run containing only such packages has a non-empty `ran` and would have
	// satisfied a guard written on it — reporting success with not one test
	// executed, which is the exact shape this program exists to refuse. `ran`
	// answers "which packages did this run cover"; this answers "did anything
	// actually run".
	tests int

	// idle is the packages that ran no test, under -every-package: each is
	// one the caller named for its tests.
	idle []string

	// measuredSeen is which declared measurements actually reported, so a
	// renamed one is caught rather than silently stopping.
	measuredSeen map[string]bool

	// ran is every package the stream carried a record for: what the verdict
	// counts, and where a truncated stream's held output is flushed from.
	//
	// NOT what the staleness half judges by. BOTH test targets run a SUBSET
	// of the tree — `make test` the shared partition, `make test-solo` the
	// rest — and a -run covers part of one package, so an entry is judged by
	// its own test ([coverage]: the tests that reported, and the packages that
	// passed), never by its package having a record here.
	ran map[string]bool

	// reported is every test the stream carried a result of its own for —
	// pass, fail or skip — keyed as the short package, NUL, and the test's
	// full name, subtests included.
	//
	// It is what lets a narrowed run, and a failed package, be judged. `go
	// test -run X` runs part of a package, so ran says the package ran while
	// most of its tests never did; an entry is judged there only if its own
	// test reported. A `run` record is not enough: a test whose binary died
	// under it started and never finished, and the run says nothing about
	// whether it would have skipped or measured. See [coverage].
	reported map[string]bool

	// finished is every package whose binary reported its own result, by
	// FULL import path — the form `go test` was handed and the partition
	// prints, which is what the -timings file is read against. Narrower than
	// ran: a stream cut off mid-package has records for it and no result.
	finished map[string]finish

	// topLevel is the seconds of every top-level test that passed or
	// skipped, by FULL import path and then test name: the -timings file's
	// test lines. A subtest is inside its parent's seconds, and a failed test
	// is no measurement of itself, so neither is here.
	topLevel map[string]map[string]float64

	// packageCPU is the CPU each package's test binary used, by import path,
	// as go test's -exec wrapper read it (cpu.go); empty on a run that wrote
	// no -timings file.
	packageCPU map[string]float64

	// timed is every test, subtests included, that passed or skipped, with
	// its seconds: what the slowest-tests list at the end of a run is drawn
	// from.
	timed []timedTest

	// narrowed is every package, by its short path, that a unit whose
	// command narrowed its tests ran ([narrows], [coverage]).
	narrowed map[string]bool
}

// add folds in what one unit's stream amounted to, its packages narrowed
// when its command was.
func (r *report) add(o report, narrowed bool) {
	r.skipped = append(r.skipped, o.skipped...)
	r.failed = append(r.failed, o.failed...)
	r.failedPkgs = append(r.failedPkgs, o.failedPkgs...)
	r.timed = append(r.timed, o.timed...)
	r.orphaned += o.orphaned
	r.races += o.races
	r.tests += o.tests
	maps.Copy(r.measuredSeen, o.measuredSeen)
	maps.Copy(r.ran, o.ran)
	maps.Copy(r.reported, o.reported)
	maps.Copy(r.finished, o.finished)
	maps.Copy(r.topLevel, o.topLevel)
	if narrowed {
		for p := range o.ran {
			r.narrowed[p] = true
		}
	}
}

// lockedWriter makes each Write whole, so units read at once never interleave
// within one: [read] renders a test's output in one Write.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(b)
}

// readUnits reads -units: each line one unit's trailing arguments,
// TAB-separated, then `# N units`. A list without that line is one whose
// writer failed partway, its status lost to the pipe ([main]), so it is refused.
func readUnits(path string) ([][]string, error) {
	in := os.Stdin
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }() // read-only
		in = f
	}
	var units [][]string
	sc := bufio.NewScanner(in)
	// A catch-all's -skip pattern can run to tens of KiB.
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if rest, ok := strings.CutPrefix(line, "# "); ok {
			if rest != strconv.Itoa(len(units))+" units" {
				return nil, fmt.Errorf("%q does not close a list of %d units", line, len(units))
			}
			if sc.Scan() {
				return nil, fmt.Errorf("%q follows the closing line", sc.Text())
			}
			if len(units) == 0 {
				return nil, errors.New("the list names no unit, so nothing would run")
			}
			return units, sc.Err()
		}
		fields := strings.Split(line, "\t")
		if slices.Contains(fields, "") {
			return nil, fmt.Errorf("%q has an empty argument", line)
		}
		units = append(units, fields)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("the list of %d units has no closing `# N units` line: the partition that wrote it stopped "+
		"early, and its own error is above", len(units))
}

// unitName names a unit in a message: the command and its arguments, a
// pattern by its flag alone, since a catch-all's runs to tens of KiB.
func unitName(argv, unit []string) string {
	words := slices.Clone(argv[:min(2, len(argv))])
	for i, w := range unit {
		if i > 0 && (unit[i-1] == "-run" || unit[i-1] == "-skip") && len(w) > 80 {
			w = w[:80] + "..."
		}
		words = append(words, w)
	}
	return strings.Join(words, " ")
}

// unitRun is one unit's run: its stream's report, its command's exit and the
// accounting of its process.
type unitRun struct {
	r       report
	err     error
	scanErr error
	ps      *os.ProcessState
}

// runUnits runs n units, at most atOnce at a time and each started in order,
// as `go test -p` starts package binaries; see the package doc.
func runUnits(n, atOnce int, run func(i int) unitRun) []unitRun {
	runs := make([]unitRun, n)
	slots := make(chan struct{}, atOnce)
	var wg sync.WaitGroup
	for i := range n {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			runs[i] = run(i)
		})
	}
	wg.Wait()
	return runs
}

// runUnit runs one command and reads its stream. The stream is DRAINED before
// the wait, always: a scan that stopped early (a line past the buffer's cap,
// which a t.Log can carry) would leave the producer blocked writing into a
// pipe nobody reads, and the gate would hang rather than answer.
func runUnit(argv, env []string, out io.Writer) unitRun {
	cmd := exec.CommandContext(context.Background(), argv[0], argv[1:]...)
	cmd.Stderr = os.Stderr
	cmd.Env = env
	stream, err := cmd.StdoutPipe()
	if err != nil {
		return unitRun{err: err}
	}
	if err = cmd.Start(); err != nil {
		return unitRun{err: fmt.Errorf("starting %q: %w", argv[0], err)}
	}
	in := bufio.NewScanner(stream)
	// go test -json emits one object per line, and an Output field can carry
	// a very long line (a t.Logf of a config document, say). The default 64
	// KiB token would end the stream mid-run and take the gate's whole
	// judgement with it.
	in.Buffer(make([]byte, 0, 1<<20), 16<<20)
	r := read(in, out)
	scanErr := in.Err()
	_, _ = io.Copy(io.Discard, stream)
	err = cmd.Wait()
	return unitRun{r: r, err: err, scanErr: scanErr, ps: cmd.ProcessState}
}

// timedTest is one test's own record of how long it took.
type timedTest struct {
	pkg, test string
	elapsed   float64
}

// passed is every package, by its short path, whose binary reported pass:
// read from finished, because a package-level `pass` is the one record that
// says the binary went through every test it selected to its end.
func (r report) passed() map[string]bool {
	out := map[string]bool{}
	for pkg, f := range r.finished {
		if f.action == "pass" {
			out[short(pkg)] = true
		}
	}
	return out
}

// testless is every package with a record in the stream and no test that
// reported a result, in order.
func (r report) testless() []string {
	tested := map[string]bool{}
	for name := range r.reported {
		pkg, _, _ := strings.Cut(name, "\x00")
		tested[pkg] = true
	}
	var out []string
	for _, pkg := range slices.Sorted(maps.Keys(r.ran)) {
		if !tested[pkg] {
			out = append(out, pkg)
		}
	}
	return out
}

// read consumes a test2json stream and renders it back as PLAIN `go test`
// output — package result lines, and a failing test's own output.
//
// NOT the whole stream. `-json` implies verbose, so echoing every Output field
// would make a CI log tens of times longer, and a gate like that gets taken
// back out. Per-test output is BUFFERED and flushed only when that test fails,
// as `go test` without -v does; package-level records are printed as they come.
// What the runtime said is no test's and is read apart ([runtimeReports]).
//
// A line that is not JSON is passed through rather than rejected: `go test`
// writes build errors and toolchain chatter around the stream, and a gate that
// swallowed those would hide the one failure nobody can debug without them.
func read(in *bufio.Scanner, out io.Writer) report {
	r := report{ran: map[string]bool{}, reported: map[string]bool{},
		measuredSeen: map[string]bool{}, finished: map[string]finish{},
		topLevel: map[string]map[string]float64{}}
	buffered := map[string][]string{}
	spans := map[string]*span{}
	nodes := map[string][]node{}
	runtimes := map[string]*runtimeReports{}

	for in.Scan() {
		line := in.Bytes()
		if len(line) == 0 || line[0] != '{' {
			fmt.Fprintln(out, string(line))
			continue
		}
		var e event
		if err := json.Unmarshal(line, &e); err != nil {
			fmt.Fprintln(out, string(line))
			continue
		}
		if e.Package != "" {
			r.ran[short(e.Package)] = true
		}
		key := e.Package + "\x00" + e.Test
		said := runtimes[e.Package]
		if said == nil {
			said = &runtimeReports{}
			runtimes[e.Package] = said
		}
		if e.Output != "" {
			raced, ended := said.output(out, e.Package, key, e.Output, buffered)
			if ended {
				r.races++
			}
			if raced {
				continue
			}
		}

		// Test == "" is the PACKAGE-level record, and it is the one that
		// carries the result line a reader is looking for. It is also why a
		// naive `jq 'select(.Action=="skip")'` over-counts: a package with NO
		// TEST FILES reports Action "skip" with no test name, and this tree
		// has several.
		if e.Test == "" {
			if e.Output != "" {
				fmt.Fprint(out, e.Output)
			}
			switch e.Action {
			case "pass", "fail", "skip":
				r.finished[e.Package] = finish{action: e.Action, elapsed: e.Elapsed}
				// Each top-level test's share of the binary's wall, once
				// every test of it has ended ([shares]).
				if ran := nodes[e.Package]; len(ran) > 0 {
					share := shares(ran)
					for test := range r.topLevel[e.Package] {
						r.topLevel[e.Package][test] = share[test]
					}
				}
				delete(nodes, e.Package)
				delete(runtimes, e.Package)
			}
			if e.Action == "fail" {
				r.failedPkgs = append(r.failedPkgs, short(e.Package))
				if said.end(out, e.Package, buffered) {
					r.races++
				}
				// AND WHATEVER ITS TESTS WERE SAYING WHEN IT DIED.
				//
				// Per-test output is buffered and flushed on that test's own
				// result. A test that never reports one (the binary panicked,
				// the race detector aborted, TestMain exited) would have its
				// buffer dropped, leaving a bare `FAIL pkg 103s` and NOT ONE
				// WORD about why. A gate whose subject is that nothing fails
				// invisibly cannot hide the failure: same reason as passing
				// build errors through.
				r.orphaned += flush(out, buffered, e.Package)
			}
			continue
		}

		elapsed := e.Elapsed
		if !e.Time.IsZero() {
			switch e.Action {
			case "run", "pause", "cont", "pass", "fail", "skip":
				sp := spans[key]
				if sp == nil {
					sp = &span{}
					spans[key] = sp
				}
				now := e.Time
				if e.Action == "pass" || e.Action == "fail" || e.Action == "skip" {
					now = sp.ended(e.Elapsed, e.Time)
				}
				sp.at(e.Action, now)
				parentName, parent := parentOf(spans, e.Package, e.Test)
				switch e.Action {
				case "run":
					if parent != nil {
						parent.childRun(now)
					}
				case "pause":
					if parent != nil {
						parent.childPaused(now)
					}
				case "pass", "fail", "skip":
					if !sp.started.IsZero() {
						elapsed = seconds(sp.busy())
						if parent != nil {
							parent.childEnded(now, sp)
						}
						nodes[e.Package] = append(nodes[e.Package], node{name: e.Test, parent: parentName, ran: sp.ran()})
					}
					delete(spans, key)
				}
			}
		}
		switch e.Action {
		case "output":
			buffered[key] = append(buffered[key], e.Output)
		case "pass", "fail", "skip":
			r.tests++
			r.reported[short(e.Package)+"\x00"+e.Test] = true
			if m := measurement(short(e.Package), e.Test); m != nil {
				r.measuredSeen[m.Package+"\x00"+m.Test] = true
			}
			if e.Action != "fail" {
				r.timed = append(r.timed, timedTest{pkg: short(e.Package), test: e.Test, elapsed: elapsed})
			}
			if e.Action != "fail" && !strings.Contains(e.Test, "/") {
				if r.topLevel[e.Package] == nil {
					r.topLevel[e.Package] = map[string]float64{}
				}
				r.topLevel[e.Package][e.Test] = elapsed
			}
		}
		switch e.Action {
		case "skip":
			said.quiet(key)
			r.skipped = append(r.skipped, Skip{Package: short(e.Package), Test: e.Test})
			delete(buffered, key)
		case "pass":
			// A DECLARED MEASUREMENT PRINTS ON A GREEN RUN. Every other
			// passing test's output is dropped, which is what keeps this
			// gate's log the length `go test` would have produced.
			if measurement(short(e.Package), e.Test) != nil {
				fmt.Fprint(out, strings.Join(buffered[key], ""))
			}
			said.quiet(key)
			delete(buffered, key)
		case "fail":
			r.failed = append(r.failed, short(e.Package)+" "+e.Test)
			fmt.Fprint(out, strings.Join(buffered[key], ""))
			delete(buffered, key)
		}
	}
	// AND WHATEVER IS STILL HELD WHEN THE STREAM ENDS.
	//
	// The package branch above covers a package that reported `fail`. A
	// TRUNCATED stream has no package record at all — a producer killed by an
	// OOM or a signal, which the verdict's first branch exists for — and its
	// last test's output is the only evidence of where it got to. On a run
	// where every test reported there is nothing left here, so this costs a
	// green log nothing.
	for _, pkg := range slices.Sorted(maps.Keys(runtimes)) {
		if runtimes[pkg].end(out, pkg, buffered) {
			r.races++
		}
	}
	for pkg := range r.ran {
		r.orphaned += flush(out, buffered, "github.com/crewlet/crewlet/"+pkg)
	}
	r.orphaned += flush(out, buffered, "")
	return r
}

// flush prints, and discards, every buffer left under a package whose tests
// never reported a result — and says that is what they are.
//
// Named rather than dumped: `go test` frames its output with `=== RUN` and
// `--- FAIL`, and a reader scanning a CI log for a test name finds nothing if
// the lines arrive bare. The sentence on the header is the fact the reader
// needs first, because it is the one thing `go test`'s own output never has to
// say: this test was RUNNING when the binary stopped.
func flush(out io.Writer, buffered map[string][]string, pkg string) int {
	prefix := pkg + "\x00"
	names := make([]string, 0, len(buffered))
	for key := range buffered {
		if strings.HasPrefix(key, prefix) {
			names = append(names, key)
		}
	}
	slices.Sort(names)
	for _, key := range names {
		var b strings.Builder
		fmt.Fprintf(&b, "=== ORPHANED %s %s (no pass, fail or skip was ever "+
			"reported for it — the binary stopped here)\n",
			short(pkg), strings.TrimPrefix(key, prefix))
		b.WriteString(strings.Join(buffered[key], ""))
		fmt.Fprint(out, b.String())
		delete(buffered, key)
	}
	return len(names)
}

// writeTimings writes the -timings file's body; see the package doc.
//
// runTotal is a whole run as its -timings line names it: the wall its units
// took end to end, and the CPU-seconds its test binaries used.
type runTotal struct {
	wall time.Duration
	cpu  float64
}

// Sorted by import path, each package's line followed by its tests' lines in
// name order, then the run's own line where run is known, so the file is a
// function of what ran. Seconds to the millisecond, which is test2json's own
// precision.
//
// Its shape is internal/solo/partition's to read, strictly, and it outlives
// this run: ci.yml's measure carries main's measurement forward with it. Change
// it freely: a measurement the partition's reader refuses is dropped with a
// warning, and the next run on main measures afresh.
func writeTimings(w io.Writer, r report, run *runTotal) error {
	var timings strings.Builder
	for _, p := range slices.Sorted(maps.Keys(r.finished)) {
		if f := r.finished[p]; f.action != "fail" {
			fmt.Fprintf(&timings, "%s\t%s\t%s\n", p, strconv.FormatFloat(f.elapsed, 'f', 3, 64),
				strconv.FormatFloat(r.packageCPU[p], 'f', 3, 64))
			for _, test := range slices.Sorted(maps.Keys(r.topLevel[p])) {
				fmt.Fprintf(&timings, "%s\t%s\t%s\n", p, test, strconv.FormatFloat(r.topLevel[p][test], 'f', 3, 64))
			}
		}
	}
	if run != nil {
		fmt.Fprintf(&timings, "-\t%s\t%s\n", strconv.FormatFloat(run.wall.Seconds(), 'f', 3, 64),
			strconv.FormatFloat(run.cpu, 'f', 3, 64))
	}
	_, err := io.WriteString(w, timings.String())
	return err
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == execMode {
		os.Exit(runExec(os.Args[2:]))
	}
	fs := flag.NewFlagSet("skipgate", flag.ContinueOnError)
	timingsPath := fs.String("timings", "", "write how long each package that passed took, the CPU it used, and each of its top-level tests' share of it, to `file`")
	unitsPath := fs.String("units", "", "run the command once per unit the `file` lists (- is standard input), each line its trailing arguments, TAB-separated, closed by `# N units`")
	atOnce := fs.Int("p", 1, "run at most `n` units at once")
	everyPackage := fs.Bool("every-package", false, "fail when a package ran no test")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "usage: %s [-timings FILE] [-units FILE [-p N]] [-every-package] -- go test -json [<packages>]\n", os.Args[0])
		fs.PrintDefaults()
	}
	// The flag package stops at the first non-flag argument and consumes a
	// `--`, so both `skipgate -- go test …` and `skipgate go test …` hand the
	// command over whole: no flag of `go test`'s is ever read as this one's.
	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	argv := fs.Args()
	if len(argv) == 0 || *atOnce < 1 {
		fs.Usage()
		os.Exit(2)
	}

	// Created before anything runs; see the package doc.
	var timings *os.File
	if *timingsPath != "" {
		f, err := os.Create(*timingsPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "skipgate: -timings (make's TEST_TIMINGS): %v\n", err)
			os.Exit(2)
		}
		timings = f
	}
	// AND EACH PACKAGE'S CPU, read at its test binary through go test's
	// -exec (cpu.go): the command is handed this program as its wrapper, and
	// the wrapper appends to a file of its own.
	var root, module, cpuPath string
	var cpuLost bool
	if timings != nil {
		var err error
		if root, err = os.Getwd(); err == nil {
			module, err = moduleAt(root)
		}
		var self string
		if err == nil {
			self, err = os.Executable()
		}
		if err == nil {
			argv, err = withExec(argv, self)
		}
		var f *os.File
		if err == nil {
			f, err = os.CreateTemp("", "skipgate-cpu-*")
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "skipgate: -timings (make's TEST_TIMINGS): %v\n", err)
			os.Exit(2)
		}
		cpuPath = f.Name()
		_ = f.Close()
	}
	// exit fills the timings file, if one was asked for, from what the run
	// got through, and exits with code — or with 1 if the file could not be
	// written, since a run whose measurement was lost has not done everything
	// it was asked. Before the stream is read r is empty, and so is the file.
	var r report
	var total *runTotal
	exit := func(code int) {
		if cpuPath != "" {
			_ = os.Remove(cpuPath)
		}
		if cpuLost {
			code = max(code, 1)
		}
		if timings != nil {
			err := errors.Join(writeTimings(timings, r, total), timings.Close())
			if err != nil {
				fmt.Fprintf(os.Stderr, "\nskipgate: -timings %s: %v\n", *timingsPath, err)
				code = max(code, 1)
			}
		}
		os.Exit(code)
	}

	units := [][]string{nil}
	if *unitsPath != "" {
		var err error
		if units, err = readUnits(*unitsPath); err != nil {
			fmt.Fprintf(os.Stderr, "skipgate: -units: %v\n", err)
			exit(2)
		}
	}
	var env []string
	if cpuPath != "" {
		env = append(os.Environ(), cpuFileVar+"="+cpuPath)
	}
	started := time.Now()
	out := &lockedWriter{w: os.Stdout}
	runs := runUnits(len(units), *atOnce, func(i int) unitRun {
		return runUnit(slices.Concat(argv, units[i]), env, out)
	})

	var producer, scanErr error
	var used time.Duration
	exited := true
	r = report{ran: map[string]bool{}, reported: map[string]bool{}, measuredSeen: map[string]bool{},
		finished: map[string]finish{}, topLevel: map[string]map[string]float64{}, narrowed: map[string]bool{}}
	for i, run := range runs {
		r.add(run.r, narrows(slices.Concat(argv[1:], units[i]), os.Getenv("GOFLAGS")))
		if run.err != nil {
			producer = errors.Join(producer, fmt.Errorf("%s: %w", unitName(argv, units[i]), run.err))
		}
		scanErr = errors.Join(scanErr, run.scanErr)
		if run.ps == nil {
			exited = false
		} else {
			used += run.ps.UserTime() + run.ps.SystemTime()
		}
	}
	wall := time.Since(started)
	fmt.Fprintln(os.Stderr, cpuUse(exited, used, wall, runtime.NumCPU()))
	if cpuPath != "" {
		cpu, err := readCPU(cpuPath, root, module)
		if err != nil {
			fmt.Fprintf(os.Stderr, "\nskipgate: read each package's CPU: %v\n", err)
			cpuLost = true
		}
		r.packageCPU = cpu
		// Only a run every command of which exited has a whole account.
		if exited && !cpuLost {
			var binaries float64
			for _, p := range slices.Sorted(maps.Keys(cpu)) {
				binaries += cpu[p]
			}
			total = &runTotal{wall: wall, cpu: binaries}
		}
	}
	fmt.Fprint(os.Stderr, slowest(r.timed, slowestShown))
	if scanErr != nil {
		fmt.Fprintf(os.Stderr, "\nskipgate: reading the test stream: %v\n", scanErr)
		exit(1)
	}

	cov := coverage{passed: r.passed(), reported: r.reported, narrowed: r.narrowed}
	unlisted, stale := Judge(r.skipped, cov)
	staleMeasured := JudgeMeasured(r.measuredSeen, cov)

	for _, s := range unlisted {
		fmt.Fprintf(os.Stderr, "\nskipgate: %s %s SKIPPED and nothing says it may.\n"+
			"A skip is not a pass: that case asserted nothing on this run, and no\n"+
			"CI log would have said so. Either fix what made it skip, or add it to\n"+
			"internal/skipgate/allowed.go with the reason and a When.\n",
			s.Package, s.Test)
	}
	for _, s := range stale {
		if !cov.reported[s.Package+"\x00"+s.Test] {
			// Judged without a result of its own: an unnarrowed run of its
			// package that passed, where every test that started reported, so
			// the test is not there to skip. "Did not skip" would send the
			// reader looking for a capability that arrived.
			fmt.Fprintf(os.Stderr, "\nskipgate: %s %s is allowed as When: Always and NEVER RAN,\n"+
				"on a passing run of every test of its package: the test was renamed or\n"+
				"deleted. Rename or drop the entry in internal/skipgate/allowed.go.\n",
				s.Package, s.Test)
			continue
		}
		fmt.Fprintf(os.Stderr, "\nskipgate: %s %s is allowed as When: Always and did NOT skip.\n"+
			"A structural skip that stopped skipping means the thing it described\n"+
			"changed — the capability arrived, or the case was rewritten. Drop the\n"+
			"entry in internal/skipgate/allowed.go, or mark it Environment if it\n"+
			"was never structural.\n",
			s.Package, s.Test)
	}

	for _, m := range staleMeasured {
		fmt.Fprintf(os.Stderr, "\nskipgate: %s %s is declared in the measured table "+
			"and never reported.\nA measurement that stopped running prints nothing "+
			"on every green run, which is the\nexact failure that table was added to "+
			"fix. Rename or drop the entry in\ninternal/skipgate/allowed.go.\n",
			m.Package, m.Test)
	}

	if *everyPackage {
		r.idle = r.testless()
	}
	code, note := Verdict(r, producer,
		len(unlisted) > 0 || len(stale) > 0 || len(staleMeasured) > 0)
	fmt.Fprintln(os.Stderr, note)
	exit(code)
}

// cpuUse is the line that says how busy the run kept the machine; see the
// package doc. cpus is the CPUs this process may run on, its affinity mask
// rather than the host's count, which is the budget a container or a pinned
// runner actually has. A command that never exited has no accounting
// (ps == nil), and the line says so rather than printing a zero that reads as
// an idle run.
func cpuUse(exited bool, used, wall time.Duration, cpus int) string {
	if !exited {
		return "skipgate: the command did not exit, so the CPU it used is unknown"
	}
	return cpuLine(used, wall, cpus)
}

// slowestShown is how many tests the end of a run lists, longest first.
//
// Enough to name every test that holds a CI shard open: a shard's floor is
// its heaviest package, and the heaviest (internal/engine,
// internal/gitlet/gitletcluster) spend their time in a dozen or two tests
// and subtests each. More is a CI log nobody scrolls; the -timings file has
// every top-level test.
const slowestShown = 25

// slowest lists the n longest tests and subtests that passed or skipped,
// longest first, ties by package then name, so the list is a function of
// the run. It is the one place subtests are timed: a suite run as subtests
// of one test (a fleet suite, a contract suite) spends its time there, and
// the -timings file, which the partition deals by, stops at the top level.
// Nothing timed, nothing printed.
func slowest(timed []timedTest, n int) string {
	if len(timed) == 0 || n <= 0 {
		return ""
	}
	sorted := slices.Clone(timed)
	slices.SortFunc(sorted, func(a, b timedTest) int {
		switch {
		case a.elapsed > b.elapsed:
			return -1
		case a.elapsed < b.elapsed:
			return 1
		}
		if c := strings.Compare(a.pkg, b.pkg); c != 0 {
			return c
		}
		return strings.Compare(a.test, b.test)
	})
	sorted = sorted[:min(n, len(sorted))]
	var b strings.Builder
	fmt.Fprintf(&b, "skipgate: the %d slowest tests and subtests:\n", len(sorted))
	for _, t := range sorted {
		fmt.Fprintf(&b, "  %9.3fs  %s %s\n", t.elapsed, t.pkg, t.test)
	}
	return b.String()
}

// cpuLine is cpuUse's arithmetic, over values.
func cpuLine(used, wall time.Duration, cpus int) string {
	busy := 0.0
	if wall > 0 {
		busy = used.Seconds() / wall.Seconds()
	}
	return fmt.Sprintf("skipgate: the run used %.0f CPU-seconds in %.0f s, %.1f of %d CPUs busy on average",
		used.Seconds(), wall.Seconds(), busy, cpus)
}

// Verdict decides the run from what the stream said and what the producer did.
//
// Pure over values, because every branch here is a way a build reports green
// over a suite that did not run, and a rule exercised only by shelling out to
// `go test` is a rule nobody re-reads. Two of these were review findings on
// the shape that preceded it.
func Verdict(r report, producer error, declarationsBroken bool) (int, string) {
	switch {
	case producer != nil && len(r.failed) == 0 && len(r.failedPkgs) == 0:
		// THE PRODUCER FAILED AND THE STREAM DID NOT SAY WHY. A killed or
		// aborted `go test` is exactly this: a truncated stream carrying no
		// failure record, which every other branch would read as a clean run.
		// Decided first, because what it means is that the run did not finish
		// rather than that it passed.
		return 1, fmt.Sprintf("\nskipgate: the test command exited %v without reporting "+
			"a failure, so the run did not finish — its stream ends after %d "+
			"package(s). Nothing here can say the suite passed.", producer, len(r.ran))

	case len(r.failed) > 0 || len(r.failedPkgs) > 0:
		// DECIDED BEFORE "not one test ran": a build failure is both nothing
		// executed and a failed package, and the compile error is what the
		// reader can act on.
		//
		// BOTH counts, because a package can fail with no failing test (a
		// build error), and counting only tests would pass a tree that does
		// not compile. The PACKAGES ARE NAMED: a count says a package failed
		// and not which, in a stream covering 120 of them.
		note := fmt.Sprintf("\nskipgate: %d test(s) failed in %d package(s): %s",
			len(r.failed), len(r.failedPkgs), strings.Join(r.failedPkgs, ", "))
		if r.races > 0 {
			note += fmt.Sprintf("\n%d data race(s) reported, each printed whole above at `=== RACE`.", r.races)
		}
		if len(r.failed) == 0 {
			// A PACKAGE FAILED WITH NO FAILING TEST, which is three
			// different things and the reader has to be told which to look
			// for: it does not compile, its binary died under a test (a
			// panic, the race detector, a TestMain that exited), or it
			// failed after its last test finished. The orphaned count is
			// what separates the first from the rest — a build error prints
			// its own output at package level and leaves nothing buffered.
			note += "\nNo test in it reported a failure, so this is a package that " +
				"did not build, a binary that stopped under a test, or a\nTestMain " +
				"that exited non-zero."
			if r.orphaned > 0 {
				note += fmt.Sprintf(" %d test(s) had output and never reported "+
					"a result;\ntheir output is above, under ORPHANED.", r.orphaned)
			} else {
				note += " Nothing was buffered under a test, so the output above is " +
					"all there is."
			}
		}
		return 1, note

	case r.tests == 0:
		// NOT ONE TEST RAN. A toolchain error, an unusable package list, a
		// producer that died before its first record — or a package set that
		// contains no tests at all, which a guard counting PACKAGES would
		// have waved through, since a package with no test files still
		// reports itself. The shape this replaced printed "no test skipped"
		// and exited 0, certifying nothing.
		return 1, fmt.Sprintf("\nskipgate: not one test reported a result across "+
			"%d package(s). The test command produced no usable stream, so no "+
			"suite ran.", len(r.ran))

	case len(r.idle) > 0:
		return 1, fmt.Sprintf("\nskipgate: %d package(s) ran no test, and -every-package says each must: %s",
			len(r.idle), strings.Join(r.idle, ", "))

	case declarationsBroken:
		return 1, "\nskipgate: the declared skips and the observed ones disagree"

	case len(r.skipped) == 0:
		// Ordinary: every Environment entry's prerequisite was present. It can
		// no longer mean "nothing ran" — that is caught above.
		return 0, fmt.Sprintf("skipgate: %d test(s), none skipped, across %d package(s)",
			r.tests, len(r.ran))

	default:
		return 0, fmt.Sprintf("skipgate: %d skip(s) of %d test(s) across %d package(s), all declared",
			len(r.skipped), r.tests, len(r.ran))
	}
}

// coverage is what one run says about a declared test: whether it was among
// the tests the run ran, which is the only case in which an entry's not firing
// (or a measurement's not reporting) means anything.
type coverage struct {
	// passed is the packages whose binary reported pass ([report.passed]):
	// the only ones certain to have run every test the command selected to
	// its result.
	passed map[string]bool
	// reported is the tests that reported a result of their own
	// ([report.reported]).
	reported map[string]bool
	// narrowed is each package, by its short path, whose command chose a
	// subset of its tests (see [narrows]). Without it, a test that reported
	// nothing in a package that passed is a test that is not there.
	narrowed map[string]bool
}

// judges reports whether this run says anything about one declared test.
//
// A test that REPORTED its own result is judged whatever the command. One that
// reported nothing is judged only on an unnarrowed run of its package that
// passed: there every test ran, so a declared test that did not was renamed or
// deleted, which keeps the table from describing tests that no longer exist.
// On a narrowed run it is a test the filter left out, and judging it would
// fail every targeted run. In a FAILED package it may be a test the binary
// never reached (panic, race detector, -failfast, timeout) or died UNDER;
// calling either renamed or deleted would send the reader after the wrong
// defect. That run fails already, and the next passing one judges it.
func (c coverage) judges(pkg, test string) bool {
	if c.reported[pkg+"\x00"+test] {
		return true
	}
	return !c.narrowed[pkg] && c.passed[pkg]
}

// narrows reports whether a `go test` command line — its arguments after the
// program, and the GOFLAGS it runs under — runs a SUBSET of the tests in the
// packages it names: a non-empty -run or -skip.
//
// Read from the command because test2json never reports the tests a filter
// left out, and only on an unnarrowed run is a test's absence a fact about it.
// Every spelling is read: -run X, -run=X, --run, the binary's -test.run (which
// follows -args), and GOFLAGS' -run=X. An empty pattern narrows nothing.
// GOFLAGS written with `go env -w` is not read: missing it errs LOUD (the
// entries it left out are reported stale), never silent.
func narrows(args []string, goflags string) bool {
	filters := func(list []string, valueMayFollow bool) bool {
		for i, a := range list {
			if !strings.HasPrefix(a, "-") {
				continue
			}
			name := strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-")
			name, value, hasValue := strings.Cut(strings.TrimPrefix(name, "test."), "=")
			if name != "run" && name != "skip" {
				continue
			}
			if !hasValue && valueMayFollow && i+1 < len(list) {
				value = list[i+1]
			}
			if value != "" {
				return true
			}
		}
		return false
	}
	// GOFLAGS takes a flag's value only after an `=`, so a following word is
	// another flag there, never a value.
	return filters(args, true) || filters(strings.Fields(goflags), false)
}

// Judge splits observed skips into the ones nothing declared, and the [Always]
// entries that did not fire where this run judges their test ([coverage]).
//
// Pure over values, so the arithmetic of the gate is testable without running
// a suite — the same reason internal/textindex and internal/solo/partition
// keep theirs out of the I/O.
func Judge(observed []Skip, cov coverage) (unlisted, stale []Skip) {
	for _, s := range observed {
		if entry(s) == nil {
			unlisted = append(unlisted, s)
		}
	}
	for _, a := range allowed {
		// Not run here says nothing about the entry: each test target covers
		// one half of the tree, a -run covers part of a package, and a
		// package that failed may have stopped before it ([coverage]).
		if a.When != Always || !cov.judges(a.Package, a.Test) {
			continue
		}
		if !slices.ContainsFunc(observed, func(s Skip) bool {
			return s.Package == a.Package && s.Test == a.Test
		}) {
			stale = append(stale, Skip{Package: a.Package, Test: a.Test})
		}
	}
	return unlisted, stale
}

// entry finds the allowance covering one observed skip.
func entry(s Skip) *Allowance {
	for i := range allowed {
		if allowed[i].Package == s.Package && allowed[i].Test == s.Test {
			return &allowed[i]
		}
	}
	return nil
}
