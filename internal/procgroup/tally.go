package procgroup

import (
	"context"
	"os"
	"sync"
	"time"
)

// Use is what some processes use of the machine.
type Use struct {
	// CPU is the processor time each has had since it began, and that every child
	// it has waited for had.
	CPU time.Duration
	// Memory is the bytes they hold but for copies of files.
	Memory int64
}

// Tally counts what the processes started with one variable in their environment
// use, by its value, and what this process uses apart from them.
//
// THE SYSTEM ALONE CANNOT TELL THE TWO APART: once this process has waited for a
// child, the child's CPU time is in this process's own count, whatever it was
// started for. So each is waited for through [Tally.Wait], which keeps what it had
// for the value.
type Tally struct {
	name string
	self int

	mu sync.Mutex
	// waiting is each child not waited for yet and the value it was started with.
	waiting map[*os.Process]string
	// spent is what those waited for had had, by value, and all what they had
	// together; ended is how many they are.
	spent map[string]time.Duration
	all   time.Duration
	ended int
	// said is closed as the next one waited for is counted: nil where nobody asked.
	said chan struct{}
}

// NewTally is the tally of the variable name, which has one for the life of this
// process: a second would take what the first's children had for this process's.
func NewTally(name string) *Tally {
	return &Tally{name: name, self: os.Getpid(), waiting: map[*os.Process]string{}, spent: map[string]time.Duration{}}
}

// Wait is child's own Wait, for one this process started with the variable set to
// value.
//
// THE PROCESS, NEVER ITS COMMAND: [os/exec.Cmd.Wait] waits for the command's output
// too, which a process it leaves behind may hold open for as long as that lives. The
// child's CPU time is in this process's own count all the while, and nothing says so:
// no reading could tell anything apart.
func (t *Tally) Wait(child *os.Process, value string) (*os.ProcessState, error) {
	t.waitsFor(child, value)
	state, err := child.Wait()
	var had time.Duration
	if state != nil {
		had = state.UserTime() + state.SystemTime()
	}
	t.waited(child, had)
	return state, err
}

func (t *Tally) waitsFor(child *os.Process, value string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.waiting[child] = value
	t.spent[value] += 0 // Kept from here until it is forgotten.
}

func (t *Tally) waited(child *os.Process, had time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if value := t.waiting[child]; had > 0 {
		t.all += had
		if _, kept := t.spent[value]; kept {
			t.spent[value] += had
		}
	}
	delete(t.waiting, child)
	t.ended++
	if t.said != nil {
		close(t.said)
		t.said = nil
	}
}

// Forget drops what is kept for value, which nothing is started with again.
func (t *Tally) Forget(value string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.spent, value)
}

// Uses is what this process and everything below it use, and apart from that, by each
// of values, what is used by everything started with it and all below that, those that
// have ended and were waited for included; a value nothing was started with is absent.
// ctx bounds its one wait, and needs a deadline ([Tally.usesOf]).
//
// EACH PROCESS COUNTS ONCE, for the nearest to it, itself first, that was
// started so or is this process. So what this process starts for a value is that
// value's and none of its own, and a value the caller does not name is nobody's:
// an engine run in a box of this one starts boxes too, which are that box's.
//
// CPU CAN FALL: a process that ends takes its count with it where nothing counted
// here waits for it, as one an earlier run of this program started.
func (t *Tally) Uses(ctx context.Context, values map[string]bool) (own Use, by map[string]Use, err error) {
	return t.uses(ctx, values)
}
