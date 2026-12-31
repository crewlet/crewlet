package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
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
	"github.com/crewlet/crewlet/internal/email/mailcheck"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/emailwake"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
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
	unread bool        // whether nothing can be read out of it
	behind bool        // whether its rows lack every email, as those of a node can for a moment
	lost   error       // why no text can be read, nil where each can
	only   []uuid.UUID // the emails whose texts those are, and all where there is none
	atBody func()      // runs before a text is read, where it is set
	atDue  func()      // runs once, after what is due was read and before it is answered
}

func newSharedBook() *sharedBook {
	b := &sharedBook{domain: "agents.example.com"}
	b.Book = booktest.New(func() book.Limits {
		l := book.Limits{Now: b.now(), Domain: b.agentsAt(), Space: 1 << 30,
			Agent:  func(string) (received, sent coord.Caps) { return nil, nil },
			Agents: func() []string { return []string{"maya", "ben", "swe"} }}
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

func (b *sharedBook) Due(ctx context.Context, r email.Ripe) ([]email.Message, error) {
	due, err := b.Book.Due(ctx, r)
	b.mu.Lock()
	after, unread := b.atDue, b.unread
	b.atDue = nil
	b.mu.Unlock()
	if after != nil {
		after()
	}
	if unread {
		return nil, errors.New("nobody answers")
	}
	return due, err
}

func (b *sharedBook) Body(ctx context.Context, id uuid.UUID) (email.Body, error) {
	b.mu.Lock()
	before, lost := b.atBody, b.lost
	if len(b.only) > 0 && !slices.Contains(b.only, id) {
		lost = nil
	}
	b.mu.Unlock()
	if before != nil {
		before()
	}
	if lost != nil {
		return email.Body{}, lost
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

// answers has nothing be read out of it from now on, or everything again.
func (b *sharedBook) answers(does bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.unread = !does
}

// before has run run before a text is read.
func (b *sharedBook) before(run func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.atBody = run
}

// loses has no text be read any more because of err, or only none of these emails, or each again
// for nil.
func (b *sharedBook) loses(err error, only ...uuid.UUID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lost, b.only = err, only
}

// scriptedAccounts are the company's accounts as a test says they are: whose every address is,
// and the seat they are in. others are the accounts of whoever acts in one more seat, "" for one
// that has none.
type scriptedAccounts struct {
	mu            sync.Mutex
	account, seat string
	others        map[string]string
	err           error
}

func (s *scriptedAccounts) At(context.Context, mailtext.Address) (account, seat string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.account, s.seat, s.err
}

func (s *scriptedAccounts) In(_ context.Context, seat string) (account string, acts bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if account, acts = s.others[seat]; seat == s.seat {
		account, acts = s.account, s.account != ""
	}
	return account, acts, s.err
}

// alsoSit has these accounts be in these seats from now on, beside the one that has every address.
func (s *scriptedAccounts) alsoSit(others map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.others = others
}

// says has the accounts say so from now on.
func (s *scriptedAccounts) says(account, seat string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.account, s.seat, s.err = account, seat, err
}

// danaSits are the accounts of a company where every address is Dana's.
func danaSits() *scriptedAccounts { return &scriptedAccounts{account: "account of dana", seat: "dana"} }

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
	people *scriptedAccounts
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
	return serverOf(t, fleet, b, node, &scriptedTest{answer: coord.MailYes}, func(e *Engine) []emailWorker {
		if lanes == nil {
			lanes = func(b allEmails) []emailLane { return e.emailLanes(b)[:1] }
		}
		return []emailWorker{e.emailAsker(e.email.tests[0]), e.emailLoopWorker(lanes)}
	}, ready...)
}

// serverOf is [loopOf] of a server whose door stands as door says, and that runs workers.
func serverOf(t *testing.T, fleet *coordmem.Fleet, b *sharedBook, node string, door *scriptedTest,
	workers func(e *Engine) []emailWorker, ready ...func(e *Engine)) *mailLoop {

	t.Helper()
	s := &mailLoop{T: t, fleet: fleet, book: b, people: danaSits(), handed: &handedOver{},
		e: readyEmailNode(t, fleet, node, seatedEmailCompany(t, twoAgentsDoc))}
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	b.servers = append(b.servers, s.e)
	s.seen, s.e.metrics = rec, rec
	s.e.backends.Queue, s.e.email.book, s.e.externalBase = s.handed, b, "https://crewlet.example.com"
	s.e.email.people = s.people
	s.e.pauses.known, s.e.pauses.pauses = true, map[uuid.UUID]coord.SeatPause{}
	s.e.email.tests = []emailTest{door.test("lock", true, true)}
	s.e.email.workers = workers(s.e)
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
	party.Seat = map[email.Who]string{email.WhoPerson: "dana", email.WhoSystem: "Bills", email.WhoSite: "tool.example.com"}[who]
	got, err := s.book.Take(s.Context(), email.Arrival{Case: email.Case{Writer: party, Copy: text}, With: "prompt 1",
		SPF: true, Own: true, Kind: email.KindMail, MessageID: fmt.Sprintf("%d@client.example", s.taken), To: []email.Target{{Agent: agent}},
		Original: strings.NewReader(text), Size: int64(len(text)),
		Word: email.WordFine, Looks: []email.Look{{Entry: "a", Word: email.WordFine}}})
	if err != nil || got.State != email.StateAccepted {
		s.Fatalf("the email is %q: %v", got.State, err)
	}
	s.book.moved()
	return got.ID
}

// pauses has the server know that these agents are paused and no other, or not have read it yet.
func (s *mailLoop) pauses(known bool, agents ...string) {
	s.Helper()
	paused := map[uuid.UUID]coord.SeatPause{}
	for _, agent := range agents {
		seat, err := s.e.seatID(agent)
		if err != nil {
			s.Fatal(err)
		}
		paused[seat] = coord.SeatPause{}
	}
	s.e.pauses.mu.Lock()
	defer s.e.pauses.mu.Unlock()
	s.e.pauses.known, s.e.pauses.pauses = known, paused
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
	if _, err := s.book.Claim(s.Context(), s.message(got.ID), by); err != nil {
		s.Fatalf("claim the check of the answer: %v", err)
	}
	if err := s.book.End(s.Context(), got.ID, by, email.Outcome{Word: word}); err != nil {
		s.Fatalf("end the check of the answer: %v", err)
	}
	return got.ID
}

// sends has the agent of in answer it, and the delivery of the answer end as state.
func (s *mailLoop) sends(in uuid.UUID, state email.State) uuid.UUID {
	s.Helper()
	id, by := s.answers(in, email.WordSend, false), "delivery"
	if _, err := s.book.Claim(s.Context(), s.message(id), by); err != nil {
		s.Fatalf("claim the delivery of the answer: %v", err)
	}
	if err := s.book.Ahead(s.Context(), id, by); err != nil {
		s.Fatalf("tell the book that the answer goes out: %v", err)
	}
	if err := s.book.End(s.Context(), id, by, email.Outcome{State: state}); err != nil {
		s.Fatalf("end the delivery of the answer: %v", err)
	}
	return id
}

// delivered are wakes as they reach the inbox of maya, through the notification service.
func delivered(t *testing.T, c *Company, wakes ...*events.Event) (inbox []*events.Event) {
	t.Helper()
	reg := partyRegistry(c.Org)
	for _, wake := range wakes {
		inbox = append(inbox, deliveredWith(t, c.Org, reg, "maya", emailwake.Parser{}, emailwake.Prompt{}, wake))
	}
	return inbox
}

// turnsOn hands maya's dispatcher each batch of what reached her inbox, and says on which of
// it her turns started.
func turnsOn(t *testing.T, stands func(context.Context, string, []*events.Event) ([]*events.Event, besideAnswer),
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
// again after one, four and twelve hours, in case it got lost. Each says in which conversation it is, so that
// whoever may not read that has none of its words from the record of the wake.
//
// Mutation: give each wake an id of its own, forget to tell the book that it was handed, or hand it over without
// what it holds.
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
	for _, ev := range wakes {
		if want := executorkeep.EmailOf(types.EmailConversation(id)); ev.Emails != want {
			t.Errorf("a wake says that it holds %q, want %q", ev.Emails, want)
		}
	}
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
		s.sends(in, email.StateDelivered)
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
		s.pauses(false)
		first := s.takes(email.WhoPerson, "ben")
		woken("before the pauses were read")
		s.pauses(true, "maya")
		hers, bens := s.takes(email.WhoPerson, "maya"), s.takes(email.WhoPerson, "ben")
		woken("while maya is paused", first, bens)
		time.Sleep(5 * time.Hour)
		s.since()
		if m := s.message(hers); m.State != email.StateAccepted {
			t.Errorf("while maya is paused her email is %q, want that it waits", m.State)
		}
		s.pauses(true)
		time.Sleep(emailEvery)
		woken("once maya goes on", hers)

		s.pauses(true, "maya")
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

// AN AGENT HEARS WHAT BECAME OF ITS OWN EMAIL THOUGH NOBODY CAN READ WHAT IT WROTE, since that
// needs no text and nobody else will tell it: once, an hour after there was something to tell,
// for a store that is away comes back. An email that came is never handed over without its
// text, and of one that somebody erased nobody hears.
//
// Mutation: wait for the text for good, tell it at once, or hand over any email without one.
func TestAnAgentHearsWhatBecameOfAnEmailThatCantBeRead(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		s := loopOf(t, coordmem.NewFleet(), newSharedBook(), "node-a", nil)
		in, other := s.takes(email.WhoPerson, "maya"), s.takes(email.WhoPerson, "maya")
		s.since()
		s.book.loses(errors.New("the file is damaged"))
		failed := s.sends(in, email.StateUndelivered)
		s.takes(email.WhoPerson, "maya")
		time.Sleep(emailTextAwaited - emailEvery)
		if woken, _ := s.since(); len(woken) > 0 {
			t.Errorf("while what they say may be read again soon %d emails were handed over", len(woken))
		}
		time.Sleep(2 * emailEvery)
		woken, _ := s.since()
		if len(woken) != 1 || woken[0].Email != failed || woken[0].State != email.StateUndelivered || woken[0].Text != "" {
			t.Errorf("after an hour maya hears %+v, want that %s did not arrive, and nothing else", woken, failed)
		}
		s.book.loses(email.ErrLost)
		s.sends(other, email.StateUndelivered)
		time.Sleep(12 * time.Hour)
		if woken, _ := s.since(); len(woken) > 0 {
			t.Errorf("maya is told once more, or of an email that somebody erased: %+v", woken)
		}
	})
	logs.mu.Lock()
	defer logs.mu.Unlock()
	if said := strings.Count(logs.buf.String(), "email_told_without_text"); said != 1 {
		t.Errorf("the log says %d times that an email was told of without its text, want once", said)
	}
}

// WHAT NOBODY COULD HAND OVER FOR A DAY HOLDS UP NO CHECK FOR ONE MORE HOUR. Whoever wrote it has the fixed
// sentence by then, and their answer to that is checked at once, without the email that is lost.
//
// Mutation: begin the hour of a lost email with the first check that asks for it.
func TestAnEmailThatCouldNotBeHandedOverHoldsUpNoCheck(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := loopOf(t, coordmem.NewFleet(), newSharedBook(), "node-a", nil)
		s.book.loses(fmt.Errorf("its file is gone: %w", emaildomain.ErrUnreadable))
		lost := s.takes(email.WhoOutsider, "maya")
		time.Sleep(book.AnswerWithin + emailEvery)
		if m := s.message(lost); m.State != email.StateClosed || m.Reason != book.ReasonSentence {
			t.Fatalf("premise: after a day it is %q for %q, want closed with the fixed sentence", m.State, m.Reason)
		}
		shown, err := emailChecker{s.e}.earlier(t.Context(), email.Joined{Emails: []email.Earlier{{ID: lost, Name: "Tom"}}})
		if err != nil || shown != mailcheck.Lost("Tom") {
			t.Errorf("the check of their next email is shown %q of it, want that it is lost: %v", shown, err)
		}
	})
}

// THE WAKE OF AN ANSWER BRINGS WHAT MAYA WROTE FIRST, and who had asked her to, whether it went to
// somebody outside or to a colleague: no session of hers has either. So does each more email of
// theirs, until she has answered one. What ended without her is no answer: an automatic reply, a copy,
// and an email that got the fixed sentence while she was paused. Where only that first email can't be
// read, she hears of the answer without it. Told that her own email needs other words, she hears by
// whose order it was. Nobody's own conversation says that she began it.
//
// Mutation: ask for the agent's emails and not for the thread's, bring it for good, count any email
// that is closed as answered, or let whoever answered wait for a text that is damaged.
func TestTheWakeOfAnAnswerBringsWhatTheAgentWroteFirst(t *testing.T) {
	for _, who := range []email.Who{email.WhoOutsider, email.WhoPerson} {
		t.Run(string(who), func(t *testing.T) { theWakeBringsWhatTheAgentWroteFirst(t, who) })
	}
}

func theWakeBringsWhatTheAgentWroteFirst(t *testing.T, who email.Who) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		s := loopOf(t, coordmem.NewFleet(), newSharedBook(), "node-a", nil)
		const order = "jane, one of the company's people, in chat: Ask them for forty rungs."
		first := s.beginsOne(who, "tom@parts.example", order, email.WordRewriteSecret)
		time.Sleep(16 * time.Minute) // the call that wrote it may be waiting for the word
		if woken, _ := s.since(); len(woken) != 1 || woken[0].Email != first || woken[0].Text != "We need forty rungs." ||
			woken[0].Begun != (emailwake.Begun{At: s.message(first).At.Round(0), Subject: "Parts", Order: order}) {
			t.Fatalf("maya is told of her own email with %+v, want its order and its text once", woken)
		}
		lost := s.beginsOne(who, "eve@stones.example", order, email.WordSend)
		s.delivers(lost)
		for _, err := range []error{errors.New("the file is damaged"), email.ErrLost} { // or somebody deleted it a moment ago
			s.book.loses(err, lost)
			s.answersThat(lost)
			if woken, _ := s.since(); len(woken) != 1 || woken[0].Text == "" || woken[0].Begun != (emailwake.Begun{}) {
				t.Errorf("without its beginning (%v) an answer is handed over as %+v", err, woken)
			}
		}
		s.book.loses(nil)

		first = s.beginsOne(who, "ann@parts.example", order, email.WordSend)
		s.delivers(first)
		want := emailwake.Begun{At: s.message(first).At.Round(0), Subject: "Parts", Text: "We need forty rungs.", Order: order}

		// What nobody answered: their mail program says that they are away, one of theirs is a copy, and
		// one waits a day for her while she is paused.
		s.answersAs(first, func(a *email.Arrival) { a.Kind, a.Word, a.Looks = email.KindAutomatic, "", nil })
		s.answersAs(first, func(a *email.Arrival) { a.To = append([]email.Target{{Agent: "ben"}}, a.To...) })
		s.since()
		s.pauses(true, "maya")
		paused := s.answersThat(first)
		s.book.passes(25 * time.Hour)
		time.Sleep(emailEvery)
		if m := s.message(paused); m.State != email.StateClosed || m.Reason != book.ReasonSentence {
			t.Fatalf("premise: after a day of pause their answer is %q for %q", m.State, m.Reason)
		}
		s.pauses(true)
		time.Sleep(emailEvery)
		s.since()

		theirs := s.takes(email.WhoOutsider, "maya") // in a conversation of their own
		s.answersThat(theirs)
		one := s.answersThat(first)
		woken, _ := s.since()
		if len(woken) != 3 {
			t.Fatalf("three emails are handed over as %+v", woken)
		}
		for _, r := range woken {
			thread, brings := theirs, emailwake.Begun{}
			if r.Email == one {
				thread, brings = first, want
			}
			if r.Thread != thread || r.Begun != brings {
				t.Errorf("an email is handed over as %+v, want it in the conversation %s with %+v", r, thread, brings)
			}
		}
		s.sends(theirs, email.StateDelivered)
		s.answersThat(first)
		if woken, _ := s.since(); len(woken) != 1 || woken[0].Begun != want {
			t.Errorf("one more answer is handed over as %+v, want what maya wrote first", woken)
		}

		// NOBODY IS WOKEN WITHOUT IT WHILE THE THREAD CAN'T BE LOOKED UP, and nothing counts as handed over.
		s.book.before(func() { s.book.answers(false) })
		waits := s.answersThat(first)
		if woken, _ := s.since(); len(woken) != 0 {
			t.Errorf("while nobody can look up the conversation maya is handed %+v", woken)
		}
		s.book.before(nil)
		s.book.answers(true)
		time.Sleep(emailEvery)
		if woken, _ := s.since(); len(woken) != 1 || woken[0].Email != waits || woken[0].Begun != want {
			t.Errorf("once that can be looked up again maya is handed %+v, want what she wrote first", woken)
		}

		s.sends(one, email.StateDelivered)
		s.answersThat(first)
		if woken, _ := s.since(); len(woken) != 1 || woken[0].Begun != (emailwake.Begun{}) {
			t.Errorf("once maya has answered, their next email brings %+v", woken)
		}
	})
	logs.mu.Lock()
	defer logs.mu.Unlock()
	if said := strings.Count(logs.buf.String(), "email_told_without_its_beginning"); said != 1 {
		t.Errorf("the log says %d times that a beginning can't be read, want once, and never of one that is deleted", said)
	}
}

// beginsOne has maya write to who, who has not written, by order, and the check say word.
func (s *mailLoop) beginsOne(who email.Who, to, order string, word email.Word) uuid.UUID {
	s.Helper()
	return s.beginsFor(&types.WorkingFor{Kind: types.WorkingForSeat, Seat: "maya"}, who, to, order, word)
}

// beginsFor is [mailLoop.beginsOne] for by, with the account that is in their seat.
func (s *mailLoop) beginsFor(by *types.WorkingFor, who email.Who, to, order string, word email.Word) uuid.UUID {
	s.Helper()
	account := ""
	if by != nil {
		account, _, _ = s.people.In(s.Context(), by.Seat)
	}
	address, err := mailtext.ParseAddress(to)
	if err != nil {
		s.Fatal(err)
	}
	receiver := email.Party{Who: who, Address: address}
	if who == email.WhoPerson {
		receiver.Seat = "dana"
	}
	got, err := s.book.Write(s.Context(), email.Draft{ID: uuid.Must(uuid.NewV7()), Agent: "maya", Subject: "Parts", To: receiver, For: by,
		ForAccount: account, Body: email.Body{Text: "We need forty rungs.", Order: order, Bytes: []byte("finished")}})
	if err != nil || got.State != email.StateChecking {
		s.Fatalf("the first email is %q for %q: %v", got.State, got.Reason, err)
	}
	if _, err := s.book.Claim(s.Context(), s.message(got.ID), "its check"); err != nil {
		s.Fatalf("claim its check: %v", err)
	}
	if err := s.book.End(s.Context(), got.ID, "its check", email.Outcome{Word: word}); err != nil {
		s.Fatalf("end its check: %v", err)
	}
	return got.ID
}

// delivers has one that may leave arrive.
func (s *mailLoop) delivers(id uuid.UUID) {
	s.Helper()
	if _, err := s.book.Claim(s.Context(), s.message(id), "delivery"); err != nil {
		s.Fatalf("claim its delivery: %v", err)
	}
	if err := s.book.Ahead(s.Context(), id, "delivery"); err != nil {
		s.Fatalf("tell the book that it goes out: %v", err)
	}
	if err := s.book.End(s.Context(), id, "delivery", email.Outcome{State: email.StateDelivered}); err != nil {
		s.Fatalf("end its delivery: %v", err)
	}
}

// answersThat is the next email of whoever got first, in its thread.
func (s *mailLoop) answersThat(first uuid.UUID) uuid.UUID {
	s.Helper()
	return s.answersAs(first, func(*email.Arrival) {})
}

// answersAs is [mailLoop.answersThat] of one that is not quite a plain email of theirs.
func (s *mailLoop) answersAs(first uuid.UUID, as func(a *email.Arrival)) uuid.UUID {
	s.Helper()
	m := s.message(first)
	s.taken++
	text := fmt.Sprintf("Text %d.", s.taken)
	a := email.Arrival{Case: email.Case{Writer: email.Party{Who: m.Party.Who, Address: m.Party.Address, Seat: m.Party.Seat,
		Proof: "DKIM"}, Copy: text}, With: "prompt 1", SPF: true, Own: true, Kind: email.KindMail, MessageID: fmt.Sprintf("%d@parts.example", s.taken),
		Refers: m.Answering(), To: []email.Target{{Agent: m.Agent}}, Original: strings.NewReader(text), Size: int64(len(text)),
		Word: email.WordFine, Looks: []email.Look{{Entry: "a", Word: email.WordFine}}}
	as(&a)
	stands, err := s.book.Look(s.Context(), a)
	if err != nil {
		s.Fatal(err)
	}
	a.Joins = stands.Joins
	got, err := s.book.Take(s.Context(), a)
	if want := map[bool]email.State{true: email.StateAccepted, false: email.StateClosed}[a.Kind == email.KindMail]; err != nil || got.State != want {
		s.Fatalf("their answer is %q, want %q: %v", got.State, want, err)
	}
	s.book.moved()
	return got.ID
}

// WHO HAS LEFT IS NO COLLEAGUE ANY MORE, though they were one as the email came: nobody is
// woken with it, and they get the fixed sentence once their day is over. The same holds for one
// whose address is in another seat now, since the turn would work for that. One whose writer
// nobody can tell of waits.
//
// Mutation: go by who wrote as the email came, or read accounts that don't answer as a yes or
// as a no.
func TestWhoHasLeftWakesNobody(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := loopOf(t, coordmem.NewFleet(), newSharedBook(), "node-a", nil)
		s.people.says("", "", errors.New("the accounts are away"))
		waits, outside := s.takes(email.WhoPerson, "maya"), s.takes(email.WhoOutsider, "maya")
		time.Sleep(3 * emailEvery)
		if woken, _ := s.since(); len(woken) != 1 || woken[0].Email != outside {
			t.Errorf("while the accounts don't answer %d wakes left, want the outsider's alone", len(woken))
		}
		s.people.says("account of dana", "dana", nil)
		time.Sleep(emailEvery)
		if woken, _ := s.since(); len(woken) != 1 || woken[0].Email != waits || woken[0].Account != "account of dana" {
			t.Errorf("once they answer %+v left, want the colleague's wake with her account", woken)
		}
		for _, seat := range []string{"", "lee"} {
			s.people.says("account of dana", seat, nil)
			left := s.takes(email.WhoPerson, "ben")
			time.Sleep(23 * time.Hour)
			woken, _ := s.since()
			if slices.ContainsFunc(woken, func(r emailwake.Request) bool { return r.Email == left }) {
				t.Errorf("ben was woken for a colleague who is now in the seat %q", seat)
			}
			time.Sleep(time.Hour + emailEvery)
			if m := s.message(left); m.State != email.StateClosed || m.Reason != book.ReasonSentence {
				t.Errorf("a day later the email is %q for %q, want closed with the fixed sentence", m.State, m.Reason)
			}
		}
	})
}

// THE NEWS OF AN EMAIL THAT ANSWERS NOBODY IS FOR WHOEVER ASKED FOR IT, within what they held as it was
// written: a colleague, whoever got the email and though they have left since, an agent, who has no
// account, and maya herself where nobody asked. ONE WHO HAS LEFT THEIR SEAT HEARS NOTHING, and nobody else
// does who has it by the time that the wake is made. One who had no account may have one by then. While
// nobody can tell, it waits. Of one whose words can't be read any more it says the same.
//
// Mutation: ask whether the receiver is still there, take a seat without an account for one that somebody
// left, tell it to whoever has the seat, or tell whoever asked by what the email says and not by its row.
func TestTheNewsOfAFirstEmailIsForWhoeverAskedForIt(t *testing.T) {
	t.Parallel()
	pin := []iam.Grant{iam.GrantWorklet}
	seat := func(handle string) *types.WorkingFor {
		by := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: handle}
		if handle != "maya" {
			by.Grants = &pin
		}
		return by
	}
	const account = "account of lena"
	for _, to := range []email.Who{email.WhoOutsider, email.WhoPerson} {
		for name, c := range map[string]struct {
			by *types.WorkingFor
			// sits is who has which seat as it is written, and then as the wake is made, nil for the same.
			sits, then map[string]string
			away       bool // whether the accounts answer nobody for an hour
			reads      error
			// heard is whether maya is told, and account whose.
			heard   bool
			account string
		}{
			"a colleague":                     {by: seat("lena"), sits: map[string]string{"lena": account}, heard: true, account: account},
			"one that nobody can tell of":     {by: seat("lena"), sits: map[string]string{"lena": account}, away: true, heard: true, account: account},
			"words that can't be read":        {by: seat("lena"), sits: map[string]string{"lena": account}, reads: errors.New("the file is damaged"), heard: true, account: account},
			"one who has left":                {by: seat("lena"), sits: map[string]string{"lena": account}, then: map[string]string{}},
			"one whose seat another one has":  {by: seat("lena"), sits: map[string]string{"lena": account}, then: map[string]string{"lena": "account of lee"}},
			"one who has another seat":        {by: seat("lena"), sits: map[string]string{"lena": account}, then: map[string]string{"lena": "", "lee": account}},
			"one who has got an account":      {by: seat("ben"), sits: map[string]string{"ben": ""}, then: map[string]string{"ben": "account of ben"}, heard: true, account: "account of ben"},
			"an agent":                        {by: seat("ben"), sits: map[string]string{"ben": ""}, heard: true},
			"nobody, while accounts are away": {by: seat("maya"), away: true, heard: true},
			"somebody the row doesn't say":    {heard: true},
		} {
			t.Run(name+", to "+string(to), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					s := loopOf(t, coordmem.NewFleet(), newSharedBook(), "node-a", nil)
					s.people.says("", "", nil) // whoever gets it is nobody of the company's any more
					if s.people.alsoSit(c.sits); c.away {
						s.people.says("", "", errors.New("the accounts are away"))
					}
					s.book.loses(c.reads)
					first := s.beginsFor(c.by, to, "tom@parts.example", "Ask them.", email.WordRewriteSecret)
					if c.then != nil {
						s.people.alsoSit(c.then)
					}
					time.Sleep(16 * time.Minute) // the call that wrote it may be waiting for the word
					woken, _ := s.since()
					if wait := c.away && c.by.Seat != "maya" || c.reads != nil; wait {
						if len(woken) > 0 {
							t.Fatalf("too early maya is told %+v", woken)
						}
						s.people.says("", "", nil)
						time.Sleep(emailTextAwaited)
						woken, _ = s.since()
					}
					if !c.heard {
						time.Sleep(12 * time.Hour)
						if later, _ := s.since(); len(woken)+len(later) > 0 {
							t.Errorf("for one who has left maya is told %+v", append(woken, later...))
						}
						return
					}
					if len(woken) != 1 || woken[0].Email != first || woken[0].Unread != (c.reads != nil) || woken[0].Account != c.account ||
						!reflect.DeepEqual(woken[0].For, c.by) {
						t.Errorf("maya is told %+v, want it for %+v, of the account %q", woken, c.by, c.account)
					}
				})
			})
		}
	}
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
			ids = append(ids, s.takesQuietly(email.WhoPerson, agent))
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
// look. THAT HOLDS FOR NEW WRITERS TOO, of whom an agent is handed three at a time: three
// whose email can't be read keep no place from the fourth. The log names the lane and what
// failed, once, and says nothing of a step that another server was faster with.
//
// Mutation: begin a failed step again at the next look, don't tell the book which steps
// failed, or count a lost step as a failed one.
func TestAStepThatFailsHoldsUpNobody(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		for who, fail := range map[email.Who]int{email.WhoPerson: 2, email.WhoOutsider: 3} {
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
			var failed []uuid.UUID
			mu.Lock()
			for i := range fail {
				failed = append(failed, s.takesQuietly(who, "maya"))
				bad[failed[i]] = i == 0
			}
			mu.Unlock()
			s.book.moved()
			if begun, _ := lane.since(); !slices.Equal(asText(begun), asText(failed)) {
				t.Fatalf("%s: steps were begun on %v, want on all %d", who, begun, fail)
			}
			good := s.takes(who, "maya")
			if begun, _ := lane.since(); !slices.Equal(begun, []uuid.UUID{good}) {
				t.Errorf("%s: behind %d that fail steps were begun on %v, want on the good one alone", who, fail, begun)
			}
			time.Sleep(emailEvery - time.Second)
			if begun, _ := lane.since(); len(begun) > 0 {
				t.Errorf("%s: within a minute steps were begun again on %v", who, begun)
			}
			time.Sleep(2 * time.Second)
			if begun, _ := lane.since(); !slices.Equal(asText(begun), asText(failed)) {
				t.Errorf("%s: a minute later steps were begun on %v, want on all that failed", who, begun)
			}
			s.e.stopEmail()
		}
	})
	said := func() string {
		logs.mu.Lock()
		defer logs.mu.Unlock()
		defer logs.buf.Reset()
		return logs.buf.String()
	}
	if said := said(); strings.Contains(said, "Dear Sir") || !strings.Contains(said, "email_worker_failing") ||
		!strings.Contains(said, "loop: agents: ") {
		t.Errorf("the log has to name the lane that fails and none of anybody's words:\n%s", said)
	}
	synctest.Test(t, func(t *testing.T) {
		var lane script
		s := loopOf(t, coordmem.NewFleet(), newSharedBook(), "node-a", func(allEmails) []emailLane {
			return []emailLane{lane.lane("agents", 1, email.StateAccepted, func(context.Context, email.Message) error {
				return fmt.Errorf("not this server's: %w", email.ErrLost)
			})}
		})
		s.takes(email.WhoPerson, "maya")
		time.Sleep(3 * emailEvery)
		if begun, _ := lane.since(); len(begun) == 0 {
			t.Error("no step was begun")
		}
	})
	if said := said(); strings.Contains(said, "email_worker_failing") {
		t.Errorf("a step that another server was faster with is logged as a failure:\n%s", said)
	}
}

// takesQuietly is [mailLoop.takes] without a word to the servers.
func (s *mailLoop) takesQuietly(who email.Who, agent string) uuid.UUID {
	s.Helper()
	servers := s.book.servers
	s.book.servers = nil
	defer func() { s.book.servers = servers }()
	return s.takes(who, agent)
}

// AN EMAIL THAT COMES WHILE A SERVER LOOKS IS NOT MISSED: the server listens for the next
// change before it reads what is due, so one that comes in between has it look again at once.
//
// Mutation: listen once the rows are read, and the email waits for the next minute.
func TestAnEmailThatComesDuringALookIsSeenAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := loopOf(t, coordmem.NewFleet(), newSharedBook(), "node-a", nil)
		var during uuid.UUID
		s.book.mu.Lock()
		s.book.atDue = func() { during = s.takes(email.WhoPerson, "maya") }
		s.book.mu.Unlock()
		began := time.Now()
		s.book.moved()
		if woken, _ := s.since(); len(woken) != 1 || woken[0].Email != during {
			t.Errorf("%d wakes left, want one for the email that came during the look", len(woken))
		}
		if waited := time.Since(began); waited > 0 {
			t.Errorf("it waited %s", waited)
		}
	})
}

// A NODE'S OWN WORKERS HAND AN EMAIL OVER, as they stand in its list: no test of the loop alone
// says that a node runs it. They do so once the work on emails is safe there (ADR-0012), though a
// model that can't be asked keeps the door shut. Until then the email waits, and an operator hears
// after half an hour that it does, with what the test says that keeps the loop from running. From then
// on the loop says itself what waits, and nothing else does.
//
// Mutation: leave the loop, or what speaks while there is none, out of the list of workers, have
// the loop need an open door, or email alone, name the test that keeps the door shut, or have what
// speaks while there is no loop go by the door.
func TestANodesOwnWorkersHandAnEmailOverOnceThatIsSafe(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		lock := &scriptedTest{answer: coord.MailNo}
		s := serverOf(t, coordmem.NewFleet(), newSharedBook(), "node-a", lock, func(e *Engine) []emailWorker {
			e.email.tests = append([]emailTest{{name: emailModelTest, always: true, run: func(context.Context) coord.MailTest {
				return coord.MailTest{Answer: coord.MailNo, Said: "Nothing signs it in."}
			}}}, e.email.tests...)
			return e.emailWorkers()
		})
		if err := s.e.emailOn(); err != nil {
			t.Fatalf("premise: the company has no email: %v", err)
		}
		id := s.takes(email.WhoPerson, "maya")
		time.Sleep(29 * time.Minute)
		if _, detail := s.reads(); detail != "" {
			t.Errorf("after less than half an hour: %s", detail)
		}
		time.Sleep(3 * time.Minute)
		if woken, _ := s.since(); len(woken) > 0 {
			t.Errorf("a server on which that isn't safe handed over %d wakes", len(woken))
		}
		if _, detail := s.reads(); detail != "1 email(s) of the company wait to be handed to their agents, the first of them for 31m. as told" {
			t.Errorf("after half an hour an operator hears %q", detail)
		}
		lock.says(coord.MailYes)
		time.Sleep(emailEvery)
		if woken, _ := s.since(); len(woken) != 1 || woken[0].Email != id || s.e.emailDoorOpen() {
			t.Errorf("once it was safe %d wakes left, want the one that waited, behind a shut door", len(woken))
		}
		time.Sleep(emailEvery)
		if _, detail := s.reads(); detail != "" {
			t.Errorf("a minute later an operator hears %q", detail)
		}

		s.handed.refuse(true)
		s.takes(email.WhoPerson, "ben")
		time.Sleep(32 * time.Minute)
		if err := s.e.emailIdleWorker(s.e.emailLanes).run(t.Context(), t.Context()); err != nil {
			t.Error(err)
		}
		if _, detail := s.reads(); !strings.Contains(detail, "the broker is away") {
			t.Errorf("behind the shut door the loop fails, and an operator hears %q", detail)
		}
	})
}

// A STEP UNDER WAY AS EMAIL STOPS HAS A MINUTE TO END, since a delivery whose last bytes are
// out must hear what became of them. Nothing is begun meanwhile, and email that is on again
// within that minute goes on only once the step is over: the same email would else be in hand
// twice.
//
// Mutation: give a step the context that ends with email, or don't wait for what is under way.
func TestAStepUnderWayAsEmailStopsEndsFirst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var lane script
		works, over := make(chan context.Context, 2), make(chan struct{})
		s := loopOf(t, coordmem.NewFleet(), newSharedBook(), "node-a", func(allEmails) []emailLane {
			return []emailLane{lane.lane("deliveries", 1, email.StateAccepted, func(ctx context.Context, _ email.Message) error {
				works <- ctx
				<-over
				return nil
			})}
		})
		id := s.takes(email.WhoPerson, "maya")
		if begun, _ := lane.since(); !slices.Equal(begun, []uuid.UUID{id}) {
			t.Fatalf("premise: a step was begun on %v", begun)
		}
		work := <-works
		stop := stopEmailOf(t, s.fleet)
		time.Sleep(emailStopTime - time.Second)
		if err := work.Err(); err != nil {
			t.Errorf("a second before its minute was over the step was cut off: %v", err)
		}
		liftEmailStop(t, s.fleet, stop)
		time.Sleep(2 * time.Second)
		if begun, most := lane.since(); len(begun) > 0 || most != 1 {
			t.Errorf("with a step still under way %d more were begun, %d at once", len(begun), most)
		}
		if work.Err() == nil {
			t.Error("a minute after email was stopped the step still has time")
		}
		close(over)
		if begun, most := lane.since(); !slices.Equal(begun, []uuid.UUID{id}) || most != 1 {
			t.Errorf("once it was over steps were begun on %v, %d at once, want on the same email once more", begun, most)
		}
	})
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
	reg := partyRegistry(c.Org)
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
