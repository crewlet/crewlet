package executordomain_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// seatCall is a write as the seat handle makes one from its own turn.
func seatCall(handle string) executordomain.Call {
	return executordomain.Call{By: iam.Actor{Name: handle, Kind: iam.ActorAgent},
		OpID: statelog.NewOpID(time.Now(), "seat")}
}

// oneShot is a follow-up of handle's due an hour past the writers' clock.
func oneShot(handle string) executordomain.NewFollowUp {
	return executordomain.NewFollowUp{ID: uuid.New(), Handle: handle, Turn: newTurnID(),
		ConversationKey: "chat:a", Task: "Check whether the deploy finished.", At: writerClock.Add(time.Hour),
		WorkingFor: &types.WorkingFor{Kind: types.WorkingForNobody}}
}

// daily is a recurrence of handle's every day at 09:00 UTC.
func daily(handle string) executordomain.NewFollowUp {
	return executordomain.NewFollowUp{ID: uuid.New(), Handle: handle, Turn: newTurnID(),
		Task: "Read the overnight alerts.", Cron: "0 9 * * *", WorkingFor: &types.WorkingFor{Kind: types.WorkingForNobody}}
}

// scheduled sets n as its own seat and fails the test unless it was read back.
func (n *writeNode) scheduled(f executordomain.NewFollowUp) executordomain.FollowUp {
	n.t.Helper()
	res, err := n.writer.SetFollowUp(n.t.Context(), seatCall(f.Handle), f)
	if err != nil || !res.Recorded {
		n.t.Fatalf("schedule %s's follow-up: (%+v, %v)", f.Handle, res, err)
	}
	return res.FollowUp
}

// followUps is handle's pending follow-ups as this node's reader answers them.
func (n *writeNode) followUps(handle string) []executordomain.FollowUp {
	n.t.Helper()
	out, err := n.reader().FollowUps(n.t.Context(), handle, statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		n.t.Fatalf("read %s's follow-ups: %v", handle, err)
	}
	return out
}

// fired records the engine's fire of f at fire, under label.
func (n *writeNode) fired(f executordomain.FollowUp, fire time.Time, label string) {
	n.t.Helper()
	if _, err := n.writer.FollowUpFired(n.t.Context(), engineCall(), f.Handle, f.ID, fire, label); err != nil {
		n.t.Fatalf("record %s's follow-up %s fired: %v", f.Handle, f.ID, err)
	}
}

// THE BOUNDS ARE THE ONES THEIR REASONS NAME: the horizon is the worklet's
// longest deferral and the recurrence floor a scheduled fire's wall-clock cap
// (ADR-0212). Mutation: change either constant and its source stays put.
func TestTheFollowUpBoundsAreTheOnesTheirReasonsName(t *testing.T) {
	t.Parallel()
	if executordomain.MaxFollowUpHorizon != worklet.MaxDeferral {
		t.Errorf("the follow-up horizon is %s and the worklet's longest deferral %s",
			executordomain.MaxFollowUpHorizon, worklet.MaxDeferral)
	}
	if executordomain.MinFollowUpInterval != org.DefaultScheduleTimeout {
		t.Errorf("the recurrence floor is %s and a scheduled fire's cap %s",
			executordomain.MinFollowUpInterval, org.DefaultScheduleTimeout)
	}
}

// A SEAT'S PENDING FOLLOW-UPS STAY AT THE CAP ACROSS NODES: the count is
// decided inside the seat's snapshot, so a set decided on a node that had not
// applied the seat's last ones loses its arbitration, decides again and is
// refused. Mutation: count the seat's rows before the publish rather than in
// the decide, and node B's set lands an eleventh.
func TestASeatsPendingFollowUpsStayAtTheCapAcrossNodes(t *testing.T) {
	t.Parallel()
	log := openExecutorLog(t)
	a, b := newWriteNode(t, log, "node-a"), newWriteNode(t, log, "node-b")
	for range executordomain.MaxPendingFollowUps {
		a.scheduled(oneShot("ana"))
	}
	// B HAS APPLIED NONE of them when it decides.
	_, err := b.writer.SetFollowUp(t.Context(), seatCall("ana"), oneShot("ana"))
	if !errors.Is(err, executordomain.ErrFollowUpCap) {
		t.Fatalf("an eleventh follow-up decided on a node behind the seat = %v; want %v", err,
			executordomain.ErrFollowUpCap)
	}
	if got := b.followUps("ana"); len(got) != executordomain.MaxPendingFollowUps {
		t.Errorf("ana holds %d pending follow-ups; want %d", len(got), executordomain.MaxPendingFollowUps)
	}
	if _, err := a.writer.SetFollowUp(t.Context(), seatCall("bob"), oneShot("bob")); err != nil {
		t.Errorf("another seat's follow-up is held to ana's cap: %v", err)
	}
}

// EVERY REFUSAL OF A FOLLOW-UP IS SAID AT ONCE (ADR-0059): a set with several
// faults names each, so the seat fixes them in one try, and writes nothing.
// Mutation: return at the first fault.
func TestEveryRefusalOfAFollowUpIsSaidAtOnce(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	for name, tc := range map[string]struct {
		follow executordomain.NewFollowUp
		says   []string
	}{
		"a blank task, a past instant and an until": {
			follow: executordomain.NewFollowUp{ID: uuid.New(), Handle: "ana", Turn: newTurnID(), Task: "  ",
				At: writerClock.Add(-time.Minute), Until: writerClock.Add(time.Hour)},
			says: []string{"task is blank", "not in the future", "until ends a recurrence"},
		},
		"neither an instant nor a cron": {
			follow: executordomain.NewFollowUp{ID: uuid.New(), Handle: "ana", Turn: newTurnID(), Task: "x"},
			says:   []string{"names neither"},
		},
		"both an instant and a cron, and a long task": {
			follow: executordomain.NewFollowUp{ID: uuid.New(), Handle: "ana", Turn: newTurnID(),
				Task: strings.Repeat("x", executordomain.FollowUpTaskMaxBytes+1), At: writerClock.Add(time.Hour),
				Cron: "0 9 * * *"},
			says: []string{"names both", "the most is 4096"},
		},
		"a cron and a zone that do not parse, and an until past the horizon": {
			follow: executordomain.NewFollowUp{ID: uuid.New(), Handle: "ana", Turn: newTurnID(), Task: "x",
				Cron: "0 25 * * *", Timezone: "Mars/Olympus", Until: writerClock.Add(91 * 24 * time.Hour)},
			says: []string{"cron:", "timezone:", "more than 90 days out"},
		},
		"no id, a turn that is no run id and a requester of no kind": {
			follow: executordomain.NewFollowUp{Handle: "ana", Turn: "turn-1", Task: "x",
				At: writerClock.Add(time.Hour), WorkingFor: &types.WorkingFor{Kind: "boss"}},
			says: []string{"names its id", "canonical spelling", "working_for kind"},
		},
		"a work item with no id": {
			follow: executordomain.NewFollowUp{ID: uuid.New(), Handle: "ana", Turn: newTurnID(), Task: "x",
				At: writerClock.Add(time.Hour), WorkingFor: &types.WorkingFor{Kind: types.WorkingForNobody},
				WorkItem: &types.WorkItem{Backend: types.WorkWorklet, Key: "ENG-1"}},
			says: []string{"work item names its backend and its id"},
		},
		"a work item of no backend": {
			follow: executordomain.NewFollowUp{ID: uuid.New(), Handle: "ana", Turn: newTurnID(), Task: "x",
				At: writerClock.Add(time.Hour), WorkingFor: &types.WorkingFor{Kind: types.WorkingForNobody},
				WorkItem: &types.WorkItem{ID: "t-1", Key: "ENG-1"}},
			says: []string{"work item names its backend and its id"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := n.writer.SetFollowUp(t.Context(), seatCall("ana"), tc.follow)
			if !errors.Is(err, executordomain.ErrInvalid) {
				t.Fatalf("set = %v; want %v", err, executordomain.ErrInvalid)
			}
			for _, says := range tc.says {
				if !strings.Contains(err.Error(), says) {
					t.Errorf("the refusal %q does not say %q", err, says)
				}
			}
		})
	}
	if got := n.followUps("ana"); len(got) != 0 {
		t.Errorf("a refused set left %d follow-ups", len(got))
	}
}

// A RECURRENCE FIRES NO CLOSER THAN A FIRE'S CAP, AND NOTHING LIES PAST THE
// HORIZON: the floor is held over every fire of the recurrence's life, so a
// cron dense on one weekday is caught wherever that day falls, and a cadence
// exactly at the floor is admitted; an instant at the horizon is admitted and
// one a minute past it is not. Mutation: check only the first two fires, or
// compare the floor with `<=`, or the horizon with `>=`.
func TestARecurrenceFiresNoCloserThanAFiresCapAndNothingLiesPastTheHorizon(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	for _, tc := range []struct {
		cron  string
		admit bool
	}{
		{"*/30 * * * *", true},
		{"0 9 * * *", true},
		{"*/10 * * * *", false},
		// Writers' clock is a Monday at 09:00: Fridays are four days on.
		{"0 9 * * 1-4,0,6", true},
		{"0,15 9 * * 5", false},
	} {
		f := daily("ana")
		f.Cron = tc.cron
		_, err := n.writer.SetFollowUp(t.Context(), seatCall("ana"), f)
		if admitted := err == nil; admitted != tc.admit {
			t.Errorf("cron %q: set = %v; admitted %v, want %v", tc.cron, err, admitted, tc.admit)
		}
	}
	at := oneShot("bob")
	at.At = writerClock.Add(executordomain.MaxFollowUpHorizon)
	if _, err := n.writer.SetFollowUp(t.Context(), seatCall("bob"), at); err != nil {
		t.Errorf("a one-shot at the horizon is refused: %v", err)
	}
	at = oneShot("bob")
	at.At = writerClock.Add(executordomain.MaxFollowUpHorizon + time.Minute)
	if _, err := n.writer.SetFollowUp(t.Context(), seatCall("bob"), at); !errors.Is(err, executordomain.ErrInvalid) {
		t.Errorf("a one-shot a minute past the horizon = %v; want %v", err, executordomain.ErrInvalid)
	}
	until := daily("bob")
	if f := n.scheduled(until); !f.Until.Equal(writerClock.Add(executordomain.MaxFollowUpHorizon)) {
		t.Errorf("a recurrence naming no until ends %s; want the horizon %s", f.Until,
			writerClock.Add(executordomain.MaxFollowUpHorizon))
	}
}

// A ONE-SHOT FIRES ONCE AND IS THEN DONE: it is due at its instant, its fire's
// record takes it off, and a repeat of that record writes nothing. Mutation:
// keep a fired one-shot pending, and it is due again.
func TestAOneShotFiresOnceAndIsThenDone(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	f := n.scheduled(oneShot("ana"))
	if !f.Next.Equal(f.At) || f.Recurring() || f.ByKind != string(iam.ActorAgent) || f.By != "ana" {
		t.Fatalf("the one-shot reads back %+v", f)
	}
	due, err := n.reader().DueFollowUps(t.Context(), f.At.Add(-time.Second), executordomain.FollowUpCursor{})
	if err != nil || len(due) != 0 {
		t.Fatalf("before its instant %d follow-ups are due (%v)", len(due), err)
	}
	due, err = n.reader().DueFollowUps(t.Context(), f.At, executordomain.FollowUpCursor{})
	if err != nil || len(due) != 1 || due[0].ID != f.ID {
		t.Fatalf("at its instant the due follow-ups are %+v (%v)", due, err)
	}
	n.fired(f, f.At, executordomain.FollowUpOnceLabel)
	if got := n.followUps("ana"); len(got) != 0 {
		t.Fatalf("a fired one-shot is still pending: %+v", got)
	}
	n.fired(f, f.At, executordomain.FollowUpOnceLabel)
	if due, err = n.reader().DueFollowUps(t.Context(), f.At.Add(time.Hour),
		executordomain.FollowUpCursor{}); err != nil || len(due) != 0 {
		t.Errorf("a one-shot fired twice is due again: %+v (%v)", due, err)
	}
}

// EVERY DUE FOLLOW-UP IS READ, A PAGE AT A TIME: a page resumes past the last
// row the one before held, ties on one instant broken by seat and id, so a
// tick that cannot send the first page's fires still reaches the rest.
// Mutation: resume a page at the cursor's instant alone, or include the row
// the cursor names.
func TestEveryDueFollowUpIsReadAPageAtATime(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	want := map[uuid.UUID]bool{}
	seats := (executordomain.MaxDueFollowUps + executordomain.MaxPendingFollowUps - 1) /
		executordomain.MaxPendingFollowUps
	for i := range seats + 1 {
		for range executordomain.MaxPendingFollowUps {
			want[n.scheduled(oneShot(fmt.Sprintf("seat-%02d", i))).ID] = true
		}
	}
	got := map[uuid.UUID]bool{}
	var after executordomain.FollowUpCursor
	for pages := 0; ; pages++ {
		page, err := n.reader().DueFollowUps(t.Context(), writerClock.Add(time.Hour), after)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		if pages > len(want) {
			t.Fatalf("the pages never end: page %d is %d rows", pages, len(page))
		}
		for _, f := range page {
			if got[f.ID] {
				t.Errorf("follow-up %s of %s was read on two pages", f.ID, f.Handle)
			}
			got[f.ID] = true
		}
		after = page[len(page)-1].Cursor()
	}
	if len(got) != len(want) {
		t.Errorf("the pages read %d of the %d due follow-ups", len(got), len(want))
	}
}

// A RECURRENCE ADVANCES: its fire moves it to the cron's next instant and
// keeps the fire's label, a repeat of that fire moves nothing, and its last
// fire before its until takes it off. Mutation: leave next_fire where it was,
// or weigh a repeat with `<=` against the row's last fire.
func TestARecurrenceAdvances(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	spec := daily("ana")
	spec.Until = writerClock.Add(50 * time.Hour)
	f := n.scheduled(spec)
	first := writerClock.Add(24 * time.Hour)
	if !f.Next.Equal(first) {
		t.Fatalf("the recurrence's first fire is %s; want %s", f.Next, first)
	}
	n.fired(f, first, "20310408T0900Z")
	n.fired(f, first, "20310408T0900Z")
	got := n.followUps("ana")
	if len(got) != 1 || !got[0].Next.Equal(first.Add(24*time.Hour)) || got[0].LastLabel != "20310408T0900Z" ||
		!got[0].LastFire.Equal(first) {
		t.Fatalf("after its first fire the recurrence reads %+v", got)
	}
	n.fired(got[0], first.Add(24*time.Hour), "20310409T0900Z")
	if got := n.followUps("ana"); len(got) != 0 {
		t.Errorf("a recurrence with no fire left before its until is still pending: %+v", got)
	}
}

// A SEAT CANCELS ITS OWN FOLLOW-UPS AND NO OTHER SEAT'S, AND A PERSON CANCELS
// ANY: a seat naming another's is refused and changes nothing; the seat itself
// and a person each take one off; one gone is not found. Mutation: let any
// agent cancel, and bob takes ana's.
func TestASeatCancelsItsOwnFollowUpsAndAPersonCancelsAny(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	mine, theirs := n.scheduled(oneShot("ana")), n.scheduled(oneShot("ana"))
	if _, err := n.writer.CancelFollowUp(t.Context(), seatCall("bob"), "ana", mine.ID); !errors.Is(err,
		executordomain.ErrNotOwnFollowUp) {
		t.Errorf("bob cancelling ana's follow-up = %v; want %v", err, executordomain.ErrNotOwnFollowUp)
	}
	if got := n.followUps("ana"); len(got) != 2 {
		t.Fatalf("a refused cancel left ana %d follow-ups", len(got))
	}
	if _, err := n.writer.CancelFollowUp(t.Context(), seatCall("ana"), "ana", mine.ID); err != nil {
		t.Errorf("ana cancelling her own follow-up: %v", err)
	}
	if _, err := n.writer.CancelFollowUp(t.Context(), personCall(), "ana", theirs.ID); err != nil {
		t.Errorf("a person cancelling ana's follow-up: %v", err)
	}
	if got := n.followUps("ana"); len(got) != 0 {
		t.Errorf("after both cancels ana holds %+v", got)
	}
	if _, err := n.writer.CancelFollowUp(t.Context(), personCall(), "ana", mine.ID); !errors.Is(err,
		executordomain.ErrNotFound) {
		t.Errorf("cancelling a follow-up already gone = %v; want %v", err, executordomain.ErrNotFound)
	}
}

// A SEAT SCHEDULES ONLY ITS OWN FOLLOW-UPS: the write is the seat's, so a
// call as another seat, a person or the engine is refused. Mutation: drop the
// actor's check.
func TestASeatSchedulesOnlyItsOwnFollowUps(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	for name, call := range map[string]executordomain.Call{
		"another seat": seatCall("bob"), "a person": personCall(), "the engine": engineCall(),
	} {
		if _, err := n.writer.SetFollowUp(t.Context(), call, oneShot("ana")); !errors.Is(err,
			executordomain.ErrNotOwnFollowUp) {
			t.Errorf("%s scheduling ana's follow-up = %v; want %v", name, err, executordomain.ErrNotOwnFollowUp)
		}
	}
}

// A REMOVED SEAT'S FOLLOW-UPS GO WITH IT: a seat holding nothing but
// follow-ups is among the seats a retirement matches, and its removal takes
// them, so none of its follow-ups is due afterwards. Mutation: leave the
// follow-ups out of the removal, or out of the seats holding rows.
func TestARemovedSeatsFollowUpsGoWithIt(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	f := n.scheduled(oneShot("ana"))
	handles, err := n.reader().Handles(t.Context(), statelog.Freshness{Level: statelog.ReadStale})
	if err != nil || len(handles) != 1 || handles[0] != "ana" {
		t.Fatalf("the seats holding rows are %v (%v); want ana, who holds a follow-up alone", handles, err)
	}
	if _, err := n.writer.DeleteSeat(t.Context(), engineCall(), "ana"); err != nil {
		t.Fatalf("remove ana: %v", err)
	}
	if due, err := n.reader().DueFollowUps(t.Context(), f.At, executordomain.FollowUpCursor{}); err != nil || len(due) != 0 {
		t.Errorf("a removed seat's follow-up is due: %+v (%v)", due, err)
	}
}

// THE REQUESTER RIDES ON THE ROW AS THE CALLER COMPOSED IT: who the scheduling
// turn worked for, and the grants it held for them, are read back whole, an
// empty set as empty, so the fire recomposes them within those grants.
// Mutation: drop working_for from the apply's insert, or its grants.
func TestTheRequesterRidesOnTheFollowUpsRow(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	for _, held := range [][]iam.Grant{{iam.GrantWorklet}, {}} {
		spec := oneShot("ana")
		spec.WorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "founder", Grants: &held}
		f := n.scheduled(spec)
		if w := f.WorkingFor; w == nil || w.Kind != types.WorkingForSeat || w.Seat != "founder" ||
			w.Grants == nil || !slices.Equal(*w.Grants, held) {
			t.Errorf("the follow-up works for %+v; want the founder's seat within %v", w, held)
		}
	}
}

// THE WORK ITEM AND THE ORDER RIDE ON THE ROW AS THE SCHEDULING TURN HAD THEM,
// read back whole where the duty reads what to fire, and none for a turn that had
// none. An order longer than any that is taken along is refused.
// Mutation: drop work_item or asked from the apply's insert, or a part of either
// from what is kept.
func TestTheWorkItemAndTheOrderRideOnTheFollowUpsRow(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	on, off := oneShot("ana"), oneShot("bo")
	on.WorkItem = &types.WorkItem{Backend: types.WorkWorklet, ID: "t-1", Key: "ENG-1", Project: "ENG"}
	on.Asked = types.Asked{Order: "jane, one of the company's people: Yes, on Monday.", Proposed: "Shall I write to Tom?"}
	for _, spec := range []executordomain.NewFollowUp{on, off} {
		f := n.scheduled(spec)
		due, err := n.reader().DueFollowUps(t.Context(), spec.At, executordomain.FollowUpCursor{})
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(due, func(f executordomain.FollowUp) bool { return f.ID == spec.ID })
		if at < 0 {
			t.Fatalf("%s's follow-up is not due", spec.Handle)
		}
		for read, got := range map[string]executordomain.FollowUp{"scheduled": f, "due": due[at]} {
			if !reflect.DeepEqual(got.WorkItem, spec.WorkItem) || got.Asked != spec.Asked {
				t.Errorf("%s's follow-up as %s is on %+v for %+v, want %+v for %+v", spec.Handle, read, got.WorkItem, got.Asked,
					spec.WorkItem, spec.Asked)
			}
		}
	}
	on.ID, on.Asked.Order = uuid.New(), strings.Repeat("x", executordomain.FollowUpAskedMaxBytes)
	if _, err := n.writer.SetFollowUp(t.Context(), seatCall("ana"), on); !errors.Is(err, executordomain.ErrInvalid) {
		t.Errorf("an order past its bound: %v", err)
	}
}

// A FOLLOW-UP ALWAYS NAMES WHOM IT WORKS FOR, and a seat requester with the
// grants its scheduling turn held for them, as a seat's pin: the writer
// refuses either left out, or a faulty pin, naming it, and writes nothing.
// Mutation: let a set name nobody it works for, a seat with no grants or a
// faulty pin, and a row is written.
func TestAFollowUpAlwaysNamesWhomItWorksFor(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	for name, tc := range map[string]struct {
		w    *types.WorkingFor
		says string
	}{
		"nobody named":          {nil, "always names whom it works for"},
		"a seat without grants": {&types.WorkingFor{Kind: types.WorkingForSeat, Seat: "founder"}, "grants"},
		"a seat with a faulty pin": {&types.WorkingFor{Kind: types.WorkingForSeat, Seat: "founder",
			Grants: &[]iam.Grant{iam.GrantAdmin}}, "expanded"},
	} {
		spec := oneShot("ana")
		spec.WorkingFor = tc.w
		_, err := n.writer.SetFollowUp(t.Context(), seatCall("ana"), spec)
		if !errors.Is(err, executordomain.ErrInvalid) || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: set = %v; want %v saying %q", name, err, executordomain.ErrInvalid, tc.says)
		}
	}
	if got := n.followUps("ana"); len(got) != 0 {
		t.Errorf("a refused follow-up was written: %+v", got)
	}
}

// A FOLLOW-UP'S TASK IS KEPT REDACTED: its model wrote it, maybe quoting a
// secret it read, and every node keeps the row for up to its horizon.
// Mutation: keep the task as given, and the token reads back whole.
func TestAFollowUpsTaskIsKeptRedacted(t *testing.T) {
	t.Parallel()
	const token = "ghp_Q7wErTy9UiOp3AsDfGh5JkLzXcVbNm1PqRsT"
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	spec := oneShot("ana")
	spec.Task = "Retry the push with " + token + " if it failed."
	if f := n.scheduled(spec); strings.Contains(f.Task, token) || !strings.Contains(f.Task, "Retry the push") {
		t.Errorf("the follow-up keeps its task as %q", f.Task)
	}
}

// A PERSON'S FOLLOW-UPS ARE THOSE WORKING FOR THEIR SEAT, every seat's, read a
// page at a time: never one working for another seat, for nobody or for a
// credential, never one twice, and a page ends where its rows run past the
// page's bound. A cursor no page handed out is refused.
// Mutation: drop the seat from the read's WHERE, write no seat to its column,
// resume a page at its cursor's seat alone, or include the row the cursor
// names.
func TestAPersonsFollowUpsAreThoseWorkingForTheirSeat(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	forSeat := func(handle, seat string) executordomain.NewFollowUp {
		f := oneShot(handle)
		f.WorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: seat, Grants: &[]iam.Grant{}}
		return f
	}
	want := map[uuid.UUID]bool{}
	perSeat := executordomain.MaxPendingFollowUps - 3
	seats := executordomain.MaxFollowUpsWorkingFor/perSeat + 1
	for i := range seats {
		handle := fmt.Sprintf("seat-%02d", i)
		for range perSeat {
			want[n.scheduled(forSeat(handle, "ana")).ID] = true
		}
		n.scheduled(forSeat(handle, "bo"))
		n.scheduled(oneShot(handle))
		credential := oneShot(handle)
		credential.WorkingFor = &types.WorkingFor{Kind: types.WorkingForCredential, Login: "ana"}
		n.scheduled(credential)
	}
	if len(want) <= executordomain.MaxFollowUpsWorkingFor {
		t.Fatalf("the case holds %d follow-ups for ana, which one page answers", len(want))
	}
	got := map[uuid.UUID]bool{}
	cursor, pages := "", 0
	for {
		page, err := n.reader().FollowUpsWorkingFor(t.Context(), "ana", cursor,
			statelog.Freshness{Level: statelog.ReadStale})
		if err != nil {
			t.Fatal(err)
		}
		pages++
		if len(page.FollowUps) > executordomain.MaxFollowUpsWorkingFor || pages > len(want) {
			t.Fatalf("page %d holds %d rows", pages, len(page.FollowUps))
		}
		for _, f := range page.FollowUps {
			if w := f.WorkingFor; w == nil || w.Kind != types.WorkingForSeat || w.Seat != "ana" {
				t.Errorf("%s's follow-up %s works for %+v, not ana", f.Handle, f.ID, w)
			}
			if got[f.ID] {
				t.Errorf("%s's follow-up %s was read on two pages", f.Handle, f.ID)
			}
			got[f.ID] = true
		}
		if cursor = page.Next; cursor == "" {
			break
		}
	}
	if len(got) != len(want) || pages != 2 {
		t.Errorf("%d pages read %d of ana's %d follow-ups", pages, len(got), len(want))
	}
	for _, bad := range []string{"seat-00", "seat-00/not-an-id", "Seat 00/" + uuid.NewString()} {
		_, err := n.reader().FollowUpsWorkingFor(t.Context(), "ana", bad,
			statelog.Freshness{Level: statelog.ReadStale})
		if !errors.Is(err, executordomain.ErrInvalid) {
			t.Errorf("the cursor %q read %v; want %v", bad, err, executordomain.ErrInvalid)
		}
	}
}
