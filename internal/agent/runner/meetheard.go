package runner

import (
	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// MeetHeard is what carried a run parked in a meet on ([Asked.Meet]): the
// meet, and the message heard there, opened from the engine's seal, as a note
// carrying it would be; or, Heard nil, that other mail came for the run, or
// (Unopened) that a message came which this node could not open.
type MeetHeard struct {
	Meet     uuid.UUID
	Heard    *steer.Wake
	Mail     bool
	Unopened bool
}

// meetContinuation is the next prompt of a run carried on out of a meet, under
// the fence token b: the message, rendered as every route hands a meet's
// message to a run ([prompts.WakeMessage]), and to carry on.
func (a Asked) meetContinuation(b provenance.Boundary) string {
	return "## " + a.meetHeading("You") + "\n\n" + a.meetAccount(b) + "\n\n" +
		"Carry on with the task from where you stopped, with this in mind: while the meet is open, answer in " +
		"it where it asks you, wait in it again, or leave it, and finish the task as it asks."
}

// meetReseed is [Asked.meetContinuation] for a fresh run carrying the work on.
func (a Asked) meetReseed(b provenance.Boundary) string {
	return "## A run before you on this task waited in a meet: " + a.meetHeading("it") + "\n\n" +
		a.meetAccount(b) + "\n\n" + happened + "\n\n" + a.freshMachine("with this in mind")
}

// meetHeading says what came, as the heading of the account.
func (a Asked) meetHeading(who string) string {
	switch m := a.Meet; {
	case m.Heard != nil, m.Unopened:
		return "a message came in the meet " + lower(who) + " waited in"
	}
	return "other mail came while " + lower(who) + " waited in a meet"
}

// meetAccount is what came, under b: the message, or why none is shown.
func (a Asked) meetAccount(b provenance.Boundary) string {
	m := a.Meet
	id := "`" + m.Meet.String() + "`"
	switch {
	case m.Heard != nil:
		return "In meet " + id + ":\n\n" + prompts.WakeMessage(*m.Heard, b, "")
	case m.Unopened:
		return "A message came in meet " + id + ", and this server could not open it: read the meet's " +
			"messages to see it."
	}
	return "No message came in meet " + id + " yet. The mail reaches you as notes at your next steps: read " +
		"it first."
}

// lower is who as it reads inside a sentence.
func lower(who string) string {
	if who == "You" {
		return "you"
	}
	return who
}

// meetAgain is what came in the meet a lead's run waited in, told again under
// b: the colleague's message, fenced as theirs, or why none is told.
func meetAgain(a sandbox.LeadAnswer, b provenance.Boundary) string {
	m := a.Meet
	id := "`" + m.Meet.String() + "`"
	switch {
	case m.Mail:
		return "A run of this work waited in meet " + id + ", and other mail for it carried it on before any " +
			"message came there."
	case m.Unopened || a.Label == nil:
		return "A run of this work waited in meet " + id + ", and a message came there which could not be " +
			"opened: read the meet's messages to see it."
	}
	told := "A run of this work waited in meet " + id + ", and " + answererAgain(a.By, b) + " wrote there:\n" +
		a.Label.Fence(b, a.Words)
	if a.Cut > 0 {
		told += "\n\nTheir message is cut here: " + kept.SizeUp(a.Cut) + " more of it is not kept to tell again."
	}
	return told
}
