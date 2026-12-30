package childrun

import (
	"os"
	"os/exec"
	"time"

	"github.com/crewlet/crewlet/internal/flock"
	"github.com/crewlet/crewlet/internal/procgroup"
)

// Hooks are the seams the suites drive a child through: what the volume and the
// kernel answer, the ticks of the reader, the watcher, the end and the
// janitor, and what each of them saw. Every nil field is the platform's own.
type Hooks struct {
	// Reserve is asked before the volume is for room of n bytes of f from off:
	// an error is the volume's refusal.
	Reserve func(f *os.File, off, n int64) error
	// Current answers, for the group a child leads, whether it is still the
	// one recorded: [procgroup.Leader.Current].
	Current func(leader procgroup.Leader) (bool, error)
	// Ticker is a ticker of period d and its stop.
	Ticker func(d time.Duration) (<-chan time.Time, func())
	// Deadline fires at the instant given.
	Deadline func(at time.Time) <-chan time.Time
	// Starting is handed each child as it is about to start.
	Starting func(cmd *exec.Cmd)
	// Watched is told, after each of the watcher's measures, a stream's
	// size and its allocated bytes.
	Watched func(stream string, size, allocated int64)
	// Delivered is told, after each of the reader's reads, how far it has
	// read a stream and handed it on.
	Delivered func(stream string, at int64)
	// PromptCut is told the instant os/exec cut a prompt's copy ([promptCopy]).
	PromptCut func(at time.Time)
	// Emptied is told, after each of the janitor's ticks on a capture, its
	// stream and the bytes its blocks took once emptied.
	Emptied func(stream string, allocated int64)

	// punch gives back n bytes of f from off, the size kept.
	punch func(f *os.File, off, n int64) error
	// pinned is [flock.Pinned].
	pinned func(probe *os.File) (bool, error)
	// cancelled runs between the two halves of a run's end over its output: its call
	// is cancelled, and its child not killed yet.
	cancelled func()
	// kill is what ends a child's group, but for os/exec's own end of it: [procgroup.Kill].
	kill func(pid int) error
	// waited runs once a child has exited and was reaped.
	waited func()
	// betweenOpens runs between a file capture's two opens, with its path.
	betweenOpens func(path string)
}

// platformHooks is every seam answered by the platform.
var platformHooks = &Hooks{}

func (h *Hooks) doReserve(f *os.File, off, n int64) error {
	if h != nil && h.Reserve != nil {
		if err := h.Reserve(f, off, n); err != nil {
			return err
		}
	}
	return reserveRoom(f, off, n)
}

func (h *Hooks) doPunch(f *os.File, off, n int64) error {
	if h != nil && h.punch != nil {
		return h.punch(f, off, n)
	}
	return punchHole(f, off, n)
}

func (h *Hooks) doPinned(probe *os.File) (bool, error) {
	if h != nil && h.pinned != nil {
		return h.pinned(probe)
	}
	return flock.Pinned(probe)
}

func (h *Hooks) newTicker(d time.Duration) (<-chan time.Time, func()) {
	if h != nil && h.Ticker != nil {
		return h.Ticker(d)
	}
	t := time.NewTicker(d)
	return t.C, t.Stop
}

func (h *Hooks) after(at time.Time) <-chan time.Time {
	if h != nil && h.Deadline != nil {
		return h.Deadline(at)
	}
	return time.After(time.Until(at))
}

func (h *Hooks) aboutToStart(cmd *exec.Cmd) {
	if h != nil && h.Starting != nil {
		h.Starting(cmd)
	}
}
