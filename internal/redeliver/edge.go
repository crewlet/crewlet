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

// EdgeStore reads and writes the edge's serving record.
type EdgeStore interface {
	EdgeReader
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
		if err := Beat(ctx, store, time.Now()); err != nil {
			log.Warn("webhook_edge_heartbeat_failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Beat moves the edge record to now, recording the absence when no node
// served for [coord.EdgeAwayThreshold] or more, and when the memory began
// where the record holds none. Of the nodes that read one version, one moves
// it, so a fleet returning together records one absence.
func Beat(ctx context.Context, store EdgeStore, now time.Time) error {
	held, err := store.EdgeServing(ctx)
	if err != nil {
		return err
	}
	if !held.ServedAt.IsZero() && !now.After(held.ServedAt) {
		return nil
	}
	next := held
	next.ServedAt = now
	if next.RememberedSince.IsZero() {
		// A new or lost record: the memory vouches only from here on.
		next.RememberedSince = now
	}
	if !held.ServedAt.IsZero() && now.Sub(held.ServedAt) >= coord.EdgeAwayThreshold {
		next.AwayFrom, next.AwayUntil = held.ServedAt, now
		log.Warn("webhook_edge_was_away", "from", held.ServedAt, "until", now,
			"detail", "no node served webhooks for over an hour; a vendor that "+
				"switches off an app's events after an hour of failures may have")
	}
	_, _, err = store.MarkEdgeServing(ctx, next)
	return err
}

// AppMemory reads the last delivery a per-seat app took ([AppKey]).
type AppMemory interface {
	DeliveryTaken(ctx context.Context, key string) (time.Time, bool, error)
}

// QuietApps is the edge's last long absence, and the handles among handles
// whose app from source took no delivery since it ended: nothing when the
// record holds no absence, or one that ended a [coord.DeliveryRetention]
// before now, when an app's last delivery has aged out of the memory and a
// quiet app cannot be told from an idle one.
func QuietApps(ctx context.Context, edge EdgeReader, apps AppMemory, source string,
	handles []string, now time.Time,
) (coord.EdgeRecord, []string, error) {
	rec, err := edge.EdgeServing(ctx)
	if err != nil || !rec.Away() || now.Sub(rec.AwayUntil) >= coord.DeliveryRetention {
		return rec, nil, err
	}
	var quiet []string
	for _, handle := range handles {
		at, ok, err := apps.DeliveryTaken(ctx, AppKey(source, handle))
		if err != nil {
			return rec, nil, err
		}
		if !ok || at.Before(rec.AwayUntil) {
			quiet = append(quiet, handle)
		}
	}
	return rec, quiet, nil
}
