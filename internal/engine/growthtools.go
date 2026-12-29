package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// What agents ask for at a module's app (ADR-0171), on this node: the lease an allowed act
// holds, and the card its question is drawn as.

// growthActClass is the lease class an applied growth act holds: one resource
// per ad account, app or team, so two allowed acts never apply on the same
// stale state ([growthActResource]).
const growthActClass coord.Class = "growth_act"

// growthActResource is the lease an act on resource holds, a connection
// and account: the SHA-256 of resource, of one width whatever the account.
// An account is what its integration's configuration accepts, and nothing
// reads the lease back by name (its release and its log line name resource
// itself), so no configuration's grammar is tied to what a lease's record
// holds (coord.MaxLeaseNameBytes).
func growthActResource(resource string) string {
	sum := sha256.Sum256([]byte(resource))
	return growthActClass.Resource(hex.EncodeToString(sum[:]))
}

const (
	// growthActLeaseTTL outlives everything an apply does under the lease,
	// which growth.ApplyBound cuts, by half a minute for the lease store's
	// clock and the release's round trip; it lapses an apply its node lost.
	growthActLeaseTTL = growth.ApplyBound + 30*time.Second
	// growthActWait is how long an apply waits for another on the same
	// target before the agent is told to call again.
	growthActWait = 30 * time.Second
)

// seatReads is what a connected module's pass shares with its access session
// for kind to offer; nil for a kind of the engine's own, whose session reads for
// itself. of is whose settings the reads are for.
func (e *Engine) seatReads(kind integration.Kind, of *config.Company) seataccess.PassReads {
	if kind.Valid() {
		return nil
	}
	reads, err := e.readsOf(string(kind), of)
	if err != nil {
		return nil
	}
	return reads
}

// GrowthCards words each held act's decision card.
func (e *Engine) GrowthCards() growthCards { return growthCards{engine: e} }

// growthCards is [mcpapi.GrowthCards] on this node.
type growthCards struct{ engine *Engine }

// Card is run's held act's card, as its module's tool draws it now; nil for a tool that
// draws none.
func (c growthCards) Card(ctx context.Context, run sandbox.PendingRun, args map[string]any) (*growth.Card, error) {
	held := run.HeldCall
	if held == nil {
		return nil, nil
	}
	card, err := c.engine.moduleCard(ctx, run.AgentHandle, held, args)
	if err != nil || card == nil {
		return nil, err
	}
	card.LapsesAt = held.LapsesAt.Shown()
	return card, nil
}

// runningConfig is the running document, empty before one applies.
func (e *Engine) runningConfig() *config.Company {
	if c := e.Company(); c != nil && c.Config != nil {
		return c.Config
	}
	return &config.Company{}
}

// growthLeases hold a growth act's lease across the fleet.
type growthLeases struct{ engine *Engine }

// Hold takes resource's lease, waiting up to [growthActWait] for another
// node's apply, and answers its release.
func (l growthLeases) Hold(ctx context.Context, resource string) (func(), error) {
	release, err := l.engine.holdShortLease(ctx, shortLease{resource: growthActResource(resource), on: resource,
		ttl: growthActLeaseTTL, wait: growthActWait})
	switch {
	case errors.Is(err, errLeaseHeld):
		return nil, fmt.Errorf("%w: engine: another act on %s is being applied", growth.ErrActHeld, resource)
	case err != nil:
		return nil, fmt.Errorf("engine: take %s's lease: %w", resource, err)
	}
	return release, nil
}
