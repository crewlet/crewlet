package builtin

import (
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/agent/prefetch"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/email/mailcheck"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/textcut"
)

// maxAsked bounds each part of what a turn was asked, which every part of the turn carries: as much as
// the longest chat message has (chatlet.MaxBody), and the first and the last of what is longer.
const maxAsked = 32 << 10

// AskedOf is who asked for the work of a turn and for what. THE ENGINE SAYS IT, ONCE, WHEN THE TURN
// BEGINS, and never the turn's own model, since the check of an email goes by it. heard is what the
// chat thread that woke the turn had said before, and fire the follow-up that did, nil for any other.
//
// OF WORK THAT AN EMAIL STARTED IT NAMES NOBODY. Whoever is outside orders nothing, and what a
// colleague wrote stands in the book of emails alone, where [sendEmail.orderIn] reads it.
func AskedOf(turn *turnctx.Turn, heard prefetch.Heard, fire *types.FollowUpFire) types.Asked {
	kept := func(words string) string {
		return textcut.Middle(redact.Secrets(strings.TrimSpace(words)), maxAsked, "")
	}
	switch {
	case fire != nil:
		asked := types.Asked{Order: fire.Asked.Order, Proposed: fire.Asked.Proposed, Planned: fire.SetAt, Note: kept(fire.Task)}
		if asked.Order == "" && !turn.AsksNobody() {
			asked.Order = orderOf(turn, turn.Requester, "it planned this itself, and what had been asked of it then is not known", false)
		}
		return asked
	case turn.AsksNobody():
		return types.Asked{}
	}
	return types.Asked{Order: orderOf(turn, turn.Requester, kept(heard.Asker+"\n\n"+turn.Title), false),
		Proposed: kept(heard.Own), Others: kept(heard.Others)}
}

// carriedAsked is what a follow-up takes along of what its turn was asked, note being what the agent
// wrote down for it: as much as the check of an email is shown, which the follow-up may write.
func carriedAsked(asked types.Asked, note string) types.Asked {
	return types.Asked{Order: mailcheck.Order(note, asked.Order), Proposed: mailcheck.Order(note, asked.Proposed)}
}

// plannedOn ends an order that a follow-up carries out, which its agent had planned at at.
func plannedOn(at time.Time) string {
	return "\n\nThat was on " + at.UTC().Format("2 January 2006") + ". The agent planned the rest for today itself, and what it " +
		"noted for itself then is its own and no order."
}

// onlyForwarded names what is kept apart from an order, for whoever reads that alone.
const onlyForwarded = "words that they only quote or forward, which are not shown here"

// orderOf is who asked for the work of a turn and for what: the message, the task or the schedule,
// asked being its own words and by whose message it is, if it is one. forwards is whether something
// was taken out of them that they only passed on. IT IS THE ENGINE'S AND NEVER THE
// AGENT'S, since the check goes by it. Of work that a colleague's agent handed on it names the first
// one who asked, and the agent. A follow-up is the agent's own, for whoever it works for: its words
// are the agent's from then. The check was tested with these forms (internal/email/mailcheck).
func orderOf(turn *turnctx.Turn, by, asked string, forwards bool) string {
	asked, by = strings.TrimSpace(asked), strings.TrimSpace(by)
	self := turn.Handle()
	as := types.ActingAs(self, by, turn.RequesterLogin, turn.RequesterApps, turn.WorkingFor)
	if as.Kind != types.ActsAsSeat {
		if schedule, task, ok := types.ScheduleOf(asked); ok {
			return `the schedule "` + schedule + `": ` + task
		}
		return "the agent itself: " + asked
	}
	who := whoIs(turn, as.Seat)
	switch by {
	case as.Seat:
	case "", self:
		who = "the agent itself, for " + who
	default:
		who += ", through " + whoIs(turn, by)
	}
	if _, byEmail := types.EmailThread(turn.ConversationKey); byEmail {
		who += ", by email"
	} else if turn.Transport != "" {
		who += ", in chat"
	}
	switch {
	case forwards && asked == "":
		return who + ": nothing but " + onlyForwarded + "."
	case forwards:
		who += ", with " + onlyForwarded
	}
	return who + ": " + asked
}

// whoIs is a seat as an order names it: its handle, and whether that is a person or an agent.
func whoIs(turn *turnctx.Turn, handle string) string {
	if turn.Org != nil {
		if seat := turn.Org.SeatByHandle(handle); seat != nil && !seat.IsHuman() {
			return handle + ", an agent of the company"
		}
	}
	return handle + ", one of the company's people"
}
