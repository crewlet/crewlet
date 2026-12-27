package machine

import (
	"cmp"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup"
)

// Crewlet is what Crewlet itself uses of the machine. What else is used is other
// programs'.
type Crewlet struct {
	// Engine is this process and everything it started that works in no box.
	Engine Share `json:"engine,omitzero"`
	// Runs is what the boxes its agents' runs work in use together, and Checks what
	// those a change is checked in do.
	Runs   *Together `json:"runs,omitempty"`
	Checks *Together `json:"checks,omitempty"`
	// Boxes is each of them, the one holding the most memory first.
	Boxes []Box `json:"boxes,omitempty"`
}

// Share is how much of the machine something uses: how many processors it kept
// busy, and the bytes of memory it alone holds, a copy of a file not among them.
type Share struct {
	Cores  *float64 `json:"cores,omitempty"`
	Memory *int64   `json:"memory_bytes,omitempty"`
}

// Together is what several boxes use, a figure absent where it was not measured of
// one of them.
type Together struct {
	Count int `json:"count"`
	Share
}

// Box is one box with something running in it, and whose it is.
type Box struct {
	ID string `json:"box"`
	// Agent is the handle of the seat whose run works in it, and TurnID that run's
	// turn; or Check is the name of the check it is for.
	Agent  string `json:"agent,omitempty"`
	TurnID string `json:"turn_id,omitempty"`
	Check  string `json:"check,omitempty"`
	Share
}

// Counted is what Crewlet has used of the machine, as whoever started it counts:
// CPU time since each part of it began, and the memory each holds now. What could
// not be told is nil: Boxes too, where they could not be listed, and empty where
// there are none.
type Counted struct {
	Engine *procgroup.Use
	Boxes  []CountedBox
}

// CountedBox is a box, when it was made and what has been used in it since, its own
// [Share] left empty. Kept is whether its run is over and it waits for its
// conversation's next turn. Contained is whether it is a container, and Group then the
// control group its processes are in, by its name, where this machine shows it.
type CountedBox struct {
	Box
	Made      time.Time
	Use       *procgroup.Use
	Kept      bool
	Contained bool
	Group     string
}

// counted is a [Counted] and when it was taken.
type counted struct {
	Counted
	at time.Time
}

// after is how long after before c was taken, none where before is no count.
func (c counted) after(before counted) time.Duration {
	if before.at.IsZero() {
		return 0
	}
	return c.at.Sub(before.at)
}

// had is what c had counted of each of boxes, by its id: nothing of one made since,
// and nil of one it did not tell.
func (c counted) had(boxes []CountedBox) map[string]*procgroup.Use {
	had := make(map[string]*procgroup.Use, len(c.Boxes))
	for _, b := range c.Boxes {
		had[b.ID] = b.Use
	}
	for _, b := range boxes {
		if b.Made.After(c.at) {
			had[b.ID] = &procgroup.Use{}
		}
	}
	return had
}

// since is what c's parts use, their processors over the time from before to c, in
// which a box made since then has had all it has; nil where none could be told.
//
// A BOX KEPT FOR ITS CONVERSATION'S NEXT TURN IS LEFT OUT while nothing runs in it:
// it holds no memory and its count stands still. One that could not be told stays,
// since what it uses is not known to be nothing.
func (c counted) since(before counted) *Crewlet {
	if c.Engine == nil && c.Boxes == nil {
		return nil
	}
	elapsed, had := c.after(before), before.had(c.Boxes)
	out := &Crewlet{Engine: shareOf(before.Engine, c.Engine, elapsed)}
	if c.Boxes == nil {
		return out
	}
	runs, checks := []Box{}, []Box{}
	for _, b := range c.Boxes {
		b.Share = shareOf(had[b.ID], b.Use, elapsed)
		switch {
		case b.Use != nil && b.Use.Memory == 0 && (b.Cores == nil || *b.Cores == 0):
		case b.Check != "":
			checks = append(checks, b.Box)
		default:
			runs = append(runs, b.Box)
		}
	}
	out.Runs, out.Checks = together(runs), together(checks)
	out.Boxes = slices.Concat(runs, checks)
	slices.SortFunc(out.Boxes, func(a, b Box) int {
		return cmp.Or(cmp.Compare(held(b), held(a)), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// together is what boxes use together: nothing, where there are none.
func together(boxes []Box) *Together {
	all := Share{Cores: new(0.0), Memory: new(int64(0))}
	for _, b := range boxes {
		all.Cores, all.Memory = plus(all.Cores, b.Cores), plus(all.Memory, b.Memory)
	}
	if all.Cores != nil {
		all.Cores = new(round(*all.Cores, 100))
	}
	return &Together{Count: len(boxes), Share: all}
}

// held is the memory b holds, for an order that puts one not measured last.
func held(b Box) int64 {
	if b.Memory == nil {
		return -1
	}
	return *b.Memory
}

// shareOf is what a part whose counts went from before to now uses.
func shareOf(before, now *procgroup.Use, elapsed time.Duration) Share {
	if now == nil {
		return Share{}
	}
	s := Share{Memory: new(now.Memory)}
	if spent, told := spentBetween(before, now); told && elapsed > 0 {
		s.Cores = new(round(float64(spent)/float64(elapsed), 100))
	}
	return s
}

// spentBetween is the processor time a part whose counts went from before to now
// had, false where either is not told or its count fell: a container started again
// counts from zero, and a program nothing waited for takes its time with it.
func spentBetween(before, now *procgroup.Use) (time.Duration, bool) {
	if before == nil || now == nil || now.CPU < before.CPU {
		return 0, false
	}
	return now.CPU - before.CPU, true
}

// plus is the sum of a and b, nil where either was not measured.
func plus[T int | int64 | float64](a, b *T) *T {
	if a == nil || b == nil {
		return nil
	}
	return new(*a + *b)
}
