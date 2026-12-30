package engine

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/queue"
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
		{Stream: "B", Member: "node-c", Missing: 69, Since: now.Add(-2 * time.Minute), Whole: []string{"node-c"}, Alike: []string{"node-c", "node-d"}, Refill: "no room"},
		{Stream: "C", Member: "node-b", Missing: 5, Since: now.Add(-time.Minute)},
	}, now, &out)
	if out.ShortCopies != 3 || out.ShortCopyStream != "B" || out.ShortCopyMember != "node-c" ||
		out.ShortCopyMissing != 69 || out.ShortCopyFor != 2*time.Minute || out.ShortCopyRefill != "no room" ||
		!slices.Equal(out.ShortCopyWhole, []string{"node-c"}) || !slices.Equal(out.ShortCopyAlike, []string{"node-c", "node-d"}) {
		t.Errorf("the reading is %d stream(s), %s lacks %d that %s holds, for %s, %q, whole %v, alike %v; want 3, B, 69, node-c, 2m, no room, node-c, node-c and node-d",
			out.ShortCopies, out.ShortCopyStream, out.ShortCopyMissing, out.ShortCopyMember, out.ShortCopyFor, out.ShortCopyRefill, out.ShortCopyWhole, out.ShortCopyAlike)
	}
	// One that takes no writes meanwhile comes before all that do, whatever they lack.
	var halted statelog.Reading
	shortCopies([]shortcopy.Short{
		{Stream: "A", Member: "node-b", Missing: 3, Since: now},
		{Stream: "B", Member: "node-b", Missing: 5, Since: now, Halt: " while node-c can't be reached"},
		{Stream: "C", Member: "node-b", Missing: 7, Since: now, Halt: " while node-d can't be reached"},
		{Stream: "D", Member: "node-b", Missing: 69, Since: now},
	}, now, &halted)
	if halted.ShortCopies != 4 || halted.ShortCopyStream != "C" || halted.ShortCopyHalt != " while node-d can't be reached" {
		t.Errorf("of 4 streams, two of them halted, the reading names %s of %d, which takes no writes%s; want C, while node-d can't be reached",
			halted.ShortCopyStream, halted.ShortCopies, halted.ShortCopyHalt)
	}
	var none statelog.Reading
	shortCopies(nil, now, &none)
	for _, alarm := range statelog.Evaluate(none) {
		if alarm.Kind == statelog.KindStreamCopyShort {
			t.Errorf("no short copy raised %s: %s", alarm.Kind, alarm.Detail)
		}
	}
}

// A COPY THAT ONLY THE FILES TELL OF IS NAMED WITH ITS REASON: nothing was compared yet, so it
// lacks 0 by its counts, and the node has just started with it.
func TestTheAlarmOfACopyThatLostFilesNamesItAndSaysWhyItStays(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	lost := shortcopy.Short{Stream: "S", Since: now.Add(-time.Minute), Refill: "not refilled at this node's start: node-b is away"}
	for name, c := range map[string]struct {
		short []shortcopy.Short
		want  string
	}{
		"alone":                    {[]shortcopy.Short{lost}, "S lost files while this node was stopped, for 1m; not refilled at this node's start: node-b is away"},
		"before another like it":   {[]shortcopy.Short{lost, {Stream: "T", Since: now}}, "S lost files while this node was stopped, for 1m; not refilled"},
		"beside one that lacks 69": {[]shortcopy.Short{lost, {Stream: "T", Member: "node-b", Missing: 69, Since: now}}, "T lacks 69 that node-b holds"},
	} {
		var out statelog.Reading
		shortCopies(c.short, now, &out)
		said := ""
		for _, alarm := range statelog.Evaluate(out) {
			if alarm.Kind == statelog.KindStreamCopyShort {
				said = alarm.Detail
			}
		}
		if !strings.Contains(said, c.want) {
			t.Errorf("%s: the alarm says %q, want %q", name, said, c.want)
		}
	}
}

// saysOfCopies is a queue whose broker keeps old blocks of one copy and couldn't compare another.
type saysOfCopies struct {
	queue.EventQueue
	at time.Time
}

func (saysOfCopies) ShortCopies() []shortcopy.Short    { return nil }
func (saysOfCopies) RefillShortCopies(context.Context) {}
func (s saysOfCopies) CopiesSetAside() []shortcopy.SetAside {
	return []shortcopy.SetAside{{Stream: "S", Dir: "/x", Goes: s.at}, {Stream: "S", Dir: "/z"}}
}
func (saysOfCopies) LeaveFree(func() (int64, error)) {}
func (s saysOfCopies) LastWholeCopies() shortcopy.Kept {
	return shortcopy.Kept{Streams: 2, Bytes: 7, Dirs: []string{"/y"}, Goes: s.at, GivenUp: 1}
}
func (s saysOfCopies) UncomparedCopies() []shortcopy.Uncompared {
	return []shortcopy.Uncompared{{Stream: "T", Beside: "node-b", Since: s.at, Why: "why"}}
}

// THE REPORT SAYS WHAT THE BROKER KEEPS AND COULDN'T COMPARE, and nothing on a node whose queue is another's.
//
// Mutation: leave either out, or say another node than the one it is held beside.
func TestTheReportSaysWhatTheBrokerKeepsAndCouldNotCompare(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	want := statelog.BrokerCopies{
		SetAside:   []statelog.SetAsideReport{{Stream: "S", Dir: "/x", KeptUntil: &at}, {Stream: "S", Dir: "/z"}},
		Uncompared: []statelog.UncomparedReport{{Stream: "T", Beside: "node-b", Since: at, Why: "why"}},
		LastWhole:  &statelog.LastWholeReport{Streams: 2, Bytes: 7, Dirs: []string{"/y"}, KeptUntil: &at, GivenUp: 1},
	}
	if got := (&Engine{backends: &Backends{Queue: saysOfCopies{at: at}}}).brokerCopiesReport(); !reflect.DeepEqual(got, want) {
		t.Errorf("the report says %+v, want %+v", got, want)
	}
	if got := (&Engine{backends: &Backends{}}).brokerCopiesReport(); !reflect.DeepEqual(got, statelog.BrokerCopies{}) {
		t.Errorf("a node without a broker of its own says %+v", got)
	}
}

// The queue is asked through an interface it might stop satisfying, unnoticed.
var _ brokerCopies = (*jetstream.Queue)(nil)

// refilledQueue is a broker's queue that counts how often it is told to refill its short copies.
type refilledQueue struct {
	*jetstream.Queue
	told atomic.Int64
}

func (q *refilledQueue) RefillShortCopies(context.Context) { q.told.Add(1) }

// A START HAS THE BROKER REFILL ITS SHORT COPIES, once: nothing else does, so that a copy which lost
// messages would stay short for good.
//
// Mutation: leave it out of the start.
func TestAStartHasTheBrokerRefillItsShortCopies(t *testing.T) {
	t.Parallel()
	var broker *refilledQueue
	aRunningNodeBooted(t, nativeCleanupCompany, Options{}, nil, func(b *Backends) {
		broker = &refilledQueue{Queue: b.Queue.(*jetstream.Queue)}
		b.Queue = broker
	})
	if told := broker.told.Load(); told != 1 {
		t.Errorf("a start told the broker %d times to refill its short copies, want once", told)
	}
}
