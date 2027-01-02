// Command partition deals the two halves of the test suite into shards, so
// that `make test` and `make test-solo` (and the CI jobs that run each of
// them) run exactly the packages, and the tests of each, they own.
//
//	go run ./internal/solo/partition parallel   # everything that shares a runner
//	go run ./internal/solo/partition solo       # everything that needs one to itself
//	go run ./internal/solo/partition gates      # the gates over the source tree
//	go run ./internal/solo/partition -weights test-weights.tsv parallel
//	go run ./internal/solo/partition -weights test-weights.tsv -shard 2/4 -p 4 parallel
//	go run ./internal/solo/partition -weights test-weights.tsv -shard 2/4 -p 4 -units parallel
//	go run ./internal/solo/partition -weights test-weights.tsv -p 4 plan PLAN
//	go run ./internal/solo/partition check test-weights.tsv
//	go run ./internal/solo/partition measure PLAN TIMINGS > test-weights.tsv
//	go run ./internal/solo/partition verify PLAN parallel TIMINGS
//
// The rule is one line: a package is solo iff its tests import
// [github.com/crewlet/crewlet/internal/solo], whose doc says why that is the
// mechanism and what every obvious alternative cost when it was measured, and a
// gate over the tree, in neither half, iff they import
// [github.com/crewlet/crewlet/internal/solo/treegate]. This command reads
// DECLARATIONS and nothing else — whether the declarations are COMPLETE is
// internal/solo's own roster guard, which fails the build when a package that
// stands up a multi-member broker, or judges the tree, has not declared it.
//
// It exists as a Go program rather than a shell pipeline because the guards
// below are the point, and a pipeline gets them wrong in ways that pass: the
// `go list | grep -v` this replaced discarded go list's exit status through
// $(shell ...), so a listing that failed halfway ran a SUBSET of the suite and
// reported success.
//
// # Weights decide ORDER and PLACE, never MEMBERSHIP
//
// `-weights FILE` names each package's weight on a measured run
// (`importpath<TAB>seconds<TAB>cpu`, what internal/skipgate's -timings writes,
// with a line per top-level test under each package giving that test's share
// of its binary's wall time, and a `-NAME` line per sharded run, below), and
// it changes which shard a package or a test runs in and when, and nothing
// else.
//
// THE PARALLEL HALF IS DEALT BY CPU, the solo half by wall time. The
// parallel half's runners are CPU-bound (skipgate's CPU line read 3.2-3.7 of
// 4 CPUs busy on every race shard), so a package's wall time there measures
// what shared the machine with it as much as its own work: internal/engine
// read 804 s beside 1,440 s of other packages, and a deal balancing walls put
// the most work beside the package that could least afford it, whose shard
// ran 15.6 minutes while its peers ran 10-12. Balanced by CPU, every shard
// carries the same work. The solo half runs one package at a time and mostly
// waits (0.7 of 4 CPUs busy), so its shard takes the SUM of its packages'
// walls, and that is what it is dealt by.
//
// Which packages are in the half is go list plus the marker, exactly as without
// weights: every way a weight can be wrong (missing, zero, stale, naming a
// package or test that no longer exists) moves a package or test to another
// shard or later in one, and none of them can drop one. A package the file does
// not name weighs the median of the half's measured packages, so a new package
// lands mid-queue rather than first or last; a file naming none of the half
// weighs every package alike, which is go list's order, and says so on stderr.
//
// # Shards: weights decide WHICH RUNNER, never WHETHER
//
// `-shard I/N` prints the I-th of N shards of a half, so that ci.yml can run
// one half on N runners at once, and `-p` is how many units a shard runs at
// once (the Makefile's PARALLEL_HALF_PACKAGES, or 1 for the solo half). A
// shard is a list of UNITS, each one `go test`: a whole package, or a piece of
// one (below). The units are dealt longest first by the half's weight, each to
// the shard carrying the least so far (ties to the shard with fewer units, then
// the lower one): the longest-processing-time rule, under which no shard
// carries more than an even split plus the heaviest unit. Without weights every
// package weighs one and the deal is round-robin over go list's order.
//
// Each shard runs its units longest first by WALL time, whatever the half is
// dealt by: a unit holds one of the shard's -p slots for its whole wall, and
// `go test` and internal/skipgate both start runs strictly in the order given,
// so a long unit started last ends the shard late. Measured on CI before
// weights existed: internal/search (472 s), internal/store (203 s) and
// internal/worklet (412 s) started at +752 s, +802 s and +823 s of a 1235 s
// step, and the step ended on those three with the rest of the runner idle.
//
// Membership is still the half's, exactly. Every invocation deals all N shards
// and prints nothing unless each package of the half is whole in exactly one,
// or split into pieces in distinct shards whose tests are each in exactly one
// ([dealtOnce], [admitOnce]).
//
// Every runner must deal from the SAME weights file, or two runners can
// disagree about a package: ci.yml fetches the measurement once, in the job
// that plans the shards, and hands every shard that one file.
//
// # A package heavier than a shard is dealt by test
//
// A unit is a floor no shard holding it can end under. So a package that
// weighs more than a shard's share of the half, or runs longer than a shard is
// expected to (the half's walls summed, over its shards and their -p slots),
// is split into as many pieces as that takes, at most one per shard and per
// measured test. Its tests are dealt among the pieces longest first, by their
// seconds. A test's seconds are its share of its binary's wall (skipgate), so
// a serial test weighs all of its run and a parallel one its share, and the
// package's wall less its tests' sum is its setup (TestMain, shared fixtures,
// the time between tests), which every piece runs again: a piece weighs that
// setup plus its tests. A file whose tests sum past their package's wall (one
// an older skipgate wrote, which timed each test's busy span) is scaled to it.
//
// Every piece but one runs `-run` of the tests listed for it, anchored
// (`^(?:TestA|TestB)$`); the piece with the most tests runs `-skip` of every
// test listed elsewhere, so a test the weights do not name, added or renamed
// since they were measured, runs there. Every deal checks that each test runs
// in exactly one piece, from the patterns as printed, for every known test and
// for a name no test has. internal/solo's doc refuses -skip as the way a
// package joins the solo half, because a test it drops passes unseen; here it
// drops nothing, since it names only tests another piece of the same package
// runs, and the aggregate jobs prove each ran once ([verify]). A pattern is
// per `go test` and test names repeat across packages, so each piece is a
// `go test` of its own, and a pattern stays within [maxPattern].
//
// A TEST THAT IS GONE IS DEALT NOWHERE ([measurement.current]). The measurement
// is main's, and a branch renames and splits tests: a piece of nothing but
// names that are gone has nothing to run, which fails its shard. So each
// package's test files are read for the tests they declare, and the seconds of
// one that is gone go in even parts to those the package has gained, most
// likely the same test by another name.
//
// ONE PACKAGE'S COMPILE IS WEIGHED TOO ([engine]). A shard compiles what its
// tests need before the first of them, and no weight counts that. Most of it
// every shard pays alike, but internal/engine's tests are one compile nothing
// can run beside, about 100 s on each shard that holds any of them. So each
// piece of it weighs that much more, and it is cut by its CPU alone, into the
// fewest pieces that fit a shard: its wall is mostly the other packages on its
// cores, which its parallel tests take over as those end, and cutting by it
// made eleven shards compile what five need to. Replayed over three runs, the
// same rule for every package's own compile won nothing more.
//
// SUCH A PIECE FILLS ITS SHARD, so a package cut for its length gets no more
// pieces than the shards those leave. internal/sandbox/executor's wall asks for
// one on every shard: eleven then held a piece of each, 3,080 CPU-seconds
// beside 2,043 on the other twenty (2027-01-02). In twenty pieces it leaves
// every shard at 2,368.
//
// A SHARD THAT RUNS ONE UNIT AT A TIME IS FILLED INSTEAD ([fill]): it ends when
// the sum of its units does, and most of the solo half is three packages, with
// next to nothing small to even out pieces of one length by. Two of ten shards
// ran 796 s of it beside 530 on the others (2027-01-02). So a package is cut
// where its shard has an even share, and goes on in the emptiest one left,
// which leaves all ten within 40 s of 600 in no more pieces.
//
// # Units: what a shard runs
//
// `-units` prints a shard's units, one per line, each the trailing arguments
// of one `go test`, TAB-separated (`PACKAGE`, `-run PATTERN PACKAGE` or
// `-skip PATTERN PACKAGE`), then `# N units`. internal/skipgate reads them from
// a pipe, whose status make's /bin/sh discards, so the closing line is how it
// tells a whole list from one a failed partition cut short. Without -units the
// shard's packages are printed, one per line, for the Makefile's prebuild.
//
// # Measure: one measurement, carried forward
//
// `measure PLAN TIMINGS` writes the next measurement from the one a run was
// dealt from and what its shards timed. PLAN is the directory `plan` writes
// (below). TIMINGS holds one directory per shard, test-timings-RUN-I-of-N,
// holding that shard's test-timings.tsv: RUN is a half or another suite CI
// shards, which times only its run line.
//
// A package is sampled only when every unit it was dealt timed it; one whose
// shard failed, was cancelled or handed nothing on keeps its lines as the plan
// had them, so a red run measures what it did run and loses nothing else. A
// package dealt in pieces is joined as the one binary it was split from: its
// tests as timed, its wall their sum plus the pieces' mean setup, its CPU
// theirs less every setup but one. Each sample moves the measurement half the
// way to it ([sampleShare] says why), and a test its sampled package no
// longer ran is dropped. A package in neither half is dropped.
//
// Each run timed whole, every shard's file present with its run line and,
// for a half, every unit's package timed, is summed into `-RUN`: its shards'
// walls and their binaries' CPU, carried forward the same way, which is how
// many CPUs a shard keeps busy and how long the whole run is. A test two shards
// timed is refused, and so is a leg of another plan. The result is read back
// with the strict reader before it is written, and `check FILE` is that
// reader's verdict alone.
//
// # Plan: how many shards, and what each runs
//
// `plan PLAN` prints how many shards each sharded suite runs on (`SUITE N`,
// one line each: the parallel half, the solo half, the dashboard's unit
// suite), so ci.yml sizes its matrix from the measurement, not from a count
// written into the workflow. It deals both halves over them and writes the
// directory PLAN: each half's packages (HALF.txt), each shard's units
// (HALF-I.units) and the measurement they were dealt from (test-weights.tsv).
// ALL OF IT FROM ONE LISTING: every shard waits for the plan, and `go list` is
// most of what a shard's own deal takes.
//
// A run lasts as long as its longest shard, and no shard can end before its
// longest unit. That unit is the measurement's floor: a package's wall, or,
// for one dealt by test, its setup plus its longest test, the most any
// piece of it can be. So every suite is sized to shards of one LENGTH: the
// longest floor of either half, and never under [minShardSeconds]. Each suite
// gets the shards its work needs at that length, so all of them end near the
// floor, together, on the fewest runners that can:
//
//   - the parallel half's work is its CPU over the CPUs a shard keeps busy,
//     read from its `-parallel` line;
//   - the solo half's is the sum of its walls, as one unit runs at a time;
//   - the dashboard's is its `-dashboard` line's wall.
//
// A suite the measurement does not time (no package of a half, or no run
// line) gets [maxShards], the most, as the run cannot know it is small. No
// half gets more shards than packages, so no shard is empty.
//
// # Verify: what the shards ran is what the plan dealt
//
// `verify PLAN HALF TIMINGS` holds a sharded half against its plan, PLAN and
// TIMINGS as measure reads them; every shard of the half must have handed its
// timings on.
// Every unit's package ran in its shard and nothing else did, every test a
// piece ran is one its pattern admits, and no test ran in two shards. It names
// each test the weights did not, which ran once like the rest.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// goCommand is the toolchain to discover packages with.
//
// THE ONE THE CALLER SELECTED, not whatever `go` PATH resolves to. The
// Makefile lets a caller pick with `make GO=/path/to/go` and uses $(GO) for
// every other command, so a hardcoded `go` here would discover packages with
// one toolchain and run the tests with another — or fail outright where the
// selected toolchain is not on PATH at all. The Makefile exports this
// alongside $(GO); a bare `go` is the fallback for anyone running the command
// by hand.
func goCommand() string {
	if selected := os.Getenv("CREWLET_GO"); selected != "" {
		return selected
	}
	return "go"
}

// marker is the package whose import declares "this one runs alone", and
// gateMarker the one whose import declares "this one is a gate over the tree".
const (
	marker     = "github.com/crewlet/crewlet/internal/solo"
	gateMarker = marker + "/treegate"
)

// maxPattern is the most bytes a piece's -run or -skip pattern may hold: half
// of Linux's 128 KiB limit on one argument (MAX_ARG_STRLEN), which the test
// binary's `-test.skip=PATTERN` is. Past it the lightest listed tests return to
// the catch-all, which costs balance and never a test.
const maxPattern = 64 << 10

// pkg is the slice of `go list -json` this needs.
//
// XTestImports is not decoration and it is the field a hand-written filter
// would have missed: internal/node and internal/statelog are EXTERNAL test
// packages (`package node_test`), so their imports land here and not in
// TestImports. A query reading only TestImports would put two of the heavy
// packages back in the shared runner, which is the bug this command was
// written to fix.
//
// TestGoFiles and XTestGoFiles, in Dir, are where its tests are declared
// ([declaredTests]).
type pkg struct {
	ImportPath   string
	TestImports  []string
	XTestImports []string
	Dir          string
	TestGoFiles  []string
	XTestGoFiles []string
}

// declares reports whether p's tests import marker.
func declares(p pkg, marker string) bool {
	return slices.Contains(p.TestImports, marker) || slices.Contains(p.XTestImports, marker)
}

// parts is the suite's three, the two halves and the gates over the tree, and
// each package's test files.
type parts struct {
	parallel, solo, gates []string
	files                 map[string][]string
}

// partition splits listed packages into the three sets, preserving go list's
// order so the printed lists are stable between runs, and refuses a package
// that declares itself both alone and a gate.
//
// Pure over values, in the tradition of internal/textindex and internal/search:
// the arithmetic of a partition is exactly the part worth testing, and a rule
// that can only be exercised by shelling out to the toolchain is a rule nobody
// re-reads.
func partition(pkgs []pkg) (parts, error) {
	out := parts{files: map[string][]string{}}
	for _, p := range pkgs {
		files := []string{}
		for _, f := range slices.Concat(p.TestGoFiles, p.XTestGoFiles) {
			files = append(files, filepath.Join(p.Dir, f))
		}
		out.files[p.ImportPath] = files
		switch solo, gate := declares(p, marker), declares(p, gateMarker); {
		case solo && gate:
			return parts{}, fmt.Errorf("%s imports both %s and %s: a package is in one part of the suite", p.ImportPath, marker, gateMarker)
		case solo:
			out.solo = append(out.solo, p.ImportPath)
		case gate:
			out.gates = append(out.gates, p.ImportPath)
		default:
			out.parallel = append(out.parallel, p.ImportPath)
		}
	}
	return out, nil
}

// measurement is one weights file: each package's wall time and CPU, the
// seconds of each top-level test under it, and each run's own line by the
// run's name ("" in a shard's timings, the sharded run's in a measurement).
type measurement struct {
	packages map[string]weight
	tests    map[string]map[string]float64
	runs     map[string]weight
}

// weight is one package's line: its test binary's wall time, and its share of
// the CPU its run used (internal/skipgate's cpuShares).
type weight struct{ wall, cpu float64 }

// of is each package's weight of the kind a half is dealt by: CPU for the
// parallel half and wall time for the solo half.
func (m measurement) of(kind string) map[string]float64 {
	if m.packages == nil {
		return nil
	}
	out := make(map[string]float64, len(m.packages))
	for p, w := range m.packages {
		if kind == "solo" {
			out[p] = w.wall
		} else {
			out[p] = w.cpu
		}
	}
	return out
}

// topLevelTest reports whether name is one `go test -json` gives a top-level
// test, fuzz target or example: the three kinds a package's binary runs and
// times. A subtest's name carries a slash, a name with a space is not one
// cmd/go prints, and one going on in lower case (Testdata) is a helper's.
func topLevelTest(name string) bool {
	if strings.ContainsAny(name, " /") {
		return false
	}
	for _, kind := range []string{"Test", "Fuzz", "Example"} {
		if rest, ok := strings.CutPrefix(name, kind); ok {
			next, _ := utf8.DecodeRuneInString(rest)
			return !unicode.IsLower(next)
		}
	}
	return false
}

// declaredTests is the top-level tests files declare, each by the line gofmt
// has it begin on. One in a raw string passes for a test too, which costs a
// name in a pattern and nothing else.
func declaredTests(files []string) (map[string]bool, error) {
	declared := map[string]bool{}
	for _, path := range files {
		text, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		for line := range bytes.Lines(text) {
			if rest, ok := bytes.CutPrefix(line, []byte("func ")); ok {
				name, _, _ := bytes.Cut(rest, []byte("("))
				if t := string(name); topLevelTest(t) && t != "TestMain" {
					declared[t] = true
				}
			}
		}
	}
	return declared, nil
}

// current is the measurement over the tests as files, each package's own,
// declare them now, telling log of each package it changes; see the package
// doc. A package that lost tests and gained none is lighter by them. A package
// files does not name keeps its lines. An example is no gain: one without
// output is never run.
func (m measurement) current(files map[string][]string, log io.Writer) (measurement, error) {
	now := measurement{packages: maps.Clone(m.packages), tests: maps.Clone(m.tests), runs: m.runs}
	for _, p := range slices.Sorted(maps.Keys(m.tests)) {
		own, listed := files[p]
		if !listed {
			continue
		}
		declared, err := declaredTests(own)
		if err != nil {
			return measurement{}, err
		}
		gone, tests := map[string]float64{}, map[string]float64{}
		for t, s := range m.tests[p] {
			if declared[t] {
				tests[t] = s
			} else {
				gone[t] = s
			}
		}
		if len(gone) == 0 {
			continue
		}
		var gained []string
		for t := range declared {
			if _, measured := m.tests[p][t]; !measured && !strings.HasPrefix(t, "Example") {
				gained = append(gained, t)
			}
		}
		lost := sumOf(gone)
		for _, t := range gained {
			tests[t] = lost / float64(len(gained))
		}
		if all := max(m.packages[p].wall, sumOf(m.tests[p])); len(gained) == 0 && all > 0 {
			left := 1 - lost/all
			now.packages[p] = weight{wall: m.packages[p].wall * left, cpu: m.packages[p].cpu * left}
		}
		now.tests[p] = tests
		fmt.Fprintf(log, "partition: %s no longer has %d of the tests the measurement times, %.0f s in all, and has gained %d\n",
			p, len(gone), lost, len(gained))
	}
	return now, nil
}

// runName is the name a measurement gives a sharded run's line: the half, or
// another suite CI shards (`dashboard`).
var runName = regexp.MustCompile(`^[a-z][a-z0-9]*$`)

// readWeights parses a weights file: `importpath<TAB>seconds<TAB>cpu` per
// package (finite, non-negative), `importpath<TAB>Test<TAB>seconds` per
// top-level test under it, and at most one `-NAME<TAB>seconds<TAB>cpu` per
// run, NAME empty in a shard's timings and [runName] in a measurement.
//
// STRICT, since skipgate's -timings and [measure] are the only producers:
// blank lines are skipped, and a malformed line (never a subtest, see
// [topLevelTest]), a package, test or run named twice, or a test whose package
// has no line is refused naming it. The rule may change freely: ci.yml drops a
// measurement this reader refuses, with a warning, and main measures afresh.
func readWeights(r io.Reader, name string) (measurement, error) {
	m := measurement{packages: map[string]weight{}, tests: map[string]map[string]float64{}, runs: map[string]weight{}}
	firstTestLine := map[string]int{}
	seconds := func(line int, text string) (float64, error) {
		w, err := strconv.ParseFloat(text, 64)
		if err != nil || math.IsNaN(w) || math.IsInf(w, 0) || w < 0 {
			return 0, fmt.Errorf("%s:%d: %q is not a finite, non-negative number of seconds", name, line, text)
		}
		return w, nil
	}
	sc := bufio.NewScanner(r)
	for line := 1; sc.Scan(); line++ {
		text := sc.Text()
		if text == "" {
			continue
		}
		fields := strings.Split(text, "\t")
		if len(fields) != 3 || fields[0] == "" || strings.ContainsAny(fields[0], " ") {
			return measurement{}, fmt.Errorf("%s:%d: %q is neither `importpath<TAB>seconds<TAB>cpu` nor "+
				"`importpath<TAB>Test<TAB>seconds` — the file internal/skipgate -timings writes is the only format read here",
				name, line, text)
		}
		path := fields[0]
		if run, ok := strings.CutPrefix(path, "-"); ok {
			if run != "" && !runName.MatchString(run) {
				return measurement{}, fmt.Errorf("%s:%d: %q names no run: a run's line is `-` in a shard's timings "+
					"and `-NAME` in a measurement, NAME lower-case letters and digits", name, line, path)
			}
			wall, err := seconds(line, fields[1])
			if err != nil {
				return measurement{}, err
			}
			cpu, err := seconds(line, fields[2])
			if err != nil {
				return measurement{}, err
			}
			if _, dup := m.runs[run]; dup {
				return measurement{}, fmt.Errorf("%s:%d: the run %q is named twice; a file times each run once, "+
					"so this one is two spliced together", name, line, run)
			}
			m.runs[run] = weight{wall: wall, cpu: cpu}
			continue
		}
		if !topLevelTest(fields[1]) {
			wall, err := seconds(line, fields[1])
			if err != nil {
				return measurement{}, fmt.Errorf("%w; nor is it a top-level test's name "+
					"(Test…, Fuzz… or Example…, with no space or slash)", err)
			}
			cpu, err := seconds(line, fields[2])
			if err != nil {
				return measurement{}, err
			}
			if _, dup := m.packages[path]; dup {
				return measurement{}, fmt.Errorf("%s:%d: %s is named twice; a measured run times each package "+
					"once, so this file is two runs spliced together", name, line, path)
			}
			m.packages[path] = weight{wall: wall, cpu: cpu}
			continue
		}
		test := fields[1]
		w, err := seconds(line, fields[2])
		if err != nil {
			return measurement{}, err
		}
		if _, dup := m.tests[path][test]; dup {
			return measurement{}, fmt.Errorf("%s:%d: %s %s is named twice; a measured run times each test "+
				"once, so this file is two runs spliced together", name, line, path, test)
		}
		if m.tests[path] == nil {
			m.tests[path] = map[string]float64{}
			firstTestLine[path] = line
		}
		m.tests[path][test] = w
	}
	if err := sc.Err(); err != nil {
		return measurement{}, fmt.Errorf("read %s: %w", name, err)
	}
	for _, path := range slices.Sorted(maps.Keys(m.tests)) {
		if _, ok := m.packages[path]; !ok {
			return measurement{}, fmt.Errorf("%s:%d: %s times tests of a package it does not time; "+
				"skipgate writes a test's line only under its package's", name, firstTestLine[path], path)
		}
	}
	return m, nil
}

// weigh gives every package of a half its weight, and says how many the
// measurement did not name.
//
// A named package keeps its own seconds. An unnamed one (new or renamed) weighs
// the MEDIAN of the half's measured packages: neither first nor last, the honest
// position for a package nothing is known about. The median is of THIS half
// only, so a file that also times the other half (internal/e2e) cannot drag it.
// With nothing measured every package weighs one, giving go list's order;
// measured == nil (no weights asked for) is the same answer.
func weigh(half []string, measured map[string]float64) (weights map[string]float64, unmeasured int) {
	var known []float64
	for _, p := range half {
		if w, ok := measured[p]; ok {
			known = append(known, w)
		}
	}
	fallback := 1.0
	if len(known) > 0 {
		fallback = median(known)
	}
	weights = make(map[string]float64, len(half))
	for _, p := range half {
		w, ok := measured[p]
		if !ok {
			w = fallback
			unmeasured++
		}
		weights[p] = w
	}
	return weights, unmeasured
}

// median of a non-empty slice, which it sorts.
func median(xs []float64) float64 {
	sort.Float64s(xs)
	mid := len(xs) / 2
	if len(xs)%2 == 1 {
		return xs[mid]
	}
	return (xs[mid-1] + xs[mid]) / 2
}

// order prints the longest first, ties in the listed order.
//
// A STABLE sort on weight alone, so the tie-break is go list's own order: with
// no weights every package ties and the half comes out exactly as listed,
// which is what `make test` printed before weights existed, and with weights
// the answer is still a function of the list and the file and nothing else —
// no map iteration reaches it.
func order(half []string, weights map[string]float64) []string {
	out := slices.Clone(half)
	slices.SortStableFunc(out, func(a, b string) int { return cmp.Compare(weights[b], weights[a]) })
	return out
}

// profile is one package of a half as the deal weighs it: its weight of the
// half's kind, its wall, the setup each of its pieces runs again, the weight of
// the compile each shard holding any of it pays ([engineCompile]), and each
// measured top-level test's seconds, scaled so they sum to at most the wall.
type profile struct {
	weight, wall, setup, compile float64
	tests                        map[string]float64
}

// engine is the one package whose compile is weighed; see the package doc.
const engine = "github.com/crewlet/crewlet/internal/engine"

// engineCompile is that compile in the parallel half's CPU-seconds: the 100 s
// longer a shard with the engine compiles, times the 3.4 CPUs a shard's tests
// keep busy (three runs, 2026-12-24). IT NEEDS NO UPKEEP: replayed at anything
// from 170 to 510 the slowest shard ends within half a minute, and the shards
// run the same minutes in all.
const engineCompile = 340.0

// sumOf adds seconds in name order: every runner deals the same file and must
// reach the same deal, and a sum in map order differs in its last bits from
// one process to the next, which moves a tie between two shards' loads.
func sumOf(seconds map[string]float64) float64 {
	var sum float64
	for _, name := range slices.Sorted(maps.Keys(seconds)) {
		sum += seconds[name]
	}
	return sum
}

// profiles weighs every package of a half, and says how many the measurement
// did not name; see the package doc.
func profiles(half []string, m measurement, kind string) (map[string]profile, int) {
	weights, unmeasured := weigh(half, m.of(kind))
	walls, _ := weigh(half, m.of("solo"))
	out := make(map[string]profile, len(half))
	for _, p := range half {
		pr := profile{weight: weights[p], wall: walls[p]}
		if _, measured := m.packages[p]; measured && len(m.tests[p]) > 0 && pr.wall > 0 {
			sum := sumOf(m.tests[p])
			scale := 1.0
			if sum > pr.wall {
				scale = pr.wall / sum
			}
			pr.tests = make(map[string]float64, len(m.tests[p]))
			for t, s := range m.tests[p] {
				pr.tests[t] = s * scale
			}
			pr.setup = max(0, pr.wall-sum*scale)
			if p == engine && kind == "parallel" {
				pr.compile = engineCompile
			}
		}
		out[p] = pr
	}
	return out, unmeasured
}

// unit is one `go test` of a shard: a whole package, or a piece of one.
type unit struct {
	pkg string
	// flag is "" for a whole package, "-run" for a piece running the tests
	// listed for it, and "-skip" for the catch-all, which runs every test
	// not listed elsewhere; pattern is its argument, built from tests.
	flag, pattern string
	tests         []string
	// weight is of the half's kind and wall in seconds: what the deal and
	// each shard's order go by.
	weight, wall float64
}

// args is the unit's trailing `go test` arguments.
func (u unit) args() []string {
	if u.flag == "" {
		return []string{u.pkg}
	}
	return []string{u.flag, u.pattern, u.pkg}
}

// anchored is one alternation of whole top-level names, so -run and -skip
// match those tests and each of their subtests, and nothing else.
func anchored(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = regexp.QuoteMeta(n)
	}
	return "^(?:" + strings.Join(quoted, "|") + ")$"
}

// admits reports whether a unit with flag and its compiled pattern runs the
// top-level test name.
func admits(flag string, re *regexp.Regexp, name string) bool {
	switch flag {
	case "-run":
		return re.MatchString(name)
	case "-skip":
		return !re.MatchString(name)
	}
	return true
}

// piecesOf is how many pieces a package is dealt in: enough that none weighs
// more than share, and that none runs longer than span as far as room, the
// shards no weighed compile fills, allows; at most n and one per measured test.
// A package with no measured tests is never split. One whose compile is
// weighed is cut by weight alone, into pieces that fit a share beside it, and
// never so many that a piece compiles for longer than it tests.
func piecesOf(pr profile, share, span float64, n, room int) int {
	if len(pr.tests) == 0 {
		return 1
	}
	if pr.compile > 0 {
		share, span = max(share-pr.compile, pr.compile), 0
	}
	k := 1
	if span > 0 {
		k = min(int(math.Ceil(pr.wall/span-1e-9)), room)
	}
	if share > 0 {
		k = max(k, int(math.Ceil(pr.weight/share-1e-9)))
	}
	return max(1, min(k, n, len(pr.tests)))
}

// longestFirst is the package's measured tests by their seconds, ties by name.
func (pr profile) longestFirst() []string {
	names := slices.Sorted(maps.Keys(pr.tests))
	slices.SortStableFunc(names, func(a, b string) int { return cmp.Compare(pr.tests[b], pr.tests[a]) })
	return names
}

// piece is what a piece running tests weighs and how long it runs: they, the
// setup it runs again and the compile its shard pays.
func (pr profile) piece(tests []string) (weight, wall float64) {
	var secs float64
	for _, t := range tests {
		secs += pr.tests[t]
	}
	frac := (pr.setup + secs) / pr.wall
	return pr.weight*frac + pr.compile, pr.wall * frac
}

// split deals a package's measured tests into k pieces, longest first, each to
// the piece carrying the least (ties to fewer tests, then the lower piece), and
// answers their units ([unitsOf]).
func split(p string, pr profile, k, limit int) []unit {
	bins := make([][]string, k)
	loads := make([]float64, k)
	for _, t := range pr.longestFirst() {
		least := 0
		for i := 1; i < k; i++ {
			if loads[i] < loads[least] || (loads[i] == loads[least] && len(bins[i]) < len(bins[least])) {
				least = i
			}
		}
		bins[least] = append(bins[least], t)
		loads[least] += pr.tests[t]
	}
	return slices.DeleteFunc(unitsOf(p, pr, bins, limit), func(u unit) bool { return u.pkg == "" })
}

// unitsOf is the unit of each of a package's pieces, by the tests each holds.
// The piece with the most tests is the catch-all, so the fewest are listed;
// while the listed names outgrow limit bytes ([maxPattern]), the lightest go
// back to it, and a piece left with none answers a unit of no package. It
// answers nil when no piece is left to list: the package runs whole.
func unitsOf(p string, pr profile, bins [][]string, limit int) []unit {
	bins, names := slices.Clone(bins), pr.longestFirst()
	catch := 0
	for i := range bins {
		if len(bins[i]) > len(bins[catch]) {
			catch = i
		}
	}
	listed := map[string]int{}
	size := len(anchored(nil))
	for i, bin := range bins {
		if i == catch {
			continue
		}
		for _, t := range bin {
			listed[t] = i
			size += len(regexp.QuoteMeta(t)) + 1
		}
	}
	for lightest := len(names) - 1; size > limit && lightest >= 0; lightest-- {
		t := names[lightest]
		if i, ok := listed[t]; ok {
			delete(listed, t)
			bins[i] = slices.DeleteFunc(bins[i], func(s string) bool { return s == t })
			bins[catch] = append(bins[catch], t)
			size -= len(regexp.QuoteMeta(t)) + 1
		}
	}
	if len(listed) == 0 {
		return nil
	}
	units := make([]unit, len(bins))
	for i, bin := range bins {
		flag, list := "-run", slices.Sorted(slices.Values(bin))
		if i == catch {
			flag, list = "-skip", slices.Sorted(maps.Keys(listed))
		} else if len(bin) == 0 {
			continue
		}
		weight, wall := pr.piece(bin)
		units[i] = unit{pkg: p, flag: flag, pattern: anchored(list), tests: list, weight: weight, wall: wall}
	}
	return units
}

// shard names one of N shards of a half, numbered from 1 as `-shard I/N` reads.
type shard struct{ index, count int }

// parseShard reads `-shard I/N`; empty is the whole half, shard 1 of 1.
func parseShard(s string) (shard, error) {
	if s == "" {
		return shard{1, 1}, nil
	}
	i, n, ok := strings.Cut(s, "/")
	index, errI := strconv.Atoi(i)
	count, errN := strconv.Atoi(n)
	if !ok || errI != nil || errN != nil || count < 1 || index < 1 || index > count {
		return shard{}, fmt.Errorf("-shard %q is not I/N with 1 <= I <= N (it is the TEST_SHARD make variable)", s)
	}
	return shard{index, count}, nil
}

// deal splits a half into n shards of units, each shard running at most slots
// of them at once; see the package doc.
//
// Units go out heaviest first, each to the least loaded shard that holds no
// piece of its package, so the answer depends on the list and the weights
// alone. Each shard is then ordered longest first by wall, stably.
func deal(half []string, profs map[string]profile, n, slots int) [][]unit {
	var shards [][]unit
	if slots > 1 {
		shards = spread(half, profs, n, slots)
	} else {
		shards = fill(half, profs, n)
	}
	for _, s := range shards {
		slices.SortStableFunc(s, func(a, b unit) int { return cmp.Compare(b.wall, a.wall) })
	}
	return shards
}

// overfull is how far past an even share, of that share, a shard is filled
// before a package is cut for it. A tenth is what whole tests leave between the
// shards anyway; at a twentieth it cuts packages of half a minute into a piece
// for every shard, and at a fifth a shard ends a minute after the rest.
const overfull = 0.1

// fill deals a half whose shards each run one unit at a time; see the package
// doc. The heaviest package left goes to the emptiest shard that holds none of
// it. What does not fit there is cut: the shard takes its longest tests, then
// every shorter one it still has room for, and the rest is a package left.
func fill(half []string, profs map[string]profile, n int) [][]unit {
	type part struct {
		pkg    string
		weight float64
		tests  []string // longest first
	}
	var total float64
	left := make([]part, len(half))
	for i, p := range half {
		left[i] = part{p, profs[p].weight + profs[p].compile, profs[p].longestFirst()}
		total += left[i].weight
	}
	share := total / float64(n)
	loads, held := make([]float64, n), make([]int, n)
	bins, at := map[string][][]string{}, map[string][]int{}
	for len(left) > 0 {
		slices.SortStableFunc(left, func(a, b part) int { return cmp.Compare(b.weight, a.weight) })
		own, pr := left[0], profs[left[0].pkg]
		left = left[1:]
		to := -1
		for i := range n {
			if !slices.Contains(at[own.pkg], i) && (to < 0 || loads[i] < loads[to] || (loads[i] == loads[to] && held[i] < held[to])) {
				to = i
			}
		}
		if len(at[own.pkg]) < n-1 && len(own.tests) > 1 && loads[to]+own.weight > share*(1+overfull) {
			var took, rest []string
			for _, t := range own.tests {
				if weight, _ := pr.piece(append(took, t)); len(took) == 0 || loads[to]+weight <= share {
					took = append(took, t)
				} else {
					rest = append(rest, t)
				}
			}
			if len(rest) > 0 {
				weight, _ := pr.piece(rest)
				left = append(left, part{own.pkg, weight, rest})
				own.tests = took
				own.weight, _ = pr.piece(took)
			}
		}
		loads[to] += own.weight
		held[to]++
		bins[own.pkg] = append(bins[own.pkg], own.tests)
		at[own.pkg] = append(at[own.pkg], to)
	}
	shards := make([][]unit, n)
	for _, p := range half {
		pr := profs[p]
		var units []unit
		if len(bins[p]) > 1 {
			units = unitsOf(p, pr, bins[p], maxPattern)
		}
		if units == nil {
			units = []unit{{pkg: p, weight: pr.weight + pr.compile, wall: pr.wall}}
		}
		for i, u := range units {
			if u.pkg != "" {
				shards[at[p][i]] = append(shards[at[p][i]], u)
			}
		}
	}
	return shards
}

// spread deals a half whose shards run several units at once: pieces of one
// length ([split]), and every unit longest first, to the least loaded shard.
func spread(half []string, profs map[string]profile, n, slots int) [][]unit {
	var total, walls float64
	for _, p := range half {
		total += profs[p].weight
		walls += profs[p].wall
	}
	share := total / float64(n)
	span := walls / float64(n*slots)
	weights := make(map[string]float64, len(half))
	room := n
	for _, p := range half {
		weights[p] = profs[p].weight
		if profs[p].compile > 0 {
			room -= piecesOf(profs[p], share, span, n, n)
		}
	}
	var units []unit
	for _, p := range order(half, weights) {
		pr := profs[p]
		if k := piecesOf(pr, share, span, n, room); k > 1 {
			if pieces := split(p, pr, k, maxPattern); pieces != nil {
				units = append(units, pieces...)
				continue
			}
		}
		units = append(units, unit{pkg: p, weight: pr.weight + pr.compile, wall: pr.wall})
	}
	slices.SortStableFunc(units, func(a, b unit) int { return cmp.Compare(b.weight, a.weight) })

	shards := make([][]unit, n)
	loads := make([]float64, n)
	for _, u := range units {
		least := -1
		for i := range n {
			if slices.ContainsFunc(shards[i], func(v unit) bool { return v.pkg == u.pkg }) {
				continue
			}
			if least < 0 || loads[i] < loads[least] || (loads[i] == loads[least] && len(shards[i]) < len(shards[least])) {
				least = i
			}
		}
		if least < 0 {
			least = 0 // unreachable while a package has at most n pieces; dealtOnce refuses the deal
		}
		shards[least] = append(shards[least], u)
		loads[least] += u.weight
	}
	return shards
}

// dealHalf weighs a half by m and deals it over n shards, each running slots
// units at once, telling log what m does not time. EVERY SHARD IS DEALT AND
// CHECKED, whichever one the caller runs: the other runners deal the same file,
// so a package or a test lost here is lost there too.
func dealHalf(which string, half []string, m measurement, n, slots int, log io.Writer) ([][]unit, error) {
	profs, unmeasured := profiles(half, m, which)
	switch {
	case m.packages == nil:
	case unmeasured == len(half):
		fmt.Fprintf(log, "partition: the measurement times none of the %d packages in the %s half, so every "+
			"package weighs the same: go list's order\n", len(half), which)
	case unmeasured > 0:
		fmt.Fprintf(log, "partition: %d of the %d packages in the %s half are not in the measurement, and "+
			"each weighs the half's median\n", unmeasured, len(half), which)
	}
	shards := deal(half, profs, n, slots)
	if err := dealtOnce(half, shards); err != nil {
		return nil, fmt.Errorf("the %s half cannot be dealt into %d shards: %w", which, n, err)
	}
	if err := admitOnce(shards, profs); err != nil {
		return nil, fmt.Errorf("the %s half's pieces do not each run every test once: %w", which, err)
	}
	return shards, nil
}

// says is a half's shard for a log, at its index: what it weighs of the half,
// and each of its units.
func says(which string, shards [][]unit, at int) string {
	var total, load float64
	for i, s := range shards {
		for _, u := range s {
			total += u.weight
			if i == at {
				load += u.weight
			}
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "partition: shard %d/%d of the %s half: %d units, weighing %.0f of %.0f\n",
		at+1, len(shards), which, len(shards[at]), load, total)
	for _, u := range shards[at] {
		if u.flag == "" {
			fmt.Fprintf(&b, "  %s\n", u.pkg)
		} else {
			fmt.Fprintf(&b, "  %s %s %d tests\n", u.pkg, u.flag, len(u.tests))
		}
	}
	return b.String()
}

// dealtOnce reports a deal that could lose or double a package: one of the
// half in no shard, whole in two shards or beside pieces of itself, or not of
// the half at all; a split package with two pieces in one shard, a catch-all
// count other than one, or (where the deal's lists are known) a test listed
// twice or a catch-all that does not skip exactly what is listed; or an empty
// shard, which would run nothing and pass.
func dealtOnce(half []string, shards [][]unit) error {
	type seen struct {
		whole, catchAll int
		shards          map[int]bool
		listed          map[string]bool
		skipped         []string
	}
	byPkg := map[string]*seen{}
	for i, s := range shards {
		if len(s) == 0 {
			return fmt.Errorf("shard %d/%d is empty: %d packages cannot fill %d shards", i+1, len(shards), len(half), len(shards))
		}
		for _, u := range s {
			sn := byPkg[u.pkg]
			if sn == nil {
				sn = &seen{shards: map[int]bool{}, listed: map[string]bool{}}
				byPkg[u.pkg] = sn
			}
			if sn.shards[i+1] {
				return fmt.Errorf("%s is in shard %d twice", u.pkg, i+1)
			}
			sn.shards[i+1] = true
			switch u.flag {
			case "":
				sn.whole++
			case "-skip":
				sn.catchAll++
				sn.skipped = u.tests
			case "-run":
				for _, t := range u.tests {
					if sn.listed[t] {
						return fmt.Errorf("%s %s is listed for two pieces", u.pkg, t)
					}
					sn.listed[t] = true
				}
			default:
				return fmt.Errorf("%s has a unit with %q, neither -run nor -skip", u.pkg, u.flag)
			}
		}
	}
	inHalf := make(map[string]bool, len(half))
	for _, p := range half {
		inHalf[p] = true
		sn := byPkg[p]
		switch {
		case sn == nil:
			return fmt.Errorf("%s is in no shard", p)
		case sn.whole > 1:
			return fmt.Errorf("%s is whole in %d shards", p, sn.whole)
		case sn.whole == 1 && len(sn.shards) > 1:
			return fmt.Errorf("%s is whole in one shard and in pieces in others", p)
		case sn.whole == 0 && sn.catchAll != 1:
			return fmt.Errorf("%s is dealt by test with %d catch-alls, not one", p, sn.catchAll)
		case sn.whole == 0 && sn.skipped != nil && !slices.Equal(slices.Sorted(maps.Keys(sn.listed)), slices.Sorted(slices.Values(sn.skipped))):
			return fmt.Errorf("%s's catch-all skips other tests than its pieces list", p)
		}
	}
	for p := range byPkg {
		if !inHalf[p] {
			return fmt.Errorf("the shards hold %s, which is not in the half", p)
		}
	}
	return nil
}

// admitOnce proves, from the patterns as printed, that every measured test of
// a split package and a name no test has each run in exactly one of its
// pieces, the unknown one in the catch-all.
func admitOnce(shards [][]unit, profs map[string]profile) error {
	pieces := map[string][]unit{}
	for _, s := range shards {
		for _, u := range s {
			if u.flag != "" {
				pieces[u.pkg] = append(pieces[u.pkg], u)
			}
		}
	}
	for _, p := range slices.Sorted(maps.Keys(pieces)) {
		res := make([]*regexp.Regexp, len(pieces[p]))
		for i, u := range pieces[p] {
			re, err := regexp.Compile(u.pattern)
			if err != nil {
				return fmt.Errorf("%s: piece %d's pattern does not compile: %w", p, i+1, err)
			}
			res[i] = re
		}
		unknown := "TestNoMeasurementNamesThis"
		for n := 2; ; n++ {
			_, known := profs[p].tests[unknown]
			if !known && !slices.ContainsFunc(pieces[p], func(u unit) bool { return slices.Contains(u.tests, unknown) }) {
				break
			}
			unknown = "TestNoMeasurementNamesThis" + strconv.Itoa(n)
		}
		for _, name := range append(slices.Sorted(maps.Keys(profs[p].tests)), unknown) {
			var in []int
			for i, u := range pieces[p] {
				if admits(u.flag, res[i], name) {
					in = append(in, i)
				}
			}
			if len(in) != 1 {
				return fmt.Errorf("%s %s runs in %d of its %d pieces, not one", p, name, len(in), len(pieces[p]))
			}
			if name == unknown && pieces[p][in[0]].flag != "-skip" {
				return fmt.Errorf("%s: a test no measurement names runs in a listed piece, not the catch-all", p)
			}
		}
	}
	return nil
}

// printUnits writes a shard's units and the closing line; see the package doc.
func printUnits(w io.Writer, units []unit) error {
	var b strings.Builder
	for _, u := range units {
		b.WriteString(strings.Join(u.args(), "\t"))
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "# %d units\n", len(units))
	_, err := io.WriteString(w, b.String())
	return err
}

// readUnits parses what printUnits wrote, refusing a list without its closing
// line or with a count that disagrees.
func readUnits(r io.Reader, name string) ([]unit, error) {
	var units []unit
	closed := false
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for line := 1; sc.Scan(); line++ {
		text := sc.Text()
		if closed {
			return nil, fmt.Errorf("%s:%d: a line after the closing one", name, line)
		}
		if rest, ok := strings.CutPrefix(text, "# "); ok {
			n, err := strconv.Atoi(strings.TrimSuffix(rest, " units"))
			if err != nil || !strings.HasSuffix(rest, " units") || n != len(units) {
				return nil, fmt.Errorf("%s:%d: %q does not close a list of %d units", name, line, text, len(units))
			}
			closed = true
			continue
		}
		f := strings.Split(text, "\t")
		switch {
		case len(f) == 1 && f[0] != "":
			units = append(units, unit{pkg: f[0]})
		case len(f) == 3 && (f[0] == "-run" || f[0] == "-skip") && f[1] != "" && f[2] != "":
			units = append(units, unit{pkg: f[2], flag: f[0], pattern: f[1]})
		default:
			return nil, fmt.Errorf("%s:%d: %q is neither a package nor -run or -skip, a pattern and a package", name, line, text)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	if !closed {
		return nil, fmt.Errorf("%s ends without its closing `# N units` line: the partition that wrote it stopped early", name)
	}
	return units, nil
}

// timed is one shard's timing of a package: its line and its tests' lines.
type timed struct {
	w     weight
	tests map[string]float64
}

// join is a package's sample from the pieces of it its shards timed, joined
// as the one binary it was split from: its tests as timed, its wall their sum
// plus the pieces' mean setup, its CPU theirs less every setup but one. One
// piece is the package whole, as timed.
func join(pieces []timed) (weight, map[string]float64) {
	if len(pieces) == 1 {
		return pieces[0].w, pieces[0].tests
	}
	var tests, setup, cpu, setupCPU float64
	all := map[string]float64{}
	for _, pt := range pieces {
		ran := min(sumOf(pt.tests), pt.w.wall)
		frac := 0.0
		if pt.w.wall > 0 {
			frac = (pt.w.wall - ran) / pt.w.wall
		}
		tests += ran
		setup += pt.w.wall - ran
		cpu += pt.w.cpu * (1 - frac)
		setupCPU += pt.w.cpu * frac
		maps.Copy(all, pt.tests)
	}
	k := float64(len(pieces))
	return weight{wall: tests + setup/k, cpu: cpu + setupCPU/k}, all
}

// sampleShare is how much of the measurement one run's sample of a package
// makes. A half: a package's CPU moved by a fifth to a quarter between two of
// main's runs, and a runner's speed moves a whole shard by an eighth, so one
// sample alone dealt shards meant to be equal 0.74-1.21 of their share (runs
// 48102425658 and 48151529869); averaged, a run moves the measurement half as
// far, and a package whose tests change is within an eighth of its new length
// three runs on.
const sampleShare = 0.5

// blend is prev moved sampleShare of the way to sample.
func blend(prev, sample float64) float64 { return prev + sampleShare*(sample-prev) }

func blendWeight(prev, sample weight) weight {
	return weight{wall: blend(prev.wall, sample.wall), cpu: blend(prev.cpu, sample.cpu)}
}

// halfNames are the halves a plan deals.
var halfNames = []string{"parallel", "solo"}

// gatesPart is the suite's third part, which one job runs whole: no plan deals
// it, and no measurement holds its packages.
const gatesPart = "gates"

// dealt is what a plan directory holds: each half's packages (HALF.txt), each
// of its shards' units (HALF-I.units) and the measurement they were dealt
// from (test-weights.tsv).
type dealt struct {
	halves   map[string][]string
	shards   map[string][][]unit
	measured measurement
}

// readPlan reads a plan directory as [planTo] writes it.
func readPlan(dir string) (dealt, error) {
	d := dealt{halves: map[string][]string{}, shards: map[string][][]unit{}}
	for _, half := range halfNames {
		listed, err := os.ReadFile(filepath.Join(dir, half+".txt"))
		if err != nil {
			return dealt{}, err
		}
		d.halves[half] = strings.Fields(string(listed))
		for i := 1; ; i++ {
			path := filepath.Join(dir, fmt.Sprintf("%s-%d.units", half, i))
			f, err := os.Open(path)
			if os.IsNotExist(err) {
				break
			}
			if err != nil {
				return dealt{}, err
			}
			units, err := readUnits(f, path)
			_ = f.Close() // read-only
			if err != nil {
				return dealt{}, err
			}
			d.shards[half] = append(d.shards[half], units)
		}
	}
	path := filepath.Join(dir, "test-weights.tsv")
	f, err := os.Open(path)
	if err != nil {
		return dealt{}, err
	}
	defer func() { _ = f.Close() }() // read-only
	if d.measured, err = readWeights(f, path); err != nil {
		return dealt{}, err
	}
	return d, nil
}

// planTo sizes every suite by the measurement at weightsPath (none where it is
// empty) and the packages' test files, deals each half over its shards and
// writes dir as [readPlan] reads it. slots is how many units a shard of the parallel half runs at once; one of
// the solo half runs one. It answers each suite's shards, and tells log how each
// was sized and what every shard runs.
func planTo(dir, weightsPath string, halves, files map[string][]string, slots int, log io.Writer) (map[string]int, error) {
	m, err := loadWeights(weightsPath, files, log)
	if err != nil {
		return nil, err
	}
	counts, why := size(halves, m)
	fmt.Fprint(log, why)
	for _, half := range halfNames {
		at := 1
		if half == "parallel" {
			at = slots
		}
		shards, err := dealHalf(half, halves[half], m, counts[half], at, log)
		if err != nil {
			return nil, err
		}
		listed := strings.Join(slices.Sorted(slices.Values(halves[half])), "\n") + "\n"
		if err := os.WriteFile(filepath.Join(dir, half+".txt"), []byte(listed), 0o600); err != nil {
			return nil, err
		}
		for i, units := range shards {
			fmt.Fprint(log, says(half, shards, i))
			var b bytes.Buffer
			if err := printUnits(&b, units); err != nil {
				return nil, err
			}
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%d.units", half, i+1)), b.Bytes(), 0o600); err != nil {
				return nil, err
			}
		}
	}
	var weights []byte
	if weightsPath != "" {
		read, err := os.ReadFile(weightsPath)
		if err != nil {
			return nil, err
		}
		weights = read
	}
	return counts, os.WriteFile(filepath.Join(dir, "test-weights.tsv"), weights, 0o600)
}

// leg is the timings one shard handed on: which sharded run, which of its
// shards and of how many, by its directory's name, and what it timed.
type leg struct {
	run       string
	index, of int
	path      string
	m         measurement
}

// legDir is a shard's timings directory, named as ci.yml names its artifact:
// test-timings-RUN-I-of-N, so a run whose last shard handed nothing on is
// told from a run of fewer shards.
var legDir = regexp.MustCompile(`^test-timings-([a-z][a-z0-9]*)-([1-9][0-9]*)-of-([1-9][0-9]*)$`)

// readLegs reads the test-timings.tsv in each [legDir] under dir, ordered by
// run, then shard. A shard's file names no run of its own: its directory does.
func readLegs(dir string) ([]leg, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var legs []leg
	for _, e := range entries {
		match := legDir.FindStringSubmatch(e.Name())
		if match == nil || !e.IsDir() {
			return nil, fmt.Errorf("%s holds %s, which is no shard's timings directory (test-timings-RUN-I-of-N)", dir, e.Name())
		}
		index, err := strconv.Atoi(match[2])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		of, err := strconv.Atoi(match[3])
		if err != nil || index > of {
			return nil, fmt.Errorf("%s names shard %s of %s", e.Name(), match[2], match[3])
		}
		path := filepath.Join(dir, e.Name(), "test-timings.tsv")
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		m, err := readWeights(f, path)
		_ = f.Close() // read-only
		if err != nil {
			return nil, err
		}
		for _, run := range slices.Sorted(maps.Keys(m.runs)) {
			if run != "" {
				return nil, fmt.Errorf("%s names the run %q: a shard's timings name none, its directory does", path, run)
			}
		}
		legs = append(legs, leg{run: match[1], index: index, of: of, path: path, m: m})
	}
	slices.SortFunc(legs, func(a, b leg) int { return cmp.Or(strings.Compare(a.run, b.run), cmp.Compare(a.index, b.index)) })
	return legs, nil
}

// runsOf groups legs by run, each run's legs in shard order, and refuses legs
// of one run that disagree on its shard count, or a half's legs that do not
// count the plan's shards: either is a leg of another run.
func runsOf(legs []leg, d dealt) (map[string][]leg, error) {
	runs := map[string][]leg{}
	for _, l := range legs {
		if prev := runs[l.run]; len(prev) > 0 && prev[0].of != l.of {
			return nil, fmt.Errorf("%s is shard %d of %d and %s of %d: two runs' timings", prev[0].path, prev[0].index, prev[0].of, l.path, l.of)
		}
		if slices.Contains(halfNames, l.run) {
			if dealt := len(d.shards[l.run]); l.of != dealt {
				return nil, fmt.Errorf("%s times shard %d of %d of the %s half, which the plan dealt into %d", l.path, l.index, l.of, l.run, dealt)
			}
		} else if len(l.m.packages) > 0 {
			return nil, fmt.Errorf("%s times packages, and %s is no half of the suite", l.path, l.run)
		}
		runs[l.run] = append(runs[l.run], l)
	}
	return runs, nil
}

// measured is what [measure] did: how many packages this run sampled, how
// many it carried forward as the plan had them, and the runs it timed whole.
type measured struct {
	sampled, carried int
	runs             []string
}

// measure carries the measurement a run was dealt from forward with what its
// shards timed; see the package doc.
func measure(d dealt, legs []leg) (measurement, measured, error) {
	byRun, err := runsOf(legs, d)
	if err != nil {
		return measurement{}, measured{}, err
	}
	dealtTo := map[string]int{}
	for _, half := range halfNames {
		for _, s := range d.shards[half] {
			for _, u := range s {
				dealtTo[u.pkg]++
			}
		}
	}
	pieces := map[string][]timed{}
	from := map[string]string{}
	totals := map[string]weight{}
	for _, run := range slices.Sorted(maps.Keys(byRun)) {
		rl := byRun[run]
		whole := len(rl) == rl[0].of
		var total weight
		for _, l := range rl {
			if slices.Contains(halfNames, run) {
				mine := map[string]bool{}
				for _, u := range d.shards[run][l.index-1] {
					mine[u.pkg] = true
					_, ran := l.m.packages[u.pkg]
					whole = whole && ran
				}
				for _, p := range slices.Sorted(maps.Keys(l.m.packages)) {
					if !mine[p] {
						return measurement{}, measured{}, fmt.Errorf("%s times %s, which the plan did not deal its shard", l.path, p)
					}
					for _, t := range slices.Sorted(maps.Keys(l.m.tests[p])) {
						key := p + "\x00" + t
						if other, dup := from[key]; dup {
							return measurement{}, measured{}, fmt.Errorf("%s %s is timed by both %s and %s: two shards ran it", p, t, other, l.path)
						}
						from[key] = l.path
					}
					pieces[p] = append(pieces[p], timed{w: l.m.packages[p], tests: l.m.tests[p]})
				}
			}
			own, ok := l.m.runs[""]
			whole = whole && ok
			total = weight{wall: total.wall + own.wall, cpu: total.cpu + own.cpu}
		}
		if whole {
			totals[run] = total
		}
	}

	prev := d.measured
	next := measurement{packages: map[string]weight{}, tests: map[string]map[string]float64{}, runs: map[string]weight{}}
	var did measured
	for _, half := range halfNames {
		for _, p := range d.halves[half] {
			old, had := prev.packages[p]
			if n := len(pieces[p]); n == 0 || n != dealtTo[p] {
				if had {
					next.packages[p] = old
					if len(prev.tests[p]) > 0 {
						next.tests[p] = maps.Clone(prev.tests[p])
					}
					did.carried++
				}
				continue
			}
			w, tests := join(pieces[p])
			if had {
				w = blendWeight(old, w)
			}
			next.packages[p] = w
			for t, s := range tests {
				if o, ok := prev.tests[p][t]; ok {
					s = blend(o, s)
				}
				if next.tests[p] == nil {
					next.tests[p] = map[string]float64{}
				}
				next.tests[p][t] = s
			}
			did.sampled++
		}
	}
	for run, w := range prev.runs {
		if run != "" {
			next.runs[run] = w
		}
	}
	for _, run := range slices.Sorted(maps.Keys(totals)) {
		if old, ok := prev.runs[run]; ok {
			next.runs[run] = blendWeight(old, totals[run])
		} else {
			next.runs[run] = totals[run]
		}
		did.runs = append(did.runs, run)
	}
	return next, did, nil
}

// writeMeasurement prints m as [readWeights] reads it: each package by import
// path with its tests under it in name order, then each run by name.
func writeMeasurement(w io.Writer, m measurement) error {
	var b strings.Builder
	secs := func(s float64) string { return strconv.FormatFloat(s, 'f', 3, 64) }
	for _, p := range slices.Sorted(maps.Keys(m.packages)) {
		fmt.Fprintf(&b, "%s\t%s\t%s\n", p, secs(m.packages[p].wall), secs(m.packages[p].cpu))
		for _, t := range slices.Sorted(maps.Keys(m.tests[p])) {
			fmt.Fprintf(&b, "%s\t%s\t%s\n", p, t, secs(m.tests[p][t]))
		}
	}
	for _, run := range slices.Sorted(maps.Keys(m.runs)) {
		fmt.Fprintf(&b, "-%s\t%s\t%s\n", run, secs(m.runs[run].wall), secs(m.runs[run].cpu))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// suiteNames are the sharded suites [size] counts shards for: the two halves
// and the dashboard's unit suite, which times only its run line.
var suiteNames = []string{"parallel", "solo", "dashboard"}

// maxShards bounds a suite's shards, because every run shares the runners: at
// 36 a pull request's is about 75 jobs, and two run at once before any job
// waits. On 2026-12-24 GitHub ran 146 jobs of this repository at once with none
// of 1,287 waiting over eleven seconds, and later that day 164 to 181 with
// waits of up to 254 seconds. The parallel half has grown past it: it would ask
// for 39 at its longest floor (2027-01-02).
const maxShards = 36

// minShardSeconds is the shortest a shard is sized to run its tests: a shard
// spends one and a half to two minutes on its runner, caches and tools before
// its first test, and up to four where it compiles what a change to a widely
// imported package reaches (measured with every cache hit, 2026-12-24). At five
// minutes of tests that is under half its runner; shorter shards mostly set up.
const minShardSeconds = 300.0

// size counts each suite's shards from the measurement; see the package doc.
// It answers the counts and, for stderr, how each was reached.
func size(halves map[string][]string, m measurement) (map[string]int, string) {
	length := minShardSeconds
	loads := map[string]float64{}
	var why strings.Builder
	timed := map[string]bool{}
	for _, half := range halfNames {
		profs, unmeasured := profiles(halves[half], m, half)
		timed[half] = unmeasured < len(halves[half])
		for _, p := range halves[half] {
			pr := profs[p]
			loads[half] += pr.weight
			floor := pr.wall
			if len(pr.tests) > 0 {
				floor = pr.setup + slices.Max(slices.Collect(maps.Values(pr.tests)))
			}
			length = max(length, floor)
		}
	}
	counts := map[string]int{}
	shardsOf := func(suite string, work float64, bound int) {
		n := maxShards
		if work > 0 {
			n = int(math.Ceil(work / length))
			fmt.Fprintf(&why, "partition size: %s: %.0f s of work over shards of %.0f s: %d\n", suite, work, length, n)
		} else {
			fmt.Fprintf(&why, "partition size: %s: the measurement does not time it: %d, the most\n", suite, n)
		}
		counts[suite] = min(max(n, 1), maxShards, bound)
	}
	busy := 0.0
	if run := m.runs["parallel"]; run.wall > 0 {
		busy = run.cpu / run.wall
	}
	work := 0.0
	if timed["parallel"] && busy > 0 {
		work = loads["parallel"] / busy
	}
	shardsOf("parallel", work, len(halves["parallel"]))
	work = 0
	if timed["solo"] {
		work = loads["solo"]
	}
	shardsOf("solo", work, len(halves["solo"]))
	shardsOf("dashboard", m.runs["dashboard"].wall, maxShards)
	return counts, why.String()
}

// verify holds what each shard timed against the units it was dealt, and
// answers a summary naming the tests the weights did not; see the package doc.
func verify(half []string, shards [][]unit, measured measurement, ran []measurement) (string, error) {
	if len(ran) != len(shards) {
		return "", fmt.Errorf("the plan dealt %d shards and %d timed what they ran", len(shards), len(ran))
	}
	if err := dealtOnce(half, shards); err != nil {
		return "", fmt.Errorf("the plan's units: %w", err)
	}
	where := map[string]int{}
	var tests, pieces int
	var unknown []string
	for i, s := range shards {
		got := ran[i]
		dealt := map[string]unit{}
		for _, u := range s {
			dealt[u.pkg] = u
			if u.flag != "" {
				pieces++
			}
		}
		for _, p := range slices.Sorted(maps.Keys(got.packages)) {
			if _, ok := dealt[p]; !ok {
				return "", fmt.Errorf("shard %d ran %s, which the plan did not deal it", i+1, p)
			}
		}
		for _, u := range s {
			if _, ok := got.packages[u.pkg]; !ok {
				return "", fmt.Errorf("shard %d was dealt %s (%s) and timed nothing of it", i+1, u.pkg, cmp.Or(u.flag, "whole"))
			}
			var re *regexp.Regexp
			if u.flag != "" {
				var err error
				if re, err = regexp.Compile(u.pattern); err != nil {
					return "", fmt.Errorf("shard %d: %s's pattern does not compile: %w", i+1, u.pkg, err)
				}
			}
			for _, t := range slices.Sorted(maps.Keys(got.tests[u.pkg])) {
				if !admits(u.flag, re, t) {
					return "", fmt.Errorf("shard %d ran %s %s, which its %s does not admit", i+1, u.pkg, t, u.flag)
				}
				key := u.pkg + "\x00" + t
				if other, dup := where[key]; dup {
					return "", fmt.Errorf("%s %s ran in shards %d and %d", u.pkg, t, other, i+1)
				}
				where[key] = i + 1
				tests++
				if _, known := measured.tests[u.pkg][t]; !known {
					unknown = append(unknown, fmt.Sprintf("  %s %s (shard %d, %s)", u.pkg, t, i+1, cmp.Or(u.flag, "whole")))
				}
			}
		}
	}
	slices.Sort(unknown)
	summary := fmt.Sprintf("%d packages ran, %d of them in %d pieces dealt by test, across %d shards: "+
		"%d top-level tests, each in exactly one shard\n", len(half), countSplit(shards), pieces, len(shards), tests)
	if len(unknown) > 0 {
		summary += fmt.Sprintf("%d of them ran once though the weights did not name them:\n%s\n", len(unknown), strings.Join(unknown, "\n"))
	}
	return summary, nil
}

// countSplit is how many packages a deal split into pieces.
func countSplit(shards [][]unit) int {
	split := map[string]bool{}
	for _, s := range shards {
		for _, u := range s {
			if u.flag != "" {
				split[u.pkg] = true
			}
		}
	}
	return len(split)
}

// list runs `go list -json` over the module and decodes the stream.
//
// NEVER with -e. That flag turns a broken package into a record with an Error
// field and exit 0, which is precisely the shape that would let this command
// hand the Makefile a short list and call it the suite.
func list(ctx context.Context) ([]pkg, error) {
	// CommandContext, and the context is Background at the call site: this is
	// a short-lived command with no caller to cancel it, and a timeout here
	// would be a worse bug than the hang it guards against — `go list` on a
	// cold module cache downloads the module graph, and a budget sized for a
	// warm CI checkout would fail a fresh clone for no reason.
	cmd := exec.CommandContext(ctx, goCommand(), "list",
		"-json=ImportPath,TestImports,XTestImports,Dir,TestGoFiles,XTestGoFiles", "./...")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list ./...: %w (the partition is unknown, so no tests were run)", err)
	}

	var pkgs []pkg
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p pkg
		switch err := dec.Decode(&p); {
		case err == io.EOF:
			return pkgs, nil
		case err != nil:
			return nil, fmt.Errorf("decode go list output: %w", err)
		}
		pkgs = append(pkgs, p)
	}
}

// listParts lists the module and partitions it, refusing a partition that would
// report a pass over nothing.
func listParts(ctx context.Context) (parts, error) {
	pkgs, err := list(ctx)
	if err != nil {
		return parts{}, err
	}
	out, err := partition(pkgs)
	if err != nil {
		return parts{}, err
	}
	// With list's refusal of a failed `go list` above them, each of these
	// covers a way a partition reports a pass over nothing.
	switch {
	case len(out.parallel) == 0:
		return parts{}, errors.New("the parallel partition is empty: go list returned no ordinary packages")
	case len(out.solo) == 0:
		return parts{}, fmt.Errorf("the solo partition is empty: no package imports %s", marker)
	case len(out.gates) == 0:
		return parts{}, fmt.Errorf("the gates' partition is empty: no package imports %s", gateMarker)
	case len(out.parallel)+len(out.solo)+len(out.gates) != len(pkgs):
		// Unreachable while partition appends each package exactly once, and
		// asserted anyway: no part's caller can notice a package that fell out
		// of all three.
		return parts{}, fmt.Errorf("partition lost a package: %d + %d + %d != %d listed",
			len(out.parallel), len(out.solo), len(out.gates), len(pkgs))
	}
	return out, nil
}

// loadWeights reads the -weights file, over the tests as files declare them now
// ([measurement.current]), or answers an empty measurement when none was named.
func loadWeights(path string, files map[string][]string, log io.Writer) (measurement, error) {
	if path == "" {
		return measurement{}, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return measurement{}, fmt.Errorf("-weights: %w (it is the TEST_WEIGHTS make variable; leave it empty to run without one)", err)
	}
	defer func() { _ = f.Close() }() // read-only: nothing a close could lose
	m, err := readWeights(f, path)
	if err != nil {
		return measurement{}, err
	}
	return m.current(files, log)
}

// runCheck is `partition check FILE`: the strict reader's verdict on a
// measurement, which ci.yml's plan job asks before dealing from one.
func runCheck(path string) int {
	f, err := os.Open(path)
	if err == nil {
		_, err = readWeights(f, path)
		_ = f.Close() // read-only
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "partition check: %v\n", err)
		return 1
	}
	return 0
}

// runMeasure is `partition measure PLAN TIMINGS`.
func runMeasure(plan, dir string) int {
	if err := measureTo(os.Stdout, os.Stderr, plan, dir); err != nil {
		fmt.Fprintf(os.Stderr, "partition measure: %v\n", err)
		return 1
	}
	return 0
}

// measureTo writes the next measurement to out, and what it sampled to log.
func measureTo(out, log io.Writer, plan, dir string) error {
	d, err := readPlan(plan)
	if err != nil {
		return err
	}
	legs, err := readLegs(dir)
	if err != nil {
		return err
	}
	next, did, err := measure(d, legs)
	if err != nil {
		return err
	}
	var b bytes.Buffer
	if err = writeMeasurement(&b, next); err != nil {
		return err
	}
	// The reader is the contract: never hand on a file it refuses.
	if _, err = readWeights(bytes.NewReader(b.Bytes()), "the measurement"); err != nil {
		return err
	}
	fmt.Fprintf(log, "partition measure: %d packages sampled, %d carried as the plan had them; runs timed whole: %s\n",
		did.sampled, did.carried, cmp.Or(strings.Join(did.runs, ", "), "none"))
	_, err = out.Write(b.Bytes())
	return err
}

// verifyPlan reads a plan directory and the half's shards' timings from the
// timings directory, and holds them to each other with [verify].
func verifyPlan(plan, half, dir string) (string, error) {
	d, err := readPlan(plan)
	if err != nil {
		return "", err
	}
	legs, err := readLegs(dir)
	if err != nil {
		return "", err
	}
	byRun, err := runsOf(legs, d)
	if err != nil {
		return "", err
	}
	ran := make([]measurement, 0, len(byRun[half]))
	for i, l := range byRun[half] {
		if l.index != i+1 {
			return "", fmt.Errorf("shard %d of the %s half handed on no timings", i+1, half)
		}
		ran = append(ran, l.m)
	}
	return verify(d.halves[half], d.shards[half], d.measured, ran)
}

func main() {
	fs := flag.NewFlagSet("partition", flag.ContinueOnError)
	weightsPath := fs.String("weights", "", "measured `file` of importpath<TAB>seconds: deal and order by it")
	shardFlag := fs.String("shard", "", "print shard `I/N` of the half, dealt by weight across N runners")
	slots := fs.Int("p", 1, "the units a shard runs at `at once` (the Makefile's PARALLEL_HALF_PACKAGES; 1 for the solo half)")
	asUnits := fs.Bool("units", false, "print the shard's units, each one go test's trailing arguments, then `# N units`")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "usage: %s [-weights FILE] [-shard I/N] [-p N] [-units] parallel|solo\n", os.Args[0])
		fmt.Fprintf(fs.Output(), "       %s [-p N] [-units] gates\n", os.Args[0])
		fmt.Fprintf(fs.Output(), "       %s [-weights FILE] [-p N] plan PLAN\n", os.Args[0])
		fmt.Fprintf(fs.Output(), "       %s check FILE\n", os.Args[0])
		fmt.Fprintf(fs.Output(), "       %s measure PLAN TIMINGS\n", os.Args[0])
		fmt.Fprintf(fs.Output(), "       %s verify PLAN parallel|solo TIMINGS\n", os.Args[0])
		fs.PrintDefaults()
	}
	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	switch fs.Arg(0) {
	case "check":
		if fs.NArg() != 2 || fs.NFlag() > 0 {
			fs.Usage()
			os.Exit(2)
		}
		os.Exit(runCheck(fs.Arg(1)))
	case "measure":
		if fs.NArg() != 3 || fs.NFlag() > 0 {
			fs.Usage()
			os.Exit(2)
		}
		os.Exit(runMeasure(fs.Arg(1), fs.Arg(2)))
	case "verify":
		if fs.NArg() != 4 || fs.NFlag() > 0 || !slices.Contains(halfNames, fs.Arg(2)) {
			fs.Usage()
			os.Exit(2)
		}
		summary, err := verifyPlan(fs.Arg(1), fs.Arg(2), fs.Arg(3))
		if err != nil {
			fmt.Fprintf(os.Stderr, "partition verify: the %s half: %v\n", fs.Arg(2), err)
			os.Exit(1)
		}
		fmt.Printf("the %s half: %s", fs.Arg(2), summary)
		os.Exit(0)
	}
	which, args := fs.Arg(0), 1
	planning, gating := which == "plan", which == gatesPart
	if planning {
		args = 2
	}
	if fs.NArg() != args || (!planning && !gating && !slices.Contains(halfNames, which)) || *slots < 1 ||
		(planning && (*shardFlag != "" || *asUnits)) || (gating && (*shardFlag != "" || *weightsPath != "")) {
		fs.Usage()
		os.Exit(2)
	}
	want, err := parseShard(*shardFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	suite, err := listParts(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	halves := map[string][]string{"parallel": suite.parallel, "solo": suite.solo, gatesPart: suite.gates}
	if planning {
		var counts map[string]int
		if counts, err = planTo(fs.Arg(1), *weightsPath, halves, suite.files, *slots, os.Stderr); err != nil {
			fmt.Fprintf(os.Stderr, "partition plan: %v\n", err)
			os.Exit(1)
		}
		for _, suite := range suiteNames {
			fmt.Printf("%s %d\n", suite, counts[suite])
		}
		return
	}

	measured, err := loadWeights(*weightsPath, suite.files, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	shards, err := dealHalf(which, halves[which], measured, want.count, *slots, os.Stderr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "partition: %v\n", err)
		os.Exit(1)
	}
	mine := shards[want.index-1]
	if want.count > 1 {
		fmt.Fprint(os.Stderr, says(which, shards, want.index-1))
	}
	if *asUnits {
		if err := printUnits(os.Stdout, mine); err != nil {
			fmt.Fprintf(os.Stderr, "partition: write: %v\n", err)
			os.Exit(1)
		}
		return
	}
	for _, u := range mine {
		fmt.Println(u.pkg)
	}
}
