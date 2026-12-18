package config

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// A HELD RUN IS ALWAYS CHECKED: an interval under a minute or past a day is
// refused where it is written, a seat's and the company's alike, 0 with it,
// since 0 reads as "never" and a hold nobody checks is one a hung command keeps
// open for good. The schema states the same bounds, and a company that says
// nothing gets two hours.
//
// Mutations, each red: let 0 load, or a week; drop a schema's minimum or
// maximum; answer 0 for unset.
func TestAHeldRunIsAlwaysChecked(t *testing.T) {
	t.Parallel()
	const company = "name: Acme\nproviders:\n  sandbox:\n    fake: true\n"
	for _, c := range []struct{ doc, path, def, field string }{
		{company + "    default_hold_check_seconds: %d\n", "providers.sandbox.default_hold_check_seconds",
			"SandboxProvider", "default_hold_check_seconds"},
		{company + "roles:\n  - name: SWE\n    sandbox:\n      hold_check_seconds: %d\n",
			"roles[0].sandbox.hold_check_seconds", "RoleSandbox", "hold_check_seconds"},
	} {
		for _, n := range []int{MinHoldCheckSeconds, MaxHoldCheckSeconds} {
			if _, err := ParseCompany(fmt.Appendf(nil, c.doc, n)); err != nil {
				t.Errorf("%s of %d is refused: %v", c.path, n, err)
			}
		}
		for _, n := range []int{-1, 0, MinHoldCheckSeconds - 1, MaxHoldCheckSeconds + 1, 10_000_000_000} {
			if err := rejects(t, fmt.Sprintf(c.doc, n), c.path); !errors.Is(err, ErrOutOfRange) {
				t.Errorf("%s of %d is refused as %v, want out of range", c.path, n, err)
			}
		}
		defs, _ := schemaDoc(t, TierCompany)["$defs"].(map[string]any)
		d, _ := defs[c.def].(map[string]any)
		props, _ := d["properties"].(map[string]any)
		prop, _ := props[c.field].(map[string]any)
		if got, ok := prop["minimum"].(float64); !ok || got != MinHoldCheckSeconds {
			t.Errorf("%s's schema minimum is %v, want %d", c.path, prop["minimum"], MinHoldCheckSeconds)
		}
		if got, ok := prop["maximum"].(float64); !ok || got != MaxHoldCheckSeconds {
			t.Errorf("%s's schema maximum is %v, want %d", c.path, prop["maximum"], MaxHoldCheckSeconds)
		}
	}
	set := 900
	for name, c := range map[string]struct {
		sandbox *SandboxProvider
		want    time.Duration
	}{
		"no catalogue": {nil, 2 * time.Hour},
		"unset":        {&SandboxProvider{}, 2 * time.Hour},
		"set":          {&SandboxProvider{DefaultHoldCheckSeconds: &set}, 15 * time.Minute},
	} {
		if got := c.sandbox.HoldCheck(); got != c.want {
			t.Errorf("%s: a held run is checked every %s, want %s", name, got, c.want)
		}
	}
}
