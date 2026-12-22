package procgroup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
)

// childPIDs is the pids of this process's children, from the kernel's list of
// each of its threads': a few small reads, which hide nobody. hidepid is a check
// on a pid's own files (proc_pid_permission); the list has none
// (get_children_pid, read in Linux 6.12).
func childPIDs() ([]int, error) {
	const threads = "/proc/self/task"
	entries, err := os.ReadDir(threads)
	if err != nil {
		return nil, err
	}
	var out []int
	for _, thread := range entries {
		raw, err := os.ReadFile(threads + "/" + thread.Name() + "/children")
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNoProcess) {
			// The thread has ended, its children another's, or there is no list.
			continue
		}
		if err != nil {
			return nil, err
		}
		for name := range strings.FieldsSeq(string(raw)) {
			pid, err := strconv.Atoi(name)
			if err != nil {
				return nil, fmt.Errorf("%q is not a process id", name)
			}
			out = append(out, pid)
		}
	}
	return out, nil
}

// Children is this process's own living children, one that /proc hides named
// [Hidden], where [Descendants] reads every process's record.
//
// SOME OF WHAT IS BELOW A CHILD SUBREAPER, FAST: every orphan is handed to it,
// so where each process of a chain starts the next and exits, the one running
// is its child. Never all of it: what has a living parent is not here, and a
// child that comes or goes while the list is read can be missed. A kernel built
// without the list (CONFIG_PROC_CHILDREN) names nobody.
func Children() ([]Listed, error) { return procfs.own() }

// hides is [procTable.hides].
func hides(pid int) (bool, error) { return procfs.hides(pid) }

// Descendants is every living process that descends from this one, as [Under]
// lists them, and its children that /proc hides ([Children]), with what those
// started.
func Descendants() ([]Listed, error) { return procfs.descendants() }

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

// WithEnvBeside is [WithEnv] without beside and all that descends from it, which
// it adds to beside: one reading of the table, however many those are.
func WithEnvBeside(entry string, beside map[Running]bool) ([]Running, error) {
	return procfs.withEnvBeside(entry, beside)
}
