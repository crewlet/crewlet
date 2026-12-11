package sandbox

import (
	"testing"
)

// A PARK ON A CALL NAMES ITS CALL AND ASKS NOTHING ELSE. Recorded beside
// whatever its job asked, it names the tool and the call's place, and never a
// question, an audience or a run of its own; its mark as the job's ask is
// written by the park alone, never asked for.
//
// Mutation: drop the call's own checks (validate answering nothing), and a
// park naming no call is recorded; accept the mark from an ask, and a run may
// ask the engine to answer it as its calls'.
func TestAParkOnACallNamesItsCallAndAsksNothingElse(t *testing.T) {
	t.Parallel()
	if err := (Ask{Call: &CallWait{Tool: "delegate", Seq: 1}}).Validate(); err != nil {
		t.Errorf("a park on a call was refused: %v", err)
	}
	for name, ask := range map[string]Ask{
		"no tool":        {Call: &CallWait{Seq: 1}},
		"no place":       {Call: &CallWait{Tool: "delegate"}},
		"a run beside":   {Call: &CallWait{Tool: "delegate", Seq: 1}, Wait: &RunWait{Turn: "t2", Seat: "swe"}},
		"a question":     {Call: &CallWait{Tool: "delegate", Seq: 1}, Question: "Which?", To: "requester"},
		"marked its ask": {Call: &CallWait{Tool: "delegate", Seq: 1, Ask: true}},
	} {
		if err := ask.Validate(); err == nil {
			t.Errorf("%s: the ask was recorded", name)
		}
	}
}

// A RUN WAITS ON A PERSON ONLY WHERE NOBODY BUT A PERSON CARRIES IT ON: a
// question put to people does, a park on the run's own calls or on another run
// does not, nor does any status outside [Awaiting].
//
// Mutation: drop the engine's own asks, and the call park reads as a person's.
func TestARunWaitsOnAPersonOnlyForAPersonsAnswer(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		run  PendingRun
		want bool
	}{
		"a question put to people": {PendingRun{Status: StatusAwaiting}, true},
		"a reseeded question":      {PendingRun{Status: StatusReseed}, true},
		"a park on its own calls":  {PendingRun{Status: StatusAwaiting, ParkedCalls: []CallWait{{Tool: "deploy", Ask: true}}}, false},
		"a park on another run":    {PendingRun{Status: StatusAwaiting, WaitsFor: &RunWait{Turn: "other"}}, false},
		"a run working in its box": {PendingRun{Status: StatusRunning}, false},
		"an answered run's resume": {PendingRun{Status: StatusAnswered}, false},
	} {
		if got := c.run.WaitsOnPerson(); got != c.want {
			t.Errorf("%s: WaitsOnPerson = %v, want %v", name, got, c.want)
		}
	}
}
