// Command lintshare prints one share of the module's packages, a directory a
// line relative to the module root, so that CI lints the module in several
// jobs side by side.
//
//	go run ./internal/sourcetree/lintshare 1/2
//
// # Every package is in exactly one share
//
// The packages are what `go list ./...` answers, which is what
// `golangci-lint run` lints when it is given none, dealt heaviest first, each
// to the lightest share so far. A share is a function of the tree alone, so
// jobs that each ask for their own agree without handing anything on, and
// each checks the WHOLE deal before it prints its own part ([held]): a package
// left out would be linted by nobody, and every job would still be green.
//
// # A package's weight is its Go source
//
// Its files' bytes, its tests' among them. Two halves dealt so took 251 and
// 233 seconds to compile and lint after a one-commit change, and 325 and 293
// after one in a package nearly all import (2026-12-24). It needs no
// measurement kept anywhere, which the suite's deal does
// ([github.com/crewlet/crewlet/internal/solo/partition]), because no one
// package is a large part of a share.
//
// No finding is lost between the shares: the linter analyses a package, its
// test variants among them, and reads only facts of what the package imports,
// which it computes in whichever share needs them.
package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "lintshare:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 1 {
		return errors.New("give one share, as I/N: 1/2 is the first of two")
	}
	i, n, err := parse(args[0])
	if err != nil {
		return err
	}
	dirs, err := packages("go", ".")
	if err != nil {
		return err
	}
	shares, err := deal(".", dirs, n)
	if err != nil {
		return err
	}
	for _, dir := range shares[i-1] {
		fmt.Println(dir)
	}
	return nil
}

// parse reads a share, I/N.
func parse(s string) (i, n int, err error) {
	left, right, ok := strings.Cut(s, "/")
	i, errI := strconv.Atoi(left)
	n, errN := strconv.Atoi(right)
	if !ok || errI != nil || errN != nil || i < 1 || i > n {
		return 0, 0, fmt.Errorf("%q is no share: give I/N with I from 1 to N", s)
	}
	return i, n, nil
}

// packages is the directory of every package `go list ./...` answers in the
// module rooted at root, relative to it.
func packages(goCmd, root string) ([]string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(context.Background(), goCmd, "list", "-f", "{{.Module.Dir}}\t{{.Dir}}", "./...") //nolint:gosec // the go command
	cmd.Dir = abs
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list ./...: %w\n%s", err, stderr.String())
	}
	var dirs []string
	for line := range strings.Lines(string(out)) {
		module, dir, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		rel, err := filepath.Rel(module, dir)
		if err != nil {
			return nil, err
		}
		if rel = filepath.ToSlash(rel); rel != "." {
			rel = "./" + rel
		}
		dirs = append(dirs, rel)
	}
	return dirs, nil
}

// deal deals dirs into n shares, heaviest first, each to the lightest share so
// far, and answers them only where they hold every one of dirs once ([held]).
func deal(root string, dirs []string, n int) ([][]string, error) {
	type weighed struct {
		dir   string
		bytes int64
	}
	all := make([]weighed, 0, len(dirs))
	for _, dir := range dirs {
		w, err := weight(filepath.Join(root, filepath.FromSlash(dir)))
		if err != nil {
			return nil, err
		}
		all = append(all, weighed{dir, w})
	}
	slices.SortFunc(all, func(a, b weighed) int {
		return cmp.Or(cmp.Compare(b.bytes, a.bytes), cmp.Compare(a.dir, b.dir))
	})
	shares, loads := make([][]string, n), make([]int64, n)
	for _, p := range all {
		lightest := 0
		for i, load := range loads {
			if load < loads[lightest] {
				lightest = i
			}
		}
		shares[lightest] = append(shares[lightest], p.dir)
		loads[lightest] += p.bytes
	}
	if err := held(dirs, shares); err != nil {
		return nil, err
	}
	return shares, nil
}

// weight is the bytes of the Go files in dir.
func weight(dir string) (int64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return 0, err
		}
		total += info.Size()
	}
	return total, nil
}

// held is an error unless shares hold every one of dirs exactly once, nothing
// else, and none is empty: the linter given no package lints the whole module.
func held(dirs []string, shares [][]string) error {
	if len(dirs) == 0 {
		return errors.New("go list ./... names no package, so there is nothing to lint")
	}
	in := map[string]int{}
	for i, share := range shares {
		if len(share) == 0 {
			return fmt.Errorf("share %d/%d holds no package: ask for fewer shares", i+1, len(shares))
		}
		for _, dir := range share {
			if first, ok := in[dir]; ok {
				return fmt.Errorf("%s is in shares %d and %d of %d", dir, first, i+1, len(shares))
			}
			in[dir] = i + 1
		}
	}
	for _, dir := range dirs {
		if in[dir] == 0 {
			return fmt.Errorf("%s is in no share, so nothing would lint it", dir)
		}
		delete(in, dir)
	}
	for dir := range in {
		return fmt.Errorf("%s is in a share, and go list ./... names no such package", dir)
	}
	return nil
}
