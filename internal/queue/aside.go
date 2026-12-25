package queue

import (
	"context"
	"slices"

	"github.com/google/uuid"
)

// MaxAside is the most deliveries one attachment holds aside at once
// ([OutcomeAside]). An aside that would take it past is handed back at the head
// as a deferral is, one delivery spent, and the attachment goes on, so a
// handler that never readmits cannot pin a mailbox's every unacknowledged slot.
//
// SIXTY-FOUR: each aside delivery holds one of its consumer's ack-pending slots
// (JetStream's MaxAckPending, the server's default 1000, per seat inbox), so 64
// leaves the rest for a drain and its hand-backs; and it is the most a busy
// seat's router reads at once (internal/engine's routeReadLimit). Past it a seat
// is so far behind its running work that its inbox is held instead, the mail
// waiting on the broker in order (ADR-0169).
const MaxAside = 64

// Aside sets the delivery aside under key, for reason, which is logged
// ([OutcomeAside]): it waits, unacknowledged and spending nothing, until
// [EventQueue.Readmit] of key hands it back.
func Aside(key, reason string) Result {
	return Result{Outcome: OutcomeAside, Key: key, Reason: reason}
}

type asideRoomKey struct{}

// WithAsideRoom states, for one handler invocation, how to read how many more
// deliveries the attachment handing it over takes aside before [MaxAside]. Only
// a backend calls it, on the delivery it hands over; room takes its own lock.
func WithAsideRoom(ctx context.Context, room func() int) context.Context {
	return context.WithValue(ctx, asideRoomKey{}, room)
}

// AsideRoom reports how many more deliveries the attachment handing over ctx's
// delivery takes aside, and whether the backend said. A partition is set aside
// whole, so one larger than the room is handed back rather than set aside: a
// handler that must not spend a delivery holds its mailbox instead.
//
// AS IT STANDS WHEN ASKED, never as the handler began: a readmit meanwhile, the
// handler's own among them, makes room, and a mailbox held for a list a readmit
// emptied would wait for one that has nothing left to hand back.
func AsideRoom(ctx context.Context) (int, bool) {
	room, ok := ctx.Value(asideRoomKey{}).(func() int)
	if !ok {
		return 0, false
	}
	return max(room(), 0), true
}

// Readmits is the keys an attachment's Readmits named since its running handler
// began, each with the events that EVERY one of them left waiting
// ([EventQueue.Readmit]). The zero value holds none.
type Readmits map[string][]uuid.UUID

// With is r with a Readmit of key that left except waiting.
func (r Readmits) With(key string, except []uuid.UUID) Readmits {
	if r == nil {
		r = Readmits{}
	}
	stays, again := r[key]
	if !again {
		r[key] = slices.Clone(except)
		return r
	}
	r[key] = slices.DeleteFunc(stays, func(id uuid.UUID) bool { return !slices.Contains(except, id) })
	return r
}

// Back reports whether event id, set aside under key now, goes straight back.
func (r Readmits) Back(key string, id uuid.UUID) bool {
	stays, again := r[key]
	return again && !slices.Contains(stays, id)
}
