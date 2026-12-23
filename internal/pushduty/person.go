package pushduty

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/personpush"
	"github.com/crewlet/crewlet/internal/pushdevice"
	"github.com/crewlet/crewlet/internal/webpush"
)

const (
	// seenAfter is how long after a thing came its person must still have been
	// using a dashboard to have seen it there. A MINUTE: time to look up, and
	// more than two nodes' clocks are apart.
	seenAfter = time.Minute

	// tellWithin is how long after it came a thing is still news: what an
	// outage, a do-not-disturb or a week away kept from being told is told once
	// after it, and nothing older rings a phone.
	tellWithin = 7 * day

	// settledAfter is how long whole answers of its source must have been
	// without a thing for it to wait no longer: a condition that clears and is
	// back within it is the same one, and so is a row a node lagged on.
	settledAfter = 10 * time.Minute

	// datedKept is how old what was told of a dated thing gets before it is
	// dropped once the thing waits no longer. PAST [tellWithin], so a notice
	// marked unread again is never news a second time.
	datedKept = tellWithin + day

	// mostSingles is the most things of a group a device is told of one by one
	// at a look; more are one message that names the newest.
	mostSingles = 3

	// burst is the most messages of a group a device takes within burstWithin.
	// What is new past it waits and is told together: a busy room rings five
	// times in ten minutes, not fifty.
	burst       = 5
	burstWithin = 10 * time.Minute

	// warnUnseen is how long a browser has not opened the dashboard when it is
	// told that its messages are about to end ([pushdevice.MaxUnseen]): a week
	// to press it in.
	warnUnseen = pushdevice.MaxUnseen - 7*day
)

// sourceDevice is where a record keeps what a device was told of itself, beside
// the parts of the engine things wait in.
const sourceDevice personpush.Source = "device"

// person is what the holder knows of one person between its looks.
type person struct {
	id uuid.UUID

	// told is their record as it was read or is to be written, dirty that it is
	// to be.
	told  coord.PushTold
	dirty bool

	// first is each source that has not answered since the record began. What
	// its first answer holds undated was there when they turned notifications
	// on, for all anybody can tell, and is not news. ANY ANSWER, whole or not:
	// one that never is would otherwise have none for as long as it is not.
	first map[personpush.Source]bool

	// things is what waits on them, and what did until lately, by source and
	// entry; whole is when the last look that read a source whole began.
	things map[personpush.Source]map[string]*thing
	whole  map[personpush.Source]time.Time

	// sent is when each device took its last messages of each group.
	sent map[sentTo][]time.Time

	// next is when each part of [slower] is read next.
	next map[personpush.Source]time.Time
	// unread is the sources that failed at the last look, so that each failure
	// is logged as it begins and not at every look.
	unread map[personpush.Source]bool
}

type sentTo struct {
	device string
	group  personpush.Group
}

// thing is one thing that waits on a person, or did until lately.
type thing struct {
	// item is what the last look that had it read, zero for what an earlier
	// holder told and this one has not seen wait; entry is what it is recorded
	// under.
	item  personpush.Item
	entry string

	// came is when it came to wait on them, or came to say something new, as
	// far as this holder can tell; look is the last look that had it, and gone
	// the first whose source was read whole without it, zero while it waits.
	came, look, gone time.Time

	// left is each device it is news to that has not taken it.
	left map[string]bool
}

// look is one reading of what waits on a person, and what it is judged by.
type look struct {
	// at is when it began.
	at time.Time
	// used is when they last used a dashboard, zero where no node has heard of
	// it.
	used time.Time
	// hold keeps everything back for now: they are using a dashboard, or asked
	// not to be disturbed.
	hold bool

	waits   personpush.Waits
	devices []pushdevice.To
}

// begin is somebody who has just turned notifications on.
func begin(id uuid.UUID) *person {
	p := resume(id, coord.PushTold{Person: id.String()})
	// WRITTEN EVEN WHERE NOTHING WAITS, so that the next holder does not take
	// what comes until then for what was there already.
	p.dirty = true
	for _, src := range personpush.Sources() {
		p.first[src] = true
	}
	return p
}

// resume is somebody an earlier holder, or none, told of what told says.
func resume(id uuid.UUID, told coord.PushTold) *person {
	return &person{id: id, told: told, first: map[personpush.Source]bool{},
		things: map[personpush.Source]map[string]*thing{}, whole: map[personpush.Source]time.Time{},
		sent: map[sentTo][]time.Time{}, next: map[personpush.Source]time.Time{},
		unread: map[personpush.Source]bool{}}
}

// see takes a look in: what came since, what they have seen, whom the rest is
// news to, and what waits no longer.
func (p *person) see(l look) {
	for _, item := range l.waits.Items {
		p.decide(p.sight(item, l.at), l)
	}
	for _, src := range personpush.Sources() {
		if l.waits.Answered(src) {
			delete(p.first, src)
		}
		if l.waits.Whole(src) {
			p.settle(src, l.at)
			p.whole[src] = l.at
		}
	}
}

// sight is item as the holder follows it, come anew where it has something new
// to say.
func (p *person) sight(item personpush.Item, at time.Time) *thing {
	entry := entryOf(item)
	of := p.things[item.Source]
	if of == nil {
		of = map[string]*thing{}
		p.things[item.Source] = of
	}
	t := of[entry]
	if t == nil || t.item.Source == "" || saysMore(item, t.item) {
		t = &thing{entry: entry, came: p.came(item, at)}
		of[entry] = t
	}
	t.item, t.look, t.gone = item, at, time.Time{}
	return t
}

// saysMore reports a thing with something new to say since it was before.
func saysMore(now, before personpush.Item) bool {
	if now.At.IsZero() {
		return before.At.IsZero() && now.Mark > before.Mark
	}
	return now.At.After(before.At)
}

// came is when item came to wait, as far as a look begun at at can tell.
//
// NO EARLIER THAN THE LAST LOOK THAT DID NOT HAVE IT, whatever it says of
// itself: a row this node applied late was on no screen until then, so somebody
// who used a dashboard in between has not seen it.
func (p *person) came(item personpush.Item, at time.Time) time.Time {
	came := item.At
	if came.IsZero() || came.After(at) {
		return at
	}
	if without := p.whole[item.Source]; came.Before(without) {
		return without
	}
	return came
}

// decide says what becomes of a thing that waits: told already, seen, nobody's,
// or news, owed to each device that takes its group.
func (p *person) decide(t *thing, l look) {
	known, dated := p.known(t), !t.item.At.IsZero()
	// HOW OLD IT IS IS WHAT IT SAYS ITSELF, and only what they have seen turns
	// on when this node had it: a notice marked unread again is as old as ever.
	from := t.item.At
	if !dated {
		from = t.came
	}
	switch {
	case !known && !dated && p.first[t.item.Source]:
		p.record(t)
	case !known && !dated && p.full():
		// WHAT CANNOT BE REMEMBERED IS NOT TOLD: it would be told again at
		// every look.
	case !known && dated && from.Before(l.since()):
		// IT WAITED BEFORE THEY TURNED NOTIFICATIONS ON.
	case l.at.Sub(from) > tellWithin:
		t.left = nil
	case l.used.Sub(t.came) >= seenAfter:
		t.left = nil
		p.record(t)
	default:
		// A THING TOLD ALREADY is owed to whichever device has not taken it.
		takes := map[string]bool{}
		for _, to := range l.devices {
			if slices.Contains(to.Groups, t.item.Group) && (!known || t.left[to.ID]) {
				takes[to.ID] = true
			}
		}
		if t.left = takes; len(takes) == 0 {
			p.record(t)
		}
	}
}

// since is when this person's first device was turned on. A MINUTE BEFORE: the
// coordination store dates that, and other nodes what waits.
func (l look) since() time.Time {
	first := slices.MinFunc(l.devices, func(a, b pushdevice.To) int { return a.AddedAt.Compare(b.AddedAt) })
	return first.AddedAt.Add(-time.Minute)
}

// known reports what the record already holds of a thing: that it was told, or
// need not be. ONE THAT WAS DATED AND NO LONGER IS, or the other way about, is
// the same thing: a held call is dated once it is escalated.
func (p *person) known(t *thing) bool {
	at, dated := p.told.Dated[string(t.item.Source)][t.entry]
	mark, marked := p.told.Marked[string(t.item.Source)][t.entry]
	if t.item.At.IsZero() {
		return dated || marked && t.item.Mark <= mark
	}
	return marked || dated && !t.item.At.After(at) || !t.item.At.After(p.told.Before)
}

// record puts a thing on the record as it is now, if it is not there yet.
func (p *person) record(t *thing) {
	src := string(t.item.Source)
	if t.item.At.IsZero() {
		mark, held := p.told.Marked[src][t.entry]
		if held && t.item.Mark <= mark || !held && p.full() {
			return
		}
		drop(p.told.Dated, src, t.entry)
		p.told.Marked = put(p.told.Marked, src, t.entry, t.item.Mark)
		p.dirty = true
		return
	}
	at, held := p.told.Dated[src][t.entry]
	if held && !t.item.At.After(at) || !t.item.At.After(p.told.Before) {
		return
	}
	drop(p.told.Marked, src, t.entry)
	p.told.Dated = put(p.told.Dated, src, t.entry, t.item.At.UTC())
	p.dirty = true
	p.trim()
}

// full reports that the record's undated half holds as many things as it may.
// None of them says which is the oldest, so none makes room for another.
func (p *person) full() bool { return count(p.told.Marked) >= coord.MaxPushToldMarked }

// trim keeps the dated half of the record within its bound: past it the oldest
// go, and everything up to the newest of those counts as told.
func (p *person) trim() {
	over := count(p.told.Dated) - coord.MaxPushToldDated
	if over <= 0 {
		return
	}
	type told struct {
		source, entry string
		at            time.Time
	}
	var all []told
	for source, entries := range p.told.Dated {
		for entry, at := range entries {
			all = append(all, told{source, entry, at})
		}
	}
	slices.SortFunc(all, func(a, b told) int {
		return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.source, b.source), cmp.Compare(a.entry, b.entry))
	})
	for _, t := range all[:over] {
		drop(p.told.Dated, t.source, t.entry)
	}
	p.told.Before = all[over-1].at
}

// settle takes in a whole answer of src begun at at: what it has been without
// for [settledAfter] waits no longer, and is news if it ever comes back.
func (p *person) settle(src personpush.Source, at time.Time) {
	of := p.things[src]
	if of == nil {
		of = map[string]*thing{}
		p.things[src] = of
	}
	// WHAT AN EARLIER HOLDER TOLD AND THIS ONE HAS NOT SEEN WAIT goes by the
	// same rule.
	for _, entries := range [][]string{entriesOf(p.told.Dated, src), entriesOf(p.told.Marked, src)} {
		for _, entry := range entries {
			if of[entry] == nil {
				of[entry] = &thing{entry: entry}
			}
		}
	}
	for entry, t := range of {
		if t.look.Equal(at) {
			continue
		}
		if t.gone.IsZero() {
			t.gone = at
		}
		if at.Sub(t.gone) < settledAfter {
			continue
		}
		delete(of, entry)
		if told, held := p.told.Dated[string(src)][entry]; !held || at.Sub(told) > datedKept {
			p.dirty = drop(p.told.Dated, string(src), entry) || p.dirty
		}
		p.dirty = drop(p.told.Marked, string(src), entry) || p.dirty
	}
}

// took takes in what became of one message to a device.
func (p *person) took(device string, m sending, became webpush.Outcome, at time.Time) {
	switch became {
	case webpush.Delivered, webpush.Refused:
		// TOLD, OR NEVER TO BE: a message its push service will not have as it
		// is would be refused again at every look.
		for _, t := range m.things {
			p.record(t)
		}
		to := sentTo{device, m.group}
		p.sent[to] = append(p.sent[to], at)
	case webpush.Gone:
	default:
		return
	}
	for _, t := range m.things {
		delete(t.left, device)
	}
}

// room is how many more messages of a group a device may take at at.
func (p *person) room(to sentTo, at time.Time) int {
	p.sent[to] = slices.DeleteFunc(p.sent[to], func(sent time.Time) bool { return at.Sub(sent) >= burstWithin })
	return burst - len(p.sent[to])
}

// entryOf is what an item is recorded under: a digest of its key, short enough
// for hundreds to fit a record. Forty-eight bits: two of one person's few
// hundred things meet once in some billions of people.
func entryOf(item personpush.Item) string {
	sum := sha256.Sum256([]byte(item.Key()))
	return base64.RawURLEncoding.EncodeToString(sum[:6])
}

// The two halves of a record, by source and entry.

func put[V any](told map[string]map[string]V, source, entry string, v V) map[string]map[string]V {
	if told == nil {
		told = map[string]map[string]V{}
	}
	if told[source] == nil {
		told[source] = map[string]V{}
	}
	told[source][entry] = v
	return told
}

// drop takes an entry out, and its source with the last of them, and reports
// whether there was one.
func drop[V any](told map[string]map[string]V, source, entry string) bool {
	if _, held := told[source][entry]; !held {
		return false
	}
	delete(told[source], entry)
	if len(told[source]) == 0 {
		delete(told, source)
	}
	return true
}

func count[V any](told map[string]map[string]V) int {
	var n int
	for _, entries := range told {
		n += len(entries)
	}
	return n
}

func entriesOf[V any](told map[string]map[string]V, src personpush.Source) []string {
	return slices.Collect(maps.Keys(told[string(src)]))
}
