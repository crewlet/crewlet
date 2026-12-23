package engine

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
)

// The alarm names the stream that lacks the most, whatever order they come in, and clears
// with the last one.
func TestTheShortCopyAlarmNamesTheStreamMissingTheMost(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	var out statelog.Reading
	shortCopies([]shortcopy.Short{
		{Stream: "A", Member: "node-b", Missing: 3, Since: now.Add(-time.Hour)},
		{Stream: "B", Member: "node-c", Missing: 69, Since: now.Add(-2 * time.Minute)},
		{Stream: "C", Member: "node-b", Missing: 5, Since: now.Add(-time.Minute)},
	}, now, &out)
	if out.ShortCopies != 3 || out.ShortCopyStream != "B" || out.ShortCopyMember != "node-c" ||
		out.ShortCopyMissing != 69 || out.ShortCopyFor != 2*time.Minute {
		t.Errorf("the reading is %d stream(s), %s lacks %d that %s holds, for %s; want 3, B, 69, node-c, 2m",
			out.ShortCopies, out.ShortCopyStream, out.ShortCopyMissing, out.ShortCopyMember, out.ShortCopyFor)
	}
	var none statelog.Reading
	shortCopies(nil, now, &none)
	for _, alarm := range statelog.Evaluate(none) {
		if alarm.Kind == statelog.KindStreamCopyShort {
			t.Errorf("no short copy raised %s: %s", alarm.Kind, alarm.Detail)
		}
	}
}
