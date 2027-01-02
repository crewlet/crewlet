package queue

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// MaxAside is how many deliveries one attachment holds aside ([OutcomeAside]) and
// still takes new mail. PAST IT, IT TAKES NONE, its lane's included, and hands over
// only what a Readmit hands back: a message past the bound waits as the rest do,
// spending nothing, and newer mail stays on the broker. One handed back counts until
// its dispatch is decided, so one tried over and over makes no room between two
// tries. What a drain had in hand as the bound was passed is handed over still.
//
// SIXTY-FOUR: each holds one of its consumer's ack-pending slots (JetStream's
// MaxAckPending, the server's default 1000, per seat inbox), so 64 leaves the rest for
// a drain and its hand-backs; and it is the most a busy seat's router reads at once
// (internal/engine's routeReadLimit). Past it new mail may as well wait (ADR-0169).
const MaxAside = 64

// Aside sets the delivery aside under key, for reason, which is logged
// ([OutcomeAside]): it waits, unacknowledged and spending nothing, until
// [EventQueue.Readmit] of key hands it back.
func Aside(key, reason string) Result {
	return Result{Outcome: OutcomeAside, Key: key, Reason: reason}
}

// NotAttached is a backend's error for a question only the client's own attachment of the
// pair could answer ([EventQueue.TakesNew]), where it has none.
func NotAttached(topic, group string) error {
	return fmt.Errorf("queue: this client has no attachment of %s for %s", topic, group)
}

type asideRoomKey struct{}

// WithAsideRoom states, for one handler invocation, how to read how many more
// deliveries the attachment handing it over holds aside up to [MaxAside]. Only
// a backend calls it, on the delivery it hands over; room takes its own lock.
func WithAsideRoom(ctx context.Context, room func() int) context.Context {
	return context.WithValue(ctx, asideRoomKey{}, room)
}

// AsideRoom reports how many more deliveries the attachment handing over ctx's
// delivery holds aside before it takes no new mail ([MaxAside]), none past that, and
// whether the backend said. For a handler whose mail must not stop its mailbox: one
// larger than the room is set aside all the same.
//
// AS IT STANDS WHEN ASKED, never as the handler began: a readmit meanwhile, the
// handler's own among them, makes room.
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

// asideKeysNamed is how many keys [LogAsideFull] names, the most waiting under one first:
// TEN say what stops a mailbox, where one key each for all it holds is a line nobody reads.
const asideKeysNamed = 10

// LogAsideFull says that an attachment takes no new mail, as it starts to, holding one
// delivery aside under each of keys ([MaxAside]): on no other line does a mailbox stand
// still. [LogAsideRoom] says that it goes on.
func LogAsideFull(l *slog.Logger, topic, group string, keys []string) {
	under := map[string]int{}
	for _, key := range keys {
		under[key]++
	}
	most := slices.SortedFunc(maps.Keys(under), func(x, y string) int {
		return cmp.Or(cmp.Compare(under[y], under[x]), cmp.Compare(x, y))
	})
	named := most[:min(len(most), asideKeysNamed)]
	said := make([]string, len(named))
	for i, key := range named {
		said[i] = key + ": " + strconv.Itoa(under[key])
	}
	l.Warn("aside_list_full", "topic", topic, "group", group, "aside", len(keys), "takes_up_to", MaxAside,
		"under", strings.Join(said, ", "), "other_keys", len(most)-len(named),
		"detail", "no new mail is taken until enough of what waits aside is handed back and runs")
}

// LogAsideRoom says that an attachment takes new mail again after a [LogAsideFull], with
// aside deliveries waiting still.
func LogAsideRoom(l *slog.Logger, topic, group string, aside int) {
	l.Info("aside_list_has_room", "topic", topic, "group", group, "aside", aside)
}
