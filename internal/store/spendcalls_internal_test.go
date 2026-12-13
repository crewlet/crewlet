package store

import (
	"reflect"
	"testing"
)

// A SPEND ROW COUNTS ITS PROVIDER CALLS: a phase its rounds where it lists
// them, its rounds_used where it does not, and one where neither says; an
// executor's own record NONE, since its run's calls are its launches'; a
// collected launch its harness's own turns as reported, and one where the harness
// reported none, filed as the executor's phase under the round that launched
// it — and an auxiliary record counts the calls it coalesced, filed as the
// auxiliary phase with its purpose as the worker and its stage beside it.
func TestASpendRowCountsItsProviderCalls(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, eventType, payload string
		want                     Spend
	}{{
		name: "a phase's rounds", eventType: "agent_phase_completed",
		payload: `{"phase":"review","rounds":[{},{},{}],"rounds_used":9,"total_tokens":10}`,
		want:    Spend{Phase: "review", TotalTokens: 10, Calls: 3},
	}, {
		name: "a phase's rounds_used where it lists none", eventType: "agent_phase_completed",
		payload: `{"phase":"subagent","rounds_used":5}`,
		want:    Spend{Phase: "subagent", Calls: 5},
	}, {
		name: "an executor's own record", eventType: "agent_phase_completed",
		payload: `{"phase":"execute","rounds":[{}],"rounds_used":1,"harness_turns":4}`,
		want:    Spend{Phase: "execute", Calls: 0},
	}, {
		name: "a collected launch's own turns", eventType: "executor_collected",
		payload: `{"turn_id":"t-1","iteration":2,"launch_id":"job-1","model":"sonnet",` +
			`"provider_key":"plan","harness_turns":12,"input_tokens":30,"output_tokens":10,` +
			`"total_tokens":40,"cache_read_tokens":20,"cost_usd":0.4}`,
		want: Spend{Phase: "execute", TurnID: "t-1", Iteration: 2, Model: "sonnet",
			ProviderKey: "plan", InputTokens: 30, OutputTokens: 10, TotalTokens: 40,
			CacheReadTokens: 20, Calls: 12},
	}, {
		name: "a launch whose harness reported no turns", eventType: "executor_collected",
		payload: `{"total_tokens":40}`,
		want:    Spend{Phase: "execute", TotalTokens: 40, Calls: 1},
	}, {
		name: "a judge's single call", eventType: "agent_phase_completed",
		payload: `{"phase":"judge","host_phase":"execute"}`,
		want:    Spend{Phase: "judge", HostPhase: "execute", Calls: 1},
	}, {
		name: "an auxiliary record", eventType: "auxiliary_spend",
		payload: `{"stage":"reflection","purpose":"persist_decider","calls":7,` +
			`"turn_id":"t-1","model":"haiku","provider_key":"cheap","total_tokens":900,` +
			`"input_tokens":800,"output_tokens":100,"cache_read_tokens":300}`,
		want: Spend{Phase: "auxiliary", Worker: "persist_decider", Stage: "reflection",
			TurnID: "t-1", Model: "haiku", ProviderKey: "cheap", TotalTokens: 900,
			InputTokens: 800, OutputTokens: 100, CacheReadTokens: 300, Calls: 7},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := SpendFor(tc.eventType, []byte(tc.payload))
			if got == nil || !reflect.DeepEqual(*got, tc.want) {
				t.Errorf("spend = %+v, want %+v", got, tc.want)
			}
		})
	}
	if got := SpendFor("turn_completed", []byte(`{"total_tokens":5}`)); got != nil {
		t.Errorf("a record that is no call has spend %+v", got)
	}
}

// A RECORD'S CALLS ARE SHARED ACROSS ITS DAYS, never counted twice or lost:
// each day takes the charges it names while the record's own count lasts,
// oldest first, and the newest the rest; the days come out sorted, one entry
// a day, a day with no name or nothing to count dropped.
//
// Mutation: take each day's calls as named, and the days sum to 6 of 3 calls.
func TestASpendRecordsCallsAreSharedAcrossItsDays(t *testing.T) {
	t.Parallel()
	got := SpendFor("agent_phase_completed", []byte(`{"phase":"review","rounds":[{},{},{}],`+
		`"total_tokens":60,"spend_days":[`+
		`{"day":"2026-09-24","total_tokens":20,"calls":1},`+
		`{"day":"2026-09-23","total_tokens":30,"calls":4},`+
		`{"day":"","total_tokens":99,"calls":9},`+
		`{"day":"2026-09-23","total_tokens":10,"calls":1},`+
		`{"day":"2026-09-22"}]}`))
	want := []SpendDay{{Day: "2026-09-23", TotalTokens: 40, Calls: 3}, {Day: "2026-09-24", TotalTokens: 20}}
	if got == nil || !reflect.DeepEqual(got.Days, want) {
		t.Fatalf("days = %+v, want %+v", got, want)
	}
	if got := SpendFor("auxiliary_spend", []byte(`{"purpose":"title","total_tokens":5,`+
		`"spend_days":[{"day":"2026-09-23","total_tokens":5}]}`)); got == nil || got.Calls != 0 ||
		!reflect.DeepEqual(got.Days, []SpendDay{{Day: "2026-09-23", TotalTokens: 5}}) {
		t.Errorf("an earlier day's share of an auxiliary call = %+v, want its tokens and no call", got)
	}
}
