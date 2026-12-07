package engine

import (
	"context"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A SEAT'S KUBERNETES BOXES ASK FOR WHAT ITS LAST BOXES USED (ADR-0194), kept
// per seat in the coordination store so every node asks the same size; a
// removed seat's record goes with it, so a handle used again starts at the
// default size.

// kubeUses is where the kubernetes backend keeps what each seat's boxes used:
// the fleet's store, nil on a node with none (which runs no box).
func (e *Engine) kubeUses() sandbox.KubeUses {
	if e.backends == nil || e.backends.Fleet == nil {
		return nil
	}
	return e.backends.Fleet
}

// clearRemovedBoxUses drops the box uses of every seat next no longer has;
// only the fleet's company clears.
func (e *Engine) clearRemovedBoxUses(ctx context.Context, next *Company) {
	if next == nil || next.Org == nil || e.backends == nil || e.backends.Fleet == nil {
		return
	}
	if err := e.fleetCompany(ctx, next); err != nil {
		return
	}
	all, err := e.backends.Fleet.ListSeatBoxUses(ctx)
	if err != nil {
		log.WarnContext(ctx, "box_uses_not_swept", "error", err.Error(),
			"detail", "a removed seat's box uses are dropped by the next apply")
		return
	}
	for _, u := range all {
		if next.Org.AgentSeatByID(u.Seat) != nil {
			continue
		}
		if err := e.backends.Fleet.DeleteSeatBoxUse(ctx, u.Seat); err != nil {
			log.WarnContext(ctx, "box_use_not_dropped", "seat", u.Seat.String(), "error", err.Error())
		}
	}
}
