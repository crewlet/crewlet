package engine

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
)

// A COMPANY THAT RAN ON ONE NODE GOES ON ON AN EXTERNAL BROKER, THERE WITH A SECOND NODE: a backup of the node, restored
// with its Tier A naming that broker, starts on the rows it had, applies what is written from then on, and a node with an
// empty database reads all of it. It is the way that a member refused for a store from a time alone is sent.
//
// Mutation: have the restore leave out the identity log's stream.
func TestALoneNodesCompanyGoesOnOnAnExternalBroker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	alone := mixedNode(t)
	identity := iamdomain.Domain{}.Name()
	had := alone.core.Load().log.Domain(identity).runner.Committed()
	dir, _ := backUp(t, alone)
	target := restoreTarget(t, *alone.boot)
	alone.Stop(context.Background())

	srv := externaltest.Start(t, queue.MaxPayloadBytes)
	target.Stream = config.Stream{Type: config.StreamNATS, URL: srv.URL(), Token: externaltest.Token}
	target.Coordination.Type = config.CoordinationEmbeddedKV
	if _, err := Restore(ctx, target, RestoreOptions{From: dir}); err != nil {
		t.Fatalf("restore onto the external broker: %v", err)
	}
	moved, _ := bootNode(t, target, directoryConfig(t))
	if at := moved.core.Load().log.Domain(identity).runner.Committed(); at.Seq < had.Seq || had.Seq == 0 {
		t.Fatalf("it starts on the identity log at %+v, and stood at %+v", at, had)
	}
	applyIdentityRecord(t, moved)
	wrote := moved.core.Load().log.Domain(identity).runner.Committed()

	joins := *target
	joins.Node.ID, joins.Store.Path, joins.Store.ReplicatedPath = "second-node", filepath.Join(t.TempDir(), "crewlet.db"), ""
	SeedStore(t, &joins)
	second, _ := bootNode(t, &joins, directoryConfig(t))
	waitUntil(t, 2*time.Minute, "the second node to read what the first wrote", func() bool {
		at := second.core.Load().log.Domain(identity).runner.Committed()
		return at.Generation == wrote.Generation && at.Seq >= wrote.Seq
	})
}
