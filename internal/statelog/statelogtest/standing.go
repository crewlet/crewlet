package statelogtest

import (
	"context"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// OnLog is node's standing by domain d's log alone, as a reader with no rows of it takes
// it: what a domain's own test asks of the gates it wrote.
func OnLog(ctx context.Context, d statelog.Domain, log statelog.StandingLog, node string) (evicted, found bool, err error) {
	standings, err := statelog.NewStandings(ctx, d, d.Stream(), log, store.ReplicatedReader{})
	if err != nil {
		return false, false, err
	}
	return standings.Evicted(ctx, node)
}
