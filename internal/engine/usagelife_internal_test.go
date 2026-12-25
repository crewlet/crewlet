package engine

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/store"
)

// NO NODE CAN BE NAMED AS A LIFE OF ANOTHER'S FILE IS: its days would be taken for that
// node's own.
func TestNoNodeIDIsALifesName(t *testing.T) {
	t.Parallel()
	if life := store.NewUsageLife("node-a"); config.ValidNodeID(life) {
		t.Errorf("a node can run under %s, which names a life of node-a's file", life)
	}
}

// EVERY ROW A NODE WRITES SAYS WHICH START WROTE IT, from the first one on: a row that did
// not would count in the days of the start before.
//
// Mutation: take no start in [New], and the row is start 0's.
func TestEveryRowANodeWritesNamesItsStart(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	db := e.backends.Store
	if err := db.Events().Append(t.Context(), store.EventRecord{ID: uuid.NewString(),
		Type: "agent_started", Source: "test", Category: "agent", Time: time.Now().UTC(), Payload: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	var rows, first, last int64
	if err := db.SQL().QueryRowContext(t.Context(), `
		SELECT COUNT(*), MIN(usage_id), MAX(usage_id) FROM crewlet_events`).Scan(&rows, &first, &last); err != nil {
		t.Fatal(err)
	}
	if rows == 0 || first != 1 || last != 1 {
		t.Errorf("%d rows name the starts %d to %d, want each to name start 1", rows, first, last)
	}
	file, err := db.UsageFile(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(file.Lives) != 1 || file.Lives[0].Key != e.core.Load().nodeID {
		t.Errorf("the file's lives are %+v, want one under the node's own id", file.Lives)
	}
}
