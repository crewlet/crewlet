package redeliver

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// EdgeReader reads the edge's serving record ([coord.Deliveries]).
type EdgeReader interface {
	EdgeServing(ctx context.Context) (coord.EdgeRecord, error)
}

// EdgeStore reads and writes the edge's serving record, and the delivery
// memory's clock it is judged on (ADR-0210).
type EdgeStore interface {
	EdgeReader
	coord.StoreClocks
	MarkEdgeServing(ctx context.Context, rec coord.EdgeRecord) (coord.EdgeRecord, bool, error)
}

// HeartbeatEvery is how often a serving node says so: far inside
// [coord.EdgeAwayThreshold], so a fleet that served is never read as away.
const HeartbeatEvery = time.Minute

// Heartbeat reports this node's edge serving until ctx ends: at once, then
// every [HeartbeatEvery]. Run only while the edge serves.
func Heartbeat(ctx context.Context, store EdgeStore) {
	ticker := time.NewTicker(HeartbeatEvery)
	defer ticker.Stop()
	for {
		if err := Beat(ctx, store); err != nil {
			log.Warn("webhook_edge_heartbeat_failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Beat writes the edge record again, which the memory stamps, recording the
// absence when its last stamp stood [coord.EdgeAwayThreshold] or more on the
// memory's clock read after it: no node's clock enters it, so a node ahead
// neither silences the beat nor fakes an absence. Of the nodes that read one
// version, one moves it, so a fleet returning together records one absence.
func Beat(ctx context.Context, store EdgeStore) error {
	held, err := store.EdgeServing(ctx)
	if err != nil {
		return err
	}
	now, err := coord.ReadStoreNow[coord.InDeliveries](ctx, store)
	if err != nil {
		return err
	}
	next := held
	if held.StoredAt.StoodFor(now, coord.EdgeAwayThreshold) {
		// ENDED BY THIS WRITE: its stamp is the absence's end.
		next = held.WentAway(now)
		log.Warn("webhook_edge_was_away", "from", held.StoredAt, "until", now.Shown(),
			"detail", "no node served webhooks for over an hour; an app that "+
				"stops sending events once they fail for so long may have")
	}
	_, _, err = store.MarkEdgeServing(ctx, next)
	return err
}

// AppMemory reads the last delivery an address took ([AppKey]).
type AppMemory interface {
	DeliveryTaken(ctx context.Context, key string) (coord.Stored[coord.InDeliveries], bool, error)
}

// EdgeClock reads the edge's serving record and the memory's clock.
type EdgeClock interface {
	EdgeReader
	coord.StoreClocks
}

// QuietApps is the edge's newest absence of at least after, which is how long a
// source's deliveries may fail before it stops sending any, and the handles among
// handles whose address took none of source's since it ended, "" being the company's.
// Each is judged on the delivery memory's clock. There are none where no absence was
// that long, or it ended a [coord.DeliveryRetention] ago, when an address's last
// delivery has aged out of the memory and a quiet one cannot be told from an idle one.
func QuietApps(ctx context.Context, edge EdgeClock, apps AppMemory, source string,
	after time.Duration, handles []string,
) (coord.EdgeAbsence, []string, error) {
	rec, err := edge.EdgeServing(ctx)
	if err != nil {
		return coord.EdgeAbsence{}, nil, err
	}
	away, was := rec.Away(after)
	if !was {
		return coord.EdgeAbsence{}, nil, nil
	}
	now, err := coord.ReadStoreNow[coord.InDeliveries](ctx, edge)
	if err != nil || away.Until.StoodFor(now, coord.DeliveryRetention) {
		return coord.EdgeAbsence{}, nil, err
	}
	var quiet []string
	for _, handle := range handles {
		at, ok, err := apps.DeliveryTaken(ctx, AppKey(source, handle))
		if err != nil {
			return coord.EdgeAbsence{}, nil, err
		}
		if !ok || at.Before(away.Until) {
			quiet = append(quiet, handle)
		}
	}
	return away, quiet, nil
}
