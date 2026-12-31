package schedule

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
)

// followUpBook is the executor log's follow-ups as the tick reads and records
// them: due by next fire, a page at a time, and a fire's record weighed as
// the domain weighs it (executordomain's FollowUpFired), so a case sees the
// row move as it does on every node.
type followUpBook struct {
	mu      sync.Mutex
	rows    []executordomain.FollowUp
	page    int
	fails   int
	records int
}

func (b *followUpBook) put(f executordomain.FollowUp) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rows = append(b.rows, f)
}

func (b *followUpBook) pending() []executordomain.FollowUp {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.rows)
}

func (b *followUpBook) DueFollowUps(_ context.Context, at time.Time,
	after executordomain.FollowUpCursor) ([]executordomain.FollowUp, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	due := slices.DeleteFunc(slices.Clone(b.rows), func(f executordomain.FollowUp) bool {
		return f.Next.After(at) //fixedwait:stated the book's own instants, no clock read
	})
	slices.SortFunc(due, func(x, y executordomain.FollowUp) int {
		return cmpCursor(x.Cursor(), y.Cursor())
	})
	due = slices.DeleteFunc(due, func(f executordomain.FollowUp) bool { return cmpCursor(f.Cursor(), after) <= 0 })
	if b.page > 0 && len(due) > b.page {
		due = due[:b.page]
	}
	return due, nil
}

// cmpCursor orders two cursors as the due read pages them.
func cmpCursor(x, y executordomain.FollowUpCursor) int {
	if c := x.Next.Compare(y.Next); c != 0 { //fixedwait:stated the book's own instants, no clock read
		return c
	}
	if c := strings.Compare(x.Handle, y.Handle); c != 0 {
		return c
	}
	return strings.Compare(x.ID.String(), y.ID.String())
}

func (b *followUpBook) FollowUpFired(_ context.Context, f executordomain.FollowUp, fire time.Time,
	_ string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fails > 0 {
		b.fails--
		return errors.New("the executor log did not answer")
	}
	b.records++
	for i, row := range b.rows {
		if row.ID != f.ID {
			continue
		}
		//fixedwait:stated the book's own instants, no clock read
		if fire.Before(row.Next) || !fire.After(row.LastFire) {
			return nil
		}
		next := executordomain.NextFollowUpFire(row, fire)
		if next.IsZero() {
			b.rows = slices.Delete(b.rows, i, i+1)
			return nil
		}
		b.rows[i].Next, b.rows[i].LastFire = next, fire
		return nil
	}
	return nil
}

// followUpOf is a one-shot of handle's due at at, scheduled from conversation by
// a turn on a task.
func followUpOf(handle string, at time.Time, conversation string) executordomain.FollowUp {
	return executordomain.FollowUp{ID: uuid.New(), Handle: handle, Turn: "0192f3c4-1d2e-7a8b-9c0d-1e2f3a4b5c6d",
		ConversationKey: conversation, Task: "Check whether the deploy finished.", At: at,
		WorkingFor: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada", Grants: &[]iam.Grant{iam.GrantWorklet}},
		WorkItem:   &types.WorkItem{Backend: types.WorkWorklet, ID: "t-1", Key: "ENG-1", Project: "ENG"},
		Asked:      types.Asked{Order: "ada, one of the company's people: Yes, look at it.", Proposed: "Shall I look at it at nine?"},
		ByKind:     "agent", By: handle, ScheduledAt: at.Add(-time.Hour), Next: at}
}

// dailyOf is a recurrence of handle's at 09:00 UTC every day, due first at
// next, until until.
func dailyOf(handle string, next, until time.Time) executordomain.FollowUp {
	f := followUpOf(handle, time.Time{}, "")
	f.Cron, f.Until, f.Next = "0 9 * * *", until, next
	return f
}

// seatOnlyOrg is roleOrg's qa seat declaring no schedule, so every fire a
// case counts is a follow-up's.
func seatOnlyOrg() *org.Organization {
	o := roleOrg()
	o.Roles[0].Schedules = nil
	return o
}

// withBook builds a harness firing book's follow-ups.
func withBook(book *followUpBook) func(*Options) {
	return func(o *Options) { o.FollowUps = book }
}

// A ONE-SHOT FOLLOW-UP FIRES ONCE, INTO ITS SEAT'S INBOX: claimed under scope
// followup with the `once` label, stamped with its own partition and the
// conversation its scheduling turn was on, carrying its task, whom that turn
// worked for, who had asked for what, and the work item it was on, and then done,
// so no later tick sends it again.
// Mutation: skip the record of the fire, and the next tick sends it again; leave
// the work item off the wake, and the turn it starts is charged to nothing; or the
// order, and the check of an email that the turn writes knows of none.
func TestAOneShotFollowUpFiresOnceIntoItsSeatsInbox(t *testing.T) {
	t.Parallel()
	book := &followUpBook{}
	f := followUpOf("qa", tickAt(9, 0, 0), "chat:C1/1700000000.000100")
	f.Emails = executorkeep.EmailOfMany
	book.put(f)
	h := build(t, seatOnlyOrg(), withBook(book))
	if got := h.tick(tickAt(8, 59, 30)); got != 0 {
		t.Fatalf("a follow-up fired %d times before its instant", got)
	}
	if got := h.tick(tickAt(9, 0, 10)); got != 1 {
		t.Fatalf("Tick = %d at the follow-up's instant, want 1", got)
	}
	tasks := h.q.inboxTasks()
	if len(tasks) != 1 || tasks[0].topic != seatInbox("qa") {
		t.Fatalf("inbox tasks = %v, want one in qa's inbox", h.q.inboxTopics())
	}
	wake, _ := events.DataAs[*types.TaskAssigned](tasks[0].ev)
	if fu := wake.FollowUp; fu == nil || fu.ID != f.ID.String() || fu.Seat != "qa" || fu.Turn != f.Turn ||
		fu.Task != f.Task || fu.WorkingFor == nil || fu.WorkingFor.Seat != "ada" ||
		fu.WorkItem == nil || *fu.WorkItem != *f.WorkItem || fu.Asked != f.Asked ||
		wake.Schedule != "" || wake.Description != "" || !wake.ScheduledAt.Equal(f.At) {
		t.Errorf("the wake carries %+v (follow-up %+v)", wake, wake.FollowUp)
	}
	// ITS TASK CAN REPEAT AN EMAIL: the event says so to whoever reads it, and the fire to the turn that it wakes.
	if ev := tasks[0].ev; ev.Emails != f.Emails || wake.FollowUp == nil || wake.FollowUp.Emails != f.Emails {
		t.Errorf("the wake says that it holds %q of the seat's emails, and its fire %+v; want %q of both",
			ev.Emails, wake.FollowUp, f.Emails)
	}
	if got := notify.KeyOf(tasks[0].ev); got != notify.FollowUpPartition(f.ID.String()) {
		t.Errorf("the wake's partition is %q, want the follow-up's own", got)
	}
	if got := notify.ConversationIdentityOf(tasks[0].ev); got != f.ConversationKey {
		t.Errorf("the wake continues %q, want its scheduling turn's %q", got, f.ConversationKey)
	}
	rows := h.ledger.rows(t)
	if len(rows) != 1 || rows[0].Scope != types.ScheduleScopeFollowUp || rows[0].ScopeID != f.ID.String() ||
		rows[0].FireLabel != executordomain.FollowUpOnceLabel || rows[0].TargetHandle != "qa" {
		t.Fatalf("ledger rows = %+v, want the follow-up's one fire", rows)
	}
	if left := book.pending(); len(left) != 0 {
		t.Fatalf("a fired one-shot is still pending: %+v", left)
	}
	if got := h.tick(tickAt(9, 1, 10)); got != 0 || len(h.q.inboxTasks()) != 1 {
		t.Errorf("a later tick sent the one-shot again")
	}
}

// A FOLLOW-UP OF NO CONVERSATION KEYS ONE OF ITS OWN, which nobody can reply
// into. Mutation: stamp the empty conversation, and the fire's turn is an
// event's own fallback, continuing nothing.
func TestAFollowUpOfNoConversationKeysOneOfItsOwn(t *testing.T) {
	t.Parallel()
	book := &followUpBook{}
	f := followUpOf("qa", tickAt(9, 0, 0), "")
	book.put(f)
	h := build(t, seatOnlyOrg(), withBook(book))
	h.tick(tickAt(9, 0, 10))
	tasks := h.q.inboxTasks()
	if len(tasks) != 1 {
		t.Fatalf("%d wakes sent, want 1", len(tasks))
	}
	want := notify.FollowUpConversation("qa", f.ID.String(), "")
	if got := notify.ConversationIdentityOf(tasks[0].ev); got != want || notify.Derived(got) {
		t.Errorf("the wake continues %q, want its own %q", got, want)
	}
}

// EVERY SEND OF ONE FIRE CARRIES ONE EVENT ID: a duty whose record did not
// land leaves the row due, and the next duty to read it finds the claim held,
// sends it again under the same id and records it, so the completion ledger
// runs one turn. Mutation: give the wake a fresh id, and the two sends are
// two turns; record before the send is confirmed, and a lost send ends it.
func TestEverySendOfAFollowUpsFireCarriesOneEventID(t *testing.T) {
	t.Parallel()
	book := &followUpBook{fails: 1}
	f := followUpOf("qa", tickAt(9, 0, 0), "chat:C1")
	book.put(f)
	a := build(t, seatOnlyOrg(), withBook(book))
	if got := a.tick(tickAt(9, 0, 10)); got != 1 {
		t.Fatalf("the first duty sent %d, want 1", got)
	}
	if len(book.pending()) != 1 {
		t.Fatal("the row moved though its record failed")
	}
	b := build(t, seatOnlyOrg(), withBook(book), func(o *Options) { o.Ledger = a.ledger; o.Publisher = a.q })
	if got := b.tick(tickAt(9, 0, 20)); got != 1 {
		t.Fatalf("the second duty sent %d, want the held fire again", got)
	}
	assertOneFire(t, a.q, f)
	if left := book.pending(); len(left) != 0 {
		t.Errorf("the second duty did not record the fire: %+v", left)
	}
}

// EACH TICK OF A RECURRENCE IS ITS OWN UNIT OF WORK to the completion
// ledger: its event id derives from the fire's label as well as the
// follow-up, so the next day's tick is never dropped as the first one worked
// again. Mutation: leave the label out of [FollowUpEventID], and both ticks
// carry one id.
func TestEachTickOfARecurrenceCarriesAnEventIDOfItsOwn(t *testing.T) {
	t.Parallel()
	book := &followUpBook{}
	book.put(dailyOf("qa", tickAt(9, 0, 0), tickAt(9, 0, 0).Add(10*24*time.Hour)))
	h := build(t, seatOnlyOrg(), withBook(book))
	if got := h.tick(tickAt(9, 0, 10)); got != 1 {
		t.Fatalf("the first day's tick sent %d, want 1", got)
	}
	if got := h.tick(tickAt(9, 0, 10).Add(24 * time.Hour)); got != 1 {
		t.Fatalf("the next day's tick sent %d, want 1", got)
	}
	tasks := h.q.inboxTasks()
	if len(tasks) != 2 {
		t.Fatalf("%d wakes went out, want one per tick", len(tasks))
	}
	if tasks[0].ev.ID == tasks[1].ev.ID {
		t.Errorf("both ticks went out as event %s, which the ledger runs once", tasks[0].ev.ID)
	}
}

// assertOneFire holds every wake q carries to f's one fire: at least one,
// each under the event id its key derives, so the completion ledger runs
// one turn for all of them.
func assertOneFire(t *testing.T, q *fakeQueue, f executordomain.FollowUp) {
	t.Helper()
	tasks := q.inboxTasks()
	if len(tasks) == 0 {
		t.Fatal("the follow-up was never sent")
	}
	want := FollowUpEventID(followUpKey(f, executordomain.FollowUpOnceLabel))
	for _, task := range tasks {
		if task.ev.ID != want {
			t.Errorf("a wake went out as event %s, want the fire's %s", task.ev.ID, want)
		}
	}
}

// A FIRE AFTER A RESTART READS THE RECORD, NOT MEMORY: a recurrence's fire
// moves its row to the next tick, so a fresh scheduler over a ledger that
// forgot every claim does not send it again; the next tick does fire.
// Mutation: carry the next fire in the scheduler instead of the record.
func TestAFollowUpAfterARestartReadsItsRecord(t *testing.T) {
	t.Parallel()
	book := &followUpBook{}
	f := dailyOf("qa", tickAt(9, 0, 0), tickAt(9, 0, 0).Add(10*24*time.Hour))
	book.put(f)
	h := build(t, seatOnlyOrg(), withBook(book))
	if got := h.tick(tickAt(9, 0, 10)); got != 1 {
		t.Fatalf("Tick = %d, want the recurrence's fire", got)
	}
	fresh := build(t, seatOnlyOrg(), withBook(book))
	if got := fresh.tick(tickAt(9, 0, 40)); got != 0 {
		t.Fatalf("a restarted scheduler over a fresh ledger sent %d, want none", got)
	}
	if got := fresh.tick(tickAt(9, 0, 10).Add(24 * time.Hour)); got != 1 {
		t.Fatalf("the next day's tick sent %d, want 1", got)
	}
}

// A RECURRENCE MISSED FOR DAYS FIRES ITS LATEST TICK ONCE, under that tick's
// label, and moves on to the next: a seat back from a week down is not handed
// the week. Mutation: fire the row's next fire, and the oldest tick fires,
// and the next tick fires the day after it.
func TestARecurrenceMissedForDaysFiresItsLatestTickOnce(t *testing.T) {
	t.Parallel()
	book := &followUpBook{}
	today := tickAt(9, 0, 0)
	book.put(dailyOf("qa", today.Add(-3*24*time.Hour), today.Add(10*24*time.Hour)))
	h := build(t, seatOnlyOrg(), withBook(book))
	if got := h.tick(tickAt(10, 0, 0)); got != 1 {
		t.Fatalf("Tick = %d, want one fire for the days missed", got)
	}
	rows := h.ledger.rows(t)
	if len(rows) != 1 || rows[0].FireLabel != FireLabel(today) {
		t.Fatalf("ledger rows = %+v, want today's tick", rows)
	}
	if left := book.pending(); len(left) != 1 || !left[0].Next.Equal(today.Add(24*time.Hour)) {
		t.Fatalf("the recurrence moved to %+v, want tomorrow's tick", left)
	}
	if got := h.tick(tickAt(10, 0, 10)); got != 0 {
		t.Errorf("a second tick sent %d, want none", got)
	}
}

// A RECURRENCE FIRES ONCE A NIGHT where its clock reads the minute twice: at the first,
// from which it moves to the next day. Mutation: let the evaluator report both minutes,
// and it fires an hour later again.
func TestARecurrenceFiresOnceInARepeatedHour(t *testing.T) {
	t.Parallel()
	night := time.Date(2026, time.October, 25, 0, 30, 0, 0, time.UTC) // 02:30, and again an hour later
	f := followUpOf("qa", time.Time{}, "")
	f.Cron, f.Timezone, f.Until, f.Next = "30 2 * * *", "Europe/Berlin", night.Add(10*24*time.Hour), night
	book := &followUpBook{}
	book.put(f)
	h := build(t, seatOnlyOrg(), withBook(book))
	if got := h.tick(night.Add(10 * time.Second)); got != 1 {
		t.Fatalf("Tick = %d at the first of the two minutes, want 1", got)
	}
	if left := book.pending(); len(left) != 1 || !left[0].Next.Equal(night.Add(25*time.Hour)) {
		t.Fatalf("the recurrence moved to %+v, want the next night's", left)
	}
	if got := h.tick(night.Add(time.Hour + 10*time.Second)); got != 0 {
		t.Errorf("Tick = %d at the second, want none", got)
	}
}

// A FOLLOW-UP ON A PAUSED SEAT OR A HELD COMPANY STAYS DUE AND FIRES ONCE
// AFTER: read again each tick without spending a claim, and sent once the
// pause or the hold lifts. Mutation: record it as a schedule's fire is, and
// the one-shot is gone; claim it while waiting, and the claims grow.
func TestAFollowUpOnAPausedSeatOrAHeldCompanyStaysDueAndFiresOnceAfter(t *testing.T) {
	t.Parallel()
	for name, apply := range map[string]func(*Options, *atomic.Bool){
		"paused": func(o *Options, on *atomic.Bool) {
			o.Paused = func(uuid.UUID) (bool, error) { return on.Load(), nil }
		},
		"held": func(o *Options, on *atomic.Bool) {
			o.Held = func() (bool, error) { return on.Load(), nil }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			book := &followUpBook{}
			f := followUpOf("qa", tickAt(9, 0, 0), "chat:C1")
			book.put(f)
			var on atomic.Bool
			on.Store(true)
			h := build(t, seatOnlyOrg(), withBook(book), func(o *Options) { apply(o, &on) })
			for _, at := range []time.Time{tickAt(9, 0, 10), tickAt(9, 1, 10), tickAt(9, 2, 10)} {
				if got := h.tick(at); got != 0 || len(h.q.inboxTasks()) != 0 {
					t.Fatalf("Tick = %d at %s with %d wakes, want none while it waits", got, at,
						len(h.q.inboxTasks()))
				}
			}
			if claims := h.ledger.count(); claims != 0 || len(book.pending()) != 1 {
				t.Fatalf("%d claims spent and %d pending while it waited, want none and it due", claims,
					len(book.pending()))
			}
			on.Store(false)
			if got := h.tick(tickAt(9, 3, 10)); got != 1 {
				t.Fatalf("Tick = %d once it lifted, want the fire", got)
			}
			if got := h.tick(tickAt(9, 4, 10)); got != 0 || len(book.pending()) != 0 {
				t.Errorf("a later tick sent %d with %d pending, want it done", got, len(book.pending()))
			}
			assertOneFire(t, h.q, f)
			if got := len(h.q.inboxTasks()); got != 1 {
				t.Errorf("%d wakes went out, want 1", got)
			}
		})
	}
}

// A RECURRENCE DUE DURING A PAUSE FIRES ONLY ITS LATEST TICK AFTER: days of
// ticks pass unclaimed, and the resume sends one fire, the latest's. Mutation:
// fire the row's next fire, and the oldest tick goes out.
func TestARecurrenceDueDuringAPauseFiresOnlyItsLatestTickAfter(t *testing.T) {
	t.Parallel()
	book := &followUpBook{}
	first := tickAt(9, 0, 0)
	book.put(dailyOf("qa", first, first.Add(10*24*time.Hour)))
	var paused atomic.Bool
	paused.Store(true)
	h := build(t, seatOnlyOrg(), withBook(book), func(o *Options) {
		o.Paused = func(uuid.UUID) (bool, error) { return paused.Load(), nil }
	})
	for day := range 3 {
		if got := h.tick(tickAt(10, 0, 0).Add(time.Duration(day) * 24 * time.Hour)); got != 0 {
			t.Fatalf("day %d sent %d while paused", day, got)
		}
	}
	paused.Store(false)
	latest := first.Add(2 * 24 * time.Hour)
	if got := h.tick(latest.Add(2 * time.Hour)); got != 1 {
		t.Fatalf("Tick = %d after the pause, want one fire", got)
	}
	rows := h.ledger.rows(t)
	if len(rows) != 1 || rows[0].FireLabel != FireLabel(latest) {
		t.Fatalf("ledger rows = %+v, want the latest tick's alone", rows)
	}
	if left := book.pending(); len(left) != 1 || !left[0].Next.Equal(latest.Add(24*time.Hour)) {
		t.Errorf("the recurrence moved to %+v, want the tick after the latest", left)
	}
}

// A PUBLISH THAT FAILED LEAVES THE FIRE DUE, and the next tick sends it once,
// under its event id. Mutation: record the fire on a failed publish, and the
// one-shot is gone with nothing sent.
func TestAFollowUpWhosePublishFailedIsSentOnceOnTheNextTick(t *testing.T) {
	t.Parallel()
	book := &followUpBook{}
	f := followUpOf("qa", tickAt(9, 0, 0), "chat:C1")
	book.put(f)
	h := build(t, seatOnlyOrg(), withBook(book))
	h.q.mu.Lock()
	h.q.refuse[seatInbox("qa")] = errors.New("the broker did not acknowledge")
	h.q.mu.Unlock()
	if got := h.tick(tickAt(9, 0, 10)); got != 0 || len(book.pending()) != 1 {
		t.Fatalf("Tick = %d on a failed publish with %d pending, want none sent and it due", got,
			len(book.pending()))
	}
	h.q.mu.Lock()
	delete(h.q.refuse, seatInbox("qa"))
	h.q.mu.Unlock()
	if got := h.tick(tickAt(9, 1, 10)); got != 1 || len(book.pending()) != 0 {
		t.Fatalf("Tick = %d after the broker answered with %d pending, want it sent and done", got,
			len(book.pending()))
	}
	assertOneFire(t, h.q, f)
	if got := len(h.q.inboxTasks()); got != 1 {
		t.Errorf("%d wakes went out, want 1", got)
	}
}

// A NODE LOST BETWEEN ITS CLAIM AND ITS PUBLISH leaves the claim held and no
// fire recorded, and the next duty sends it once. Mutation: take a held claim
// as sent elsewhere, and the one-shot is recorded with nothing sent.
func TestAFollowUpClaimedByALostNodeIsSentOnce(t *testing.T) {
	t.Parallel()
	book := &followUpBook{}
	f := followUpOf("qa", tickAt(9, 0, 0), "chat:C1")
	book.put(f)
	h := build(t, seatOnlyOrg(), withBook(book))
	key := followUpKey(f, executordomain.FollowUpOnceLabel)
	if claimed, err := h.ledger.Claim(t.Context(), Run{FireKey: key, ScheduledAt: f.Next,
		FiredAt: fleettime.StoredStarted(tickAt(9, 0, 5)), Outcome: OutcomeFired}); err != nil || !claimed {
		t.Fatalf("the lost node's claim: %v, %v", claimed, err)
	}
	if got := h.tick(tickAt(9, 0, 10)); got != 1 || len(book.pending()) != 0 {
		t.Fatalf("Tick = %d over the lost node's claim with %d pending, want it sent and done", got,
			len(book.pending()))
	}
	assertOneFire(t, h.q, f)
	if got := len(h.q.inboxTasks()); got != 1 {
		t.Errorf("%d wakes went out, want 1", got)
	}
}

// A FOLLOW-UP THAT NAMES NOBODY IT WORKS FOR IS NEVER SENT, nor one naming a
// seat without the grants its scheduling turn held: neither is claimed, and
// it stays for a person to cancel. Mutation: drop the check, and it fires.
func TestAFollowUpThatNamesNobodyItWorksForIsNeverSent(t *testing.T) {
	t.Parallel()
	for name, w := range map[string]*types.WorkingFor{
		"nobody named":          nil,
		"a seat without grants": {Kind: types.WorkingForSeat, Seat: "ada"},
	} {
		book := &followUpBook{}
		f := followUpOf("qa", tickAt(9, 0, 0), "chat:C1")
		f.WorkingFor = w
		book.put(f)
		h := build(t, seatOnlyOrg(), withBook(book))
		if got := h.tick(tickAt(9, 0, 10)); got != 0 || len(h.q.inboxTasks()) != 0 || h.ledger.count() != 0 {
			t.Errorf("%s: Tick = %d with %d wakes and %d claims, want none", name, got,
				len(h.q.inboxTasks()), h.ledger.count())
		}
	}
}

// A FOLLOW-UP WHOSE SEAT'S MAILBOX IS NOT CONFIRMED STAYS DUE, unclaimed, and
// a later tick sends it; a page of such fires never hides the next page's.
// Mutation: record the deferred fire, and it is never sent; stop at the first
// page, and the other seat's follow-up waits behind it.
func TestAFollowUpWhoseMailboxIsNotConfirmedStaysDue(t *testing.T) {
	t.Parallel()
	company := &org.Organization{Name: "Acme", Roles: []*org.Role{
		{Name: "QA Engineer", DeclaredHandle: "qa"}, {Name: "Writer", DeclaredHandle: "writer"},
	}}
	book := &followUpBook{page: 2}
	for range 3 {
		book.put(followUpOf("qa", tickAt(9, 0, 0), "chat:C1"))
	}
	book.put(followUpOf("writer", tickAt(9, 0, 0), "chat:C2"))
	boxes := refuseMailboxes("qa")
	h := build(t, company, withBook(book), func(o *Options) { o.Mailboxes = boxes })
	if got := h.tick(tickAt(9, 0, 10)); got != 1 {
		t.Fatalf("Tick = %d, want the writer's one fire past qa's page", got)
	}
	if got := h.ledger.count(); got != 1 {
		t.Fatalf("%d claims spent, want the writer's alone", got)
	}
	boxes.admit()
	if got := h.tick(tickAt(9, 0, 20)); got != 3 {
		t.Fatalf("Tick = %d once qa's mailbox is confirmed, want its 3", got)
	}
}

// A CLAIM THE LEDGER COULD NOT ANSWER LEAVES THE FOLLOW-UP DUE: nothing was
// sent, so nothing is recorded, and a later tick sends it. Mutation: record
// the fire on an unknown claim, and it is lost.
func TestAnUnknownClaimLeavesTheFollowUpDue(t *testing.T) {
	t.Parallel()
	book := &followUpBook{}
	book.put(followUpOf("qa", tickAt(9, 0, 0), "chat:C1"))
	h := build(t, seatOnlyOrg(), withBook(book))
	h.ledger.mu.Lock()
	h.ledger.err = errors.New("the fleet did not answer")
	h.ledger.mu.Unlock()
	if got := h.tick(tickAt(9, 0, 10)); got != 0 || len(book.pending()) != 1 {
		t.Fatalf("Tick = %d on an unknown claim, with %d pending; want none sent and it due",
			got, len(book.pending()))
	}
	h.ledger.mu.Lock()
	h.ledger.err = nil
	h.ledger.mu.Unlock()
	if got := h.tick(tickAt(9, 0, 20)); got != 1 {
		t.Fatalf("Tick = %d once the ledger answers, want 1", got)
	}
}
