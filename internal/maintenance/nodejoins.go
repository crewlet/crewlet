package maintenance

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// NodeJoinRecords is the fleet's record of the servers that join it, as the sweep reads it; coord.Fleet is the implementation.
type NodeJoinRecords interface {
	NodeJoins(ctx context.Context) ([]coord.NodeJoin, error)
	DropNodeJoin(ctx context.Context, id string, version uint64) (bool, error)
}

// NodeJoinJobs is the sweep of the joins that are over, once per fleet, by the fleet's clock that wrote when they are. Every reader takes one for
// gone at that instant already, and one that somebody has moved since it was read stays.
func NodeJoinJobs(records NodeJoinRecords, clock fleettime.Clock) []Job {
	if records == nil {
		return nil
	}
	return []Job{{Name: "node_joins", Scope: Fleet, Run: func(ctx context.Context, _, _ time.Time) (int64, error) {
		joins, err := records.NodeJoins(ctx)
		if err != nil {
			return 0, err
		}
		var swept int64
		for _, is := range joins {
			if !is.Until.Passed(clock) {
				continue
			}
			gone, err := records.DropNodeJoin(ctx, is.ID, is.Version)
			if err != nil {
				return swept, err
			}
			if gone {
				swept++
			}
		}
		return swept, nil
	}}}
}
