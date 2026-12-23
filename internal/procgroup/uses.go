//go:build linux || darwin

package procgroup

import (
	"cmp"
	"context"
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

// settleWait is how long a reading is taken again for while processes below this
// one's children end as it is, and the longest pause before the next: a reading takes
// a few milliseconds, so one taken again and again costs a tenth of a processor.
const settleWait = 50 * time.Millisecond

// usesOf is [Tally.Uses] on sys. Where processes ended through every reading of
// settleWait, as in a build of many short ones, the last stands and is SHORT, never
// long, by what ended as it was taken. One a child of this process ended in never
// stands: that child's time may be in it twice, or as this process's own.
//
// SO IT WAITS UNTIL SUCH A CHILD'S OWN WAIT HAS SAID WHAT IT HAD, a goroutine's turn
// away. ctx IS THE ONE BOUND OF THAT, AND NEEDS A DEADLINE: a child that runs on where
// /proc hides it (hidepid, for one that became another user's) reads as one that has
// ended, and says nothing until it does.
func (t *Tally) usesOf(ctx context.Context, sys processes, values map[string]bool) (Use, map[string]Use, error) {
	until := time.Now().Add(settleWait)
	for pause := time.Millisecond; ; pause = min(2*pause, settleWait) {
		so := t.standing()
		procs, marked, err := sys.marked(t.name, values)
		if err != nil {
			return Use{}, nil, err
		}
		// One that has exited and is not waited for yet has no environment left.
		for pid, value := range so.waiting {
			if values[value] {
				marked[pid] = value
			}
		}
		whose := procs.whose(t.self, marked)
		had, all, err := cpuOf(sys, procs, whose)
		if err != nil {
			return Use{}, nil, err
		}
		none, said, err := t.noneEndedSince(sys, so)
		switch {
		case err != nil:
			return Use{}, nil, err
		case none && (all || time.Now().After(until)):
			return sum(sys, whose, had, so, values)
		}
		var again <-chan time.Time
		if said == nil {
			again = time.After(pause)
		}
		select {
		case <-said:
		case <-again:
		case <-ctx.Done():
			return Use{}, nil, fmt.Errorf("procgroup: what processes use could not be read in time: a child of "+
				"this process had ended each time and was not counted yet, or runs where /proc hides it "+
				"(hidepid): %w", ctx.Err())
		}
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

// standing is a [Tally] as it stood: the value of each child it waits for, by pid,
// and what those it has waited for had.
type standing struct {
	waiting map[int]string
	ended   int
	all     time.Duration
	spent   map[string]time.Duration
}

func (t *Tally) standing() standing {
	t.mu.Lock()
	defer t.mu.Unlock()
	so := standing{waiting: make(map[int]string, len(t.waiting)), ended: t.ended, all: t.all, spent: maps.Clone(t.spent)}
	for child, value := range t.waiting {
		so.waiting[child.Pid] = value
	}
	return so
}

// noneEndedSince is whether no child has ended since the tally stood so: each is
// then in the count of a process still there or in so, never in both or neither.
// Where one has and its wait is yet to say what it had, said is closed once one does.
func (t *Tally) noneEndedSince(sys processes, so standing) (none bool, said <-chan struct{}, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ended != so.ended {
		return false, nil, nil
	}
	for child := range t.waiting {
		switch _, there, err := sys.inspect(child.Pid); {
		case err != nil:
			return false, nil, err
		case !there:
			if t.said == nil {
				t.said = make(chan struct{})
			}
			return false, t.said, nil
		}
	}
	return true, nil, nil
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
