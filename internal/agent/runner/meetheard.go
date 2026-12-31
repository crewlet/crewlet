package runner

import (
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/toolname"
)

// MeetHeard is what came for a run in a meet it is in ([Asked.Meet]): the meet,
// and the message heard there, opened from the engine's seal, as a note carrying it
// would be; or, Heard nil, that other mail came for the run (Mail), that its job
// ended with what was said there unread, which its next brief tells (Unread), or
// that a message came which this node could not open (Unopened).
type MeetHeard struct {
	Meet     uuid.UUID
	Heard    *steer.Wake
	Mail     bool
	Unread   bool
	Unopened bool
}

// byMeet reports whether a meet carried the run on, rather than a person's words or
// the refusal of them, beside which what came there is told ([Asked.meetToo]).
func (a Asked) byMeet() bool { return a.Meet != nil && a.Answer == "" && a.Refused == nil }

// meetContinuation is the next prompt of a run a meet carried on, under the fence
// token b: the message, rendered as every route hands a meet's message to a run
// ([prompts.WakeMessage]), and to carry on, or, its question still with a person, what
// that leaves it ([Asked.stands]).
func (a Asked) meetContinuation(b provenance.Boundary) string {
	const inMeet = " While the meet is open, answer in it where it asks you, wait in it again, or leave it."
	if a.Stands != "" {
		return "## " + a.meetCame() + ", and your question still waits\n\n" +
			"You stopped to ask: " + a.asked(b) + "\n\n" + a.meetAccount(b) + "\n\n" + a.stands(b) + inMeet
	}
	return "## " + a.meetHeading("You") + "\n\n" + a.meetAccount(b) + "\n\n" + carryOn + inMeet
}

// meetReseed is [Asked.meetContinuation] for a fresh run carrying the work on.
func (a Asked) meetReseed(b provenance.Boundary) string {
	if a.Stands != "" {
		return "## A run before you on this task asked a question that still waits, and " + lower(a.meetCame()) +
			"\n\nIt stopped to ask: " + a.asked(b) + "\n\n" + a.meetAccount(b) + "\n\n" + happened + "\n\n" +
			workFound(a.BoxKept, a.Branch) + " " + a.stands(b)
	}
	return "## A run before you on this task waited in a meet: " + a.meetHeading("it") + "\n\n" +
		a.meetAccount(b) + "\n\n" + happened + "\n\n" + a.workLeft()
}

// stands is what its standing question leaves a run a meet carried on: nobody answered
// yet, its turn's end waits for them again, and one the meet settled is withdrawn, since
// no submission is taken while a person is asked. WHAT TO DO MEANWHILE IS ITS OWN TO
// JUDGE.
func (a Asked) stands(b provenance.Boundary) string {
	return "Nobody has answered the question yet. Once there is nothing left for you to do without the answer, end " +
		"your turn: you are resumed with it, and submit your work then. If the meet settles what was asked, withdraw " +
		"the question with `" + toolname.WithdrawAsk + "` (`run`: `" + provenance.Neutralise(b, a.Stands) +
		"`) and finish the task."
}

// meetToo is what came in a meet told after a person's answer, "" where nothing did or
// it is what carried the run on: the answer does not take its place.
func (a Asked) meetToo(b provenance.Boundary) string {
	if a.Meet == nil || a.byMeet() {
		return ""
	}
	return "\n\n## " + a.meetCame() + " too\n\n" + a.meetAccount(b)
}

// meetCame says what came, as a heading opens with it.
func (a Asked) meetCame() string {
	if a.Meet.Mail {
		return "Other mail came"
	}
	return "A message came in a meet"
}

// meetHeading says what came for a run that waited in the meet, as the heading of the
// account.
func (a Asked) meetHeading(who string) string {
	if a.Meet.Mail {
		return "other mail came while " + lower(who) + " waited in a meet"
	}
	return "a message came in the meet " + lower(who) + " waited in"
}

// meetAccount is what came, under b: the message, or why none is shown.
func (a Asked) meetAccount(b provenance.Boundary) string {
	m := a.Meet
	id := "`" + m.Meet.String() + "`"
	switch {
	case m.Heard != nil:
		return "In meet " + id + ":\n\n" + prompts.WakeMessage(*m.Heard, b, "")
	case m.Unread:
		return "What was said in meet " + id + " had not been read when the turn ended: it is told below."
	case m.Unopened:
		return "A message came in meet " + id + ", which could not be opened: read the meet's messages to see it."
	}
	return "No message came in meet " + id + " yet. The mail reaches you as notes: read it first."
}

// lower is said as it reads inside a sentence.
func lower(said string) string { return strings.ToLower(said[:1]) + said[1:] }

// meetAgain is what came in the meet a lead's run was in, told again under
// b: the colleague's message, fenced as theirs, or why none is told.
func meetAgain(a sandbox.LeadAnswer, b provenance.Boundary) string {
	m := a.Meet
	id := "`" + m.Meet.String() + "`"
	switch {
	case m.Mail:
		return "Other mail came before any message did in meet " + id + "."
	case m.Unread:
		return "What was said in meet " + id + " had not been read when a run of this work ended its turn: the next " +
			"was handed it."
	case m.Unopened || a.Label == nil:
		return "A message came in meet " + id + ", which could not be opened: read the meet's messages to see it."
	}
	told := "In meet " + id + ", " + answererAgain(a.By, b) + " wrote:\n" + a.Label.Fence(b, a.Words)
	if a.Cut > 0 {
		told += "\n\nThe last " + kept.SizeUp(a.Cut) + " of it is not kept to tell again."
	}
	return told
}
