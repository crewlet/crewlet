package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/book/booktest"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/emailwake"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// twoAgentsDoc is [emailDoc] with a second agent.
const twoAgentsDoc = emailDoc + "  - {name: Ben, llm: big}\n"

// seatedEmailCompany is [emailCompany] with its chart, by which an agent is found.
func seatedEmailCompany(t *testing.T, doc string) *Company {
	t.Helper()
	c := emailCompany(t, doc)
	chart, err := c.Config.Organization()
	if err != nil {
		t.Fatalf("the company's chart: %v", err)
	}
	c.Org = chart
	return c
}

// sharedBook is a book in memory that tells every server over it when it moved, as the rows
// of each one do. Its clock is its test's, and as far ahead of that as the test says.
type sharedBook struct {
	booktest.Book
	servers []*Engine

	// at is for the next two, which the book asks for in the middle of a question.
	at     sync.Mutex
	ahead  time.Duration
	domain string // the company's, behind the @ of its agents

	mu     sync.Mutex
	unread bool   // whether nothing can be read out of it
	behind bool   // whether its rows lack every email, as those of a node can for a moment
	atBody func() // runs before a text is read, where it is set
}

func newSharedBook() *sharedBook {
	b := &sharedBook{domain: "agents.example.com"}
	b.Book = booktest.New(func() book.Limits {
		l := book.Limits{Now: b.now(), Domain: b.agentsAt(), Space: 1 << 30,
			Agent:  func(string) (received, sent coord.Caps) { return nil, nil },
			Agents: func() []string { return []string{"maya", "ben"} }}
		for i, p := range period.Periods {
			l.Windows[i] = period.At(p, l.Now, time.UTC)
		}
		return l
	})
	return b
}

// now is the book's own clock, and passes puts it ahead by d, so that no test has to wait.
func (b *sharedBook) now() time.Time {
	b.at.Lock()
	defer b.at.Unlock()
	return time.Now().UTC().Add(b.ahead)
}

func (b *sharedBook) passes(d time.Duration) {
	b.at.Lock()
	defer b.at.Unlock()
	b.ahead += d
}

// agentsAt is the domain of the company's emails, and moves has it be another one from now on.
func (b *sharedBook) agentsAt() string {
	b.at.Lock()
	defer b.at.Unlock()
	return b.domain
}

func (b *sharedBook) moves(domain string) {
	b.at.Lock()
	defer b.at.Unlock()
	b.domain = domain
}

func (b *sharedBook) moved() {
	for _, e := range b.servers {
		e.emailMoves.Tell()
	}
}

func (b *sharedBook) End(ctx context.Context, id uuid.UUID, by string, o email.Outcome) error {
	defer b.moved()
	return b.Book.End(ctx, id, by, o)
}

func (b *sharedBook) Body(ctx context.Context, id uuid.UUID) (email.Body, error) {
	b.mu.Lock()
	before := b.atBody
	b.mu.Unlock()
	if before != nil {
		before()
	}
	return b.Book.Body(ctx, id)
}

func (b *sharedBook) List(ctx context.Context, f email.Filter) ([]email.Message, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.unread:
		return nil, false, errors.New("nobody answers")
	case b.behind:
		return nil, false, nil
	}
	return b.Book.List(ctx, f)
}

// before has run run before a text is read.
func (b *sharedBook) before(run func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.atBody = run
}

// handedOver is the queue of a server, which keeps what is published in it.
type handedOver struct {
	queue.EventQueue

	mu      sync.Mutex
	events  []*events.Event
	refuses bool
}

func (q *handedOver) Publish(_ context.Context, topic string, ev *events.Event) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch {
	case q.refuses:
		return errors.New("the broker is away")
	case topic != topics.NotificationsInbound || ev.Source != emailwake.Source:
		return fmt.Errorf("an email is handed over to %s, from %q", topic, ev.Source)
	}
	q.events = append(q.events, ev)
	return nil
}

// refuse has it take nothing from now on, or take everything again.
func (q *handedOver) refuse(refuses bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.refuses = refuses
}

// mailLoop is a mail server at work with its door open, in the time of its test.
type mailLoop struct {
	*testing.T
	e      *Engine
	fleet  *coordmem.Fleet
	book   *sharedBook
	handed *handedOver
	seen   *metrics.Recorder
	taken  int
}

// loopOf starts the server called node of a fleet, over a book that it shares, once ready has
// had it. It walks lanes, or where that is nil only the one that wakes agents, so that a test of
// it can say for itself what became of an answer.
func loopOf(t *testing.T, fleet *coordmem.Fleet, b *sharedBook, node string, lanes func(allEmails) []emailLane,
	ready ...func(e *Engine)) *mailLoop {

	t.Helper()
	s := &mailLoop{T: t, fleet: fleet, book: b, handed: &handedOver{},
		e: readyEmailNode(t, fleet, node, seatedEmailCompany(t, twoAgentsDoc))}
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	b.servers = append(b.servers, s.e)
	s.seen, s.e.metrics = rec, rec
	s.e.backends.Queue, s.e.email.book, s.e.externalBase = s.handed, b, "https://crewlet.example.com"
	s.e.pauses.known, s.e.pauses.pauses = true, map[uuid.UUID]coord.SeatPause{}
	if lanes == nil {
		lanes = func(b allEmails) []emailLane { return s.e.emailLanes(b)[:1] }
	}
	s.e.email.tests = []emailTest{(&scriptedTest{answer: coord.MailYes}).test("lock", true, true)}
	s.e.email.workers = []emailWorker{s.e.emailAsker(s.e.email.tests[0]), s.e.emailLoopWorker(lanes)}
	for _, of := range ready {
		of(s.e)
	}
	s.e.startEmail(t.Context())
	t.Cleanup(s.e.stopEmail)
	synctest.Wait()
	return s
}

// since are the wakes that were handed over since the last call, once all there is to do now
// is done.
func (s *mailLoop) since() (woken []emailwake.Request, wakes []*events.Event) {
	s.Helper()
	synctest.Wait()
	s.handed.mu.Lock()
	defer s.handed.mu.Unlock()
	wakes, s.handed.events = s.handed.events, nil
	for _, ev := range wakes {
		w, ok := events.DataAs[*types.RawWebhook](ev)
		if !ok {
			s.Fatalf("a wake is published as %T", ev.Data)
		}
		r, err := emailwake.Decode(*w)
		if err != nil {
			s.Fatalf("a wake doesn't read as one: %v", err)
		}
		woken = append(woken, r)
	}
	return woken, wakes
}

// takes has the book take the next email, which both models found fine.
func (s *mailLoop) takes(who email.Who, agent string) uuid.UUID {
	s.Helper()
	s.taken++
	from, err := mailtext.ParseAddress(fmt.Sprintf("writer@client-%d.example", s.taken))
	if err != nil {
		s.Fatal(err)
	}
	party, text := email.Party{Who: who, Address: from, Proof: "DKIM"}, fmt.Sprintf("Text %d.", s.taken)
	if who == email.WhoPerson {
		party.Seat = "dana"
	}
	got, err := s.book.Take(s.Context(), email.Arrival{Case: email.Case{Writer: party, Copy: text}, With: "prompt 1",
		SPF: true, Kind: email.KindMail, MessageID: fmt.Sprintf("%d@client.example", s.taken), To: []email.Target{{Agent: agent}},
		Original: strings.NewReader(text), Size: int64(len(text)),
		Word: email.WordFine, Looks: []email.Look{{Entry: "a", Word: email.WordFine}}})
	if err != nil || got.State != email.StateAccepted {
		s.Fatalf("the email is %q: %v", got.State, err)
	}
	s.book.moved()
	return got.ID
}

// message is an email as the book has it now, once all there is to do now is done.
func (s *mailLoop) message(id uuid.UUID) email.Message {
	s.Helper()
	synctest.Wait()
	found, _, err := s.book.List(s.Context(), email.Filter{ID: id})
	if err != nil || len(found) != 1 {
		s.Fatalf("the email is in the book %d times: %v", len(found), err)
	}
	return found[0]
}

// answers has the agent of in answer it, and the check say word about that. another is
// whether it is one more beside an answer that went.
func (s *mailLoop) answers(in uuid.UUID, word email.Word, another bool) uuid.UUID {
	s.Helper()
	m := s.message(in)
	s.taken++
	got, err := s.book.Write(s.Context(), email.Draft{ID: uuid.Must(uuid.NewV7()), Thread: m.Thread, Answers: m.ID,
		Agent: m.Agent, Another: another, Body: email.Body{Text: fmt.Sprintf("Answer %d.", s.taken), Bytes: []byte("finished")}})
	if err != nil || got.State != email.StateChecking {
		s.Fatalf("the answer is %q for %q: %v", got.State, got.Reason, err)
	}
	by := fmt.Sprintf("claim %d", s.taken)
	if _, err := s.book.Claim(s.Context(), got.ID, by); err != nil {
		s.Fatalf("claim the check of the answer: %v", err)
	}
	if err := s.book.End(s.Context(), got.ID, by, email.Outcome{Word: word}); err != nil {
		s.Fatalf("end the check of the answer: %v", err)
	}
	return got.ID
}

// delivered are wakes as they reach the inbox of maya, through the notification service.
func delivered(t *testing.T, c *Company, wakes ...*events.Event) (inbox []*events.Event) {
	t.Helper()
	reg := partyRegistry(c.Org, nil)
	for _, wake := range wakes {
		inbox = append(inbox, deliveredWith(t, c.Org, reg, "maya", emailwake.Parser{}, emailwake.Prompt{}, wake))
	}
	return inbox
}

// turnsOn hands maya's dispatcher each batch of what reached her inbox, and says on which of
// it her turns started.
func turnsOn(t *testing.T, stands func(context.Context, string, []*events.Event) []*events.Event,
	batches ...[]*events.Event) (started []uuid.UUID) {

	t.Helper()
	d := &Dispatcher{Completions: ledgerstore.NewMemoryCompletions(), Ledgered: inbox.Ledgered, StandingEmails: stands,
		Turn: func(_ context.Context, r Request) (turn.Result, error) {
			for _, ev := range r.Events {
				started = append(started, ev.ID)
			}
			return turn.Result{}, nil
		}}
	for _, batch := range batches {
		if res := d.Dispatch(t.Context(), "maya", batch); res.Outcome != queue.OutcomeAck {
			t.Fatalf("a batch of wakes is not settled: %+v", res)
		}
	}
	return started
}

// oneByOne is each of evs as a batch of its own.
func oneByOne(evs []*events.Event) (batches [][]*events.Event) {
	for _, ev := range evs {
		batches = append(batches, []*events.Event{ev})
	}
	return batches
}

// AN EMAIL WAKES ITS AGENT ONCE, however many servers look at it and however often it is
// handed over: the wake's id is the email's, so one email is one turn. It is handed over
// again after one, four and twelve hours, in case it got lost.
//
// Mutation: give each wake an id of its own, or forget to tell the book that it was handed.
func TestAnEmailWakesItsAgentOnce(t *testing.T) {
	t.Parallel()
	var wakes []*events.Event
	var id uuid.UUID
	synctest.Test(t, func(t *testing.T) {
		fleet, shared := coordmem.NewFleet(), newSharedBook()
		a, b := loopOf(t, fleet, shared, "node-a", nil), loopOf(t, fleet, shared, "node-b", nil)
		id = a.takes(email.WhoOutsider, "maya")
		handed := func(when string, least, most int) {
			t.Helper()
			var all []emailwake.Request
			for _, s := range []*mailLoop{a, b} {
				woken, sent := s.since()
				all, wakes = append(all, woken...), append(wakes, sent...)
			}
			if len(all) < least || len(all) > most {
				t.Errorf("%s it was handed over %d times, want %d to %d", when, len(all), least, most)
			}
			for _, r := range all {
				if r.Email != id || r.Agent != "maya" || r.State != email.StateAccepted || r.Text != "Text 1." ||
					r.Original != "https://crewlet.example.com"+emailwake.OriginalPath(id) {
					t.Errorf("%s maya was handed %+v", when, r)
				}
			}
		}
		// Each of the two servers may see it first, or both at once.
		handed("at once", 1, 2)
		if m := a.message(id); m.State != email.StateHanded {
			t.Errorf("once handed over the email is %q", m.State)
		}
		time.Sleep(59 * time.Minute)
		handed("before an hour is over", 0, 0)
		time.Sleep(2 * time.Minute)
		handed("after an hour", 1, 2)
		time.Sleep(3 * time.Hour)
		handed("after four", 1, 2)
		time.Sleep(8 * time.Hour)
		handed("after twelve", 1, 2)
		time.Sleep(11*time.Hour + 50*time.Minute)
		handed("until the day is over", 0, 0)
	})
	reached := delivered(t, seatedEmailCompany(t, twoAgentsDoc), wakes...)
	if started := turnsOn(t, nil, oneByOne(reached)...); !slices.Equal(started, []uuid.UUID{id}) {
		t.Errorf("%d copies of one wake started turns on %v, want one on %s", len(wakes), started, id)
	}
}

// A WAKE THAT GOT LOST IS HANDED AGAIN, within two minutes where the queue took none, and
// after an hour where it took one that nobody worked. A day after the email came nobody is
// woken any more: whoever wrote it gets the fixed sentence.
//
// Mutation: tell the book that an email was handed before it is, or hand over one that has
// waited too long.
func TestAWakeThatGotLostIsHandedAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := loopOf(t, coordmem.NewFleet(), newSharedBook(), "node-a", nil)
		s.handed.refuse(true)
		id := s.takes(email.WhoPerson, "maya")
		if woken, _ := s.since(); len(woken) > 0 || s.message(id).State != email.StateAccepted {
			t.Fatalf("premise: a queue that is away took %d wakes", len(woken))
		}
		s.handed.refuse(false)
		time.Sleep(2 * emailEvery)
		if woken, _ := s.since(); len(woken) != 1 || woken[0].Email != id {
			t.Fatalf("two minutes after the queue was back the email was handed over %d times, want once", len(woken))
		}
		time.Sleep(time.Hour)
		if woken, _ := s.since(); len(woken) != 1 || woken[0].Email != id {
			t.Errorf("an hour later the email was handed over %d times, want once more", len(woken))
		}
		time.Sleep(20 * time.Hour)
		s.since()
		time.Sleep(4 * time.Hour)
		if woken, _ := s.since(); len(woken) > 0 {
			t.Errorf("a day after it came the email was handed over once more")
		}
		if m := s.message(id); m.State != email.StateClosed || m.Reason != book.ReasonSentence {
			t.Errorf("a day after it came the email is %q for %q, want closed with the fixed sentence", m.State, m.Reason)
		}
	})
}

// WHAT THERE IS TO TELL ABOUT ONE EMAIL IS TOLD EACH TIME: that it is to be written in other
// words, once more, and that it was stopped in the end. All three are about the same row,
// and each starts a turn of its own.
//
// Mutation: make the id of a wake of the row alone, or of the row and the state.
func TestTheSecondThingToTellIsTold(t *testing.T) {
	t.Parallel()
	var wakes []*events.Event
	synctest.Test(t, func(t *testing.T) {
		s := loopOf(t, coordmem.NewFleet(), newSharedBook(), "node-a", nil)
		in := s.takes(email.WhoPerson, "maya")
		s.since()
		var draft uuid.UUID
		// Nobody waits any longer once an answer has gone, and so the agent hears of the
		// next one and not whoever wrote.
		went := s.answers(in, email.WordSend, false)
		by := "delivery"
		if _, err := s.book.Claim(t.Context(), went, by); err != nil {
			t.Fatal(err)
		}
		if err := s.book.Ahead(t.Context(), went, by); err != nil {
			t.Fatal(err)
		}
		if err := s.book.End(t.Context(), went, by, email.Outcome{State: email.StateDelivered}); err != nil {
			t.Fatal(err)
		}
		for n, want := range []struct {
			word     email.Word
			state    email.State
			rewrites int
		}{
			{email.WordRewriteSecret, email.StateRewrite, 1},
			{email.WordRewritePrivate, email.StateRewrite, 2},
			{email.WordStop, email.StateStopped, 2},
		} {
			id := s.answers(in, want.word, true)
			if n == 0 {
				draft = id
			} else if id != draft {
				t.Fatalf("other words are another email: %s, want %s", id, draft)
			}
			time.Sleep(16 * time.Minute)
			woken, sent := s.since()
			wakes = append(wakes, sent...)
			if len(woken) != 1 || woken[0].Email != draft || woken[0].State != want.state || woken[0].Rewrites != want.rewrites {
				t.Fatalf("maya is told %+v, want that her email is %s after %d rewrites", woken, want.state, want.rewrites)
			}
		}
	})
	reached := delivered(t, seatedEmailCompany(t, twoAgentsDoc), slices.Concat(wakes, wakes)...)
	if started := asText(turnsOn(t, nil, oneByOne(reached)...)); len(started) != 3 || len(slices.Compact(started)) != 3 {
		t.Errorf("three things to tell, each of them handed over twice, started turns on %v, want one each", started)
	}
}

func asText(ids []uuid.UUID) []string {
	var out []string
	for _, id := range ids {
		out = append(out, id.String())
	}
	slices.Sort(out)
	return out
}

// THE EMAIL OF A PAUSED AGENT WAITS, and nobody else's behind it. It is handed over once the
// agent goes on. One that has waited a day gets the fixed sentence, for the pause is nothing
// that whoever wrote it knows of. A server that has not read who is paused wakes nobody.
//
// Mutation: leave the paused agents out of the question for what is due, or take pauses
// nobody has read yet as none.
func TestAPausedAgentsEmailWaits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := loopOf(t, coordmem.NewFleet(), newSharedBook(), "node-a", nil)
		seat, err := s.e.seatID("maya")
		if err != nil {
			t.Fatal(err)
		}
		pauses := func(known, paused bool) {
			s.e.pauses.mu.Lock()
			defer s.e.pauses.mu.Unlock()
			s.e.pauses.known, s.e.pauses.pauses = known, map[uuid.UUID]coord.SeatPause{}
			if paused {
				s.e.pauses.pauses[seat] = coord.SeatPause{}
			}
		}
		woken := func(when string, want ...uuid.UUID) {
			t.Helper()
			got, _ := s.since()
			var ids []uuid.UUID
			for _, r := range got {
				ids = append(ids, r.Email)
			}
			if !slices.Equal(asText(ids), asText(want)) {
				t.Errorf("%s %v were handed over, want %v", when, ids, want)
			}
		}
		pauses(false, false)
		first := s.takes(email.WhoPerson, "ben")
		woken("before the pauses were read")
		pauses(true, true)
		hers, bens := s.takes(email.WhoPerson, "maya"), s.takes(email.WhoPerson, "ben")
		woken("while maya is paused", first, bens)
		time.Sleep(5 * time.Hour)
		s.since()
		if m := s.message(hers); m.State != email.StateAccepted {
			t.Errorf("while maya is paused her email is %q, want that it waits", m.State)
		}
		pauses(true, false)
		time.Sleep(emailEvery)
		woken("once maya goes on", hers)

		pauses(true, true)
		late := s.takes(email.WhoOutsider, "maya")
		time.Sleep(24*time.Hour + emailEvery)
		got, _ := s.since()
		if slices.ContainsFunc(got, func(r emailwake.Request) bool { return r.Email == late }) {
			t.Error("a paused agent was woken")
		}
		if m := s.message(late); m.State != email.StateClosed || m.Reason != book.ReasonSentence {
			t.Errorf("after a day of pause the email is %q for %q, want closed with the fixed sentence", m.State, m.Reason)
		}
	})
}

// NOTHING IS HANDED OVER ONCE EMAIL IS STOPPED, not even what a server was in the middle of:
// it asks again right before the wake leaves. The email is handed over once email is on.
//
// Mutation: ask only as the step begins.
func TestAnEmailInHandAsEmailStopsWakesNobody(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := loopOf(t, coordmem.NewFleet(), newSharedBook(), "node-a", nil)
		reads, goesOn := make(chan struct{}), make(chan struct{})
		s.book.before(func() {
			close(reads)
			<-goesOn
		})
		id := s.takes(email.WhoPerson, "maya")
		<-reads
		s.book.before(nil)
		stop := stopEmailOf(t, s.fleet)
		close(goesOn)
		if woken, _ := s.since(); len(woken) > 0 {
			t.Fatalf("after email was stopped %d wakes left", len(woken))
		}
		liftEmailStop(t, s.fleet, stop)
		if woken, _ := s.since(); len(woken) != 1 || woken[0].Email != id {
			t.Errorf("once email was on again %d wakes left, want the one that was in hand", len(woken))
		}
	})
}

// script is a lane whose step does what its test says, and what was seen of it.
type script struct {
	mu        sync.Mutex
	begun     []uuid.UUID
	now, most int // steps at work, and the most there were at once
}

// lane is the lane over emails in state, of which atOnce are worked at once.
func (c *script) lane(name string, atOnce int, state email.State, step func(ctx context.Context, m email.Message) error) emailLane {
	return emailLane{name: name, states: []email.State{state}, most: func() int { return atOnce },
		step: func(_, work context.Context, m email.Message) error {
			count := func(by int) {
				c.mu.Lock()
				defer c.mu.Unlock()
				c.now += by
				c.most = max(c.most, c.now)
			}
			count(1)
			defer count(-1)
			c.mu.Lock()
			c.begun = append(c.begun, m.ID)
			c.mu.Unlock()
			return step(work, m)
		}}
}

// since is on what steps were begun since the last call, and how many were at work at once.
func (c *script) since() (begun []uuid.UUID, most int) {
	synctest.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	begun, most, c.begun, c.most = c.begun, c.most, nil, c.now
	return begun, most
}

// NO LANE WAITS FOR ANOTHER, and each works as many emails at once as it may and none twice:
// a delivery that takes an hour holds up the next one, where one is the most, and no wake
// and no check. How long each step took is counted for its lane.
//
// Mutation: walk the lanes one after another, begin a step on an email in hand, wait for a
// step before the next look, or count every step as one of the same lane.
func TestNoLaneWaitsForAnother(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var agents, checks, deliveries script
		over := make(chan struct{})
		slow := func(ctx context.Context, _ email.Message) error {
			select {
			case <-over:
			case <-ctx.Done():
			}
			return nil
		}
		shared := newSharedBook()
		s := loopOf(t, coordmem.NewFleet(), shared, "node-a", func(b allEmails) []emailLane {
			return []emailLane{
				agents.lane("agents", 1, email.StateAccepted, func(ctx context.Context, m email.Message) error {
					return b.End(ctx, m.ID, "", email.Outcome{State: email.StateHanded})
				}),
				checks.lane("checks", 2, email.StateChecking, slow),
				deliveries.lane("deliveries", 1, email.StateWaiting, slow),
			}
		})
		var ins []uuid.UUID
		for range 6 {
			ins = append(ins, s.takes(email.WhoPerson, "maya"))
		}
		synctest.Wait()
		for _, in := range ins[:2] {
			s.answers(in, email.WordSend, false)
		}
		for _, in := range ins[2:5] {
			m := s.message(in)
			if _, err := shared.Write(t.Context(), email.Draft{ID: uuid.Must(uuid.NewV7()), Thread: m.Thread, Answers: in, Agent: "maya",
				Body: email.Body{Text: "Answer.", Bytes: []byte("finished")}}); err != nil {
				t.Fatal(err)
			}
		}
		shared.moved()
		time.Sleep(10 * time.Minute)
		if begun, most := deliveries.since(); len(begun) != 1 || most != 1 {
			t.Errorf("deliveries: %d begun and %d at once, want one that is under way", len(begun), most)
		}
		if begun, most := checks.since(); len(begun) != 2 || most != 2 {
			t.Errorf("checks: %d begun and %d at once, want two that are under way", len(begun), most)
		}
		agents.since()
		late := s.takes(email.WhoPerson, "ben")
		if begun, _ := agents.since(); !slices.Equal(begun, []uuid.UUID{late}) {
			t.Errorf("behind a slow delivery and two slow checks wakes were begun on %v, want on %s at once", begun, late)
		}
		close(over)
		if begun, most := deliveries.since(); len(begun) != 1 || most != 1 {
			t.Errorf("once the delivery was over %d more were begun and %d at once, want the next one", len(begun), most)
		}
		if begun, _ := checks.since(); len(begun) != 1 {
			t.Errorf("once both checks were over %d more were begun, want the third", len(begun))
		}
		took := map[string]uint64{}
		for _, m := range s.seen.Read() {
			if m.Name == metrics.EmailStepDuration {
				took[m.Attrs["step"]] += m.Count
			}
		}
		if want := (map[string]uint64{"agents": 7, "checks": 3, "deliveries": 2}); !maps.Equal(took, want) {
			t.Errorf("the steps that were timed are %v, want %v", took, want)
		}
	})
}

// WHAT MAY NOT GO SIDE BY SIDE IS NOT BEGUN, AND HIDES NOTHING BEHIND IT. A lane is told
// before each step which emails are in hand: here an agent takes one at a time, so the second
// email of one agent waits for the first, and the email of another one behind it does not.
//
// Mutation: ask the lane once for several steps, or don't tell it what is in hand.
func TestALaneIsToldWhatIsInHand(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var lane script
		over := make(chan struct{})
		s := loopOf(t, coordmem.NewFleet(), newSharedBook(), "node-a", func(b allEmails) []emailLane {
			l := lane.lane("agents", 3, email.StateAccepted, func(ctx context.Context, m email.Message) error {
				select {
				case <-over:
				case <-ctx.Done():
					return ctx.Err()
				}
				return b.End(ctx, m.ID, "", email.Outcome{State: email.StateHanded})
			})
			l.ripe = func(_ context.Context, inHand []emailBegun) (r email.Ripe, err error) {
				for _, m := range inHand {
					r.Agents = append(r.Agents, m.Agent)
				}
				return r, nil
			}
			return []emailLane{l}
		})
		var ids []uuid.UUID
		for _, agent := range []string{"maya", "maya", "ben"} {
			ids = append(ids, s.takesQuietly(agent))
			time.Sleep(time.Second) // or all three would be due at once, in no order
		}
		first, second, other := ids[0], ids[1], ids[2]
		s.book.moved()
		if begun, _ := lane.since(); !slices.Equal(asText(begun), asText([]uuid.UUID{first, other})) {
			t.Errorf("steps were begun on %v, want on the first of each agent, %s and %s", begun, first, other)
		}
		close(over)
		if begun, _ := lane.since(); !slices.Equal(begun, []uuid.UUID{second}) {
			t.Errorf("once maya's first was over steps were begun on %v, want on %s", begun, second)
		}
	})
}

// A STEP THAT FAILS IS "LATER", ALONE: also one that breaks off with a defect. What is due
// behind it goes on at once, and the failed one is begun again after a minute, not at every
// look. The log names the lane and what failed, once.
//
// Mutation: begin a failed step again at the next look, or leave the failed ones out of how
// many emails are asked for.
func TestAStepThatFailsHoldsUpNobody(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		var lane script
		var mu sync.Mutex
		bad := map[uuid.UUID]bool{}
		s := loopOf(t, coordmem.NewFleet(), newSharedBook(), "node-a", func(b allEmails) []emailLane {
			return []emailLane{lane.lane("agents", 1, email.StateAccepted, func(ctx context.Context, m email.Message) error {
				mu.Lock()
				broken, known := bad[m.ID]
				mu.Unlock()
				switch {
				case broken:
					panic("Dear Sir or Madam")
				case known:
					return errors.New("the store is away")
				}
				return b.End(ctx, m.ID, "", email.Outcome{State: email.StateHanded})
			})}
		})
		mu.Lock()
		fails, breaks := s.takesQuietly("maya"), s.takesQuietly("maya")
		bad[fails], bad[breaks] = false, true
		mu.Unlock()
		s.book.moved()
		if begun, _ := lane.since(); !slices.Equal(asText(begun), asText([]uuid.UUID{fails, breaks})) {
			t.Fatalf("steps were begun on %v, want on both", begun)
		}
		good := s.takes(email.WhoPerson, "ben")
		if begun, _ := lane.since(); !slices.Equal(begun, []uuid.UUID{good}) {
			t.Errorf("behind two that fail steps were begun on %v, want on the good one alone", begun)
		}
		time.Sleep(emailEvery - time.Second)
		if begun, _ := lane.since(); len(begun) > 0 {
			t.Errorf("within a minute steps were begun again on %v", begun)
		}
		time.Sleep(2 * time.Second)
		if begun, _ := lane.since(); !slices.Equal(asText(begun), asText([]uuid.UUID{fails, breaks})) {
			t.Errorf("a minute later steps were begun on %v, want on both that failed", begun)
		}
	})
	logs.mu.Lock()
	defer logs.mu.Unlock()
	said := logs.buf.String()
	if strings.Contains(said, "Dear Sir") || !strings.Contains(said, "email_worker_failing") || !strings.Contains(said, "loop: agents: ") {
		t.Errorf("the log has to name the lane that fails and none of anybody's words:\n%s", said)
	}
}

// takesQuietly is [mailLoop.takes] of a colleague's email, without a word to the servers.
func (s *mailLoop) takesQuietly(agent string) uuid.UUID {
	s.Helper()
	servers := s.book.servers
	s.book.servers = nil
	defer func() { s.book.servers = servers }()
	return s.takes(email.WhoPerson, agent)
}

// A BURST OF EMAILS COSTS NO COLLEAGUE A MESSAGE. An agent is handed three of its new writers
// at a time, so its inbox does not fill up with strangers. And their wakes are none that the
// company's limit of wakes a second counts or drops, since a colleague's message that second
// would be the one that is lost.
//
// Mutation: leave [notify.Routed.Bounded] out of the parser, or ask the valve for it.
func TestABurstOfEmailsCostsNoColleagueAMessage(t *testing.T) {
	t.Parallel()
	var wakes []*events.Event
	synctest.Test(t, func(t *testing.T) {
		s := loopOf(t, coordmem.NewFleet(), newSharedBook(), "node-a", nil)
		for range 10 {
			s.takes(email.WhoOutsider, "maya")
		}
		colleague := s.takes(email.WhoPerson, "maya")
		woken, sent := s.since()
		if len(woken) != 4 || !slices.ContainsFunc(woken, func(r emailwake.Request) bool { return r.Email == colleague }) {
			t.Fatalf("of ten new writers and a colleague %d were handed over at once, want three and the colleague", len(woken))
		}
		wakes = sent
		time.Sleep(time.Hour + emailEvery)
		if woken, _ := s.since(); len(woken) == 0 {
			t.Error("the others were not handed over after an hour")
		}
	})

	c, q := seatedEmailCompany(t, twoAgentsDoc), memory.New()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.Background()) })
	id, _ := c.Org.AgentIDFor(c.Org.AgentSeatByHandle("maya"))
	reached := make(chan string, len(wakes)+1)
	if err := q.Subscribe(t.Context(), topics.AgentInbox(id), "collect", func(_ context.Context, ev *events.Event) queue.Result {
		n, _ := events.DataAs[*types.ExternalNotification](ev)
		reached <- n.NotificationSource
		return queue.Ack()
	}); err != nil {
		t.Fatal(err)
	}
	reg := partyRegistry(c.Org, nil)
	chat := oneRoute{source: "chat", out: notify.Routed{To: notify.Recipient{Handle: "maya"},
		Inbound: notify.Inbound{Source: "chat", EventType: "message", Sender: "dana", Body: "Can you look at this?"}}}
	svc, err := notify.New(notify.Options{Queue: q, Registry: func() *notify.Registry { return reg },
		Prompts: notify.NewPrompts(emailwake.Prompt{}), Parsers: []notify.Parser{emailwake.Parser{}, chat},
		Valve: &oneOfEach{asked: map[string]int{}}, RateLimit: func() int { return 1 }})
	if err != nil {
		t.Fatal(err)
	}
	for _, wake := range append(wakes, rawDelivery(t, "chat", nil), rawDelivery(t, "chat", nil)) {
		if res := svc.Handle(t.Context(), wake); res.Outcome != queue.OutcomeAck {
			t.Fatalf("a delivery is not settled: %+v", res)
		}
	}
	close(reached)
	var got []string
	for source := range reached {
		got = append(got, source)
	}
	if want := []string{"email", "email", "email", "email", "chat"}; !slices.Equal(got, want) {
		t.Errorf("where one wake a second is let through %v reached maya, want every email and the first message", got)
	}
}

// oneOfEach is a valve that lets as many wakes through as its limit says, and then none.
type oneOfEach struct{ asked map[string]int }

func (v *oneOfEach) Allow(_ context.Context, bucket string, limit int, _ time.Time) (bool, error) {
	v.asked[bucket]++
	return v.asked[bucket] <= limit, nil
}

func (*oneOfEach) Reopens(now time.Time) time.Time { return now.Add(time.Second) }

// AN EMAIL THAT GOT ITS SENTENCE STARTS NO TURN, though its wake waited in the agent's inbox
// all the while: nothing is sent after the sentence, and the work would be for nobody. Nor
// does one that somebody erased. What still waits for a turn gets it, also out of the same
// batch, and so does one that the book can't be asked about or whose row has yet to come.
//
// Mutation: leave the question out of the gates, or read a book that doesn't answer, or one
// that is behind, as a no.
func TestAnEmailThatGotItsSentenceStartsNoTurn(t *testing.T) {
	t.Parallel()
	shared := newSharedBook()
	s := &mailLoop{T: t, book: shared, e: emailNode(coordmem.NewFleet(), "node-a", seatedEmailCompany(t, twoAgentsDoc))}
	s.e.email.book = shared
	reaches := func(id uuid.UUID) *events.Event {
		t.Helper()
		found, _, err := shared.List(t.Context(), email.Filter{ID: id})
		if err != nil || len(found) != 1 {
			t.Fatalf("the email is in the book %d times: %v", len(found), err)
		}
		w, err := emailwake.Encode(emailwake.Of(found[0], "Text.", ""))
		if err != nil {
			t.Fatal(err)
		}
		ev := events.New(w, events.NewTrace())
		ev.Source = emailwake.Source
		return delivered(t, s.e.Company(), ev)[0]
	}
	late, erased := s.takes(email.WhoOutsider, "maya"), s.takes(email.WhoPerson, "maya")
	hasSentence, isErased := reaches(late), reaches(erased)
	shared.passes(25 * time.Hour)
	if err := shared.End(t.Context(), late, "", email.Outcome{State: email.StateClosed}); err != nil {
		t.Fatalf("close the email that waited a day: %v", err)
	}
	if _, err := shared.Delete(t.Context(), email.Filter{ID: erased}); err != nil {
		t.Fatal(err)
	}
	stands := s.takes(email.WhoPerson, "maya")
	waits := reaches(stands)
	got := turnsOn(t, s.e.standingEmails, []*events.Event{hasSentence}, []*events.Event{isErased},
		[]*events.Event{hasSentence, isErased, waits})
	if !slices.Equal(got, []uuid.UUID{stands}) {
		t.Errorf("turns started on %v, want on %s alone: one got its sentence and one was erased", got, stands)
	}
	shared.behind = true
	if got := turnsOn(t, s.e.standingEmails, []*events.Event{waits, isErased}); !slices.Equal(got, []uuid.UUID{stands}) {
		t.Errorf("where the rows are behind turns started on %v, want on %s alone", got, stands)
	}
	shared.unread = true
	if got := turnsOn(t, s.e.standingEmails, []*events.Event{hasSentence}); !slices.Equal(got, []uuid.UUID{late}) {
		t.Errorf("where the book can't be asked turns started on %v, want on %s", got, late)
	}
}
