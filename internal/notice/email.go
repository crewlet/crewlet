package notice

import (
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/words"
)

// ClassEmailBudgetSpent is an email budget with nothing left in a window that is open now. Its
// subject is the company or the agent's seat. Its Name is `new-sent-day-2026-12-29-maya`: `outsiders`
// or `new` where the part of those alone is used up, the direction, the period, the day the window
// ends, so that the budget used up again in the next one is another notice, and the agent. THE AGENT
// STANDS IN IT TOO, since the Inbox tells two rows of one class apart by the name alone, AND STANDS
// LAST: a handle may have hyphens and may be any of the other words, so in front it could read as them.
const ClassEmailBudgetSpent = "email_budget_spent"

// SpentEmail is an email budget with nothing left in a window that is open now.
type SpentEmail struct {
	// Agent is empty for the whole company's. Received is which of the two directions it counts,
	// the other being what is sent.
	Agent    string
	Received bool
	Period   period.Period
	Ends     time.Time
	Limit    int
	// Share is whose part of it is used up, where that alone is, and Part what they may use of it
	// together. Where nothing is left for anybody it is [book.ShareAll].
	Share book.Share
	Part  int
	// Setting is where the limit is raised, empty for a mail domain that has only begun to send.
	Setting string
}

// FromEmailBudgets is one notice for each of spent, which closes when its window ends or the limit
// is raised.
func FromEmailBudgets(spent []SpentEmail) []Notice {
	out := make([]Notice, 0, len(spent))
	for _, s := range spent {
		n := Notice{Class: ClassEmailBudgetSpent, Subject: advisor.Subject{Kind: advisor.SubjectCompany}}
		name := []string{s.direction(), string(s.Period), s.Ends.UTC().Format(time.DateOnly)}
		if s.Share != book.ShareAll {
			name = append([]string{string(s.Share)}, name...)
		}
		if s.Agent != "" {
			n.Subject = advisor.Subject{Kind: advisor.SubjectSeat, Seat: s.Agent}
			name = append(name, s.Agent)
		}
		n.Subject.Name = strings.Join(name, "-")
		n.Title, n.Person = s.words()
		out = append(out, n)
	}
	return Merge(out)
}

func (s SpentEmail) direction() string {
	if s.Received {
		return "received"
	}
	return "sent"
}

// words are the notice as whoever runs the company reads it. A BUDGET FOR SENDING STOPS WHAT COMES
// IN AS WELL, which the limit alone doesn't let anybody guess: an email is taken only where an
// answer to it could go out.
func (s SpentEmail) words() (title, person string) {
	who, whom, now := "The company", "", "this "+string(s.Period)
	if s.Agent != "" {
		who, whom = s.Agent, " for "+s.Agent
	}
	if s.Period == period.Day {
		now = "today"
	}
	may := "send"
	if s.Received {
		may = "receive"
	}
	limit := fmt.Sprintf("%s may %s %s a %s", who, may, words.Count(s.Limit, "email", "emails"), s.Period)
	switch {
	case s.Share == book.ShareNew:
		title = "No more emails from new writers come in" + whom + " " + now
		person = fmt.Sprintf("%s, and people whom no agent has answered yet have %d of them together. Those are used "+
			"up, and everybody else still gets in.", limit, s.Part)
	case s.Share != book.ShareAll:
		title = "No more emails from " + s.Share.Whose() + " come in" + whom + " " + now
		person = fmt.Sprintf("%s, and %s have %d of them together, whether an agent has answered them or not. Those are "+
			"used up, and your own people and what the company listed still get in.", limit, s.Share.Whose(), s.Part)
	case s.Received:
		title = "No more emails come in" + whom + " " + now
		person = limit + ", and that many have come in."
	default:
		title = "No more emails go out" + whom + " " + now
		person = limit + ", and that many have gone out or are kept for answers still to come. New emails" + whom +
			" aren't taken either, since no answer to them could go out."
	}
	person += fmt.Sprintf(" This ends with the %s", s.Period)
	if s.Setting == "" {
		return title, person + ". No setting raises it: the company's mail domain has only begun to send, and may send more " +
			"after every three days on which it does."
	}
	where := "in the company's settings"
	if strings.HasPrefix(s.Setting, "email_budget.") {
		where = "of " + s.Agent + "'s role"
	}
	return title, person + fmt.Sprintf(", or once an administrator raises %s %s.", s.Setting, where)
}
