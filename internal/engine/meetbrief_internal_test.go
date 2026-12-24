package engine

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A MEET'S MESSAGE A JOB NEVER READ IS TOLD BY THE NEXT JOB'S BRIEF, ONCE, THROUGH THE
// REAL TURN: its delivery was spent as the run took it, so nothing else hands it over.
// The brief quotes it as its member's words and says how the meet stands by then, never
// that an answer is awaited in one that closed or that the run left; the record keeps it
// read by that job; and it is reported delivered there. An ordinary message beside it is
// told by no brief: its delivery runs as a turn of its own.
//
// Mutations, each red: carry no unread item to the brief, drop the items from the
// runner's request or from the launcher's hand-over, tell the ordinary one too, take the
// meet as open whatever its record says, or report nothing once the job started.
func TestAMeetsMessageAJobNeverReadIsToldByTheNextBrief(t *testing.T) {
	t.Parallel()
	const words, ordinary = "is the canary green yet?", "and rename the flag"
	awaited := "It asks you for an answer. Anything you say back goes in the meet"
	for name, c := range map[string]struct {
		then func(t *testing.T, e *Engine, meets *silentMeets, id uuid.UUID)
		says string
	}{
		"the meet still open": {says: awaited},
		"the meet closed since": {says: "The meet has closed since", then: func(t *testing.T, e *Engine, _ *silentMeets,
			id uuid.UUID) {
			meetMoves(t, e, id, func(m meet.Meet) (meet.Meet, error) {
				return m.CloseSaid("ops", meet.CloseOutcome, time.Now())
			})
		}},
		"the run left it since": {says: "This run has left the meet since", then: func(t *testing.T, e *Engine,
			_ *silentMeets, id uuid.UUID) {
			meetMoves(t, e, id, func(m meet.Meet) (meet.Meet, error) {
				return m.LeaveSaid("swe", meet.ReasonEnded, time.Now())
			})
		}},
		"its record unread": {says: "could not be read just now", then: func(_ *testing.T, _ *Engine, meets *silentMeets,
			_ uuid.UUID) {
			meets.unread = true
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			sc := newSteerCaseOn(t, &reviewWatch{sendBack: 1}, nil)
			sc.e.Company().Config.TurnEngine.MaxIterations = 2
			meets := &silentMeets{Meets: sc.e.backends.Fleet}
			sc.e.meets = meet.NewStore(meets)
			parkOnARun(t, sc.e, sc.rig, "run-1")
			first := sc.rig.row(t, "run-1").LaunchID
			m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "ops", TurnID: "ops-turn"},
				Summary: "the canary"}, []meet.Participant{{Seat: "swe", State: meet.StateCalled},
				{Seat: "qa", State: meet.StateCalled}}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if m, _, err = m.Join("swe", meet.HowRun, first, "run-1", time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := sc.e.meets.Create(ctx, m); err != nil {
				t.Fatal(err)
			}
			pending := sc.e.sandbox.Load().pending
			file := func(w steer.Wake, filing sandbox.WakeFiling) string {
				t.Helper()
				filing.Launch = first
				if filing.Wake, err = sc.e.runSteers.sealWake("run-1", first, w); err != nil {
					t.Fatal(err)
				}
				item, err := pending.FileWake(ctx, "run-1", filing)
				if err != nil {
					t.Fatal(err)
				}
				return item.ID
			}
			item := file(steer.Wake{ID: "w-meet", By: "ops", Name: "ops", Relation: steer.RelationColleague, Meet: m.ID.String(),
				Seq: 1, OwesAnswer: true, Text: words, At: time.Now().UTC(),
				Label: provenance.Label{Source: provenance.SourceMeetMessage, Trust: provenance.TrustColleague}},
				sandbox.WakeFiling{Room: sandbox.RoomMeet, Meet: sandbox.MeetMove{ID: m.ID, Join: true}})
			file(wakeAbout("w-own-turn", ordinary), sandbox.WakeFiling{})
			if c.then != nil {
				c.then(t, sc.e, meets, m.ID)
			}

			if err := sc.rig.collect(t, "run-1"); err != nil {
				t.Fatalf("collect: %v", err)
			}
			row := sc.rig.row(t, "run-1")
			if row.LaunchID == first {
				t.Fatal("the review's send-back started no job")
			}
			if read := readOn(ctx, pending, "run-1", item); read == nil || read.Launch != row.LaunchID ||
				read.Boundary != string(types.SteerBoundaryBrief) {
				t.Errorf("the meet's message is read %+v, want by job %s's brief", read, row.LaunchID)
			}
			started := sc.rig.started()
			if len(started) != 2 {
				t.Fatalf("%d runs started, want 2", len(started))
			}
			brief := started[1].Brief
			if strings.Contains(started[0].Brief, words) {
				brief = started[0].Brief
			}
			if strings.Count(brief, words) != 1 || !strings.Contains(brief, "ops said this in meet") ||
				!strings.Contains(brief, c.says) || strings.Contains(brief, awaited) != (c.says == awaited) {
				t.Errorf("the brief does not tell the message once, saying %q:\n%s", c.says, brief)
			}
			if strings.Contains(brief, ordinary) {
				t.Errorf("the brief tells the message whose delivery runs as a turn of its own:\n%s", brief)
			}
			var got []types.AgentTurnJoined
			joined := func() []types.AgentTurnJoined {
				got = nil
				for _, ev := range sc.q.History() {
					if rec, ok := events.DataAs[*types.AgentTurnJoined](ev); ok && rec.WakeID == "w-meet" {
						got = append(got, *rec)
					}
				}
				return got
			}
			eventually(t, "the message reported", func() bool { return len(joined()) > 0 })
			if !slices.ContainsFunc(got, func(rec types.AgentTurnJoined) bool {
				return rec.Outcome == types.JoinDelivered && rec.Boundary == types.SteerBoundaryBrief
			}) || len(got) != 1 {
				t.Errorf("the message is reported %+v, want delivered at the brief, once", got)
			}
		})
	}
}

// meetMoves applies move to the meet id names.
func meetMoves(t *testing.T, e *Engine, id uuid.UUID, move func(meet.Meet) (meet.Meet, error)) {
	t.Helper()
	if _, err := e.meets.Update(t.Context(), id, move); err != nil {
		t.Fatal(err)
	}
}

// A MEET'S MESSAGE TOLD BY THE BRIEF OF A JOB THAT NEVER STARTED REACHED NOBODY: the
// run's ending reports it as it stood before that brief, and one a started job's brief
// told as delivered, which its launch reported.
//
// Mutation: end a wake as its record's read says, whatever became of the job, and the
// first is reported nowhere.
func TestAMessageToldByTheBriefOfAJobThatNeverStartedIsReportedUnread(t *testing.T) {
	t.Parallel()
	for _, started := range []bool{false, true} {
		runs, p := steersOver(t, steerRing, nil)
		sealed, err := runs.sealWake("run-1", "job-1", steer.Wake{ID: "w-1", By: "ops", Meet: uuid.NewString(), Seq: 1,
			Text: "hello", Label: provenance.Label{Source: provenance.SourceMeetMessage}})
		if err != nil {
			t.Fatal(err)
		}
		run := sandbox.PendingRun{TurnID: "run-1", AgentHandle: "swe", LaunchID: "job-2",
			Launch: sandbox.LaunchRecord{Started: started},
			Ending: &sandbox.RecordedEnding{ID: "e-1", At: time.Now().UTC()},
			Steer: sandbox.RunSteer{Notes: []sandbox.RunNote{{ID: "wake:job-1:w-1", For: "job-1",
				Wake: &sandbox.WakeItem{Meet: true, Wakes: []sandbox.SealedWake{sealed}},
				Read: &sandbox.NoteRead{Launch: "job-2", Boundary: string(types.SteerBoundaryBrief)}}}}}
		if err := runs.ended(t.Context(), run); err != nil {
			t.Fatal(err)
		}
		var got []types.JoinOutcome
		for _, rec := range joinedRecords(p) {
			got = append(got, rec.Outcome)
		}
		if want := map[bool][]types.JoinOutcome{false: {types.JoinUnread}}[started]; !slices.Equal(got, want) {
			t.Errorf("started %v: the ending reports %v, want %v", started, got, want)
		}
		if run.Steer.Notes[0].Read == nil {
			t.Error("the ending changed the run's own record")
		}
	}
}

// WHAT THE NEXT BRIEF IS HANDED: what a step read, what was served and not shown read,
// and every meet's message no step read, under its item's id. An ordinary message
// nothing served is LEFT OUT, since its delivery runs as a turn of its own.
//
// Mutations, each red: carry every unread item, or none; name no item; or call a served
// one unserved.
func TestTheNextBriefIsHandedEveryUnreadMessageOfAMeetAndNoOther(t *testing.T) {
	t.Parallel()
	runs, _ := steersOver(t, steerRing, nil)
	run := sandbox.PendingRun{TurnID: "run-1", AgentHandle: "swe", LaunchID: "job-1"}
	add := func(id string, inMeet bool, change func(*sandbox.RunNote)) {
		t.Helper()
		sealed, err := runs.sealWake("run-1", "job-1", steer.Wake{ID: id, By: "ops", Text: id,
			Label: provenance.Label{Source: provenance.SourceMeetMessage}})
		if err != nil {
			t.Fatal(err)
		}
		n := sandbox.RunNote{ID: "wake:job-1:" + id, For: "job-1",
			Wake: &sandbox.WakeItem{Meet: inMeet, Wakes: []sandbox.SealedWake{sealed}}}
		change(&n)
		run.Steer.Notes = append(run.Steer.Notes, n)
	}
	unread := func(*sandbox.RunNote) {}
	served := func(n *sandbox.RunNote) { n.Served, n.Place = "take-1", 3 }
	read := func(n *sandbox.RunNote) { n.Read = &sandbox.NoteRead{Launch: "job-1", Order: 2} }
	add("unread", false, unread)
	add("served", false, served)
	add("read", false, read)
	add("meet-unread", true, unread)
	add("meet-served", true, served)
	add("meet-read", true, read)

	type handed struct {
		id, item       string
		unserved, read bool
		place          int64
	}
	var got []handed
	for _, h := range runs.carriedWakes(run) {
		got = append(got, handed{h.Wake.ID, h.Item, h.Unserved, h.Read, int64(h.Place)})
	}
	want := []handed{
		{id: "served", place: 3},
		{id: "read", read: true, place: 2},
		{id: "meet-unread", item: "wake:job-1:meet-unread", unserved: true},
		{id: "meet-served", item: "wake:job-1:meet-served", place: 3},
		{id: "meet-read", read: true, place: 2},
	}
	if !slices.Equal(got, want) {
		t.Errorf("the next brief is handed\n%+v, want\n%+v", got, want)
	}
}
