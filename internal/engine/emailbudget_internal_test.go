package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/book/booktest"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/period"
)

// budgetedDoc is a company in which one agent has a budget of its own.
var budgetedDoc = strings.NewReplacer("  postmaster: maya\n", `  postmaster: maya
  budget: {received: {day: 4, month: 100}, sent: {week: 4}}
  seat_budget: {received: {day: 3}, sent: {day: 10}}
`, "  - {name: Maya, llm: big}\n", `  - {name: Maya, llm: big, email_budget: {sent: {day: 5}}}
  - {name: Ben, llm: big}
  - {name: Kim, llm: big}
`).Replace(emailDoc)

// askedBook is a company's book in memory, held to the budgets of its settings, that counts who
// asks it how email stands.
type askedBook struct {
	booktest.Book
	asked int
	// uncounted is why it can't say what is used up, and unread why not when an email came, nil where it can.
	uncounted, unread error
}

func newAskedBook(c *Company) *askedBook {
	return &askedBook{Book: booktest.New(func() book.Limits {
		all := c.Config.EmailCeilings()
		l := book.Limits{Now: time.Now().UTC(), Domain: string(c.Config.Email.Domain), Space: 1 << 30,
			Received: all.Received, Sent: all.Sent,
			Agent: func(handle string) (received, sent coord.Caps) {
				its := c.Config.SeatEmailCeilings(handle)
				return its.Received, its.Sent
			},
			Agents: func() []string { return advisor.AgentHandles(c.Config) }}
		for i, p := range period.Periods {
			l.Windows[i] = period.At(p, l.Now, c.Config.Location())
		}
		return l
	})}
}

func (b *askedBook) Used(ctx context.Context) ([]email.Used, error) {
	b.asked++
	if b.uncounted != nil {
		return nil, b.uncounted
	}
	return b.Book.Used(ctx)
}

func (b *askedBook) WayIn(ctx context.Context) (time.Time, error) {
	b.asked++
	if b.unread != nil {
		return time.Time{}, b.unread
	}
	return b.Book.WayIn(ctx)
}

// silentBook is a company's book that nobody hears from, as one whose log has no leader: whoever asks
// waits for as long as they care to.
type silentBook struct{ booktest.Book }

func (silentBook) Used(ctx context.Context) ([]email.Used, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (silentBook) WayIn(ctx context.Context) (time.Time, error) {
	<-ctx.Done()
	return time.Time{}, ctx.Err()
}

// takes has the book take an email from this writer to these agents, brought by a server that the
// writer's domain lists or by any other.
func (b *askedBook) takes(t *testing.T, from string, bySPF bool, to ...string) email.Standing {
	t.Helper()
	writer, err := mailtext.ParseAddress(from)
	if err != nil {
		t.Fatal(err)
	}
	b.asked++
	a := email.Arrival{Case: email.Case{Writer: email.Party{Who: email.WhoOutsider, Address: writer}, Copy: fmt.Sprint("Text ", b.asked)},
		With: "prompt 1", SPF: bySPF, Own: bySPF, Kind: email.KindMail, MessageID: uuid.NewString() + "@client.example", Original: strings.NewReader("text"),
		Size: 4, Word: email.WordFine, Looks: []email.Look{{Entry: "big", Word: email.WordFine}}}
	for _, agent := range to {
		a.To = append(a.To, email.Target{Agent: agent})
	}
	got, err := b.Take(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// WHOEVER RUNS THE COMPANY SEES WHAT IS LEFT OF EACH BUDGET, received and sent apart and window by
// window: of the company's, of one that an agent has for itself, and of any other agent's that is
// nearly used up, since that agent takes nothing more soon. What is kept for answers still to come
// is not left. What one more email hears is said of the whole, of the outsiders' part and of the new
// writers', with a date only where one is known. A budget names the setting it stands at, and the slow
// start of a young domain none.
//
// Mutation: show every agent, or none without a budget of its own; count what is kept as left; have
// a part hear what the whole does, or a date where only answers still to come fill a budget; or name
// a setting for the slow start.
func TestTheStatusSaysWhatIsLeftOfEachEmailBudget(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := emailCompany(t, budgetedDoc)
		e, b := readyEmailNode(t, coordmem.NewFleet(), "node-a", c), newAskedBook(c)
		e.email.book = b
		for i, to := range []string{"maya", "kim", "kim"} {
			if got := b.takes(t, fmt.Sprintf("writer@client-%d.example", i), true, to); i < 2 && got.State != email.StateAccepted {
				t.Fatalf("email %d is %q for %q", i, got.State, got.Room.Limit)
			}
		}
		state, err := e.EmailState(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		// What each line says: used and kept of the limit, then of the outsiders' part and the new writers'.
		room := func(r EmailRoom) string {
			said := fmt.Sprintf("%d+%d of %d, %d left, %s, %s", r.Used, r.Held, r.Limit, r.Left, r.State, r.May)
			if !r.Until.IsZero() {
				said += " until " + r.Until.Format(time.DateOnly)
			}
			return said
		}
		var got []string
		for _, b := range state.Budgets {
			said := fmt.Sprintf("%s %s a %s: %s", cmp.Or(b.Agent, "all"), b.Counts, b.Period, room(b.EmailRoom))
			for _, its := range b.Shares {
				said += fmt.Sprintf("; %s %s", its.Of, room(its.EmailRoom))
				if its.Percent == 0 || its.Percent != its.Of.Percent() {
					t.Errorf("%s: %s are said to have %d hundredths of it, want %d", said, its.Of.Whose(), its.Percent, its.Of.Percent())
				}
			}
			got = append(got, said+"; at "+b.Setting+b.Low)
			if want := period.At(b.Period, time.Now().UTC(), time.UTC).End; !b.ResetsAt.Equal(want) {
				t.Errorf("%s starts anew at %s, want %s", got[len(got)-1], b.ResetsAt, want)
			}
		}
		want := []string{
			"all received a day: 2+0 of 4, 2 left, ok, yes; outsiders 2+0 of 3, 1 left, ok, yes; " +
				"new 2+0 of 2, 0 left, refusing, later until 2000-01-02; at email.budget.received.day",
			"all received a month: 2+0 of 100, 98 left, ok, yes; outsiders 2+0 of 75, 73 left, ok, yes; " +
				"new 2+0 of 50, 48 left, ok, yes; at email.budget.received.month",
			"all sent a day: 0+2 of 50, 48 left, ok, yes; outsiders 0+2 of 38, 36 left, ok, yes; new 0+2 of 25, 23 left, ok, yes; at " +
				"The company's limit for a day is low because its mail domain is new. It rises by itself after every 3 days on which it sends, " +
				"and no setting raises it.",
			"all sent a week: 0+2 of 4, 2 left, ok, yes; outsiders 0+2 of 3, 1 left, ok, yes; " +
				"new 0+2 of 2, 0 left, refusing, later; at email.budget.sent.week",
			"maya sent a day: 0+1 of 5, 4 left, ok, yes; outsiders 0+1 of 4, 3 left, ok, yes; " +
				"new 0+1 of 3, 2 left, ok, yes; at email_budget.sent.day",
		}
		if !slices.Equal(got, want) {
			t.Errorf("the budgets are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}

		// ONE THAT EVERY AGENT HAS IS SHOWN ONCE IT IS NEARLY USED UP.
		e.epoch.current.Store(emailCompany(t, strings.Replace(budgetedDoc, "{received: {day: 4, month: 100}, sent: {week: 4}}", "{received: {day: 100}}", 1)))
		*c = *e.Company()
		b.takes(t, "writer@client-8.example", true, "ben")
		b.takes(t, "writer@client-9.example", true, "ben")
		budgets, err := e.EmailBudgets(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if i := slices.IndexFunc(budgets, func(b EmailBudget) bool { return b.Agent == "ben" }); i < 0 ||
			budgets[i].Setting != "email.seat_budget.received.day" || budgets[i].Shares[1].Left != 0 {
			t.Errorf("ben's budget, whose part for new writers is used up, isn't shown: %+v", budgets)
		}
	})
}

// WHAT IS KEPT FOR ANSWERS FILLS A BUDGET AS WHAT IS USED UP DOES, since no other email gets those places:
// the notice that administrators get goes by this state. One that every agent has is shown from nine
// tenths on, before its agent takes nothing more. WHAT IS GONE FROM IT IS GONE FROM EACH PART OF IT,
// whoever used it up: how much is left, how that stands, and what one more email hears until when.
//
// Mutation: go by what is used up alone, show a budget only once nothing is left of it, or let a part of
// it say any of the four as if there were no larger one, or none but the whole.
func TestWhatIsKeptForAnswersFillsABudget(t *testing.T) {
	t.Parallel()
	c, midnight := emailCompany(t, budgetedDoc), time.Date(2026, time.December, 30, 0, 0, 0, 0, time.UTC)
	used := func(agent string, of book.Share, used, held, limit int) email.Used {
		u := email.Used{Agent: agent, Counter: of.Named(book.CounterSent), Period: string(period.Day), Used: used, Held: held,
			Ceiling: limit, May: email.MayYes}
		if used+held >= limit {
			u.May = email.MayLater
		}
		if used >= limit {
			u.Opens = midnight
		}
		return u
	}
	for _, tc := range []struct {
		used, held int
		state      types.BudgetState
		shown      bool // where the budget is one that every agent has
	}{
		{0, 0, types.BudgetOK, false},
		{4, 4, types.BudgetOK, false},
		{4, 5, types.BudgetNear, true},
		{9, 0, types.BudgetNear, true},
		{0, 10, types.BudgetRefusing, true},
		{10, 0, types.BudgetRefusing, true},
		{9, 4, types.BudgetRefusing, true}, // as after the limit was lowered
	} {
		var all []email.Used
		for _, agent := range []string{"", "ben"} {
			all = append(all, used(agent, book.ShareAll, tc.used, tc.held, 10))
			for _, part := range book.Parts() { // outsiders have nothing of what is used up
				all = append(all, used(agent, part, 0, 0, 10))
			}
		}
		got := emailBudgets(c.Config, all)
		if len(got) == 0 || got[0].Agent != "" || got[0].State != tc.state || got[0].Left != max(0, 10-tc.used-tc.held) {
			t.Errorf("of 10 with %d used up and %d kept the company is shown %+v, want it %s", tc.used, tc.held, got, tc.state)
		}
		if shown := len(got) == 2 && got[1].Agent == "ben" && got[1].State == tc.state; shown != tc.shown || len(got) > 2 {
			t.Errorf("of 10 with %d used up and %d kept ben's is shown: %t, want %t", tc.used, tc.held, shown, tc.shown)
		}
		for _, its := range got[0].Shares {
			want := got[0].EmailRoom
			want.Used, want.Held = 0, 0
			if its.EmailRoom != want {
				t.Errorf("of 10 with %d used up and %d kept %s are said to have %+v, want %+v", tc.used, tc.held, its.Of.Whose(), its.EmailRoom, want)
			}
		}
	}

	// New writers are outsiders too, so they find what all of those have used up, and when that is over.
	got := emailBudgets(c.Config, []email.Used{used("", book.ShareAll, 8, 0, 10), used("", book.ShareOutsiders, 8, 0, 8),
		used("", book.ShareNew, 0, 5, 5)})
	want := EmailRoom{Held: 5, Limit: 5, State: types.BudgetRefusing, May: email.MayLater, Until: midnight}
	if len(got) != 1 || got[0].State != types.BudgetOK || got[0].Shares[1].EmailRoom != want {
		t.Errorf("where outsiders have used up their part the budgets are %+v, want %+v of new writers", got, want)
	}
}

// WHOEVER ASKS FOR THE BUDGETS IS NEVER KEPT WAITING FOR LONG: a book whose log has no leader would keep an
// administrator's other notices, and every alarm, from the dashboard, which waits ten seconds.
//
// Mutation: wait for as long as the caller may.
func TestABookThatSaysNothingHoldsNobodyUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := emailCompany(t, emailDoc)
		e := readyEmailNode(t, coordmem.NewFleet(), "node-a", c)
		e.email.book = silentBook{}
		began := time.Now()
		got, err := e.EmailBudgets(t.Context())
		if took := time.Since(began); took > 5*time.Second || !errors.Is(err, context.DeadlineExceeded) || got != nil {
			t.Errorf("of a book that says nothing the budgets are %+v (%v), after %v", got, err, took)
		}
	})
}

// ONLY AN EMAIL WHOSE SPF FITS SHOWS THAT THE WAY IN IS OPEN. A signed one can be brought by
// anybody, from this very server too, so with that alone nobody can tell, and is told how to try
// it. A book that doesn't answer is not one without such an email, and what it can't say of this
// takes nothing from the budgets, nor the other way round. NONE OF IT OPENS OR SHUTS A
// DOOR, and with email off the book is asked nothing, since its first question makes the
// company's keys.
//
// Mutation: take any email for one from outside, answer a book that is away as an empty one, throw away
// the budgets with the way in, or ask it with email off, for the status or for the budgets alone.
func TestOnlyAFittingSPFProvesTheWayIn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := emailCompany(t, emailDoc)
		e, b := readyEmailNode(t, coordmem.NewFleet(), "node-a", c), newAskedBook(c)
		e.email.book = b
		state := func() EmailState {
			t.Helper()
			got, err := e.EmailState(t.Context())
			if err != nil || got.WayIn == nil || len(got.Off) != 0 {
				t.Fatalf("a company with email answers %+v (%v)", got, err)
			}
			return got
		}
		unseen := state().WayIn
		if unseen.Answer != coord.MailCantTell || !unseen.Last.IsZero() || !strings.Contains(unseen.Said, "port 25") ||
			!strings.Contains(unseen.Do, "from a mailbox elsewhere") {
			t.Errorf("before anybody wrote, the way in is %+v", unseen)
		}
		b.takes(t, "tom@customer.example", false, "maya")
		if got := state().WayIn; *got != *unseen {
			t.Errorf("after an email that a signature alone proves, the way in is %+v", got)
		}
		time.Sleep(time.Minute)
		came := time.Now()
		b.takes(t, "tom@customer.example", true, "maya")
		time.Sleep(time.Minute)
		b.takes(t, "eve@other.example", false, "maya")
		if got := state().WayIn; got.Answer != coord.MailYes || !got.Last.Equal(came) || got.Do != "" {
			t.Errorf("after an email that SPF proves, the way in is %+v, want it seen at %s", got, came)
		}

		away := errors.New("no data node answers")
		b.uncounted = away
		if got := state(); got.WayIn.Answer != coord.MailYes || got.Budgets != nil {
			t.Errorf("where nobody says what is used up, the way in is %+v and the budgets are %+v", got.WayIn, got.Budgets)
		}
		b.uncounted, b.unread = nil, away
		if got := state(); got.WayIn.Answer != coord.MailCantTell || got.WayIn.Said == unseen.Said || len(got.Budgets) == 0 {
			t.Errorf("where nobody says when an email came, the way in is %+v and the budgets are %+v", got.WayIn, got.Budgets)
		}

		e.epoch.current.Store(emailCompany(t, strings.Replace(emailDoc, "enabled: true", "enabled: false", 1)))
		before := b.asked
		if got, err := e.EmailState(t.Context()); err != nil || got.WayIn != nil || got.Budgets != nil || b.asked != before {
			t.Errorf("with email off the state is %+v (%v), and the book was asked %d times", got, err, b.asked-before)
		}
		if got, err := e.EmailBudgets(t.Context()); err != nil || got != nil || b.asked != before {
			t.Errorf("with email off the budgets are %+v (%v), and the book was asked %d times", got, err, b.asked-before)
		}
	})
}

// WHOEVER ASKS AND IS GONE BEFORE THE BOOK ANSWERS leaves no warning: nobody is told how email stands, and
// the book did nothing wrong. A page that is closed or asks anew does that all day long.
//
// Mutation: warn of that too, or of no book at all.
func TestABookIsUnreadOnlyForWhoeverStillAsks(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		c := emailCompany(t, emailDoc)
		e, b := readyEmailNode(t, coordmem.NewFleet(), "node-a", c), newAskedBook(c)
		e.email.book, b.unread, b.uncounted = b, errors.New("no data node answers"), errors.New("no data node answers")
		warned := func(ctx context.Context) (n int) {
			t.Helper()
			before := len(logs.records(t))
			if way, budgets := e.emailInBook(ctx); way.Answer != coord.MailCantTell || budgets != nil {
				t.Errorf("a book that says nothing answers %+v and %+v", way, budgets)
			}
			for _, line := range logs.records(t)[before:] {
				if line["msg"] == "email_book_unread" {
					n++
				}
			}
			return n
		}
		if n := warned(t.Context()); n != 2 {
			t.Errorf("a book that says neither of the two is told in %d warnings, want 2", n)
		}
		gone, leaves := context.WithCancel(t.Context())
		leaves()
		if n := warned(gone); n != 0 {
			t.Errorf("whoever had left by then is told in %d warnings, want none", n)
		}
	})
}
