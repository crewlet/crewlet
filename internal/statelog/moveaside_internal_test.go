package statelog

import (
	"fmt"
	"strings"
	"testing"
)

// WHOEVER IS TOLD TO MOVE A DATABASE AWAY IS TOLD OF ITS `-wal`, in every alarm and every
// stop: one left behind belongs to the old file and corrupts the new one.
// The same sentence says what the move gives up, and where evicting the node does as well,
// what only that keeps.
//
// And that the node asks afterwards what the log lacks of those rows, or the question reads as a new fault.
//
// Mutations: say it in words of its own anywhere; offer the two as equal; leave out what is
// given up; leave out the question.
func TestEveryTextThatMovesADatabaseNamesItsWAL(t *testing.T) {
	t.Parallel()
	texts := map[string]string{"the undecided stops": keepPeers}
	for cause, said := range stopWords {
		texts["the stop "+string(cause)] = said[0] + " " + said[1]
	}
	for _, r := range table {
		texts["the alarm "+string(r.kind)] = r.remedy
	}
	for _, first := range []uint64{1, 5} {
		texts[fmt.Sprintf("the question about records left out, on a log from %d on", first)] = ReanchorInputs{FirstSeq: first}.orKeep("a backup")
	}
	named := 0
	for where, text := range texts {
		if strings.Contains(text, MoveAside) && !strings.Contains(text, AsksOnce) {
			t.Errorf("%s moves the database and not that the node then asks: %q", where, text)
		}
		named += strings.Count(text, MoveAside)
		if rest := strings.ReplaceAll(text, MoveAside, ""); strings.Contains(rest, "replicated database aside") {
			t.Errorf("%s moves the database and not its -wal: %q", where, text)
		}
		for sentence := range strings.SplitSeq(text, ". ") {
			if strings.Contains(sentence, MoveAside) && !strings.Contains(sentence, "give up") &&
				!strings.Contains(sentence, "gives") {
				t.Errorf("%s moves the database and not what that gives up: %q", where, sentence)
			}
		}
		if strings.Contains(strings.ReplaceAll(text, EvictOrMoveAside, ""), "readmit it") {
			t.Errorf("%s offers an eviction or a move without what the move gives up: %q", where, text)
		}
	}
	if named < 3 {
		t.Errorf("%d texts move a database aside, want log_truncated's two and the undecided stops'", named)
	}
}
