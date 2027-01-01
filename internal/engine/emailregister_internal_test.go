package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/configplane"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
)

// emailSettingsDoc is a company that has settled its agents' email and not turned it on: the
// log and the book over it are there all the same. day is how many emails a day it receives.
func emailSettingsDoc(day int) string {
	return companyWithoutSandboxDoc + fmt.Sprintf(`
email:
  domain: agents.example.com
  budget: {received: {day: %d}}
`, day)
}

// emailBook is the book of e's company.
func emailBook(t *testing.T, e *Engine) *emaildomain.Book {
	t.Helper()
	b, err := e.EmailBook()
	if err != nil {
		t.Fatalf("EmailBook: %v", err)
	}
	return b
}

// emailToSWE is the n-th email from one of the company's people to its agent, which both
// models found fine.
func emailToSWE(t *testing.T, n int) email.Arrival {
	t.Helper()
	from, err := mailtext.ParseAddress(fmt.Sprintf("person-%d@example.com", n))
	if err != nil {
		t.Fatal(err)
	}
	text := fmt.Sprintf("Text %d", n)
	return email.Arrival{Case: email.Case{Writer: email.Party{Who: email.WhoPerson, Address: from, Seat: fmt.Sprintf("person-%d", n)},
		Copy: text}, With: "prompt 1", Kind: email.KindMail, MessageID: fmt.Sprintf("%d@mail.example", n),
		To: []email.Target{{Agent: "swe"}}, Original: strings.NewReader(text), Size: int64(len(text)),
		Word: email.WordFine, Looks: []email.Look{{Entry: "a", Word: email.WordFine}}}
}

// emailsWithin is how long a case waits for a running node to take an email, room for a few heartbeats that could not look
// at the log of emails, as on a busy machine: each has the node refuse them all for up to half a minute ([rowsAnewAfter]).
const emailsWithin = 2 * time.Minute

// takeEmail has b take a, and brings it again while the node can't take it for now, as whoever brings one does: it refuses
// every email ([refusedForNow]), or answered too late. Any other answer is the case's to judge.
func takeEmail(t *testing.T, b *emaildomain.Book, a email.Arrival) (email.Standing, error) {
	t.Helper()
	return bringEmail(t, b, a, func(err error) bool { return refusedForNow(err) || answeredTooLate(err) })
}

// answeredTooLate is whether an email wasn't taken because something that its node asks first, as how large the file store
// is or where the log ends, didn't answer in time, as on a busy machine. It is no refusal, though one can come of such a
// question.
func answeredTooLate(err error) bool {
	if read, unread := errors.AsType[*statelog.Refused](err); unread {
		return read.Code == statelog.RefuseBrokerStalled
	}
	return errors.Is(err, context.DeadlineExceeded) && !errors.As(err, new(*statelog.Unavailable))
}

// bringEmail has b take a, and again while again says so of the answer.
func bringEmail(t testing.TB, b *emaildomain.Book, a email.Arrival, again func(error) bool) (s email.Standing, err error) {
	t.Helper()
	defer func() {
		if again(err) {
			t.Logf("the email was refused last over: %v", err)
		}
	}()
	waitUntil(t, emailsWithin, "the node to take an email", func() bool {
		if original, ok := a.Original.(io.Seeker); ok {
			_, _ = original.Seek(0, io.SeekStart) // the try before may have read it
		}
		s, err = b.Take(t.Context(), a)
		return !again(err)
	})
	return s, err
}

// A LIST MAKES NO KEY AND WRITES NOTHING in a company that never had an email, be it the first
// thing that anybody asks of its book: it answers that there is none. Whoever asks waits ten
// seconds, and the company's keys are a dozen steps of the broker's that a busy node takes longer
// over. So is a system's address left out, and not made, as somebody looks at how email stands. They
// are there before the first email is all the same, made as soon as the settings have email on.
//
// Mutation: give the book Engine.makeEmailKeys for its questions, ask for it in emailSystems, or have
// the worker make keys only for a company that lists a system.
func TestAListMakesNoKeyAndWritesNothing(t *testing.T) {
	t.Parallel()
	e := newSandboxNodeWith(t, parseCompany(t, emailSettingsDoc(2)), func(*Options) {})
	running, err := e.runningEmailLog()
	if err != nil {
		t.Fatal(err)
	}
	end := func() uint64 {
		t.Helper()
		last, err := running.log.End(t.Context())
		if err != nil {
			t.Fatalf("read the end of the log: %v", err)
		}
		return last
	}
	before, b := end(), emailBook(t, e)
	waitUntil(t, emailsWithin, "the rows to hold the whole log", func() bool { return running.runner.Reached().Seq >= before })
	for name, f := range map[string]email.Filter{"all": {}, "of an address": {Address: mailAddress(t, "jane@example.com")}} {
		if listed, more, err := b.List(t.Context(), f); err != nil || len(listed) != 0 || more {
			t.Errorf("the first list, %s: %d emails (more: %t), %v, want none", name, len(listed), more, err)
		}
	}
	listing := seatedEmailCompany(t, listedDoc)
	for _, s := range e.emailSystems(t.Context(), listing) {
		if s.Address != "" {
			t.Errorf("the system %s is shown an address whose key nobody has made", s.Name)
		}
	}
	if after := end(); after != before {
		t.Errorf("the questions wrote %d records on the log of emails", after-before)
	}
	store := fleetsecrets.New(e.backends.Fleet, e.cipher).Estate()
	for _, name := range []string{emaildomain.ContentKeyName, emaildomain.LookupKeyName} {
		if _, err := store.Get(t.Context(), name); !errors.Is(err, secrets.ErrNotFound) {
			t.Errorf("after the questions the store holds %s: %v", name, err)
		}
	}
	on := emailCompany(t, strings.Replace(emailSettingsDoc(2), "\nemail:\n", "\nemail:\n  enabled: true\n", 1))
	if _, _, err := e.Apply(t.Context(), on.Config, time.Now()); err != nil {
		t.Fatalf("turn email on: %v", err)
	}
	if err := e.emailKeeper().run(t.Context(), t.Context()); err != nil {
		t.Fatalf("keep the keys: %v", err)
	}
	for _, name := range []string{emaildomain.ContentKeyName, emaildomain.LookupKeyName} {
		if _, err := store.Get(t.Context(), name); err != nil {
			t.Errorf("email is on, and %s waits for the first one to be made: %v", name, err)
		}
	}
}

// THE COMPANY'S KEYS FOR EMAIL ARE MADE WITH ITS FIRST ONE, AND NEVER OVER A LOST ONE. An email
// sealed under a key that was deleted opens under no other, and an address hashed under another is
// found by nobody: whoever is told so puts the key back. That is so also where every email is
// erased, and an address that wants none is all there is.
//
// Mutation: let mayMintEmailKey allow every key, or ask for emails alone in emaildomain.Holds.
func TestALostKeyOfTheCompanysEmailsIsNotMadeAnew(t *testing.T) {
	t.Parallel()
	e := newSandboxNodeWith(t, parseCompany(t, emailSettingsDoc(2)), func(*Options) {})
	fleet := e.backends.Fleet
	store := fleetsecrets.New(fleet, e.cipher).Estate()
	names := []string{emaildomain.ContentKeyName, emaildomain.LookupKeyName}
	for _, name := range names {
		if _, err := store.Get(t.Context(), name); !errors.Is(err, secrets.ErrNotFound) {
			t.Fatalf("the premise: a company without an email holds %s: %v", name, err)
		}
	}
	b := emailBook(t, e)
	first, err := takeEmail(t, b, emailToSWE(t, 1))
	if err != nil || first.State != email.StateAccepted {
		t.Fatalf("the first email: %+v, %v", first, err)
	}
	for _, name := range names {
		record, found, err := fleet.Secret(t.Context(), name)
		if err != nil || !found {
			t.Fatalf("the first email made no %s: %v", name, err)
		}
		// DELETED UNDER THE ENGINE, and asked for by a node that starts then.
		if removed, err := fleet.DeleteSecret(t.Context(), name); err != nil || !removed {
			t.Fatalf("delete %s: %v, %v", name, removed, err)
		}
		e.emailKeysHeld.Store(nil)
		if _, _, err := b.List(t.Context(), email.Filter{}); !errors.Is(err, emaildomain.ErrKeyDeleted) {
			t.Errorf("without %s the emails are read: %v", name, err)
		}
		if _, err := b.Delete(t.Context(), email.Filter{ID: first.ID}); !errors.Is(err, emaildomain.ErrKeyDeleted) {
			t.Errorf("without %s an email is decided about: %v", name, err)
		}
		if _, err := store.Get(t.Context(), name); !errors.Is(err, secrets.ErrNotFound) {
			t.Errorf("%s was made anew over the one that was deleted: %v", name, err)
		}
		if err := fleet.PutSecret(t.Context(), record); err != nil {
			t.Fatalf("put %s back: %v", name, err)
		}
		if listed, _, err := b.List(t.Context(), email.Filter{}); err != nil || len(listed) != 1 || listed[0].Party.Seat != "person-1" {
			t.Errorf("with %s back: %d emails, %v", name, len(listed), err)
		}
	}
	if err := b.Close(t.Context(), first.ID, true); err != nil {
		t.Fatalf("its writer wants no email: %v", err)
	}
	if gone, err := b.Delete(t.Context(), email.Filter{ID: first.ID}); err != nil || gone != 1 {
		t.Fatalf("erase it: %d, %v", gone, err)
	}
	if removed, err := fleet.DeleteSecret(t.Context(), emaildomain.LookupKeyName); err != nil || !removed {
		t.Fatalf("delete the key: %v, %v", removed, err)
	}
	e.emailKeysHeld.Store(nil)
	if _, _, err := b.List(t.Context(), email.Filter{}); !errors.Is(err, emaildomain.ErrKeyDeleted) {
		t.Errorf("without the key that finds the address which wants no email: %v", err)
	}
	if _, err := e.makeEmailKeys(t.Context()); !errors.Is(err, emaildomain.ErrKeyDeleted) {
		t.Errorf("a key is made over the one that finds that address: %v", err)
	}
}

// WHOEVER WAITS FOR THE WORD ABOUT AN EMAIL IS TOLD OF EACH COMMIT, and that a peer's copy
// took the place of this node's rows, which no commit says. Nothing else ends a wait.
//
// Mutation: build the applier in the register with nil, or drop Tell from estateReplaced.
func TestWhoeverWaitsForAnEmailIsToldThatItMoved(t *testing.T) {
	t.Parallel()
	e := &Engine{directoryNudge: make(chan struct{}, 1)}
	s := &stateLog{nodeID: "node-a", applyHooks: e.applyHooks()}
	entry, ok := registrationFor(emaildomain.Domain{}.Name())
	if !ok {
		t.Fatal("the register has no email log")
	}
	applier, err := entry.NewApplier(s)
	if err != nil {
		t.Fatalf("build the applier: %v", err)
	}
	for what, moves := range map[string]func(){
		"a commit": func() { applier.Committed(t.Context()) }, "a peer's copy": s.estateReplaced,
	} {
		next := e.emailMoves.Next()
		moves()
		select {
		case <-next:
		default:
			t.Errorf("after %s nobody who waits looks again", what)
		}
	}
}

// THE BOOK COUNTS BY THE COMPANY'S DAY AND THE LOG'S CLOCK, AND HOLDS EACH AGENT TO ITS OWN
// BUDGET. A budget's day turns at midnight where the company is. What time it is the log says
// to all servers alike, so one that can't ask it decides nothing, whatever its own clock says.
//
// Mutation: cut the windows without the company's zone, take time.Now for the log's clock, or
// give an agent no ceilings.
func TestTheBookCountsByTheCompanysDayAndTheLogsClock(t *testing.T) {
	t.Parallel()
	doc := strings.Replace(emailSettingsDoc(20), "    handle: swe\n", "    handle: swe\n    email_budget: {received: {day: 3}}\n", 1) +
		"  seat_budget: {sent: {day: 7}}\ntimezone: Asia/Kolkata\n"
	e := newSandboxNodeWith(t, parseCompany(t, doc), func(*Options) {})
	b := emailBook(t, e)
	used, err := b.Used(t.Context())
	if err != nil {
		t.Fatalf("Used: %v", err)
	}
	ceilings := map[string]int{}
	for _, u := range used {
		if u.Period != string(period.Day) {
			continue
		}
		ceilings[u.Agent+" "+u.Counter] = u.Ceiling
		if at := u.Until.In(e.Company().Config.Location()).Format(time.TimeOnly); at != "00:00:00" {
			t.Errorf("the day of %q ends at %s where the company is", u.Agent+" "+u.Counter, at)
		}
	}
	for _, c := range []struct {
		of   string
		want int
	}{{" " + book.CounterReceived, 20}, {"swe " + book.CounterReceived, 3}, {"swe " + book.CounterSent, 7}} {
		if ceilings[c.of] != c.want {
			t.Errorf("%q may have %d a day, want %d", c.of, ceilings[c.of], c.want)
		}
	}
	running, err := e.runningEmailLog()
	if err != nil {
		t.Fatal(err)
	}
	left, leave := context.WithCancel(t.Context())
	leave()
	if l, err := e.emailLimits(left, running); err == nil {
		t.Errorf("without the log's clock it is %s", l.Now)
	}
	rows, err := e.emailRows()
	if err != nil {
		t.Fatal(err)
	}
	if again, err := e.emailRows(); err != nil || again != rows || emailBook(t, e) != b {
		t.Errorf("a process decides in two places, which would race each other: %v", err)
	}
}

// A COMPANY THAT TOOK EMAIL OUT OF ITS SETTINGS STILL ERASES WHAT IT HAD, for somebody who
// asks for it and for its age.
//
// Mutation: need the settings of email for a deletion.
func TestACompanyThatTookEmailOutStillErases(t *testing.T) {
	t.Parallel()
	e := newSandboxNodeWith(t, parseCompany(t, emailSettingsDoc(5)), func(*Options) {})
	b := emailBook(t, e)
	for n := range 2 {
		if s, err := takeEmail(t, b, emailToSWE(t, n)); err != nil || s.State != email.StateAccepted {
			t.Fatalf("an email: %+v, %v", s, err)
		}
	}
	if status, stages, err := e.Apply(t.Context(), parseCompany(t, companyWithoutSandboxDoc), time.Now()); err != nil || status != configplane.StatusOK {
		t.Fatalf("Apply = (%s, %v, %v), want ok", status, stages, err)
	}
	if listed, _, err := b.List(t.Context(), email.Filter{}); err != nil || len(listed) != 2 {
		t.Errorf("List: %d emails, %v", len(listed), err)
	}
	for _, f := range []email.Filter{{Address: emailToSWE(t, 0).Writer.Address}, {Before: time.Now().Add(time.Hour)}} {
		if gone, err := b.Delete(t.Context(), f); err != nil || gone != 1 {
			t.Errorf("%d emails went, %v; want one", gone, err)
		}
	}
}

// THE BOOK IS HELD TO THE SETTINGS AS THEY STAND NOW: a budget that an admin raises counts
// for the very next email, with no restart.
//
// Mutation: read the company once, in EmailBook.
func TestARaisedEmailBudgetCountsForTheNextEmail(t *testing.T) {
	t.Parallel()
	e := newSandboxNodeWith(t, parseCompany(t, emailSettingsDoc(2)), func(*Options) {})
	b := emailBook(t, e)
	take := func(n int, state email.State, limit string) {
		t.Helper()
		if s, err := takeEmail(t, b, emailToSWE(t, n)); err != nil || s.State != state || s.Room.Limit != limit {
			t.Errorf("email %d stands %q for %q, %v; want %q for %q", n, s.State, s.Room.Limit, err, state, limit)
		}
	}
	take(1, email.StateAccepted, "")
	take(2, email.StateAccepted, "")
	take(3, email.StateChecked, book.LimitReceived)
	if status, stages, err := e.Apply(t.Context(), parseCompany(t, emailSettingsDoc(3)), time.Now()); err != nil || status != configplane.StatusOK {
		t.Fatalf("Apply = (%s, %v, %v), want ok", status, stages, err)
	}
	take(3, email.StateAccepted, "")
	used, err := b.Used(t.Context())
	if err != nil || len(used) == 0 || used[0].Counter != book.CounterReceived || used[0].Used != 3 || used[0].Ceiling != 3 {
		t.Errorf("Used: %+v, %v; want three of three received first", used, err)
	}
}

// THE END OF A STEP IS WRITTEN DOWN THOUGH THE FILE STORE DOESN'T SAY HOW LARGE IT IS, on a node that
// never heard it since it started. It takes no room, and an email that arrived would leave once more.
// One that comes in waits until there is an answer.
//
// Mutation: ask for the room in Engine.emailLimits.
func TestAnEndNeedsNoWordOfTheFileStore(t *testing.T) {
	t.Parallel()
	e := newSandboxNodeWith(t, parseCompany(t, emailSettingsDoc(9)), func(o *Options) {
		back, err := OpenBackends(t.Context(), o.Bootstrap, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { back.Close(context.WithoutCancel(t.Context())) })
		back.Objects = filesIn(t, back.Fleet, aStore{Backend: &reservedBackend{Backend: memobj.New(), err: errors.New("the broker is away")}})
		o.Backends = back
	})
	heard := func(room int64) {
		e.emailSpace.mu.Lock()
		defer e.emailSpace.mu.Unlock()
		e.emailSpace.bytes, e.emailSpace.next = room, time.Now().Add(time.Hour)
	}
	b := emailBook(t, e)
	heard(1 << 30)
	in := takenEmail(t, b, emailToSWE(t, 1), email.StateAccepted)
	heard(0)
	if s, err := b.Take(t.Context(), emailToSWE(t, 2)); err == nil {
		t.Errorf("an email comes in though nobody knows how much room there is: %+v", s)
	}
	if err := b.End(t.Context(), in, "", email.Outcome{State: email.StateHanded}); err != nil {
		t.Errorf("that its agent was woken can't be written down: %v", err)
	}
}
