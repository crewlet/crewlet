package engine

import (
	"cmp"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tracing"
)

// THE DELIVERY ORDER, first match, on the facts the seat's holder reads: a
// message reaches the seat's run in the meet, or on its work, which joins; one
// that cannot read it now leaves the seat busy; a turn of its own (rule 5) is
// asked for last, and never for a run's key, which leaves `ended`. A closed meet's
// words, and the engine's own, reach a run already there, by the meet's record too
// for a member's last one, and wait for it: nobody leaves for them.
//
// Mutation: hand the note to the first routable run whatever its meets
// (any-run), ask rule 5 before rule 4 (start-first), match a run key by
// anything but its turn id, have the seat leave for the engine's word, settle what
// a run in a closed meet cannot take yet, or leave undecided what one on its own
// calls takes next, and this goes red.
func TestAMeetMessageFollowsTheDeliveryOrder(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	item := &types.WorkItem{ID: "t-1", Key: "ENG-1"}
	open := meet.Meet{ID: id, Conversation: "chatlet:c1", WorkItem: item, Budget: meet.MessageBudget,
		Participants: []meet.Participant{{Seat: "lead", State: meet.StateJoined},
			{Seat: "swe", State: meet.StateJoined}}}
	closed := open
	closed.ClosedAt = time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	left := open
	left.Participants = []meet.Participant{{Seat: "lead", State: meet.StateJoined},
		{Seat: "swe", State: meet.StateLeft, Reason: meet.ReasonPaused}}

	withRun := open
	withRun.Participants = append(slices.Clone(open.Participants),
		meet.Participant{Seat: "swe", Run: "in", State: meet.StateJoined})

	inIt := sandbox.PendingRun{TurnID: "in", Status: sandbox.StatusRunning, Meets: []uuid.UUID{id}}
	other := sandbox.PendingRun{TurnID: "other", Status: sandbox.StatusRunning, ConversationKey: "chatlet:c9"}
	onTalk := sandbox.PendingRun{TurnID: "talk", Status: sandbox.StatusRunning, ConversationKey: "chatlet:c1"}
	onItem := sandbox.PendingRun{TurnID: "item", Status: sandbox.StatusAwaiting, WorkItem: item}
	asking := sandbox.PendingRun{TurnID: "asking", Status: sandbox.StatusAwaiting, Meets: []uuid.UUID{id},
		ParkedCalls: []sandbox.CallWait{{Ask: true}}}
	parked := sandbox.PendingRun{TurnID: "parked", Status: sandbox.StatusAwaiting, Meets: []uuid.UUID{id}}
	inOnCalls := asking
	inOnCalls.TurnID = "in"
	reviewed := inIt
	reviewed.Status = sandbox.StatusResumed
	onItemReviewed := onItem
	onItemReviewed.Status = sandbox.StatusResumed
	// over is the meet closed with the seat in it through run in, and dropped
	// that run once the close took the meet off its row.
	over := closed
	over.Participants = []meet.Participant{{Seat: "lead", State: meet.StateJoined},
		{Seat: "swe", State: meet.StateJoined, TurnID: "in"}}
	dropped, droppedReviewed, droppedParked := inIt, reviewed, parked
	dropped.Meets, droppedReviewed.Meets, droppedParked.Meets = nil, nil, nil
	droppedParked.TurnID = "in"
	overWithRun := withRun
	overWithRun.ClosedAt = closed.ClosedAt
	ending := inIt
	ending.TurnID, ending.Ending = "ending", &sandbox.RecordedEnding{}

	free := inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true}
	with := func(edit func(*inbox.Conditions)) inbox.Conditions {
		c := free
		edit(&c)
		return c
	}
	cases := []struct {
		name string
		m    meet.Meet
		// key is the participant the delivery is for; "" is swe's own place.
		key  string
		from string
		runs []sandbox.PendingRun
		c    inbox.Conditions
		want meetVerdict
		// asked is whether rule 5 is asked.
		asked bool
	}{
		{"a run's key reaches its run alone", withRun, "swe/in", "lead", []sandbox.PendingRun{other, inIt}, free,
			meetVerdict{act: meetNote, run: inIt}, false},
		{"a run's key never reaches another run on the work", withRun, "swe/in", "lead",
			[]sandbox.PendingRun{onTalk}, free, meetVerdict{act: meetLeave, why: meet.ReasonEnded}, false},
		{"a gone run's key leaves ended", withRun, "swe/in", "lead", []sandbox.PendingRun{other}, free,
			meetVerdict{act: meetLeave, why: meet.ReasonEnded}, false},
		{"the seat's key passes over its run in the meet", withRun, "", "lead", []sandbox.PendingRun{inIt}, free,
			meetVerdict{act: meetStart}, true},
		{"a seat that left is stale", left, "", "lead", []sandbox.PendingRun{inIt}, free,
			meetVerdict{act: meetStale}, false},
		{"an unread pause is undecided", open, "", "lead", []sandbox.PendingRun{inIt},
			with(func(c *inbox.Conditions) { c.PauseUnknown = true }), meetVerdict{act: meetUndecided}, false},
		{"a paused seat leaves", open, "", "lead", []sandbox.PendingRun{inIt},
			with(func(c *inbox.Conditions) { c.Paused = true }), meetVerdict{act: meetLeave, why: meet.ReasonPaused},
			false},
		{"a held company leaves", open, "", "lead", nil, with(func(c *inbox.Conditions) { c.Held = true }),
			meetVerdict{act: meetLeave, why: meet.ReasonCompanyHeld}, false},
		{"no model leaves", open, "", "lead", nil, with(func(c *inbox.Conditions) { c.TurnEngineReady = false }),
			meetVerdict{act: meetLeave, why: meet.ReasonNoTurnEngine}, false},
		{"the run in the meet hears it, not another", open, "", "lead", []sandbox.PendingRun{other, inIt}, free,
			meetVerdict{act: meetNote, run: inIt}, false},
		{"a run on the work joins with it", open, "", "lead", []sandbox.PendingRun{other, onTalk}, free,
			meetVerdict{act: meetNote, run: onTalk, joins: true}, false},
		{"a message to a run in it on its own calls waits for its next job", open, "", "lead",
			[]sandbox.PendingRun{asking}, free, meetVerdict{act: meetWaits, run: asking}, false},
		{"a message to a run's key on its own calls waits for its next job", withRun, "swe/in", "lead",
			[]sandbox.PendingRun{inOnCalls}, free, meetVerdict{act: meetWaits, run: inOnCalls}, false},
		{"a run in it that reads no note leaves the seat busy", open, "", "lead", []sandbox.PendingRun{parked}, free,
			meetVerdict{act: meetLeave, why: meet.ReasonBusyOnWork}, false},
		{"a run on the item that reads no note leaves the seat busy", open, "", "lead",
			[]sandbox.PendingRun{onItem}, free, meetVerdict{act: meetLeave, why: meet.ReasonBusyOnWork}, false},
		{"an ending run is no run", open, "", "lead", []sandbox.PendingRun{ending}, free,
			meetVerdict{act: meetStart}, true},
		{"no run there asks rule 5", open, "", "lead", []sandbox.PendingRun{other}, free,
			meetVerdict{act: meetStart}, true},
		{"a closed meet's word reaches the run in it", closed, "", "", []sandbox.PendingRun{inIt},
			with(func(c *inbox.Conditions) { c.Paused = true }), meetVerdict{act: meetNote, run: inIt}, false},
		{"a closed meet's word joins no run on the work", closed, "", "", []sandbox.PendingRun{onTalk}, free,
			meetVerdict{act: meetStale}, false},
		{"the engine's word starts nothing", open, "", "", []sandbox.PendingRun{other}, free,
			meetVerdict{act: meetStale}, false},
		{"the engine's word waits for a run in review", open, "", "", []sandbox.PendingRun{reviewed}, free,
			meetVerdict{act: meetWaits, run: reviewed}, false},
		{"the engine's word leaves no seat for a run left to a person", open, "", "", []sandbox.PendingRun{parked},
			free, meetVerdict{act: meetStale}, false},
		{"the engine's word leaves no seat for a run on the work", open, "", "",
			[]sandbox.PendingRun{onItemReviewed}, free, meetVerdict{act: meetStale}, false},
		{"a member's message leaves the seat of a run in review busy", open, "", "lead",
			[]sandbox.PendingRun{reviewed}, free, meetVerdict{act: meetLeave, why: meet.ReasonBusyOnWork}, false},
		{"the last message finds the run the close took out", over, "", "lead", []sandbox.PendingRun{other, dropped},
			free, meetVerdict{act: meetNote, run: dropped}, false},
		{"the last message waits for that run in review", over, "", "lead", []sandbox.PendingRun{droppedReviewed},
			free, meetVerdict{act: meetWaits, run: droppedReviewed}, false},
		{"the last message waits for no run left to a person", over, "", "lead",
			[]sandbox.PendingRun{droppedParked}, free, meetVerdict{act: meetStale}, false},
		{"the last message reaches no other run", over, "", "lead", []sandbox.PendingRun{other, onTalk}, free,
			meetVerdict{act: meetStale}, false},
		{"the close is not told twice", over, "", "", []sandbox.PendingRun{dropped}, free,
			meetVerdict{act: meetStale}, false},
		{"the last message to a run's key reaches it, joining nothing", overWithRun, "swe/in", "lead",
			[]sandbox.PendingRun{dropped}, free, meetVerdict{act: meetNote, run: dropped}, false},
		{"the last message to a run's key waits for its review", overWithRun, "swe/in", "lead",
			[]sandbox.PendingRun{droppedReviewed}, free, meetVerdict{act: meetWaits, run: droppedReviewed}, false},
		{"the engine's word to a run's key waits for its review", withRun, "swe/in", "",
			[]sandbox.PendingRun{reviewed}, free, meetVerdict{act: meetWaits, run: reviewed}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := meetSeat{handle: "swe", key: cmp.Or(tc.key, "swe"), conversation: tc.m.Conversation,
				item: tc.m.WorkItem, runs: tc.runs, c: tc.c,
				takes: func(run sandbox.PendingRun) bool { return run.Status == sandbox.StatusRunning }}
			asked := false
			got := decideMeet(tc.m, s, tc.from, func() meetVerdict {
				asked = true
				return meetVerdict{act: meetStart}
			})
			if got.act != tc.want.act || got.why != tc.want.why || got.run.TurnID != tc.want.run.TurnID ||
				got.joins != tc.want.joins {
				t.Errorf("decided %+v, want %+v", got, tc.want)
			}
			if asked != tc.asked {
				t.Errorf("rule 5 asked %v, want %v", asked, tc.asked)
			}
		})
	}
}

// A RUN WAITING FOR A PERSON TAKES A COLLEAGUE'S MESSAGE BESIDE ITS QUESTION, in the meet or
// on its work, which joins, unless another of the seat's runs there reads it now; where it may
// not go on it leaves the meet with why. One just answered, or going on from its wait already,
// takes it in the job that opens, and one that asks for a permission is busy on the work. Of
// Crewlet's words it hears the close alone, as it is parked.
//
// Mutations, each red: leave it busy; have it take a message with no slot to go on in, or
// ahead of the run at work; go on with Crewlet's word in an open meet, or with a last message
// in one that is over; or carry on one that asks for a permission.
func TestARunWaitingForAPersonTakesAMeetsMessageInTheDeliveryOrder(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	item := &types.WorkItem{ID: "t-1", Key: "ENG-1"}
	open := meet.Meet{ID: id, Conversation: "chatlet:c1", WorkItem: item, Budget: meet.MessageBudget,
		Participants: []meet.Participant{{Seat: "lead", State: meet.StateJoined},
			{Seat: "swe", State: meet.StateJoined, TurnID: "asks"},
			{Seat: "swe", Run: "asks", State: meet.StateJoined}}}
	seatOnly := open
	seatOnly.Participants = slices.Clone(open.Participants[:2])
	over := func(m meet.Meet) meet.Meet {
		m.ClosedAt = time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
		return m
	}
	asks := func(edit func(*sandbox.PendingRun)) sandbox.PendingRun {
		run := sandbox.PendingRun{TurnID: "asks", Status: sandbox.StatusAwaiting, Question: besideAsked,
			Meets: []uuid.UUID{id}}
		if edit != nil {
			edit(&run)
		}
		return run
	}
	in := asks(nil)
	onTalk := asks(func(r *sandbox.PendingRun) { r.Meets, r.ConversationKey = nil, "chatlet:c1" })
	onItem := asks(func(r *sandbox.PendingRun) { r.Meets, r.WorkItem = nil, item })
	elsewhere := asks(func(r *sandbox.PendingRun) { r.Meets, r.ConversationKey = nil, "chatlet:c9" })
	collected := asks(func(r *sandbox.PendingRun) { r.Status = sandbox.StatusResumed })
	heard := asks(func(r *sandbox.PendingRun) { r.Status, r.WaitOver = sandbox.StatusResumed, &sandbox.WaitOver{} })
	answered := asks(func(r *sandbox.PendingRun) {
		r.Status, r.Answer = sandbox.StatusAnswered, &sandbox.RecordedAnswer{}
	})
	told := asks(func(r *sandbox.PendingRun) { r.Status, r.Answer = sandbox.StatusResumed, &sandbox.RecordedAnswer{} })
	permission := asks(func(r *sandbox.PendingRun) { r.HeldCall = &sandbox.HeldCall{} })
	atWork := sandbox.PendingRun{TurnID: "at-work", Status: sandbox.StatusRunning, ConversationKey: "chatlet:c1"}

	beside, waits, stale := meetVerdict{act: meetBeside}, meetVerdict{act: meetWaits}, meetVerdict{act: meetStale}
	leaves := func(why meet.Reason) meetVerdict { return meetVerdict{act: meetLeave, why: why} }
	joining := func(v meetVerdict) meetVerdict { v.joins = true; return v }
	for _, tc := range []struct {
		name string
		m    meet.Meet
		// key is the participant the delivery is for, "swe" where empty, and from its
		// writer, the engine where empty.
		key, from string
		runs      []sandbox.PendingRun
		// why is why the run may not go on now.
		why meet.Reason
		// want is for the run that waits, or of its run where that is named.
		want meetVerdict
		run  string
	}{
		{name: "in the meet", m: seatOnly, from: "lead", runs: []sandbox.PendingRun{in}, want: beside},
		{name: "in it as a run", m: open, key: "swe/asks", from: "lead", runs: []sandbox.PendingRun{in}, want: beside},
		{name: "called as a run, its row not there yet", m: open, key: "swe/asks", from: "lead",
			runs: []sandbox.PendingRun{elsewhere}, want: joining(beside)},
		{name: "in its conversation", m: seatOnly, from: "lead", runs: []sandbox.PendingRun{onTalk}, want: joining(beside)},
		{name: "on its item", m: seatOnly, from: "lead", runs: []sandbox.PendingRun{onItem}, want: joining(beside)},
		{name: "on other work", m: seatOnly, from: "lead", runs: []sandbox.PendingRun{elsewhere},
			want: meetVerdict{act: meetStart}, run: "none"},
		{name: "beside one at work there", m: seatOnly, from: "lead", runs: []sandbox.PendingRun{onItem, atWork},
			want: joining(meetVerdict{act: meetNote}), run: "at-work"},
		{name: "with no slot", m: seatOnly, from: "lead", runs: []sandbox.PendingRun{in}, why: meet.ReasonAtCapacity,
			want: leaves(meet.ReasonAtCapacity)},
		{name: "being collected to park", m: seatOnly, from: "lead", runs: []sandbox.PendingRun{collected}, want: beside},
		{name: "going on with another message", m: seatOnly, from: "lead", runs: []sandbox.PendingRun{heard}, want: waits},
		{name: "just answered", m: seatOnly, from: "lead", runs: []sandbox.PendingRun{answered}, want: waits},
		{name: "just answered, with no slot", m: seatOnly, from: "lead", runs: []sandbox.PendingRun{answered},
			why: meet.ReasonAtCapacity, want: leaves(meet.ReasonAtCapacity)},
		{name: "going on with its answer", m: seatOnly, from: "lead", runs: []sandbox.PendingRun{told}, want: waits},
		{name: "waiting for a permission", m: seatOnly, from: "lead", runs: []sandbox.PendingRun{permission},
			want: leaves(meet.ReasonBusyOnWork), run: "none"},

		{name: "Crewlet's word, in the meet", m: seatOnly, runs: []sandbox.PendingRun{in}, want: stale, run: "none"},
		{name: "Crewlet's word, just answered", m: seatOnly, runs: []sandbox.PendingRun{answered}, want: stale, run: "none"},
		{name: "the close, in the meet", m: over(seatOnly), runs: []sandbox.PendingRun{in}, want: beside},
		{name: "the close, in it as a run", m: over(open), key: "swe/asks", runs: []sandbox.PendingRun{in}, want: beside},
		{name: "the close, just answered", m: over(seatOnly), runs: []sandbox.PendingRun{answered}, want: beside},
		{name: "the close, being collected", m: over(seatOnly), runs: []sandbox.PendingRun{collected}, want: waits},
		{name: "a last message", m: over(seatOnly), from: "lead", runs: []sandbox.PendingRun{in}, want: stale, run: "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := meetSeat{handle: "swe", key: cmp.Or(tc.key, "swe"), conversation: tc.m.Conversation, item: tc.m.WorkItem,
				runs: tc.runs, c: inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true},
				takes:      func(run sandbox.PendingRun) bool { return run.Status == sandbox.StatusRunning },
				mayCarryOn: func(sandbox.PendingRun) meet.Reason { return tc.why }}
			got := decideMeet(tc.m, s, tc.from, func() meetVerdict { return meetVerdict{act: meetStart} })
			if run := cmp.Or(tc.run, "asks"); got.act != tc.want.act || got.why != tc.want.why ||
				got.joins != tc.want.joins || cmp.Or(got.run.TurnID, "none") != run {
				t.Errorf("decided %+v, want %+v for run %s", got, tc.want, run)
			}
		})
	}
}

// A SEAT MET IN A SESSION OF OTHER WORK GETS ITS MESSAGE THERE: its run on that work, in
// its conversation or on its item, joins with the message, and one on the meet's own work
// is no run of the seat's in this meet.
//
// Mutation: look for the seat's runs by the meet's own work, and this goes red.
func TestAMeetMessageAboutASeatsOwnWorkReachesItsRunThere(t *testing.T) {
	t.Parallel()
	mine, theirs := &types.WorkItem{ID: "t-1", Key: "ENG-1"}, &types.WorkItem{ID: "t-9", Key: "ENG-9"}
	m := meet.Meet{ID: uuid.New(), Conversation: "chatlet:c1", WorkItem: mine, Budget: meet.MessageBudget,
		Participants: []meet.Participant{{Seat: "lead", State: meet.StateJoined},
			{Seat: "swe", State: meet.StateJoined, Session: "ended"}}}
	run := func(turn, conversation string, item *types.WorkItem) sandbox.PendingRun {
		return sandbox.PendingRun{TurnID: turn, Status: sandbox.StatusRunning, ConversationKey: conversation,
			WorkItem: item}
	}
	onMine, inMine := run("on-mine", "chatlet:c4", mine), run("in-mine", "chatlet:c1", nil)
	for name, tc := range map[string]struct {
		runs []sandbox.PendingRun
		want string
	}{
		"in its conversation":       {[]sandbox.PendingRun{onMine, inMine, run("there", "chatlet:c9", nil)}, "there"},
		"on its item":               {[]sandbox.PendingRun{onMine, inMine, run("there", "chatlet:c5", theirs)}, "there"},
		"on the meet's work, alone": {[]sandbox.PendingRun{onMine, inMine}, ""},
	} {
		s := meetSeat{handle: "swe", key: "swe", conversation: "chatlet:c9", item: theirs, runs: tc.runs,
			c:     inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true},
			takes: func(sandbox.PendingRun) bool { return true }}
		got := decideMeet(m, s, "lead", func() meetVerdict { return meetVerdict{act: meetStart} })
		if joined := got.act == meetNote && got.joins; joined != (tc.want != "") || got.run.TurnID != tc.want ||
			!joined && got.act != meetStart {
			t.Errorf("%s: a message about the seat's own work is decided %+v, want its run %q", name, got, tc.want)
		}
	}
}

// A MESSAGE IS ADDRESSED TO THE JOINED, AND SAYS WHO IT MISSED: an empty To is
// everyone in the meet but its writer, the caller included. A seat out of it is not
// sent to, and is named with why; nor is one still to join, which is named apart,
// since it is told as it joins, whether the message names it or everyone.
//
// Mutations, each red: send to every participant whatever its state; or name a called
// seat with those out of the meet.
func TestAMeetMessageGoesToTheJoinedAndNamesWhoItMissed(t *testing.T) {
	t.Parallel()
	m := meet.Meet{Participants: []meet.Participant{{Seat: "lead", State: meet.StateJoined},
		{Seat: "swe", State: meet.StateJoined}, {Seat: "ops", State: meet.StateCalled},
		{Seat: "qa", State: meet.StateLeft, Reason: meet.ReasonPaused}}}
	paused := []meetAbsent{{Key: "qa", Reason: meet.ReasonPaused}}
	for _, tc := range []struct {
		name, from string
		to         []string
		want       meetAddressed
	}{
		{"swe's word to everyone", "swe", nil,
			meetAddressed{To: []string{"lead"}, Called: []string{"ops"}, Absent: paused}},
		{"the engine's word", "", nil,
			meetAddressed{To: []string{"lead", "swe"}, Called: []string{"ops"}, Absent: paused}},
		{"swe's word to the seat still to join", "swe", []string{"ops"}, meetAddressed{Called: []string{"ops"}}},
	} {
		if got := meetAddressees(m, tc.from, tc.to); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s addressed %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// A TURN IS IN THE MEETS THAT STARTED IT: its start's, and a message's, each
// once, so the run it launches names them on its row from its first step.
//
// Mutation: read only meet_message wakes (start-forgotten), and this goes red.
func TestATurnIsInTheMeetsThatStartedIt(t *testing.T) {
	t.Parallel()
	a, b := uuid.New(), uuid.New()
	m := meet.Meet{ID: a}
	start := events.New(m.Start(uuid.New(), "swe", m.Message(1, "lead", "t", nil, "hi", false, "")),
		tracing.TraceOf(t.Context()))
	again := events.New(m.Message(2, "lead", "t", nil, "and?", false, ""), tracing.TraceOf(t.Context()))
	other := events.New(meet.Meet{ID: b}.Message(4, "qa", "t", nil, "hm", false, ""),
		tracing.TraceOf(t.Context()))
	got := meetsIn([]*events.Event{start, again, other})
	if len(got) != 2 || got[0] != a || got[1] != b {
		t.Errorf("the turn is in %v, want [%s %s]", got, a, b)
	}
}

// EVERY INBOX HOLD SAYS WHAT IT DOES TO THE SEAT'S MEETS: each kind of hold this
// package takes (the screening's, and each park's) is a reason the seat leaves
// its meets, or the cap's, which leaves none. A new kind left out would hold a
// meet's message on the inbox until it lifts.
//
// Mutation: drop the budget park's entry, and this goes red.
func TestEveryInboxHoldNamesWhatItDoesToTheSeatsMeets(t *testing.T) {
	t.Parallel()
	holds := []string{string(inbox.HoldNoTurnEngine), string(inbox.HoldSeatPaused), string(inbox.HoldCompany),
		string(inbox.HoldSandbox), budgetParkSpec.hold, companyHoldSpec.hold, providerParkSpec.hold}
	for _, hold := range holds {
		why, named := meetHoldReasons[hold]
		switch {
		case !named:
			t.Errorf("the %q hold says nothing of the seat's meets", hold)
		case hold == string(inbox.HoldSandbox) && why != "":
			t.Errorf("the cap's hold leaves the seat's meets (%s); the router decides its wakes", why)
		case hold != string(inbox.HoldSandbox) && !why.Valid():
			t.Errorf("the %q hold leaves the seat's meets for %q, no reason this build knows", hold, why)
		}
	}
}

// A PARTICIPANT IS MATCHED TO ITS RUN IN ONE PLACE: a run's key to the run its
// turn id names, whatever else is in the meet; the seat's own key to the
// seat's run whose row names the meet, never a run that is in it as a run of
// its own, which a seat's message, and a seat's held wait, never reaches.
//
// Mutation: match a run key by anything but the turn id, or let the seat's
// key reach a run participant's run, and this goes red.
func TestRunInMeetMatchesEachParticipantToItsOwnRun(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	m := meet.Meet{ID: id, Participants: []meet.Participant{{Seat: "lead", State: meet.StateJoined},
		{Seat: "swe", State: meet.StateJoined}, {Seat: "swe", Run: "two", State: meet.StateJoined}}}
	seats := sandbox.PendingRun{TurnID: "one", Meets: []uuid.UUID{id}}
	two := sandbox.PendingRun{TurnID: "two", Meets: []uuid.UUID{id}}
	elsewhere := sandbox.PendingRun{TurnID: "three"}
	for _, tc := range []struct {
		run  sandbox.PendingRun
		key  string
		want bool
	}{
		{two, "swe/two", true},
		{seats, "swe/two", false},
		{elsewhere, "swe/two", false},
		{seats, "swe", true},
		{two, "swe", false},
		{elsewhere, "swe", false},
		{two, "swe/", false},
	} {
		if got := runInMeet(tc.run, m, tc.key); got != tc.want {
			t.Errorf("run %s is %s's in the meet: %v, want %v", tc.run.TurnID, tc.key, got, tc.want)
		}
	}
}
