package engine

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/runner"
)

// EVERY LEAD A NEXT TURN'S RUNNER WRITES REACHES ITS SANDBOX: sandboxSession
// hands each lead internal/agent/runner's testdata/next-turn-leads.json lists
// to the sandbox's field of the same name, so the leads the runner's case
// holds it to are the ones internal/sandbox's kept-box cases launch with.
//
// Mutation: drop a lead from sandboxSession's base continuation, and this goes
// red.
func TestEveryLeadANextTurnsRunnerWritesReachesItsSandbox(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../agent/runner/testdata/next-turn-leads.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Leads []string `json:"leads"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	in := runner.SessionContinuation{Basis: runner.SessionBasis{Base: &runner.BaseBasis{Turn: "t-0"}}}
	written := reflect.ValueOf(&in).Elem()
	leads := map[string]bool{}
	for _, c := range cases {
		for _, lead := range c.Leads {
			field := written.FieldByName(lead)
			if !field.IsValid() || field.Kind() != reflect.String {
				t.Fatalf("the file lists %q, which is no lead of the runner's continuation", lead)
			}
			field.SetString(lead + "'s words")
			leads[lead] = true
		}
	}
	out := sandboxSession(&in)
	if out == nil || !out.Base {
		t.Fatalf("the sandbox was handed %+v, want the base continued", out)
	}
	handed := reflect.ValueOf(out).Elem()
	for lead := range leads {
		if got := handed.FieldByName(lead); !got.IsValid() || got.String() != lead+"'s words" {
			t.Errorf("the sandbox was handed %s as %v, want the runner's %q", lead, got, lead+"'s words")
		}
	}
}
