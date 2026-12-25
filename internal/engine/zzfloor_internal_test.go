package engine

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// TestZZFloor: an evicted node's floor at a later generation of the same log, whose own record a restore took.
func TestZZFloor(t *testing.T) {
	b, cfg := bootstrapOfB(t)
	e, _ := bootNode(t, &b, cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	mustEvict(t, e, "evict the peer", "op-gone", "node-gone")
	quietRetention(t, e)
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	if err := e.backends.Fleet.PutFloor(t.Context(), coord.TrimFloor{Domain: running.domain.Name(), Generation: 1, TrimTo: 1, Floor: 1,
		RemovedFrom: running.runner.StreamCreatedAt(), At: time.Now().UTC(), By: "node-gone"}); err != nil {
		t.Fatal(err)
	}
	e.core.Load().log.publishPositions(t.Context())
	_, err := writesProject(t, e, "op-p1", "PONE")
	t.Errorf("ZZ write beside the floor: %v", err)
	t.Errorf("ZZ stopped %v identity %v", running.runner.Stopped(), running.runner.StreamIdentity())
	view, err := e.ReanchorStatus(t.Context(), running.spec.Name)
	t.Errorf("ZZ status: case %q nothing %q err %v", view.Case, view.Refusal, err)
	plan, err := e.Reanchor(t.Context(), ReanchorRequest{Stream: running.spec.Name, By: reanchorOperator, Confirm: statelog.ConfirmationOf(view.CreatedAt)})
	t.Errorf("ZZ reanchor: %+v %v", plan, err)
	_, err = writesProject(t, e, "op-p2", "PTWO")
	t.Errorf("ZZ write after it: %v", err)
}
