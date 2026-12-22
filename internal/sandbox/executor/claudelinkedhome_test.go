package executor_test

import (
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
// BOX'S HOME: linked out, or behind a link to nothing, neither the question a
// launch may ask first nor the launch itself starts Claude Code or changes
// anything in the home or where the link leads, and each names the directory. A
// relative link that stays in the home is no reason.
//
// Mutations, each red: ask the home of the question alone, or of the launch
// alone; ask it after the launch's clear; pass over a link that leads out, or one
// that leads nowhere; refuse every link.
func TestAClaudeRunStartsOnlyWhereItsDirectoryLiesInTheHome(t *testing.T) {
	t.Parallel()
	const out, nowhere = " leads out of the box's home", " is a link the box cannot follow"
	for name, tc := range map[string]struct {
		inHome bool // the link leads to a directory in the home
		gone   bool // nothing stands where the link leads
		linked bool // a file of the directory is itself a link
		says   string
	}{
		"linked out":               {says: out},
		"linked out, a link in it": {linked: true, says: out},
		"a link out to nothing":    {gone: true, says: nowhere},
		"a link in it to nothing":  {inHome: true, gone: true, says: nowhere},
		"a link in it":             {inHome: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// link puts `.claude` of box behind the case's link, and answers the
			// directories outside the home.
			link := func(box sandbox.Sandbox) []string {
				outside, further := t.TempDir(), t.TempDir()
				target := filepath.Join(outside, "claude")
				leads := target
				if tc.inHome {
					leads = filepath.Join("dotfiles", "claude")
					target = filepath.Join(box.Home(), leads)
				}
				plantFile(t, filepath.Join(target, "CLAUDE.md"), "Mine.\n")
				if tc.linked {
					plantFile(t, filepath.Join(further, "state.json"), "{\"numStartups\": 3}\n")
					if err := os.Symlink(filepath.Join(further, "state.json"), filepath.Join(target, ".claude.json")); err != nil {
						t.Fatal(err)
					}
				}
				if tc.gone {
					if err := os.RemoveAll(target); err != nil {
						t.Fatal(err)
					}
				}
				dir := executor.PathsFor(box).ClaudeConfigDir()
				if err := os.RemoveAll(dir); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(leads, dir); err != nil {
					t.Fatal(err)
				}
				return []string{outside, further}
			}
			runner, box := claudePointBox(t, `{"autoCompactThreshold":167000,"isAutoCompactEnabled":true}`, `{"effective":{}}`)
			dirs := append(link(box), box.Home())
			ask := func() error {
				_, err := runner.ReadBoxPoint(t.Context(), box, sandbox.PointAsk{Release: "2.1.322"})
				return err
			}
			if tc.says == "" {
				if err := ask(); err != nil {
					t.Errorf("the question: %v", err)
				}
				started, b := creditBoxes[executor.ClaudeCodeName](t)
				link(b)
				if err := b.WriteFile(t.Context(), b.Home()+"/scenario.sh", []byte(":\n")); err != nil {
					t.Fatal(err)
				}
				runToEnd(t, started, b, sandbox.RunRequest{Brief: "go"})
				return
			}
			plantFile(t, executor.PathsFor(box).Stream(), "an earlier run's\n") // which a launch's clear removes
			stood := map[string]map[string]string{}
			for _, at := range dirs {
				stood[at] = standsUnder(t, at)
			}
			for _, step := range []struct {
				name string
				do   func() error
			}{{"the question", ask}, {"the launch", func() error {
				_, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go"})
				return err
			}}} {
				want := executor.PathsFor(box).ClaudeConfigDir() + tc.says
				if err := step.do(); err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%s answers %v, want it refused with %q", step.name, err, want)
				}
				// The stand-in's arguments, kept in the home, would be a change there.
				for _, at := range dirs {
					if now := standsUnder(t, at); !maps.Equal(now, stood[at]) {
						t.Errorf("%s, refused, changed %s:\n%.2000q\nwant\n%.2000q", step.name, at, now, stood[at])
					}
				}
			}
		})
	}
}

// standsUnder is what stands in dir and below, by path: each entry's mode and
// when it last changed, with a file's bytes and a link's text.
func standsUnder(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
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
		out[at] = info.Mode().String() + " " + info.ModTime().String() + " " + about
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}
