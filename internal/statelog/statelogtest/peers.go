package statelogtest

import (
	"context"

	"github.com/crewlet/crewlet/internal/statelog"
)

// NoPeers is the register of a fleet of one, which holds no row of any other node.
func NoPeers(context.Context, string) (statelog.PeerStands, error) { return statelog.PeerStands{}, nil }
