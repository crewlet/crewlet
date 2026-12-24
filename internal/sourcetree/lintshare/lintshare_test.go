package main

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// THIS MODULE'S SHARES ARE `go list ./...`, EACH PACKAGE ONCE, and near enough
// equal that side by side they halve the wait. Dealt twice they are the same,
// since each lint job deals them for itself.
//
// Mutation: drop a package from what is dealt, or deal by the go command's own
// order with no weight, and a half is short of a package or far heavier.
func TestThisModulesHalvesHoldEveryPackageOnce(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	dirs, err := packages(cmp.Or(os.Getenv("CREWLET_GO"), "go"), root)
	if err != nil {
		t.Fatal(err)
	}
	shares, err := deal(root, dirs, 2)
	if err != nil {
		t.Fatal(err)
	}
	all := slices.Concat(shares...)
	slices.Sort(all)
	want := slices.Sorted(slices.Values(dirs))
	if !slices.Equal(all, want) {
		t.Errorf("the halves hold %d packages, not the %d of go list ./...", len(all), len(want))
	}
	if !slices.Contains(all, "./internal/sourcetree/lintshare") {
		t.Error("the halves do not hold this package, so what go list answered is not the module")
	}
	var loads [2]int64
	for i, share := range shares {
		for _, dir := range share {
			w, err := weight(filepath.Join(root, dir))
			if err != nil {
				t.Fatal(err)
			}
			loads[i] += w
		}
	}
	if light, heavy := min(loads[0], loads[1]), max(loads[0], loads[1]); heavy-light > heavy/20 {
		t.Errorf("the halves weigh %d and %d bytes, over a twentieth apart", loads[0], loads[1])
	}
	slices.Reverse(dirs)
	again, err := deal(root, dirs, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(shares, again, slices.Equal) {
		t.Error("the same packages listed in another order are dealt otherwise")
	}
}

// A DEAL THAT LEAVES A PACKAGE OUT, OR HOLDS ONE TWICE, IS REFUSED, naming it:
// a new package nobody dealt would be linted by no job with every job green.
// So is an empty share, for which the linter would lint the whole module, and
// a package go list does not name.
//
// Mutation: let any one of the four pass in [held].
func TestADealThatIsNotEveryPackageOnceIsRefused(t *testing.T) {
	t.Parallel()
	dirs := []string{"./a", "./b", "./new"}
	if err := held(dirs, [][]string{{"./a", "./new"}, {"./b"}}); err != nil {
		t.Fatalf("each package once is refused: %v", err)
	}
	for _, tc := range []struct {
		name   string
		dirs   []string
		shares [][]string
		says   string
	}{
		{"a new package nobody dealt", dirs, [][]string{{"./a"}, {"./b"}}, "./new is in no share"},
		{"a package in both", dirs, [][]string{{"./a", "./new"}, {"./b", "./new"}}, "./new is in shares 1 and 2"},
		{"a package twice in one", dirs, [][]string{{"./a", "./new", "./a"}, {"./b"}}, "./a is in shares 1 and 1"},
		{"a share of nothing", dirs, [][]string{{"./a", "./b", "./new"}, nil}, "share 2/2 holds no package"},
		{"a package that is gone", dirs[:2], [][]string{{"./a", "./new"}, {"./b"}}, "./new is in a share and is no package"},
		{"no package at all", nil, [][]string{nil, nil}, "names no package"},
	} {
		if err := held(tc.dirs, tc.shares); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: %v, want an error saying %q", tc.name, err, tc.says)
		}
	}
}

// ONLY A SHARE IS READ AS ONE: a job asking for a share there is none of
// fails, rather than linting nothing or another job's part.
func TestOnlyAShareIsReadAsOne(t *testing.T) {
	t.Parallel()
	if i, n, err := parse("2/3"); i != 2 || n != 3 || err != nil {
		t.Errorf("2/3 is read as %d of %d, %v", i, n, err)
	}
	for _, s := range []string{"", "1", "0/2", "3/2", "1/0", "-1/2", "a/2", "1/2/3", "1/ 2"} {
		if i, n, err := parse(s); err == nil {
			t.Errorf("%q is read as %d of %d, want it refused", s, i, n)
		}
	}
}
