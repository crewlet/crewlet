package queries

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/store"
)

// A TURN A MEET STARTED IS NAMED BY ITS MEET: the call that started a seat's
// turn, and a message said in a meet that started one, each give the turn's
// start the meet as its origin, which the turn detail reads off its rows, so
// the turn's page links the meet it was for.
//
// Mutation: drop MeetStart's or MeetMessage's TriggerOrigin, and this goes red.
func TestATurnAMeetStartedIsNamedByItsMeet(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	msg := types.MeetMessage{MeetID: id, Seq: 2, From: "lead", For: "swe", Text: "and the canary?"}
	for name, ev := range map[string]*events.Event{
		"a call": events.New(types.MeetStart{MeetID: id, ClaimID: uuid.New(), Seat: "swe", Caller: "lead",
			Message: msg}, events.TraceContext{}),
		"a message": events.New(msg, events.TraceContext{}),
	} {
		raw, err := json.Marshal(map[string]any{"turn_id": "turn-1", "trigger": types.DescribeTrigger(ev).Map()})
		if err != nil {
			t.Fatal(err)
		}
		got := originOfRows([]store.EventRecord{{Tags: map[string]string{}}, {Tags: store.ExtractTags(raw)}})
		if got == nil || got.Kind != types.OriginMeet || got.ID != id.String() {
			t.Errorf("%s: the turn's origin is %+v, want meet %s", name, got, id)
		}
	}
}

// A CALLER AT ITS OWN WORK IS SHOWN WORKING FOR NOBODY, whoever's words came with that work (ADR-0109): such a
// carrier names the agent itself, which is no colleague that it works for.
//
// Mutation: show the seat that a meet's carrier names, whoever's it is.
func TestAMeetsCallerAtItsOwnWorkIsShownWorkingForNobody(t *testing.T) {
	t.Parallel()
	for whom, want := range map[string]string{"lead": "", "founder": "founder"} {
		m := meet.Meet{Caller: meet.Caller{Seat: "lead"}, WorkingFor: types.WithWords(nil, whom, types.WordsUntold)}
		if got := meetRow(m).Caller.WorksFor; got != want {
			t.Errorf("lead, whose work names %s, is shown working for %q, want %q", whom, got, want)
		}
	}
}
