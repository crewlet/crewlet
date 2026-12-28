package sandbox

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/incarnation"
)

// rigClock is the incarnation the rigs' node names its clock by.
const rigClock = "node-a:boot-1"

// A NOTE IS SEEN WHEN ITS HARNESS'S RECORD SAYS, NEVER BEFORE IT WAS SERVED, and at
// no time where the record does not say, whether a hook took it or a poll its
// harness confirms: a box's clock behind the node's must not place it in the step
// before its serve, whose answers it would then count.
//
// Mutations: take the record's instant as it comes; stamp the read's own time where
// the record gives none.
func TestANoteIsSeenWhenItsRecordSaysAndNeverBeforeItsServe(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		after time.Duration
		said  bool
		early bool
	}{
		"after the serve":              {after: time.Minute, said: true},
		"before it, by a slower clock": {after: -time.Minute, said: true, early: true},
		"not said":                     {},
	} {
		check := func(t *testing.T, read *NoteRead, serve, seen time.Time) {
			t.Helper()
			want := seen
			switch {
			case !tc.said:
				want = time.Time{}
			case tc.early:
				want = serve
			}
			if read == nil || !read.Seen.Equal(want) {
				t.Errorf("the note's read is %+v, want it seen at %s", read, want)
			}
		}
		serveOf := func(t *testing.T, rig *coordRig) time.Time {
			t.Helper()
			for _, n := range rig.get("t1").Steer.Notes {
				if len(n.Serves) == 1 {
					return n.Serves[0].At
				}
			}
			t.Fatal("the note was served to nobody")
			return time.Time{}
		}
		t.Run("a hook's, "+name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			launched := rig.launch("t1")
			serveNote(t, rig.pending, launched.LaunchID, "n1", types.SteerBoundaryToolBatch)
			serve := serveOf(t, rig)
			receipts := TakeReceipts{Held: []string{"take-n1"}}
			if tc.said {
				receipts.Saw("take-n1", incarnation.Instant{At: serve.Add(tc.after), Clock: rigClock})
			}
			rig.runner.MainThread = (&receiptThread{receipts: receipts}).read
			if _, _, err := rig.coordinator.readBox(t.Context(), rig.get("t1"), BoxReadStop); err != nil {
				t.Fatalf("the read: %v", err)
			}
			check(t, readOf(t, rig, "n1"), serve, serve.Add(tc.after))
		})
		t.Run("a poll's, "+name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			launched := rig.launch("t1")
			fileNote(t, rig.pending, "t1", "n1")
			if _, err := rig.pending.ServeNotes(t.Context(), "t1", NoteServe{IDs: []string{"n1"},
				Launch: launched.LaunchID, Statuses: []string{StatusLaunching, StatusRunning},
				Inbox: map[string]InboxItem{"n1": {ID: "inbox-n1"}}}); err != nil {
				t.Fatalf("the poll: %v", err)
			}
			serve := serveOf(t, rig)
			take := NoteTake{IDs: []string{"n1"}, Launch: launched.LaunchID, Confirms: true,
				Statuses: []string{StatusLaunching, StatusRunning},
				Read: NoteRead{Phase: string(types.PhaseExecute), Iteration: 1, Round: 1,
					Boundary: string(types.SteerBoundaryStep), Launch: launched.LaunchID, Take: "take-1"}}
			if tc.said {
				take.Seen = map[string]time.Time{"n1": serve.Add(tc.after)}
			}
			if taken, err := rig.pending.TakeNotes(t.Context(), "t1", take); err != nil || len(taken) != 1 {
				t.Fatalf("the confirmation took %d notes (%v), want one", len(taken), err)
			}
			check(t, readOf(t, rig, "n1"), serve, serve.Add(tc.after))
		})
	}
}

// A NOTE A LAUNCH'S BRIEF TELLS IS SEEN AS THAT JOB IS LAUNCHED: its model reads it
// before it calls anything.
//
// Mutation: leave a told note's instant as its last job's session gave it, or none.
func TestANoteABriefTellsIsSeenAtItsLaunch(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")
	run.BriefNotes = []RunNote{{ID: "n1", Sealed: []byte("sealed:n1")}}
	steer := RunSteer{}
	at := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	seen := incarnation.Instant{At: at, Clock: rigClock}
	openNotes(&steer, run, "job-2", 2, seen)
	if len(steer.Notes) != 1 || steer.Notes[0].Read == nil || steer.Notes[0].Read.SeenAt() != seen {
		t.Errorf("the brief's notes are %+v, want its one seen at the launch", steer.Notes)
	}
}

// A TAKE WHOSE SESSION KEEPS NO TIME IS SEEN JUST BEFORE THE CALLS IT SHOWS SINCE,
// read off the bridge's log: past every call of the step before, before every one
// that read it. What the count misses only makes it later; a log that lacks one of
// them says nothing.
//
// Mutations: count from the log's start; take the last call's instant for the
// first's, where calls of one batch start out of order; go on past a gap; take the
// first of two nodes' clocks.
func TestATakeIsSeenJustBeforeTheCallsMadeSinceIt(t *testing.T) {
	t.Parallel()
	minute := func(n int) time.Time { return time.Date(2026, 12, 22, 9, n, 0, 0, time.UTC) }
	call := func(seq, started int) BridgeCall {
		c := BridgeCall{Name: "post", Seq: seq, Clock: rigClock}
		if started > 0 {
			c.StartedAt = minute(started)
		}
		return c
	}
	elsewhere := func(c BridgeCall) BridgeCall { c.Clock = "node-b:boot-1"; return c }
	begun := func(c BridgeCall) BridgeCall { c.Clock, c.UntilClock = "", c.Clock; return c }
	for name, tc := range map[string]struct {
		calls, inFlight []BridgeCall
		since           int
		after           int
	}{
		"one since":                   {calls: []BridgeCall{call(1, 1), call(2, 5)}, since: 1, after: 5},
		"two of a batch out of order": {calls: []BridgeCall{call(1, 1), call(3, 5), call(2, 6)}, since: 2, after: 5},
		"one of them in flight":       {calls: []BridgeCall{call(1, 1), call(2, 5)}, inFlight: []BridgeCall{begun(call(3, 7))}, since: 2, after: 5},
		"every call since":            {calls: []BridgeCall{call(1, 4)}, since: 1, after: 4},
		"none since":                  {calls: []BridgeCall{call(1, 1)}},
		"more than the log holds":     {calls: []BridgeCall{call(1, 1)}, since: 2},
		"one between them missing":    {calls: []BridgeCall{call(1, 1), call(3, 5)}, since: 2},
		"one with no start":           {calls: []BridgeCall{call(1, 1), call(2, 0)}, since: 1},
		"two on two nodes":            {calls: []BridgeCall{call(1, 1), elsewhere(call(2, 5))}, since: 2},
		"one with no place":           {calls: []BridgeCall{call(1, 1), call(0, 9)}, since: 1, after: 1},
	} {
		want := time.Time{}
		if tc.after > 0 {
			want = minute(tc.after).Add(-time.Nanosecond)
		}
		if got := (BridgeLog{Calls: tc.calls, InFlight: tc.inFlight}).beforeLast(tc.since); !got.At.Equal(want) || !want.IsZero() && got.Clock != rigClock {
			t.Errorf("%s: seen at %s, want %s", name, got, want)
		}
	}
}

// THROUGH THE COORDINATOR, the take a timeless session shows with one call since is
// dated off its run's own log.
//
// Mutation: settle the receipts without reading the log, and it is seen at no time.
func TestACollectionDatesATakeByItsRunsCalls(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launched := rig.launch("t1")
	serveNote(t, rig.pending, launched.LaunchID, "n1", types.SteerBoundaryToolBatch)
	var serve time.Time
	for _, n := range rig.get("t1").Steer.Notes {
		serve = n.Serves[0].At
	}
	reply := serve.Add(2 * time.Minute)
	for i, started := range []time.Time{serve.Add(-time.Minute), reply} {
		if _, err := rig.pending.AppendBridgeCall(t.Context(), "t1", BridgeAppend{Launch: launched.LaunchID,
			Call: BridgeCall{Name: "post", Seq: i + 1, StartedAt: started, At: started, Clock: rigClock}}); err != nil {
			t.Fatal(err)
		}
	}
	rig.runner.MainThread = (&receiptThread{receipts: TakeReceipts{Held: []string{"take-n1"},
		CallsSince: map[string]int{"take-n1": 1}}}).read
	if _, _, err := rig.coordinator.readBox(t.Context(), rig.get("t1"), BoxReadStop); err != nil {
		t.Fatalf("the read: %v", err)
	}
	if read := readOf(t, rig, "n1"); read == nil || !read.Seen.Equal(reply.Add(-time.Nanosecond)) {
		t.Errorf("the note's read is %+v, want it seen just before the reply's call at %s", read, reply)
	}
}

// A READ ANOTHER PROCESS'S CLOCK DATED THAN ITS SERVE IS SEEN AT NO KNOWN TIME: it
// cannot be held to the serve, and what is not known answers nothing. So is one no
// process names.
//
// Mutations: hold it to the serve across the two clocks; take it unheld.
func TestAReadDatedOnAnotherClockThanItsServeIsSeenAtNoTime(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	serves := []HookServed{{Take: "one", Launch: "job", At: at, Clock: rigClock}}
	for clock, want := range map[string]time.Time{rigClock: at.Add(time.Minute), "node-b:boot-1": {}, "": {}} {
		got := NoteRead{}.seenAt(seenOf(incarnation.Instant{At: at.Add(time.Minute), Clock: clock}, serves, "job"))
		if !got.Seen.Equal(want) || want.IsZero() && got.SeenClock != "" {
			t.Errorf("a read dated by %q is seen at %v, want %s", clock, got.SeenAt(), want)
		}
	}
}
