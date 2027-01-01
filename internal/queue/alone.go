package queue

import (
	"cmp"
	"maps"
	"slices"
	"sort"
	"sync"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/panics"
)

// A FAILED PARTITION COMES BACK AS ONE TURN, so a message that fails every turn
// would take the others to their dead letters. So they are tried alone, too:
//
//   - AT EACH FAILURE FROM ITS [aloneAfter]TH DELIVERY ON, the one whose last turn
//     alone is longest ago first; all of them once one succeeds. While none does
//     the cause is taken to be common (a provider down) and the rest go back
//     untried: an outage costs a round one turn more, and the round after it
//     finds the healthy ones, whichever are to blame.
//   - ONCE EACH LATE IN ITS BUDGET ([Attempt.late]) and at its last delivery: none
//     is dead-lettered that has not failed a late turn of its own, unless
//     hand-backs spent all that was left.

const (
	// aloneAfter is the delivery whose failure has a partition's messages tried
	// alone. Counted by the broker, so a seat that keeps moving still gets
	// there; the third, because the waits before it (1 s, 2 s) outlast a blip.
	aloneAfter = 3
	// aloneTries is how many messages of a partition none of which had a turn
	// alone may fail one before the cause is taken to be common: enough that the
	// oldest being to blame does not cost the others another round.
	aloneTries = 3
	// lateShare is the last part of a budget in which a message has a turn alone
	// whatever failed before it: a fifth, so of 25 deliveries five are left for
	// moves and stops to spend.
	lateShare = 5
)

// Attempt is which of its deliveries a message is on, and how many it gets.
type Attempt struct {
	Nth, Budget int
}

// last reports whether a failure now would dead-letter the message. A budget of
// one leaves nothing to tell apart: the first delivery is never the last here.
func (a Attempt) last() bool { return a.Nth > 1 && a.Nth >= a.Budget }

// late reports whether the message is in the last [lateShare]th of its budget.
func (a Attempt) late() bool { return a.Nth > 1 && a.Nth >= a.Budget-a.Budget/lateShare }

// TriedAlone is what ONE CONSUMER remembers of the messages it tries alone
// ([Dispatch]). Lost with the consumer, which costs their next one a few turns.
// The zero value is ready.
type TriedAlone struct {
	mu     sync.Mutex
	of     map[uuid.UUID]*triedMessage
	trials map[string]*trial
	// turns counts the turns alone that failed, the order [triedMessage.turn]
	// keeps.
	turns int
}

type triedMessage struct {
	key string
	// trying is the delivery on which it is to run alone, zero for none. By
	// delivery, so a trial a hold interrupts goes on as the hold lifts, its
	// deliveries unspent, and one handed back does not.
	trying int
	// alone is the delivery of its last turn alone, which failed; zero for none.
	alone int
	// turn is which of the consumer's turns alone that was. NOT TOLD BY alone: a
	// newer message is on a lower delivery, so one that always fails would go
	// ahead of an older one round after round.
	turn int
	// apart is whether its key had a turn that succeeded where it failed alone:
	// it is to blame, and shares no turn with one that is not.
	apart bool
}

// trial is one key's latest: how many more may fail before it ends, and whether
// a turn of the key has succeeded since it began, after which it never ends early.
type trial struct {
	left      int
	succeeded bool
}

// get is what is remembered of id, zero for nothing.
func (t *TriedAlone) get(id uuid.UUID) triedMessage {
	t.mu.Lock()
	defer t.mu.Unlock()
	if m := t.of[id]; m != nil {
		return *m
	}
	return triedMessage{}
}

func (t *TriedAlone) messageLocked(id uuid.UUID, key string) *triedMessage {
	if t.of == nil {
		t.of = map[uuid.UUID]*triedMessage{}
	}
	m := t.of[id]
	if m == nil {
		m = &triedMessage{key: key}
		t.of[id] = m
	}
	return m
}

// open begins a trial of key's messages ids, each on the delivery it names, over
// one before it.
func (t *TriedAlone) open(key string, ids map[uuid.UUID]int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	left := aloneTries
	for id, nth := range ids {
		m := t.messageLocked(id, key)
		m.trying = nth
		if m.alone > 0 {
			left = 1
		}
	}
	if t.trials == nil {
		t.trials = map[string]*trial{}
	}
	t.trials[key] = &trial{left: left}
}

// failed records that key's message id failed a turn alone on its nth delivery,
// and reports whether that ends the trial it was in.
func (t *TriedAlone) failed(id uuid.UUID, key string, nth int) (ends bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	m := t.messageLocked(id, key)
	tried := m.trying == nth
	t.turns++
	m.trying, m.alone, m.turn = 0, nth, t.turns
	tr := t.trials[key]
	if !tried || tr == nil {
		return false
	}
	if tr.succeeded {
		m.apart = true
		return false
	}
	tr.left--
	return tr.left <= 0
}

// succeeded records a turn of key that succeeded: what failed alone is to blame.
// ONLY what did: one a trial left untried may be as healthy as those that ran.
func (t *TriedAlone) succeeded(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if tr := t.trials[key]; tr != nil {
		tr.succeeded = true
	}
	for _, m := range t.of {
		if m.key == key && m.alone > 0 {
			m.apart = true
		}
	}
}

// forget drops what is remembered of id, and of its key's trial with its last
// message.
func (t *TriedAlone) forget(id uuid.UUID) {
	t.mu.Lock()
	defer t.mu.Unlock()
	m := t.of[id]
	if m == nil {
		return
	}
	delete(t.of, id)
	for _, other := range t.of {
		if other.key == m.key {
			return
		}
	}
	delete(t.trials, m.key)
}

// Dispatch is what one drain has left to dispatch, in order
// ([OrderForDispatch]), and the one place that decides which messages share a
// turn: every backend takes its partitions from [Dispatch.Next] and answers each
// one's outcome through [Dispatch.Ran]. Not safe for concurrent use.
type Dispatch[T any] struct {
	key   BatchKeyFunc
	mail  Mail[T]
	holds TurnHolds
	tried *TriedAlone
	parts []Partition[T]
	// asked is what holds answered last, by key ([Dispatch.turnOf]).
	asked map[string]heldTurn
	// waiting is lane mail that did not fit what the drain still holds, in order
	// ([Dispatch.Join]).
	waiting []T
	// hurried is the keys a person's message had no room to join ([Dispatch.Gather]).
	// AGED AMONG THE PEOPLE'S TURNS, never after them, or a person with a turn of older
	// mail would wait for as long as others write.
	hurried map[string]bool
}

// Mail is how a [Dispatch] reads a backend's deliveries.
type Mail[T any] struct {
	EventOf func(T) *events.Event
	Attempt func(T) Attempt
	// Size is what one encodes to.
	Size func(T) int
	// FailedWith names the failed turn that brought it back, the same for each of that
	// turn's, and "" for one that no failure did.
	FailedWith func(T) string
}

// NewDispatch is a drain's items, partitioned by key and ordered. holds is the
// consumer's ([BatchOptions.TurnHolds]), nil for none; tried is its own, kept from
// drain to drain.
func NewDispatch[T any](items []T, key BatchKeyFunc, mail Mail[T], holds TurnHolds, tried *TriedAlone) *Dispatch[T] {
	d := &Dispatch[T]{key: key, mail: mail, holds: holds, tried: tried}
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

// Rest is every item not dispatched yet: in dispatch order, then the lane mail
// that waits to join.
func (d *Dispatch[T]) Rest() []T { return append(d.planned(), d.waiting...) }

func (d *Dispatch[T]) planned() []T {
	var out []T
	for _, p := range d.parts {
		out = append(out, p.Items...)
	}
	return out
}

// LaneRoom is what a lane read before the next partition may take: what the drain
// still holds leaves, but the first event whatever its size, and nothing while
// earlier lane mail waits to join, which it must not overtake.
func (d *Dispatch[T]) LaneRoom(maxBatch int) *Filling {
	f := NewFilling(maxBatch)
	f.bytes = d.held()
	if len(d.waiting) > 0 {
		f.Close()
	}
	return f
}

// Join adds lane mail that landed mid-drain: partitioned and ordered again, so
// the lane's partitions run next and an item the drain held under the same key
// joins their turn. What would take the drain past [MaxDrainBytes] waits for a
// partition to leave it, and what came after it too; but one whose key the drain
// holds nothing of runs next all the same, a turn of its own.
func (d *Dispatch[T]) Join(lane []T) {
	d.waiting = append(d.waiting, lane...)
	d.admit()
}

// Gather decides, BEFORE EVERY PARTITION RUNS, what goes with the mail a drain holds of
// what its consumer keeps: kept, taken in hand and not run. NOTHING OVERTAKES WITHIN A
// CONVERSATION, so each the drain holds mail of takes what is kept of it, by the events'
// instants as [OrderForDispatch] has them, up to one turn ([Dispatch.turnOf]): of maxBatch,
// [MaxDrainBytes] and what its consumer says that a turn holds.
//
// joins is what goes in, for the consumer to keep no more and to [Dispatch.Take]; later
// what had no room, which has left the drain and is the consumer's to keep, unspent,
// behind what goes ahead of it. A conversation the drain holds nothing of is not looked
// at, and none waits for another's. It asks for no [Attempt], as [Dispatch.Next] does not,
// but asks the consumer, so NO BACKEND CALLS IT UNDER A LOCK.
func (d *Dispatch[T]) Gather(kept []T, maxBatch int) (joins, later []T) {
	held := map[string][]T{}
	isKept := map[*events.Event]bool{}
	// WHAT IS KEPT AHEAD OF WHAT CAME LATER, where one instant has both.
	for _, item := range kept {
		if d.Holds(item) {
			key := d.keyOf(item)
			held[key] = append(held[key], item)
			isKept[d.mail.EventOf(item)] = true
		}
	}
	// WHERE NOTHING IS KEPT the drain's own counts have decided already, and lane mail
	// that waits for room ([Dispatch.Join]) goes on waiting: only the consumer is asked.
	joined, planned := maps.Clone(held), map[string]int{}
	for _, item := range d.planned() {
		key := d.keyOf(item)
		held[key] = append(held[key], item)
		planned[key]++
	}
	for _, item := range d.waiting {
		if key := d.keyOf(item); joined[key] != nil {
			held[key] = append(held[key], item)
		}
	}
	leaves := map[*events.Event]bool{}
	d.hurried = map[string]bool{}
	for key, items := range held {
		most := maxBatch
		if joined[key] == nil {
			most = max(maxBatch, planned[key])
		}
		ordered, n := d.turnOf(key, items, most)
		for i, item := range ordered {
			ev, fits := d.mail.EventOf(item), i < n
			if !fits && Prioritized(ev) {
				d.hurried[key] = true
			}
			switch {
			case fits && isKept[ev]:
				joins = append(joins, item)
			case !fits && !isKept[ev]:
				later = append(later, item)
				leaves[ev] = true
			}
		}
	}
	left := func(item T) bool { return leaves[d.mail.EventOf(item)] }
	for i := range d.parts {
		d.parts[i].Items = slices.DeleteFunc(d.parts[i].Items, left)
	}
	d.parts = slices.DeleteFunc(d.parts, func(p Partition[T]) bool { return len(p.Items) == 0 })
	d.waiting = slices.DeleteFunc(d.waiting, left)
	return joins, later
}

// heldTurn is a question to the consumer and its answer: of the messages ids, in this
// order, a turn holds the first n.
type heldTurn struct {
	ids []uuid.UUID
	n   int
}

// turnOf is one conversation's items in the order they are taken in, and how many of the
// first are one turn. WHAT FAILED TOGETHER GOES FIRST AND WHOLE, ahead of an older message
// that came late: it was one turn, so it fits as one, and split it would be another turn
// than the one that failed. Everything else follows by the events' instants, up to the
// first that does not fit. One item is always a turn.
//
// THE CONSUMER IS ASKED ABOUT ALL OF THEM FIRST, which is nearly always the answer, and
// else by halves; again only once the items are others.
func (d *Dispatch[T]) turnOf(key string, items []T, maxBatch int) ([]T, int) {
	units := d.units(items)
	items = slices.Concat(units...)
	// ends is where the turn may end: behind each unit that fits.
	var ends []int
	turn, n := NewFilling(maxBatch), 0
	for i, unit := range units {
		with, took := *turn, 0
		for took < len(unit) && with.Takes(d.mail.Size(unit[took]), 0) {
			took++
		}
		if took < len(unit) {
			if i == 0 {
				ends = upTo(took)
			}
			break
		}
		*turn, n = with, n+took
		ends = append(ends, n)
	}
	n = ends[len(ends)-1]
	if d.holds == nil || n == 1 {
		return items, n
	}
	ids := make([]uuid.UUID, n)
	for i, item := range items[:n] {
		ids[i] = d.id(item)
	}
	if last, ok := d.asked[key]; ok && slices.Equal(last.ids, ids) {
		return items, last.n
	}
	if !d.fit(items[:n]) {
		ends = ends[:len(ends)-1]
		if len(ends) == 0 || ends[0] > 1 && !d.fit(items[:ends[0]]) {
			// ONE THAT NO LONGER FITS: what its texts are rendered with has changed
			// since, or what failed meanwhile shares its wait.
			ends = upTo(len(units[0]) - 1)
		}
		n = ends[sort.Search(len(ends)-1, func(i int) bool { return !d.fit(items[:ends[i+1]]) })]
	}
	if d.asked == nil {
		d.asked = map[string]heldTurn{}
	}
	d.asked[key] = heldTurn{ids: ids, n: n}
	return items, n
}

// upTo is 1 to n.
func upTo(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i + 1
	}
	return out
}

// units is items as they may be parted: what failed together, the oldest such turn first,
// then each of the others.
func (d *Dispatch[T]) units(items []T) [][]T {
	slices.SortStableFunc(items, d.byInstant)
	var failed, rest [][]T
	at := map[string]int{}
	for _, item := range items {
		with := d.mail.FailedWith(item)
		if with == "" {
			rest = append(rest, []T{item})
			continue
		}
		i, ok := at[with]
		if !ok {
			i = len(failed)
			at[with], failed = i, append(failed, nil)
		}
		failed[i] = append(failed[i], item)
	}
	return append(failed, rest...)
}

func (d *Dispatch[T]) byInstant(a, b T) int {
	return d.mail.EventOf(a).Timestamp.Compare(d.mail.EventOf(b).Timestamp)
}

// fit asks the consumer whether one turn holds items, handed over in the order the turn
// would have them in. One whose answer panics is taken to hold them, as one that is not
// asked: a question must never block delivery.
func (d *Dispatch[T]) fit(items []T) (fits bool) {
	ordered := slices.Clone(items)
	slices.SortStableFunc(ordered, d.byInstant)
	evs := make([]*events.Event, len(ordered))
	for i, item := range ordered {
		evs[i] = d.mail.EventOf(item)
	}
	defer func() {
		if r := recover(); r != nil {
			contained := panics.Recovered(panics.ScopeQueue, r)
			log.Error("turn_holds_failed", "event_count", len(evs), "panic", r, "stack", contained.Stack)
			fits = true
		}
	}()
	return d.holds(evs)
}

// Take plans what [Dispatch.Gather] had join.
func (d *Dispatch[T]) Take(joins []T) {
	if len(joins)+len(d.hurried) > 0 {
		d.plan(append(joins, d.planned()...))
	}
	d.admit()
}

// Holds reports whether the drain holds mail of item's conversation, not dispatched yet.
func (d *Dispatch[T]) Holds(item T) bool {
	key := d.keyOf(item)
	return slices.ContainsFunc(d.Rest(), func(held T) bool { return d.keyOf(held) == key })
}

func (d *Dispatch[T]) keyOf(item T) string { return safeKey(d.mail.EventOf(item), d.key) }

// admit plans what of the waiting lane mail fits now, as mail joins and as a turn
// has run: never in [Dispatch.Next], which a backend may call under the lock an
// attempt is read with. An empty drain leaves none waiting: it holds nothing of any
// key.
func (d *Dispatch[T]) admit() {
	if len(d.waiting) == 0 {
		return
	}
	items, held := d.planned(), d.held()
	keys := map[string]struct{}{}
	for _, p := range d.parts {
		keys[p.Key] = struct{}{}
	}
	n := 0
	for _, item := range d.waiting {
		size, key := d.mail.Size(item), safeKey(d.mail.EventOf(item), d.key)
		_, known := keys[key]
		if held+size > MaxDrainBytes && (known || held > MaxDrainBytes) {
			break
		}
		keys[key] = struct{}{}
		held += size
		n++
	}
	if n == 0 {
		return
	}
	items = append(items, d.waiting[:n]...)
	d.waiting = slices.Clone(d.waiting[n:])
	d.plan(items)
}

// held is what the drain's planned items encode to.
func (d *Dispatch[T]) held() int {
	total := 0
	for _, item := range d.planned() {
		total += d.mail.Size(item)
	}
	return total
}

// Replace puts what with makes of it in the place of the first item not dispatched yet
// that is the same, reporting whether there was one.
func (d *Dispatch[T]) Replace(same func(T) bool, with func(T) T) bool {
	for _, p := range d.parts {
		if i := slices.IndexFunc(p.Items, same); i >= 0 {
			p.Items[i] = with(p.Items[i])
			return true
		}
	}
	if i := slices.IndexFunc(d.waiting, same); i >= 0 {
		d.waiting[i] = with(d.waiting[i])
		return true
	}
	return false
}

// Ran is told part's outcome and answers the items that outcome settles now:
// part's own, but for two failures. One that opens a trial settles nothing: its
// items are next, each alone, their deliveries unspent. One that ends a trial
// settles the messages it leaves untried too. The lane mail that waited for part to
// leave joins what is left.
func (d *Dispatch[T]) Ran(part Partition[T], outcome Outcome) []T {
	settled := d.settles(part, outcome)
	d.admit()
	return settled
}

func (d *Dispatch[T]) settles(part Partition[T], outcome Outcome) []T {
	switch outcome {
	case OutcomeAck:
		d.tried.succeeded(part.Key)
		for _, item := range part.Items {
			d.tried.forget(d.id(item))
		}
		return part.Items
	case OutcomeNak:
		return d.failed(part)
	default:
		for _, item := range part.Items {
			if outcome != OutcomeAside && d.mail.Attempt(item).last() {
				d.tried.forget(d.id(item))
			}
		}
		return part.Items
	}
}

func (d *Dispatch[T]) failed(part Partition[T]) []T {
	reached := func(item T) bool { return d.mail.Attempt(item).Nth >= aloneAfter }
	if len(part.Items) == 1 {
		item := part.Items[0]
		settled := part.Items
		if (reached(item) || d.trying(item)) &&
			d.tried.failed(d.id(item), part.Key, d.mail.Attempt(item).Nth) {
			settled = append(settled, d.endTrial(part.Key)...)
		}
		if d.mail.Attempt(item).last() {
			d.tried.forget(d.id(item))
		}
		return settled
	}
	if !slices.ContainsFunc(part.Items, reached) {
		return part.Items
	}
	ids := make(map[uuid.UUID]int, len(part.Items))
	for _, item := range part.Items {
		ids[d.id(item)] = d.mail.Attempt(item).Nth
	}
	d.tried.open(part.Key, ids)
	log.Info("batch_tried_alone", "batch_key", part.Key, "event_count", len(ids),
		"detail", "the batch keeps failing, so its messages are tried one at a time to tell "+
			"one that fails from the others; while none succeeds the rest go back untried")
	d.plan(append(slices.Clone(part.Items), d.planned()...))
	return nil
}

// endTrial takes key's messages still to be tried alone out of the plan: they go
// back untried, and are the first of the next trial.
func (d *Dispatch[T]) endTrial(key string) []T {
	var out []T
	d.parts = slices.DeleteFunc(d.parts, func(p Partition[T]) bool {
		if p.Key != key || !d.trying(p.Items[0]) {
			return false
		}
		out = append(out, p.Items...)
		return true
	})
	return out
}

// plan partitions and orders items, each partition divided by [Dispatch.divide].
func (d *Dispatch[T]) plan(items []T) {
	var parts []Partition[T]
	for _, p := range PartitionByKey(items, d.key, d.mail.EventOf) {
		for _, part := range d.divide(p) {
			part.Hurried = d.hurried[p.Key]
			parts = append(parts, part)
		}
	}
	d.parts = OrderForDispatch(parts, d.mail.EventOf)
	d.longestUntriedFirst()
}

// longestUntriedFirst orders each key's trial, in the places its messages have in
// the plan, by their last turn alone, those that never had one first. In dispatch
// order the same few at the front would end every trial.
func (d *Dispatch[T]) longestUntriedFirst() {
	places := map[string][]int{}
	for i, p := range d.parts {
		if d.trying(p.Items[0]) {
			places[p.Key] = append(places[p.Key], i)
		}
	}
	lastAlone := func(p Partition[T]) int { return d.tried.get(d.id(p.Items[0])).turn }
	for _, at := range places {
		turns := make([]Partition[T], len(at))
		for i, place := range at {
			turns[i] = d.parts[place]
		}
		slices.SortStableFunc(turns, func(a, b Partition[T]) int { return cmp.Compare(lastAlone(a), lastAlone(b)) })
		for i, place := range at {
			d.parts[place] = turns[i]
		}
	}
}

// divide is p as the turns it takes: a message owed a turn alone by itself, those
// known to be to blame together, and the rest together, but for new mail beside a
// message that has failed alone, which has its first turn without it.
func (d *Dispatch[T]) divide(p Partition[T]) []Partition[T] {
	var out []Partition[T]
	var blamed, rest []T
	held := false
	for _, item := range p.Items {
		tried := d.tried.get(d.id(item))
		switch {
		case d.owedAlone(item):
			out = append(out, Partition[T]{Key: p.Key, Items: []T{item}})
		case tried.apart:
			blamed = append(blamed, item)
		default:
			held = held || tried.alone > 0
			rest = append(rest, item)
		}
	}
	var fresh []T
	if held {
		isNew := func(item T) bool { return d.mail.Attempt(item).Nth <= 1 }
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
	if ev := d.mail.EventOf(item); ev != nil {
		return ev.ID
	}
	return uuid.Nil
}

// trying reports whether item is one of a trial's still to run.
func (d *Dispatch[T]) trying(item T) bool {
	return d.tried.get(d.id(item)).trying == d.mail.Attempt(item).Nth
}

// owedAlone reports whether item's next turn is its own: in a trial, at its last
// delivery, or late in its budget where it has had none so late.
func (d *Dispatch[T]) owedAlone(item T) bool {
	now := d.mail.Attempt(item)
	had := Attempt{Nth: d.tried.get(d.id(item)).alone, Budget: now.Budget}
	return d.trying(item) || now.last() || now.late() && !had.late()
}
