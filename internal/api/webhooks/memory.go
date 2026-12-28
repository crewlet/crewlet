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

// addressNoteEvery is how often one process remembers that an address took a
// delivery: far inside [coord.EdgeAwayThreshold], so the first after an absence
// is remembered at once.
const addressNoteEvery = 10 * time.Minute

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

// noteAddress remembers that the address of a delivery whose app may give up took one,
// and never which, at most every [addressNoteEvery] per process, on this process's clock,
// which nothing but its own throttle reads: what tells an app that sends events from one
// gone quiet.
func (r *Receiver) noteAddress(ctx context.Context, d delivery) {
	if r.memory == nil || !d.givesUp {
		return
	}
	address := redeliver.AppKey(d.source, d.handle)
	now := r.now()
	r.notedMu.Lock()
	last, seen := r.noted[address]
	due := !seen || now.Sub(last) >= addressNoteEvery
	if due {
		r.noted[address] = now
	}
	r.notedMu.Unlock()
	if !due {
		return
	}
	if err := r.memory.RememberDelivery(context.WithoutCancel(ctx), address); err != nil {
		r.notedMu.Lock()
		delete(r.noted, address)
		r.notedMu.Unlock()
		log.WarnContext(ctx, "webhook_address_unnoted", "source", d.source, "handle", d.handle, "error", err)
	}
}

// write is one memory write, owed whatever the client does next.
func (r *Receiver) write(ctx context.Context, d delivery, key string) {
	if err := r.memory.RememberDelivery(context.WithoutCancel(ctx), key); err != nil {
		log.WarnContext(ctx, "webhook_delivery_unremembered", "source", d.source, "key", d.key,
			"error", err, "detail", "a redelivery of it would be taken as new")
	}
}
