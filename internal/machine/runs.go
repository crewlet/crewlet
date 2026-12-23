package machine

import (
	"cmp"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup"
)

// RunUse is what the box of a run that is over used, as the readings that found it
// at work have it.
type RunUse struct {
	Box, Agent, TurnID string
	// MostMemory is the most bytes it held at one of them.
	MostMemory int64
	// Cores is how many processors it kept busy on average over the time it used any,
	// and MostCores the most between two readings. Absent where no two tell: of a run
	// that was going at this process's first reading and was over by its next.
	Cores, MostCores *float64
	// Spent is the processor time it had in all, and Held the memory it held times
	// how long, in bytes times seconds: what it took of the machine, where Cores and
	// MostMemory say how much of it at a time.
	Spent time.Duration
	Held  float64
}

// following is the runs at work, each by its box.
type following map[string]*followed

// followed is a run's box as the readings so far have it.
type followed struct {
	RunUse
	// in is the time in which it had what it Spent.
	in time.Duration
}

// read takes in the next count of the boxes, and is what each run that is over used.
//
// A check's box is not followed: it is no agent's, whose next run it could say
// anything of.
func (f *following) read(before, now counted) []RunUse {
	if now.Boxes == nil {
		return nil // They could not be listed, which is not that they are gone.
	}
	if *f == nil {
		*f = following{}
	}
	over := f.over(now.Boxes)
	elapsed, had := now.after(before), before.had(now.Boxes)
	for _, b := range now.Boxes {
		if b.Check != "" || b.Kept || b.Use == nil || *b.Use == (procgroup.Use{}) {
			continue
		}
		run := (*f)[b.ID]
		if run == nil {
			run = &followed{RunUse: RunUse{Box: b.ID, Agent: b.Agent, TurnID: b.TurnID}}
			(*f)[b.ID] = run
		}
		run.saw(had[b.ID], b.Use, elapsed)
	}
	return over
}

// over takes out each run that is over by boxes, those there now: its box gone, kept
// for its conversation's next turn, or at work for that one already.
//
// STANDING STILL IS NOT OVER: a box is paused while its run waits for a person, and
// has nothing running between two rounds of a turn.
func (f following) over(boxes []CountedBox) []RunUse {
	at := make(map[string]CountedBox, len(boxes))
	for _, b := range boxes {
		at[b.ID] = b
	}
	var over []RunUse
	for id, run := range f {
		if b, there := at[id]; there && !b.Kept && b.TurnID == run.TurnID {
			continue
		}
		if run.in > 0 {
			run.Cores = new(float64(run.Spent) / float64(run.in))
		}
		over = append(over, run.RunUse)
		delete(f, id)
	}
	slices.SortFunc(over, func(a, b RunUse) int { return cmp.Compare(a.Box, b.Box) })
	return over
}

// saw takes in that r's box went from before to now in elapsed. A TIME IN WHICH IT
// STOOD STILL IS IN NO AVERAGE, which is of a run at work.
func (r *followed) saw(before, now *procgroup.Use, elapsed time.Duration) {
	r.MostMemory = max(r.MostMemory, now.Memory)
	if before != nil && elapsed > 0 {
		r.Held += float64(now.Memory) * elapsed.Seconds()
	}
	spent, told := spentBetween(before, now)
	if !told || elapsed <= 0 {
		return
	}
	if cores := float64(spent) / float64(elapsed); r.MostCores == nil || cores > *r.MostCores {
		r.MostCores = &cores
	}
	if spent > 0 {
		r.Spent, r.in = r.Spent+spent, r.in+elapsed
	}
}
