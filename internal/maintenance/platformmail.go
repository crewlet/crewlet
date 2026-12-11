package maintenance

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// PlatformMailRecords is the fleet's platform mail queue as the sweep reads
// it (internal/platformmail), and the register's clock it is judged on
// (ADR-0210); coord.Fleet is the implementation.
type PlatformMailRecords interface {
	ListPlatformMail(ctx context.Context) ([]coord.PlatformMail, error)
	DeletePlatformMail(ctx context.Context, m coord.PlatformMail) (bool, error)
	coord.StoreClocks
}

// PlatformMailExpiredGrace is how long past its deadline a queued mail waits
// for an outbox to drop it, counted and logged, before the sweep does: four
// ticks. What the sweep takes is mail no outbox will, on a fleet whose nodes
// stopped setting `platform_mail` while it waited.
const PlatformMailExpiredGrace = time.Hour

// PlatformMailJobs is the sweep for platform mail past its deadline, once per
// fleet, since the positions register is one copy, and whatever this node's
// Tier A says: the records outlive the setting that wrote them. A mail's
// deadline is counted on the register's clock, as the outbox counts it, so
// the job carries its own horizon and ignores this node's cutoff.
func PlatformMailJobs(records PlatformMailRecords) []Job {
	if records == nil {
		return nil
	}
	return []Job{{Name: "platform_mail", Scope: Fleet,
		Run: func(ctx context.Context, _, _ time.Time) (int64, error) {
			queued, err := records.ListPlatformMail(ctx)
			if err != nil {
				return 0, err
			}
			now, err := coord.ReadStoreNow[coord.InPositions](ctx, records)
			if err != nil {
				return 0, err
			}
			var swept int64
			for _, m := range queued {
				if !m.QueuedAt.StoodFor(now, m.DeadlineAfter+PlatformMailExpiredGrace) {
					continue
				}
				gone, err := records.DeletePlatformMail(ctx, m)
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
