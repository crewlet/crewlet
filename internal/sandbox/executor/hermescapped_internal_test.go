package executor

import (
	"os"
	"path/filepath"
	"testing"
)

// A CAPPED HERMES RUN IS CAPPED THOUGH IT DELEGATED: the rounds its record holds
// are its main agent's, and a delegate's turn neither counts among them nor
// starts them again. Two delegates that met their own limit cap nothing.
//
// Mutation, red: count a sub-agent's turns as the main agent's.
func TestAHermesRunIsCappedByItsMainAgentsTurn(t *testing.T) {
	t.Parallel()
	for name, capped := range map[string]bool{"two": false, "capped": true, "childcapped": false} {
		raw, err := os.ReadFile(filepath.Join("testdata", "subagents", "hermes-0.23.3", name+".jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if res := (Hermes{}).Parse(raw); res.RoundCapped != capped {
			t.Errorf("%s reads as capped %v (%s), want %v", name, res.RoundCapped, res.Error, capped)
		}
	}
}
