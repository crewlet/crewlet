package engine

import (
	"context"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/words"
)

// WHAT THE BOOK OF ALL EMAILS SAYS TO WHOEVER RUNS THE COMPANY, beside the emails: how much of each
// budget is used up, and whether other mail servers get in. It is asked only while the settings
// have email on, since nobody gets in and nothing is received or sent otherwise.

// emailBookWait is how long somebody who asks what the book says of it waits for an answer. A data node
// answers in milliseconds. But what is used up is judged by the clock of the email log's leader, and while
// the log has none a question lasts for as long as it may. The dashboard waits ten seconds for all the
// notices of an administrator, the alarms among them, so half of that is left for the others.
const emailBookWait = 5 * time.Second

// emailInBook is what the book says of the way in and of the budgets. WHAT IT DOESN'T SAY takes nothing
// from the other one, nor from the rest of how email stands. THE WAY IN FIRST, which needs no leader.
func (e *Engine) emailInBook(asked context.Context) (*EmailWayIn, []EmailBudget) {
	ctx, over := context.WithTimeout(asked, emailBookWait)
	defer over()
	heard := func(of string, err error) {
		if err != nil && asked.Err() == nil { // whoever asked and has left is told nothing, and the book did nothing wrong
			log.WarnContext(ctx, "email_book_unread", "of", of, "error", err.Error(),
				"detail", "how the company's email stands is told without it")
		}
	}
	last, err := e.lastEmailFromOutside(ctx)
	heard("whether other mail servers get in", err)
	way := emailWayIn(last, err)
	budgets, err := e.EmailBudgets(ctx)
	heard("how much of each budget is used up", err)
	return &way, budgets
}

// EmailBudget is what the whole company or one agent may receive or send in one window that is
// open now, and how much of that is used up.
type EmailBudget struct {
	// Agent is empty for the whole company's.
	Agent string `json:"agent,omitempty"`
	// Counts is `received` or `sent`, and ResetsAt when the window ends.
	Counts   string        `json:"counts"`
	Period   period.Period `json:"period"`
	ResetsAt time.Time     `json:"resets_at"`
	EmailRoom
	// Shares are the parts of it that some of those who write have together, the largest first.
	Shares []EmailShare `json:"shares"`
	// Setting is where the limit stands: below `email` in the settings, or `email_budget` in the
	// agent's own role. It is empty for a mail domain that has only begun to send, whose limit
	// rises by itself and is no setting, and Low says so then.
	Setting string `json:"setting,omitempty"`
	Low     string `json:"low,omitempty"`
}

// EmailShare is one of those parts: that of all outsiders, or of those of them whom no agent has
// answered yet. What is gone from the larger ones is gone from it too ([EmailRoom.within]).
type EmailShare struct {
	Of book.Share `json:"of"`
	// Percent is its part of the limit.
	Percent int `json:"percent"`
	EmailRoom
}

// EmailRoom is how much of one limit on emails is used up.
type EmailRoom struct {
	Used int `json:"used"`
	// Held is the places that are kept for answers still to come, and Left what is there for every
	// other email.
	Held  int `json:"held"`
	Limit int `json:"limit"`
	Left  int `json:"left"`
	// State is `refusing` where nothing is left, so that email is turned away.
	State types.BudgetState `json:"state"`
	// May is what one more email hears of this limit: `later` for one that waits, and `no` for one
	// that is refused. Until is when there is room again, left out while there is, and where only
	// places kept for answers fill the limit, since nobody knows when that ends.
	May   email.May `json:"may"`
	Until time.Time `json:"until,omitzero"`
}

// newEmailRoom is u as others are shown it.
func newEmailRoom(u email.Used) EmailRoom {
	r := EmailRoom{Used: u.Used, Held: u.Held, Limit: u.Ceiling, Left: max(0, u.Ceiling-u.Used-u.Held), State: types.BudgetOK,
		May: u.May, Until: u.Opens}
	switch {
	case r.Left == 0:
		r.State = types.BudgetRefusing
	case float64(u.Used+u.Held) >= BudgetNearFraction*float64(u.Ceiling):
		r.State = types.BudgetNear
	}
	return r
}

// within is r as a part of a larger room: what that one lacks this one lacks too, whoever used it up.
func (r EmailRoom) within(larger EmailRoom) EmailRoom {
	r.Left = min(r.Left, larger.Left)
	states := []types.BudgetState{types.BudgetOK, types.BudgetNear, types.BudgetRefusing}
	if slices.Index(states, larger.State) > slices.Index(states, r.State) {
		r.State = larger.State
	}
	theirs, its := slices.Index(email.Mays, larger.May), slices.Index(email.Mays, r.May)
	if theirs > its || theirs == its && larger.Until.After(r.Until) {
		r.May, r.Until = larger.May, larger.Until
	}
	return r
}

// EmailBudgets is every budget of emails that whoever runs the company looks at: the company's
// own, those that an agent's role has for itself, and of all the others the ones that are nearly
// used up. None while the settings have email off. It answers or fails within [emailBookWait].
func (e *Engine) EmailBudgets(ctx context.Context) ([]EmailBudget, error) {
	c := e.Company()
	if c == nil || c.Config == nil || !c.Config.EmailOn() {
		return nil, nil
	}
	book, err := e.allEmails()
	if err != nil {
		return nil, err
	}
	ctx, over := context.WithTimeout(ctx, emailBookWait)
	defer over()
	used, err := book.Used(ctx)
	if err != nil {
		return nil, err
	}
	return emailBudgets(c.Config, used), nil
}

// emailBudgets are those of used that [Engine.EmailBudgets] shows, in the same order.
func emailBudgets(c *config.Company, used []email.Used) []EmailBudget {
	type window struct{ agent, counter, period string }
	of := map[window]email.Used{}
	for _, u := range used {
		of[window{u.Agent, u.Counter, u.Period}] = u
	}
	var out []EmailBudget
	for _, u := range used {
		if u.Counter != book.CounterReceived && u.Counter != book.CounterSent {
			continue
		}
		key, own := c.EmailBudgetKey(u.Agent, u.Counter)
		b := EmailBudget{Agent: u.Agent, Counts: u.Counter, Period: period.Period(u.Period), ResetsAt: u.Until,
			EmailRoom: newEmailRoom(u), Setting: key + "." + u.Period}
		smallest := b.EmailRoom
		for _, share := range book.Parts() {
			smallest = newEmailRoom(of[window{u.Agent, share.Named(u.Counter), u.Period}]).within(smallest)
			b.Shares = append(b.Shares, EmailShare{Of: share, Percent: share.Percent(), EmailRoom: smallest})
		}
		if !own && smallest.State == types.BudgetOK {
			continue
		}
		if u.Slow {
			b.Setting, b.Low = "", "The company's limit for a day is low because its mail domain is new. It rises by itself after every "+
				words.Count(book.SlowDays, "day", "days")+" on which it sends, and no setting raises it."
		}
		out = append(out, b)
	}
	return out
}
