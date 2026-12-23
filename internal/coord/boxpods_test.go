package coord_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
)

// A QUOTA THAT GIVES NOTHING IS FULL, as one with all of it taken is: the next box is
// refused at either. One lowered under what is taken is full, and no more than full.
//
// Mutations, each red: say one that gives nothing is free; let what is taken pass the
// whole.
func TestAQuotaThatGivesNothingIsFull(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		taken coord.QuotaTaken
		want  float64
	}{
		"gives nothing":              {coord.QuotaTaken{}, 1},
		"none taken":                 {coord.QuotaTaken{Hard: 4}, 0},
		"half taken":                 {coord.QuotaTaken{Used: 2, Hard: 4}, 0.5},
		"all taken":                  {coord.QuotaTaken{Used: 4, Hard: 4}, 1},
		"lowered under what is open": {coord.QuotaTaken{Used: 6, Hard: 4}, 1},
	} {
		if got := tc.taken.Share(); got != tc.want {
			t.Errorf("%s: %v of it is taken, want %v", name, got, tc.want)
		}
	}
}
