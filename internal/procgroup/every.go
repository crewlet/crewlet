package procgroup

import (
	"context"
	"time"
)

// Spent is what one process has had of the machine since it began.
type Spent struct {
	Running
	// Parent is as [Process.Parent].
	Parent int
	// At is when it was read.
	At time.Time
	// CPU is the processor time that the process itself has had, and Waited what every child it has waited for
	// had, with what each of those had waited for.
	CPU, Waited time.Duration
	// Moved is what it read and wrote on disks, those children's with it, and nil where that isn't told: it is for
	// none of another user's.
	Moved *Moved
}

// Moved is bytes read off the machine's disks and written to them.
type Moved struct{ Read, Written uint64 }

// Seen is one process of the machine: what it is, what it has had and what it holds.
type Seen struct {
	Spent
	// Program is [Process.Program], and User the id of the user it runs as. Kernel is whether it is a thread of
	// the kernel's own, and Exited whether it is over and only waits for its parent to hear of it.
	Program        string
	User           string
	Kernel, Exited bool
	// Began is when it did.
	Began time.Time
	// Held is the memory it holds for itself, and Shared what it holds of memory made to be shared: no copy of a file
	// among them.
	Held, Shared int64
	// Swapped is what of its own memory is on a disk instead, and Stuck how many of its threads wait for a disk: both
	// nil where that isn't read, on macOS.
	Swapped *int64
	Stuck   *int
	// Mark is the value it was started with of the variable asked for, "" for none and for another user's process.
	Mark string
	// Groups are the control groups it is in, by their names.
	Groups []string
}

// AllSpent is what every process that this one is shown has had until now ([Unshown]). It is the first of two readings
// that a rate is between, and [All] the second.
func AllSpent(ctx context.Context) ([]Spent, error) { return allSpent(ctx) }

// All is every process that this one is shown, with the value of the variable mark that each was started with.
func All(ctx context.Context, mark string) ([]Seen, error) { return all(ctx, mark) }

// Unshown is which of the machine's processes this one is not shown: OtherUsers' ones, or those Outside the container
// that it runs in.
type Unshown struct{ OtherUsers, Outside bool }

// Hides is what this process is not shown.
func Hides() (Unshown, error) { return unshown() }
