package gitlettest

import (
	"context"
	"testing"

	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/nodememory"
	"github.com/crewlet/crewlet/internal/statelog"
)

// The package's own tests hold its setup helpers to the outcomes statelog
// answers (pending_test.go), and its sender of engine writes to the one answer it
// waits out (unserved_test.go).
var (
	NewCase   = newCase
	PushEach  = pushEach
	BulkPacks = bulkPacks
	SendWrite = sendWrite
)

// MustLand is mustLand, the sender the suite's cases land a write through.
func (c *Case) MustLand(w gitlet.EngineWrite) gitlet.EngineWriteResult {
	c.T.Helper()
	return c.mustLand(w)
}

// Gesture is gesture with the store's own publication handed in.
func (d *DataNode) Gesture(t testing.TB, node string,
	op func(*gitlet.Store, context.Context, gitlet.Actor, string, string, ...statelog.Position) (statelog.Result, error),
	name string) statelog.Position {

	t.Helper()
	return d.gesture(t, node, op, name)
}

// NodeMemory is what a suite node declares unless its case says otherwise.
const NodeMemory = nodeMemory

// PoolMemory is the memory g's running incarnation's pool sized its lanes by.
func PoolMemory(g *GitletNode) nodememory.Memory {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.cur.pool.Memory()
}
