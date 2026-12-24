package prompts

import (
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/provenance"
)

// EarlierRun is a run of the seat's that read messages of this turn's trigger
// and ended without answering them.
type EarlierRun struct {
	Turn      string
	Outcome   executorkeep.Outcome
	StoppedBy string `untrusted:"name"`

	// GaveTo is the turn of the seat's run it gave them to as it ended, "" for
	// none.
	GaveTo string

	// Messages is how many of the trigger's Of messages it read.
	Messages, Of int
}

// earlierRunHeader introduces what an earlier run did with the message.
const earlierRunHeader = "## An earlier run read this"

// EarlierRuns tells a turn which earlier runs read its messages, how each ended,
// and that they may have acted on them; "" for none. FACTS, never an
// instruction: whether anything is left to do is the turn's to judge.
func EarlierRuns(runs []EarlierRun, fence provenance.Boundary) string {
	if len(runs) == 0 {
		return ""
	}
	lines := []string{earlierRunHeader}
	for _, r := range runs {
		read := "this message"
		switch {
		case r.Of > 1 && r.Messages == r.Of:
			read = "these messages"
		case r.Of > 1:
			read = fmt.Sprintf("%d of these %d messages", r.Messages, r.Of)
		}
		lines = append(lines, earlierRead(r, read, fence))
	}
	return strings.Join(lines, "\n")
}

// earlierRead is the engine's statement on r, which read what read names. One that
// gave it to another run of the seat is told as that, and that run as one that has
// not answered: whoever reads this has it now.
func earlierRead(r EarlierRun, read string, fence provenance.Boundary) string {
	if r.GaveTo != "" {
		return fmt.Sprintf("Your earlier turn %s gave %s to your run %s as it ended, and that run has not "+
			"answered. Either may already have acted on what it read.", r.Turn, read, r.GaveTo)
	}
	return fmt.Sprintf("Your earlier turn %s read %s while it was working and ended without answering. %s It "+
		"may already have acted on what it read.", r.Turn, read, endedAs(r, fence))
}

// endedAs is how r ended, as a sentence.
func endedAs(r EarlierRun, fence provenance.Boundary) string {
	switch r.Outcome {
	case executorkeep.OutcomeStopped:
		if r.StoppedBy != "" {
			return provenance.Neutralise(fence, r.StoppedBy) + " stopped it."
		}
		return "Somebody stopped it."
	case executorkeep.OutcomeLost:
		return "Its run was lost."
	case executorkeep.OutcomeFailed:
		return "It failed."
	case executorkeep.OutcomeCompleted:
		return "It finished its work."
	default:
		return "How it ended is not known."
	}
}
