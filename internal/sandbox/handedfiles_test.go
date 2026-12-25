package sandbox

import (
	"testing"
	"time"
)

// A VALUE A FILE HOLDS FOR GOOD IS NEVER GIVEN A LAPSE, and one recorded twice lapses at
// the later instant, whichever record is joined to the other: dropped sooner, a file
// still holding it reads as somebody's own.
//
// Mutation: take the later record's instant, or the earlier one, or let a lapse replace
// none, and a case goes red.
func TestAFilesValueLapsesAtTheLatestItWasRecordedWith(t *testing.T) {
	t.Parallel()
	soon := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	late := soon.Add(time.Hour)
	for name, tc := range map[string]struct {
		a, b time.Time
		good time.Time // the last instant it is still named at, zero for always
	}{
		"both lapse":        {soon, late, late.Add(handedLapse)},
		"one held for good": {time.Time{}, late, time.Time{}},
	} {
		for _, at := range [][2]time.Time{{tc.a, tc.b}, {tc.b, tc.a}} {
			var files HandedFiles
			files.wrote("~/.tool/token", "a-token\n", at[0])
			files.wrote(".tool/token", "a-token", at[1])
			if tc.good.IsZero() {
				files.drop(late.Add(1000 * time.Hour))
			} else {
				files.drop(tc.good)
			}
			if !files.names(".tool/token", "a-token") {
				t.Errorf("%s: recorded with %v, the file no longer names its value", name, at)
			}
			if tc.good.IsZero() {
				continue
			}
			if files.drop(tc.good.Add(time.Second)); len(files.Digests) != 0 {
				t.Errorf("%s: recorded with %v, the lapsed value is still named", name, at)
			}
		}
	}
}
