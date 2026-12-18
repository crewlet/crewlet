package main

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"testing/synctest"
)

// EACH HARNESS REPORTS THE REQUESTS ITS RUN HAS LEFT, counted off the record
// the run is counted by: agy's main-loop requests its PreInvocation let
// through; Grok's daemon log lines past their size at the launch, each
// invocation once, a log the launch did not list read whole; Muse's traces
// and compactions' summaries past each record's lines at the launch, its
// sub-agents' among them. A run with no cap reports none.
//
// Mutations: agy's count one short; a Grok invocation counted twice, or a log
// read from its start; Muse's earlier lines counted, or its sub-agent not.
func TestEachHarnessReportsTheRequestsItsRunHasLeft(t *testing.T) {
	t.Parallel()
	trace := `{"payload_type":"runtime.session","payload":{"event":{"kind":"model_input_trace_recorded"}}}` + "\n"
	compaction := `{"payload_type":"runtime.session","payload":{"event":{"kind":"context_compaction_candidate",` +
		`"diagnostics":[{"reason":"summary_call_metrics","message":"{\"provider_calls\":2}"}]}}}` + "\n"
	usage := func(id string) string {
		return grokUsagePrefix + `{"usage":{"invocationId":"` + id + `","usage":{"inputTokens":9,"outputTokens":1}}}` + "\n"
	}
	for _, tc := range []struct {
		name string
		fire func(t *testing.T, ask stopAsk) // its Stop, after what the run made
		want *int
	}{
		{name: "agy", want: new(6), fire: func(t *testing.T, ask stopAsk) {
			f, stop, _ := agyStopBox(t, 7)
			f.stepCap, f.invocations = 10, filepath.Join(t.TempDir(), "invocations")
			for n := range 4 {
				pre, _ := json.Marshal(map[string]any{"hookEventName": "PreInvocation", "invocationNum": n})
				fireOn(t.Context(), agyHook, f, ask, string(pre), hookEnv)
			}
			fireOn(t.Context(), agyHook, f, ask, stop, hookEnv)
		}},
		{name: "grok", want: new(7), fire: func(t *testing.T, ask stopAsk) {
			b := newGrokBox(t)
			logs := t.TempDir()
			earlier := usage("old-1")
			write(t, filepath.Join(logs, "daemon-1.log"), earlier+usage("a")+"INFO unrelated \"invocationId\":\"c\"\n"+
				usage("a")+usage("b"))
			write(t, filepath.Join(logs, "daemon-2.log"), usage("d"))
			b.f.limit, b.f.daemonLogs, b.f.daemonStart = 10, logs, filepath.Join(t.TempDir(), "daemon-start")
			write(t, b.f.daemonStart, strconv.Itoa(len(earlier))+" daemon-1.log\n")
			b.fire(t.Context(), ask, b.stop)
		}},
		{name: "grok uncapped", fire: func(t *testing.T, ask stopAsk) {
			b := newGrokBox(t)
			b.fire(t.Context(), ask, b.stop)
		}},
		{name: "muse", want: new(6), fire: func(t *testing.T, ask stopAsk) {
			f := museStopBox(t)
			dir := t.TempDir()
			main := filepath.Join(dir, "session.jsonl")
			write(t, main, trace+trace+compaction)
			write(t, f.pointer, main+"\n1\n")
			child := filepath.Join(dir, "subagent", "c1", "session.jsonl")
			write(t, child, trace+trace)
			f.limit, f.children = 10, filepath.Join(dir, "children")
			write(t, f.children, "1 "+child+"\n")
			fireOn(t.Context(), museHook, f, ask, museStop, museHoldEnv)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"end","why":"chosen"}`)}}
				tc.fire(t, (&stopRig{}).ask(e))
				tries := e.all()
				if len(tries) != 1 {
					t.Fatalf("the Stop reported %d times, want once", len(tries))
				}
				if got := tries[0].report.RequestsLeft; !reflect.DeepEqual(got, tc.want) {
					t.Errorf("the report has %v requests left, want %v", leftOf(got), leftOf(tc.want))
				}
			})
		})
	}
}

// leftOf is what n points at, for a message.
func leftOf(n *int) any {
	if n == nil {
		return "none"
	}
	return *n
}
