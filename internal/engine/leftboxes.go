package engine

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// The boxes on this node's own disk past the engine or the cell that made them
// (docs/concepts/code-sandbox.md, "A sandbox provider").

// boxOwners is whose boxes this node makes: fleet where every node reaches them
// ([fleetBoxOwner]), host on its own disk, nil for an engine alone on it. admit is
// asked of each one in the cluster ([sandbox.KubeBoxesOptions.Admit]).
type boxOwners struct {
	fleet string
	host  *hostEngine
	admit sandbox.Admit
}

// hostEngine is this engine among those that may share its host's box root, by the
// id its node keeps beside its store ([nodestart.Files.EngineID]), read once. NOT BY
// THE KEYRING as [fleetBoxOwner]: a key rotation would make strangers of the boxes
// made before it, and here no pod's own deadline ends them. Two nodes run off copies
// of one data directory are one engine by it, and each would end boxes only the
// other's records name: the deployment guide has the file deleted from a copy.
type hostEngine struct {
	node nodestart.Files

	mu    sync.Mutex
	known uuid.UUID
	drawn bool
}

// id is a [sandbox.EngineID]. An error is not kept: the next ask reads the file anew.
func (h *hostEngine) id() (uuid.UUID, error) {
	if h == nil {
		return uuid.Nil, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.known != uuid.Nil {
		return h.known, nil
	}
	id, drawn, err := h.node.EngineID()
	h.drawn = h.drawn || drawn
	if err == nil {
		h.known = id
	}
	return id, err
}

// isNew reports whether the id was drawn by this engine, its node's first start
// or the first beside a store directory that did not last.
func (h *hostEngine) isNew() bool {
	if _, err := h.id(); err != nil || h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.drawn
}

// boxStateDir is where c has its nodes keep boxes, "" for the default root.
func boxStateDir(c *config.Company) string {
	if spec := c.Providers.Sandbox; spec != nil && spec.Local != nil {
		return spec.Local.StateDir
	}
	return ""
}

// leftCells is a retired backend for each local cell that left boxes on this host
// and that nothing here reaches ([sandbox.LeftCells]).
func (e *Engine) leftCells(ctx context.Context, c *config.Company) (map[sandbox.Placement]sandbox.Provider, error) {
	opts := sandbox.LocalOptions{StateDir: boxStateDir(c), Engine: e.boxOwner.host.id}
	if spec := c.Providers.Sandbox; spec != nil {
		if spec.Fake {
			return nil, nil // Its boxes are the double's, and the host's disk is not its business.
		}
		if opts.HostGrace = spec.HostGrace(); spec.Local != nil {
			opts = localOptions(spec, e.resolver(), config.PlacementDirect, nil, e.boxOwner.host.id)
		}
	}
	return sandbox.LeftCells(ctx, opts, e.sandboxManager().Reaches)
}

// takeUpLeftBoxes has this node reach the boxes a local cell of its own left before a
// restart, as it reaches those of a cell an apply dropped. NEVER A REASON TO REFUSE A
// START OR A REVISION, which need none of them: it is said, and the node's sweep tries
// again ([Engine.tendHostBoxes]).
func (e *Engine) takeUpLeftBoxes(ctx context.Context, c *config.Company) {
	if err := e.tryLeftBoxes(ctx, c); err != nil {
		log.WarnContext(ctx, "sandbox_left_boxes_unread", "error", err.Error(), "detail",
			"boxes an earlier configuration left on this node may be neither ended nor removed; the next sweep tries again")
	}
}

// tryLeftBoxes gives those cells to the runtime this node has, or to one brought up for
// them alone; those that could be told, beside an error for the rest.
func (e *Engine) tryLeftBoxes(ctx context.Context, c *config.Company) error {
	cells, untold := e.leftCells(ctx, c)
	if len(cells) == 0 {
		return untold
	}
	if e.sandbox.Load() == nil {
		opts := sandbox.ManagerOptions{Retired: cells, Runners: sandboxRunners()}
		if spec := c.Providers.Sandbox; spec != nil {
			opts.HostGrace = spec.HostGrace()
		}
		var err error
		if opts.KeptBoxes, err = sandbox.NewKeptFiles(boxStateDir(c), e.boxOwner.host.id); err != nil {
			return err
		}
		var manager *sandbox.Manager
		if manager, err = sandbox.NewManager(opts); err != nil {
			return err
		}
		var started bool
		if started, err = e.startSandbox(ctx, manager); started || err != nil {
			return errors.Join(err, untold)
		}
	}
	// There is one, an apply's beside this sweep perhaps.
	e.sandbox.Load().coordinator.Retire(cells)
	return untold
}

// tendHostBoxes is the node's sweep of the boxes on its own disk: the cells whose boxes
// lie there are looked for again, what a crash left with no run and no check is removed,
// and what nothing here ends is said ([sandbox.LeftBoxes]).
func (e *Engine) tendHostBoxes(ctx context.Context, now time.Time) error {
	c := e.Company()
	if c == nil {
		return nil
	}
	err := e.tryLeftBoxes(ctx, c.Config)
	if manager := e.sandboxManager(); manager != nil {
		manager.ReapOrphans(ctx)
	}
	e.sayLeftBoxes(ctx, now)
	return errors.Join(err, ctx.Err())
}

// sayLeftBoxes says the boxes on this node's disk that nothing here removes
// ([sandbox.LeftBoxes]).
func (e *Engine) sayLeftBoxes(ctx context.Context, now time.Time) {
	e.boxesLeft.Say(ctx, e.sandboxManager(), now, e.boxOwner.host.isNew())
}
