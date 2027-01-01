package engine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailcheck"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// reads is what the alarms of a server read of its emails, and what they come to, once all there
// is to do now is done.
func (s *mailLoop) reads() (r statelog.Reading, detail string) {
	s.Helper()
	synctest.Wait()
	s.e.emailReading(s.Context(), &r)
	for _, a := range statelog.Evaluate(r) {
		if a.Kind != statelog.KindEmailNotSent {
			s.Errorf("what waits for a mail server raises %s", a.Kind)
		}
		detail = a.Detail
	}
	return r, detail
}

// waiting is the gauge of each step that has one.
func (s *mailLoop) waiting() map[string]float64 {
	synctest.Wait()
	all := map[string]float64{}
	for _, m := range s.seen.Read() {
		if m.Name == metrics.EmailWaiting {
			all[m.Attrs["step"]] = m.Value
		}
	}
	return all
}

// AN OPERATOR HEARS WHAT HOLDS EMAIL UP, in words that say what to do: after five minutes where a
// server sends nothing since its address changed, and after half an hour where a step could not be
// taken. What nobody could have taken is not late: the email of a paused agent, one behind
// another to the same domain, and whatever waited while email was off.
//
// Mutation: count from when an email was due, count what the lane leaves out, keep what waited
// over a stop, or say that a server that works on no emails holds them back.
func TestAnOperatorHearsWhatHoldsEmailUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t, "node-a")
		s := w.servers[0]
		nothing := func(when string) {
			t.Helper()
			if r, detail := s.reads(); r.EmailLateFor > emailEvery || detail != "" {
				t.Errorf("%s: %d emails wait for %q for %s: %s", when, r.EmailLateCount, r.EmailLateStep, r.EmailLateFor, detail)
			}
		}
		w.toDana("client-1.example")
		w.sleeps(time.Hour)
		nothing("where all goes well")
		if got := s.waiting(); len(got) != 3 || got["agents"]+got["checks"]+got["deliveries"] != 0 {
			t.Errorf("where all goes well the gauge says %v, want none for each of three steps", got)
		}

		w.judge.goes(errors.New("signed out"))
		w.toDana("client-1.example")
		w.toDana("client-2.example")
		w.sleeps(29 * time.Minute)
		if _, detail := s.reads(); detail != "" {
			t.Errorf("after less than half an hour: %s", detail)
		}
		w.sleeps(3 * time.Minute)
		if _, detail := s.reads(); !strings.HasPrefix(detail, "2 email(s) of the company wait for the check that lets them leave, the first of them for 31m") ||
			!strings.Contains(detail, "big") {
			t.Errorf("after half an hour without a model: %q", detail)
		}
		if got := s.waiting(); got["checks"] != 2 || got["deliveries"] != 0 {
			t.Errorf("while two emails wait for their check the gauge says %v", got)
		}
		w.judge.goes(nil)
		w.sleeps(2 * emailEvery)
		nothing("once the model can be asked again")

		// THE STEP THAT HAS WAITED LONGEST IS THE ONE THAT IS NAMED, whichever began to wait last.
		s.handed.refuse(true)
		s.takes(email.WhoPerson, "ben")
		w.sleeps(10 * time.Minute)
		w.judge.goes(errors.New("signed out"))
		w.toDana("client-1.example")
		w.sleeps(35 * time.Minute)
		if _, detail := s.reads(); !strings.HasPrefix(detail, "1 email(s) of the company wait to be handed to their agents, the first of them for 45m") ||
			!strings.Contains(detail, "the broker is away") {
			t.Errorf("where an agent's email waits longer than one that is to be checked: %q", detail)
		}
		s.handed.refuse(false)
		w.judge.goes(nil)
		w.sleeps(2 * emailEvery)
		nothing("once the broker is back")

		w.changes.goes(logAway)
		w.toDana("client-1.example")
		w.sleeps(32 * time.Minute)
		if _, detail := s.reads(); !strings.Contains(detail, "ended so: the log is away.") {
			t.Errorf("after half an hour in which every step failed: %q", detail)
		}
		w.changes.goes(nil)
		w.sleeps(2 * emailEvery)
		nothing("once a step can be written down again")

		goesOn := w.outside.hangs(w.outside.before, "client-1.example")
		w.toDana("client-1.example")
		w.toDana("client-1.example")
		seat, err := s.e.seatID("maya")
		if err != nil {
			t.Fatal(err)
		}
		pauses := func(all map[uuid.UUID]coord.SeatPause) {
			s.e.pauses.mu.Lock()
			defer s.e.pauses.mu.Unlock()
			s.e.pauses.pauses = all
		}
		pauses(map[uuid.UUID]coord.SeatPause{seat: {}})
		s.takes(email.WhoPerson, "maya")
		w.sleeps(emailTryTime - time.Minute)
		nothing("behind a slow receiver, and for a paused agent")
		goesOn()

		stop := stopEmailOf(t, w.fleet)
		w.toDana("client-3.example")
		w.sleeps(5 * time.Hour)
		nothing("while email is off")
		if got := s.waiting(); len(got) != 0 {
			t.Errorf("while email is off the gauge says %v, want nothing", got)
		}
		liftEmailStop(t, w.fleet, stop)
		pauses(nil)
		w.sleeps(emailEvery)
		nothing("in the first minute after five hours without email")

		w.address.says(coord.MailNo)
		w.sleeps(emailAgain)
		nothing("at the first look at a changed address, when another server may just be started that the name leads to")
		w.sleeps(statelog.EmailNotTakenAlarm + time.Second)
		if _, detail := s.reads(); detail != "this mail server sends none of the agents' emails. as told" {
			t.Errorf("with a changed address: %q", detail)
		}
		if _, detail := w.starts("node-b").reads(); detail != "" {
			t.Errorf("a server that the name has never led to says of its emails: %q", detail)
		}
		stopEmailOf(t, w.fleet)
		nothing("on a server whose address changed, while email is off")
	})
}

// WHAT STANDS STILL BEHIND A SHUT DOOR IS HEARD AS BEHIND AN OPEN ONE: a way out that is shut at once, and
// after half an hour what waits for a model that can't be asked, though that very model keeps the door shut
// and nobody else says a word of the emails that were taken before.
//
// Mutation: say either behind an open door alone.
func TestAnOperatorHearsWhatHoldsEmailUpBehindAShutDoor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		model, out := &scriptedTest{answer: coord.MailNo}, &scriptedTest{answer: coord.MailNo}
		w := wayOutOf(t)
		s := w.starts("node-a", func(e *Engine) {
			asked, leaves := model.test(emailModelTest, true, false), out.test(emailOutTest, true, false)
			leaves.sends, leaves.out = true, true
			e.email.tests = append(e.email.tests, asked, leaves)
			e.email.workers = append(e.email.workers, e.emailAsker(asked), e.emailAsker(leaves))
		})
		w.toDana("client-1.example")
		w.sleeps(time.Second)
		if _, detail := s.reads(); detail != "this mail server sends none of the agents' emails. as told" || s.e.emailDoorOpen() {
			t.Errorf("with its way out shut an operator hears %q, and the door is open: %t", detail, s.e.emailDoorOpen())
		}
		out.says(coord.MailYes)
		w.sleeps(29 * time.Minute)
		if _, detail := s.reads(); detail != "" {
			t.Errorf("after less than half an hour without a model: %s", detail)
		}
		w.sleeps(3 * time.Minute)
		if _, detail := s.reads(); !strings.HasPrefix(detail, "1 email(s) of the company wait for the check that lets them leave, the first of them for 31m") ||
			!strings.HasSuffix(detail, " as told") {
			t.Errorf("after half an hour without a model an operator hears %q", detail)
		}
	})
}

// WHERE NO SERVER WORKS ON EMAILS ONE THAT SHOULD SAYS THAT THEY WAIT, and what keeps it from them. It is
// silent beside a server that works, which says itself what waits there, and where the name of email leads
// to another one and not here, which says this of itself. What it said stands while the others can't be
// read. A node without the role is meant to do nothing, and doesn't even ask.
//
// Mutation: say it beside a server at work, though another one is meant to, or without the role; have two
// that are meant to each leave it to the other; fall silent or begin anew where the others can't be read.
func TestWhatNoServerWorksOnIsHeard(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		boxes, address := &scriptedTest{answer: coord.MailNo}, &scriptedTest{answer: coord.MailYes}
		others := &flakyLeases{}
		s := serverOf(t, coordmem.NewFleet(), newSharedBook(), "node-a", boxes, func(e *Engine) []emailWorker {
			leads := address.test(emailAddressTest, true, false)
			leads.where = emailWhereServer
			e.email.tests = append(e.email.tests, leads)
			others.Backend, e.backends.Coord = e.backends.Coord, others
			return e.emailWorkers()
		})
		s.takes(email.WhoPerson, "maya")
		// hears lets minutes pass, beside another server where there is one, and holds what an operator hears of
		// the email to for how long it has waited, "" for silence.
		hears := func(what string, minutes int, other *coord.MailStatus, long string) {
			t.Helper()
			for range 2 * minutes {
				if other != nil {
					fleetOf(t, s.e, map[string]*coord.NodeStatusRecord{"node-b": {Mail: other}})
				}
				time.Sleep(emailEvery / 2)
			}
			want := ""
			if long != "" {
				want = "1 email(s) of the company wait to be handed to their agents, the first of them for " + long + ". as told"
			}
			if _, detail := s.reads(); detail != want {
				t.Errorf("%s an operator hears %q, want %q", what, detail, want)
			}
		}
		hears("after less than half an hour", 30, nil, "")
		hears("after half an hour", 2, nil, "31m")
		others.fail.Store(true)
		hears("while the others can't be read", 5, nil, "31m")
		others.fail.Store(false)
		hears("once they can be", 1, nil, "37m")
		hears("beside a server that works", 2, &coord.MailStatus{Carries: 1, State: coord.MailShut, Works: true}, "")
		hears("half an hour after that one was seen last", 34, nil, "33m")
		meant := &coord.MailStatus{Carries: 1, State: coord.MailShut, Tests: []coord.MailTest{{Name: emailAddressTest, Answer: coord.MailYes}}}
		hears("beside a server that the name leads to as well", 2, meant, "35m")
		address.says(coord.MailNo)
		hears("beside the one server that the name leads to", 2, meant, "")
		hears("with no server that it leads to", 34, nil, "33m")

		others.fail.Store(true)
		seats := readyEmailNode(t, s.fleet, "node-c", s.e.Company())
		seats.profile = placement.NodeProfile{Roles: placement.RoleSet{placement.RoleSeats: {}}}
		seats.email.book, seats.backends.Coord = s.book, others
		if err := seats.emailIdleWorker(seats.emailLanes).run(t.Context(), t.Context()); err != nil || len(seats.email.backlog.lanes) != 0 {
			t.Errorf("a node without the role asks for the others (%v), and says %+v", err, seats.email.backlog.lanes)
		}
	})
}

// A NODE THAT KNOWS NO COMPANY YET IS ASKED FOR ITS ALARMS ALL THE SAME, from its first minute on, and has nothing
// to say of email.
//
// Mutation: ask what holds back sending before it is known that this server works.
func TestANodeWithoutACompanyHoldsNoEmailUp(t *testing.T) {
	t.Parallel()
	e := emailNode(coordmem.NewFleet(), "node-a", nil)
	read := doorReading(t, e)
	e.emailReading(t.Context(), &read)
	if alarms := statelog.Evaluate(read); len(alarms) > 0 {
		t.Errorf("a node that knows no company yet says %+v", alarms)
	}
}

// SINCE WHEN AN EMAIL WAITS IS REMEMBERED ONCE, whichever of a server's loop and its idle worker is at work. One that
// still waits keeps its time as a test stops the loop and has it go on, and over a step that came to nothing,
// however long that took and though it was broken off or nobody could write down how it ended. So does what it
// failed with, since a step that was told to end has not failed. One that was handled meanwhile begins anew when it
// waits again.
//
// Mutations, each red: forget as the loop stops; count from the last step; take a step that was broken off for
// one that went well, or for one that failed, or for one before which none had; take one whose claim still stands for
// one that is over; remember one that was handled.
func TestAnEmailKeepsItsTimeAsTheLoopComesAndGoes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		boxes, w := &scriptedTest{answer: coord.MailYes}, wayOutOf(t)
		s := w.starts("node-a", func(e *Engine) {
			kept := boxes.test(emailBoxesTest, true, true)
			e.email.tests = append(e.email.tests, kept)
			e.email.workers = append(e.email.workers, e.emailAsker(kept), e.emailIdleWorker(e.emailLanes))
		})
		// hears holds what an operator hears to how it begins, and to what keeps the loop from running, "" for silence.
		hears := func(when, begins string) {
			t.Helper()
			_, detail := s.reads()
			if (detail == "") != (begins == "") || !strings.HasPrefix(detail, begins) || begins != "" && !strings.HasSuffix(detail, ". as told") {
				t.Errorf("%s an operator hears %q, want %q", when, detail, begins)
			}
		}
		w.judge.goes(errors.New("signed out"))
		_, words := w.toDana("client-1.example")
		w.sleeps(5 * time.Minute)
		boxes.says(coord.MailNo)
		w.sleeps(5 * time.Minute)
		// A CHECK TAKES LONGER THAN IT MAY.
		w.judge.goes(nil)
		w.judge.looksAs(func(ctx context.Context, _ string, _ *life) error { <-ctx.Done(); return ctx.Err() })
		boxes.says(coord.MailYes)
		w.sleeps(2*emailEvery + emailEvery/2)
		boxes.says(coord.MailNo)
		w.sleeps(2*emailEvery + emailEvery/2)
		// ONE IS UNDER WAY AS THE LOOP ENDS, and is told to end with it.
		boxes.says(coord.MailYes)
		w.sleeps(emailEvery + emailEvery/2)
		boxes.says(coord.MailNo)
		w.sleeps(emailEvery + emailEvery/2)
		// AND ONCE MORE, while nobody can write down how it ended, so that its claim still stands for minutes.
		boxes.says(coord.MailYes)
		w.sleeps(emailEvery + emailEvery/2)
		w.changes.goes(logAway)
		boxes.says(coord.MailNo)
		w.sleeps(2 * emailEvery)
		w.changes.goes(nil)
		w.sleeps(7 * time.Minute)
		hears("after less than half an hour, in which the loop came and went,", "")
		w.sleeps(4 * time.Minute)
		hears("after half an hour", "1 email(s) of the company wait for the check that lets them leave, the first of them for 3")
		// OF THE THREE CHECKS THE FIRST HAS FAILED, so that is what the loop says once it is back, while the fourth is under way.
		boxes.says(coord.MailYes)
		w.sleeps(emailEvery + 3*emailEvery/4)
		if got := s.failing(); !strings.Contains(got, "big: late") {
			t.Errorf("a minute after the loop is back it says that it failed with %q", got)
		}
		w.judge.looksAs(nil)
		w.sleeps(7 * emailEvery)
		if hears("once the check goes well", ""); w.outside.has(words) != 1 {
			t.Errorf("the email arrived %d times", w.outside.has(words))
		}

		boxes.says(coord.MailNo)
		w.sleeps(emailEvery)
		s.takes(email.WhoPerson, "ben")
		w.sleeps(20 * time.Minute)
		boxes.says(coord.MailYes)
		w.sleeps(55 * time.Minute) // Ben was woken, and is once more an hour later.
		boxes.says(coord.MailNo)
		w.sleeps(30 * time.Minute)
		hears("less than half an hour after a second wake was due", "")
		w.sleeps(8 * time.Minute)
		hears("half an hour after a second wake was due", "1 email(s) of the company wait to be handed to their agents, the first of them for 3")
	})
}

// unreadable is the book as a server reaches it that can read no email while its disk is away.
type unreadable struct {
	allEmails
	away atomic.Bool
}

func (b *unreadable) Body(ctx context.Context, id uuid.UUID) (email.Body, error) {
	if b.away.Load() {
		return email.Body{}, errors.New("the disk is away")
	}
	return b.allEmails.Body(ctx, id)
}

// WHAT ANOTHER SERVER HAS HANDLED WAITS FOR NOTHING HERE, though the last step on it here came to nothing: its agent
// was woken by that one, or the receiver has told that one to come again. One that both come to nothing with is heard
// from each of them, though the claims of one put the next step off, and one that a step here is under way on waits
// on, whatever the receiver said before.
//
// Mutations, each red: have it wait for as long as its row is still for the lane; have it wait no more as soon as
// anybody has claimed it, or has said that a step came to nothing; go by the receiver's last answer alone.
func TestWhatAnotherServerHandledWaitsForNothingHere(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w, disk := wayOutOf(t), &unreadable{}
		a := w.starts("node-a", func(e *Engine) { disk.allEmails, e.email.book = e.email.book, disk })
		a.handed.refuse(true)
		w.judge.looksAs(func(context.Context, string, *life) error { disk.away.Store(true); return nil }) // It has read this one.
		a.takes(email.WhoPerson, "maya")
		w.toDana("client-1.example")
		w.sleeps(emailEvery)
		if got := a.waiting(); got["agents"] != 1 || got["deliveries"] != 1 {
			t.Fatalf("premise: of a server whose steps come to nothing the gauge says %v", got)
		}
		w.outside.answers(always(saidLater))
		b := w.starts("node-b")
		for minute := range 45 {
			w.sleeps(emailEvery)
			for _, s := range w.servers {
				if r, detail := s.reads(); r.EmailLateFor > 2*emailEvery || detail != "" {
					t.Fatalf("%d minutes after another server began %d emails wait for %q on %s for %s, which says %q",
						minute+1, r.EmailLateCount, r.EmailLateStep, s.e.selfNode(), r.EmailLateFor, detail)
				}
			}
		}
		if woken, _ := b.since(); len(woken) != 1 {
			t.Fatalf("premise: the second server woke %d agents", len(woken))
		}

		// THE FIRST ONE COMES TO NOTHING WITH THE NEXT EMAIL before another one is there: it claims none that it can't
		// read, and of two that look at the same moment it would hear of this one only where it is faster.
		b.e.stopEmail()
		w.judge.looksAs(func(ctx context.Context, _ string, _ *life) error {
			takesAMoment(ctx)
			return errors.New("its program broke off")
		})
		w.toDana("client-2.example")
		w.sleeps(emailEvery)
		c := w.starts("node-c")
		w.sleeps(statelog.EmailLateAlarm + emailEvery)
		for _, s := range []*mailLoop{a, c} {
			if _, detail := s.reads(); !strings.HasPrefix(detail, "1 email(s) of the company wait for the check that lets them leave, the first of them for 3") {
				t.Errorf("half an hour after both servers came to nothing with an email %s says %q", s.e.selfNode(), detail)
			}
		}

		c.e.stopEmail()
		w.sleeps(3 * time.Hour) // by when the email that the receiver put off has been due here again
		was := a.waiting()["deliveries"]
		goesOn := w.outside.hangs(w.outside.before, "client-1.example")
		disk.away.Store(false)
		w.sleeps(2*emailEvery + emailEvery/2)
		if is, busy := a.waiting()["deliveries"], w.outside.atWork(); was != 1 || is != 1 || len(busy) != 1 {
			t.Errorf("while a try is under way to %q %v emails wait to leave, and %v did before", busy, is, was)
		}
		goesOn()
	})
}

// A SERVER THAT GOES DOWN HOLDS NOTHING UP, however long its drain takes: what waited for it is another one's to
// take, or its own again after its next start.
//
// Mutation: keep what waits as with every loop that ends while email is on.
func TestAServerThatGoesDownHoldsNoEmailUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t, "node-a")
		s := w.servers[0]
		w.judge.goes(errors.New("signed out"))
		w.toDana("client-1.example")
		w.sleeps(statelog.EmailLateAlarm + 2*emailEvery)
		if _, detail := s.reads(); detail == "" || s.waiting()["checks"] != 1 {
			t.Fatalf("premise: after half an hour without a model an operator hears %q, and the gauge says %v", detail, s.waiting())
		}
		s.e.shuttingDown.Store(true)
		<-s.e.leaveEmail()
		if _, detail := s.reads(); detail != "" || len(s.waiting()) != 0 {
			t.Errorf("of a server that goes down an operator hears %q, and the gauge says %v", detail, s.waiting())
		}
	})
}

// rowsRead is a book in which nothing is due, and something else happens while that is read.
type rowsRead struct {
	allEmails
	due       []email.Message
	meanwhile func()
}

func (b rowsRead) Due(context.Context, email.Ripe) ([]email.Message, error) {
	b.meanwhile()
	return b.due, nil
}

func (rowsRead) List(context.Context, email.Filter) ([]email.Message, bool, error) {
	return nil, false, nil
}

// WHAT A STEP SAYS IS NEWER THAN THE ROWS that were being read as it ended. By them nobody waits for it any more,
// and only those that are read after it count.
//
// Mutation: go by the rows alone.
func TestAStepThatFailsWhileTheRowsAreReadIsNotForgotten(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
		m, since := email.Message{ID: uuid.Must(uuid.NewV7())}, e.now().Add(-time.Hour)
		l := &emailLaneAtWork{emailLane: emailLane{name: "checks"}, engine: e, begun: map[uuid.UUID]emailBegun{}}
		fails := func() { l.keep(t.Context(), m, since, errors.New("it broke off")) }
		fails()
		l.book = rowsRead{meanwhile: fails}
		if got, _ := l.measure(t.Context()); got.count != 1 || got.late < time.Hour {
			t.Errorf("an email whose step failed while the rows were read waits as %+v, want one for an hour", got)
		}
		l.book = rowsRead{meanwhile: func() {}}
		if got, _ := l.measure(t.Context()); got.count != 0 {
			t.Errorf("an email that is in no rows waits as %+v", got)
		}
	})
}

// A STEP THAT FOUND THE WAY OUT SHUT SAYS NOTHING OF ITS EMAIL. That waits as it did before the step, with what failed
// here before, and is begun again as soon as the way out is open.
//
// Mutation: note such a step as one that failed or went well, or pass its email over for a minute.
func TestAStepThatFoundTheWayOutShutLeavesTheWaitAsItWas(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
		m, broke := email.Message{ID: uuid.Must(uuid.NewV7())}, errors.New("their server broke off")
		l := &emailLaneAtWork{emailLane: emailLane{name: emailDeliveries}, engine: e, begun: map[uuid.UUID]emailBegun{},
			book: rowsRead{due: []email.Message{m}, meanwhile: func() {}}}
		l.keep(t.Context(), m, e.now().Add(-time.Hour), broke)
		l.keep(t.Context(), m, e.now(), emailShut{errors.New("no DNS server answers")})
		if got, failed := l.measure(t.Context()); got.count != 1 || got.late < time.Hour || !errors.Is(failed, broke) {
			t.Errorf("an email whose last step found the way out shut waits as %+v with %v, want one for an hour with %v", got, failed, broke)
		}
		if _, begun := l.atWork(); len(begun) != 0 {
			t.Errorf("it is passed over as %+v, want it begun as soon as the way out is open", begun)
		}
	})
}

// failing is what the loop of s said last in the log that it failed with, "" where it goes well.
//
// UNDER THE BOOK'S LOCK, which each look of the loop takes before it says how it went, so that the
// loop's next write comes behind this read for the race detector too.
func (s *mailLoop) failing() string {
	synctest.Wait()
	s.book.mu.Lock()
	defer s.book.mu.Unlock()
	for _, r := range s.e.email.loop.runners {
		if r.name == "loop" {
			return r.failing
		}
	}
	s.Fatal("no loop is at work")
	return ""
}

// WHAT FAILS EACH TIME IS HEARD, though the claim of every step puts the next one off. An email that
// breaks the model off each time counts from its first failure, over a minute in which nobody could
// say what waits, and what failed is said until a step on the email goes well, in the alarm and in
// the log alike. "Later" from the other side is no failure, however often it says so.
//
// Mutation: count what is due alone, forget a failure once it was told, begin anew where the book
// can't be read, or take a try that the other side put off for a failure.
func TestWhatFailsEachTimeIsHeard(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t, "node-a")
		s := w.servers[0]
		w.judge.looksAs(func(ctx context.Context, _ string, _ *life) error {
			takesAMoment(ctx)
			return errors.New("its program broke off")
		})
		_, words := w.toDana("client-1.example")
		w.sleeps(10 * time.Minute)
		w.shared.answers(false)
		w.sleeps(emailEvery)
		w.shared.answers(true)
		w.sleeps(17 * time.Minute)
		if _, detail := s.reads(); detail != "" {
			t.Errorf("after less than half an hour: %s", detail)
		}
		w.sleeps(3 * time.Minute)
		_, first := s.reads()
		if !strings.HasPrefix(first, "1 email(s) of the company wait for the check that lets them leave, the first of them for 31m") ||
			!strings.Contains(first, "The last one that failed here ended so: ") {
			t.Errorf("after half an hour in which every check broke off: %q", first)
		}
		if got := s.waiting(); got["checks"] != 1 {
			t.Errorf("while it waits for its next check the gauge says %v", got)
		}
		_, why, _ := strings.Cut(first, ". ")
		logged := s.failing()
		for range 30 {
			w.sleeps(emailEvery)
			if _, detail := s.reads(); !strings.HasSuffix(detail, why) || s.failing() != logged || logged == "" {
				t.Fatalf("a minute later the alarm says %q and the log %q, want what they said, %q and %q", detail, s.failing(), first, logged)
			}
		}
		w.judge.looksAs(nil)
		w.sleeps(time.Hour)
		if _, detail := s.reads(); w.outside.has(words) != 1 || detail != "" || s.failing() != "" {
			t.Errorf("once the check goes well it arrived %d times, the alarm says %q and the log %q", w.outside.has(words), detail, s.failing())
		}

		w.outside.answers(always(saidLater))
		w.toDana("client-2.example")
		w.sleeps(5 * time.Hour)
		if _, detail := s.reads(); detail != "" || s.failing() != "" {
			t.Errorf("where the other side says later each time the alarm says %q and the log %q", detail, s.failing())
		}
	})
}

// takesAMoment lasts as long as a step on a real server does at least, so that what failed in it is
// not told in the minute in which it began.
//
//fixedwait:bubble
func takesAMoment(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
	}
}

// EACH TRY IS COUNTED BY WHAT CAME OF IT, so that a company sees at once whether its emails
// arrive.
//
// Mutation: count every try as one that arrived, or none that broke off.
func TestEachTryIsCountedByWhatCameOfIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t, "node-a")
		for i, said := range []smtptalk.Result{saidYes, saidNoSuch, saidLater, saidNothing, cantLeave} {
			w.outside.answers(always(said))
			w.toDana(fmt.Sprintf("client-%d.example", i+1))
			synctest.Wait()
		}
		w.outside.answers(nil)
		w.outside.hangs(w.outside.before, "client-6.example")
		w.toDana("client-6.example")
		synctest.Wait()
		stopEmailOf(t, w.fleet)
		got := map[string]uint64{}
		for _, m := range w.servers[0].seen.Read() {
			if m.Name == metrics.EmailTries {
				got[m.Attrs["outcome"]] = m.Total
			}
		}
		for _, outcome := range []string{"delivered", "refused", "later", "unsure", "unfit", "broke_off"} {
			if got[outcome] != 1 {
				t.Errorf("%d tries are counted as %s, want 1 of each: %v", got[outcome], outcome, got)
			}
		}
	})
}

// threeAtATime is a book that shows three emails at a time, and counts the lists that hold what
// other servers took. Where it is set, reads says what becomes of reading an email's text.
type threeAtATime struct {
	*sharedBook
	reads    func(text string) (string, error)
	upToDate int
}

func (b *threeAtATime) List(ctx context.Context, f email.Filter) ([]email.Message, bool, error) {
	if f.UpToDate {
		b.upToDate++
	}
	shown, _, err := b.sharedBook.List(ctx, f)
	return shown[:min(len(shown), 3)], len(shown) > 3, err
}

func (b *threeAtATime) Body(ctx context.Context, id uuid.UUID) (email.Body, error) {
	body, err := b.sharedBook.Body(ctx, id)
	if err == nil && b.reads != nil {
		if body.Text, err = b.reads(body.Text); err != nil {
			return email.Body{}, err
		}
	}
	return body, err
}

// THE CHECK IS TOLD WHAT AN EMAIL ANSWERS: every word that the other side wrote in the thread, however many
// emails that was, the newest first, and none of the agent's own, or a number that the agent made up would be
// borne out by its earlier email. The subject of an answer is theirs, and not said to be the
// agent's. None is passed over at the first try that can't be read or is gone, since it could be the source that
// the check looks for, and neither is one that another server took a moment ago. OF A LONG THREAD NO MORE IS READ
// THAN THE CHECK COMPARES, and it is told that there was more, unless the last one ends where the room does.
//
// Mutation: read one page of a long thread, or fifty emails of it, or all of it however long, take our own
// emails for theirs, hand on the subject of an answer, pass over at once what can't be read or is gone, or go by
// what this server has. Say nothing of what stands behind the room, on that page or on the next one, or say it of
// each thread that fills it.
func TestTheCheckIsToldWhatAnEmailAnswers(t *testing.T) {
	t.Parallel()
	b := &threeAtATime{sharedBook: newSharedBook()}
	from, err := mailtext.ParseAddress("dana@client.example")
	if err != nil {
		t.Fatal(err)
	}
	dana := email.Party{Who: email.WhoPerson, Seat: "dana", Address: from}
	message := func(id uuid.UUID) email.Message {
		t.Helper()
		found, _, err := b.List(t.Context(), email.Filter{ID: id})
		if err != nil || len(found) != 1 {
			t.Fatalf("%d emails with one id: %v", len(found), err)
		}
		return found[0]
	}
	write := func(d email.Draft) email.Message {
		t.Helper()
		d.ID, d.Agent = uuid.Must(uuid.NewV7()), "maya"
		got, err := b.Write(t.Context(), d)
		if err != nil || got.State != email.StateChecking {
			t.Fatalf("an email is %q for %q: %v", got.State, got.Reason, err)
		}
		return message(got.ID)
	}
	var ids []string
	var answer email.Message
	want, most := "", email.MaxBefore+9 // more than an email that comes in is read with, and two on the last page
	for i := range most {
		id, text := fmt.Sprintf("%d@client.example", i), fmt.Sprintf("Question %d.", i)
		a := email.Arrival{Case: email.Case{Writer: dana, Copy: text},
			With: "prompt 1", SPF: true, Own: true, Kind: email.KindMail, Subject: "Plan A", MessageID: id, Refers: slices.Clone(ids),
			To: []email.Target{{Agent: "maya"}}, Original: strings.NewReader(text), Size: int64(len(text)),
			Word: email.WordFine, Looks: []email.Look{{Entry: "a", Word: email.WordFine}}}
		stands, err := b.Look(t.Context(), a)
		if err != nil {
			t.Fatal(err)
		}
		a.Joins = stands.Joins
		got, err := b.Take(t.Context(), a)
		if err != nil || got.State != email.StateAccepted {
			t.Fatalf("email %d is %q for %q: %v", i, got.State, got.Reason, err)
		}
		in := message(got.ID)
		ids, want = append(ids, id), text+"\n\n"+want
		if i < most-3 { // a day has no room for so many answers
			if err = b.Close(t.Context(), in.ID, false); err != nil {
				t.Fatal(err)
			}
			continue
		}
		answer = write(email.Draft{Thread: in.Thread, Answers: in.ID, Another: true, Body: finishedEmail(answerNo(i))})
	}
	if answer.Subject != "Plan A" {
		t.Fatalf("premise: the subject of an answer is %q, want the other side's", answer.Subject)
	}
	b.upToDate = 0
	l, err := new(Engine).letterOf(t.Context(), b, answer)
	if err != nil {
		t.Fatal(err)
	}
	if l.Kind != email.KindAnswer || l.Theirs != want || l.Subject != "" || l.Body.Text != answerNo(most-1) || l.Body.Order != "Answer them." ||
		l.To.Address != from {
		t.Errorf("the check of an answer is told of %q (%s), with the subject %q, to %s, and of theirs %q, want %q",
			l.Body.Text, l.Kind, l.Subject, l.To.Address, l.Theirs, want)
	}
	if b.upToDate != 1 {
		t.Errorf("%d lists of it hold what another server took a moment ago, want the first", b.upToDate)
	}
	for _, lost := range []error{email.ErrLost, emaildomain.ErrUnreadable} {
		b.reads = func(text string) (string, error) {
			if text == "Question 5." {
				return "", lost
			}
			return text, nil
		}
		if _, err = new(Engine).letterOf(t.Context(), b, answer); !errors.Is(err, lost) {
			t.Errorf("without one of theirs the check is told of the others, and not that %v: %v", lost, err)
		}
	}
	for _, c := range []struct {
		full int  // of the emails, the newest first, the one that fills the room
		over int  // how many bytes of it stand behind the room
		more bool // whether another one does
	}{
		{full: 2, over: 9, more: true},
		{full: most - 2, more: true}, // at the end of a page, with one more page behind it
		{full: most - 1, more: true}, // on the last page, with one more email behind it
		{full: most},
	} {
		reads, size := 0, 0
		b.reads = func(text string) (string, error) {
			if !strings.HasPrefix(text, "Question") { // which are theirs
				return text, nil
			}
			reads++
			if behind := len(mailcheck.Before("", text)); reads == c.full {
				text += strings.Repeat("a", mailcheck.MaxTheirs+c.over-size-behind)
			} else {
				size += behind
			}
			return text, nil
		}
		l, err := new(Engine).letterOf(t.Context(), b, answer)
		shown, more := strings.CutSuffix(l.Theirs, mailcheck.More)
		if err != nil || reads != c.full || len(shown) != mailcheck.MaxTheirs+c.over || more != c.more {
			t.Errorf("of a thread whose email %d fills what is compared, and %d bytes more, %d are read, %d bytes are handed on, and that there was more is said: %v (%v)",
				c.full, c.over, reads, len(shown), more, err)
		}
	}
	b.reads = nil
	l, err = new(Engine).letterOf(t.Context(), b, write(email.Draft{Subject: "Plan B", To: dana, Body: finishedEmail(answerNo(9))}))
	if err != nil || l.Kind != email.KindColleague || l.Subject != "Plan B" || l.Theirs != "" {
		t.Errorf("the check of an email that answers nobody (%s) has the subject %q and %q of theirs: %v", l.Kind, l.Subject, l.Theirs, err)
	}
}

// AN EARLIER EMAIL THAT IS LOST KEEPS NO CHECK WAITING FOR LONGER THAN AN HOUR, in either direction. Then the
// check goes on without it, is shown below its name that it stood there, and the log has its number. THE HOUR RUNS
// FROM THE FIRST FAILURE until that email can be read again or is erased, however far apart the tries are, for all
// that are lost at once, and on each server anew. A store that is away begins no such hour and ends none, and one
// that is erased is never passed over. Nor is the email that is answered, by the answer to it alone.
//
// Mutation: go on at once or never, forget the first failure where the tries lie apart or the store goes away, or
// remember it where the email was read since, take a store that is away or an email that is erased for one that is
// lost, begin the hour of one behind that of another, on its page or on the next, leave out the remark or the
// name, log nothing, or at each try, go on without what is answered, or not without the newest one on the way in.
func TestAnEarlierEmailThatIsLostIsWaitedForForAnHour(t *testing.T) {
	logs := captureLogs(t)
	const emails = 7 // on three pages
	b := &threeAtATime{sharedBook: newSharedBook()}
	from, err := mailtext.ParseAddress("dana@client.example")
	if err != nil {
		t.Fatal(err)
	}
	says := func(i int) (name, text string) { return fmt.Sprintf("Dana %d", i), fmt.Sprintf("Question %d.", i) }
	var ids []string
	// comes is the next email of the conversation, as a door has it before its check.
	comes := func() email.Arrival {
		t.Helper()
		b.passes(time.Second)
		id := fmt.Sprintf("%d@client.example", len(ids))
		name, text := says(len(ids))
		a := email.Arrival{Case: email.Case{Writer: email.Party{Who: email.WhoPerson, Seat: "dana", Address: from, Name: name}, Copy: text},
			With: "prompt 1", SPF: true, Own: true, Kind: email.KindMail, Subject: "Plan A", MessageID: id, Refers: slices.Clone(ids),
			To: []email.Target{{Agent: "maya"}}, Original: strings.NewReader(text), Size: int64(len(text)),
			Word: email.WordFine, Looks: []email.Look{{Entry: "a", Word: email.WordFine}}}
		stands, err := b.Look(t.Context(), a)
		if err != nil {
			t.Fatal(err)
		}
		ids, a.Joins = append(ids, id), stands.Joins
		return a
	}
	message := func(is email.Standing, err error, want email.State) email.Message {
		t.Helper()
		found, _, unread := b.List(t.Context(), email.Filter{ID: is.ID})
		if err != nil || unread != nil || is.State != want || len(found) != 1 {
			t.Fatalf("premise: an email is %q for %q, want %q: %v", is.State, is.Reason, want, errors.Join(err, unread))
		}
		return found[0]
	}
	var newest email.Message
	for range emails {
		is, err := b.Take(t.Context(), comes())
		newest = message(is, err, email.StateAccepted)
	}
	next := comes()
	is, err := b.Write(t.Context(), email.Draft{ID: uuid.Must(uuid.NewV7()), Agent: "maya", Thread: newest.Thread, Answers: newest.ID,
		Body: finishedEmail(answerNo(1))})
	answer := message(is, err, email.StateChecking)

	now := budgetNow
	starts := func() *Engine {
		e := new(Engine)
		e.clock, e.email.book = func() time.Time { return now }, b
		return e
	}
	// fails is what of the conversation can't be read, and why.
	type fails struct {
		why   error
		those []int
	}
	// loses has that be so from now on.
	loses := func(f fails) {
		b.reads = func(text string) (string, error) {
			for _, i := range f.those {
				if _, its := says(i); text == its {
					return "", f.why
				}
			}
			return text, nil
		}
	}
	number := func(i int) string { return next.Joins.Emails[emails-1-i].ID.String() }
	// without is the conversation as a check is shown it that goes on without those, and the line of the log for it.
	without := func(f fails) (_ string, lines []string) {
		var shown strings.Builder
		var numbers []string
		for i := emails - 1; i >= 0; i-- {
			name, text := says(i)
			if slices.Contains(f.those, i) {
				shown.WriteString(mailcheck.Lost(name))
				numbers = append(numbers, number(i))
			} else {
				shown.WriteString(mailcheck.Before(name, text))
			}
		}
		if len(numbers) > 0 {
			lines = []string{fmt.Sprint(numbers)}
		}
		return shown.String(), lines
	}
	// logged is what each line of the log names, from this one on, that a check goes on without.
	logged := func(from int) (lines []string) {
		for _, line := range logs.records(t)[from:] {
			if line["msg"] == "email_checked_without_earlier" {
				lines = append(lines, fmt.Sprint(line["earlier"]))
			}
		}
		return lines
	}

	gone := fmt.Errorf("its file is gone: %w", emaildomain.ErrUnreadable)
	none, one, two := fails{}, fails{gone, []int{1}}, fails{gone, []int{1, 5}}
	away, erased := fails{errors.New("the store is away"), []int{1}}, fails{email.ErrLost, []int{1}}
	const later, goesOn = false, true
	type try struct {
		after time.Duration // the one before it
		fails
		goes bool // on, without what can't be read
	}
	for name, tries := range map[string][]try{
		"the tries lie hours apart":    {{0, two, later}, {3 * time.Hour, two, goesOn}},
		"the tries lie close together": {{0, one, later}, {40 * time.Minute, one, later}, {19 * time.Minute, one, later}, {time.Minute, one, goesOn}},
		"a second one is lost later":   {{0, one, later}, {30 * time.Minute, two, later}, {40 * time.Minute, two, later}, {20 * time.Minute, two, goesOn}},
		"it is back within the hour":   {{0, one, later}, {59 * time.Minute, none, goesOn}},
		"it is back after the hour":    {{0, one, later}, {time.Hour, one, goesOn}, {time.Hour, none, goesOn}},
		"it is back, and lost again":   {{0, one, later}, {50 * time.Minute, none, goesOn}, {50 * time.Minute, one, later}, {time.Hour, one, goesOn}},
		"it is erased":                 {{0, one, later}, {time.Hour, erased, later}, {24 * time.Hour, erased, later}, {time.Minute, one, later}},
		"the store is away for a day":  {{0, away, later}, {24 * time.Hour, away, later}, {time.Minute, one, later}, {time.Hour, one, goesOn}},
		"the store goes away as well":  {{0, one, later}, {24 * time.Hour, away, later}, {time.Minute, one, goesOn}},
	} {
		for direction, check := range map[string]func(e *Engine) (string, error){
			"in": func(e *Engine) (string, error) { return emailChecker{e}.earlier(t.Context(), next.Joins) },
			"out": func(e *Engine) (string, error) {
				l, err := e.letterOf(t.Context(), b, answer)
				return l.Theirs, err
			},
		} {
			t.Run(name+", "+direction, func(t *testing.T) {
				e := starts()
				for i, c := range tries {
					now = now.Add(c.after)
					loses(c.fails)
					want, lines, why := "", []string(nil), c.why
					if c.goes {
						want, lines = without(c.fails)
						why = nil
					}
					before := len(logs.records(t))
					if shown, err := check(e); shown != want || !errors.Is(err, why) {
						t.Errorf("at try %d the check is shown %q, want %q, and waits for %v, want %v", i+1, shown, want, err, why)
					}
					if got := logged(before); !slices.Equal(got, lines) {
						t.Errorf("at try %d the log says that a check goes on without %q, want %q", i+1, got, lines)
					}
				}
				loses(one)
				if shown, err := check(starts()); !errors.Is(err, gone) || !strings.Contains(err.Error(), number(1)) {
					t.Errorf("a server that has just started goes on at once with %q, or doesn't say which email it waits for: %v", shown, err)
				}
			})
		}
	}

	e := starts()
	loses(fails{gone, []int{emails - 1}})
	for _, after := range []time.Duration{0, 3 * time.Hour, 24 * time.Hour} {
		now = now.Add(after)
		if _, err := e.letterOf(t.Context(), b, answer); !errors.Is(err, gone) || errors.Is(err, errEarlierAwaited) {
			t.Errorf("%s after the last try the email that is answered counts as one before it: %v", after, err)
		}
	}
	// THE NEXT EMAIL OF THEIRS WAITS FOR IT AS FOR ANY OTHER, though it is the newest, or the only one before it.
	// A server that has failed to read it for that answer since yesterday waits no more.
	name, _ := says(emails - 1)
	for _, those := range []email.Joined{next.Joins, {Emails: next.Joins.Emails[:1]}} {
		other := starts()
		if _, err := (emailChecker{other}).earlier(t.Context(), those); !errors.Is(err, errEarlierAwaited) {
			t.Errorf("behind %d emails, of which the newest is lost, another server doesn't wait: %v", len(those.Emails), err)
		}
		now = now.Add(emailTextAwaited)
		for _, server := range []*Engine{e, other} {
			if shown, err := (emailChecker{server}).earlier(t.Context(), those); err != nil || !strings.HasPrefix(shown, mailcheck.Lost(name)) {
				t.Errorf("behind %d emails, of which the newest has been lost for an hour, a check is shown %q: %v", len(those.Emails), shown, err)
			}
		}
	}
}

// oneServer is a DNS in which every domain has one mail server, and every name one address.
type oneServer struct{}

func (oneServer) LookupTXT(context.Context, string) ([]string, error)  { return nil, nil }
func (oneServer) LookupAddr(context.Context, string) ([]string, error) { return nil, nil }
func (oneServer) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	return []*net.MX{{Host: "mx." + name, Pref: 10}}, nil
}
func (oneServer) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
}
func (oneServer) HasCAA(context.Context, string) (bool, error) { return false, nil }

// speaks talks with a mail server in the test's own process.
type speaks struct{}

func (speaks) Deliver(ctx context.Context, c *net.TCPConn, d smtptalk.Delivery) (smtptalk.Result, error) {
	return smtptalk.Deliver(ctx, c, d)
}

// receiver is a mail server on the loopback that takes every email, and what it was told and
// given in each talk, once that is over.
func receiver(t *testing.T) (dial func(context.Context, string) (net.Conn, error), talks <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	all, over := make(chan string, 8), make(chan struct{})
	go func() {
		defer close(over)
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			all <- takesOneEmail(c)
			_ = c.Close()
		}
	}()
	t.Cleanup(func() { _ = listener.Close(); <-over })
	return func(ctx context.Context, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp4", listener.Addr().String())
	}, all
}

// takesOneEmail is one talk in which an email is taken, as the other side wrote it.
func takesOneEmail(c net.Conn) string {
	in, whole := bufio.NewReader(c), ""
	say := func(line string) { _, _ = io.WriteString(c, line+"\r\n") }
	say("220 mx.client.example")
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return whole
		}
		whole += line
		switch verb, _, _ := strings.Cut(strings.TrimSpace(line), " "); verb {
		case "DATA":
			say("354 go on")
			for line != ".\r\n" {
				if line, err = in.ReadString('\n'); err != nil {
					return whole
				}
				whole += line
			}
			say("250 taken")
		case "QUIT":
			say("221 bye")
			return whole
		default:
			say("250 ok")
		}
	}
}

// WHAT ARRIVES IS WHAT WAS CHECKED, to the byte, with a signature of the company's domain on top.
// The real way there is walked here, with a real mail server at its end: the check, the claim,
// the road that a node takes with the names that it asks for, the last question before the last
// bytes, and the answer.
//
// Mutation: compose the email anew, leave out the signature, send without asking the book, or have
// a node no road, or one of other names or with another process at its end.
func TestWhatArrivesIsWhatWasChecked(t *testing.T) {
	t.Parallel()
	r := newCheckRig(t, twoAgentsDoc, map[string]llm.Provider{"big": plays(submits("send")), "other": plays()})
	dial, talks := receiver(t)
	b := newSharedBook()
	r.e.email.world = &emailWorld{names: oneServer{}}
	way := r.e.emailRoad()
	road, real := way.straight.(*mailout.Road)
	if !real || road.Carrier != mailout.Carrier(r.e.emailProcesses()) || road.Dial != nil {
		t.Fatalf("a node's emails leave by %+v, want its own mail server's processes and port 25", road)
	}
	road.Carrier, road.Dial = speaks{}, dial // As it is, but for where they lead.
	r.e.email.signing.key, r.e.email.people = signingKey(), danaSits()
	mayLeave(r.e)
	to, err := mailtext.ParseAddress("dana@client.example")
	if err != nil {
		t.Fatal(err)
	}
	d := email.Draft{ID: uuid.Must(uuid.NewV7()), Agent: "maya", Subject: "Plan B", To: email.Party{Who: email.WhoPerson, Seat: "dana", Address: to},
		Body: finishedEmail(answerNo(1))}
	if _, err := b.Write(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	for _, want := range []email.State{email.StateWaiting, email.StateDelivered} {
		m, _, err := b.List(t.Context(), email.Filter{ID: d.ID})
		if err != nil {
			t.Fatal(err)
		}
		if err := steps(t.Context(), t.Context(), r.e, b, way, m[0]); err != nil {
			t.Fatalf("a step of an email that is %q: %v", m[0].State, err)
		}
		if m, _, _ = b.List(t.Context(), email.Filter{ID: d.ID}); m[0].State != want {
			t.Fatalf("the email is %q for %q, want %q", m[0].State, m[0].Reason, want)
		}
		if want == email.StateWaiting {
			continue
		}
		if m[0].Encryption != email.EncryptionNone {
			t.Errorf("the other server offers no encryption, and the email says that it left with %q", m[0].Encryption)
		}
		head, text, _ := strings.Cut(<-talks, "DATA\r\n")
		text, _, _ = strings.Cut(text, "\r\n.\r\n")
		signature, message, _ := strings.Cut(text, "\r\nFrom: ") // The signature names that line too.
		if message = "From: " + message + "\r\n"; message != string(d.Body.Bytes) {
			t.Errorf("what arrived is not what was checked:\n%q\n%q", message, d.Body.Bytes)
		}
		if !strings.HasPrefix(signature, "DKIM-Signature: ") || !strings.Contains(signature, "d=agents.example.com;") {
			t.Errorf("what arrived is signed with %q", signature)
		}
		for _, line := range []string{"EHLO mx.agents.example.com\r\n", "MAIL FROM:<" + m[0].Return.String() + ">", "RCPT TO:<dana@client.example>"} {
			if !strings.Contains(head, line) {
				t.Errorf("the other side was not told %q: %q", line, head)
			}
		}
	}
}
