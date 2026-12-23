package engine_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/store"
)

// A NODE THAT STARTS AGAIN SAYS WHAT CHANGED, in the event log the company reads: the
// whole node, stopped and started on its own directory with one setting of its file
// moved, before anybody has given it a company.
//
// Mutation: leave the comparison out of [engine.Engine.Start].
func TestANodeThatStartsAgainSaysWhatChanged(t *testing.T) {
	t.Parallel()
	b := bootstrap(t, func(b *config.Bootstrap) {
		brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
		b.Coordination.LeaseTTLSeconds = startedLeaseTTL.Seconds()
	})
	// saidBy is what the event log holds of what changed, once a node has started on b
	// with its log level at level.
	saidBy := func(level logging.Level) []string {
		again := *b
		again.Logging.Level = level
		e, err := engine.New(t.Context(), engine.Options{Bootstrap: &again})
		if err != nil {
			t.Fatalf("engine.New: %v", err)
		}
		defer e.Stop(context.WithoutCancel(t.Context()))
		if err := e.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		rows, err := e.Backends().Store.Events().List(t.Context(), store.ListQuery{FloorAt: time.Now(),
			Type: types.NodeChanged{}.EventType(), Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		var said []string
		for _, row := range rows {
			said = append(said, row.Summary)
		}
		return said
	}
	if got := saidBy("warn"); len(got) != 0 {
		t.Errorf("the first start says %q changed, want nothing: it has no start before it", got)
	}
	if got, want := saidBy("error"), []string{"`logging.level` went from warn to error"}; !slices.Equal(got, want) {
		t.Errorf("the second start's event log holds %q, want %q", got, want)
	}
}
