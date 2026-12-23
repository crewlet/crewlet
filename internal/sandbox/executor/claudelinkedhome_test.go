package executor_test

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A CLAUDE CODE RUN STARTS ONLY WHERE THE HOME'S `.claude` REALLY LIES IN THE
// BOX'S HOME, in a box of every backend: linked out, or behind a link to nothing,
// neither the question a launch may ask first nor the launch itself writes a byte
// in the home or where the link leads, a link standing there and what it leads to
// included, and each names the directory. An absolute link that stays in the home
// is no reason.
//
// Mutations, each red: ask the home of the question alone, or of the launch
// alone; ask it after the launch's clear; pass over a link that leads out, or one
// that leads nowhere; refuse every link.
func TestAClaudeRunStartsOnlyWhereItsDirectoryLiesInTheHome(t *testing.T) {
	backends := homeBackends(t)
	t.Parallel()
	for _, b := range backends {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			c := newLinkedCase(t, executor.ClaudeCodeName, b, b.box(t))
			home := c.box.Home()
			dir, stream := executor.PathsFor(c.box).ClaudeConfigDir(), executor.PathsFor(c.box).Stream()
			row := linkedEntry{entry: ".claude", file: "CLAUDE.md", own: "Mine.\n"}
			// THE CASE THAT STARTS A RUN IS LAST: the cases share the box, and a run's
			// script still clears up behind the exit code that ends it.
			for _, tc := range []struct {
				name   string
				to     linkPlace
				gone   bool // nothing stands where the link leads
				linked bool // a file of the directory is itself a link
				says   string
			}{
				{name: "linked out", to: linkPlace{c.dotfiles(t, false), false}, says: " leads out of the box's home"},
				{name: "linked out, a link in it", to: linkPlace{c.dotfiles(t, false), false}, linked: true,
					says: " leads out of the box's home"},
				{name: "a link out to nothing", to: linkPlace{c.dotfiles(t, false), false}, gone: true,
					says: " is a link the box cannot follow"},
				{name: "a link in it to nothing", to: linkPlace{c.dotfiles(t, true), true}, gone: true,
					says: " is a link the box cannot follow"},
				{name: "an absolute link in it", to: linkPlace{c.dotfiles(t, true), false}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					target := c.link(t, []linkedEntry{row}, tc.to.all)[0].target
					plantFile(t, filepath.Join(target, "settings.json"), "{\"theme\": \"dark\"}\n")
					if tc.gone {
						if err := os.RemoveAll(target); err != nil {
							t.Fatal(err)
						}
					}
					further := t.TempDir()
					if tc.linked {
						plantFile(t, filepath.Join(further, "state.json"), "{\"numStartups\": 3}\n")
						if err := os.Symlink(filepath.Join(further, "state.json"), filepath.Join(target, ".claude.json")); err != nil {
							t.Fatal(err)
						}
					}
					plantFile(t, stream, "an earlier run's\n") // which a launch's clear removes
					ask := func() error {
						_, err := c.run.ReadBoxPoint(t.Context(), c.box, sandbox.PointAsk{Release: "2.1.322"})
						return err
					}
					if tc.says == "" {
						if err := ask(); err != nil {
							t.Errorf("the question: %v", err)
						}
						c.ended(t, "the launch", c.run, c.req)
						return
					}
					start := func() error {
						_, err := c.run.Start(t.Context(), c.box, c.req)
						return err
					}
					dirs := []string{home, target, further}
					stood := map[string]map[string]string{}
					for _, at := range dirs {
						stood[at] = standsUnder(t, at, at != home)
					}
					for _, step := range []struct {
						name string
						do   func() error
					}{{"the question", ask}, {"the launch", start}} {
						if err := step.do(); err == nil || !strings.Contains(err.Error(), dir+tc.says) {
							t.Errorf("%s answers %v, want it refused with %q", step.name, err, dir+tc.says)
						}
						for _, at := range dirs {
							if now := standsUnder(t, at, at != home); !maps.Equal(now, stood[at]) {
								t.Errorf("%s, refused, changed %s: %.2000s", step.name, at, changedBelow(stood[at], now))
							}
						}
					}
				})
			}
		})
	}
}

// standsUnder is what stands below dir, by path: a file's mode and bytes, a link's
// text, another entry's mode, and with times when each last changed; nothing where
// dir does not stand.
func standsUnder(t *testing.T, dir string, times bool) map[string]string {
	t.Helper()
	out := map[string]string{}
	if _, err := os.Lstat(dir); os.IsNotExist(err) {
		return out
	}
	if err := filepath.WalkDir(dir, func(at string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		about := ""
		switch {
		case d.Type().IsRegular():
			raw, readErr := os.ReadFile(at) //nolint:gosec // the case's own files
			about, err = string(raw), readErr
		case d.Type()&fs.ModeSymlink != 0:
			about, err = os.Readlink(at)
		}
		if out[at] = info.Mode().String() + " " + about; times {
			out[at] += " " + info.ModTime().String()
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// changedBelow names each path that [standsUnder] reads differently in now than
// in before, with both.
func changedBelow(before, now map[string]string) string {
	var out strings.Builder
	for at, was := range before {
		if is, ok := now[at]; !ok || is != was {
			fmt.Fprintf(&out, "%s was %.200q, is %.200q; ", at, was, is)
		}
	}
	for at, is := range now {
		if _, ok := before[at]; !ok {
			fmt.Fprintf(&out, "%s is new, %.200q; ", at, is)
		}
	}
	return out.String()
}
