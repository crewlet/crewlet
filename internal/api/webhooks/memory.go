package webhooks

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/redeliver"
)

// DeliveryMemory is the fleet's long memory of the deliveries it took
// ([coord.Deliveries]).
type DeliveryMemory interface {
	RememberDelivery(ctx context.Context, key string) error
	DeliveryTaken(ctx context.Context, key string) (coord.Stored[coord.InDeliveries], bool, error)
}

// appNoteEvery is how often one process remembers a per-seat app's
// delivery: far inside [coord.EdgeAwayThreshold], so the first delivery
// after an absence is remembered at once.
const appNoteEvery = 10 * time.Minute

// remembers reports a delivery the memory holds.
func (r *Receiver) remembers(d delivery) bool {
	return r.memory != nil && d.remember && d.key != ""
}

// remembered reports a delivery the fleet already took, and restarts its
// record's age, since a resend opens a fresh window at the vendor. FAILS
// OPEN like the claim: an unreadable memory reads as not taken.
func (r *Receiver) remembered(ctx context.Context, d delivery) bool {
	if !r.remembers(d) {
		return false
	}
	key := claimKey(d)
	_, taken, err := r.memory.DeliveryTaken(ctx, key)
	if err != nil {
		log.WarnContext(ctx, "delivery_memory_unavailable", "source", d.source, "error", err,
			"detail", "handling the delivery, which may repeat one the fleet took")
		return false
	}
	if taken {
		r.write(ctx, d, key)
	}
	return taken
}

// remember records a delivery the edge just took.
func (r *Receiver) remember(ctx context.Context, d delivery) {
	if r.remembers(d) {
		r.write(ctx, d, claimKey(d))
	}
}

// noteApp remembers a per-seat app's delivery at most every [appNoteEvery]
// per process, on this process's clock, which nothing but its own throttle
// reads: what tells an app's events from an app gone quiet.
func (r *Receiver) noteApp(ctx context.Context, d delivery) {
	if r.memory == nil || d.handle == "" || d.source != "slack" {
		return
	}
	now := r.now()
	r.appNotedMu.Lock()
	last, seen := r.appNoted[d.handle]
	due := !seen || now.Sub(last) >= appNoteEvery
	if due {
		r.appNoted[d.handle] = now
	}
	r.appNotedMu.Unlock()
	if !due {
		return
	}
	if err := r.memory.RememberDelivery(context.WithoutCancel(ctx),
		redeliver.AppKey(d.source, d.handle)); err != nil {
		r.appNotedMu.Lock()
		delete(r.appNoted, d.handle)
		r.appNotedMu.Unlock()
		log.WarnContext(ctx, "webhook_app_unnoted", "source", d.source, "handle", d.handle, "error", err)
	}
}

// write is one memory write, owed whatever the client does next.
func (r *Receiver) write(ctx context.Context, d delivery, key string) {
	if err := r.memory.RememberDelivery(context.WithoutCancel(ctx), key); err != nil {
		log.WarnContext(ctx, "webhook_delivery_unremembered", "source", d.source, "key", d.key,
			"error", err, "detail", "a redelivery of it would be taken as new")
	}
}
