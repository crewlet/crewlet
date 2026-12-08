package config

import (
	"errors"
	"fmt"
	"math"
	"testing"
)

// A ROUND CAP HAS NO CEILING OF CREWLET'S, a seat's and the company's default
// alike: a cap is the company's choice over the harness's own judgment, and
// what a capped run keeps in its box is the same size whatever the cap
// (internal/sandbox/executor's kept counters). 0 (uncapped) and any positive
// cap load, the largest an int32 holds included; only a negative one is
// refused, naming the field.
//
// Mutation: refuse a cap past any bound, or let a negative one load, and a row
// goes red.
func TestARoundCapHasNoCeilingOfCrewlets(t *testing.T) {
	t.Parallel()
	company := func(n int) string {
		return fmt.Sprintf("name: Acme\nproviders:\n  sandbox:\n    fake: true\n    default_max_turns: %d\n", n)
	}
	seat := func(n int) string {
		return fmt.Sprintf("name: Acme\nproviders:\n  sandbox:\n    fake: true\nroles:\n  - name: SWE\n"+
			"    sandbox:\n      max_turns: %d\n", n)
	}
	for _, c := range []struct {
		name string
		doc  func(int) string
		path string
	}{{"the company's default", company, "providers.sandbox.default_max_turns"},
		{"a seat's cap", seat, "roles[0].sandbox.max_turns"}} {
		for _, n := range []int{0, 1000, 1001, math.MaxInt32} {
			if _, err := ParseCompany([]byte(c.doc(n))); err != nil {
				t.Errorf("%s of %d is refused: %v", c.name, n, err)
			}
		}
		if err := rejects(t, c.doc(-1), c.path); !errors.Is(err, ErrOutOfRange) {
			t.Errorf("%s of -1 is refused as %v, want out of range", c.name, err)
		}
	}
}

// THE ROUND CAPS' SCHEMA STATES NO CEILING, only that a cap is not negative,
// so an editor accepts every cap the engine loads.
//
// Mutation: give either tag a max, or drop its min, and its arm goes red.
func TestTheRoundCapsSchemaStatesNoCeiling(t *testing.T) {
	t.Parallel()
	defs, _ := schemaDoc(t, TierCompany)["$defs"].(map[string]any)
	for def, field := range map[string]string{"SandboxProvider": "default_max_turns", "RoleSandbox": "max_turns"} {
		d, _ := defs[def].(map[string]any)
		props, _ := d["properties"].(map[string]any)
		prop, _ := props[field].(map[string]any)
		if got, ok := prop["maximum"]; ok {
			t.Errorf("%s.%s's schema states a maximum of %v", def, field, got)
		}
		if got, ok := prop["minimum"].(float64); !ok || got != 0 {
			t.Errorf("%s.%s's schema minimum is %v, want 0", def, field, prop["minimum"])
		}
	}
}
