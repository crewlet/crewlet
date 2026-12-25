package sandbox

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/incarnation"
)

// A LATER BUILD'S KEYS IN A WAKE ITEM RIDE THIS BUILD'S WRITE. The item's wakes
// are a section of the record a later build may add fields to, at the item's
// level ([WakeItem.Extra]) and at each wake's ([SealedWake.Extra]): a node of
// this build reads and writes the record whole on every write, so a key it does
// not know survives only where its decode kept it. And the item is a note, whose
// own Extra carries `wake` through an older build that does not know the field.
//
// Mutation: drop WakeItem's or SealedWake's codec, and that level's key is gone
// after one write.
func TestAWakeItemKeepsALaterBuildsKeysThroughThisBuildsWrite(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"id":"wake:job-2:w-1","seq":4,"sealed":null,"at":"2026-11-20T09:00:00Z","for":"job-2",` +
		`"wake":{"wakes":[{"id":"w-1","sealed":"c2VhbA==","at":"2026-11-20T09:00:00Z","origin_node":"n-7"}],` +
		`"router":"r-1"}}`)
	var note RunNote
	if err := json.Unmarshal(raw, &note); err != nil {
		t.Fatal(err)
	}
	if !note.IsWake() || len(note.Wake.Wakes) != 1 || note.Wake.Wakes[0].ID != "w-1" ||
		string(note.Wake.Wakes[0].Sealed) != "seal" || note.For != "job-2" {
		t.Fatalf("the item decodes as %+v, want its one wake for the job", note)
	}
	written, err := json.Marshal(note)
	if err != nil {
		t.Fatal(err)
	}
	var back struct {
		Wake struct {
			Router json.RawMessage `json:"router"`
			Wakes  []struct {
				Origin json.RawMessage `json:"origin_node"`
			} `json:"wakes"`
		} `json:"wake"`
	}
	if err := json.Unmarshal(written, &back); err != nil {
		t.Fatal(err)
	}
	if string(back.Wake.Router) != `"r-1"` || len(back.Wake.Wakes) != 1 || string(back.Wake.Wakes[0].Origin) != `"n-7"` {
		t.Errorf("this build wrote the item as %s: a later build's keys at the item and its wake are lost", written)
	}
}

// EACH WAKE ENDS AS ITS RECORD KNOWS IT: delivered where a step read it,
// unconfirmed where it was served to its job's harness and no read of the
// job's session showed it taken (a live serve, a poll's, or a lost serve its
// session may still hold), unread where nothing served it or its every serve is
// proven absent; and a note or a late call's item is no wake at all.
//
// Mutation: report a wake served and lost to a cancel as unread
// (cancelled-is-unread), and its delivery is reported left untold though its
// session may hold it.
func TestEachWakeEndsAsItsRecordKnowsIt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	wake := func() RunNote {
		return RunNote{ID: "wake:job-1:w-1", For: "job-1", Wake: &WakeItem{Wakes: []SealedWake{{ID: "w-1"}}}}
	}
	serve := func(lost ServeLoss) HookServed {
		return HookServed{Take: "take-1", Launch: "job-1", Boundary: "tool_batch", At: at, Lost: lost}
	}
	read, live, polled, cancelled, absent := wake(), wake(), wake(), wake(), wake()
	read.Read = &NoteRead{At: at, Order: 3, Boundary: "tool_batch", Launch: "job-1", Take: "take-1"}
	live.Served, live.Serves = "job-1", []HookServed{serve("")}
	polled.Served = "job-1"
	cancelled.Serves = []HookServed{serve(ServeCancelled)}
	absent.Serves = []HookServed{serve(ServeAbsent)}
	for name, tc := range map[string]struct {
		n    RunNote
		want types.JoinOutcome
	}{
		"read by a step":                  {read, types.JoinDelivered},
		"served by a hook, live":          {live, types.JoinUnconfirmed},
		"served by a poll":                {polled, types.JoinUnconfirmed},
		"served, its serve cancelled":     {cancelled, types.JoinUnconfirmed},
		"served, its serve proven absent": {absent, types.JoinUnread},
		"never served":                    {wake(), types.JoinUnread},
		"a person's note":                 {RunNote{ID: "n-1"}, ""},
		"a late call's item": {RunNote{ID: "call:job-1:1", For: "job-1",
			LateCall: &LateCall{Round: "job-1"}}, ""},
	} {
		if got := tc.n.WakeEnd(); got != tc.want {
			t.Errorf("%s: the wake ends %q, want %q", name, got, tc.want)
		}
	}
}

// A CAPTURE'S NOTE CURSOR STOPS AT A WAKE ITS HOOK SERVED, as at a note: the
// harness may hold the wake, and a continuation of that capture is told it
// again only where the cursor stops below its place; a late call's item stops
// nothing, its own telling deciding it ([CallTelling]).
//
// Mutation: pass over every item for one job in notesHeld, and the capture
// counts the served wake held.
func TestACapturesNoteCursorStopsAtAWakeItsHookServed(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	read := &NoteRead{At: at, Order: 1, Boundary: "brief", Launch: "job-1"}
	note := RunNote{ID: "n-1", Seq: 1, Read: read}
	served := HookServed{Take: "take-1", Launch: "job-1", Boundary: "tool_batch", At: at}
	wake := RunNote{ID: "wake:job-1:w-1", Seq: 2, For: "job-1", Place: 2, Served: "job-1",
		Serves: []HookServed{served}, Wake: &WakeItem{Wakes: []SealedWake{{ID: "w-1"}}}}
	late := RunNote{ID: "call:job-1:1", Seq: 2, For: "job-1", Place: 2, Served: "job-1",
		Serves: []HookServed{served}, LateCall: &LateCall{Round: "job-1"}}
	for name, tc := range map[string]struct {
		notes []RunNote
		want  int
	}{
		"a wake its hook served": {[]RunNote{note, wake}, 1},
		"a late call's item":     {[]RunNote{note, late}, 3},
	} {
		run := PendingRun{Steer: RunSteer{Reads: 3, Notes: tc.notes}}
		if got := notesHeld(run, false); got != tc.want {
			t.Errorf("%s: the cursor is %d, want %d", name, got, tc.want)
		}
	}
}

// A RELAUNCH KEEPS THE WAKES ITS JOB READ, AND REMOVES THE REST WITH THE JOB. A
// wake read is the turn's, its delivery worked, so every later launch tells it;
// one never read is the job's alone, whose delivery runs as a turn of its own,
// so the next job is handed none of it. A late call's item goes with its job
// as before.
//
// Mutation: keep every wake item (wakes-outlive-their-job) or remove the read
// ones too, and this goes red.
func TestARelaunchKeepsTheWakesItsJobReadAndRemovesTheRest(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	item := func(id string) RunNote {
		return RunNote{ID: id, For: "job-1", Wake: &WakeItem{Wakes: []SealedWake{{ID: id}}}}
	}
	read, served, unread := item("w-read"), item("w-served"), item("w-unread")
	read.Read = &NoteRead{At: at, Order: 1, Boundary: "step", Launch: "job-1"}
	served.Served = "job-1"
	late := RunNote{ID: "call:job-1:1", For: "job-1", LateCall: &LateCall{Round: "job-1"}}
	notes := []RunNote{read, served, unread, late}
	if got := idsOf(unreadWakes(notes, PendingRun{})); !slices.Equal(got, []string{"w-served", "w-unread"}) {
		t.Errorf("the job's end reports %v, want the wakes it never read", got)
	}
	steer := RunSteer{Notes: notes, Reads: 1}
	openNotes(&steer, PendingRun{}, "job-2", 2, incarnation.Instant{At: at, Clock: rigClock})
	if got := idsOf(steer.Notes); !slices.Equal(got, []string{"w-read"}) {
		t.Errorf("the next job's record holds %v, want the read wake alone", got)
	}
	if steer.Notes[0].IsFor("job-2") {
		t.Error("the read wake is handed to the next job")
	}
}

// THE WRITE THAT OPENS A JOB READS THE MEETS' MESSAGES ITS BRIEF TELLS: each unread one
// it names, served or not, at a served one's own place among the reads, and no other
// wake, though named: an ordinary one's delivery still runs as a turn of its own.
//
// Mutation: read whatever wake the brief names, or place a served one last, and this goes red.
func TestTheOpeningReadsTheMeetsMessagesItsBriefTells(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	item := func(id string, meet bool) RunNote {
		return RunNote{ID: id, For: "job-1", Wake: &WakeItem{Meet: meet, Wakes: []SealedWake{{ID: id}}}}
	}
	read, served := item("m-read", true), item("m-served", true)
	read.Read = &NoteRead{At: at, Order: 3, Boundary: "step", Launch: "job-1"}
	served.Served, served.Place = "job-1", 2
	notes := []RunNote{read, served, item("m-unread", true), item("m-untold", true), item("w-named", false)}
	told := func(ids ...string) (out []RunNote) {
		for _, id := range ids {
			out = append(out, RunNote{ID: id, Read: &NoteRead{Phase: "execute", Iteration: 2, Round: 1, Boundary: "brief"}})
		}
		return out
	}
	opening := PendingRun{BriefWakes: told("m-read", "m-served", "m-unread", "w-named", "m-gone")}
	if got := idsOf(unreadWakes(notes, opening)); !slices.Equal(got, []string{"m-untold", "w-named"}) {
		t.Errorf("the opening reports %v taken off, want the wakes its brief tells not", got)
	}
	steer := RunSteer{Notes: notes, Reads: 3}
	openNotes(&steer, opening, "job-2", 2, incarnation.Instant{At: at.Add(time.Hour), Clock: rigClock})
	if got := idsOf(steer.Notes); !slices.Equal(got, []string{"m-read", "m-served", "m-unread"}) || steer.Reads != 4 {
		t.Fatalf("the record holds %v after %d reads", got, steer.Reads)
	}
	for i, want := range []NoteRead{{Launch: "job-1", Order: 3, Boundary: "step"},
		{Launch: "job-2", Order: 2, Boundary: "brief", Iteration: 2}, {Launch: "job-2", Order: 4, Boundary: "brief", Iteration: 2}} {
		if got := steer.Notes[i].Read; got.Launch != want.Launch || got.Order != want.Order || got.Boundary != want.Boundary ||
			got.Iteration != want.Iteration {
			t.Errorf("%s is read %+v, want %+v", steer.Notes[i].ID, got, want)
		}
	}
}

// A RUN KEEPS A WAKE ON ITS RECORD UNTIL IT HANDS IT BACK, read or not, whatever the
// job it was filed for: another run may be handed it from then on, and never before.
//
// Mutation: count a wake handed back as kept, and a message one run gave back reaches
// no other; count one the run read as not kept, and two runs are handed one message.
func TestARunKeepsAWakeUntilItHandsItBack(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	run := PendingRun{LaunchID: "job-2", Steer: RunSteer{Notes: []RunNote{
		{ID: "n-1"},
		{ID: "wake:job-1:w-1", For: "job-1", Read: &NoteRead{At: at, Order: 1, Boundary: "step", Launch: "job-1"},
			Wake: &WakeItem{Wakes: []SealedWake{{ID: "w-1"}, {ID: "w-2",
				HandedBack: &WakeHandBack{At: at, Launch: "job-1"}}}}},
		{ID: "wake:job-2:w-3", For: "job-2", Wake: &WakeItem{Wakes: []SealedWake{{ID: "w-3"}}}},
	}}}
	for id, want := range map[string]bool{"w-1": true, "w-2": false, "w-3": true, "n-1": false, "w-9": false} {
		if got := run.KeepsWake(id); got != want {
			t.Errorf("KeepsWake(%s) = %v, want %v", id, got, want)
		}
	}
	kept, back, meant := uuid.New(), uuid.New(), PendingRun{}
	meant.Steer.Notes = []RunNote{{ID: "n-1"}, {ID: "wake:job-1:x", Wake: &WakeItem{Wakes: []SealedWake{
		{ID: kept.String()}, {ID: back.String(), HandedBack: &WakeHandBack{At: at, Launch: "job-1"}}, {ID: "w-3"}}}}}
	if got := meant.keptWakes(); !slices.Equal(got, []uuid.UUID{kept}) {
		t.Errorf("the deliveries it keeps are %v, want %s alone", got, kept)
	}
	if !run.HoldsWake("w-2") {
		t.Error("the record no longer says it held the wake the run handed back")
	}
}

// idsOf is each note's id, in order.
func idsOf(notes []RunNote) []string {
	out := []string{}
	for _, n := range notes {
		out = append(out, n.ID)
	}
	return out
}
