package engine

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/configplane"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/maintenance"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/objstore/references"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/trashreap"
)

// states is how each email stands that f names.
func states(t *testing.T, b *emaildomain.Book, f email.Filter) map[uuid.UUID]email.State {
	t.Helper()
	listed, _, err := b.List(t.Context(), f)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	out := map[uuid.UUID]email.State{}
	for _, m := range listed {
		out[m.ID] = m.State
	}
	return out
}

// takenEmail takes an email and wants it to come to state.
func takenEmail(t *testing.T, b *emaildomain.Book, a email.Arrival, state email.State) uuid.UUID {
	t.Helper()
	s, err := takeEmail(t, b, a)
	if err != nil || s.State != state {
		t.Fatalf("take an email: %+v, %v; want it %s", s, err, state)
	}
	for id, is := range states(t, b, email.Filter{}) {
		if is == state && (s.ID == uuid.Nil || id == s.ID) {
			return id
		}
	}
	t.Fatalf("no email stands %s", state)
	return uuid.Nil
}

// AN EMAIL GOES WHEN ITS TIME IS OVER, ALSO WHERE EMAIL IS OFF: a year after it came, and one
// that reached nobody after thirty days. Whoever turned email off has not said that strangers'
// letters may stay for ever.
//
// Mutation: ask for the switch in Engine.emailTrash, keep one of the two for the other's time,
// or delete by the id alone in emailTrash.PurgeTrashed.
func TestKeepingTimesRunWhileEmailIsOff(t *testing.T) {
	t.Parallel()
	e := newSandboxNodeWith(t, parseCompany(t, emailSettingsDoc(9)), func(*Options) {})
	if e.emailOn() == nil {
		t.Fatal("the premise: this company has email")
	}
	b, fleet, now := emailBook(t, e), coordmem.NewFleet(), time.Now()
	refused := emailToSWE(t, 2)
	refused.Word = email.WordSpam
	refused.Looks = []email.Look{{Entry: "a", Word: email.WordSpam}, {Entry: "b", Word: email.WordSpam}}
	kept, gone := takenEmail(t, b, emailToSWE(t, 1), email.StateAccepted), takenEmail(t, b, refused, email.StateRefused)
	reap := func(days int, source string, want trashreap.SourceReport) {
		t.Helper()
		got := reapSource(t, e, fleet, now.Add(time.Duration(days)*24*time.Hour), source)
		if want.Source = source; got.Purged != want.Purged || got.Skipped != 0 || got.Failed != 0 {
			t.Errorf("after %d days the pass over %q says %+v, want %d gone", days, source, got, want.Purged)
		}
	}
	for _, trash := range e.emailTrash() {
		if trash.Name() != "email-stopped" {
			continue
		}
		// Its server brought it again after it was listed, and this time it was taken.
		if err := trash.PurgeTrashed(t.Context(), kept.String(), now.Add(32*24*time.Hour), ""); !errors.Is(err, trashreap.ErrNotEligible) {
			t.Errorf("one that an agent has by now: %v, want that it is not to go", err)
		}
	}
	reap(29, "email-stopped", trashreap.SourceReport{})
	reap(32, "email-stopped", trashreap.SourceReport{Purged: 1})
	if left := states(t, b, email.Filter{}); len(left) != 1 || left[gone] != "" || left[kept] != email.StateAccepted {
		t.Errorf("after 32 days there are %v, want the one that was taken alone", left)
	}
	reap(364, "email", trashreap.SourceReport{})
	reap(367, "email", trashreap.SourceReport{Purged: 1})
	if left := states(t, b, email.Filter{}); len(left) != 0 {
		t.Errorf("after 367 days there are still %v", left)
	}
}

// AN ERASED EMAIL LEAVES NO FILE, and no trace in the copy of the rows that a new server
// begins from: whoever asks to be forgotten is told that nothing is left. Its file goes with
// the collector's first pass a day later, which keeps what every other email says.
//
// Mutation: leave the emails' table out of references.All, or out of the collector's estates.
func TestAnErasedEmailLeavesNoFile(t *testing.T) {
	t.Parallel()
	var ahead atomic.Int64 // of the store's clock, by which a file is a day old
	clock := func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	e := newSandboxNodeWith(t, parseCompany(t, emailSettingsDoc(9)), func(o *Options) {
		back, err := OpenBackends(t.Context(), o.Bootstrap, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { back.Close(context.WithoutCancel(t.Context())) })
		back.Objects = filesIn(t, back.Fleet, aStore{Backend: memobj.NewAt(clock)})
		o.Backends = back
	})
	b := emailBook(t, e)
	stays := takenEmail(t, b, emailToSWE(t, 1), email.StateAccepted)
	first := files(t, e)
	s, err := takeEmail(t, b, emailToSWE(t, 2))
	if err != nil {
		t.Fatal(err)
	}
	goes := s.ID
	if len(first) != 1 || len(files(t, e)) != 2 {
		t.Fatalf("the premise: the store has %d files for the first email, and %d for both", len(first), len(files(t, e)))
	}
	if n, err := b.Delete(t.Context(), email.Filter{Address: emailToSWE(t, 2).Writer.Address}); err != nil || n != 1 {
		t.Fatalf("erase the second: %d, %v", n, err)
	}
	refs, err := collect.Sources(references.All, objectEstatesFor(e.native.Load(), e.ArtifactsReader(), e.AssistantReader(),
		e.ExecutorReader(), e.EmailLogReader())...)
	if err != nil {
		t.Fatal(err)
	}
	collector, err := collect.New(collect.Options{Store: e.Objects(), References: refs, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	ahead.Store(int64(49 * time.Hour))
	if _, err := collector.Collect(t.Context()); err != nil {
		t.Fatalf("collect: %v", err)
	}
	if left := files(t, e); !slices.Equal(left, first) {
		t.Errorf("two days later the store has %v, want the first email's file %v alone", left, first)
	}
	if body, err := b.Body(t.Context(), stays); err != nil || body.Text != "Text 1" {
		t.Errorf("the other email says %q, %v", body.Text, err)
	}
	if _, err := b.Body(t.Context(), goes); !errors.Is(err, email.ErrLost) {
		t.Errorf("the erased email says %v, want that there is none", err)
	}

	// AS THE LOG'S SNAPSHOT IS TAKEN, and a backup's copy (statelog, backup).
	rows, err := e.backends.Store.ReplicatedDB()
	if err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(t.TempDir(), "snapshot.db")
	if _, err := rows.Backup(t.Context(), snapshot); err != nil {
		t.Fatalf("copy the rows: %v", err)
	}
	held, err := os.ReadFile(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(held, []byte(stays.String())) || bytes.Contains(held, []byte(goes.String())) {
		t.Errorf("the copy names the email that stays: %v, and the erased one: %v", bytes.Contains(held, []byte(stays.String())),
			bytes.Contains(held, []byte(goes.String())))
	}
}

// files are the names of everything in e's object store.
func files(t *testing.T, e *Engine) (names []string) {
	t.Helper()
	if err := e.Objects().List(t.Context(), func(o objstore.Info) error {
		names = append(names, o.Name)
		return nil
	}); err != nil {
		t.Fatalf("list the files: %v", err)
	}
	slices.Sort(names)
	return names
}

// removals retires the mailboxes of agents that left e's company, on a registry whose clock the
// case moves. There is nothing else to retire: e's own hooks delete the emails.
type removals struct {
	t       *testing.T
	e       *Engine
	r       *Reconciler
	m       *maintenance.Mailboxes
	records *coordmem.Fleet
	now     time.Time
}

func newRemovals(t *testing.T, e *Engine) *removals {
	t.Helper()
	x := &removals{t: t, e: e, r: fleetReconciler(t, e), records: coordmem.NewFleet(), now: time.Now().UTC()}
	x.records.Clock = func() time.Time { return x.now }
	m, err := maintenance.NewMailboxes(maintenance.MailboxOptions{Records: x.records, Queue: e.backends.Queue,
		Leases: &coordmem.Backend{}, Owner: "removals", LeaseTTL: time.Minute, Roster: e.activeSeats,
		Work: func(context.Context, uuid.UUID, string, time.Time) error { return nil },
		Runs: func(context.Context, uuid.UUID, string, string, int64) (maintenance.SeatRunsWaiting, error) {
			return maintenance.SeatRunsWaiting{}, nil
		},
		Sessions: func(context.Context, uuid.UUID, string, time.Time) error { return nil },
		Emails:   e.retireSeatEmails,
	})
	if err != nil {
		t.Fatal(err)
	}
	x.m = m
	return x
}

// company has e run doc, as a change of its settings does.
func (x *removals) company(doc string) {
	x.t.Helper()
	tickApplies(x.t, x.e, x.r, activateRevision(x.t, x.e, doc))
	for _, seat := range x.e.Company().Seats() {
		if err := x.m.Register(x.t.Context(), seat); err != nil {
			x.t.Fatalf("register %s: %v", seat.Handle, err)
		}
	}
	x.after(0)
}

// after is the sweep after so long, and how many mailboxes it retired.
func (x *removals) after(d time.Duration) (retired int64) {
	x.t.Helper()
	x.now = x.now.Add(d)
	for _, job := range x.m.Jobs() {
		n, err := job.Run(x.t.Context(), x.now, x.now)
		if err != nil {
			x.t.Fatalf("sweep: %v", err)
		}
		retired += n
	}
	return retired
}

// withoutSWE is the company of emailSettingsDoc without the agent swe, and with another in its
// place.
func withoutSWE(day int) string {
	return strings.Replace(emailSettingsDoc(day), "  - name: SWE\n    handle: swe\n", "  - name: QA\n    handle: qa\n", 1)
}

// AN ADDRESS THAT IS GIVEN AGAIN AFTER A DAY STARTS EMPTY, and one that is given again before
// finds everything: whoever took an agent out by mistake puts it back within the day, and the
// next one of that name must not find what strangers wrote to the one before it. Its budget
// begins anew too.
//
// Mutation: leave the emails out of Engine.buildMailboxes, or delete them as soon as the agent
// has gone.
func TestAHandleGivenAgainAfterADayStartsEmpty(t *testing.T) {
	t.Parallel()
	e := newSandboxNodeWith(t, parseCompany(t, emailSettingsDoc(9)), func(*Options) {})
	b, x := emailBook(t, e), newRemovals(t, e)
	x.company(emailSettingsDoc(9))
	for n := range 2 {
		takenEmail(t, b, emailToSWE(t, n), email.StateAccepted)
	}
	has := func(when string, emails, used int) {
		t.Helper()
		if got := states(t, b, email.Filter{Agent: "swe"}); len(got) != emails {
			t.Errorf("%s swe has the emails %v, want %d", when, got, emails)
		}
		counts, err := b.Used(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range counts {
			if u.Agent == "swe" && u.Counter == "received" && u.Used != used {
				t.Errorf("%s swe has used up %d of the emails it may get, want %d", when, u.Used, used)
			}
		}
	}
	x.company(withoutSWE(9))
	if n := x.after(23 * time.Hour); n != 0 {
		t.Errorf("after 23 hours %d mailboxes were retired", n)
	}
	x.company(emailSettingsDoc(9))
	has("back within the day", 2, 2)

	x.company(withoutSWE(9))
	if n := x.after(25 * time.Hour); n != 1 {
		t.Fatalf("after 25 hours %d mailboxes were retired, want one", n)
	}
	x.company(emailSettingsDoc(9))
	has("given again after a day", 0, 0)
	takenEmail(t, b, emailToSWE(t, 3), email.StateAccepted)
	has("with an email of its own", 1, 1)
}

// AN ANSWER OUTLIVES ITS AGENT. Whoever wrote was promised one, and an answer that is written
// is on its way to somebody: it is checked and sent although its agent left the company a day
// ago, and it goes with its file once it has arrived. What the agent had at rest goes at once.
//
// Mutation: delete every row of the agent, or never the ones that were on their way.
func TestAnAnswerOutlivesItsAgent(t *testing.T) {
	t.Parallel()
	e := newSandboxNodeWith(t, parseCompany(t, emailSettingsDoc(9)), func(*Options) {})
	b, x := emailBook(t, e), newRemovals(t, e)
	x.company(emailSettingsDoc(9))
	in := takenEmail(t, b, emailToSWE(t, 1), email.StateAccepted)
	out, err := b.Write(t.Context(), email.Draft{ID: uuid.New(), Answers: in, Given: []uuid.UUID{in}, Agent: "swe",
		Body: email.Body{Text: "Dear Jane"}})
	if err != nil || out.State != email.StateChecking {
		t.Fatalf("write an answer: %+v, %v", out, err)
	}
	closed := takenEmail(t, b, emailToSWE(t, 2), email.StateAccepted)
	if err := b.Close(t.Context(), closed, false); err != nil {
		t.Fatal(err)
	}
	x.company(withoutSWE(9))
	if n := x.after(25 * time.Hour); n != 1 {
		t.Fatalf("%d mailboxes were retired, want one", n)
	}
	if left := states(t, b, email.Filter{}); left[out.ID] != email.StateChecking || left[closed] != "" {
		t.Errorf("a day after its agent left there are %v, want the answer and not the closed email", left)
	}
	if of := states(t, b, email.Filter{Agent: "swe"}); len(of) != 0 {
		t.Errorf("by its handle %v are found, which another agent may have by now", of)
	}
	if body, err := b.Body(t.Context(), out.ID); err != nil || body.Text != "Dear Jane" {
		t.Errorf("the answer says %q, %v", body.Text, err)
	}
	for _, step := range []struct {
		by      string
		of      email.State
		outcome email.Outcome
	}{{"check", email.StateChecking, email.Outcome{Word: email.WordSend}},
		{"delivery", email.StateWaiting, email.Outcome{State: email.StateDelivered}}} {
		if _, err := b.Claim(t.Context(), email.Message{ID: out.ID, State: step.of}, step.by); err != nil {
			t.Fatalf("claim it for its %s: %v", step.by, err)
		}
		if step.by == "delivery" {
			if err := b.Ahead(t.Context(), out.ID, step.by); err != nil {
				t.Fatalf("its last bytes may not go: %v", err)
			}
		}
		if err := b.End(t.Context(), out.ID, step.by, step.outcome); err != nil {
			t.Fatalf("end its %s: %v", step.by, err)
		}
	}
	if left := states(t, b, email.Filter{}); left[out.ID] != "" {
		t.Errorf("it has arrived, and there is still %v", left)
	}
}

// A SERVER THAT IS BEHIND DELETES NOBODY'S EMAILS. The company it still runs may lack an agent that
// has been given its address back since, and what it deletes then is gone for good.
//
// Mutation: judge by Engine.Company in Engine.retireSeatEmails.
func TestAServerThatIsBehindDeletesNobodysEmails(t *testing.T) {
	t.Parallel()
	e := newSandboxNodeWith(t, parseCompany(t, emailSettingsDoc(9)), func(*Options) {})
	b, x := emailBook(t, e), newRemovals(t, e)
	x.company(emailSettingsDoc(9))
	in := takenEmail(t, b, emailToSWE(t, 1), email.StateAccepted)
	x.company(withoutSWE(9))
	seat, _ := org.DeriveAgentID(e.Company().Org.Name, "swe")
	back := activateRevision(t, e, emailSettingsDoc(9))
	if err := e.retireSeatEmails(t.Context(), seat, "swe"); err == nil {
		t.Error("before it runs the settings of the fleet it deletes the emails of an agent")
	}
	tickApplies(t, e, x.r, back)
	if err := e.retireSeatEmails(t.Context(), seat, "swe"); err != nil {
		t.Errorf("once it runs them: %v", err)
	}
	if left := states(t, b, email.Filter{Agent: "swe"}); left[in] != email.StateAccepted {
		t.Errorf("the agent is back and has the emails %v, want its one", left)
	}
}

// WHOSE EMAILS A RETIRED SEAT'S ARE. Its record names the handle, or, where only the broker
// remembered it, the seat's id does. A company that was renamed has other ids for the same
// agents, and its emails are still theirs.
//
// Mutation: leave out the seats of the company, or match a record without a handle by nothing.
func TestARetiredSeatsEmailsAreFoundByItsHandleOrItsID(t *testing.T) {
	t.Parallel()
	of := func(company, handle string) uuid.UUID {
		id, ok := org.DeriveAgentID(company, handle)
		if !ok {
			t.Fatalf("no id for %s of %s", handle, company)
		}
		return id
	}
	known := []string{"ann", "ben", "swe"}
	seats := []placement.Seat{{ID: of("Nimbus", "ben"), Handle: "ben"}}
	for name, c := range map[string]struct {
		seat   uuid.UUID
		handle string
		want   string
	}{
		"by its handle":                      {of("Nimbus", "swe"), "swe", "swe"},
		"by its id alone":                    {of("Nimbus", "ann"), "", "ann"},
		"of a company with another name now": {of("Acme", "ben"), "ben", ""},
		"one that never had an email":        {of("Nimbus", "zoe"), "zoe", ""},
		"one nobody can name":                {of("Acme", "ann"), "", ""},
	} {
		if got := strings.Join(retiredHandles(known, "Nimbus", seats, c.seat, c.handle), " "); got != c.want {
			t.Errorf("%s: the emails of %q, want %q", name, got, cmp.Or(c.want, "nobody"))
		}
	}
}

// THE ALARM ABOUT THE ROOM JUDGES EACH PART BY ITSELF: outsiders whose emails find no more room soon are
// told of while the whole has a lot left.
//
// Mutation: hold a part to the room of all.
func TestTheAlarmAboutTheRoomJudgesEachPartByItself(t *testing.T) {
	t.Parallel()
	var r statelog.Reading
	emailSpaceTaken{Space: emaildomain.Space{Used: map[book.Share]int64{book.ShareAll: 62, book.ShareOutsiders: 61}}, may: 100}.into(&r)
	want := []statelog.EmailSpace{{Whose: "everybody", Bytes: 62, MaxBytes: 100}, {Whose: "outsiders", Bytes: 61, MaxBytes: 75},
		{Whose: "writers no agent has answered yet", MaxBytes: 50}}
	if !slices.Equal(r.EmailSpace, want) {
		t.Errorf("of a room of 100 the alarm reads %+v, want %+v", r.EmailSpace, want)
	}
	if !slices.ContainsFunc(statelog.Evaluate(r), func(a statelog.Alarm) bool { return a.Kind == statelog.KindEmailSpaceNearLimit }) {
		t.Errorf("with more than four fifths of the outsiders' part taken there is no alarm: %+v", r.EmailSpace)
	}
}

// THE ALARM ABOUT THE ROOM SPEAKS OF NOW, AND ONE SERVER RAISES IT. Where the company has turned
// email off nobody waits for room. A count that fails says nothing of how much is used. And a server
// that has given the collector's duty away keeps no numbers that another one counts by now.
//
// Mutation: leave Config.EmailOn out of Engine.sampleEmailSpace, take what a failed count answers,
// or keep the reading in collectorDuty.settle.
func TestTheAlarmAboutTheRoomSpeaksOfNow(t *testing.T) {
	t.Parallel()
	config.RunEmailInTests()
	company := parseCompany(t, emailSettingsDoc(9))
	company.Email.Enabled = true
	e := newSandboxNodeWith(t, company, func(*Options) {})
	takenEmail(t, emailBook(t, e), emailToSWE(t, 1), email.StateAccepted)
	duty := &collectorDuty{}
	e.sampleEmailSpace(t.Context(), duty)
	counted := duty.email
	says := func(want emailSpaceTaken) bool { return reflect.DeepEqual(duty.email, want) }
	if counted.Used[book.ShareAll] == 0 || counted.may == 0 {
		t.Fatalf("the premise: with an email the count says %+v", counted)
	}
	ended, end := context.WithCancel(t.Context())
	end()
	if e.sampleEmailSpace(ended, duty); !says(counted) {
		t.Errorf("a count that failed says %+v, want what was counted last, %+v", duty.email, counted)
	}
	duty.email = counted
	if duty.settle(false, errors.New("the store is away")); !says(counted) {
		t.Errorf("a server that may still have the duty says %+v, want %+v", duty.email, counted)
	}
	if duty.settle(false, nil); !says(emailSpaceTaken{}) {
		t.Errorf("a server that has given the duty away still says %+v", duty.email)
	}
	duty.email = counted
	off := parseCompany(t, emailSettingsDoc(9))
	if status, stages, err := e.Apply(t.Context(), off, time.Now()); err != nil || status != configplane.StatusOK {
		t.Fatalf("turn email off: %s, %v, %v", status, stages, err)
	}
	if e.sampleEmailSpace(t.Context(), duty); !says(emailSpaceTaken{}) {
		t.Errorf("a company without email is said to need the room %+v", duty.email)
	}
}
