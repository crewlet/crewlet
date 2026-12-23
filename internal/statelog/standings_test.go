package statelog_test

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// gateLine is one gate record as a case writes it: who wrote it, in which generation, about
// whom, and whether it evicts or readmits.
type gateLine struct {
	writer string
	gen    uint32
	node   string
	evicts bool
}

func evictsNode(writer, node string) gateLine {
	return gateLine{writer: writer, gen: 1, node: node, evicts: true}
}

func readmitsNode(writer, node string) gateLine {
	return gateLine{writer: writer, gen: 1, node: node}
}

// gateLog is a log of those records, the first at 1, each stored a second after the one
// before ([reanchorLog.At]).
func gateLog(lines ...gateLine) *reanchorLog {
	log := newReanchorLog(nil)
	for i, l := range lines {
		log.put(probePrefix+".eviction."+l.node, fmt.Sprintf("op-%d", i),
			[]byte(fmt.Sprintf(`{"gen":%d,"writer":%q,"evicts":%t}`, l.gen, l.writer, l.evicts)))
	}
	return log
}

// rowsAt are rows whose checkpoint is generation 3 at seq, on the stream created at created,
// having read records stored up to newest seconds after the live one's creation.
func rowsAt(t *testing.T, seq uint64, created time.Time, newest int) store.ReplicatedHandle {
	t.Helper()
	_, estate := reanchorStore(t)
	seedCursor(t, estate, probeStream, statelog.Position{Stream: probeStream, Generation: 3, Seq: seq}, created)
	if err := estate.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE statelog_cursor SET newest_stored_at = ?`,
			store.EncodeTime(reanchorCreated.Add(time.Duration(newest)*time.Second)))
		return err
	}); err != nil {
		t.Fatalf("date the checkpoint: %v", err)
	}
	return estate
}

// said is the standing of node by the log, or that the rows answer.
func said(t *testing.T, s *statelog.Standings, node string) string {
	t.Helper()
	evicted, found, err := s.Evicted(t.Context(), node)
	if err != nil {
		t.Fatalf("Evicted(%s): %v", node, err)
	}
	since, err := s.EvictedAt(t.Context(), node)
	if err != nil || since.IsZero() == evicted {
		t.Fatalf("%s is evicted %v, since %v (%v)", node, evicted, since, err)
	}
	switch {
	case !found:
		return "the rows'"
	case evicted:
		return "evicted"
	}
	return "readmitted"
}

// THE ROWS ANSWER FOR A GATE THEY SETTLED, and the log for every other.
//
// The last record on a node's eviction subject can apply nowhere, its writer evicted before
// it or its generation abandoned. A node standing on the log dropped it, so taking the log's
// word there says of a counted node that it is out. A node a peer re-anchored past has read
// no such record, and must go by it: that is how it evicts the peer that evicted it first.
//
// Mutations: take the log's word though the rows read it; judge a gate read by its position
// alone; ask no reanchor; ask one of a log built again.
func TestTheRowsAnswerForAGateTheySettled(t *testing.T) {
	t.Parallel()
	live, deleted := reanchorCreated, reanchorCreated.Add(-time.Hour)
	mutual := []gateLine{evictsNode("node-a", "node-b"), evictsNode("node-b", "node-a")}
	abandoned := []gateLine{{writer: "node-b", gen: 2, node: "node-a", evicts: true}}
	for name, tc := range map[string]struct {
		lines     []gateLine
		rows      func(t *testing.T) store.ReplicatedHandle
		reanchors bool
		want      string
	}{
		"no rows": {lines: mutual, want: "evicted"},
		"rows that read it": {lines: mutual, want: "the rows'",
			rows: func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 2, live, 2) }},
		"rows a peer re-anchored past": {lines: mutual, want: "evicted",
			rows: func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 1, live, 1) }},
		"rows a restore put another record under": {lines: mutual, want: "evicted",
			rows: func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 2, live, 1) }},
		"a generation the rows abandoned, unread": {lines: abandoned, reanchors: true, want: "the rows'",
			rows: func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 0, live, 0) }},
		"the same number on a log built again": {lines: abandoned, reanchors: true, want: "evicted",
			rows: func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 0, deleted, 0) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var db statelog.ReadEstate
			if tc.rows != nil {
				estate := tc.rows(t)
				if db = estate; tc.reanchors {
					placeReanchor(t, estate, 3, 1, 0, statelog.Opener{})
				}
			}
			if got := said(t, standingsOn(t, evictingProbe{}, gateLog(tc.lines...), db), "node-a"); got != tc.want {
				t.Errorf("node-a's standing is %s, want %s", got, tc.want)
			}
		})
	}
}

// ON A LOG BUILT AGAIN, A GATE COUNTS WHERE ITS WRITER STOOD AS IT WROTE.
//
// A node left behind has no rows of that log, and every node on it dropped the gates evicted
// nodes wrote. The writer's standing AT the gate decides, not its last, and it chains: a void
// eviction puts nobody out, so what that node wrote next counts.
//
// Mutations: count every gate; judge a writer by its last standing; let an evicted node
// readmit itself; read in order a log that lost its beginning.
func TestAGateOnALogBuiltAgainCountsWhereItsWriterStood(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lines []gateLine
		trim  []uint64
		want  map[string]string
	}{
		"a pair": {
			lines: []gateLine{evictsNode("node-a", "node-b"), evictsNode("node-b", "node-a")},
			want:  map[string]string{"node-a": "the rows'", "node-b": "evicted"},
		},
		"a chain": {
			lines: []gateLine{evictsNode("node-a", "node-b"), evictsNode("node-b", "node-c"), evictsNode("node-c", "node-a")},
			want:  map[string]string{"node-a": "evicted", "node-b": "evicted", "node-c": "the rows'"},
		},
		"a writer taken back before it wrote": {
			lines: []gateLine{evictsNode("node-a", "node-b"), readmitsNode("node-a", "node-b"), evictsNode("node-b", "node-c")},
			want:  map[string]string{"node-b": "readmitted", "node-c": "evicted"},
		},
		"a writer evicted after it wrote": {
			lines: []gateLine{evictsNode("node-b", "node-c"), evictsNode("node-a", "node-b")},
			want:  map[string]string{"node-b": "evicted", "node-c": "evicted"},
		},
		"an evicted node taking itself back": {
			lines: []gateLine{evictsNode("node-a", "node-b"), readmitsNode("node-b", "node-b")},
			want:  map[string]string{"node-b": "evicted"},
		},
		"a log that lost its beginning": {
			lines: []gateLine{evictsNode("node-d", "node-a"), evictsNode("node-a", "node-b"), evictsNode("node-b", "node-c")},
			trim:  []uint64{1},
			want:  map[string]string{"node-b": "evicted", "node-c": "evicted"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			log := gateLog(tc.lines...)
			log.forget(tc.trim...)
			s := standingsOn(t, evictingProbe{}, log, rowsAt(t, 9, reanchorCreated.Add(-time.Hour), 9))
			for node, want := range tc.want {
				if got := said(t, s, node); got != want {
					t.Errorf("%s's standing is %s, want %s", node, got, want)
				}
			}
		})
	}
}
