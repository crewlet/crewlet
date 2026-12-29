package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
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
	"github.com/crewlet/crewlet/internal/emailwake"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// gateOf has e ask a book and accounts of its test before the turn of an email, email being on.
func gateOf(t *testing.T, e *Engine) *mailLoop {
	t.Helper()
	s := &mailLoop{T: t, e: e, book: newSharedBook(), people: danaSits()}
	e.email.book, e.email.people = s.book, s.people
	e.adoptEmailStop(t.Context(), nil)
	e.adoptCompanyHold(t.Context(), nil)
	if err := e.emailOn(); err != nil {
		t.Fatalf("premise: the company has no email: %v", err)
	}
	return s
}

// stops has email be stopped, or go on.
func (s *mailLoop) stops(stopped bool) {
	s.Helper()
	if !stopped {
		s.e.adoptEmailStop(s.Context(), nil)
		return
	}
	s.e.adoptEmailStop(s.Context(), &coord.EmailStop{By: "jane-doe", Reason: "a customer complained", At: time.Now()})
}

// wakeOf is the wake of an email as it reaches the inbox of its agent.
func (s *mailLoop) wakeOf(id uuid.UUID) *events.Event {
	s.Helper()
	found, _, err := s.book.List(s.Context(), email.Filter{ID: id})
	if err != nil || len(found) != 1 {
		s.Fatalf("the email is in the book %d times: %v", len(found), err)
	}
	r := emailwake.Of(found[0], "Text.", "")
	if r.Account, _, err = s.e.stillAColleague(s.Context(), found[0]); err != nil {
		s.Fatal(err)
	}
	w, err := emailwake.Encode(r)
	if err != nil {
		s.Fatal(err)
	}
	ev := events.New(w, events.NewTrace())
	ev.Source = emailwake.Source
	chart := s.e.Company().Org
	return deliveredWith(s.T, chart, partyRegistry(chart, nil), found[0].Agent, emailwake.Parser{}, emailwake.Prompt{}, ev)
}

// takesAll is the wake of each of n emails that a colleague wrote to agent.
func (s *mailLoop) takesAll(n int, agent string) (wakes []*events.Event) {
	s.Helper()
	for range n {
		wakes = append(wakes, s.wakeOf(s.takes(email.WhoPerson, agent)))
	}
	return wakes
}

// AN EMAIL THAT GOT ITS SENTENCE STARTS NO TURN, though its wake waited in the agent's inbox
// all the while: nothing is sent after the sentence, and the work would be for nobody. Nor
// does one that somebody erased. What still waits for a turn gets it, also out of the same
// batch, and so does one that the book can't be asked about or whose row has yet to come. So a
// node's own dispatcher asks.
//
// Mutation: leave the question out of [Engine.buildDispatcher] or out of the gates, or read a
// book that doesn't answer, or one that is behind, as a no.
func TestAnEmailThatGotItsSentenceStartsNoTurn(t *testing.T) {
	t.Parallel()
	s := gateOf(t, emailNode(coordmem.NewFleet(), "node-a", seatedEmailCompany(t, twoAgentsDoc)))
	asks := s.e.buildDispatcher(Options{Dispatch: &Dispatcher{}}, s.e.backends).StandingEmails
	late, erased := s.takes(email.WhoOutsider, "maya"), s.takes(email.WhoPerson, "maya")
	hasSentence, isErased := s.wakeOf(late), s.wakeOf(erased)
	s.book.ahead = 25 * time.Hour
	if err := s.book.End(t.Context(), late, "", email.Outcome{State: email.StateClosed}); err != nil {
		t.Fatalf("close the email that waited a day: %v", err)
	}
	if _, err := s.book.Delete(t.Context(), email.Filter{ID: erased}); err != nil {
		t.Fatal(err)
	}
	stands := s.takes(email.WhoPerson, "maya")
	waits := s.wakeOf(stands)
	got := turnsOn(t, asks, []*events.Event{hasSentence}, []*events.Event{isErased}, []*events.Event{hasSentence, isErased, waits})
	if !slices.Equal(got, []uuid.UUID{stands}) {
		t.Errorf("turns started on %v, want on %s alone: one got its sentence and one was erased", got, stands)
	}
	s.book.behind = true
	if got := turnsOn(t, asks, []*events.Event{waits, isErased}); !slices.Equal(got, []uuid.UUID{stands}) {
		t.Errorf("where the rows are behind turns started on %v, want on %s alone", got, stands)
	}
	s.book.unread = true
	if got := turnsOn(t, asks, []*events.Event{hasSentence}); !slices.Equal(got, []uuid.UUID{late}) {
		t.Errorf("where the book can't be asked turns started on %v, want on %s", got, late)
	}
}

// emailInbox is swe's inbox on a node whose company has email, with its dispatcher and the
// worker that hands back what waits there for email. ran is what her turns started on.
func emailInbox(t *testing.T) (r *routerRig, s *mailLoop, ran func() []string) {
	t.Helper()
	r, _ = besideRigCapped(t, 2)
	c := emailCompany(t, strings.Replace(emailDoc, "  postmaster: maya\n",
		"  postmaster: maya\n  systems: [{name: Bills, from: billing.example.net, agent: maya, task: File it.}]\n", 1))
	c.Org = r.e.Company().Org
	r.e.epoch.current.Store(c)
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	r.e.metrics = rec
	s = gateOf(t, r.e)
	r.e.email.workers = []emailWorker{r.e.emailWaiter()}
	r.e.startEmail(t.Context())
	t.Cleanup(r.e.stopEmail)
	started := subscribeBeside(t, r, func(r *routerRig, d *Dispatcher) { d.StandingEmails = r.e.standingEmails })
	return r, s, func() []string {
		synctest.Wait()
		return slices.Concat(started()...)
	}
}

// arrive has wakes reach swe's inbox.
func (r *routerRig) arrive(t *testing.T, wakes ...*events.Event) {
	t.Helper()
	for _, wake := range wakes {
		if err := r.q.Publish(t.Context(), r.subject, wake); err != nil {
			t.Fatal(err)
		}
	}
}

// THE TURN OF AN EMAIL WAITS WHILE EMAIL IS OFF, since it would have nothing to answer with,
// and it is the only one that waits: the agent's other mail goes on. Once email is on again
// its one turn starts, on the same wake, for a copy would start none. It is counted waiting
// once, however often it is looked at.
//
// Mutation: start it all the same, let the wake go as if it was worked, hand nothing back, or
// hold the whole inbox.
func TestTheTurnOfAnEmailWaitsWhileEmailIsOff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, s, ran := emailInbox(t)
		wake := s.takesAll(1, "swe")[0]
		s.stops(true)
		r.arrive(t, wake)
		other := r.post(t, "ceo", "chat:C2", "what is the build status", 10)
		if got := ran(); !slices.Equal(got, []string{other.ID.String()}) {
			t.Fatalf("while email is stopped turns started on %v, want on the chat message alone", got)
		}
		time.Sleep(24*time.Hour - emailEvery)
		s.stops(false)
		if got := ran(); !slices.Equal(got, []string{other.ID.String(), wake.ID.String()}) {
			t.Errorf("once email is on again turns started on %v, want on the email too", got)
		}
		var waited uint64
		for _, m := range r.e.metrics.Read() {
			if m.Name == metrics.SeatWakesRouted && m.Attrs["outcome"] == string(routeWaited) && m.Attrs["rule"] == string(ruleEmail) {
				waited += m.Total
			}
		}
		if waited != 1 {
			t.Errorf("the email was counted waiting %d times, want once", waited)
		}
	})
}

// AN EMAIL WHOSE DAY WAS OVER WHILE EMAIL WAS OFF STARTS NO TURN, for its writer gets the fixed
// sentence next.
//
// Mutation: ask nothing of a wake that waited.
func TestAnEmailThatWaitedTooLongForEmailStartsNoTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, s, ran := emailInbox(t)
		wake := s.takesAll(1, "swe")[0]
		s.stops(true)
		r.arrive(t, wake)
		time.Sleep(25 * time.Hour)
		s.stops(false)
		if got := ran(); len(got) > 0 {
			t.Errorf("a day after the email came turns started on %v", got)
		}
	})
}

// WHO HAS LEFT IS WORKED FOR NO MORE, though the wake of their email waits in the inbox: no
// turn starts for one who may not act now, or whose seat has gone to somebody else. While
// nobody can tell, it waits, and it runs within a minute once somebody can. An outsider's asks
// no accounts.
//
// Mutation: go by who wrote as the wake was made, by the seat alone, or read accounts that
// don't answer as a yes or as a no.
func TestWhoHasLeftIsWorkedForNoMore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, s, ran := emailInbox(t)
		wakes := s.takesAll(3, "swe")
		outside := s.wakeOf(s.takes(email.WhoOutsider, "swe"))
		s.people.says("", "dana", nil)
		r.arrive(t, wakes[0])
		s.people.says("account of lee", "dana", nil)
		r.arrive(t, wakes[1])
		if got := ran(); len(got) > 0 {
			t.Fatalf("for somebody who has left turns started on %v", got)
		}
		s.people.says("", "", errors.New("the accounts are away"))
		r.arrive(t, wakes[2], outside)
		if got := ran(); !slices.Equal(got, []string{outside.ID.String()}) {
			t.Fatalf("while the accounts don't answer turns started on %v, want on the outsider's alone", got)
		}
		s.people.says("account of dana", "dana", nil)
		time.Sleep(emailEvery)
		if got := ran(); !slices.Equal(got, []string{outside.ID.String(), wakes[2].ID.String()}) {
			t.Errorf("once they answer turns started on %v, want on the colleague's too", got)
		}
	})
}

// WHOEVER ASKED FOR AN EMAIL DECIDES WHETHER ITS NEWS STARTS A TURN, which can wait in the inbox for hours,
// and whoever got it does not: they can have left. No turn starts once the one who asked may not act, or
// somebody else is in their seat, or the company has no such agent any more. One who had no account and got
// one meanwhile is the same. The agent's own accord has nobody who could leave, and asks no accounts. Of a
// colleague's the turn waits while nobody can tell.
//
// Mutation: ask for the seat of the receiver, start it for whoever is in the seat by now, or want no account
// of one who had none.
func TestTheTurnOfAFirstEmailsNewsAsksForWhoeverWantedIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := gateOf(t, emailNode(coordmem.NewFleet(), "node-a", seatedEmailCompany(t, twoAgentsDoc)))
		s.people.alsoSit(map[string]string{"lena": "account of lena", "ben": ""})
		var batch []*events.Event
		for _, by := range []string{"lena", "ben", "maya"} {
			first := s.beginsFor(&types.WorkingFor{Kind: types.WorkingForSeat, Seat: by}, email.WhoPerson, "for-"+by+"@parts.example", "Ask them.", email.WordRewriteSecret)
			batch = append(batch, s.wakeOf(first))
		}
		lenas, bens, own := batch[0].ID, batch[1].ID, batch[2].ID
		for name, c := range map[string]struct {
			sits map[string]string
			want []uuid.UUID
		}{
			"everybody is there":              {map[string]string{"lena": "account of lena", "ben": ""}, []uuid.UUID{lenas, bens, own}},
			"nobody is there":                 {nil, []uuid.UUID{own}},
			"somebody else is in the seat":    {map[string]string{"lena": "account of lee", "ben": ""}, []uuid.UUID{bens, own}},
			"one who had an account has none": {map[string]string{"lena": "", "ben": ""}, []uuid.UUID{bens, own}},
			"one who had none has got one":    {map[string]string{"lena": "account of lena", "ben": "account of ben"}, []uuid.UUID{lenas, bens, own}},
		} {
			s.people.alsoSit(c.sits)
			for _, receiver := range []string{"account of dana", ""} { // who got it is still there, or has left
				s.people.says(receiver, "dana", nil)
				if got := turnsOn(t, s.e.standingEmails, oneByOne(batch)...); !slices.Equal(got, c.want) {
					t.Errorf("where %s and the receiver is %q turns started on %v, want %v", name, receiver, got, c.want)
				}
			}
		}
		s.people.says("", "", errors.New("the accounts are away"))
		d := &Dispatcher{Completions: ledgerstore.NewMemoryCompletions(), Ledgered: inbox.Ledgered, StandingEmails: s.e.standingEmails}
		if res := d.Dispatch(t.Context(), "maya", batch[:1]); res.Outcome != queue.OutcomeAside || res.Key != sandbox.EmailKey {
			t.Errorf("where nobody can tell whether lena has left the news is answered %+v, want that it waits aside", res)
		}
		if got := turnsOn(t, s.e.standingEmails, batch[2:]); !slices.Equal(got, []uuid.UUID{own}) {
			t.Errorf("without the accounts the news of maya's own work started %v", got)
		}
	})
}

// WHAT IS LISTED NO MORE STARTS NOTHING, though the wake of its email waits in its agent's inbox: the
// job is gone with the entry. What is still listed starts its turn. A server that runs older
// settings can't tell of what they don't list, so the wake waits aside until it can.
//
// Mutation: ask for a colleague alone, or read a server that can't tell as a yes or as a no.
func TestWhatIsListedNoMoreStartsNothing(t *testing.T) {
	t.Parallel()
	e, _ := newestServer(t, listedDoc)
	s := gateOf(t, e)
	bill, code := s.takes(email.WhoSystem, "maya"), s.takes(email.WhoSite, "maya")
	batch := []*events.Event{s.wakeOf(bill), s.wakeOf(code), s.wakeOf(s.takes(email.WhoOutsider, "maya"))}
	outside := batch[2].ID
	if got := turnsOn(t, e.standingEmails, oneByOne(batch)...); !slices.Equal(got, []uuid.UUID{bill, code, outside}) {
		t.Errorf("while both are listed turns started on %v, want on all three", got)
	}
	since := e.Company().ActivatedAt
	s.runs(strings.Replace(listedDoc, "Tool.example.com, ", "", 1), since)
	activate(t, e.backends.Fleet, "rev-2")
	d := &Dispatcher{Completions: ledgerstore.NewMemoryCompletions(), Ledgered: inbox.Ledgered, StandingEmails: e.standingEmails}
	if res := d.Dispatch(t.Context(), "maya", batch[1:2]); res.Outcome != queue.OutcomeAside || res.Key != sandbox.EmailKey {
		t.Errorf("where nobody can tell whether a site is listed its wake is answered %+v, want that it waits aside", res)
	}
	s.runs(twoAgentsDoc, activate(t, e.backends.Fleet, "rev-3").At)
	if got := turnsOn(t, e.standingEmails, oneByOne(batch)...); !slices.Equal(got, []uuid.UUID{outside}) {
		t.Errorf("once neither is listed turns started on %v, want on the outsider's alone, %s", got, outside)
	}
}

// deaf is a book that can't be told how a step ended.
type deaf struct{ allEmails }

func (deaf) End(context.Context, uuid.UUID, string, email.Outcome) error {
	return errors.New("the book is away")
}

// A STOP OF EMAIL STOPS NO AGENT, also where its inbox keeps as many messages aside as it can:
// one more email would have the inbox held, and everything behind it wait. So each is let go, and
// not as worked, for the book hands it over again: what somebody waits for an answer to by itself,
// and a system's email and what became of the agent's own once it hears of it. NO TURN OF AN EMAIL
// STARTS meanwhile.
//
// Mutation: put the email aside as well, start the turn of any, or tell the book of none.
func TestAStopOfEmailHoldsNoFullInbox(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, s, ran := emailInbox(t)
		for n := range uint64(queue.MaxAside - 1) {
			r.post(t, "ceo", "chat:C1", "and this", 10+n) // behind the run that works there
		}
		emails := s.takesAll(2, "swe")
		failed, bill := s.sends(s.takes(email.WhoPerson, "swe"), email.StateUndelivered), s.takes(email.WhoSystem, "swe")
		own, theirs := s.wakeOf(failed), s.wakeOf(bill)
		for id, state := range map[uuid.UUID]email.State{failed: email.StateUndelivered, bill: email.StateHanded} {
			if err := s.book.End(t.Context(), id, "", email.Outcome{State: state}); err != nil {
				t.Fatal(err)
			}
		}
		s.stops(true)
		r.arrive(t, append(emails, own, theirs)...)
		other := r.post(t, "ceo", "chat:C2", "what is the build status", 100)
		want := []string{other.ID.String()}
		if got := ran(); !slices.Equal(got, want) {
			t.Fatalf("beside a full inbox turns started on %v, want on the chat message alone, %v", got, want)
		}
		s.stops(false)
		if want = append(want, emails[0].ID.String()); !slices.Equal(ran(), want) {
			t.Errorf("once email is on again turns started on %v, want on the one that waited too, %v", ran(), want)
		}
		again := s.sentAgain()
		for _, id := range []uuid.UUID{failed, bill} {
			if !slices.Contains(again, id) {
				t.Errorf("due again are %v, and not %s, which was let go and is sent once", again, id)
			}
		}
		for _, wake := range []*events.Event{s.wakeOf(emails[1].ID), own, theirs} {
			r.arrive(t, wake)
			if want = append(want, wake.ID.String()); !slices.Equal(ran(), want) {
				t.Errorf("handed over again it starts %v, want %v", ran(), want)
			}
		}
	})
}

// sentAgain is what the book has for the agents, once it sends again what an inbox let go.
//
//fixedwait:bubble
func (s *mailLoop) sentAgain() (ids []uuid.UUID) {
	s.Helper()
	time.Sleep(book.SentAgainAfter)
	due, err := s.book.Due(s.Context(), email.Ripe{States: []email.State{email.StateAccepted, email.StateUndelivered}, Most: 9})
	if err != nil {
		s.Fatal(err)
	}
	for _, m := range due {
		ids = append(ids, m.ID)
	}
	return ids
}

// A FULL INBOX WAITS FOR THE BOOK ALONE. An email that the book can't hear of is not let go, or it
// would be lost, so it stays in front of the agent's other mail. Each renewal of the seat's lease
// asks again, and once the book is back the rest goes on, though email is stopped still and a run of
// the seat works on.
//
// Mutation: let go of one that the book hasn't heard of, or hold the inbox for it until a run leaves.
func TestAFullInboxWaitsForTheBookAlone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, s, ran := emailInbox(t)
		for n := range uint64(queue.MaxAside) {
			r.post(t, "ceo", "chat:C1", "and this", 10+n) // behind the run that works there
		}
		bill := s.takes(email.WhoSystem, "swe")
		wake := s.wakeOf(bill)
		if err := s.book.End(t.Context(), bill, "", email.Outcome{State: email.StateHanded}); err != nil {
			t.Fatal(err)
		}
		// renewed is what a seat's host does as it renews its lease: a deferral stopped the inbox.
		renewed := func() []string {
			if _, err := r.q.Unquiesce(t.Context(), r.subject, r.group); err != nil {
				t.Fatal(err)
			}
			return ran()
		}
		s.stops(true)
		r.e.email.book = deaf{s.book}
		r.arrive(t, wake)
		other := r.post(t, "ceo", "chat:C2", "what is the build status", 100)
		for range 3 {
			if got := renewed(); len(got) > 0 {
				t.Errorf("while the book is away turns started on %v, want on none", got)
			}
		}
		r.e.email.book = s.book
		if got, want := renewed(), []string{other.ID.String()}; !slices.Equal(got, want) {
			t.Errorf("once the book is back turns started on %v, want on the chat message alone, %v", got, want)
		}
		if again := s.sentAgain(); !slices.Equal(again, []uuid.UUID{bill}) {
			t.Errorf("due again are %v, want the bill alone, %s, which was let go", again, bill)
		}
	})
}

// silent is a book that answers no question.
type silent struct{ allEmails }

func (silent) List(ctx context.Context, _ email.Filter) ([]email.Message, bool, error) {
	<-ctx.Done()
	return nil, false, ctx.Err()
}

// A BOOK THAT DOESN'T ANSWER HOLDS NO AGENT UP for longer than two nodes have to answer in, all
// emails of a delivery together: the turn then runs.
//
// Mutation: ask for as long as the delivery lasts, or for each email anew.
func TestABookThatDoesntAnswerHoldsNoAgentUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := gateOf(t, emailNode(coordmem.NewFleet(), "node-a", seatedEmailCompany(t, twoAgentsDoc)))
		wakes := s.takesAll(3, "maya")
		s.e.email.book = silent{}
		began := time.Now()
		if got := turnsOn(t, s.e.standingEmails, wakes); len(got) != len(wakes) {
			t.Errorf("turns started on %v, want on all %d", got, len(wakes))
		}
		if waited := time.Since(began); waited != emailAskedFor {
			t.Errorf("the delivery waited %s, want %s", waited, emailAskedFor)
		}
	})
}

// WHAT IS DROPPED FROM A DELIVERY IS SETTLED AS IT IS DROPPED, though the rest waits on for
// hours: an email that nothing will run is noted nowhere as one that waits.
//
// Mutation: narrow the delivery only once all of it is settled.
func TestAnEmailThatIsDroppedWaitsNowhere(t *testing.T) {
	t.Parallel()
	s := gateOf(t, emailNode(coordmem.NewFleet(), "node-a", seatedEmailCompany(t, twoAgentsDoc)))
	wakes := s.takesAll(2, "maya")
	if _, err := s.book.Delete(t.Context(), email.Filter{ID: wakes[0].ID}); err != nil {
		t.Fatal(err)
	}
	s.stops(true)
	var settled []string
	d := &Dispatcher{Completions: ledgerstore.NewMemoryCompletions(), Ledgered: inbox.Ledgered, StandingEmails: s.e.standingEmails,
		Settled: func(_ context.Context, _ string, wakes []string) { settled = append(settled, wakes...) },
		Turn: func(context.Context, Request) (turn.Result, error) {
			t.Error("a turn started while email is stopped")
			return turn.Result{}, nil
		}}
	if res := d.Dispatch(t.Context(), "maya", wakes); res.Outcome != queue.OutcomeAside || res.Key != sandbox.EmailKey {
		t.Errorf("the delivery is answered %+v, want that it waits aside for email", res)
	}
	if want := []string{wakes[0].ID.String()}; !slices.Equal(settled, want) {
		t.Errorf("settled were %v, want the one that was erased, %v", settled, want)
	}
}
