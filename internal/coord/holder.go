package coord

import (
	"context"
	"time"
)

// LeaseGetter reads one resource's lease: the half of [Backend] a reader that
// asks who holds a resource needs.
type LeaseGetter interface {
	Get(ctx context.Context, resource string) (*Lease, error)
}

// Holder is the owner of resource's lease on the store's word, or "" while
// nothing holds it, and an error is UNKNOWN: it says nothing about who holds
// the resource. It reads no clock. The lease Get hands out was live by the
// store's clock when read, and judged again on the reader's own it reads as
// lapsed on any node whose clock runs ahead (the package doc, "A lease a read
// hands out is the store's word").
func Holder(ctx context.Context, leases LeaseGetter, resource string) (string, error) {
	lease, err := leases.Get(ctx, resource)
	if err != nil || lease == nil {
		return "", err
	}
	return lease.Owner, nil
}

// HolderRetryBase, HolderRetryCeiling and HolderRetryJitter are the pace a
// caller waiting for a seat's next holder reads the seat's lease again at
// ([Holder]): pauses doubling from the base to the ceiling, each spread a
// fifth either way (internal/backoff) so the callers one takeover keeps
// waiting do not read it in step. A takeover is measured in a lease's
// lifetime, so the ceiling only has to keep a caller from waking far more
// often than the lease can change; the base answers the common case — a
// holder a moment from finishing taking the seat — within a round trip or two.
const (
	HolderRetryBase    = 100 * time.Millisecond
	HolderRetryCeiling = 2 * time.Second
	HolderRetryJitter  = 0.2
)

// StoreClock reads the store's clock: the half of [Backend] a reader that says
// how long a lease has left needs.
type StoreClock interface {
	Now(ctx context.Context, class Class) (time.Time, error)
}

// TimeLeft reads the store's clock for class once ([Backend.Now]) and answers
// how long a lease of that class had left by it: its ExpiresAt less that
// reading, both the store's instants, and never below zero. An error is
// UNKNOWN, never "no time left". The one reading of a deadline outside a
// backend: held against the reader's own clock instead, every lease reads as
// run out on a node whose clock runs ahead of the store's (the package doc,
// "A lease a read hands out is the store's word").
func TimeLeft(ctx context.Context, clock StoreClock, class Class) (func(Lease) time.Duration, error) {
	now, err := clock.Now(ctx, class)
	if err != nil {
		return nil, err
	}
	return func(lease Lease) time.Duration { return max(lease.ExpiresAt.Sub(now), 0) }, nil
}
