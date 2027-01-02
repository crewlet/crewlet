package notice_test

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/notice"
	"github.com/crewlet/crewlet/internal/period"
)

// A USED UP EMAIL BUDGET IS SAID WITH WHAT IT STOPS, WHEN THAT ENDS AND WHAT RAISES IT: one for
// sending stops new emails too, one that only outsiders or only new writers have used up their part of
// stops nobody else, and a mail domain that has only begun to send is no setting. Each window is a
// notice of its own.
//
// Mutation: name the budget without its window, or a setting for the young domain.
func TestASpentEmailBudgetIsSaidOnceForEachWindow(t *testing.T) {
	t.Parallel()
	ends := time.Date(2026, 12, 29, 0, 0, 0, 0, time.FixedZone("", 3600))
	company := func(name string) advisor.Subject {
		return advisor.Subject{Kind: advisor.SubjectCompany, Name: name}
	}
	seat := func(name string) advisor.Subject {
		return advisor.Subject{Kind: advisor.SubjectSeat, Seat: "maya", Name: name}
	}
	for _, tc := range []struct {
		spent         notice.SpentEmail
		subject       advisor.Subject
		title, person string
	}{
		{notice.SpentEmail{Received: true, Period: period.Day, Ends: ends, Limit: 200, Setting: "email.budget.received.day"},
			company("received-day-2026-12-28"), "No more emails come in today",
			"The company may receive 200 emails a day, and that many have come in. This ends with the day, or once an " +
				"administrator raises email.budget.received.day in the company's settings."},
		{notice.SpentEmail{Agent: "maya", Period: period.Month, Ends: ends, Limit: 100, Setting: "email_budget.sent.month"},
			seat("sent-month-2026-12-28-maya"), "No more emails go out for maya this month",
			"maya may send 100 emails a month, and that many have gone out or are kept for answers still to come. New emails " +
				"for maya aren't taken either, since no answer to them could go out. This ends with the month, or once an " +
				"administrator raises email_budget.sent.month of maya's role."},
		{notice.SpentEmail{Agent: "maya", Received: true, Period: period.Week, Ends: ends, Limit: 9, Share: book.ShareNew, Part: 5,
			Setting: "email.seat_budget.received.week"},
			seat("new-received-week-2026-12-28-maya"), "No more emails from new writers come in for maya this week",
			"maya may receive 9 emails a week, and people whom no agent has answered yet have 5 of them together. Those are " +
				"used up, and everybody else still gets in. This ends with the week, or once an administrator raises " +
				"email.seat_budget.received.week in the company's settings."},
		{notice.SpentEmail{Period: period.Day, Ends: ends, Limit: 200, Share: book.ShareOutsiders, Part: 150, Setting: "email.budget.sent.day"},
			company("outsiders-sent-day-2026-12-28"), "No more emails from outsiders come in today",
			"The company may send 200 emails a day, and outsiders have 150 of them together, whether an agent has answered them " +
				"or not. Those are used up, and your own people and what the company listed still get in. This ends with the day, " +
				"or once an administrator raises email.budget.sent.day in the company's settings."},
		{notice.SpentEmail{Period: period.Day, Ends: ends, Limit: 50},
			company("sent-day-2026-12-28"), "No more emails go out today",
			"The company may send 50 emails a day, and that many have gone out or are kept for answers still to come. New emails " +
				"aren't taken either, since no answer to them could go out. This ends with the day. No setting raises it: the " +
				"company's mail domain has only begun to send, and may send more after every three days on which it does."},
	} {
		want := []notice.Notice{{Class: notice.ClassEmailBudgetSpent, Subject: tc.subject, Title: tc.title, Person: tc.person}}
		got := notice.FromEmailBudgets([]notice.SpentEmail{tc.spent, tc.spent})
		if !slices.EqualFunc(got, want, equalNotice) {
			t.Errorf("%+v is said as\n%+v, want\n%+v", tc.spent, got, want)
		}
		next := tc.spent
		next.Ends = ends.AddDate(0, 0, 1)
		if both := notice.FromEmailBudgets([]notice.SpentEmail{tc.spent, next}); len(both) != 2 {
			t.Errorf("used up in two windows it is %d notices, want one for each", len(both))
		}
	}
}

// NO TWO BUDGETS SHARE A NAME, whatever the agents are called: the Inbox takes two rows of one class and
// one name for the same.
//
// Mutation: put the agent before the rest, or leave the share or the direction out.
func TestNoTwoEmailBudgetsShareAName(t *testing.T) {
	t.Parallel()
	var spent []notice.SpentEmail
	for _, agent := range []string{"", "maya", "maya-new", "maya-outsiders", "new", "outsiders", "received", "sent-day"} {
		for _, share := range book.Shares() {
			for _, received := range []bool{true, false} {
				spent = append(spent, notice.SpentEmail{Agent: agent, Received: received, Share: share, Period: period.Day, Limit: 4, Part: 2})
			}
		}
	}
	names := map[string]bool{}
	for _, n := range notice.FromEmailBudgets(spent) {
		names[n.Subject.Name] = true
	}
	if len(names) != len(spent) {
		t.Errorf("%d budgets have %d names between them: %q", len(spent), len(names), slices.Sorted(maps.Keys(names)))
	}
}

// THE EMAIL BUDGETS ARE READ WITH EVERY OTHER NOTICE.
//
// Mutation: leave them out of Read.
func TestTheEmailBudgetsAreReadWithEveryOther(t *testing.T) {
	t.Parallel()
	emails := notice.FromEmailBudgets([]notice.SpentEmail{{Period: period.Day, Limit: 50}})
	if got := notice.Read(nil, notice.Alarms{}, nil, nil, nil, emails, nil, notedAt); len(got) != 1 || got[0].Class != notice.ClassEmailBudgetSpent {
		t.Errorf("the notices read are %+v", got)
	}
}
