package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// WHAT A SUB-AGENT IN A BRANCHED WORKSPACE WORKS WITH. Antigravity CLI gives one a copy of
// each of its parent's workspaces, the run directory and the box's home among them, and
// keeps them once its run ends (measured on 1.5.30 and 1.6.4). A sub-agent of a type its
// agent defined loads its hooks, rules, skills and MCP servers off the copy alone, and a
// later run's agent may give it more to do: it would then run the earlier run's hooks,
// start its servers again and miss the later one's. No link in the run directory does in
// place of a copy: agy loads nothing through one that leads out of a workspace (measured).

// agyLoaded is the part of the run directory agy loads, which each copy of it holds too.
var agyLoaded = []string{".agents", "AGENTS.md"}

// runAgyCopies has every copy of the run directory (-run) that agy gave a sub-agent of the
// conversation -thread hold what the run directory does: its files as a run starts, and
// none once the run is over and the directory gone, the run's token among them. A copy of
// the home loses the run's own directory in it, whose files hold that token too. ITS OWN
// CONVERSATION'S ALONE, since boxes may share agy's directory through a link.
func runAgyCopies(_ context.Context, f flags, _ io.Reader, _, stderr io.Writer, _ func(string) string) int {
	if f.state == "" || f.dir == "" || f.run == "" || !agyPlainID.MatchString(f.thread) {
		fmt.Fprintln(stderr, "notehelper: agy-copies takes -state, the run's state directory, -dir, Antigravity CLI's conversations, -run, the run directory, and -thread, the run's conversation")
		return exitUsage
	}
	copies := agyCopies{run: f.run, state: f.state, brain: f.dir}
	if err := copies.under(f.thread, map[string]bool{}); err != nil {
		fmt.Fprintf(stderr, "notehelper: the workspaces Antigravity CLI copied for its sub-agents could not be brought up to the run: %v\n", err)
		return exitError
	}
	return exitDone
}

// agyCopies is the copies agy keeps beside its brain, a directory for each conversation
// whose agent branched a workspace, and in it one for each workspace, its name ending in the
// workspace's own: of run, the run directory, and of the home that holds state, the run's
// state directory, in the run's own.
type agyCopies struct{ run, state, brain string }

// under brings up the copies made for the sub-agents of the conversation id, and of every
// one of theirs, but one in past.
func (c agyCopies) under(id string, past map[string]bool) error {
	if past[id] {
		return nil
	}
	past[id] = true
	dir := filepath.Join(filepath.Dir(c.brain), "worktrees", id)
	copies, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		err = nil // it branched none
	}
	for _, d := range copies {
		if d.IsDir() {
			err = errors.Join(err, c.bring(filepath.Join(dir, d.Name())))
		}
	}
	children, cerr := agyKept(c.brain, id).children()
	err = errors.Join(err, cerr)
	for _, child := range children {
		err = errors.Join(err, c.under(child.id, past))
	}
	return err
}

// bring has the copy at hold of the run what it is to. A CHECKOUT'S KEEPS ITS OWN `.crewlet`,
// where a repository's checks are defined: the home's alone holds a run's state in one.
func (c agyCopies) bring(at string) error {
	if strings.HasSuffix(at, "-"+filepath.Base(c.run)) {
		return c.lay(at)
	}
	own := filepath.Join(at, filepath.Base(filepath.Dir(c.state)))
	_, err := os.Lstat(filepath.Join(own, filepath.Base(c.state)))
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		return nil // no run's state in it
	case err != nil:
		return err
	}
	return os.RemoveAll(own)
}

// lay has at, a copy of the run directory, hold what it does of [agyLoaded], nothing of it
// where the run directory is gone.
func (c agyCopies) lay(at string) error {
	for _, name := range agyLoaded {
		if err := os.RemoveAll(filepath.Join(at, name)); err != nil {
			return err
		}
	}
	if _, err := os.Lstat(c.run); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	for _, name := range agyLoaded {
		err := filepath.WalkDir(filepath.Join(c.run, name), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(c.run, path)
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if d.IsDir() {
				return os.Mkdir(filepath.Join(at, rel), info.Mode().Perm()|0o700)
			}
			return copyFile(copyItem{rel: rel, real: path, info: info, perm: info.Mode().Perm(), size: info.Size()},
				filepath.Join(at, rel))
		})
		if err != nil {
			return err
		}
	}
	return nil
}
