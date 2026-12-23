//go:build linux || darwin

package procgroup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// processes is what a [Tally] asks of the system: Linux's /proc, macOS's calls, or
// a test's.
type processes interface {
	// marked is every process whose use can be told, and by pid the value of name
	// each was started with, where that is one of values.
	marked(name string, values map[string]bool) (scanned, map[int]string, error)
	// cpu and memory are what one of them uses ([Use]): nothing once it is gone,
	// which cpu says as false.
	cpu(pid int) (time.Duration, bool, error)
	memory(pid int) (int64, error)
	// inspect is [Inspect] of one of them.
	inspect(pid int) (Process, bool, error)
}

// uses is [Tally.Uses] on this system.
func (t *Tally) uses(ctx context.Context, values map[string]bool) (Use, map[string]Use, error) {
	sys, err := system()
	if err != nil {
		return Use{}, nil, err
	}
	return t.usesOf(ctx, sys, values)
}

// takes is how often a reading is taken at most while processes end as it is, each a
// longer pause after the one before, 31 ms of them in all: a reading takes a few
// milliseconds, and in a build of many short processes one ends in each.
const takes = 6

// saidWithin is how long a child of this process that has ended is given to be told of
// by its wait: that takes microseconds, or as long as a machine with no processor to
// spare needs to run the goroutine that waits, unless a process the child started holds
// its output open. A machine is read four times a minute, so this ends before the next.
const saidWithin = 5 * time.Second

var errHeldOpen = errors.New("procgroup: a child of this process has ended and its wait has not said what it " +
	"had: a process it started may hold its output open")

// usesOf is [Tally.Uses] on sys. A READING IS SHORT BY WHAT ENDED AS IT WAS TAKEN and
// never long, so it is taken again where something did, and the last of takes stands.
//
// HOW MANY ENDED AND HOW LONG A READING TOOK ARE NO FAILURE. One is a child that is not
// told of ([Tally.settled]): what it had is in this process's own count by then, and
// nothing says how much that is.
func (t *Tally) usesOf(ctx context.Context, sys processes, values map[string]bool) (Use, map[string]Use, error) {
	for taken, pause := 1, time.Millisecond; ; taken, pause = taken+1, 2*pause {
		so := t.standing()
		procs, marked, err := sys.marked(t.name, values)
		if err != nil {
			return Use{}, nil, err
		}
		// One that has exited and is not waited for yet has no environment left.
		for pid, child := range so.waiting {
			if values[child.value] {
				marked[pid] = child.value
			}
		}
		whose := procs.whose(t.self, marked)
		had, all, err := cpuOf(sys, procs, whose)
		if err != nil {
			return Use{}, nil, err
		}
		since, err := t.settled(ctx, sys)
		if err != nil {
			return Use{}, nil, err
		}
		if all && since.ended == so.ended || taken == takes {
			// What a child had that ended meanwhile may be in this process's count.
			so.all = since.all
			return sum(sys, whose, had, so, values)
		}
		time.Sleep(pause)
	}
}

// cpuOf is the CPU time of each of whose, by pid, and whether all of them were there
// to read. EACH IS READ BEFORE ITS CHILDREN, which are in its count once they have
// ended and been waited for: so one still there counts once, and one gone meanwhile
// may be in no count here and is never in two.
func cpuOf(sys processes, procs scanned, whose map[int]string) (map[int]time.Duration, bool, error) {
	above := make(map[int]int, len(whose))
	for pid := range whose {
		above[pid] = procs.above(pid)
	}
	had, all := make(map[int]time.Duration, len(whose)), true
	for _, pid := range slices.SortedFunc(maps.Keys(whose), func(a, b int) int { return cmp.Compare(above[a], above[b]) }) {
		spent, there, err := sys.cpu(pid)
		if err != nil {
			return nil, false, fmt.Errorf("procgroup: reading the CPU time of pid %d: %w", pid, err)
		}
		had[pid], all = spent, all && there
	}
	return had, all, nil
}

// standing is a [Tally] as it stood: each child it waits for, by pid, and what those
// it has waited for had.
type standing struct {
	waiting map[int]awaited
	ended   int
	all     time.Duration
	spent   map[string]time.Duration
}

func (t *Tally) standing() standing {
	t.mu.Lock()
	defer t.mu.Unlock()
	so := standing{waiting: make(map[int]awaited, len(t.waiting)), ended: t.ended, all: t.all, spent: maps.Clone(t.spent)}
	for process, child := range t.waiting {
		so.waiting[process.Pid] = child
	}
	return so
}

// settled is the tally once every child that has ended by now is told of by its wait:
// whatever this process's own count held of a child before the call is then in it.
// errHeldOpen is one that is not within saidWithin of being found ended.
func (t *Tally) settled(ctx context.Context, sys processes) (standing, error) {
	var ended []awaited
	for pid, child := range t.standing().waiting {
		switch _, there, err := sys.inspect(pid); {
		case err != nil:
			return standing{}, err
		case !there:
			ended = append(ended, child)
		}
	}
	ctx, cancel := context.WithTimeoutCause(ctx, saidWithin, errHeldOpen)
	defer cancel()
	for _, child := range ended {
		select {
		case <-child.said:
		case <-ctx.Done():
			return standing{}, context.Cause(ctx)
		}
	}
	return t.standing(), nil
}

// sum is what the processes of whose use, had their CPU time, and what the
// children waited for so far had, which is in this process's own count: moved to
// the value each was started with, where that is one of values.
func sum(sys processes, whose map[int]string, had map[int]time.Duration, so standing, values map[string]bool) (Use,
	map[string]Use, error) {

	by := map[string]Use{}
	for pid, value := range whose {
		held, err := sys.memory(pid)
		if err != nil {
			return Use{}, nil, fmt.Errorf("procgroup: reading the memory of pid %d: %w", pid, err)
		}
		u := by[value]
		by[value] = Use{CPU: u.CPU + had[pid], Memory: u.Memory + held}
	}
	own := by[""]
	delete(by, "")
	own.CPU = max(0, own.CPU-so.all)
	for value, spent := range so.spent {
		if values[value] {
			u := by[value]
			by[value] = Use{CPU: u.CPU + spent, Memory: u.Memory}
		}
	}
	return own, by, nil
}

// whose is what each process counts for, by pid: its value of marked, or its
// nearest ancestor's, "" for self and what that started for itself; and none for
// one that is neither's.
func (s scanned) whose(self int, marked map[int]string) map[int]string {
	out := map[int]string{}
	for pid := range s {
		if value, counts := s.countsFor(pid, self, marked); counts {
			out[pid] = value
		}
	}
	return out
}

// above is how many processes of the table are above pid, in as many steps as it has
// processes: one read while it changed can name two each other's parent.
func (s scanned) above(pid int) int {
	n := 0
	for range s {
		p, held := s[pid]
		if !held {
			break
		}
		pid, n = p.Parent, n+1
	}
	return n
}

// countsFor is the value pid counts for, "" for self's own, and false where it
// is neither, in as many steps as above.
func (s scanned) countsFor(pid, self int, marked map[int]string) (string, bool) {
	for range s {
		if value, is := marked[pid]; is {
			return value, true
		}
		if pid == self {
			return "", true
		}
		p, held := s[pid]
		if !held {
			return "", false
		}
		pid = p.Parent
	}
	return "", false
}

// valueIn is name's value in env, an environment as a process's memory holds it
// ([envEntry]), and "" for none.
func valueIn(env []string, name string) string {
	for i, word := range env {
		if value, is := strings.CutPrefix(word, name+"="); is {
			return value
		}
		if word == name && i+1 < len(env) {
			return env[i+1]
		}
	}
	return ""
}
