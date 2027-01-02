package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The partition rule, over synthetic go list records.
//
// Pure, so the cases that matter can be stated directly rather than reached by
// standing up a module and shelling out to the toolchain. The XTestImports
// case is the one with a real package behind it: internal/node and
// internal/statelog declare their suites as `package node_test` /
// `package statelog_test`, so their marker import lands in XTestImports. A
// rule reading only TestImports would call both of them ordinary and put two
// multi-member brokers back in the shared runner.
func TestTheMarkerIsReadFromBothTestImportLists(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		pkg  pkg
		solo bool
	}{
		{
			name: "an internal test suite declares it",
			pkg:  pkg{ImportPath: "x/e2e", TestImports: []string{"testing", marker}},
			solo: true,
		},
		{
			name: "an external test suite declares it",
			pkg:  pkg{ImportPath: "x/node", XTestImports: []string{"testing", marker}},
			solo: true,
		},
		{
			name: "a package with both lists declares it in either",
			pkg: pkg{
				ImportPath:   "x/statelog",
				TestImports:  []string{"testing"},
				XTestImports: []string{marker},
			},
			solo: true,
		},
		{
			name: "an ordinary package does not",
			pkg:  pkg{ImportPath: "x/config", TestImports: []string{"testing", "x/other"}},
			solo: false,
		},
		{
			name: "a package with no tests at all does not",
			pkg:  pkg{ImportPath: "x/version"},
			solo: false,
		},
		{
			// The marker is a TEST dependency. A non-test import of it would
			// pull `testing` into a shipped binary, which roster_test.go
			// refuses outright — so the partition must not quietly honour one.
			name: "a non-test import is not a declaration",
			pkg:  pkg{ImportPath: "x/engine", TestImports: []string{"testing"}},
			solo: false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := declares(c.pkg, marker); got != c.solo {
				t.Errorf("declares(%q, marker) = %v, want %v", c.pkg.ImportPath, got, c.solo)
			}
		})
	}
}

// EVERY LISTED PACKAGE LANDS IN EXACTLY ONE PART, and one that declares two is
// refused. A package that fell out of all three is invisible to whoever runs
// any of them, because each sees a plausible list and a zero exit. Mutation:
// read the gates' marker after the parallel half takes what is left, and a gate
// runs in both; drop the refusal and the last case passes.
func TestEveryPackageLandsInExactlyOnePart(t *testing.T) {
	t.Parallel()

	pkgs := []pkg{
		{ImportPath: "x/a"},
		{ImportPath: "x/heavy", XTestImports: []string{marker}},
		{ImportPath: "x/gate", TestImports: []string{gateMarker}},
		{ImportPath: "x/b", TestImports: []string{"testing"}},
		{ImportPath: "x/heavier", TestImports: []string{marker}},
		{ImportPath: "x/judge", XTestImports: []string{gateMarker}},
		{ImportPath: "x/c"},
	}

	suite, err := partition(pkgs)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		part      string
		got, want []string
	}{
		{"parallel", suite.parallel, []string{"x/a", "x/b", "x/c"}},
		{"solo", suite.solo, []string{"x/heavy", "x/heavier"}},
		{"gates", suite.gates, []string{"x/gate", "x/judge"}},
	} {
		if !slices.Equal(c.got, c.want) {
			t.Errorf("%s = %v, want %v", c.part, c.got, c.want)
		}
	}

	both := pkg{ImportPath: "x/both", TestImports: []string{marker}, XTestImports: []string{gateMarker}}
	if _, err := partition(append(pkgs, both)); err == nil || !strings.Contains(err.Error(), "x/both") {
		t.Errorf("a package declaring both parts was not refused by name: %v", err)
	}
}

// WITHOUT WEIGHTS, go list's order is preserved, so the lists a build prints
// are stable.
//
// Not cosmetic: the Makefile expands these into a command line, and a set that
// reordered between runs would make every `make test` invocation a different
// command for no reason anybody could see in a diff. So the order is held from
// the listing itself, through partition, weigh and order, to what is printed.
// The listing here is deliberately not sorted, with the two halves
// interleaved, so a step that sorted by path would fail rather than agree by
// accident.
func TestWithoutWeightsTheListedOrderIsPreserved(t *testing.T) {
	t.Parallel()

	pkgs := []pkg{
		{ImportPath: "x/z"},
		{ImportPath: "x/y", XTestImports: []string{marker}},
		{ImportPath: "x/m"},
		{ImportPath: "x/b", TestImports: []string{marker}},
		{ImportPath: "x/a"},
		{ImportPath: "x/m/b"},
	}
	suite, err := partition(pkgs)
	if err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		name       string
		half, want []string
	}{
		{"the parallel half", suite.parallel, []string{"x/z", "x/m", "x/a", "x/m/b"}},
		{"the solo half", suite.solo, []string{"x/y", "x/b"}},
	} {
		if !slices.Equal(c.half, c.want) {
			t.Errorf("%s = %v, want %v (go list order)", c.name, c.half, c.want)
		}
		weights, unmeasured := weigh(c.half, nil)
		if unmeasured != len(c.half) {
			t.Errorf("%s: unmeasured = %d, want all %d — no weights were given",
				c.name, unmeasured, len(c.half))
		}
		if got := order(c.half, weights); !slices.Equal(got, c.want) {
			t.Errorf("%s: order = %v, want %v (go list order)", c.name, got, c.want)
		}
	}
}

// WITH WEIGHTS, THE LONGEST STARTS FIRST.
//
// `go test` starts package runs in command-line order, so the first argument
// is the first binary started, and the alphabetical order this replaced
// started internal/search, internal/store and internal/worklet last of 147;
// the run then ended on those three with the rest of the runner idle. Ties
// keep the listed order, so the answer is a function of the list and the file
// alone; it is asked a hundred times, from a map rebuilt each time, so an
// order that leaked map iteration would not survive.
func TestWithWeightsTheLongestStartsFirst(t *testing.T) {
	t.Parallel()

	half := []string{"x/api", "x/engine", "x/gate", "x/search", "x/tiny", "x/tracker"}
	measured := map[string]float64{
		"x/api":     27,
		"x/engine":  366,
		"x/search":  472,
		"x/tiny":    1,
		"x/tracker": 412,
		"x/gate":    27, // ties x/api, which go list puts first
	}
	want := []string{"x/search", "x/tracker", "x/engine", "x/api", "x/gate", "x/tiny"}

	for range 100 {
		weights, unmeasured := weigh(half, maps.Clone(measured))
		if unmeasured != 0 {
			t.Fatalf("unmeasured = %d, want 0", unmeasured)
		}
		if got := order(half, weights); !slices.Equal(got, want) {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}

	// TIES KEEP THE LISTED ORDER IN A HALF OF ANY SIZE. The six above cannot
	// tell a stable sort from one that is not: below thirteen elements Go's
	// sort is an insertion sort, stable by accident, and the parallel half is
	// well over a hundred packages long. So forty packages, listed out of path
	// order, at three weights between them: each weight's packages must come
	// out in the order they were listed. Three weights rather than one,
	// because a pdqsort leaves a run that is ALL equal where it found it, so
	// forty ties at one weight cannot tell either.
	var many []string
	tiers := map[string]float64{}
	byTier := map[float64][]string{}
	for i := range 40 {
		p := fmt.Sprintf("x/p%02d", (i*17)%40)
		many = append(many, p)
		tiers[p] = float64(i % 3)
		byTier[tiers[p]] = append(byTier[tiers[p]], p)
	}
	want = slices.Concat(byTier[2], byTier[1], byTier[0])
	weights, _ := weigh(many, tiers)
	if got := order(many, weights); !slices.Equal(got, want) {
		t.Errorf("forty packages at three weights came out as\n%v\nwant each weight's packages in the listed order\n%v",
			got, want)
	}
}

// A PACKAGE THE MEASUREMENT DOES NOT NAME WEIGHS THE HALF'S MEDIAN.
//
// A package new since the measured run is neither the longest nor the
// shortest thing anybody knows of, so it goes mid-queue. The median is of
// THIS half: a file may time the other half's packages too, and internal/e2e's
// seconds must not decide where a new parallel package starts.
func TestAnUnmeasuredPackageWeighsTheMedianOfItsOwnHalf(t *testing.T) {
	t.Parallel()

	half := []string{"x/a", "x/b", "x/c", "x/new"}
	measured := map[string]float64{
		"x/a": 10, "x/b": 20, "x/c": 30,
		"x/e2e": 500, // the other half's
	}
	weights, unmeasured := weigh(half, measured)
	if unmeasured != 1 {
		t.Errorf("unmeasured = %d, want 1", unmeasured)
	}
	if weights["x/new"] != 20 {
		t.Errorf("the unmeasured package weighs %v, want 20 — the median of this half's 10, 20, 30",
			weights["x/new"])
	}
	if _, leaked := weights["x/e2e"]; leaked {
		t.Errorf("a package of the other half was weighed into this one: %v", weights)
	}

	// An even count takes the mean of the middle two.
	weights, _ = weigh([]string{"x/a", "x/b", "x/new"}, map[string]float64{"x/a": 10, "x/b": 20})
	if weights["x/new"] != 15 {
		t.Errorf("with two measured, the unmeasured package weighs %v, want 15", weights["x/new"])
	}
}

// A WEIGHTS FILE IS READ STRICTLY, because its one producer is
// internal/skipgate and a line it did not write is a bug upstream that would
// otherwise surface as a mysteriously ordered run.
func TestAWeightsFileIsReadStrictly(t *testing.T) {
	t.Parallel()

	got, err := readWeights(strings.NewReader("x/a\t12.5\t30\nx/a\tTestOne\t9\nx/a\tExampleTwo\t0.001\n\n"+
		"x/b\t0\t0\nx/c\t3\t1.5\nx/c\tFuzzThree\t2.5\n-\t61\t200\n-parallel2\t900\t3000\n"), "w.tsv")
	if err != nil {
		t.Fatalf("a well-formed file was refused: %v", err)
	}
	if want := map[string]weight{"x/a": {12.5, 30}, "x/b": {0, 0}, "x/c": {3, 1.5}}; !maps.Equal(got.packages, want) {
		t.Errorf("read the packages %v, want %v", got.packages, want)
	}
	wantTests := map[string]map[string]float64{
		"x/a": {"TestOne": 9, "ExampleTwo": 0.001},
		"x/c": {"FuzzThree": 2.5},
	}
	if !maps.EqualFunc(got.tests, wantTests, maps.Equal) {
		t.Errorf("read the tests %v, want %v", got.tests, wantTests)
	}
	if want := map[string]weight{"": {61, 200}, "parallel2": {900, 3000}}; !maps.Equal(got.runs, want) {
		t.Errorf("read the runs %v, want %v", got.runs, want)
	}

	for name, c := range map[string]struct{ text, says string }{
		"no tab":                 {"x/a 12 3\n", "w.tsv:1"},
		"no path":                {"\t12\t3\n", "w.tsv:1"},
		"a path with space":      {"x/a b\t12\t3\n", "w.tsv:1"},
		"a package's wall alone": {"x/a\t12\n", "w.tsv:1"},
		"not a number":           {"x/a\t12\t3\nx/b\tslow\t3\n", "w.tsv:2"},
		"a package's CPU":        {"x/a\t12\tbusy\n", "w.tsv:1"},
		"four fields":            {"x/a\tTestA\t1\t2\n", "w.tsv:1"},
		"no test name":           {"x/a\t1\t1\nx/a\t\t2\n", "w.tsv:2"},
		"a subtest":              {"x/a\t1\t1\nx/a\tTestA/sub\t2\n", "nor is it a top-level test's name"},
		"a test with space":      {"x/a\t1\t1\nx/a\tTest A\t2\n", "nor is it a top-level test's name"},
		"a test's seconds":       {"x/a\t1\t1\nx/a\tTestA\tslow\n", "w.tsv:2"},
		"negative":               {"x/a\t-1\t1\n", "non-negative"},
		"negative CPU":           {"x/a\t1\t-1\n", "non-negative"},
		"NaN":                    {"x/a\tNaN\t1\n", "finite"},
		"infinite":               {"x/a\t+Inf\t1\n", "finite"},
		"named twice":            {"x/a\t1\t1\nx/b\t2\t2\nx/a\t3\t3\n", "named twice"},
		"a test twice":           {"x/a\t1\t1\nx/a\tTestA\t1\nx/a\tTestA\t2\n", "x/a TestA is named twice"},
		"an untimed package": {"x/a\t1\t1\nx/b\tTestB\t2\nx/b\tTestC\t2\n",
			"w.tsv:2: x/b times tests of a package it does not time"},
		"a run named twice":  {"-\t1\t1\nx/a\t1\t1\n-\t2\t2\n", `w.tsv:3: the run "" is named twice`},
		"a run's name":       {"-Parallel\t1\t1\n", "names no run"},
		"a run's path":       {"-x/a\t1\t1\n", "names no run"},
		"a run's wall":       {"-\tslow\t1\n", "w.tsv:1"},
		"a run's CPU":        {"-solo\t1\t-1\n", "non-negative"},
		"a run's wall alone": {"-\t1\n", "w.tsv:1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := readWeights(strings.NewReader(c.text), "w.tsv"); err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("readWeights(%q) = %v, want an error saying %q", c.text, err, c.says)
			}
		})
	}
}

// EACH HALF IS WEIGHED BY ITS OWN KIND: the parallel half by CPU, since its
// runners are CPU-bound and a package's wall there measures what shared the
// machine with it; the solo half by wall time, since it runs one package at a
// time and mostly waits. A file that names nothing weighs nothing.
func TestEachHalfIsWeighedByItsOwnKind(t *testing.T) {
	t.Parallel()

	m, err := readWeights(strings.NewReader("x/engine\t804\t1600\nx/cluster\t760\t40\n"), "w.tsv")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := m.of("parallel"), map[string]float64{"x/engine": 1600, "x/cluster": 40}; !maps.Equal(got, want) {
		t.Errorf("the parallel half weighs %v, want each package's CPU %v", got, want)
	}
	if got, want := m.of("solo"), map[string]float64{"x/engine": 804, "x/cluster": 760}; !maps.Equal(got, want) {
		t.Errorf("the solo half weighs %v, want each package's wall %v", got, want)
	}
	if got := (measurement{}).of("parallel"); got != nil {
		t.Errorf("no weights file weighs %v, want nothing", got)
	}
}

// flat weighs each package by weights alone, its weight and wall alike, with
// no test measured: a deal of whole packages.
func flat(half []string, weights map[string]float64) map[string]profile {
	out := make(map[string]profile, len(half))
	for _, p := range half {
		out[p] = profile{weight: weights[p], wall: weights[p]}
	}
	return out
}

// packagesOf is each shard's packages, in its order.
func packagesOf(shards [][]unit) [][]string {
	out := make([][]string, len(shards))
	for i, s := range shards {
		for _, u := range s {
			out[i] = append(out[i], u.pkg)
		}
	}
	return out
}

// EVERY PACKAGE OF A HALF IS DEALT TO EXACTLY ONE SHARD, whatever the weights.
//
// Halves of 1 to 60 packages into every shard count up to the half's size,
// under no weights, equal ones, zeros, a skewed spread and one package that
// outweighs the rest together, for shards running several units at once and for
// shards running one. No shard is left empty, and no shard carries more than an
// even split plus the longest package (the deal's bound).
func TestEveryPackageIsDealtToExactlyOneShard(t *testing.T) {
	t.Parallel()

	spreads := map[string]func(i int) float64{
		"no weights": nil,
		"all equal":  func(int) float64 { return 7 },
		"all zero":   func(int) float64 { return 0 },
		"some zero":  func(i int) float64 { return float64(i % 3 * (i * 13 % 97)) },
		"skewed":     func(i int) float64 { return float64((i*37)%101) * float64(i%5+1) },
		"one giant": func(i int) float64 {
			if i == 3 {
				return 1735
			}
			return float64(i%9 + 1)
		},
	}
	for name, spread := range spreads {
		for size := 1; size <= 60; size++ {
			half := make([]string, size)
			var measured map[string]float64
			if spread != nil {
				measured = map[string]float64{}
			}
			for i := range half {
				// Distinct for every i below 1000, and out of path order.
				half[i] = fmt.Sprintf("x/p%03d", i*7919%1000)
				if spread != nil {
					measured[half[i]] = spread(i)
				}
			}
			weights, _ := weigh(half, measured)
			profs := flat(half, weights)
			var total, longest float64
			for _, p := range half {
				total += weights[p]
				longest = max(longest, weights[p])
			}
			for at := range 2 * size {
				n, slots := at/2+1, 1+at%2*3
				shards := deal(half, profs, n, slots)
				if err := dealtOnce(half, shards); err != nil {
					t.Fatalf("%s, %d packages into %d shards of %d at once: %v", name, size, n, slots, err)
				}
				got := slices.Concat(packagesOf(shards)...)
				slices.Sort(got)
				if want := slices.Sorted(slices.Values(half)); !slices.Equal(got, want) {
					t.Fatalf("%s, %d packages into %d shards: the shards hold %v, the half %v", name, size, n, got, want)
				}
				for i, s := range shards {
					var load float64
					for _, u := range s {
						load += u.weight
					}
					if bound := total/float64(n) + longest; load > bound+1e-9 {
						t.Errorf("%s, %d into %d of %d at once: shard %d carries %v, over an even split plus the longest, %v",
							name, size, n, slots, i+1, load, bound)
					}
				}
			}
		}
	}
}

// THE CHECK BEHIND EVERY DEAL REFUSES each way a deal can lose or double a
// package or a test, so a regression in deal cannot print a short shard and
// pass.
func TestTheDealCheckRefusesALostOrDoubledPackageOrTest(t *testing.T) {
	t.Parallel()

	half := []string{"x/a", "x/b", "x/c"}
	a, b, c := unit{pkg: "x/a"}, unit{pkg: "x/b"}, unit{pkg: "x/c"}
	piece := func(flag string, tests ...string) unit {
		return unit{pkg: "x/c", flag: flag, tests: tests, pattern: anchored(tests)}
	}
	for name, cc := range map[string]struct {
		shards [][]unit
		says   string
	}{
		"a lost package":            {[][]unit{{a}, {b}}, "x/c is in no shard"},
		"a doubled package":         {[][]unit{{a, b}, {b, c}}, "x/b is whole in 2 shards"},
		"an empty shard":            {[][]unit{{a, b, c}, {}}, "shard 2/2 is empty"},
		"a stranger":                {[][]unit{{a, b}, {c, {pkg: "x/z"}}}, "x/z, which is not in the half"},
		"whole beside its pieces":   {[][]unit{{a, b, c}, {piece("-run", "TestOne")}}, "whole in one shard and in pieces"},
		"two pieces in one shard":   {[][]unit{{a, b, piece("-run", "TestOne"), piece("-skip", "TestOne")}}, "x/c is in shard 1 twice"},
		"no catch-all":              {[][]unit{{a, b, piece("-run", "TestOne")}, {piece("-run", "TestTwo")}}, "with 0 catch-alls"},
		"two catch-alls":            {[][]unit{{a, b, piece("-skip", "TestOne")}, {piece("-skip", "TestOne")}}, "with 2 catch-alls"},
		"a test listed twice":       {[][]unit{{a, piece("-run", "TestOne")}, {b, piece("-run", "TestOne")}, {piece("-skip", "TestOne")}}, "x/c TestOne is listed for two pieces"},
		"a catch-all skipping less": {[][]unit{{a, b, piece("-run", "TestOne", "TestTwo")}, {piece("-skip", "TestOne")}}, "skips other tests than its pieces list"},
	} {
		if err := dealtOnce(half, cc.shards); err == nil || !strings.Contains(err.Error(), cc.says) {
			t.Errorf("%s: dealtOnce = %v, want an error saying %q", name, err, cc.says)
		}
	}
	for _, whole := range [][][]unit{
		{{c}, {a, b}},
		{{a, b, piece("-run", "TestOne")}, {piece("-skip", "TestOne")}},
	} {
		if err := dealtOnce(half, whole); err != nil {
			t.Errorf("a whole deal was refused: %v", err)
		}
	}
}

// THE LONGEST PACKAGES GET SHARDS OF THEIR OWN, and each shard runs longest
// first, so the package that sets the wall time starts at once with the least
// beside it.
func TestTheDealSpreadsTheLongestAndEachShardRunsLongestFirst(t *testing.T) {
	t.Parallel()

	half := []string{"x/api", "x/chatlet", "x/code", "x/engine", "x/host", "x/search", "x/tiny", "x/worklet"}
	measured := map[string]float64{
		"x/api": 133, "x/chatlet": 244, "x/code": 432, "x/engine": 1200,
		"x/host": 1735, "x/search": 393, "x/tiny": 1, "x/worklet": 337,
	}
	want := [][]string{
		{"x/host"},
		{"x/engine"},
		{"x/code", "x/chatlet", "x/api"},
		{"x/search", "x/worklet", "x/tiny"},
	}
	for range 100 {
		weights, _ := weigh(half, maps.Clone(measured))
		if got := packagesOf(deal(half, flat(half, weights), 4, 4)); !slices.EqualFunc(got, want, slices.Equal) {
			t.Fatalf("deal = %v, want %v", got, want)
		}
	}
}

// A SHARD STARTS ITS LONGEST UNIT FIRST BY WALL, whatever the half is dealt
// by: a unit holds one of the shard's slots for its whole wall, so a package
// light on CPU and long on wall, started last, would end the shard late.
func TestEachShardStartsItsLongestUnitByWallFirst(t *testing.T) {
	t.Parallel()

	half := []string{"x/busy", "x/middle", "x/waits"}
	profs := map[string]profile{
		"x/busy":   {weight: 300, wall: 20},
		"x/middle": {weight: 100, wall: 100},
		"x/waits":  {weight: 10, wall: 400},
	}
	if got, want := packagesOf(deal(half, profs, 1, 4))[0], []string{"x/waits", "x/middle", "x/busy"}; !slices.Equal(got, want) {
		t.Errorf("the shard runs %v, want the longest wall first, %v", got, want)
	}
}

// WITHOUT WEIGHTS THE DEAL IS ROUND-ROBIN over go list's order: a split by
// package count, which is what a run with no measurement gets.
func TestWithoutWeightsTheDealIsRoundRobin(t *testing.T) {
	t.Parallel()

	half := []string{"x/z", "x/m", "x/a", "x/m/b", "x/q", "x/c", "x/d"}
	weights, _ := weigh(half, nil)
	want := [][]string{{"x/z", "x/m/b", "x/d"}, {"x/m", "x/q"}, {"x/a", "x/c"}}
	if got := packagesOf(deal(half, flat(half, weights), 3, 4)); !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("deal = %v, want %v", got, want)
	}
	if got := packagesOf(deal(half, flat(half, weights), 1, 4)); !slices.EqualFunc(got, [][]string{half}, slices.Equal) {
		t.Errorf("one shard = %v, want the half as listed, %v", got, half)
	}
}

// heavy is a half whose x/heavy weighs as much as the rest together, with
// twenty-seven measured tests and 30 s of setup in its 300 s wall.
func heavy() ([]string, map[string]profile) {
	half := []string{"x/heavy", "x/a", "x/b", "x/c", "x/d", "x/e", "x/f"}
	profs := map[string]profile{}
	tests := map[string]float64{}
	var sum float64
	for i := range 27 {
		s := float64(1 + i%9)
		tests[fmt.Sprintf("Test%02d", i)] = s
		sum += s
	}
	scale := 270 / sum
	for name := range tests {
		tests[name] *= scale
	}
	profs["x/heavy"] = profile{weight: 900, wall: 300, setup: 30, tests: tests}
	for _, p := range half[1:] {
		profs[p] = profile{weight: 50, wall: 50}
	}
	return half, profs
}

// piecesIn is every unit of pkg across a deal, with the shard each is in.
func piecesIn(shards [][]unit, pkg string) (pieces []unit, in []int) {
	for i, s := range shards {
		for _, u := range s {
			if u.pkg == pkg {
				pieces, in = append(pieces, u), append(in, i)
			}
		}
	}
	return pieces, in
}

// A PACKAGE HEAVIER THAN A SHARD'S SHARE IS DEALT BY TEST, and every test of
// it runs in exactly one piece: each listed one where it is listed, and a test
// no measurement names (added since) in the catch-all. Read from the patterns
// as printed, compiled here, so a pattern that does not say what the deal
// meant fails.
func TestAHeavyPackageIsDealtByTestAndEachTestRunsOnce(t *testing.T) {
	t.Parallel()

	half, profs := heavy()
	shards := deal(half, profs, 3, 4)
	if err := dealtOnce(half, shards); err != nil {
		t.Fatal(err)
	}
	if err := admitOnce(shards, profs); err != nil {
		t.Fatal(err)
	}
	pieces, in := piecesIn(shards, "x/heavy")
	if len(pieces) != 3 || len(slices.Compact(slices.Sorted(slices.Values(in)))) != 3 {
		t.Fatalf("x/heavy (900 of a half of 1200, three shards) is in %d units in shards %v, want 3 pieces in 3 shards", len(pieces), in)
	}
	names := append(slices.Sorted(maps.Keys(profs["x/heavy"].tests)), "TestAddedSinceTheMeasurement")
	for _, name := range names {
		var ran []string
		for _, u := range pieces {
			if admits(u.flag, regexp.MustCompile(u.pattern), name) {
				ran = append(ran, u.flag)
			}
		}
		switch {
		case len(ran) != 1:
			t.Errorf("%s runs in %d pieces (%v), want exactly one", name, len(ran), ran)
		case name == "TestAddedSinceTheMeasurement" && ran[0] != "-skip":
			t.Errorf("a test no measurement names runs in a %s piece, want the catch-all", ran[0])
		}
	}
}

// EACH PIECE WEIGHS THE SETUP IT RUNS AGAIN plus its tests: x/heavy's three
// pieces weigh its 900 and two setups more, a tenth of its wall each.
func TestEachPieceWeighsTheSetupItRunsAgain(t *testing.T) {
	t.Parallel()

	half, profs := heavy()
	pieces, _ := piecesIn(deal(half, profs, 3, 4), "x/heavy")
	var weight, wall float64
	for _, u := range pieces {
		var secs float64
		tests := u.tests
		if u.flag == "-skip" {
			tests = nil
			for name := range profs["x/heavy"].tests {
				if !slices.Contains(u.tests, name) {
					tests = append(tests, name)
				}
			}
		}
		for _, name := range tests {
			secs += profs["x/heavy"].tests[name]
		}
		if want := 30 + secs; abs(u.wall-want) > 1e-9 {
			t.Errorf("a %s piece of %.1f s of tests runs %.3f s, want its tests and the 30 s setup, %.3f", u.flag, secs, u.wall, want)
		}
		weight += u.weight
		wall += u.wall
	}
	if want := 900 + 2*900*30/300.0; abs(weight-want) > 1e-9 {
		t.Errorf("the pieces weigh %.3f, want the package's 900 and two setups more, %.3f", weight, want)
	}
	if want := 300 + 2*30.0; abs(wall-want) > 1e-9 {
		t.Errorf("the pieces run %.3f s, want the package's 300 and two setups more, %.3f", wall, want)
	}
}

func abs(x float64) float64 { return max(x, -x) }

// A PACKAGE LONGER THAN A SHARD IS SPLIT EVEN WHERE IT IS LIGHT: in the
// parallel half, dealt by CPU, a package that mostly waits weighs little and
// would still hold one slot past every other shard's end.
func TestAPackageLongerThanAShardIsSplitEvenWhereItIsLight(t *testing.T) {
	t.Parallel()

	half := []string{"x/waits"}
	profs := map[string]profile{"x/waits": {weight: 10, wall: 900, setup: 100,
		tests: map[string]float64{"TestA": 200, "TestB": 200, "TestC": 200, "TestD": 200}}}
	for i := range 8 {
		p := fmt.Sprintf("x/p%d", i)
		half = append(half, p)
		profs[p] = profile{weight: 100, wall: 100}
	}
	pieces, _ := piecesIn(deal(half, profs, 3, 4), "x/waits")
	if len(pieces) != 3 {
		t.Fatalf("x/waits, 900 s of a half's 1,700 over three shards of four slots, is in %d units, want 3", len(pieces))
	}
	if pieces, _ := piecesIn(deal(half, profs, 1, 4), "x/waits"); len(pieces) != 1 || pieces[0].flag != "" {
		t.Errorf("with one shard x/waits is in %d units, want it whole: a piece only ever moves work to another runner", len(pieces))
	}
}

// SHARDS THAT RUN ONE UNIT AT A TIME ALL END TOGETHER, by fewer cuts than there
// are shards: each is filled to an even share, and a package goes on in another
// only where its shard is full. The half is shaped as the solo one is, most of
// it in three packages, with a few long tests in each and many short ones.
//
// Mutations, each red: cut a package into pieces of one length ([spread]); never
// cut one; cut one for the least overrun; take no shorter test once one did not
// fit.
func TestShardsThatRunOneUnitAtATimeEndTogether(t *testing.T) {
	t.Parallel()

	profs := map[string]profile{}
	var half []string
	add := func(name string, setup, seconds float64, tests int) {
		pr := profile{weight: setup + seconds, wall: setup + seconds, setup: setup, tests: map[string]float64{}}
		var sum float64
		for i := range tests {
			sum += math.Pow(float64(i+1), 4)
		}
		for i := range tests {
			pr.tests[fmt.Sprintf("Test%03d", i)] = seconds * math.Pow(float64(i+1), 4) / sum
		}
		half, profs[name] = append(half, name), pr
	}
	add("x/broker", 1, 2980, 121)
	add("x/fleet", 36, 1500, 105)
	add("x/kv", 1, 640, 300)
	add("x/cluster", 1, 540, 6)
	for i, seconds := range []float64{150, 50, 35, 30, 10, 5} {
		add(fmt.Sprintf("x/small%d", i), 1, seconds, 20)
	}
	for n := 1; n <= 10; n++ {
		shards := deal(half, profs, n, 1)
		if err := errors.Join(dealtOnce(half, shards), admitOnce(shards, profs)); err != nil {
			t.Fatalf("%d shards: %v", n, err)
		}
		var loads []float64
		var total float64
		units := 0
		for _, s := range shards {
			var load float64
			for _, u := range s {
				load += u.wall
			}
			units += len(s)
			loads = append(loads, load)
			total += load
		}
		share := total / float64(n)
		if longest := slices.Max(loads); longest > share*1.1 {
			t.Errorf("%d shards run %.0f s, the longest over a tenth past an even %.0f", n, loads, share)
		}
		if most := len(half) + n - 1; units > most {
			t.Errorf("%d shards run %d units, want %d at most: the %d packages, and a cut for each shard but one", n, units, most, len(half))
		}
	}
}

// A PACKAGE WHOSE COMPILE IS WEIGHED IS CUT INTO THE FEWEST PIECES THAT FIT:
// by its weight alone, however long its wall, each piece beside the compile
// its shard runs for it, and every unit of it weighs that compile.
func TestAPackageWhoseCompileIsWeighedIsCutByItsWeightAlone(t *testing.T) {
	t.Parallel()

	half, profs := heavy()
	profs["x/heavy"] = profile{weight: 300, wall: 900, compile: 40, tests: profs["x/heavy"].tests}
	for name, s := range profs["x/heavy"].tests {
		profs["x/heavy"].tests[name] = s * 900 / 270
	}
	// Six shards of 100: beside a compile of 40 a piece holds 60, so five.
	// Its wall would ask for all six.
	shards := deal(half, profs, 6, 4)
	pieces, _ := piecesIn(shards, "x/heavy")
	if len(pieces) != 5 {
		t.Errorf("a package of 300 whose compile weighs 40 is in %d pieces over shards of 100, want 5", len(pieces))
	}
	var weight float64
	for _, u := range pieces {
		weight += u.weight
	}
	if want := 300 + float64(len(pieces))*40; abs(weight-want) > 1e-9 {
		t.Errorf("its pieces weigh %.3f, want its 300 and a compile each, %.3f", weight, want)
	}
	if whole, _ := piecesIn(deal(half, profs, 1, 4), "x/heavy"); len(whole) != 1 || whole[0].weight != 340 {
		t.Errorf("dealt whole it is %+v, want one unit weighing 340", whole)
	}
	// Shards smaller than the compile: a piece still tests for as long as it
	// compiles, 300/40, rounded up.
	if got := piecesOf(profs["x/heavy"], 30, 10, 26, 26); got != 8 {
		t.Errorf("over shards of 30 it is cut into %d, want 8", got)
	}
}

// A PACKAGE CUT FOR ITS LENGTH KEEPS OFF THE SHARDS A WEIGHED COMPILE FILLS,
// so every shard weighs alike: a piece of it on each of them weighed most
// where there was no room, and the run waited for those.
func TestAPackageCutForItsLengthKeepsOffTheShardsACompileFills(t *testing.T) {
	t.Parallel()

	tests := func(n int, each float64) map[string]float64 {
		m := map[string]float64{}
		for i := range n {
			m[fmt.Sprintf("Test%02d", i)] = each
		}
		return m
	}
	// Ten shards of 100. Beside a compile of 40 a piece of x/fills holds 60,
	// so it is in five; x/waits runs long enough for one on every shard.
	half := []string{"x/fills", "x/waits"}
	profs := map[string]profile{
		"x/fills": {weight: 300, wall: 300, compile: 40, tests: tests(60, 5)},
		"x/waits": {weight: 400, wall: 4000, tests: tests(50, 80)},
	}
	for i := range 30 {
		p := fmt.Sprintf("x/p%02d", i)
		half = append(half, p)
		profs[p] = profile{weight: 10, wall: 10}
	}
	shards := deal(half, profs, 10, 4)
	for p, want := range map[string]int{"x/fills": 5, "x/waits": 5} {
		if pieces, _ := piecesIn(shards, p); len(pieces) != want {
			t.Errorf("%s is in %d pieces, want %d", p, len(pieces), want)
		}
	}
	for i, s := range shards {
		var load float64
		for _, u := range s {
			load += u.weight
		}
		if abs(load-120) > 1e-9 {
			t.Errorf("shard %d weighs %.1f, want an even 120", i+1, load)
		}
	}
	// A package heavier than the shards left it still fits a share a piece.
	if got := piecesOf(profile{weight: 400, wall: 4000, tests: tests(50, 80)}, 100, 50, 10, 2); got != 4 {
		t.Errorf("a package weighing four shares, with room on two shards, is in %d pieces, want 4", got)
	}
}

// THE ENGINE IS THE PACKAGE WHOSE COMPILE IS WEIGHED, in the half dealt by CPU
// and only where it is measured: without weights every package weighs one, and
// the name must still be a package of the module, or the rule quietly ends.
func TestTheEnginesCompileIsWeighedInTheParallelHalfAlone(t *testing.T) {
	t.Parallel()

	if files, err := filepath.Glob("../../engine/*_test.go"); err != nil || len(files) == 0 || !strings.HasSuffix(engine, "/internal/engine") {
		t.Errorf("no tests at internal/engine (%v), which %q names", err, engine)
	}
	m, err := readWeights(strings.NewReader(engine+"\t804\t1600\n"+engine+"\tTestA\t700\nx/other\t100\t90\nx/other\tTestB\t60\n"), "w.tsv")
	if err != nil {
		t.Fatal(err)
	}
	half := []string{engine, "x/other"}
	for _, c := range []struct {
		kind string
		m    measurement
		want float64
	}{{"parallel", m, engineCompile}, {"solo", m, 0}, {"parallel", measurement{}, 0}} {
		profs, _ := profiles(half, c.m, c.kind)
		if got := profs[engine].compile; got != c.want {
			t.Errorf("in the %s half (%d packages measured) the engine's compile weighs %v, want %v", c.kind, len(c.m.packages), got, c.want)
		}
		if got := profs["x/other"].compile; got != 0 {
			t.Errorf("x/other's compile weighs %v, want nothing", got)
		}
	}
}

// TESTS THAT SUM PAST THEIR PACKAGE'S WALL ARE SCALED TO IT, and leave no
// setup: an older skipgate timed each test's busy span, and a parallel
// package's spans overlap. Tests that sum under it leave the rest as setup.
func TestTestsSummingPastTheirWallAreScaledToIt(t *testing.T) {
	t.Parallel()

	m, err := readWeights(strings.NewReader("x/over\t100\t200\nx/over\tTestA\t120\nx/over\tTestB\t40\n"+
		"x/under\t100\t100\nx/under\tTestC\t60\n"), "w.tsv")
	if err != nil {
		t.Fatal(err)
	}
	profs, _ := profiles([]string{"x/over", "x/under"}, m, "parallel")
	if got := profs["x/over"]; got.setup != 0 || abs(got.tests["TestA"]-75) > 1e-9 || abs(got.tests["TestB"]-25) > 1e-9 {
		t.Errorf("x/over = %+v, want TestA 75 and TestB 25 (160 s scaled to 100) and no setup", got)
	}
	if got := profs["x/under"]; got.setup != 40 || got.tests["TestC"] != 60 || got.weight != 100 {
		t.Errorf("x/under = %+v, want TestC 60, 40 s of setup and its CPU, 100", got)
	}
}

// A PATTERN STAYS WITHIN ITS LIMIT, one argument of the test binary's command
// line, by returning the lightest listed tests to the catch-all: a package of
// three thousand long names is still dealt in pieces, each test once, and
// every test the limit unlisted is no heavier than any it kept listed.
func TestAPatternPastItsLimitReturnsTheLightestToTheCatchAll(t *testing.T) {
	t.Parallel()

	tests := map[string]float64{}
	for i := range 3000 {
		tests[fmt.Sprintf("Test%s%04d", strings.Repeat("Long", 14), i)] = float64(1 + i%50)
	}
	var sum float64
	for _, s := range tests {
		sum += s
	}
	pr := profile{weight: sum, wall: sum, tests: tests}
	listedBy := func(units []unit) map[string]bool {
		out := map[string]bool{}
		for _, u := range units {
			if u.flag == "-run" {
				for _, name := range u.tests {
					out[name] = true
				}
			}
		}
		return out
	}
	unbounded := listedBy(split("x/big", pr, 4, 1<<30))
	units := split("x/big", pr, 4, maxPattern)
	if len(units) < 2 {
		t.Fatalf("split answered %d units, want pieces", len(units))
	}
	for _, u := range units {
		if len(u.pattern) > maxPattern {
			t.Errorf("a %s pattern holds %d bytes, over the %d a piece may", u.flag, len(u.pattern), maxPattern)
		}
	}
	listed := listedBy(units)
	lightestKept := sum
	for name := range listed {
		if !unbounded[name] {
			t.Errorf("%s is listed only under the limit", name)
		}
		lightestKept = min(lightestKept, tests[name])
	}
	for name := range unbounded {
		if !listed[name] && tests[name] > lightestKept {
			t.Errorf("%s (%.0f s) went back to the catch-all while a %.0f s test stayed listed", name, tests[name], lightestKept)
		}
	}
	if len(listed) == len(unbounded) {
		t.Errorf("the limit unlisted nothing: this case no longer exercises it")
	}
	shards := make([][]unit, len(units))
	for i, u := range units {
		shards[i] = []unit{u}
	}
	if err := dealtOnce([]string{"x/big"}, shards); err != nil {
		t.Error(err)
	}
	if err := admitOnce(shards, map[string]profile{"x/big": pr}); err != nil {
		t.Error(err)
	}
}

// EVERY RUNNER REACHES THE SAME DEAL from one file: each shard deals the whole
// half itself and prints its own share, so a deal that differed between two
// processes would lose some packages and run others twice. Read afresh each
// time, so map order differs, with seconds whose sum rounds differently in
// different orders and packages that weigh nothing, which go where loads tie.
func TestEveryReadOfOneFileDealsAlike(t *testing.T) {
	t.Parallel()

	var text strings.Builder
	var half []string
	for p := range 40 {
		name := fmt.Sprintf("x/p%02d", p)
		half = append(half, name)
		if p%4 == 0 {
			fmt.Fprintf(&text, "%s\t0.000\t0.000\n", name)
			continue
		}
		fmt.Fprintf(&text, "%s\t%d.100\t%d.300\n", name, 10+p*7%50, 20+p*13%90)
		for i := range 30 {
			fmt.Fprintf(&text, "%s\tTest%02d\t%d.%03d\n", name, i, i%4, (i*137+p*31)%1000)
		}
	}
	deal1 := func() string {
		m, err := readWeights(strings.NewReader(text.String()), "w.tsv")
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for _, kind := range halfNames {
			profs, _ := profiles(half, m, kind)
			for i, s := range deal(half, profs, 6, map[string]int{"parallel": 4, "solo": 1}[kind]) {
				fmt.Fprintf(&b, "shard %d\n", i+1)
				if err := printUnits(&b, s); err != nil {
					t.Fatal(err)
				}
			}
		}
		return b.String()
	}
	want := deal1()
	for range 50 {
		if got := deal1(); got != want {
			t.Fatalf("two reads of one file dealt differently:\n%s\nthen\n%s", want, got)
		}
	}
}

// A SHARD'S UNITS ARE READ AS PRINTED, and a list without its closing line, or
// with a count that disagrees, is refused: skipgate reads it from a pipe whose
// status make discards, so a partition that failed partway shows only there.
func TestUnitsAreReadAsPrintedAndAListCutShortIsRefused(t *testing.T) {
	t.Parallel()

	units := []unit{
		{pkg: "x/a"},
		{pkg: "x/b", flag: "-run", pattern: anchored([]string{"TestOne", "TestTwo"})},
		{pkg: "x/b", flag: "-skip", pattern: anchored([]string{"TestOne", "TestTwo"})},
	}
	var printed strings.Builder
	if err := printUnits(&printed, units); err != nil {
		t.Fatal(err)
	}
	if want := "x/a\n-run\t^(?:TestOne|TestTwo)$\tx/b\n-skip\t^(?:TestOne|TestTwo)$\tx/b\n# 3 units\n"; printed.String() != want {
		t.Errorf("printed\n%q\nwant\n%q", printed.String(), want)
	}
	got, err := readUnits(strings.NewReader(printed.String()), "units")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(got, units, func(a, b unit) bool { return a.pkg == b.pkg && a.flag == b.flag && a.pattern == b.pattern }) {
		t.Errorf("read %+v, want %+v", got, units)
	}
	for name, cc := range map[string]struct{ text, says string }{
		"no closing line":       {"x/a\n", "ends without its closing"},
		"nothing at all":        {"", "ends without its closing"},
		"a count off":           {"x/a\n# 2 units\n", "does not close a list of 1 units"},
		"a line after":          {"x/a\n# 1 units\nx/b\n", "a line after the closing one"},
		"a flag and no pattern": {"-run\tx/b\n# 1 units\n", "units:1"},
		"an empty line":         {"x/a\n\n# 2 units\n", "units:2"},
	} {
		if _, err := readUnits(strings.NewReader(cc.text), "units"); err == nil || !strings.Contains(err.Error(), cc.says) {
			t.Errorf("%s: readUnits = %v, want an error saying %q", name, err, cc.says)
		}
	}
}

// -shard reads I/N with 1 <= I <= N, and nothing else.
func TestTheShardFlagReadsIOfN(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]shard{"": {1, 1}, "1/1": {1, 1}, "2/4": {2, 4}, "4/4": {4, 4}} {
		if got, err := parseShard(in); err != nil || got != want {
			t.Errorf("parseShard(%q) = %v, %v, want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"0/4", "5/4", "4", "/4", "1/", "1/0", "-1/2", "a/b", "1/2/3", " 1/2", "1 /2"} {
		if got, err := parseShard(in); err == nil {
			t.Errorf("parseShard(%q) = %v, want a refusal", in, got)
		}
	}
}

// writeTree writes each file, by its path under dir, making its directories.
func writeTree(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	for name, text := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// timingsDir is a TIMINGS directory: each shard's file by its leg's name.
func timingsDir(t *testing.T, legs map[string]string) string {
	t.Helper()
	files := map[string]string{}
	for name, text := range legs {
		files[filepath.Join("test-timings-"+name, "test-timings.tsv")] = text
	}
	return writeTree(t, t.TempDir(), files)
}

// planned is a plan as the plan job writes it: the parallel half's x/a and
// x/b whole and x/c in two pieces across two shards, the solo half's x/s in
// one, and the measurement they were dealt from.
func planned(t *testing.T) (dir string, half []string, shards [][]unit) {
	t.Helper()
	half = []string{"x/a", "x/b", "x/c"}
	listed := []string{"TestOne"}
	shards = [][]unit{
		{{pkg: "x/a"}, {pkg: "x/c", flag: "-run", pattern: anchored(listed)}},
		{{pkg: "x/b"}, {pkg: "x/c", flag: "-skip", pattern: anchored(listed)}},
	}
	files := map[string]string{
		"parallel.txt": strings.Join(half, "\n") + "\n",
		"solo.txt":     "x/s\n",
		"solo-1.units": "x/s\n# 1 units\n",
		"test-weights.tsv": "x/a\t4\t8\nx/a\tTestA\t4\nx/c\t12\t14\nx/c\tTestOne\t4\nx/c\tTestTwo\t4\n" +
			"x/gone\t1\t1\nx/s\t20\t2\nx/s\tTestS\t15\n-dashboard\t50\t60\n-parallel\t100\t300\n",
	}
	for i, s := range shards {
		var b strings.Builder
		if err := printUnits(&b, s); err != nil {
			t.Fatal(err)
		}
		files[fmt.Sprintf("parallel-%d.units", i+1)] = b.String()
	}
	return writeTree(t, t.TempDir(), files), half, shards
}

// MEASURE CARRIES THE MEASUREMENT FORWARD: a package every unit of which was
// timed moves half the way to its sample (a package dealt in pieces joined
// as one binary first), a package a red shard did not time keeps the plan's
// lines, a package in neither half goes, and a run timed whole adds its
// shards' walls and CPU to its own line.
func TestMeasureCarriesTheMeasurementForward(t *testing.T) {
	t.Parallel()

	plan, _, _ := planned(t)
	legs := map[string]string{
		"parallel-1-of-2": "x/a\t6\t12\nx/a\tTestA\t6\nx/c\t5\t5\nx/c\tTestOne\t4\n-\t20\t40\n",
		"parallel-2-of-2": "x/b\t2\t2\nx/b\tTestB\t2\nx/c\t6\t6\nx/c\tTestNew\t1\nx/c\tTestTwo\t4\n-\t30\t60\n",
		// x/s failed: skipgate times its shard's run, and not x/s.
		"solo-1-of-1":      "-\t25\t3\n",
		"dashboard-1-of-2": "-\t40\t50\n",
		"dashboard-2-of-2": "-\t60\t70\n",
	}
	var out, log strings.Builder
	if err := measureTo(&out, &log, plan, timingsDir(t, legs)); err != nil {
		t.Fatalf("a run's timings were refused: %v", err)
	}
	// x/c joins to 10 s and 10 CPU-seconds (9 of tests, the pieces' mean
	// setup of 1), half the way from 12 and 14.
	want := "x/a\t5.000\t10.000\nx/a\tTestA\t5.000\n" +
		"x/b\t2.000\t2.000\nx/b\tTestB\t2.000\n" +
		"x/c\t11.000\t12.000\nx/c\tTestNew\t1.000\nx/c\tTestOne\t4.000\nx/c\tTestTwo\t4.000\n" +
		"x/s\t20.000\t2.000\nx/s\tTestS\t15.000\n" +
		"-dashboard\t75.000\t90.000\n-parallel\t75.000\t200.000\n"
	if out.String() != want {
		t.Errorf("measured\n%s\nwant\n%s", out.String(), want)
	}
	if says := "3 packages sampled, 1 carried as the plan had them; runs timed whole: dashboard, parallel"; !strings.Contains(log.String(), says) {
		t.Errorf("measure said %q, want %q", log.String(), says)
	}

	// Shard 2 and the second dashboard shard handed nothing on: x/c, half of
	// whose pieces were timed, keeps the plan's lines, and neither run is whole.
	delete(legs, "parallel-2-of-2")
	delete(legs, "dashboard-2-of-2")
	out.Reset()
	if err := measureTo(&out, &log, plan, timingsDir(t, legs)); err != nil {
		t.Fatalf("a run missing a shard was refused: %v", err)
	}
	want = "x/a\t5.000\t10.000\nx/a\tTestA\t5.000\n" +
		"x/c\t12.000\t14.000\nx/c\tTestOne\t4.000\nx/c\tTestTwo\t4.000\n" +
		"x/s\t20.000\t2.000\nx/s\tTestS\t15.000\n" +
		"-dashboard\t50.000\t60.000\n-parallel\t100.000\t300.000\n"
	if out.String() != want {
		t.Errorf("measured a run missing a shard as\n%s\nwant\n%s", out.String(), want)
	}
}

// MEASURE REFUSES TIMINGS THAT ARE NOT ONE RUN OF ITS PLAN: a test two
// shards ran, a package its shard was not dealt, a leg of another deal or
// run, and a directory that is no leg's.
func TestMeasureRefusesTimingsThatAreNotOneRunOfItsPlan(t *testing.T) {
	t.Parallel()

	plan, _, _ := planned(t)
	shard1 := "x/a\t6\t12\nx/c\t5\t5\nx/c\tTestOne\t4\n"
	for name, cc := range map[string]struct {
		legs map[string]string
		says string
	}{
		"a test two shards ran": {map[string]string{"parallel-1-of-2": shard1, "parallel-2-of-2": "x/c\t6\t6\nx/c\tTestOne\t4\n"},
			"x/c TestOne is timed by both"},
		"a package not dealt there": {map[string]string{"parallel-1-of-2": shard1, "parallel-2-of-2": "x/a\t1\t1\n"},
			"times x/a, which the plan did not deal its shard"},
		"another deal's leg":      {map[string]string{"parallel-1-of-3": shard1}, "which the plan dealt into 2"},
		"two runs of one suite":   {map[string]string{"dashboard-1-of-2": "-\t1\t1\n", "dashboard-2-of-3": "-\t1\t1\n"}, "two runs' timings"},
		"a suite timing packages": {map[string]string{"dashboard-1-of-1": "x/a\t1\t1\n"}, "dashboard is no half of the suite"},
		"a leg naming its run":    {map[string]string{"solo-1-of-1": "-solo\t1\t1\n"}, `names the run "solo"`},
		"a shard past its count":  {map[string]string{"solo-2-of-1": "-\t1\t1\n"}, "names shard 2 of 1"},
	} {
		if err := measureTo(io.Discard, io.Discard, plan, timingsDir(t, cc.legs)); err == nil || !strings.Contains(err.Error(), cc.says) {
			t.Errorf("%s: measure = %v, want an error saying %q", name, err, cc.says)
		}
	}
	stray := writeTree(t, t.TempDir(), map[string]string{"notes/test-timings.tsv": ""})
	if err := measureTo(io.Discard, io.Discard, plan, stray); err == nil || !strings.Contains(err.Error(), "no shard's timings directory") {
		t.Errorf("measure over a stray directory = %v, want a refusal", err)
	}
}

// VERIFY HOLDS WHAT THE SHARDS RAN TO WHAT THE PLAN DEALT: every package ran
// where it was dealt and nowhere else, each test a piece ran is one its
// pattern admits, and a test the weights did not name is reported, once, in
// its package's catch-all. Another half's legs beside them are not its own.
func TestVerifyHoldsWhatTheShardsRanToThePlan(t *testing.T) {
	t.Parallel()

	dir, _, _ := planned(t)
	one := "x/a\t1\t1\nx/a\tTestA\t1\nx/c\t5\t5\nx/c\tTestOne\t4\n"
	two := "x/b\t1\t1\nx/b\tTestB\t1\nx/c\t6\t6\nx/c\tTestNew\t1\nx/c\tTestTwo\t4\n"
	summary, err := verifyPlan(dir, "parallel", timingsDir(t, map[string]string{
		"parallel-1-of-2": one, "parallel-2-of-2": two, "solo-1-of-1": "x/s\t1\t1\n"}))
	if err != nil {
		t.Fatalf("a run as planned was refused: %v", err)
	}
	for _, says := range []string{"3 packages ran, 1 of them in 2 pieces", "5 top-level tests, each in exactly one shard",
		"x/c TestNew (shard 2, -skip)", "x/b TestB (shard 2, whole)"} {
		if !strings.Contains(summary, says) {
			t.Errorf("the summary does not say %q:\n%s", says, summary)
		}
	}

	for name, cc := range map[string]struct {
		legs map[string]string
		says string
	}{
		"a test its piece does not admit": {map[string]string{"parallel-1-of-2": one, "parallel-2-of-2": "x/b\t1\t1\nx/c\t6\t6\nx/c\tTestOne\t4\nx/c\tTestTwo\t4\n"},
			"shard 2 ran x/c TestOne, which its -skip does not admit"},
		"a package not dealt there": {map[string]string{"parallel-1-of-2": one, "parallel-2-of-2": "x/a\t1\t1\nx/b\t1\t1\nx/c\t6\t6\n"},
			"shard 2 ran x/a, which the plan did not deal it"},
		"a unit that never ran": {map[string]string{"parallel-1-of-2": one, "parallel-2-of-2": "x/b\t1\t1\n"},
			"shard 2 was dealt x/c (-skip) and timed nothing of it"},
		"the last shard missing":  {map[string]string{"parallel-1-of-2": one}, "the plan dealt 2 shards and 1 timed what they ran"},
		"the first shard missing": {map[string]string{"parallel-2-of-2": two}, "shard 1 of the parallel half handed on no timings"},
		"another deal's leg":      {map[string]string{"parallel-1-of-3": one}, "which the plan dealt into 2"},
	} {
		if _, err := verifyPlan(dir, "parallel", timingsDir(t, cc.legs)); err == nil || !strings.Contains(err.Error(), cc.says) {
			t.Errorf("%s: verify = %v, want an error saying %q", name, err, cc.says)
		}
	}
}

// VERIFY REFUSES A TEST TWO SHARDS RAN, whatever let it through: the plan's
// pieces are disjoint by construction, so this is the check behind that one.
func TestVerifyRefusesATestTwoShardsRan(t *testing.T) {
	t.Parallel()

	half := []string{"x/c"}
	shards := [][]unit{
		{{pkg: "x/c", flag: "-run", pattern: "^(?:TestOne|TestTwo)$", tests: []string{"TestOne"}}},
		{{pkg: "x/c", flag: "-skip", pattern: "^(?:TestOne)$", tests: []string{"TestOne"}}},
	}
	ran := []measurement{
		{packages: map[string]weight{"x/c": {}}, tests: map[string]map[string]float64{"x/c": {"TestTwo": 1}}},
		{packages: map[string]weight{"x/c": {}}, tests: map[string]map[string]float64{"x/c": {"TestTwo": 1}}},
	}
	if _, err := verify(half, shards, measurement{}, ran); err == nil || !strings.Contains(err.Error(), "x/c TestTwo ran in shards 1 and 2") {
		t.Errorf("verify = %v, want it to name the test two shards ran", err)
	}
}

// SIZE GIVES EVERY SUITE SHARDS OF ONE LENGTH, its measurement's longest
// floor: a parallel package's setup plus its longest test here, 400 s. The
// parallel half's 8,000 CPU-seconds at 3.2 busy CPUs is 2,500 s of shards,
// 7 of them; the solo half's 900 s of walls would be 3, and is 2, its
// packages; the dashboard's 500 s, 2. A suite the measurement does not time
// gets the most shards, a half no more than it has packages.
func TestSizeGivesEverySuiteShardsOfOneLength(t *testing.T) {
	t.Parallel()

	halves := map[string][]string{"parallel": {"x/a", "x/b"}, "solo": {"x/s", "x/t"}}
	packages := map[string]weight{"x/a": {wall: 500, cpu: 6000}, "x/b": {wall: 100, cpu: 2000},
		"x/s": {wall: 600, cpu: 60}, "x/t": {wall: 300, cpu: 30}}
	for i := range 8 {
		p := fmt.Sprintf("x/empty%d", i)
		halves["parallel"] = append(halves["parallel"], p)
		packages[p] = weight{}
	}
	m := measurement{
		packages: packages,
		tests: map[string]map[string]float64{"x/a": {"TestLong": 380, "TestShort": 100},
			"x/s": {"TestOne": 300, "TestTwo": 290}},
		runs: map[string]weight{"parallel": {wall: 1000, cpu: 3200}, "dashboard": {wall: 500, cpu: 900}},
	}
	got, why := size(halves, m)
	if want := map[string]int{"parallel": 7, "solo": 2, "dashboard": 2}; !maps.Equal(got, want) {
		t.Errorf("size = %v, want %v\n%s", got, want, why)
	}

	// x/s's floor (its 10 s of setup and its 300 s test) is under x/a's
	// 400 s, so the length is x/a's; the solo half's 900 s of walls is 3
	// shards of it, bounded by its 2 packages.
	if !strings.Contains(why, "solo: 900 s of work over shards of 400 s: 3") {
		t.Errorf("size did not size the solo half by its walls at the longest floor:\n%s", why)
	}

	// A shorter floor than minShardSeconds is raised to it.
	short := measurement{packages: map[string]weight{"x/a": {wall: 50, cpu: 400}, "x/b": {wall: 50, cpu: 400}},
		runs: map[string]weight{"parallel": {wall: 100, cpu: 400}}}
	two := map[string][]string{"parallel": {"x/a", "x/b"}, "solo": {"x/s", "x/t"}}
	if got, _ := size(two, short); got["parallel"] != 1 {
		t.Errorf("800 CPU-seconds at 4 busy CPUs over shards of %.0f s gave %d shards, want 1", minShardSeconds, got["parallel"])
	}

	// Nothing timed: the most, a half no more than its packages.
	got, _ = size(halves, measurement{})
	if want := map[string]int{"parallel": 10, "solo": 2, "dashboard": maxShards}; !maps.Equal(got, want) {
		t.Errorf("size of an empty measurement = %v, want %v", got, want)
	}
}

// THE PLAN IS WHAT EACH SHARD DEALS FOR ITSELF: a shard runs its own deal of
// the weights the plan hands on, and the aggregates hold what it ran against
// the plan's units, so the two may not differ by a unit. Both halves, each over
// the shards it was sized to, the parallel one with the slots it runs at, and
// neither by a test the package's files no longer declare.
func TestThePlanHoldsWhatEachShardDeals(t *testing.T) {
	t.Parallel()

	halves := map[string][]string{"solo": {"x/s", "x/t", "x/u"}}
	var weights strings.Builder
	for i := range 40 {
		p := fmt.Sprintf("x/p%02d", i*7%40)
		halves["parallel"] = append(halves["parallel"], p)
		fmt.Fprintf(&weights, "%s\t%d\t%d\n", p, 50+i*i, 40+i*i*2)
		for j := range 6 {
			fmt.Fprintf(&weights, "%s\tTest%d\t%d\n", p, j, 5+i*i/8)
		}
	}
	weights.WriteString("x/s\t700\t70\nx/s\tTestZero\t300\nx/s\tTestTwo\t300\nx/t\t400\t40\nx/gone\t3\t3\n-parallel\t1000\t3200\n-dashboard\t900\t900\n")
	dir := t.TempDir()
	tree := writeTree(t, t.TempDir(), map[string]string{"w.tsv": weights.String(),
		"s_test.go": "package s\n\nfunc TestTwo(t *testing.T) {}\n\nfunc TestThree(t *testing.T) {}\n"})
	from, files := tree+"/w.tsv", map[string][]string{"x/s": {tree + "/s_test.go"}}

	var log strings.Builder
	counts, err := planTo(dir, from, halves, files, 4, &log)
	if err != nil {
		t.Fatal(err)
	}
	m, err := loadWeights(from, files, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := size(halves, m); !maps.Equal(counts, want) || counts["parallel"] < 3 || counts["solo"] < 2 {
		t.Fatalf("the plan gives %v shards, want what size does, %v, several of each half", counts, want)
	}
	d, err := readPlan(dir)
	if err != nil {
		t.Fatal(err)
	}
	split := false
	for i, units := range d.shards["solo"] {
		for _, u := range units {
			if split = split || strings.Contains(u.pattern, "TestThree") || strings.Contains(u.pattern, "TestTwo"); strings.Contains(u.pattern, "TestZero") {
				t.Errorf("shard %d of the solo half is dealt TestZero, which x/s no longer declares: %v", i+1, u.args())
			}
		}
	}
	if !split {
		t.Error("the premise: no shard of the solo half is dealt x/s by test")
	}
	for half, at := range map[string]int{"parallel": 4, "solo": 1} {
		shards, err := dealHalf(half, halves[half], m, counts[half], at, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if len(d.shards[half]) != len(shards) {
			t.Fatalf("the plan holds %d shards of the %s half, want %d", len(d.shards[half]), half, len(shards))
		}
		for i, units := range shards {
			var want, got strings.Builder
			if err := errors.Join(printUnits(&want, units), printUnits(&got, d.shards[half][i])); err != nil {
				t.Fatal(err)
			}
			if got.String() != want.String() {
				t.Errorf("shard %d of the %s half: the plan holds\n%s\nand the shard deals itself\n%s", i+1, half, got.String(), want.String())
			}
			if says := fmt.Sprintf("shard %d/%d of the %s half: %d units", i+1, len(shards), half, len(units)); !strings.Contains(log.String(), says) {
				t.Errorf("the log does not say %q:\n%s", says, log.String())
			}
		}
		if want := slices.Sorted(slices.Values(halves[half])); !slices.Equal(d.halves[half], want) {
			t.Errorf("the plan lists %v as the %s half, want %v", d.halves[half], half, want)
		}
	}
	if handed, err := os.ReadFile(dir + "/test-weights.tsv"); err != nil || string(handed) != weights.String() {
		t.Errorf("the plan hands on other weights than it was dealt from (%v):\n%s", err, handed)
	}
}

// A SHARD IS NEVER DEALT A TEST THAT IS GONE, or one dealt nothing else has nothing to run, which fails
// it: the measurement is main's, and the branch has renamed, split or removed the test. Its seconds go
// with the tests the package has gained, or with it.
//
// Mutations, each red: deal by the measurement as it was read; take TestMain, a helper or an example for
// a test gained; leave the package its seconds where it gained none.
func TestATestThatIsGoneIsDealtToNoShard(t *testing.T) {
	t.Parallel()

	const p = "x/broker"
	m := measurement{packages: map[string]weight{p: {wall: 1000, cpu: 500}},
		tests: map[string]map[string]float64{p: {"TestLong": 600, "TestMid": 200, "ExampleShort": 150}}}
	const around = "package broker\n\nfunc TestMain(m *testing.M) {}\n\nfunc Testdata() {}\n\nfunc (r rig) TestRig() {}\n\nfunc ExampleNew() {}\n\n"
	test := func(names ...string) string {
		var b strings.Builder
		for _, n := range names {
			fmt.Fprintf(&b, "func %s(t *testing.T) {\n}\n\n", n)
		}
		return b.String()
	}
	for name, c := range map[string]struct {
		source string
		tests  map[string]float64
		left   weight
	}{
		"split in three": {test("TestLongA", "TestLongB", "FuzzLong"),
			map[string]float64{"TestLongA": 200, "TestLongB": 200, "FuzzLong": 200, "TestMid": 200, "ExampleShort": 150}, weight{1000, 500}},
		"removed": {"", map[string]float64{"TestMid": 200, "ExampleShort": 150}, weight{400, 200}},
		"kept beside new ones": {test("TestLong", "TestNew"),
			map[string]float64{"TestLong": 600, "TestMid": 200, "ExampleShort": 150}, weight{1000, 500}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := writeTree(t, t.TempDir(), map[string]string{"a_test.go": around + c.source, "b_test.go": test("TestMid", "ExampleShort")})
			now, err := m.current(map[string][]string{p: {dir + "/a_test.go", dir + "/b_test.go"}}, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(now.tests[p], c.tests) || now.packages[p] != c.left {
				t.Errorf("the package weighs %v by %v, want %v by %v", now.packages[p], now.tests[p], c.left, c.tests)
			}
			if m.tests[p]["TestLong"] != 600 || len(m.tests[p]) != 3 {
				t.Errorf("the measurement read is changed: %v", m.tests[p])
			}
			shards, err := dealHalf("solo", []string{p}, now, 2, 1, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			for i, units := range shards {
				for _, u := range units {
					for _, n := range u.tests {
						if _, stands := c.tests[n]; !stands {
							t.Errorf("shard %d is dealt %s, which is gone", i+1, n)
						}
					}
				}
			}
		})
	}
}

// A PLAN WITH NO MEASUREMENT IS STILL WHOLE: an empty file, which ci.yml hands
// on where main published none, deals by package count.
func TestAPlanWithoutAMeasurementDealsByPackageCount(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	halves := map[string][]string{"parallel": {"x/c", "x/a", "x/b"}, "solo": {"x/s"}}
	counts, err := planTo(dir, writeTree(t, t.TempDir(), map[string]string{"w.tsv": ""})+"/w.tsv", halves, nil, 4, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int{"parallel": 3, "solo": 1, "dashboard": maxShards}; !maps.Equal(counts, want) {
		t.Errorf("the plan gives %v shards, want %v", counts, want)
	}
	d, err := readPlan(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := packagesOf(d.shards["parallel"]), [][]string{{"x/c"}, {"x/a"}, {"x/b"}}; !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("the plan deals %v, want a package each in go list's order, %v", got, want)
	}
}
