package prompts

import "github.com/crewlet/crewlet/internal/provenance"

// KeyTaskLeft keys the section a fresh brief is told [TaskLeft] in.
const KeyTaskLeft = "task_left"

// TaskLeft is how the task a turn works on ended for its seat after the turn's work
// was asked for, as a run's brief tells it: the first's too, which has begun nothing.
type TaskLeft struct {
	// Key names the task, as the tracker shows it.
	Key string

	// Finished is the status it was finished in ("done", "cancelled"), "" where it
	// was not.
	Finished string

	// Removed says it was put in the trash. With neither, it was taken off the seat,
	// and Holder is who holds it now, "" for nobody.
	Removed bool
	Holder  string

	// By is who did it, "" where that is not known.
	By string

	// Before says it was finished or removed before the work was asked for.
	Before bool
}

// Section is l as its brief tells it, under the fence token b: STATEMENTS of the
// task's state, as an event about the work is told ([WakeMessage]), and no
// instruction to stop, which is the run's to judge.
func (l TaskLeft) Section(b provenance.Boundary) string {
	by := ""
	if l.By != "" {
		by = " by " + provenance.Neutralise(b, l.By)
	}
	heading, did, now := "## The task this work is on is over", "was removed"+by, ""
	switch {
	case l.Removed:
	case l.Finished != "":
		did = "was set to " + l.Finished + by
	default:
		heading = "## The task this work is on is no longer yours"
		did, now = "was taken off you"+by, ", and nobody holds it now"
		if l.Holder != "" {
			did, now = "was handed to "+provenance.Neutralise(b, l.Holder)+by, ""
		}
	}
	when := " after this work was asked for"
	if l.Before {
		when = " before this work was asked for"
	}
	return heading + "\n\n" + provenance.Neutralise(b, l.Key) + " " + did + when + now +
		". Read this as a record of the work's state and weigh it against the task before you carry on."
}
