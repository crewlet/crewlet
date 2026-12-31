package fleetkeys_test

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/cryptotest"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleetkeys"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// How many worlds there are, how much happens in each, and how long everything may take afterwards until all is as it should be: a
// node that hears nothing asks again within a minute, and two of them have to hear of each other for a renewal to end.
const (
	worlds     = 120
	happenings = 120
	calmTime   = 5 * time.Minute
)

// anew is how old a key is before the next request renews it, in a world where all of it takes seconds.
const anew = 300 * time.Millisecond

// world is a fleet whose nodes start and stop and renew the keys, whose store and disks are lost or come back from a backup, and whose person
// changes the key in its files.
// Each call of the store takes a while before and after it does what it is asked, and how long is drawn. So each world is
// another order in which all of it may come about, and is the same in every run, the names of its keys too, but where two things
// fall on one instant.
type world struct {
	ctx  context.Context // ends once the world is over
	seed uint64
	// passes waits until d has passed on the bubble's clock, or ctx is over.
	passes func(ctx context.Context, d time.Duration) error

	mu   sync.Mutex
	calm bool // no call fails any more
	// changes is whether the person changes the key in the files.
	changes bool
	store   *coordmemory.Fleet
	life    context.Context // ends once the store is lost
	lost    context.CancelFunc
	lives   int  // how many stores there were before it
	logs    bool // somebody who had a key made the logs, by which the fleet is no new one
	backup  *backup
	back    int // how often the fleet came back from one
	drawn   map[string]int
	nodes   []*member
	sealed  map[string]bool            // the keys that anything is sealed under
	there   map[string]time.Time       // since when each key is in this store
	renewed map[string]map[string]bool // under which others a session signed under each key was renewed
	over    []ended
	wrong   []string
	sum     sum

	doing sync.WaitGroup
}

// backup is the fleet as somebody keeps it: the store, each node's disk, and what anything was sealed under by then.
type backup struct {
	store  []coord.FleetKey
	disks  []map[string]coord.FleetKey
	sealed map[string]bool
	logs   bool
}

// ended is a sign-out that is over.
type ended struct {
	op    string
	life  int                         // the store's in which it was asked for last
	there map[string]bool             // the keys that were anywhere as it was asked for first
	on    map[*member]*fleetkeys.Keys // the nodes that it was over on, as they ran then
}

// sum counts what came about in all worlds.
type sum struct {
	starts, crashes, stores, disks, files, commands, late, sealed, renewed, unlisted, looked int
	asked, signedOut, restored                                                               int // how often everybody was to be signed out, and was
}

// with is s and what came about in another world.
func (s sum) with(o sum) sum {
	return sum{s.starts + o.starts, s.crashes + o.crashes, s.stores + o.stores, s.disks + o.disks, s.files + o.files,
		s.commands + o.commands, s.late + o.late, s.sealed + o.sealed, s.renewed + o.renewed, s.unlisted + o.unlisted, s.looked + o.looked,
		s.asked + o.asked, s.signedOut + o.signedOut, s.restored + o.restored}
}

// member is one of its nodes.
type member struct {
	name   string
	starts int
	own    *disk
	file   []string
	keys   *fleetkeys.Keys // while it runs
	in     int             // the store's life that it started in
	run    context.Context // ends as it stops
	stop   context.CancelFunc

	// said is its last word to the others, by which they find it among those that run since listed, zero while they don't. It is found
	// for a while after it stopped, until gone, and isn't until mute has passed, for as long as nothing is heard of it.
	said               fleetkeys.Said
	listed, gone, mute time.Time
}

// stops ends the node as it runs. NOTHING IS SEALED BY IT FROM THEN ON, though some of what it does still comes to its end.
func (n *member) stops() {
	n.keys, n.gone = nil, time.Now().Add(200*time.Millisecond)
	if n.stop != nil {
		n.stop()
	}
}

// never says that something came about that mustn't.
func (w *world) never(format string, args ...any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.wrong = append(w.wrong, fmt.Sprintf(format, args...))
}

// draw is a number below n, the same for what in every run of a world, whoever else draws meanwhile.
func (w *world) draw(what string, n int) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.drawn[what]++
	h := fnv.New64a()
	_, _ = fmt.Fprint(h, what, w.drawn[what]) // It never fails.
	return rand.New(rand.NewPCG(w.seed, h.Sum64())).IntN(n)
}

// waits is a while that who waits: a millisecond at most, or once in a while much longer than all that goes on at once.
func (w *world) waits(ctx context.Context, who string) error {
	d := time.Duration(1 + w.draw(who+" waits", int(time.Millisecond)))
	if w.draw(who+" is held up", 12) == 0 {
		d *= 200
	}
	return w.passes(ctx, d)
}

var errNoAnswer = errors.New("no answer")

// fails is a call that gets no answer, which may have done what it was asked all the same.
func (w *world) fails(who string) bool {
	w.mu.Lock()
	calm := w.calm
	w.mu.Unlock()
	return !calm && w.draw(who+" fails", 25) == 0
}

// at is the store as it is now.
func (w *world) at() (*coordmemory.Fleet, context.Context) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.store, w.life
}

// link is how one start of a node reaches the store.
type link struct {
	w    *world
	who  string
	back int // how often the fleet had come back from a backup as the node started
}

// FleetKeys answers no more than [coord.FleetKeyRecords] promises: each that was there as it began, as it was then or as it was
// written since, and of those that were made since any or none.
func (l *link) FleetKeys(ctx context.Context) ([]coord.FleetKey, error) {
	if err := l.w.waits(ctx, l.who); err != nil {
		return nil, err
	}
	store, life := l.w.at()
	then, err := store.FleetKeys(ctx)
	if err != nil {
		return nil, err
	}
	if err := l.w.waits(ctx, l.who); err != nil {
		return nil, err
	}
	since, err := store.FleetKeys(ctx)
	if err != nil {
		return nil, err
	}
	if life.Err() != nil || l.w.fails(l.who) {
		return nil, errNoAnswer
	}
	if l.w.draw(l.who+" is the last that it answers", 60) == 0 {
		l.w.loses(false)
	}
	var out []coord.FleetKey
	for _, is := range since {
		i := slices.IndexFunc(then, func(was coord.FleetKey) bool { return was.Name() == is.Name() })
		earlier := l.w.draw(l.who+" reads "+is.Name(), 2) == 0
		switch {
		case !earlier:
			out = append(out, is)
		case i >= 0:
			out = append(out, then[i])
		}
	}
	return out, l.w.waits(ctx, l.who)
}

func (l *link) CreateFleetKey(ctx context.Context, k coord.FleetKey) (coord.FleetKey, bool, error) {
	return l.writes(ctx, k, (*coordmemory.Fleet).CreateFleetKey)
}

func (l *link) UpdateFleetKey(ctx context.Context, k coord.FleetKey) (coord.FleetKey, bool, error) {
	return l.writes(ctx, k, (*coordmemory.Fleet).UpdateFleetKey)
}

// writes is a write that may come long after whoever made it has gone, AND TO ANOTHER STORE than the one that it goes by what was read
// from. The versions begin anew there, so that it may be taken all the same.
func (l *link) writes(ctx context.Context, k coord.FleetKey,
	write func(*coordmemory.Fleet, context.Context, coord.FleetKey) (coord.FleetKey, bool, error)) (coord.FleetKey, bool, error) {

	comes := func() (coord.FleetKey, bool, error) {
		l.w.mu.Lock()
		defer l.w.mu.Unlock()
		if l.back != l.w.back {
			return coord.FleetKey{}, false, errNoAnswer // Each node was stopped, and so was the broker, with all that was under way to it.
		}
		stored, ok, err := write(l.w.store, l.w.ctx, k)
		if _, was := l.w.there[k.ID]; ok && !was {
			l.w.there[k.ID] = time.Now()
		}
		return stored, ok, err
	}
	if err := l.w.waits(ctx, l.who); err != nil {
		if l.w.draw(l.who+" writes late", 2) == 0 {
			l.w.doing.Go(func() {
				if l.w.waits(l.w.ctx, l.who+" late") == nil {
					l.w.counts(func(s *sum) { s.late++ })
					_, _, _ = comes()
				}
			})
		}
		return coord.FleetKey{}, false, err
	}
	stored, ok, err := comes()
	if err == nil {
		if ok && k.Use > 1 {
			l.w.counts(func(s *sum) { s.renewed++ })
		}
		err = l.w.waits(ctx, l.who)
	}
	if err != nil || l.w.fails(l.who) {
		return coord.FleetKey{}, false, errors.Join(errNoAnswer, err)
	}
	return stored, ok, nil
}

// WatchFleetKeys hands on what the store says after a while each, until the store is lost or the watch ends by itself.
func (l *link) WatchFleetKeys(ctx context.Context) (<-chan coord.FleetKeyUpdate, error) {
	if err := l.w.waits(ctx, l.who); err != nil {
		return nil, err
	}
	if l.w.fails(l.who) {
		return nil, errNoAnswer
	}
	store, life := l.w.at()
	ctx, stop := context.WithCancel(ctx)
	context.AfterFunc(life, stop) //nolint:contextcheck // the store's own life ends the watch, whoever asked for it
	from, err := store.WatchFleetKeys(ctx)
	if err != nil {
		stop()
		return nil, err
	}
	out := make(chan coord.FleetKeyUpdate)
	l.w.doing.Go(func() {
		defer close(out)
		defer stop()
		for u := range from {
			if l.w.waits(ctx, l.who+" hears") != nil || l.w.fails(l.who+" hears") {
				return
			}
			select {
			case out <- u:
			case <-ctx.Done():
				return
			}
		}
	})
	return out, nil
}

// drive is how one start of a node reaches its disk, which takes its time too. What isn't on it as the node stops doesn't come there.
type drive struct {
	*disk
	to *link
}

func (d drive) KeepFleetKeys(ctx context.Context, keys []coord.FleetKey) error {
	if err := d.to.w.waits(ctx, d.to.who+" keeps"); err != nil {
		return err
	}
	return d.disk.KeepFleetKeys(ctx, keys)
}

func (w *world) counts(so func(*sum)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	so(&w.sum)
}

// command has somebody seal something on a node that is stopped, with nothing but what it keeps.
func (w *world) command(n *member) {
	w.mu.Lock()
	defer w.mu.Unlock()
	ring, err := fleetkeys.Kept(w.ctx, node(n.name, nil, n.own, n.file...))
	if err != nil {
		w.wrong = append(w.wrong, fmt.Sprintf("a command on %s is refused: %v", n.name, err))
		return
	}
	is, _ := ring.Ring()
	w.sealed[is.ActiveID] = true
	w.sum.commands++
}

// runs has a node start and work until it is stopped, over and over.
//
//fixedwait:bubble
func (w *world) runs(n *member) {
	for w.ctx.Err() == nil {
		if w.draw(n.name+" is given a command", 4) == 0 {
			w.command(n)
		}
		ctx, stop := context.WithCancel(w.ctx)
		w.mu.Lock()
		w.sum.starts++
		n.starts++
		to := &link{w: w, who: fmt.Sprintf("%s.%d", n.name, n.starts), back: w.back}
		cfg, in := node(n.name, to, drive{n.own, to}, n.file...), w.lives
		n.run, n.stop = ctx, stop
		w.mu.Unlock()
		cfg.New = func(context.Context) error {
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.logs {
				return errors.New("there are logs")
			}
			return nil
		}
		keys, err := fleetkeys.Open(ctx, cfg)
		if errors.Is(err, fleetkeys.ErrShut) {
			w.never("%s doesn't open the fleet's keys, though its file was changed as it should be: %v", to.who, err)
		}
		if err == nil {
			w.mu.Lock()
			if ctx.Err() == nil {
				n.keys, n.in, w.logs, w.sealed[active(keys)], n.listed = keys, in, true, true, time.Time{}
			}
			w.mu.Unlock()
			w.doing.Go(func() { w.tells(ctx, n, to.who, keys) })
			w.doing.Go(func() { w.tends(ctx, n, to.who, keys) })
			keys.Follow(ctx, to.WatchFleetKeys, func() { w.renewsSessions(keys) })
		}
		stop()
		_ = w.waits(w.ctx, n.name+" is down")
		if w.draw(n.name+" is away", 6) == 0 { // Or no node would have a key that the others don't.
			_ = w.passes(w.ctx, time.Duration(1+w.draw(n.name+" is away for", int(3*time.Second))))
		}
	}
}

// tells has the others hear what a node says of its keys, a while after each change, for as long as it runs.
//
//fixedwait:bubble
func (w *world) tells(ctx context.Context, n *member, who string, keys *fleetkeys.Keys) {
	for w.waits(ctx, who+" tells") == nil && w.every(ctx, who+" tells", 50*time.Millisecond) == nil {
		w.mu.Lock()
		if now := time.Now(); n.keys == keys && !now.Before(n.mute) {
			if n.said = keys.Says(); n.listed.IsZero() {
				n.listed = now
			}
			w.signsAnew(keys)
			if !n.own.keeps(n.said.Newest) {
				w.wrong = append(w.wrong, fmt.Sprintf("%s says that it has %s, which it doesn't keep", n.name, n.said.Newest))
			}
		}
		w.mu.Unlock()
	}
}

// tends has a node take a renewal that is under way as far as it goes, over and over, as if it alone had to: so does each of them.
//
//fixedwait:bubble
func (w *world) tends(ctx context.Context, n *member, who string, keys *fleetkeys.Keys) {
	for w.every(ctx, who+" tends", 250*time.Millisecond) == nil {
		w.renewsKeys(ctx, n, who+" tends", keys, fleetkeys.Every)
	}
}

// renewsKeys has a node renew the keys where the one in use is older than age.
//
//fixedwait:bubble
func (w *world) renewsKeys(ctx context.Context, n *member, who string, keys *fleetkeys.Keys, age time.Duration) {
	_, _ = keys.Renew(ctx, fleettime.New(nil, nil), age, w.asksOthers(n, who, func([]*member) {}))
}

// asksOthers is how n asks the others, which asked is given each time.
//
//fixedwait:bubble
func (w *world) asksOthers(n *member, who string, asked func([]*member)) func(context.Context) ([]fleetkeys.Said, error) {
	return func(ctx context.Context) ([]fleetkeys.Said, error) {
		if err := w.waits(ctx, who+" asks"); err != nil {
			return nil, err
		}
		var said []fleetkeys.Said
		var run []*member
		w.mu.Lock()
		for _, other := range w.nodes {
			if other != n && !other.listed.IsZero() && (other.keys != nil || time.Now().Before(other.gone)) {
				said, run = append(said, other.said), append(run, other)
			}
		}
		asked(run)
		w.mu.Unlock()
		if w.fails(who + " asks") {
			return nil, errNoAnswer
		}
		return said, w.waits(ctx, who+" asks")
	}
}

// endsAll has a node sign everybody out, over and over until that is done.
//
//fixedwait:bubble
func (w *world) endsAll(ctx context.Context, n *member, who string, keys *fleetkeys.Keys) {
	w.mu.Lock()
	w.sum.asked++
	is := ended{op: fmt.Sprintf("operation-%d", w.sum.asked), there: w.has(true, nil), on: map[*member]*fleetkeys.Keys{}}
	w.mu.Unlock()
	over := false
	for range 40 {
		w.mu.Lock()
		is.life = w.lives
		w.mu.Unlock()
		did, err := keys.SignOut(ctx, fleettime.New(nil, nil), anew, is.op, w.asksOthers(n, who, func(run []*member) {
			clear(is.on)
			for _, other := range run {
				is.on[other] = other.keys
			}
		}))
		if over = err == nil && did.Waits == nil; over || w.every(ctx, who+" asks once more", 100*time.Millisecond) != nil {
			break
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !over || w.lives != is.life {
		return
	}
	w.sum.signedOut++
	is.on[n] = keys
	w.over = append(w.over, is)
	w.staysOver()
}

// renewsSessions is signsAnew, with w.mu not held yet.
func (w *world) renewsSessions(keys *fleetkeys.Keys) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.signsAnew(keys)
}

// signsAnew has whoever has a session under any key that lets people in, as keys are gone by now, get one under the key in use, which is how a
// session is renewed. w.mu is held.
func (w *world) signsAnew(keys *fleetkeys.Keys) {
	ring, _ := keys.SignIns().Ring()
	for _, key := range ring.Keys {
		if w.renewed[key.ID] == nil {
			w.renewed[key.ID] = map[string]bool{}
		}
		w.renewed[key.ID][ring.ActiveID] = true
	}
}

// staysOver holds each node to a sign-out that was over on it: NOBODY GETS IN BY A KEY THAT WAS ANYWHERE BEFORE IT, OR BY ONE THAT A SESSION UNDER
// SUCH A KEY WAS RENEWED UNDER, for as long as the node runs and the store is the same one. w.mu is held.
func (w *world) staysOver() {
	for _, n := range w.nodes {
		if n.keys != nil {
			w.signsAnew(n.keys)
		}
	}
	for _, is := range w.over {
		for n, keys := range is.on {
			if is.life == w.lives && keys != nil && n.keys == keys {
				w.letsIn(is, n)
			}
		}
	}
}

// letsIn says where n lets anybody in by a key that is ended. w.mu is held.
func (w *world) letsIn(by ended, n *member) {
	ring, _ := n.keys.SignIns().Ring()
	reached := w.reachedFrom(by.there)
	for _, key := range ring.Keys {
		switch {
		case by.there[key.ID]:
			w.wrong = append(w.wrong, fmt.Sprintf("%s lets people in by %s once %s is over, which was there before", n.name, key.ID, by.op))
		case reached[key.ID]:
			w.wrong = append(w.wrong, fmt.Sprintf("%s lets people in by %s once %s is over, under which a session from before was renewed", n.name,
				key.ID, by.op))
		}
	}
}

// reachedFrom is each key that somebody who had a session under one of those there can have one under, renewed as often as could be. w.mu is held.
func (w *world) reachedFrom(there map[string]bool) map[string]bool {
	reached := maps.Clone(there)
	for next := slices.Collect(maps.Keys(there)); len(next) > 0; next = next[1:] {
		for to := range w.renewed[next[0]] {
			if !reached[to] {
				reached[to], next = true, append(next, to)
			}
		}
	}
	return reached
}

// every waits for what a node does each d or so, and once nothing goes wrong any more far less often.
func (w *world) every(ctx context.Context, who string, d time.Duration) error {
	w.mu.Lock()
	calm := w.calm
	w.mu.Unlock()
	if calm {
		d = 30 * time.Second
	}
	return w.passes(ctx, time.Duration(1+w.draw(who+" again", int(2*d))))
}

// looks has a node that lacks a key look for it, which is in the store, so that it has it then.
func (w *world) looks(n *member, id string) {
	keys, ctx, life := n.keys, n.run, w.lives
	w.sum.looked++
	w.doing.Go(func() {
		if keys.Look(ctx) != nil {
			return
		}
		ring, _ := keys.Sealing().Ring()
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.lives == life && ring.Keys[id] == nil {
			w.wrong = append(w.wrong, fmt.Sprintf("%s lacks %s, which others seal under, even once it looked", n.name, id))
		}
	})
}

// sealsSomething has a node do so, which has to open everywhere. ONE THAT THE OTHERS HAVE FOUND AMONG THOSE THAT RUN SINCE BEFORE THE
// KEY WAS MADE HAS IT ALREADY, and any other has it once it looks.
//
//fixedwait:bubble
func (w *world) sealsSomething(n *member) {
	w.mu.Lock()
	keys, in, now := n.keys, n.in, w.lives
	w.mu.Unlock()
	if keys == nil {
		return
	}
	under := active(keys)
	if !n.own.keeps(under) {
		w.never("%s seals under %s, which it doesn't keep", n.name, under)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sealed[under] = true
	w.sum.sealed++
	for _, other := range w.nodes {
		if other.keys == nil || in != now || other.in != now {
			continue // While a store that was lost is filled again, two of them may go by a key each.
		}
		if ring, _ := other.keys.Sealing().Ring(); ring.Keys[under] != nil {
			continue
		}
		if other.listed.IsZero() || other.listed.After(w.there[under]) {
			w.looks(other, under)
			continue
		}
		w.wrong = append(w.wrong, fmt.Sprintf("%s seals under %s, which %s doesn't have, though it was there as that key was made",
			n.name, under, other.name))
	}
}

// has is each key that is anywhere: in the store, unless that doesn't count, and on the disk of each node but that one. w.mu is held.
func (w *world) has(store bool, but *member) map[string]bool {
	out := map[string]bool{}
	if store {
		held, _ := w.store.FleetKeys(w.ctx)
		for _, is := range held {
			out[is.ID] = true
		}
	}
	for _, n := range w.nodes {
		if n != but {
			n.own.mu.Lock()
			for _, is := range n.own.has {
				out[is.ID] = true
			}
			n.own.mu.Unlock()
		}
	}
	return out
}

// safe reports whether each key that anything is sealed under is among has.
func (w *world) safe(has map[string]bool) bool {
	for id := range w.sealed {
		if !has[id] {
			return false
		}
	}
	return true
}

// loses has the store lost, with the logs or without them.
func (w *world) loses(logsToo bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.empties(logsToo)
}

// empties has an empty store take the place of the one there is, unless a key would be lost with it. w.mu is held.
func (w *world) empties(logsToo bool) {
	if w.calm || !w.safe(w.has(false, nil)) {
		return
	}
	w.lost()
	w.store, w.lives, w.there = coordmemory.NewFleet(), w.lives+1, map[string]time.Time{}
	w.life, w.lost = context.WithCancel(w.ctx)
	w.logs = w.logs && !logsToo
	w.sum.stores++
}

// backsUp keeps the fleet as it is now. w.mu is held.
func (w *world) backsUp() {
	stored, _ := w.store.FleetKeys(w.ctx)
	w.backup = &backup{store: stored, sealed: maps.Clone(w.sealed), logs: w.logs}
	for _, n := range w.nodes {
		n.own.mu.Lock()
		w.backup.disks = append(w.backup.disks, maps.Clone(n.own.has))
		n.own.mu.Unlock()
	}
}

// restores stops every node and puts the store back as the backup has it, with its name and its numbers, and the disk of each node whose bit whose
// has. Any other comes back with what it has, and with what is sealed under that. What else was sealed since is gone. NOTHING THAT WAS UNDER WAY
// COMES TO THE STORE. Where a key would be lost with the fleet as it is, nobody restores it. w.mu is held.
func (w *world) restores(whose int) {
	if w.calm || w.backup == nil {
		return
	}
	disks, has, sealed := make([]*disk, len(w.nodes)), map[string]bool{}, maps.Clone(w.backup.sealed)
	for _, is := range w.backup.store {
		has[is.ID] = true
	}
	for i, n := range w.nodes {
		stays := whose>>i&1 == 0
		if disks[i] = n.own; !stays {
			disks[i] = &disk{has: maps.Clone(w.backup.disks[i])}
		}
		own, _ := disks[i].FleetKeys(w.ctx)
		for _, is := range own {
			has[is.ID], sealed[is.ID] = true, sealed[is.ID] || stays && w.sealed[is.ID]
		}
	}
	maps.DeleteFunc(sealed, func(_ string, any bool) bool { return !any })
	for id := range sealed {
		if !has[id] {
			return
		}
	}
	w.lost()
	w.store, w.logs, w.sealed = restored(w.ctx, w.backup.store), w.backup.logs, sealed
	w.lives, w.back, w.there = w.lives+1, w.back+1, map[string]time.Time{}
	w.life, w.lost = context.WithCancel(w.ctx)
	for _, is := range w.backup.store {
		w.there[is.ID] = time.Now()
	}
	for i, n := range w.nodes {
		n.stops()
		n.own, n.listed, n.gone = disks[i], time.Time{}, time.Time{}
	}
	w.sum.restored++
}

// restored is a store as it was when it had those entries.
func restored(ctx context.Context, held []coord.FleetKey) *coordmemory.Fleet {
	store := coordmemory.NewFleet()
	for _, is := range held {
		is.Version = 0
		if _, ok, err := store.CreateFleetKey(ctx, is); err != nil || !ok {
			panic(fmt.Sprintf("a store that came back takes no %s: %v", is.Name(), err))
		}
	}
	return store
}

// happens is one thing that comes about.
//
//fixedwait:bubble
func (w *world) happens() {
	n, what := w.nodes[w.draw("which node", len(w.nodes))], w.draw("what happens", 28)
	whose := w.draw("whose disks come back", 1<<len(w.nodes))
	logsToo, everybodyOut := w.draw("are the logs lost with the store", 2) == 0, w.draw("is everybody to be signed out", 2) == 0
	if what < 10 {
		w.sealsSomething(n)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.staysOver()
	switch {
	case what >= 26 && w.changes: // Another key than what the backup is under may be in the files. A person sees to that, not this.
	case what == 27:
		w.restores(whose)
	case what == 26:
		w.backsUp()
	case what >= 24:
		n.listed, n.mute = time.Time{}, time.Now().Add(time.Second)
		w.sum.unlisted++
	case what >= 20 && n.keys != nil:
		keys, ctx, who := n.keys, n.run, fmt.Sprintf("%s.%d is asked", n.name, n.starts)
		w.doing.Go(func() {
			if everybodyOut {
				w.endsAll(ctx, n, who, keys)
			} else {
				w.renewsKeys(ctx, n, who, keys, anew)
			}
		})
	case what >= 20:
	case what < 16:
		n.stops()
		w.sum.crashes++
	case what < 18:
		w.empties(logsToo)
	case what >= 18 && w.safe(w.has(true, n)):
		n.stops()
		n.own = &disk{}
		w.sum.disks++
	}
}

// person changes the key in the nodes' files until ctx ends: the new one beside the old one in each, one node after the other,
// and once every node runs with both the old one out, one after the other again. By then no write is under way any more that a
// node with the old one alone made.
//
//fixedwait:bubble
func (w *world) person(ctx context.Context) {
	for old := 1; ; old++ {
		is, next := fmt.Sprintf("k%d", old), fmt.Sprintf("k%d", old+1)
		for _, names := range [][]string{{is, next}, {next}} {
			time.Sleep(time.Second)
			for _, n := range w.nodes {
				if w.waits(ctx, "the person") != nil {
					return
				}
				w.mu.Lock()
				n.file = names
				n.stops()
				w.sum.files++
				w.mu.Unlock()
				for running := false; !running; {
					if w.waits(ctx, "the person") != nil {
						return
					}
					w.mu.Lock()
					running = n.keys != nil
					w.mu.Unlock()
				}
			}
		}
	}
}

// WHATEVER A NODE SEALS OPENS AT EVERY OTHER, a command on one that is stopped too, whatever fails, stops, is renewed, is lost or comes
// back from a backup meanwhile, and nobody is told to change a file that is as it should be. Once everybody is signed out nobody is let in by a
// key that was anywhere before, nor with a session that was renewed from one under such a key, for as long as the store is there. In the end every
// node goes by the same keys, and each renewal is over.
//
// Mutations: go by one's own key though the store took another's; go by the keys before they are kept; seal one under the active key
// in the file alone; put none back; bring the next key into use before every node has it, or by what they said before it was read;
// have a use count that is for a store which was lost; be done with a sign-out before every node goes by its use, by what one said of a
// store that was lost, or by a key that was there; go by the ranks for what came after it.
func TestWhateverANodeSealsOpensAtEveryOther(t *testing.T) {
	var all sum
	for seed := range uint64(worlds) {
		cryptotest.SetGlobalRandom(t, seed) // The process has one such source, so that this test isn't parallel.
		synctest.Test(t, func(t *testing.T) {
			ctx, over := context.WithCancel(t.Context())
			w := &world{ctx: ctx, seed: seed, store: coordmemory.NewFleet(), drawn: map[string]int{}, sealed: map[string]bool{},
				there: map[string]time.Time{}, renewed: map[string]map[string]bool{},
				passes: func(ctx context.Context, d time.Duration) error {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(d):
						return nil
					}
				}}
			w.life, w.lost = context.WithCancel(ctx)
			for i := range 2 + w.draw("how many nodes", 4) {
				w.nodes = append(w.nodes, &member{name: fmt.Sprintf("node-%d", i), own: &disk{}, file: []string{"k1"}})
			}
			for _, n := range w.nodes {
				w.doing.Go(func() { w.runs(n) })
			}
			changing, done := context.WithCancel(ctx)
			if w.changes = w.draw("does the key in the files change", 2) == 0; w.changes {
				w.doing.Go(func() { w.person(changing) })
			}
			for range happenings {
				time.Sleep(time.Duration(1 + w.draw("until something happens", int(100*time.Millisecond))))
				w.happens()
			}
			done()
			w.mu.Lock()
			w.calm = true
			w.mu.Unlock()
			time.Sleep(calmTime)
			w.agree()
			w.lost()
			over()
			w.doing.Wait()
			if len(w.wrong) > 0 {
				t.Errorf("world %d, %d wrong: %s", seed, len(w.wrong), strings.Join(w.wrong[:min(3, len(w.wrong))], "; "))
			}
			all = all.with(w.sum)
		})
	}
	t.Logf("%d worlds: %+v", worlds, all)
	if all.stores < worlds || all.disks < worlds || all.files < worlds || all.commands < worlds || all.late == 0 ||
		all.sealed < 10*worlds || all.renewed < worlds || all.unlisted < worlds || all.looked == 0 || all.signedOut < worlds || all.restored < worlds/4 {
		t.Errorf("too little came about in them: %+v", all)
	}
}

// agree holds the nodes to going by the same keys, once nothing goes wrong any more.
func (w *world) agree() {
	first := ""
	for _, n := range w.nodes {
		w.mu.Lock()
		keys, sealed := n.keys, slices.Sorted(maps.Keys(w.sealed))
		w.mu.Unlock()
		if keys == nil {
			w.never("in the end %s doesn't run", n.name)
			continue
		}
		ring, _ := keys.Sealing().Ring()
		letsIn, _ := keys.SignIns().Ring()
		says := fmt.Sprint(ring.ActiveID, " of ", slices.Sorted(maps.Keys(ring.Keys)), " and lets people in by ", letsIn.ActiveID)
		for _, key := range letsIn.Keys {
			says += " " + key.ID
		}
		if first == "" {
			first = says
		}
		if says != first {
			w.never("in the end %s goes by %s, and the first node by %s", n.name, says, first)
		}
		if next := keys.Stands().Next; next != nil {
			w.never("in the end %s has %s still to come into use", n.name, next.ID)
		}
		w.mu.Lock()
		for _, is := range w.over {
			if is.life == w.lives {
				w.letsIn(is, n)
			}
		}
		w.mu.Unlock()
		for _, under := range sealed {
			if ring.Keys[under] == nil {
				w.never("in the end %s doesn't open what is sealed under %s", n.name, under)
			}
		}
	}
}
