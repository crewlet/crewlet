package builtin

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/agent/prefetch"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/email/mailcheck"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/words"
)

// maxAsked bounds each part of what a turn was asked, which every part of the turn carries: as much as
// the longest chat message has (chatlet.MaxBody), and the first and the last of what is longer.
const maxAsked = 32 << 10

// Woke is what woke a turn, by who wrote it: Ours is the company's own words, and Others what somebody
// else wrote or may have written.
type Woke struct{ Ours, Others string }

// AskedOf is who asked for the work of a turn and for what. THE ENGINE SAYS IT, ONCE, WHEN THE TURN
// BEGINS, and never the turn's own model, since the check of an email goes by it. heard is what the
// chat thread that woke the turn had said before, and fire the follow-up that did, nil for any other.
//
// WHOEVER IS OUTSIDE ORDERS NOTHING. A colleague who hands on a ticket didn't necessarily write it, so
// of that the order says that there is something, and the agent has read it. Of work that an email
// started it names nobody: what a colleague wrote stands in the book of emails alone, where
// [sendEmail.orderIn] reads it.
func AskedOf(turn *turnctx.Turn, woke Woke, heard prefetch.Heard, fire *types.FollowUpFire) types.TurnAsked {
	kept := func(words string) string {
		return textcut.Middle(redact.Secrets(strings.TrimSpace(words)), maxAsked, "")
	}
	switch {
	case fire != nil:
		asked := types.TurnAsked{Asked: fire.Asked, Planned: fire.SetAt, Note: kept(fire.Task)}
		if asked.Order == "" && !turn.AsksNobody() {
			asked.Order = orderOf(turn, turn.Requester, "it planned this itself, and what had been asked of it then is not known", "")
		}
		return asked
	case turn.AsksNobody():
		return types.TurnAsked{}
	}
	// AN AGENT'S EARLIER MESSAGES ARE NO ORDER EITHER where an outsider's words came with its work.
	if w := turn.WorkingFor; w != nil && w.WordsOf != "" && !byPeople(turn, []string{turn.Requester}) {
		heard.Asker, heard.Others = "", heard.Asker+"\n\n"+heard.Others
	}
	apart := ""
	if woke.Others != "" {
		apart = maybeOthers
	}
	order := orderOf(turn, turn.Requester, kept(heard.Asker+"\n\n"+woke.Ours), apart)
	return types.TurnAsked{Asked: types.Asked{Order: order, Proposed: kept(heard.Own)}, Others: kept(heard.Others + "\n\n" + woke.Others)}
}

// Said is what somebody wrote to a turn's run while that worked.
type Said struct {
	// By is who: a seat by its handle, anybody else of the company by their login, and nobody where
	// it was somebody outside.
	By []string
	// Orders is whether the order goes on with it: an answer to a question of the agent's, or a word
	// of whoever the work is for or who leads the agent. Everything else is something that it read.
	// Where an outsider's words came with the work it goes by who wrote it alone ([SaidSince.to]).
	Orders bool
	// Question is the agent's own that it answers, "" for none.
	Question string
	Words    string
}

// SaidSince is what was written to the run of turn since that began, the answers to its questions
// first. AN ORDER GROWS WHILE THE AGENT WORKS: "Which supplier?", and then "Tom, for 12 EUR each".
type SaidSince func(ctx context.Context, turn string) ([]Said, error)

// to is what was written to turn's run since. A node that keeps no runs has nothing.
//
// WHERE AN OUTSIDER'S WORDS CAME WITH SOMEBODY ELSE'S WORK, WHO WROTE IS ALL THAT COUNTS (ADR-0109): each of
// the company's people orders there, however they stand to the run, and nobody else does. An agent that answers,
// or writes for whom the work is for, may do it on the outsider's words.
func (s SaidSince) to(ctx context.Context, turn *turnctx.Turn) ([]Said, error) {
	if s == nil {
		return nil, nil
	}
	said, err := s(ctx, turn.RunID)
	if err != nil {
		return nil, err
	}
	if w := turn.WorkingFor; w != nil && w.WordsOf != "" {
		for i := range said {
			said[i].Orders = byPeople(turn, said[i].By)
		}
	}
	return said, nil
}

// free reports whether the work of turn, whose ceiling is c, goes by no outsider's words: none came with it, or one
// of the company's people has written to this run themselves since ([SaidSince.to]).
func (s SaidSince) free(ctx context.Context, turn *turnctx.Turn, c authz.Ceiling) (bool, error) {
	if c.WordsOf == "" {
		return true, nil
	}
	said, err := s.to(ctx, turn)
	return slices.ContainsFunc(said, func(s Said) bool { return s.Orders }), err
}

// byPeople reports whether each of by, and somebody at all, is one of the company's people, by the chart
// that turn has: a seat it doesn't place is nobody's.
func byPeople(turn *turnctx.Turn, by []string) bool {
	return len(by) > 0 && turn.Org != nil && !slices.ContainsFunc(by, func(handle string) bool {
		seat := turn.Org.SeatByHandle(handle)
		return seat == nil || !seat.IsHuman()
	})
}

// goOn adds to asked what was written to turn's run since ([SaidSince.to]).
func (s SaidSince) goOn(ctx context.Context, turn *turnctx.Turn, asked *types.TurnAsked) error {
	said, err := s.to(ctx, turn)
	if err != nil {
		return err
	}
	for _, one := range said {
		text, by := redact.Secrets(strings.TrimSpace(one.Words)), "somebody outside the company"
		if len(one.By) > 0 {
			seats := make([]words.Said, len(one.By))
			for i, seat := range one.By {
				seats[i] = words.Said(whoIs(turn, seat))
			}
			by = words.And(seats)
		}
		switch {
		case !one.Orders:
			asked.Others = with(asked.Others, by+": "+text)
		case one.Question == "":
			asked.Order = with(asked.Order, "While the agent worked on it, "+by+", wrote to it: "+text)
		default:
			asked.Order = with(asked.Order, "While the agent worked on it, "+by+", answered its question: "+text)
			asked.Proposed = with(asked.Proposed, redact.Secrets(one.Question))
		}
	}
	return nil
}

// with is said with more behind it, once: the order of an email that this very run wrote has more already.
// It goes by whole paragraphs, or "take 4" would be lost behind "take 40".
func with(said, more string) string {
	const apart = "\n\n"
	if more = strings.TrimSpace(more); more == "" || strings.Contains(apart+said+apart, apart+more+apart) {
		return said
	}
	return strings.TrimSpace(said + apart + more)
}

// carriedAsked is what a follow-up takes along of what its turn was asked, note being what the agent
// wrote down for it: as much as the check of an email that it may write is shown.
func carriedAsked(asked types.Asked, note string) types.Asked {
	return types.Asked{Order: mailcheck.Order(note, asked.Order), Proposed: mailcheck.Order(note, asked.Proposed)}
}

// plannedOn ends the order of a turn that its agent had planned at at.
func plannedOn(at time.Time) string {
	return "\n\nOn " + at.UTC().Format("2 January 2006") + " the agent planned the rest for today itself. What it noted for " +
		"itself then is its own and no order."
}

// What is kept apart from an order, for whoever reads that alone.
const (
	onlyForwarded = "words that they only quote or forward, which are not shown here"
	maybeOthers   = "words that may be somebody else's, which count as something that the agent read"
)

// orderOf is who asked for the work of a turn and for what: the message, the task or the schedule,
// asked being its own words and by whose message it is, if it is one. apart names what was taken out
// of them because somebody else wrote it, "" for nothing. IT IS THE ENGINE'S AND NEVER THE
// AGENT'S, since the check goes by it. Of work that a colleague's agent handed on it names the first
// one who asked, and the agent. A follow-up is the agent's own, for whoever it works for: its words
// are the agent's from then. The check was tested with these forms (internal/email/mailcheck).
func orderOf(turn *turnctx.Turn, by, asked, apart string) string {
	asked, by = strings.TrimSpace(asked), strings.TrimSpace(by)
	self := turn.Handle()
	as := types.ActingAs(self, by, turn.RequesterLogin, turn.RequesterApps, turn.WorkingFor)
	who := "the agent itself"
	if as.Kind == types.ActsAsSeat {
		who = whoIs(turn, as.Seat)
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
	} else if schedule, task, ok := types.ScheduleOf(asked); ok {
		return `the schedule "` + schedule + `": ` + task
	}
	switch {
	case apart != "" && asked == "":
		return who + ": nothing but " + apart + "."
	case apart != "":
		who += ", with " + apart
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
