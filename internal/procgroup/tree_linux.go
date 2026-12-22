package procgroup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
)

// Children is this process's own living children, from the kernel's list of
// each of its threads': a few small reads, where [Under] reads every process's
// record.
//
// SOME OF WHAT IS BELOW A CHILD SUBREAPER, FAST: every orphan is handed to it,
// so where each process of a chain starts the next and exits, the one running
// is its child. Never all of it: what has a living parent is not here, and a
// child that comes or goes while the list is read can be missed. A kernel built
// without the list (CONFIG_PROC_CHILDREN) names nobody.
func Children() ([]Running, error) {
	const threads = "/proc/self/task"
	entries, err := os.ReadDir(threads)
	if err != nil {
		return nil, fmt.Errorf("listing this process's threads: %w", err)
	}
	var out []Running
	for _, thread := range entries {
		raw, err := os.ReadFile(threads + "/" + thread.Name() + "/children")
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNoProcess) {
			// The thread has ended, its children another's, or there is no list.
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("listing this process's children: %w", err)
		}
		for name := range strings.FieldsSeq(string(raw)) {
			pid, err := strconv.Atoi(name)
			if err != nil {
				return nil, fmt.Errorf("listing this process's children: %q is not a process id", name)
			}
			p, found, err := inspect(pid)
			if err != nil {
				return nil, fmt.Errorf("reading the kernel's record of pid %d: %w", pid, err)
			}
			if found && !p.Zombie && addressable(pid) {
				out = append(out, Running{PID: pid, Start: p.Start})
			}
		}
	}
	return out, nil
}

// Under is every living process that descends from root, root itself left
// out: its children, theirs, and every orphan of those the kernel gave back to
// root because it is a child subreaper. A process that left root's group or
// session is still listed; an orphan that went to init is not. Nothing is under
// a root that has ended: its pid may be a stranger's by the listing.
func Under(root Running) ([]Running, error) { return procfs.under(root) }

// WithEnv is every living process of this user that was started with entry, a
// whole NAME=value, in its environment, and everything that descends from one.
//
// THE ENVIRONMENT IT WAS STARTED WITH, as its memory holds it: a process that
// cleared it for its children, or wrote over its own, is not found by it, save
// a shell importing it. An entry whose value is empty or holds '=' is refused
// ([ErrAmbiguousEntry]), as no reading tells it from two variables.
func WithEnv(entry string) ([]Running, error) { return procfs.withEnv(entry) }
