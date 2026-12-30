package prompts

import (
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/words"
)

// WHAT A SEAT DID WHILE ONE OF ITS RUNS WAITED, as that run's next brief tells
// it (ADR-0176): each turn of the seat that ended since, whoever asked for it,
// with its words and whom it worked for. The run judges what of it to pass on.
// Only a turn that holds an email of the seat's which the run may not see is no
// part of it, nor counted (docs/concepts/email.md).

// KeyMeanwhile keys the section [SeatMeanwhile] adds to a relaunch's fresh brief.
const KeyMeanwhile = "seat_meanwhile"

// MeanwhileMaxBytes bounds the section: 16,000 bytes, about four thousand
// tokens, one turn's accounts at their recorded bounds (about 11 kB) beside
// several ordinary ones. A brief tells it once a relaunch, beside the round's
// calls. A turn past it is counted.
const MeanwhileMaxBytes = 16_000

// SeatTurn is one ended turn of the seat: how it ended, what it bears on and
// whom it worked for.
type SeatTurn struct {
	TurnEnding

	// ForKind is the kind of whom it worked for (internal/executorkeep's
	// WorkedForKind), "" where its end did not say, and For their name.
	ForKind string
	For     string `untrusted:"name"`

	// SameConversation says it served the run's conversation, and SameItem
	// that it was charged to the run's work item. One of them always holds.
	SameConversation bool
	SameItem         bool

	// Position is its end's on the executor log, zero for one decided and not
	// on it yet, which no brief before this one told whole.
	Position int64
}

// Meanwhile is the seat's turns that ended while a run waited, as read.
type Meanwhile struct {
	// Turns are the newest, in the order they ended, of Total ended since the
	// run's turn began and Unbriefed since the run's last brief.
	Turns     []SeatTurn
	Total     int
	Unbriefed int

	// Briefed is the position the last brief told through, and Through the one
	// this read tells through.
	Briefed int64
	Through int64

	// Emails is what the run holds of its agent's emails once it is told of Turns.
	Emails executorkeep.EmailHeld
}

// SinceBrief is m narrowed to the turns ended after the run's last brief: what
// a session that holds that brief is told.
func (m Meanwhile) SinceBrief() Meanwhile {
	out := m
	out.Turns, out.Total = nil, m.Unbriefed
	for _, t := range m.Turns {
		if t.Position == 0 || t.Position > m.Briefed {
			out.Turns = append(out.Turns, t)
		}
	}
	return out
}

// meanwhileHeader opens the section.
const meanwhileHeader = "## What your seat did while this work waited" +
	"\nYour seat's other turns in this conversation or on this work item, oldest first. What they did took" +
	" effect: build on it, and do not repeat or undo it unknowingly. They are shown whoever asked: what to" +
	" pass on to whom is yours to judge."

// SeatMeanwhile is the section telling m under b, for the seat whose handle is
// seat: "" for no turn. The newest are told while they fit [MeanwhileMaxBytes],
// the newest always; the rest are counted.
func SeatMeanwhile(m Meanwhile, seat string, b provenance.Boundary) string {
	if m.Total == 0 || len(m.Turns) == 0 {
		return ""
	}
	room := MeanwhileMaxBytes - len(meanwhileHeader) - len("\n\n") - len(notListed(m.Total))
	told := make([]string, 0, len(m.Turns))
	for i := len(m.Turns) - 1; i >= 0; i-- {
		said := seatTurn(b, seat, m.Turns[i], true)
		if len(told) == 0 && len("\n\n")+len(said) > room {
			said = seatTurn(b, seat, m.Turns[i], false)
		}
		if room -= len("\n\n") + len(said); room < 0 && len(told) > 0 {
			break
		}
		told = append(told, said)
	}
	var w strings.Builder
	w.WriteString(meanwhileHeader)
	for i := len(told) - 1; i >= 0; i-- {
		w.WriteString("\n\n" + told[i])
	}
	if left := m.Total - len(told); left > 0 {
		w.WriteString("\n\n" + notListed(left))
	}
	return w.String()
}

// notListed counts the n turns the section does not tell. IT NAMES NO TOOL: a turn
// whose row a later one's end took, as in any conversation of several turns, is on no
// page of list_sessions and has no session for read_session.
func notListed(n int) string {
	if n == 1 {
		return "1 earlier one is not told here."
	}
	return fmt.Sprintf("%d earlier ones are not told here.", n)
}

// seatTurn is one turn as the section tells it: what it bears on, whom it
// worked for and how it ended, then its accounts, each fenced under b, or that
// they are left out where prose is unset.
func seatTurn(b provenance.Boundary, seat string, t SeatTurn, prose bool) string {
	var w strings.Builder
	w.WriteString("### Turn " + provenance.Neutralise(b, t.Turn))
	if !t.EndedAt.IsZero() {
		w.WriteString(", which ended " + t.EndedAt.UTC().Format(time.RFC3339))
	}
	var on []words.Said
	if t.SameConversation {
		on = append(on, "in this conversation")
	}
	if t.SameItem {
		on = append(on, "on this work item")
	}
	w.WriteString("\nIt ran " + words.And(on) + ". " + seatTurnFor(b, t))
	w.WriteString("\n" + endingOutcome(b, t.TurnEnding))
	if line := endingDelivery(b, t.TurnEnding); line != "" {
		w.WriteString("\n" + line)
	}
	if t.StoppedBy != "" {
		w.WriteString("\nIt was stopped by `" + provenance.Neutralise(b, t.StoppedBy) + "`.")
	}
	accounts := endingAccounts(seat, t.TurnEnding)
	if !prose && len(accounts) > 0 {
		w.WriteString("\n" + accountsLeftOut)
		return w.String()
	}
	for _, a := range accounts {
		w.WriteString("\n" + a.lead + "\n" + a.label.Fence(b, a.text))
	}
	return w.String()
}

// seatTurnFor is whom t worked for, in the engine's words.
func seatTurnFor(b provenance.Boundary, t SeatTurn) string {
	name := "`" + provenance.Neutralise(b, t.For) + "`"
	switch t.ForKind {
	case "":
		return "For whom it worked is not recorded."
	case "own":
		return "It was your seat's own work."
	case "outsider":
		return "It worked for " + types.OutsiderSaid + "."
	case "stranger":
		return "It worked for somebody the company does not know."
	case "seat", "credential":
		return "It worked for " + name + "."
	}
	return "It worked for " + name + " (`" + provenance.Neutralise(b, t.ForKind) + "`)."
}
