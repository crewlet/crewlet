// Command partition deals the two halves of the test suite into shards, so
// that `make test` and `make test-solo` (and the CI jobs that run each of
// them) run exactly the packages, and the tests of each, they own.
//
//	go run ./internal/solo/partition parallel   # everything that shares a runner
//	go run ./internal/solo/partition solo       # everything that needs one to itself
//	go run ./internal/solo/partition -weights test-weights.tsv parallel
//	go run ./internal/solo/partition -weights test-weights.tsv -shard 2/4 -p 4 parallel
//	go run ./internal/solo/partition -weights test-weights.tsv -shard 2/4 -p 4 -units parallel
//	go run ./internal/solo/partition merge shard-1.tsv shard-2.tsv > test-weights.tsv
//	go run ./internal/solo/partition verify PLAN parallel shard-1.tsv shard-2.tsv
//
// The rule is one line: a package is solo iff its tests import
// [github.com/crewlet/crewlet/internal/solo], whose doc says why that is the
// mechanism and what every obvious alternative cost when it was measured. This
// command reads DECLARATIONS and nothing else — whether the declarations are
// COMPLETE is internal/solo's own roster guard, which fails the build when a
// package that stands up a multi-member broker has not declared one.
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
// of its binary's wall time), and it changes which shard a package or a test
// runs in and when, and nothing else.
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
// disagree about a package: ci.yml restores the measurement once, in the job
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
// # Units: what a shard runs
//
// `-units` prints a shard's units, one per line, each the trailing arguments
// of one `go test`, TAB-separated (`PACKAGE`, `-run PATTERN PACKAGE` or
// `-skip PATTERN PACKAGE`), then `# N units`. internal/skipgate reads them from
// a pipe, whose status make's /bin/sh discards, so the closing line is how it
// tells a whole list from one a failed partition cut short. Without -units the
// shard's packages are printed, one per line, for the Makefile's prebuild.
//
// # Merge: one weights file from N runners
//
// `merge FILE...` joins the -timings files a sharded run's runners wrote into
// one weights file, each read by the strict reader -weights uses. A test two
// files name is refused, because two runners ran it. A package several files
// name is a package dealt by test, joined as the one binary it was split from:
// its tests' lines as read, its wall their sum plus the pieces' mean setup, its
// CPU theirs less every setup but one. Lines are written sorted by import path
// with each package's tests under it, as internal/skipgate writes them.
//
// # Verify: what the shards ran is what the plan dealt
//
// `verify PLAN HALF TIMINGS...` holds a sharded run against its plan. PLAN is
// the directory ci.yml's plan job writes: the half's packages (HALF.txt), each
// shard's units (HALF-I.units) and the weights they were dealt from
// (test-weights.tsv); TIMINGS is each shard's -timings file, in shard order.
// Every unit's package ran in its shard and nothing else did, every test a
// piece ran is one its pattern admits, and no test ran in two shards. It names
// each test the weights did not, which ran once, in its package's catch-all.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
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

// marker is the package whose import declares "this one runs alone".
const marker = "github.com/crewlet/crewlet/internal/solo"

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
type pkg struct {
	ImportPath   string
	TestImports  []string
	XTestImports []string
}

// declaresSolo reports whether p's tests import the marker.
func declaresSolo(p pkg) bool {
	return slices.Contains(p.TestImports, marker) || slices.Contains(p.XTestImports, marker)
}

// partition splits listed packages into the two sets, preserving go list's
// order so the printed lists are stable between runs.
//
// Pure over values, in the tradition of internal/textindex and internal/search:
// the arithmetic of a partition is exactly the part worth testing, and a rule
// that can only be exercised by shelling out to the toolchain is a rule nobody
// re-reads.
func partition(pkgs []pkg) (parallel, solo []string) {
	for _, p := range pkgs {
		if declaresSolo(p) {
			solo = append(solo, p.ImportPath)
			continue
		}
		parallel = append(parallel, p.ImportPath)
	}
	return parallel, solo
}

// measurement is one weights file: each package's wall time and CPU, and the
// seconds of each top-level test under it.
type measurement struct {
	packages map[string]weight
	tests    map[string]map[string]float64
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
// times. A subtest's name carries a slash, and a name with a space is not one
// cmd/go prints.
func topLevelTest(name string) bool {
	if strings.ContainsAny(name, " /") {
		return false
	}
	for _, kind := range []string{"Test", "Fuzz", "Example"} {
		if strings.HasPrefix(name, kind) {
			return true
		}
	}
	return false
}

// readWeights parses a weights file: one `importpath<TAB>seconds<TAB>cpu` line
// per package (wall time, share of the run's CPU; finite, non-negative) and one
// `importpath<TAB>Test<TAB>seconds` line per top-level test under it.
//
// STRICT: the only producer is internal/skipgate's -timings, so any other line
// is an upstream bug. Blank lines are skipped; a malformed line (a subtest is
// never written, see [topLevelTest]), a package or test named twice (two runs
// spliced together), or a test whose package has no line is refused naming it.
// The rule may change freely: ci.yml keys the kept measurement on a hash of this
// package's and skipgate's source, so a tighter rule never meets a file it saved.
//
// Pure over a reader so the refusals can be stated directly.
func readWeights(r io.Reader, name string) (measurement, error) {
	m := measurement{packages: map[string]weight{}, tests: map[string]map[string]float64{}}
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
// half's kind, its wall, the setup each of its pieces runs again, and each
// measured top-level test's seconds, scaled so they sum to at most the wall.
type profile struct {
	weight, wall, setup float64
	tests               map[string]float64
}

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
// more than share or runs longer than span, at most n and one per measured
// test. A package with no measured tests is never split.
func piecesOf(pr profile, share, span float64, n int) int {
	if len(pr.tests) == 0 {
		return 1
	}
	k := 1
	if share > 0 {
		k = max(k, int(math.Ceil(pr.weight/share-1e-9)))
	}
	if span > 0 {
		k = max(k, int(math.Ceil(pr.wall/span-1e-9)))
	}
	return min(k, n, len(pr.tests))
}

// split deals a package's measured tests into k pieces, longest first, each to
// the piece carrying the least (ties to fewer tests, then the lower piece).
// The piece with the most tests is the catch-all, so the fewest are listed;
// while the listed names outgrow limit bytes ([maxPattern]), the lightest go
// back to it. It answers nil when no piece is left to list: the package runs
// whole.
func split(p string, pr profile, k, limit int) []unit {
	names := slices.Sorted(maps.Keys(pr.tests))
	slices.SortStableFunc(names, func(a, b string) int { return cmp.Compare(pr.tests[b], pr.tests[a]) })
	bins := make([][]string, k)
	loads := make([]float64, k)
	for _, t := range names {
		least := 0
		for i := 1; i < k; i++ {
			if loads[i] < loads[least] || (loads[i] == loads[least] && len(bins[i]) < len(bins[least])) {
				least = i
			}
		}
		bins[least] = append(bins[least], t)
		loads[least] += pr.tests[t]
	}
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
	piece := func(flag string, own, list []string) unit {
		var secs float64
		for _, t := range own {
			secs += pr.tests[t]
		}
		frac := (pr.setup + secs) / pr.wall
		slices.Sort(list)
		return unit{pkg: p, flag: flag, pattern: anchored(list), tests: list,
			weight: pr.weight * frac, wall: pr.wall * frac}
	}
	var units []unit
	for i, bin := range bins {
		if i != catch && len(bin) > 0 {
			units = append(units, piece("-run", bin, slices.Clone(bin)))
		}
	}
	return append(units, piece("-skip", bins[catch], slices.Sorted(maps.Keys(listed))))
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
	var total, walls float64
	for _, p := range half {
		total += profs[p].weight
		walls += profs[p].wall
	}
	share := total / float64(n)
	span := walls / float64(n*max(slots, 1))
	weights := make(map[string]float64, len(half))
	for _, p := range half {
		weights[p] = profs[p].weight
	}
	var units []unit
	for _, p := range order(half, weights) {
		pr := profs[p]
		if k := piecesOf(pr, share, span, n); k > 1 {
			if pieces := split(p, pr, k, maxPattern); pieces != nil {
				units = append(units, pieces...)
				continue
			}
		}
		units = append(units, unit{pkg: p, weight: pr.weight, wall: pr.wall})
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
	for _, s := range shards {
		slices.SortStableFunc(s, func(a, b unit) int { return cmp.Compare(b.wall, a.wall) })
	}
	return shards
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

// timings is one -timings file, by the name its errors cite.
type timings struct {
	name string
	data []byte
}

// merge joins -timings files into one weights file; see the package doc.
func merge(inputs []timings) ([]byte, error) {
	type part struct {
		w     weight
		tests float64
		line  string
	}
	parts := map[string][]part{}
	testLines := map[string][]string{}
	from := map[string]string{}
	for _, in := range inputs {
		m, err := readWeights(bytes.NewReader(in.data), in.name)
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(string(in.data)) {
			line = strings.TrimSuffix(line, "\n")
			if line == "" {
				continue
			}
			f := strings.Split(line, "\t")
			if !topLevelTest(f[1]) {
				parts[f[0]] = append(parts[f[0]], part{w: m.packages[f[0]], tests: sumOf(m.tests[f[0]]), line: line})
				continue
			}
			key := f[0] + "\x00" + f[1]
			if other, dup := from[key]; dup {
				return nil, fmt.Errorf("%s %s is timed by both %s and %s: two runners ran it", f[0], f[1], other, in.name)
			}
			from[key] = in.name
			testLines[f[0]] = append(testLines[f[0]], line)
		}
	}
	var out bytes.Buffer
	for _, p := range slices.Sorted(maps.Keys(parts)) {
		if ps := parts[p]; len(ps) == 1 {
			out.WriteString(ps[0].line)
		} else {
			var tests, setup, cpu, setupCPU float64
			for _, pt := range ps {
				ran := min(pt.tests, pt.w.wall)
				frac := 0.0
				if pt.w.wall > 0 {
					frac = (pt.w.wall - ran) / pt.w.wall
				}
				tests += ran
				setup += pt.w.wall - ran
				cpu += pt.w.cpu * (1 - frac)
				setupCPU += pt.w.cpu * frac
			}
			k := float64(len(ps))
			fmt.Fprintf(&out, "%s\t%s\t%s", p, strconv.FormatFloat(tests+setup/k, 'f', 3, 64),
				strconv.FormatFloat(cpu+setupCPU/k, 'f', 3, 64))
		}
		out.WriteByte('\n')
		lines := testLines[p]
		slices.SortFunc(lines, func(a, b string) int { return strings.Compare(strings.Split(a, "\t")[1], strings.Split(b, "\t")[1]) })
		for _, line := range lines {
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}
	return out.Bytes(), nil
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
		"-json=ImportPath,TestImports,XTestImports", "./...")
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

// loadWeights reads the -weights file, or answers an empty measurement when
// none was named.
func loadWeights(path string) (measurement, error) {
	if path == "" {
		return measurement{}, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return measurement{}, fmt.Errorf("-weights: %w (it is the TEST_WEIGHTS make variable; leave it empty to run without one)", err)
	}
	defer func() { _ = f.Close() }() // read-only: nothing a close could lose
	return readWeights(f, path)
}

// runMerge is `partition merge FILE...`: the merged file goes to stdout.
func runMerge(paths []string) int {
	inputs := make([]timings, 0, len(paths))
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "partition merge: %v\n", err)
			return 1
		}
		inputs = append(inputs, timings{name: p, data: data})
	}
	out, err := merge(inputs)
	if err != nil {
		fmt.Fprintf(os.Stderr, "partition merge: %v\n", err)
		return 1
	}
	if _, err := os.Stdout.Write(out); err != nil {
		fmt.Fprintf(os.Stderr, "partition merge: write: %v\n", err)
		return 1
	}
	return 0
}

// verifyPlan reads a plan directory and each shard's timings, and holds them
// to each other with [verify].
func verifyPlan(plan, half string, paths []string) (string, error) {
	read := func(path string) (measurement, error) {
		f, err := os.Open(path)
		if err != nil {
			return measurement{}, err
		}
		defer func() { _ = f.Close() }() // read-only
		return readWeights(f, path)
	}
	listed, err := os.ReadFile(filepath.Join(plan, half+".txt"))
	if err != nil {
		return "", err
	}
	measured, err := read(filepath.Join(plan, "test-weights.tsv"))
	if err != nil {
		return "", err
	}
	var shards [][]unit
	for i := 1; ; i++ {
		path := filepath.Join(plan, fmt.Sprintf("%s-%d.units", half, i))
		f, err := os.Open(path)
		if os.IsNotExist(err) {
			break
		}
		if err != nil {
			return "", err
		}
		units, err := readUnits(f, path)
		_ = f.Close() // read-only
		if err != nil {
			return "", err
		}
		shards = append(shards, units)
	}
	ran := make([]measurement, 0, len(paths))
	for _, p := range paths {
		m, err := read(p)
		if err != nil {
			return "", err
		}
		ran = append(ran, m)
	}
	return verify(strings.Fields(string(listed)), shards, measured, ran)
}

func main() {
	fs := flag.NewFlagSet("partition", flag.ContinueOnError)
	weightsPath := fs.String("weights", "", "measured `file` of importpath<TAB>seconds: deal and order by it")
	shardFlag := fs.String("shard", "", "print shard `I/N` of the half, dealt by weight across N runners")
	slots := fs.Int("p", 1, "the units a shard runs at `at once` (the Makefile's PARALLEL_HALF_PACKAGES; 1 for the solo half)")
	asUnits := fs.Bool("units", false, "print the shard's units, each one go test's trailing arguments, then `# N units`")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "usage: %s [-weights FILE] [-shard I/N] [-p N] [-units] parallel|solo\n", os.Args[0])
		fmt.Fprintf(fs.Output(), "       %s merge FILE...\n", os.Args[0])
		fmt.Fprintf(fs.Output(), "       %s verify PLAN parallel|solo TIMINGS...\n", os.Args[0])
		fs.PrintDefaults()
	}
	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	switch fs.Arg(0) {
	case "merge":
		if fs.NArg() < 2 || fs.NFlag() > 0 {
			fs.Usage()
			os.Exit(2)
		}
		os.Exit(runMerge(fs.Args()[1:]))
	case "verify":
		if fs.NArg() < 4 || fs.NFlag() > 0 || (fs.Arg(2) != "parallel" && fs.Arg(2) != "solo") {
			fs.Usage()
			os.Exit(2)
		}
		summary, err := verifyPlan(fs.Arg(1), fs.Arg(2), fs.Args()[3:])
		if err != nil {
			fmt.Fprintf(os.Stderr, "partition verify: the %s half: %v\n", fs.Arg(2), err)
			os.Exit(1)
		}
		fmt.Printf("the %s half: %s", fs.Arg(2), summary)
		os.Exit(0)
	}
	if fs.NArg() != 1 || (fs.Arg(0) != "parallel" && fs.Arg(0) != "solo") || *slots < 1 {
		fs.Usage()
		os.Exit(2)
	}
	which := fs.Arg(0)
	want, err := parseShard(*shardFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	measured, err := loadWeights(*weightsPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	pkgs, err := list(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	parallel, solo := partition(pkgs)

	// Three guards, and with list's refusal of a failed `go list` above them
	// each covers a way a partition reports a pass over nothing. The filter
	// this replaced had only the first of the three.
	switch {
	case len(parallel) == 0:
		fmt.Fprintln(os.Stderr, "the parallel partition is empty: go list returned no ordinary packages")
		os.Exit(1)
	case len(solo) == 0:
		fmt.Fprintf(os.Stderr, "the solo partition is empty: no package imports %s\n", marker)
		os.Exit(1)
	case len(parallel)+len(solo) != len(pkgs):
		// Unreachable while partition appends each package exactly once, and
		// asserted anyway: the one thing neither half's caller can notice is a
		// package that fell out of both.
		fmt.Fprintf(os.Stderr, "partition lost a package: %d + %d != %d listed\n",
			len(parallel), len(solo), len(pkgs))
		os.Exit(1)
	}

	half := parallel
	if which == "solo" {
		half = solo
	}

	profs, unmeasured := profiles(half, measured, which)
	switch {
	case measured.packages == nil:
	case unmeasured == len(half):
		fmt.Fprintf(os.Stderr, "partition: %s times none of the %d packages in the %s half, so every "+
			"package weighs the same: go list's order\n", *weightsPath, len(half), which)
	case unmeasured > 0:
		fmt.Fprintf(os.Stderr, "partition: %d of the %d packages in the %s half are not in %s, and "+
			"each weighs the half's median\n", unmeasured, len(half), which, *weightsPath)
	}

	// Every shard is dealt and checked, whichever one is printed: the other
	// runners deal the same file, so a package or test lost here is lost there too.
	shards := deal(half, profs, want.count, *slots)
	if err := dealtOnce(half, shards); err != nil {
		fmt.Fprintf(os.Stderr, "partition: the %s half cannot be dealt into %d shards: %v\n", which, want.count, err)
		os.Exit(1)
	}
	if err := admitOnce(shards, profs); err != nil {
		fmt.Fprintf(os.Stderr, "partition: the %s half's pieces do not each run every test once: %v\n", which, err)
		os.Exit(1)
	}
	mine := shards[want.index-1]
	if want.count > 1 {
		var total, load float64
		for _, p := range half {
			total += profs[p].weight
		}
		var pieces []string
		for _, u := range mine {
			load += u.weight
			if u.flag != "" {
				pieces = append(pieces, fmt.Sprintf("\n  %s %s %d tests", u.pkg, u.flag, len(u.tests)))
			}
		}
		fmt.Fprintf(os.Stderr, "partition: shard %d/%d of the %s half: %d units of %d packages, weighing %.0f of %.0f%s\n",
			want.index, want.count, which, len(mine), len(half), load, total, strings.Join(pieces, ""))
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
