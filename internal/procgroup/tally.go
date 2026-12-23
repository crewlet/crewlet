package procgroup

import (
	"context"
	"os"
	"os/exec"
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
	// waiting is each child not waited for yet.
	waiting map[*os.Process]awaited
	// spent is what those waited for had had, by value, and all what they had
	// together; ended is how many they are.
	spent map[string]time.Duration
	all   time.Duration
	ended int
}

// awaited is a child a [Tally] waits for: the value it was started with, and said,
// closed once its wait has said what it had.
type awaited struct {
	value string
	said  chan struct{}
}

// NewTally is the tally of the variable name, which has one for the life of this
// process: a second would take what the first's children had for this process's.
func NewTally(name string) *Tally {
	return &Tally{name: name, self: os.Getpid(), waiting: map[*os.Process]awaited{}, spent: map[string]time.Duration{}}
}

// Wait is cmd's own Wait, for a child this process started with the variable set to
// value.
func (t *Tally) Wait(cmd *exec.Cmd, value string) error {
	t.waitsFor(cmd.Process, value)
	err := cmd.Wait()
	var had time.Duration
	if cmd.ProcessState != nil {
		had = cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()
	}
	t.waited(cmd.Process, had)
	return err
}

func (t *Tally) waitsFor(child *os.Process, value string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.waiting[child] = awaited{value: value, said: make(chan struct{})}
	t.spent[value] += 0 // Kept from here until it is forgotten.
}

func (t *Tally) waited(child *os.Process, had time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	ended := t.waiting[child]
	if had > 0 {
		t.all += had
		if _, kept := t.spent[ended.value]; kept {
			t.spent[ended.value] += had
		}
	}
	delete(t.waiting, child)
	t.ended++
	close(ended.said)
}

// Forget drops what is kept for value, which nothing is started with again.
func (t *Tally) Forget(value string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.spent, value)
}

// Uses is what this process and everything below it use, and apart from that, by
// each of values, what everything started with it and all below that use, the
// ended and waited for included; a value nothing was started with is absent. ctx
// ends the wait for a child that has ended and is not told of yet ([saidWithin]).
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
