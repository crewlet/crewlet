package sandbox

import (
	"encoding/json"
	"maps"
	"reflect"
	"strings"
	"testing"
)

// A JOB'S ROUND CAP SURVIVES A BUILD THAT DOES NOT KNOW IT. Mid-upgrade an
// older build rewrites the row whole on every step (an attach, a mark, a
// park), decoding the job's record into a struct with no such field and
// carrying unknown keys back verbatim in Extra (wirekeys.go). So the cap is a
// wire key of the record's own, `turn_cap`, which that build's rewrite writes
// back and this build's collection still holds the job to.
//
// Mutation: drop a key the reader does not know instead of keeping it in Extra
// (wirekeys.go), or write the cap under no wire key (`json:"-"`), and the
// rewritten row carries no cap.
func TestAJobsRoundCapSurvivesABuildThatDoesNotKnowIt(t *testing.T) {
	t.Parallel()
	run := PendingRun{TurnID: "t1", CommandID: "cmd-1",
		Launch: LaunchRecord{Model: "m", ProviderKey: "head", TurnCap: 7}}
	raw, err := json.Marshal(run.Launch)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"turn_cap":7`) {
		t.Fatalf("the job's record is written %s, with no cap under the key an older build carries", raw)
	}

	// THE OLDER BUILD'S DECODE AND ENCODE: this build's codec, declaring every
	// key of the record but the cap's, into a record that holds no cap.
	type plain LaunchRecord
	older := maps.Clone(wireKeys(reflect.TypeFor[LaunchRecord]()))
	delete(older, "turn_cap")
	var held plain
	extra, err := unmarshalCarrying(raw, &held, older)
	if err != nil {
		t.Fatal(err)
	}
	held.TurnCap = 0
	rewritten, err := marshalCarrying(held, older, extra)
	if err != nil {
		t.Fatal(err)
	}
	var back LaunchRecord
	if err := json.Unmarshal(rewritten, &back); err != nil {
		t.Fatal(err)
	}
	run.Launch = back
	if back.TurnCap != 7 || back.ProviderKey != "head" || run.Handle().TurnCap != 7 {
		t.Errorf("an older build's rewrite reads back as %+v (from %s), handle %+v; want the cap of 7",
			back, rewritten, run.Handle())
	}
}

// AN OLDER BUILD'S OWN LAUNCH HOLDS ITS JOB TO NO CAP OF THIS BUILD'S: its
// relaunch writes the job's record whole, with no `turn_cap`, so the job its
// row names reads 0 and its collection judges it by its harness's cap alone,
// never by a cap it was not handed.
//
// Mutation: have the handle default a record that names no cap to one, and
// the older launch's job is judged by a cap it was never handed.
func TestAnOlderBuildsRelaunchHoldsItsJobToNoCap(t *testing.T) {
	t.Parallel()
	// The row as an older build's relaunch leaves it: the record its launch
	// wrote, which names the model and entry and no cap.
	row := []byte(`{"turn_id":"t1","command_id":"cmd-2","launch_record":{"started_at":"2026-11-24T12:00:00Z",` +
		`"model":"m","provider_key":"head"}}`)
	var run PendingRun
	if err := json.Unmarshal(row, &run); err != nil {
		t.Fatal(err)
	}
	if run.Launch.TurnCap != 0 || run.Handle().TurnCap != 0 || run.Launch.ProviderKey != "head" {
		t.Errorf("an older build's relaunch reads as %+v, handle %+v; want its job's record and no cap",
			run.Launch, run.Handle())
	}
}

// WHAT A RUN'S END LETS PAST ITS CAP REACHES ITS COLLECTION OFF ITS ROW, for the job
// told to end alone: the next one of its turn is held to its cap from its first request.
//
// Mutations, each red: leave it off the handle; keep it on the row under no key; take it
// off another job's hold.
func TestARunToldToEndIsCollectedWithWhatItsEndLetsPastItsCap(t *testing.T) {
	t.Parallel()
	ended, _ := wantHold(t, RunHold{Launch: "job-1"}, HoldReport{Work: []HeldWork{subWork, otherSub, shellWork}}, 0,
		HoldStop, WhySpent)
	raw, err := json.Marshal(PendingRun{TurnID: "t1", LaunchID: "job-1", Hold: &ended, Launch: LaunchRecord{TurnCap: 3}})
	if err != nil {
		t.Fatal(err)
	}
	var run PendingRun
	if err := json.Unmarshal(raw, &run); err != nil {
		t.Fatal(err)
	}
	if h := run.Handle(); h.TurnCap != 3 || h.Straggling != 2*stragglerRequests {
		t.Errorf("the row %s is collected by %+v, want its cap and two requests for each of two sub-agents", raw, h)
	}
	run.LaunchID = "job-2"
	if h := run.Handle(); h.Straggling != 0 {
		t.Errorf("the turn's next job is let %d requests past its cap, want none", h.Straggling)
	}
}

// NO CAP IS PAST BY ANY COUNT, whatever is in flight or its end lets through, and a
// count within its cap by what its end lets through is no overrun.
//
// Mutation: take either allowance for a cap where there is none.
func TestARunWithNoCapIsNeverPastOne(t *testing.T) {
	t.Parallel()
	for _, count := range []RequestCount{{Requests: 9}, {Requests: 9, InFlight: 1}, {Requests: 9, Straggling: 2},
		{Requests: 9, InFlight: 1, Straggling: 2, Undecided: 4}, {Unjudgeable: true}} {
		if !count.Within(0) || count.Exceeds(0) || count.PastCap(0) {
			t.Errorf("%+v with no cap: within %v, exceeds %v, past %v; want within it", count, count.Within(0),
				count.Exceeds(0), count.PastCap(0))
		}
	}
	for made, past := range map[int]bool{3: false, 5: false, 6: true} {
		count := RequestCount{Requests: made, Straggling: 2}
		if count.Within(3) == past || count.Exceeds(3) != past || count.PastCap(3) != past {
			t.Errorf("%+v under a cap of 3: within %v, exceeds %v, past %v; want past: %v", count, count.Within(3),
				count.Exceeds(3), count.PastCap(3), past)
		}
	}
	if inFlight := (RequestCount{Requests: 6, InFlight: 1, Straggling: 2}); inFlight.Within(3) || inFlight.Exceeds(3) {
		t.Errorf("%+v under a cap of 3 is within it or exceeds it, want past it by the one in flight", inFlight)
	}
}
