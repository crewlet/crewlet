package module

import (
	"testing"
	"time"
)

// WHAT GOES FIRST IS WHAT A COMPANY IS TOLD, wherever the file has it: the version of the
// module that answers it answers the later ones as well, or says them again.
func TestWhatRetiresFirstIsWhatAModuleSays(t *testing.T) {
	for name, c := range map[string]struct {
		says, what string
		day        time.Time
	}{
		"nothing": {"", "", time.Time{}},
		"one":     {"retires: {what: Tracker API v2, day: 2027-11-01}\n", "Tracker API v2", time.Date(2027, 11, 1, 0, 0, 0, 0, time.UTC)},
		"several": {"retires:\n  - {what: Tracker API v2, day: 2027-11-01}\n  - {what: Tracker hooks v1, day: 2027-03-31}\n" +
			"  - {what: Tracker files v1, day: 2028-01-01}\n", "Tracker hooks v1", time.Date(2027, 3, 31, 0, 0, 0, 0, time.UTC)},
	} {
		got, retires := mustParse(t, tracker(t, "category: work\n", "category: work\n"+c.says)).Retiring()
		if retires != (c.what != "") || got.What != c.what || !got.Day.Equal(c.day) {
			t.Errorf("%s: the first is %v (%t), want %s on %v", name, got, retires, c.what, c.day)
		}
	}
}
