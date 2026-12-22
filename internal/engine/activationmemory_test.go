package engine_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/configplane"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/nodememory"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// A NODE THAT HAS RUN NO COMPANY IS REFUSED FOR ITS MEMORY AT THE ACTIVATION
// THAT BRINGS GITLET UP, AND THE REFUSAL IS NOT RETRIED. 1 GiB without seats
// cannot keep its background work's floor beside its lines and one transfer
// (docs/reference/memory.md's table), so the apply is config_apply_failed with
// ErrMaintenanceFloorShort, saying when it is made, and git is answered
// ErrCodeApplyFailed (503 config_apply_failed). Every attempt would size the
// same memory the same way, so the one refusal spends the epoch's attempts:
// the ticks after it rebuild nothing, and the fleet's row keeps the refusal.
//
// Mutations, each red: count the refusal as one attempt like any other (the
// next ticks apply again); drop maintenanceFits from limitMemory (the
// activation applies).
func TestAMemoryRefusalAtTheFirstActivationIsNotRetried(t *testing.T) {
	t.Parallel()
	gittest.RequireNode(t) // an activation hosts code on this node
	b := bootstrap(t, func(b *config.Bootstrap) {
		brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
		brokertest.GitletCacheIn(&b.Gitlet)
		b.Gitlet.MaxProcesses, b.Gitlet.MaxTransfers = 1, 1
		b.Node.Roles = []string{"data", "gitlet", "ingress", "workers"}
	})
	ctx := nodememory.Declare(t.Context(), nodememory.Fixed(1<<30))
	e := unconfiguredEngineIn(ctx, t, engine.Options{Bootstrap: b, GitHook: gitlettest.HookCommand(t)})
	p := planeFor(t, e)

	epoch := p.activate(t.Context(), t, logless+"code:\n  backend: gitlet\n")
	err := p.recon.Tick(t.Context())
	if !errors.Is(err, engine.ErrMaintenanceFloorShort) ||
		!strings.Contains(err.Error(), "at the activation that first sizes its lines") {
		t.Fatalf("the activation on 1 GiB answered %v, want %v saying it is refused at the activation",
			err, engine.ErrMaintenanceFloorShort)
	}
	if err := e.CodeUnserved(); !errors.Is(err, engine.ErrCodeApplyFailed) {
		t.Errorf("git on the refused node is answered %v, want %v", err, engine.ErrCodeApplyFailed)
	}
	for range configplane.MaxApplyAttempts {
		if err := p.recon.Tick(t.Context()); err != nil {
			t.Fatalf("a tick after the refusal answered %v, want nothing applied again", err)
		}
	}
	if len(p.applies) != 1 || p.applies[0].status != configplane.StatusError {
		t.Errorf("the ticks attempted %v, want the one refused attempt at epoch %d", p.applies, epoch)
	}
	row := p.fleetRow(t)
	if configplane.ApplyStatus(row.Status) != configplane.StatusError ||
		!strings.Contains(row.Error, "background work") {
		t.Errorf("the fleet's row is %+v, want the refusal", row)
	}
	if _, ok := e.GitletHost(); ok {
		t.Error("the refused activation left Gitlet built")
	}
}
