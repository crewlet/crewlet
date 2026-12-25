package statelog

import (
	"strings"
	"testing"
)

// WHOEVER IS TOLD TO MOVE A DATABASE AWAY IS TOLD OF ITS `-wal`, in every alarm and every
// stop: one left behind belongs to the old file and corrupts the new one.
// Where evicting the node does as well, it is told what only that keeps.
//
// Mutations: say it in words of its own anywhere; offer the two as equal.
func TestEveryTextThatMovesADatabaseNamesItsWAL(t *testing.T) {
	t.Parallel()
	texts := map[string]string{"the undecided stops": keepPeers}
	for cause, said := range stopWords {
		texts["the stop "+string(cause)] = said[0] + " " + said[1]
	}
	for _, r := range table {
		texts["the alarm "+string(r.kind)] = r.remedy
	}
	named := 0
	for where, text := range texts {
		named += strings.Count(text, MoveAside)
		if rest := strings.ReplaceAll(text, MoveAside, ""); strings.Contains(rest, "replicated database aside") {
			t.Errorf("%s moves the database and not its -wal: %q", where, text)
		}
		if strings.Contains(strings.ReplaceAll(text, EvictOrMoveAside, ""), "readmit it") {
			t.Errorf("%s offers an eviction or a move without what the move gives up: %q", where, text)
		}
	}
	if named < 3 {
		t.Errorf("%d texts move a database aside, want log_truncated's two and the undecided stops'", named)
	}
}
