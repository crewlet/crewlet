package sandbox

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// askedMeet is a meet's record a case has silent or answer, counting what it is asked.
type askedMeet struct {
	id     uuid.UUID
	silent bool
	asked  int
	// meanwhile runs as it is asked.
	meanwhile func()
}

func (m *askedMeet) ask(context.Context) error {
	m.asked++
	if m.meanwhile != nil {
		m.meanwhile()
	}
	if m.silent {
		return coord.ErrUnavailable
	}
	return nil
}

// waitsFor has one message of each of meets to swe wait.
func waitsFor(t *testing.T, rig *coordRig, holds *holdSpy, meets ...*askedMeet) {
	t.Helper()
	for _, m := range meets {
		if !rig.coordinator.AwaitMeet(t.Context(), "swe", m.id, m.ask, coord.ErrUnavailable) {
			t.Fatal("the meet's message was not taken to wait")
		}
		holds.setAside("swe", UnreadMeetKey(m.id), 1)
	}
}

// meetSeat is swe with one of its two slots at work and a message of each of n silent meets
// waiting.
func meetSeat(t *testing.T, n int) (*coordRig, *holdSpy, []*askedMeet) {
	t.Helper()
	rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.SeatCap = func(string) int { return 2 } })
	holds := rig.withHold()
	rig.launching("t1")
	rig.coordinator.countRun("swe", StatusLaunching)
	meets := make([]*askedMeet, n)
	for i := range meets {
		meets[i] = &askedMeet{id: uuid.New(), silent: true}
	}
	waitsFor(t, rig, holds, meets...)
	return rig, holds, meets
}

// A LOOK ASKS ONE SILENT RECORD AND NO MORE, each look another, whatever the seat has waiting,
// and its inbox flows: a store that says nothing is not asked once a meet, and one silent meet
// hides none that answers.
//
// Mutations, each red: ask past a silence; begin each look with the same meet; arm a look a
// meet; hold the inbox.
func TestASilentStoreIsAskedForOneMeetALook(t *testing.T) {
	t.Parallel()
	rig, holds, meets := meetSeat(t, 3)
	if holds.holding("swe") {
		t.Fatal("a silent meet holds the seat's inbox")
	}
	for look := 1; look <= 6; look++ {
		if got := rig.fireRetries(); got != 1 {
			t.Fatalf("look %d is %d alarms, want one", look, got)
		}
		asked := 0
		for _, m := range meets {
			asked += m.asked
		}
		if asked != look {
			t.Fatalf("%d looks asked %d records", look, asked)
		}
	}
	for i, m := range meets {
		if m.asked != 2 {
			t.Errorf("meet %d was asked for %d times in six looks at three, want twice", i, m.asked)
		}
	}

	meets[1].silent = false
	meets[2].silent = false
	rig.fireRetries() // Begins with the first, silent.
	rig.fireRetries()
	want := []string{"swe/" + UnreadMeetKey(meets[1].id), "swe/" + UnreadMeetKey(meets[2].id)}
	if got := holds.readmitted(); !slices.Equal(got, want) {
		t.Errorf("%v was handed back, want the two that answered, %v", got, want)
	}
	if !rig.coordinator.AwaitsMeet("swe", meets[0].id) || rig.coordinator.AwaitsMeet("swe", meets[1].id) {
		t.Error("the silent meet's messages wait no longer, or the others' still do")
	}
	if got := rig.retries.delays(); len(got) != 1 {
		t.Errorf("looks armed for the silent one: %v, want one", got)
	}
}

// THE WAIT FOR A MEET AND THE WAIT FOR THE SEAT'S RUNS ARE APART: neither's answer, nor a
// delivery decided on it, ends or puts off the other, and the seat's release ends both.
//
// Mutations, each red: one wait a seat; drop the runs' wait alone at the release.
func TestAMeetsWaitAndTheRunsWaitAreApart(t *testing.T) {
	t.Parallel()
	rig, holds, meets := meetSeat(t, 1)
	ctx, c := t.Context(), rig.coordinator
	store := &seatUnlisted{PendingStore: rig.pending, silent: true}
	c.pending = store
	for range 4 {
		rig.fireRetries()
	}
	rig.retries.delays()
	c.AwaitRuns(ctx, "swe", coord.ErrUnavailable)
	if got := rig.retries.delays(); len(got) != 2 || !slices.ContainsFunc(got, func(d time.Duration) bool {
		return about([]time.Duration{d}, 1)
	}) {
		t.Errorf("the looks armed are %v, want the meet's, and the runs' in a second", got)
	}
	meets[0].silent = false
	rig.fireRetries()
	c.MeetRead(ctx, "swe", meets[0].id)
	if !c.AwaitsRuns(ctx, "swe") || !holds.holding("swe") || c.AwaitsMeet("swe", meets[0].id) {
		t.Errorf("once the meet answered the runs' wait is on %v, the inbox held %v, the meet's on %v; want only it over",
			c.AwaitsRuns(ctx, "swe"), holds.holding("swe"), c.AwaitsMeet("swe", meets[0].id))
	}
	meets[0].silent = true
	waitsFor(t, rig, holds, meets[0])
	c.ReleaseSeat("swe")
	if c.AwaitsMeet("swe", meets[0].id) || len(c.unread) != 0 {
		t.Errorf("%d waits outlive the seat's release", len(c.unread))
	}
	asked := meets[0].asked
	rig.fireRetries()
	if meets[0].asked != asked {
		t.Error("a released seat's meet was asked for")
	}
}

// A MESSAGE THAT BEGINS TO WAIT WHILE A LOOK IS OUT HAS A LOOK OF ITS OWN TO COME, and one look
// alone is ever out: the other's answer would else leave it waiting for good.
//
// Mutations, each red: leave its look to the one that is out, which never arms it; arm it beside.
func TestAMessageThatWaitsDuringALookIsAskedForNext(t *testing.T) {
	t.Parallel()
	rig, holds, meets := meetSeat(t, 1)
	later := &askedMeet{id: uuid.New(), silent: true}
	meets[0].silent = false
	meets[0].meanwhile = func() {
		meets[0].meanwhile = nil
		waitsFor(t, rig, holds, later)
		if got := rig.retries.delays(); len(got) != 0 {
			t.Errorf("looks armed beside the one that is out: %v", got)
		}
	}
	rig.fireRetries()
	if got := holds.readmitted(); len(got) != 1 {
		t.Fatalf("%v was handed back, want the one that answered", got)
	}
	later.silent = false
	if n := rig.fireRetries(); n != 1 || later.asked != 1 {
		t.Fatalf("%d looks followed, asking %d times; want one, for the later message's meet", n, later.asked)
	}
	if got := holds.readmitted(); !slices.Equal(got, []string{"swe/" + UnreadMeetKey(later.id)}) {
		t.Errorf("%v was handed back, want the later message", got)
	}
}

// A HAND-BACK THE QUEUE REFUSED IS TRIED AGAIN AT THE NEXT LOOK, and the wait's log and tries
// go on until a message of the meet was decided.
//
// Mutation: count a refused hand-back as done, and the message waits for good.
func TestAMeetsMessageTheQueueKeptIsHandedBackNext(t *testing.T) {
	t.Parallel()
	rig, holds, meets := meetSeat(t, 1)
	refusing := &failingReadmit{holdSpy: holds, fails: true}
	rig.coordinator.hold = refusing
	meets[0].silent = false
	rig.fireRetries()
	if !rig.coordinator.AwaitsMeet("swe", meets[0].id) {
		t.Fatal("the message the queue kept waits for nothing")
	}
	if got := rig.retries.delays(); !about(got, 2) {
		t.Errorf("the next look is %v, want it after two seconds", got)
	}
	refusing.fails = false
	rig.fireRetries()
	if got := holds.readmitted(); len(got) != 1 {
		t.Errorf("%v was handed back, want the message", got)
	}
	rig.coordinator.MeetRead(t.Context(), "swe", meets[0].id)
	if len(rig.coordinator.unread) != 0 {
		t.Error("a wait outlives its last message's decision")
	}
}

// A MEET'S MESSAGE ON ITS WAY BACK IS STILL NOT ON THE INBOX, which a reader of that is told,
// while a delivery that arrives meanwhile no longer joins the wait. Back there, nothing waits, and
// the router of a held inbox is woken, which would else read it ten seconds later.
//
// Mutations, each red: count the message as back once its record answered, or for good as on its
// way; wake nobody, or before it is back.
func TestAMessageOnItsWayBackStillWaitsForAReader(t *testing.T) {
	t.Parallel()
	rig, holds, meets := meetSeat(t, 2)
	c, keys := rig.coordinator, []string{}
	for _, m := range meets {
		keys = append(keys, UnreadMeetKey(m.id))
	}
	if got := c.WaitingMeets("swe"); !slices.Equal(got, keys) {
		t.Fatalf("the meets that wait are %v, want %v", got, keys)
	}
	asked := false
	c.hold = &failingReadmit{holdSpy: holds, meanwhile: func() {
		asked = true
		if !slices.Contains(c.WaitingMeets("swe"), keys[0]) || c.AwaitsMeet("swe", meets[0].id) {
			t.Error("on its way back the message is not known to be missing, or later ones still join its wait")
		}
	}}
	told := 0
	c.mailBack = func(handle string) {
		if told++; handle != "swe" || slices.Contains(c.WaitingMeets("swe"), keys[0]) {
			t.Errorf("%s's router is woken with the message still out of its sight", handle)
		}
	}
	meets[0].silent = false
	rig.fireRetries()
	if told != 1 {
		t.Errorf("the seat's router was woken %d times for the message that is back, want once", told)
	}
	if got := c.WaitingMeets("swe"); !asked || !slices.Equal(got, keys[1:]) {
		t.Errorf("once the first is back the meets that wait are %v, want %v", got, keys[1:])
	}
}

// NOR IS IT LOST SIGHT OF WHERE THE QUEUE REFUSES IT, though another message of its meet was
// decided meanwhile, which ends the wait: it is on its way back until it waits again.
//
// Mutations, each red: count it as back once the queue answered; or keep it with the wait alone.
func TestAMessageTheQueueKeptIsNeverOutOfSight(t *testing.T) {
	t.Parallel()
	rig, holds, meets := meetSeat(t, 1)
	c, key := rig.coordinator, UnreadMeetKey(meets[0].id)
	refused, looked := false, 0
	sees := func(when string) {
		looked++
		if !slices.Contains(c.WaitingMeets("swe"), key) {
			t.Errorf("%s the message is known to wait nowhere", when)
		}
	}
	c.hold = &failingReadmit{holdSpy: holds, fails: true, meanwhile: func() {
		c.MeetRead(t.Context(), "swe", meets[0].id)
		sees("once another of its meet was decided")
		refused = true
	}}
	c.lease = func(string) (Fence, bool) {
		if refused {
			refused = false
			sees("as it begins to wait again")
		}
		return Fence{}, true
	}
	meets[0].silent = false
	rig.fireRetries()
	if looked != 2 {
		t.Fatalf("the case looked %d times, want while the message was on its way and as it waits again", looked)
	}
	sees("after the look")
	if len(c.returning) != 0 {
		t.Errorf("%v is on its way back for good", c.returning)
	}
}

// A MEET WHOSE MAIL DECIDED NOTHING FOR IT ENDS NO LATER WAIT'S BEGINNING: answered and not asked
// for again it is forgotten, by the look of another meet that goes on, or by the next silence once
// its answer is old, which is then asked about a second later as any new one is.
//
// Mutations, each red: keep a question that was answered until its mail is decided; keep the wait
// whatever its answer's age; forget it as soon as it was answered, which a delivery that is silent
// still would then ask for every second.
func TestAMeetWhoseMailDecidedNothingIsForgotten(t *testing.T) {
	t.Parallel()
	t.Run("by another meet's look", func(t *testing.T) {
		t.Parallel()
		rig, _, meets := meetSeat(t, 2)
		meets[0].silent = false
		rig.fireRetries() // Answers the first and stops at the second.
		meets[1].silent = false
		rig.fireRetries()
		rig.coordinator.MeetRead(t.Context(), "swe", meets[1].id)
		if len(rig.coordinator.unread) != 0 {
			t.Error("the wait outlives the last message that waited, for a meet nobody waits for")
		}
	})
	for name, tc := range map[string]struct {
		after time.Duration
		want  time.Duration
	}{
		"by a silence long after":           {after: answerRetryCeiling + time.Second, want: 1},
		"not by the same message's silence": {after: time.Second, want: 8},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, holds, meets := meetSeat(t, 1)
			rig.fireRetries()
			rig.fireRetries()
			meets[0].silent = false
			rig.fireRetries()
			rig.now = rig.now.Add(tc.after)
			waitsFor(t, rig, holds, meets[0])
			if got := rig.retries.delays(); !about(got, tc.want) {
				t.Errorf("the next look is %v, want about %d seconds", got, tc.want)
			}
		})
	}
}
