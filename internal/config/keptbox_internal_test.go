package config

import (
	"errors"
	"strings"
	"testing"
)

// A NODE'S KEPT-BOX BUDGET is 32 GiB unset and refused below the one box of
// the largest measured size it must hold, or past any disk. Mutation: drop the
// range check, or default an unset budget to zero, and a case goes red.
func TestTheKeptBoxBudgetIsHeldToItsRange(t *testing.T) {
	t.Parallel()
	path := Path{"providers", "sandbox", "local"}
	for name, tc := range map[string]struct {
		bytes   int64
		refused bool
		want    int64
	}{
		"unset":          {want: DefaultKeptBoxBytes},
		"the least":      {bytes: MinKeptBoxBytes, want: MinKeptBoxBytes},
		"one byte short": {bytes: MinKeptBoxBytes - 1, refused: true},
		"past any disk":  {bytes: maxKeptBoxBytes + 1, refused: true},
		"a 100 GiB disk": {bytes: 100 << 30, want: 100 << 30},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := &LocalSandbox{KeptBoxBytes: tc.bytes}
			err := l.validate(path)
			if tc.refused {
				if !errors.Is(err, ErrOutOfRange) || !strings.Contains(err.Error(), "kept_box_bytes") {
					t.Fatalf("validate = %v, want kept_box_bytes refused as out of range", err)
				}
				return
			}
			if err != nil || l.KeptBoxes() != tc.want {
				t.Fatalf("validate = %v, budget %d; want accepted at %d", err, l.KeptBoxes(), tc.want)
			}
		})
	}
	if got := (*LocalSandbox)(nil).KeptBoxes(); got != DefaultKeptBoxBytes {
		t.Errorf("a company with no local block keeps %d bytes, want the default", got)
	}
}
