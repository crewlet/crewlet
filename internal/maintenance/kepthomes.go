package maintenance

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// KeptHomeRecords is why each kept kubernetes home went, as the sweep reads it
// and takes from it: [coord.KeptHomes]' part of it, and the clock its records
// are dated on.
type KeptHomeRecords interface {
	ListKeptHomes(ctx context.Context) ([]coord.KeptHome, error)
	DeleteKeptHome(ctx context.Context, turn string, version uint64) (bool, error)
	coord.StoreClocks
}

// KeptHomeJobs is the sweep of the records of kept kubernetes homes age after
// their last write, once per fleet, since the positions register is one copy,
// and whatever cells this node runs: the records outlive the cell that wrote
// them. age is how long a box is continued in (internal/sandbox's
// KeptBoxMaxAge), past which no next turn reads one.
//
// A pass lists one small record per home the fleet kept in that age: a few
// thousand for a company whose seats keep some hundreds a day. A record
// written since it was listed stays, since each goes at the version read.
func KeptHomeJobs(records KeptHomeRecords, age time.Duration) []Job {
	if records == nil {
		return nil
	}
	return []Job{{Name: "kept_homes", Scope: Fleet,
		Run: func(ctx context.Context, _, _ time.Time) (int64, error) {
			homes, err := records.ListKeptHomes(ctx)
			if err != nil {
				return 0, err
			}
			now, err := coord.ReadStoreNow[coord.InPositions](ctx, records)
			if err != nil {
				return 0, err
			}
			var swept int64
			for _, h := range homes {
				if !h.StoredAt.StoodFor(now, age) {
					continue
				}
				gone, err := records.DeleteKeptHome(ctx, h.Turn, h.Version)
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
