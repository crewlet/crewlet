package config

import (
	"errors"
	"strings"
	"testing"
)

// A NODE'S KEPT-BOX BUDGET is 32 GiB unset, 0 where it keeps no box, and
// refused between them below the one box of the largest measured size it must
// hold, below zero, or past any disk. Mutation: drop the range check, default
// an unset budget to zero, or take 0 as unset, and a case goes red.
func TestTheKeptBoxBudgetIsHeldToItsRange(t *testing.T) {
	t.Parallel()
	path := Path{"providers", "sandbox", "local"}
	for name, tc := range map[string]struct {
		bytes   *int64
		refused bool
		want    int64
	}{
		"unset":          {want: DefaultKeptBoxesMaxBytes},
		"none kept":      {bytes: new(int64(0)), want: 0},
		"the least":      {bytes: new(MinKeptBoxesMaxBytes), want: MinKeptBoxesMaxBytes},
		"one byte short": {bytes: new(MinKeptBoxesMaxBytes - 1), refused: true},
		"below zero":     {bytes: new(int64(-1)), refused: true},
		"past any disk":  {bytes: new(maxKeptBoxesMaxBytes + 1), refused: true},
		"a 100 GiB disk": {bytes: new(int64(100 << 30)), want: 100 << 30},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := &LocalSandbox{KeptBoxesMaxBytes: tc.bytes}
			err := l.validate(path)
			if tc.refused {
				if !errors.Is(err, ErrOutOfRange) || !strings.Contains(err.Error(), "kept_boxes_max_bytes") {
					t.Fatalf("validate = %v, want kept_boxes_max_bytes refused as out of range", err)
				}
				return
			}
			if err != nil || l.KeptBoxesBudget() != tc.want {
				t.Fatalf("validate = %v, budget %d; want accepted at %d", err, l.KeptBoxesBudget(), tc.want)
			}
		})
	}
	// THE DEFAULT WRITTEN DOWN IS A BUDGET SOMEBODY SET, which an outage never passes; none
	// set is bounded by the disk alone then.
	written := &LocalSandbox{KeptBoxesMaxBytes: new(DefaultKeptBoxesMaxBytes)}
	if got := written.KeptBoxesOutageBudget(); got == nil || *got != DefaultKeptBoxesMaxBytes {
		t.Errorf("a budget set to the default is %v in an outage, want the same", got)
	}
	for name, unset := range map[string]*LocalSandbox{"unset": {}, "no local block": nil} {
		if got := unset.KeptBoxesOutageBudget(); got != nil {
			t.Errorf("%s: the budget is %d in an outage, want none", name, *got)
		}
	}
	if got := (*LocalSandbox)(nil).KeptBoxesBudget(); got != DefaultKeptBoxesMaxBytes {
		t.Errorf("a company with no local block keeps %d bytes, want the default", got)
	}
}
