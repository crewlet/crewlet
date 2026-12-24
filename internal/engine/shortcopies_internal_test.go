package engine

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
)

// The alarm names the stream that lacks the most, whatever order they come in, of those that
// take no writes where there are any, and clears with the last one.
func TestTheShortCopyAlarmNamesTheStreamMissingTheMost(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	var out statelog.Reading
	shortCopies([]shortcopy.Short{
		{Stream: "A", Member: "node-b", Missing: 3, Since: now.Add(-time.Hour), Refill: "node-c is away"},
		{Stream: "B", Member: "node-c", Missing: 69, Since: now.Add(-2 * time.Minute), Whole: []string{"node-c"}, Refill: "no room"},
		{Stream: "C", Member: "node-b", Missing: 5, Since: now.Add(-time.Minute)},
	}, now, &out)
	if out.ShortCopies != 3 || out.ShortCopyStream != "B" || out.ShortCopyMember != "node-c" ||
		out.ShortCopyMissing != 69 || out.ShortCopyFor != 2*time.Minute || out.ShortCopyRefill != "no room" ||
		!slices.Equal(out.ShortCopyWhole, []string{"node-c"}) {
		t.Errorf("the reading is %d stream(s), %s lacks %d that %s holds, for %s, %q, whole %v; want 3, B, 69, node-c, 2m, no room, node-c",
			out.ShortCopies, out.ShortCopyStream, out.ShortCopyMissing, out.ShortCopyMember, out.ShortCopyFor, out.ShortCopyRefill, out.ShortCopyWhole)
	}
	// One that takes no writes meanwhile comes before all that do, whatever they lack.
	var halted statelog.Reading
	shortCopies([]shortcopy.Short{
		{Stream: "A", Member: "node-b", Missing: 3, Since: now},
		{Stream: "B", Member: "node-b", Missing: 5, Since: now, Halted: true, Away: []string{"node-c"}},
		{Stream: "C", Member: "node-b", Missing: 7, Since: now, Halted: true, Away: []string{"node-d"}, Off: []string{"node-e"}},
		{Stream: "D", Member: "node-b", Missing: 69, Since: now},
	}, now, &halted)
	if halted.ShortCopies != 4 || halted.ShortCopyStream != "C" || !halted.ShortCopyHalted ||
		!slices.Equal(halted.ShortCopyAway, []string{"node-d"}) || !slices.Equal(halted.ShortCopyOff, []string{"node-e"}) {
		t.Errorf("of 4 streams, two of them halted, the reading names %s of %d, halted %t with %v away and %v off; want C, node-d and node-e",
			halted.ShortCopyStream, halted.ShortCopies, halted.ShortCopyHalted, halted.ShortCopyAway, halted.ShortCopyOff)
	}
	var none statelog.Reading
	shortCopies(nil, now, &none)
	for _, alarm := range statelog.Evaluate(none) {
		if alarm.Kind == statelog.KindStreamCopyShort {
			t.Errorf("no short copy raised %s: %s", alarm.Kind, alarm.Detail)
		}
	}
}

// The queue is asked through an interface it might stop satisfying, unnoticed.
var _ brokerCopies = (*jetstream.Queue)(nil)

// A node refills its short copies, and only past the gate a maintenance node stops at: a
// refill changes a stream's configuration, which a capacity operation is changing then.
func TestShortCopiesAreRefilledPastThePublishGateAlone(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("run.go")
	if err != nil {
		t.Fatal(err)
	}
	before, after, found := strings.Cut(string(src), "if !e.mode.Publishes() {")
	const start = "e.startCopyRefills(ctx)"
	if !found || strings.Contains(before, start) || strings.Count(after, start) != 1 {
		t.Errorf("run.go has the publish gate: %t; %s before it %d times and after it %d times, want 0 and 1", found, start,
			strings.Count(before, start), strings.Count(after, start))
	}
}
