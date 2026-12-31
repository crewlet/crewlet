package engine

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/fleetkeys"
)

// How long somebody who asks for another key waits at most for every node to have it, and how often they are asked meanwhile. Each reads
// the key as it is made, and says so within a second.
const (
	fleetKeysAsked = 5 * time.Second
	fleetKeysAgain = 250 * time.Millisecond
)

// FleetKeyring is the fleet's own keys for whoever asks how they stand, or for another one.
type FleetKeyring struct{ e *Engine }

// FleetKeyring is the fleet's own keys, nil where nothing gave this node any.
func (e *Engine) FleetKeyring() *FleetKeyring {
	if e.backends == nil || e.backends.Keys == nil {
		return nil
	}
	return &FleetKeyring{e}
}

// Stands is how they stand, as this node read them last.
func (k *FleetKeyring) Stands() fleetkeys.Standing { return k.e.backends.Keys.Stands() }

// WaitsFor is whom the next one waits for, nobody where none is made.
func (k *FleetKeyring) WaitsFor(ctx context.Context) ([]fleetkeys.Waiting, error) {
	return k.e.backends.Keys.WaitsFor(ctx, k.e.keysSaid)
}

// Renew brings another key into use, unless the one in use came just now, and answers whom that still waits for. IT IS OVER IN THE ANSWER
// where each node only has to read the key. Where the file of one lacks what opens it, the renewal goes on by itself once that node has
// it or runs no more ([keysRenewal]).
//
// It is [fleetkeys.ErrShut] where this node can't open the key in use, and so can't take a renewal any further.
func (k *FleetKeyring) Renew(ctx context.Context) ([]fleetkeys.Waiting, error) {
	keys, until := k.e.backends.Keys, time.Now().Add(fleetKeysAsked)
	for {
		waits, err := k.e.renewKeys(ctx, k.e.FleetTime(), fleetkeys.Anew, k.e.keysSaid)
		if needs := keys.Needs(); err == nil && needs != nil {
			return nil, fmt.Errorf("%w, which is in use: %s", fleetkeys.ErrShut, fleetkeys.Waiting{Node: k.e.id, Needs: needs})
		}
		lacking := slices.ContainsFunc(waits, func(w fleetkeys.Waiting) bool { return len(w.Needs) > 0 })
		if err != nil || len(waits) == 0 || lacking || time.Now().After(until) {
			return waits, err
		}
		sleep(ctx, fleetKeysAgain)
	}
}
