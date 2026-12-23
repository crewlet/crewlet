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

// A CLAUDE CODE RUN OVER A `.claude` LINKED OUT OF THE HOME NEEDS A RELEASE THAT
// KEEPS ITS SIGN-IN THERE, in a box of every backend: an older one, or a link to
// nothing, refuses the question a launch may ask first and the launch itself, each
// naming the directory and neither writing a byte in the home or where the link
// leads, a link standing there and what it leads to included. A release that
// cannot be read is no reason, and neither is an older one over a link that stays
// in the home.
//
// Mutations, each red: ask it of the question alone, or of the launch alone; ask
// it after the launch's clear; pass over an older release, or a link that leads
// nowhere; refuse a release it cannot read; ask the release of every home.
func TestAClaudeRunOverALinkedDirectoryNeedsAReleaseThatSignsInThere(t *testing.T) {
	backends := homeBackends(t)
	t.Parallel()
	const old, printed = "2.1.143 (Claude Code)", `echo '2.1.322 (Claude Code)'; exit 0`
	for _, b := range backends {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name   string
				in     bool // the link stays in the home, by an absolute path
				gone   bool // nothing stands where the link leads
				linked bool // a file of the directory is itself a link
				prints string
				exit   int
				says   string
			}{
				{name: "an older release", prints: old, says: " leads out of the box's home, and this box runs Claude Code " +
					"2.1.143, older than 2.1.144"},
				{name: "an older release, a link in it", prints: old, linked: true, says: " leads out of the box's home, and"},
				{name: "a link out to nothing", gone: true, prints: "2.1.322 (Claude Code)", says: " is a link the box cannot follow"},
				{name: "a link in it to nothing", in: true, gone: true, prints: "2.1.322 (Claude Code)",
					says: " is a link the box cannot follow"},
				{name: "the oldest release", prints: "2.1.144 (Claude Code)"},
				{name: "no release this reads", prints: "Claude Code, built from source"},
				{name: "no release at all", exit: 3},
				{name: "an older release in the home", in: true, prints: old},
			} {
				t.Run(tc.name, func(t *testing.T) {
					c := newLinkedCase(t, executor.ClaudeCodeName, b, b.box(t))
					home, paths := c.box.Home(), executor.PathsFor(c.box)
					bin := paths.BinDir() + "/claude"
					stand := hostFile(t, bin)
					if strings.Count(stand, printed) != 1 {
						t.Fatal("the stand-in prints its release otherwise, so no case sets one")
					}
					writeBoxStandIn(t, c.box, bin, strings.Replace(stand, printed,
						fmt.Sprintf("echo '%s'; exit %d", tc.prints, tc.exit), 1))
					row := linkedEntry{entry: ".claude", file: "CLAUDE.md", own: "Mine.\n"}
					target := c.link(t, []linkedEntry{row}, linkPlace{c.dotfiles(t, tc.in), false}.all)[0].target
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
					plantFile(t, paths.Stream(), "an earlier run's\n") // which a launch's clear removes
					ask := func() error {
						_, err := c.run.ReadBoxPoint(t.Context(), c.box, sandbox.PointAsk{Release: "2.1.322"})
						return err
					}
					if tc.says == "" {
						if err := ask(); err != nil {
							t.Errorf("the question: %v", err)
						}
						seen := filepath.Join(home, linkedDir, "seen")
						if err := os.RemoveAll(seen); err != nil {
							t.Fatal(err)
						}
						c.ended(t, "the launch", c.run, sandbox.RunRequest{Brief: "work", Placement: c.req.Placement})
						if _, err := os.Stat(seen); err != nil {
							t.Errorf("the launch started no harness (%v): %s", err, hostFile(t, paths.Err()))
						}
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
						if err := step.do(); err == nil || !strings.Contains(err.Error(), paths.ClaudeConfigDir()+tc.says) {
							t.Errorf("%s answers %v, want it refused with %q", step.name, err, paths.ClaudeConfigDir()+tc.says)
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

// A RUN THAT ENDS AS NOT SIGNED IN OVER A LINKED DIRECTORY'S SIGN-IN SAYS SO ON ITS
// ERROR STREAM, naming its release, where a person reads why it failed.
//
// Mutation, red: leave the end's part out of the run's script.
func TestAClaudeRunNotSignedInOverALinkedDirectorySaysWhy(t *testing.T) {
	t.Parallel()
	runner, box := realBox(t)
	p, linked := executor.PathsFor(box), t.TempDir()
	writeBoxStandIn(t, box, p.BinDir()+"/claude", `#!/bin/sh
case "$1" in --version) echo '2.1.330 (Claude Code)'; exit 0;; esac
echo '{"type":"result","subtype":"success","is_error":true,"result":"Not logged in · Please run /login"}'
exit 1
`)
	plantFile(t, filepath.Join(linked, ".credentials.json"), `{"claudeAiOauth":{"accessToken":"sk-ant-placeholder"}}`)
	if err := os.Symlink(linked, p.ClaudeConfigDir()); err != nil {
		t.Fatal(err)
	}
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go"})
	want := "crewlet: Claude Code 2.1.330 did not take the sign-in in " + p.ClaudeConfigDir() + ","
	if said := boxFile(t, box, p.Err()); res.Success || !strings.Contains(said, want) {
		t.Errorf("the run ended with success %v and says %q, want a failure and %q", res.Success, said, want)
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
