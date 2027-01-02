package statelog_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT HIDES WHERE A NODE STANDS IS NAMED WITH WHAT ENDS IT, and no end is named that isn't one: a later gate by a node that counts where one
// node is hidden, the missing key, and nothing else where everybody is.
//
// Mutations, each red: promise a later gate where everybody is hidden; leave the key out.
func TestWhatHidesANodeSaysWhatEndsIt(t *testing.T) {
	t.Parallel()
	gate := func(seq uint64, node string, err error) statelog.UnreadGate {
		return statelog.UnreadGate{At: statelog.Position{Stream: "CREWLET_CHAT_LOG", Seq: seq}, Node: node, Err: err}
	}
	forged, unheld := errors.New("not signed by this fleet"), fmt.Errorf("sequence 7: %w", statelog.ErrRecordUnverified)
	for name, c := range map[string]struct {
		is         statelog.Hides
		said, ends string
	}{
		"one node, by a forged record": {is: statelog.Hides{By: statelog.UnreadGates{gate(7, "node-b", forged)}},
			said: `CREWLET_CHAT_LOG@0:7 (about "node-b") can't be read here`,
			ends: "It ends with a new eviction or readmission, under a fresh operation id, by a data node that no such record is about"},
		"one node, for want of a key": {is: statelog.Hides{By: statelog.UnreadGates{gate(7, "node-b", unheld)}},
			said: `CREWLET_CHAT_LOG@0:7 (about "node-b") can't be read here`,
			ends: "Put the key that is missing back into this node's `secrets.keys` and restart it. Otherwise it ends with a new eviction " +
				"or readmission, under a fresh operation id, by a data node that no such record is about"},
		"everybody": {is: statelog.Hides{By: statelog.UnreadGates{gate(7, "node-b", forged), gate(9, "", forged)}, Everybody: true},
			said: `CREWLET_CHAT_LOG@0:7 (about "node-b") and CREWLET_CHAT_LOG@0:9 (opens a generation) can't be read here`,
			ends: "Nothing ends that, no eviction and no re-anchor"},
		"everybody, for want of a key": {is: statelog.Hides{By: statelog.UnreadGates{gate(9, "", unheld)}, Everybody: true},
			said: "CREWLET_CHAT_LOG@0:9 (opens a generation) can't be read here",
			ends: "Put the key that is missing back into this node's `secrets.keys` and restart it. Otherwise nothing ends that, no eviction and no " +
				"re-anchor"},
	} {
		if said, ends := c.is.Said(), c.is.Ends(); said != c.said || ends != c.ends {
			t.Errorf("%s:\n got %q, %q\nwant %q, %q", name, said, ends, c.said, c.ends)
		}
	}
}
