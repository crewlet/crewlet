package engine

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/nodestart"
)

// boxOwners is whose boxes this node makes: fleet where every node reaches them
// ([fleetBoxOwner]), host on its own disk, nil for an engine alone on it.
type boxOwners struct {
	fleet string
	host  *hostEngine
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

// sayLeftBoxes says the boxes on this node's disk that nothing here removes
// ([sandbox.LeftBoxes]).
func (e *Engine) sayLeftBoxes(ctx context.Context, now time.Time) {
	e.boxesLeft.Say(ctx, e.sandboxManager(), now, e.boxOwner.host.isNew())
}
