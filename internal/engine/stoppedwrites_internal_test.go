package engine

import (
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// THE ALARM NAMES WHAT COSTS THE MOST: a stream nobody else writes before one whose other
// copies go on, whatever their order, and a wider stop before both.
//
// Mutations: name the first; put a stream of one copy before the whole broker.
func TestTheStoppedWritesAlarmNamesWhatCostsTheMost(t *testing.T) {
	t.Parallel()
	copied := stoppedwrites.Stop{Scope: stoppedwrites.Stream, Stream: "A", Copies: 3}
	alone := stoppedwrites.Stop{Scope: stoppedwrites.Stream, Stream: "B", Copies: 1}
	var out statelog.Reading
	stoppedWrites([]stoppedwrites.Stop{copied, alone}, &out)
	if out.StoppedWrites != 2 || out.StoppedWritesStream != "B" || out.StoppedWritesCopies != 1 || out.StoppedWritesAll {
		t.Errorf("of a copied stream and a lone one it reads %d, %q of %d copies, all %t; want 2, B, 1, false",
			out.StoppedWrites, out.StoppedWritesStream, out.StoppedWritesCopies, out.StoppedWritesAll)
	}
	out = statelog.Reading{}
	stoppedWrites([]stoppedwrites.Stop{{Scope: stoppedwrites.Broker}, alone}, &out)
	if !out.StoppedWritesAll || out.StoppedWritesStream != "" {
		t.Errorf("of the whole broker and a stream it reads all %t, %q; want the broker", out.StoppedWritesAll,
			out.StoppedWritesStream)
	}
	var none statelog.Reading
	stoppedWrites(nil, &none)
	for _, alarm := range statelog.Evaluate(none) {
		if alarm.Kind == statelog.KindStreamWritesStopped {
			t.Errorf("nothing stopped raised %s: %s", alarm.Kind, alarm.Detail)
		}
	}
}
