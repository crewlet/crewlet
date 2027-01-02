package queries

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/engine"
)

// FleetGrowthLook is what it comes to for the company's data to be kept on three servers in place of one, and the last growth that somebody
// asked for, nil for none — see [engine.FleetGrowing].
type FleetGrowthLook interface {
	Last(ctx context.Context) (*engine.FleetGrowthView, error)
	Look(ctx context.Context, ask engine.FleetGrowthAsk) (engine.FleetGrowthSaid, error)
}

// fleetGrowth answers `fleet_growth`: what comes of [FleetGrowthAskOf] p.
func (s Sources) fleetGrowth(ctx context.Context, p Params) (any, error) {
	ask, err := FleetGrowthAskOf(p)
	if err != nil {
		return nil, err
	}
	says, err := s.FleetGrowth.Look(ctx, ask)
	if errors.Is(err, engine.ErrInvalidFleetGrowing) {
		return nil, fmt.Errorf("%w: %w", ErrBadParams, err)
	}
	return says, err
}

// FleetGrowthAskOf is the growth that p asks about: the company's data on the nodes of `with=` beside the one that keeps it, where the three reach
// each other at `port=`, and a node that `addresses=` names, as `<node>=<address>`, at that address. The request that begins one is read by it too.
func FleetGrowthAskOf(p Params) (engine.FleetGrowthAsk, error) {
	ask := engine.FleetGrowthAsk{With: splitList(p.String("with"))}
	if p.Has("port") {
		port, whole := p.WholeInt("port")
		if !whole || port < 1 || port > maxPort {
			return ask, badParams("port", p.String("port"), []string{fmt.Sprintf("a whole number from 1 to %d", maxPort)})
		}
		ask.Port = int(port)
	}
	for _, one := range splitList(p.String("addresses")) {
		node, address, _ := strings.Cut(one, "=")
		if node == "" || address == "" || ask.Addresses[node] != "" {
			return ask, badParams("addresses", one, []string{"`<node>=<address>` for each node that you name an address of, once"})
		}
		if ask.Addresses == nil {
			ask.Addresses = map[string]string{}
		}
		ask.Addresses[node] = address
	}
	return ask, nil
}

// maxPort is the highest port there is.
const maxPort = 1<<16 - 1
