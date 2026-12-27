package walled

import (
	"context"
	"errors"
	"net"
	"time"
)

// Command is a process to start behind the walls ([Start]).
type Command struct {
	// Name is the command of this binary that calls [Run].
	Name string

	// Memory is how many bytes of addresses the process may map for its work, beside
	// those it takes to get there ([Hold]). Go's heap comes in pieces of 64 MiB, and a
	// thread's stack takes 8.
	Memory int64

	// CPU is how long it may compute, on all its processors together. The kernel counts
	// whole seconds and ends it one or two later. Zero is no limit, and then nothing ends a
	// process that somebody took over and that computes on once its engine is gone.
	CPU time.Duration
}

// A Job is what a process does behind its walls with one channel, and with the connection
// that was handed over beside it, or nil. The process has one of it for each channel, all
// at once. Its return ends the channel and closes the connection. Where the other side had
// reset that before, there is no job: the channel ends at once, with [io.EOF].
//
// ctx is over once the process is to end: its engine told it to ([Process.Stop]), or is
// gone. A PANIC ENDS THE PROCESS with every job in it.
//
// A job opens nothing, and that goes for what Go looks up by itself: a name, a time zone,
// the certificate authorities a machine trusts. Its engine sends it what it needs of those.
// Nor does it hear that its engine closed the channel until it uses that again, so it gives
// what it does on conn a deadline.
type Job func(ctx context.Context, ch *Channel, conn *net.TCPConn)

// ErrStopped is a process that ended because its engine told it to.
var ErrStopped = errors.New("this process was told to end")

// Reason is what ended a process nobody had told to end.
type Reason string

const (
	// Crashed is a fault of its own, a panic most of all.
	Crashed Reason = "crashed"
	// OutOfRoom is one that asked for more than [Command.Memory].
	OutOfRoom Reason = "out_of_room"
	// OutOfThreads is one that was refused a thread: for want of its own memory, or because
	// this machine, the engine's user or its container has none left. The words are the
	// same, so IT SAYS NOTHING OF THE JOB.
	OutOfThreads Reason = "out_of_threads"
	// OutOfTime is one that computed for longer than [Command.CPU].
	OutOfTime Reason = "out_of_time"
	// BrokeRules is one its engine ended for what it said.
	BrokeRules Reason = "broke_rules"
	// Killed is one that somebody else ended, as the kernel does where a machine has no
	// memory left. Whoever took a process over can have it end like that too.
	Killed Reason = "killed"
)

// Valid is whether r is one of the reasons there are.
func (r Reason) Valid() bool {
	switch r {
	case Crashed, OutOfRoom, OutOfThreads, OutOfTime, BrokeRules, Killed:
		return true
	}
	return false
}

// EndError is how a process ended that nobody had told to. NOTHING OF WHAT IT SAID IS IN
// IT, since that can be out of somebody's email.
type EndError struct {
	Reason Reason
	// Why is the kind of its fault, or the rule it broke.
	Why string
}

func (e *EndError) Error() string {
	switch e.Reason {
	case OutOfRoom:
		return "the process took more memory than it may have"
	case OutOfThreads:
		return "the process was refused a thread, for want of its own memory or because this machine has none left"
	case OutOfTime:
		return "the process computed for longer than it may"
	case BrokeRules:
		return "the process was ended: " + e.Why
	case Killed:
		return "the process was killed, by the kernel for want of memory or by somebody on this machine"
	case Crashed:
	}
	return "the process crashed: " + e.Why
}
