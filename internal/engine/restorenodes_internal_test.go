package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// NO BACKUP IS RESTORED UNDER AN ID THAT THE COMPANY'S LOGS HAVE EVICTED, as they do with a server that is removed: each drops what a node under it
// writes, and on a server alone nobody could have it back. It is refused with nothing written, and goes onto the same node under another id.
//
// Mutations: name nobody in the manifest; ask it of a node that isn't renamed alone.
func TestNoBackupIsRestoredUnderAnIDThatTheLogsEvicted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := mixedNode(t)
	if res, err := e.NodeGate().Evict(ctx, GateRequest{Node: "removed-node", OpID: statelog.NewOpID(time.Now(), "out"), By: gateOperator,
		Force: true}); err != nil || !res.Complete() {
		t.Fatalf("evict an absent node = %+v, %v, want every log to hold it", res, err)
	}
	dir, m := backUp(t, e)
	if !slices.Equal(m.Evicted, []string{"removed-node"}) {
		t.Fatalf("the manifest names %q as evicted, want removed-node", m.Evicted)
	}
	target := restoreTarget(t, *e.boot)
	e.Stop(context.Background())
	target.Node.ID = "removed-node"
	if _, err := Restore(ctx, target, RestoreOptions{From: dir, RenameNode: true}); !errors.Is(err, ErrRestoreTarget) ||
		!strings.Contains(err.Error(), "Set node.id to another one") {
		t.Errorf("under an evicted id: %v, want it refused, and to set another", err)
	}
	if left := storesHeld(target, m); len(left) > 0 {
		t.Errorf("the restore that was refused left %q on the node", left)
	}
	target.Node.ID = "new-node"
	if err := sameNode(target, m, true); err != nil {
		t.Errorf("under an id of its own: %v, want nothing against it", err)
	}
	m.NodeID = "removed-node" // As though it had been taken on that node.
	target.Node.ID = "removed-node"
	if err := sameNode(target, m, false); !errors.Is(err, ErrRestoreTarget) {
		t.Errorf("onto the evicted node itself: %v, want ErrRestoreTarget", err)
	}
}
