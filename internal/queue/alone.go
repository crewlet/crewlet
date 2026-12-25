package queue

import (
	"slices"
	"sync"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
)

// A FAILED PARTITION COMES BACK AS ONE TURN, not as one per message, so a
// message that fails every turn would take the others with it to their dead
// letters. So its messages are tried alone, twice:
//
//   - ONCE IT HAS FAILED [aloneAfter] DELIVERIES, at once, one after the other.
//     What succeeds is done. Where the first [aloneTries] all fail the cause is
//     not in the messages (a provider down): the rest go back untried, so an
//     outage costs a large partition three turns more, never one per message.
//   - AT ITS LAST DELIVERY, always, whatever the first trial took for a cause.
//
// Where trying apart told them apart, what failed alone goes on in a partition
// of its own, beside the key's other mail.

const (
	// aloneAfter is the delivery whose failure has a partition's messages tried
	// alone. Counted by the broker, so a seat that keeps moving still gets
	// there; the third, because the waits before it (1 s, 2 s) outlast a blip.
	aloneAfter = 3
	// aloneTries is how many messages tried first may all fail alone before the
	// cause is taken to be common.
	aloneTries = 3
)

// Attempt is which of its deliveries a message is on, and how many it gets.
type Attempt struct {
	Nth, Budget int
}

// last reports whether a failure now would dead-letter the message. A budget of
// one leaves nothing to tell apart: the first delivery is never the last here.
func (a Attempt) last() bool { return a.Nth > 1 && a.Nth >= a.Budget }

// TriedAlone is what ONE CONSUMER remembers of the messages it has tried alone
// ([Dispatch]). Lost with the consumer, which costs their next one a trial of
// its own. The zero value is ready.
type TriedAlone struct {
	mu sync.Mutex
	of map[uuid.UUID]*triedMessage
}

type triedMessage struct {
	key string
	// apart is whether its key had a turn that succeeded without it: the
	// message is to blame, and shares no turn with one that is not.
	apart bool
}

func (t *TriedAlone) get(id uuid.UUID) (tried, apart bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	m := t.of[id]
	return m != nil, m != nil && m.apart
}

func (t *TriedAlone) add(id uuid.UUID, key string, apart bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.of == nil {
		t.of = map[uuid.UUID]*triedMessage{}
	}
	if m := t.of[id]; m != nil {
		m.apart = m.apart || apart
		return
	}
	t.of[id] = &triedMessage{key: key, apart: apart}
}

func (t *TriedAlone) forget(id uuid.UUID) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.of, id)
}

// succeeded records a turn of key that succeeded: every message of the key
// still remembered failed where others do not.
func (t *TriedAlone) succeeded(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, m := range t.of {
		if m.key == key {
			m.apart = true
		}
	}
}

// Dispatch is what one drain has left to dispatch, in order
// ([OrderForDispatch]), and the one place that decides which messages share a
// turn: every backend takes its partitions from [Dispatch.Next] and answers each
// one's outcome through [Dispatch.Ran]. Not safe for concurrent use.
type Dispatch[T any] struct {
	key     BatchKeyFunc
	eventOf func(T) *events.Event
	attempt func(T) Attempt
	tried   *TriedAlone
	parts   []Partition[T]
	// alone is the messages being tried alone, and trials how each key's trial
	// goes: this drain's own, so what is handed back undispatched keeps neither.
	alone  map[uuid.UUID]struct{}
	trials map[string]*trial
}

type trial struct {
	failed    int
	succeeded bool
}

// NewDispatch is a drain's items, partitioned by key and ordered. tried is the
// consumer's own, kept from drain to drain.
func NewDispatch[T any](items []T, key BatchKeyFunc, eventOf func(T) *events.Event,
	attempt func(T) Attempt, tried *TriedAlone) *Dispatch[T] {

	d := &Dispatch[T]{key: key, eventOf: eventOf, attempt: attempt, tried: tried,
		alone: map[uuid.UUID]struct{}{}, trials: map[string]*trial{}}
	d.plan(items)
	return d
}

// Next takes the partition to dispatch now; false once none is left.
func (d *Dispatch[T]) Next() (Partition[T], bool) {
	if len(d.parts) == 0 {
		return Partition[T]{}, false
	}
	part := d.parts[0]
	d.parts = d.parts[1:]
	return part, true
}

// Rest is every item not dispatched yet, in dispatch order.
func (d *Dispatch[T]) Rest() []T {
	var out []T
	for _, p := range d.parts {
		out = append(out, p.Items...)
	}
	return out
}

// Join adds lane mail that landed mid-drain: partitioned and ordered again, so
// the lane's partitions run next and an item the drain held under the same key
// joins their turn.
func (d *Dispatch[T]) Join(lane []T) {
	if len(lane) > 0 {
		d.plan(append(d.Rest(), lane...))
	}
}

// Replace puts with in the place of the first item not dispatched yet that is
// the same, reporting whether there was one.
func (d *Dispatch[T]) Replace(same func(T) bool, with T) bool {
	for _, p := range d.parts {
		if i := slices.IndexFunc(p.Items, same); i >= 0 {
			p.Items[i] = with
			return true
		}
	}
	return false
}

// Ran is told part's outcome and answers the items that outcome settles now:
// part's own, but for two failures. One that opens a trial settles only what was
// tried before; the others are next, each alone, their deliveries unspent. One
// that ends a trial early settles the messages it leaves untried too.
func (d *Dispatch[T]) Ran(part Partition[T], outcome Outcome) []T {
	switch outcome {
	case OutcomeAck:
		for _, item := range part.Items {
			if d.trying(item) {
				d.trialOf(part.Key).succeeded = true
			}
			d.forget(item)
		}
		d.tried.succeeded(part.Key)
		return part.Items
	case OutcomeNak:
		return d.failed(part)
	default:
		for _, item := range part.Items {
			if outcome != OutcomeAside && d.attempt(item).last() {
				d.forget(item)
			}
		}
		return part.Items
	}
}

func (d *Dispatch[T]) failed(part Partition[T]) []T {
	if len(part.Items) == 1 {
		item := part.Items[0]
		settled := part.Items
		if d.trying(item) {
			t := d.trialOf(part.Key)
			delete(d.alone, d.id(item))
			t.failed++
			d.tried.add(d.id(item), part.Key, t.succeeded)
			if t.failed == aloneTries && !t.succeeded {
				settled = append(settled, d.endTrial(part.Key)...)
			}
		} else if d.attempt(item).Nth >= aloneAfter {
			d.tried.add(d.id(item), part.Key, false)
		}
		if d.attempt(item).last() {
			d.forget(item)
		}
		return settled
	}
	var settled, untried []T
	due := false
	for _, item := range part.Items {
		if tried, _ := d.tried.get(d.id(item)); tried {
			settled = append(settled, item)
			continue
		}
		untried = append(untried, item)
		due = due || d.attempt(item).Nth >= aloneAfter
	}
	if !due {
		return part.Items
	}
	for _, item := range untried {
		d.alone[d.id(item)] = struct{}{}
	}
	log.Info("batch_tried_alone", "batch_key", part.Key, "event_count", len(untried),
		"detail", "the batch keeps failing, so its messages are tried one at a time to tell "+
			"one that fails from the others; the first three failing alone ends it")
	d.plan(append(untried, d.Rest()...))
	return settled
}

// endTrial takes key's messages still to be tried alone out of the plan, each
// taken for tried: the cause is not theirs.
func (d *Dispatch[T]) endTrial(key string) []T {
	var out []T
	d.parts = slices.DeleteFunc(d.parts, func(p Partition[T]) bool {
		if p.Key != key || !d.trying(p.Items[0]) {
			return false
		}
		out = append(out, p.Items...)
		return true
	})
	for _, item := range out {
		delete(d.alone, d.id(item))
		d.tried.add(d.id(item), key, false)
	}
	return out
}

// plan partitions and orders items, each partition divided by [Dispatch.divide].
func (d *Dispatch[T]) plan(items []T) {
	var parts []Partition[T]
	for _, p := range PartitionByKey(items, d.key, d.eventOf) {
		parts = append(parts, d.divide(p)...)
	}
	d.parts = OrderForDispatch(parts, d.eventOf)
}

// divide is p as the turns it takes: a message at its last delivery or being
// tried alone by itself, those known to be to blame together, and the rest
// together, but for new mail beside a message that has failed alone, which has
// its first turn without it.
func (d *Dispatch[T]) divide(p Partition[T]) []Partition[T] {
	var out []Partition[T]
	var blamed, rest []T
	held := false
	for _, item := range p.Items {
		tried, apart := d.tried.get(d.id(item))
		switch {
		case d.trying(item) || d.attempt(item).last():
			out = append(out, Partition[T]{Key: p.Key, Items: []T{item}})
		case apart:
			blamed = append(blamed, item)
		default:
			held = held || tried
			rest = append(rest, item)
		}
	}
	var fresh []T
	if held {
		isNew := func(item T) bool { return d.attempt(item).Nth <= 1 }
		for _, item := range rest {
			if isNew(item) {
				fresh = append(fresh, item)
			}
		}
		rest = slices.DeleteFunc(rest, isNew)
	}
	for _, items := range [][]T{blamed, rest, fresh} {
		if len(items) > 0 {
			out = append(out, Partition[T]{Key: p.Key, Items: items})
		}
	}
	return out
}

func (d *Dispatch[T]) id(item T) uuid.UUID {
	if ev := d.eventOf(item); ev != nil {
		return ev.ID
	}
	return uuid.Nil
}

func (d *Dispatch[T]) trying(item T) bool {
	_, ok := d.alone[d.id(item)]
	return ok
}

func (d *Dispatch[T]) trialOf(key string) *trial {
	t := d.trials[key]
	if t == nil {
		t = &trial{}
		d.trials[key] = t
	}
	return t
}

func (d *Dispatch[T]) forget(item T) {
	delete(d.alone, d.id(item))
	d.tried.forget(d.id(item))
}
