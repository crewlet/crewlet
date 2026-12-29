package engine

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// A SERVER THAT IS TAKEN OUT FOR GOOD leaves behind what it had read, since its row of the register stays for life. The
// removal evicts it from every log, which ends the log's own refusal, and email is stopped for what the log lost before
// the next email is written.
//
// Mutation: ask no row of a node that was evicted.
func TestWhatARemovedServerHadReadStopsEmail(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNodeOf(t, emailSettingsDoc(50))
	b := benchOf(t, e)
	b.goesOn(1)
	lost := b.here()
	lost.Seq, lost.CheckpointStoredAt = lost.Seq+5, time.Now()
	b.reads("node-b", lost)

	if _, err := e.NodeRemovals().Remove(t.Context(), NodeRemovalAsk{Node: "node-b", WithoutRoles: true, WithoutCopies: true, By: ada}); err != nil {
		t.Fatalf("remove node-b: %v", err)
	}
	waitUntil(t, 20*time.Second, "node-b to be out", func() bool {
		all, err := e.NodeRemovals().All(t.Context())
		return err == nil && len(all) == 1 && all[0].Step == coord.RemovalOut
	})
	b.beat(false)
	if err := b.running.runner.Truncated(); err != nil {
		t.Fatalf("the premise: with node-b out the log itself is written again: %v", err)
	}
	if b.takes(2) {
		t.Fatal("with node-b out, an email was written before email was stopped")
	}
	b.beat(true)
	if stop := b.stop(); stop.By != engineActor {
		t.Fatalf("once node-b is out, email is stopped by %+v", stop)
	}
	b.goesOn(2)
	b.lift()
	b.leftAlone("once lifted, with node-b out")
}
