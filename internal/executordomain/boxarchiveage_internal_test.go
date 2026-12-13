package executordomain

import (
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/store"
)

// boxAt applies p's record as the broker stamped it at.
func (e *estate) boxAt(p BoxArchive, at time.Time) {
	e.t.Helper()
	encoded := e.encode(ConversationSubject(p.Handle, p.ConversationKey, p.Turn), OpBoxArchive,
		seatScope(p.Handle), p)
	if _, n := e.applyStamped(OpBoxArchive, encoded, at); n == 0 {
		e.t.Fatalf("the box archive of turn %s wrote no row", p.Turn)
	}
}

// agedTurns is the turns of the archives the age sweep nominates at cutoff.
func (e *estate) agedTurns(cutoff time.Time) []string {
	e.t.Helper()
	rows, err := e.reader().AgedBoxArchives(e.t.Context(), cutoff, 10)
	if err != nil {
		e.t.Fatalf("AgedBoxArchives: %v", err)
	}
	var out []string
	for _, row := range rows {
		out = append(out, row.Turn)
	}
	return out
}

// sealedTurn captures a turn of ana's and answers it with its sealed box.
func sealedTurn(e *estate) (string, BoxArchive) {
	turn := newTurn()
	e.capture(capturing("ana", "chat:a", turn, 1, 1, 10, budget))
	return turn, sealed("ana", "chat:a", turn, 40, budget)
}

// A SEALED BOX AGES FROM THE LOG'S STAMP, WHATEVER ITS ATTACH SAYS: the box's
// first attach is the attaching node's clock, here a day behind, and a sweep
// judging it would release the archive a day before its box is seven days
// old. Aged from the broker instant of the record naming it, the archive is
// nominated only once the log's cutoff passes that instant (ADR-0210). The
// green half of the skewed-node pair (engine's
// TestASealedBoxIsAgedOnTheExecutorLogsClockWhateverTheNodeReads).
//
// Mutation: judge box_since in place of made_at, and this goes red.
func TestASealedBoxAgesFromTheLogsStampWhateverItsAttachSays(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	turn, p := sealedTurn(e)
	named := monday.Add(time.Hour)
	p.BoxSince = named.Add(-25 * time.Hour)
	e.boxAt(p, named)
	if got := e.agedTurns(named.Add(-time.Minute)); len(got) != 0 {
		t.Errorf("a minute before the log named it, the sweep nominated %v, which its box's attach "+
			"on a clock a day behind made look old", got)
	}
	if got := e.agedTurns(named.Add(time.Microsecond)); !slices.Equal(got, []string{turn}) {
		t.Errorf("past the instant the log named it, the sweep nominated %v, want %s", got, turn)
	}
}

// A SEALED BOX IS NEVER AGED EARLY ON THE BROKER'S NANOSECONDS: the stamp is
// stored floored to the microsecond, so a cutoff inside that microsecond but
// before the stamp passes nothing; at most a microsecond later it does.
//
// Mutation: compare at or before (<=), and this goes red.
func TestASealedBoxIsNeverAgedEarlyOnTheBrokersNanoseconds(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	turn, p := sealedTurn(e)
	named := monday.Add(time.Hour + 900*time.Nanosecond)
	e.boxAt(p, named)
	for _, cutoff := range []time.Time{named.Add(-500 * time.Nanosecond), named} {
		if got := e.agedTurns(cutoff); len(got) != 0 {
			t.Errorf("a cutoff of %s, not past the stamp %s, nominated %v", cutoff.Format(time.RFC3339Nano),
				named.Format(time.RFC3339Nano), got)
		}
	}
	if got := e.agedTurns(store.DecodeTime(store.EncodeTime(named)).Add(time.Microsecond)); !slices.Equal(got,
		[]string{turn}) {
		t.Errorf("a microsecond past the stamp the sweep nominated %v, want %s", got, turn)
	}
}

// A SECOND NAMING KEEPS THE FIRST'S STAMP: a seal named again for the same
// turn (a retried record) writes nothing, so a box sealed a day earlier is
// still aged from its first naming, never postponed by the retry.
//
// Mutation: let a conflicting naming overwrite made_at, and this goes red.
func TestASecondNamingKeepsTheFirstNamingsStamp(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	turn, p := sealedTurn(e)
	first := monday.Add(time.Hour)
	e.boxAt(p, first)
	again := p
	again.Object = keyAt(first.Add(24 * time.Hour)).String()
	encoded := e.encode(ConversationSubject(p.Handle, p.ConversationKey, p.Turn), OpBoxArchive,
		seatScope(p.Handle), again)
	e.applyStamped(OpBoxArchive, encoded, first.Add(24*time.Hour))
	if row, ok := e.archived("ana", turn); !ok || !row.MadeAt.Equal(first) {
		t.Fatalf("the archive after a second naming is %+v (%v), want it named at %s", row, ok, first)
	}
	if got := e.agedTurns(first.Add(time.Microsecond)); !slices.Equal(got, []string{turn}) {
		t.Errorf("past the first naming the sweep nominated %v, want %s", got, turn)
	}
}
