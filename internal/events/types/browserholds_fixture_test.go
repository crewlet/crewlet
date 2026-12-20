package types

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
)

// browserHoldsFixture is the holds the dashboard's trace suites read, each a
// record of this package's type as its JSON carries it: written by `make
// browser-holds`, never beside the screen that draws it.
const browserHoldsFixture = "testdata/browser_holds.json"

// browserHoldRecords is one record of each way a person's hold ends, between
// them every value and every zero a hold's record means something by.
func browserHoldRecords() map[string]AgentTurnBrowserHeld {
	at := func(minute, second int) time.Time { return time.Date(2026, 12, 5, 14, minute, second, 0, time.UTC) }
	held := func(epoch int64, person string, from, to time.Time, by coord.BrowserControlEnd) AgentTurnBrowserHeld {
		return AgentTurnBrowserHeld{Agent: "agent-7", AgentHandle: "sre", RoleName: "Site Reliability Engineer",
			TurnID: "turn-1", WorkKey: "issue-4", LaunchID: "6f2d9c1e-4b7a-4e3f-8a5d-1c9e7b3f2a60", Epoch: epoch,
			Person: person, From: from, To: to, EndedBy: by, Origins: []string{},
			TabsOpened: []browser.ReportedTab{}, TabsClosed: []browser.ReportedTab{}}
	}
	// reported is h with its box's report, which says at least that one hub stated the hold.
	reported := func(h AgentTurnBrowserHeld) AgentTurnBrowserHeld {
		h.BoxReport, h.Hubs = true, 1
		return h
	}

	// EVERY FIELD SET: signed in and handed back with a note, the agent's two
	// calls refused and the one it was running stopped.
	handed := reported(held(3, "jane", at(5, 3), at(9, 12), coord.ControlHandedBack))
	handed.Result, handed.Note = browser.HandBackDone, "Signed in to the vendor console.\nThe invoice is under Billing."
	handed.ArmedAt, handed.AgentHeldOff, handed.ModelRefused, handed.Cut = at(5, 11), true, 2, true
	handed.Origins = []string{"https://vendor.example", "https://login.vendor.example:8443", "about:"}
	handed.TabsOpened = []browser.ReportedTab{{ID: "t2", Title: "Sign in", Origin: "https://login.vendor.example:8443"},
		{ID: "t3", Title: "", Origin: "about:"}}
	handed.TabsClosed = []browser.ReportedTab{{ID: "t2", Title: "Signed in", Origin: "https://login.vendor.example:8443"}}
	handed.TabsMore = 3
	handed.Latency = &HoldLatency{KeyToPaint: &LatencyMeasure{Samples: 41, P50MS: 120, P95MS: 180},
		Box: &LatencyMeasure{Samples: 1, P50MS: 90, P95MS: 90}}

	// THE BOX ALONE TIMED IT, and no tab opened or closed.
	couldnt := reported(held(4, "sam", at(12, 0), at(13, 20), coord.ControlHandedBack))
	couldnt.Result = browser.HandBackCouldnt
	couldnt.ArmedAt, couldnt.AgentHeldOff, couldnt.ModelRefused = at(12, 2), true, 1
	couldnt.Origins = []string{"https://vendor.example"}
	couldnt.Latency = &HoldLatency{Box: &LatencyMeasure{Samples: 12, P50MS: 98, P95MS: 142}}

	// ENDED BY THE NODE SERVING THE PERSON: no result, its note lost.
	untold := reported(held(5, "jane", at(14, 0), at(14, 30), coord.ControlHandedBack))
	untold.ArmedAt, untold.AgentHeldOff = at(14, 1), true

	// LET GO BEFORE THE BOX HELD THE AGENT OFF, which was there throughout.
	released := reported(held(6, "jane", at(16, 0), at(16, 2), coord.ControlReleased))
	released.AgentHeldOff = true

	// THE AGENT NOT THERE THROUGHOUT, the one call it was running stopped.
	lapsed := reported(held(7, "jane", at(17, 0), at(17, 40), coord.ControlLapsed))
	lapsed.ArmedAt, lapsed.Cut = at(17, 1), true

	// MORE TABS THAN THE REPORT HAD ROOM TO NAME.
	idle := reported(held(8, "jane", at(18, 0), at(23, 4), coord.ControlIdle))
	idle.ArmedAt, idle.AgentHeldOff, idle.TabsMore = at(18, 4), true, 21

	// THE BOX GONE WITH THE JOB: no report, and nothing said of the agent.
	jobEnded := held(9, "jane", at(25, 0), at(26, 0), coord.ControlJobEnded)

	revoked := held(10, "sam", at(27, 0), at(27, 30), coord.ControlRevoked)
	revoked.ArmedAt, revoked.AgentHeldOff = at(27, 1), true

	return map[string]AgentTurnBrowserHeld{"handed_back": handed, "handed_back_couldnt": couldnt,
		"handed_back_untold": untold, "released": released, "lapsed": lapsed, "idle": idle, "job_ended": jobEnded,
		"revoked": revoked}
}

// THE HOLDS THE DASHBOARD'S TRACE IS TESTED ON ARE THIS TYPE'S OWN JSON, so a
// field renamed, retyped or no longer sent fails here until the file is
// regenerated, and in the dashboard's suites until the trace's reader
// (dashboard/src/routes/live/trace/holds.ts) follows it.
//
// Mutations, each red: rename a key of the record; send armed_at's zero.
func TestTheBrowserHoldsFixtureIsTheRecordsOwnJSON(t *testing.T) {
	t.Parallel()
	got, err := json.MarshalIndent(browserHoldRecords(), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if os.Getenv("CREWLET_REGENERATE_BROWSER_HOLDS") == "1" {
		if err := os.MkdirAll(filepath.Dir(browserHoldsFixture), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(browserHoldsFixture, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(browserHoldsFixture)
	if err != nil {
		t.Fatalf("read %s: %v; `make browser-holds` writes it", browserHoldsFixture, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("a hold's record no longer matches %s. Run `make browser-holds`, read the diff, and follow it in "+
			"dashboard/src/routes/live/trace/holds.ts, whose suite loads this file.\n--- written now ---\n%s",
			browserHoldsFixture, got)
	}
}

// THE FIXTURE HOLDS EVERY WAY A HOLD ENDS AND EVERY FIELD OF ITS RECORD, so an
// end, a result or a field the engine gains is one the trace's suite must say
// something of.
//
// Mutations, each red: drop the revoked hold; leave the note off the hold
// handed back whole.
func TestTheBrowserHoldsFixtureHoldsEveryEndAndField(t *testing.T) {
	t.Parallel()
	records := browserHoldRecords()
	ended, said := map[coord.BrowserControlEnd]bool{}, map[browser.HandBackResult]bool{}
	for _, r := range records {
		ended[r.EndedBy], said[r.Result] = true, true
	}
	for _, by := range coord.BrowserControlEnds {
		if !ended[by] {
			t.Errorf("no hold in the fixture ended %s", by)
		}
	}
	for _, result := range browser.HandBackResults() {
		if !said[result] {
			t.Errorf("no hold in the fixture was handed back %s", result)
		}
	}
	keys := func(r any) []string {
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		body := map[string]json.RawMessage{}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		return slices.Sorted(maps.Keys(body))
	}
	if got, want := keys(records["handed_back"]), keys(filled(AgentTurnBrowserHeld{})); !slices.Equal(got, want) {
		t.Errorf("the hold handed back whole sends %v, want every field of the record, %v", got, want)
	}
}
