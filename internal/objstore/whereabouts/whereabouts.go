// Package whereabouts has a node go by the fleet's record of where the company's files are ([coord.ObjectBackends]): it
// opens each object store that the record names, and tells the node's [objstore.Store] which of them hold the files, as
// [objstore.Keeping].
//
// # What a node heard last is good enough for most of it
//
// The record changes while the nodes work, and each of them hears of that at its own time: internal/objstore/move holds
// the argument for the order of a move's steps, none of which waits for a node to have heard. So a node puts an object
// where it last heard that new ones go, and looks for one in each store that it last heard of. Two answers can't go by
// that:
//
//   - THAT WHAT WAS PUT IS FOUND THERE ([Whereabouts.Landed]). A node that is late puts into a store that the others may
//     have left.
//   - THAT AN OBJECT IS NOWHERE ([Whereabouts.Moved]). One that is late would take each file for lost that is only in a
//     store it hasn't heard of.
//
// Both go by the record itself, which is asked by a write that most of the members take
// ([coord.ObjectStores.ObjectBackendsStand]). So a node that is cut off from the others gets no answer and says so,
// rather than one that was right when it last heard.
//
// # One goroutine changes what a node goes by
//
// [Whereabouts.Run] opens what the newest record names that the node heard of, from the watch or from one of the two
// answers above, which may find that it moved before the watch says so. Never an older one. What the node goes by changes
// once each store that the record names is open or is known not to open; until then it goes by the one before, which is no
// worse than to hear of it later.
//
// A STORE THAT DOESN'T OPEN HOLDS UP NOTHING THAT ANOTHER HAS: what is in the others is found, and new objects are put if
// theirs is open. Of an object that none of the others has nobody is told that it is nowhere, for the one that didn't open
// may have it. It is tried again, and [State] says which it is and why.
//
// THE STORE THAT THE FILES GO INTO NEXT IS OPENED AHEAD ([coord.ObjectBackends.Next]), so that whoever moves them turns to
// none that a node can't reach. Nothing is looked for in it before that.
package whereabouts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/objstore"
)

var log = logging.Get("objstore")

// The time between two tries, of a store that didn't open and of a watch that ended: doubled from the first up to the most.
const (
	againFirst = time.Second
	againMost  = time.Minute
)

// ErrLeft is an object that went into a store that the company's files have been moved out of since.
var ErrLeft = errors.New("the company's files were moved to another object store meanwhile: put it again")

// Records is the fleet's record as a node goes by it ([coord.ObjectStores]).
type Records interface {
	ObjectBackends(ctx context.Context) (coord.ObjectBackends, bool, error)
	WatchObjectBackends(ctx context.Context) (<-chan coord.ObjectBackendsUpdate, error)
	ObjectBackendsStand(ctx context.Context, version uint64) (bool, error)
}

// Config is what a node goes by the record with.
type Config struct {
	Records Records

	// Name says which store an entry of the record is, the same whatever it says of how that one is reached. An error is
	// one that this build can't read.
	Name func(coord.ObjectBackend) (string, error)

	// Open opens it, and gives up by itself where it doesn't answer.
	Open func(context.Context, coord.ObjectBackend) (objstore.Backend, error)

	// Changed is called each time that [Whereabouts.State] may say something else, or nil. It must not wait.
	Changed func()
}

// Whereabouts is where the company's files are, as one node last heard. It is safe for concurrent use.
type Whereabouts struct {
	cfg  Config
	told chan struct{} // of one: newest is another

	mu     sync.Mutex
	newest coord.ObjectBackends // the newest record that the node heard of
	at     view                 // what it goes by
	turned chan struct{}        // closed once at is another
	puts   map[string]int       // those under way, by the store that each goes into
	signed map[string]time.Time // until when a client may put into a store by itself
}

// view is a record, with each store that it names in its order ([coord.ObjectBackends.Named]). It is never changed.
type view struct {
	record coord.ObjectBackends
	stores []store
	kept   objstore.Kept
}

// store is one of them, and why it can't be reached as the record says, nil where it can.
type store struct {
	objstore.Place
	entry coord.ObjectBackend
	why   error
}

// State is how far a node has come with the record, for whoever moves the files.
type State struct {
	// Version is that of the record that the node goes by.
	Version uint64

	// Unopened is each store that the record names and that the node can't reach as it says.
	Unopened []Unopened

	// Puts is how many objects are on their way into a store that new ones don't go into any more.
	Puts int

	// Signed is until when a client may put one into such a store by itself, at an address that this node gave it, and zero
	// where it gave none.
	Signed time.Time
}

// Unopened is a store that a node can't reach.
type Unopened struct {
	Name string
	Why  error
}

// Open has a node go by record, as it just read it, and fails where it can't reach the store that new objects go into. Any
// other is tried again by [Whereabouts.Run].
func Open(ctx context.Context, cfg Config, record coord.ObjectBackends) (*Whereabouts, error) {
	w := &Whereabouts{cfg: cfg, told: make(chan struct{}, 1), newest: record, turned: make(chan struct{}),
		puts: map[string]int{}, signed: map[string]time.Time{}}
	at := w.open(ctx, record, view{})
	if err := at.stores[0].why; err != nil {
		return nil, fmt.Errorf("open the object store that the company's files go into (%s): %w", at.stores[0].Name, err)
	}
	at.say(ctx, view{})
	w.at = at
	return w, nil
}

// Run has the node go by the record until ctx ends.
func (w *Whereabouts) Run(ctx context.Context) {
	var watching sync.WaitGroup
	watching.Go(func() { w.watch(ctx) })
	defer watching.Wait()
	for tries := 1; ; tries++ {
		var again <-chan time.Time
		if !w.reaches() {
			again = time.After(backoff.Doubling(tries, againFirst, againMost))
		}
		select {
		case <-ctx.Done():
			return
		case <-w.told:
			tries = 0 // The record is another one, so that any store of it may open.
		case <-again:
		}
		w.follow(ctx)
	}
}

// reaches reports whether the node reaches each store that its record names.
func (w *Whereabouts) reaches() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.at.reached()
}

// watch hears of each record, and again once a watch has ended.
func (w *Whereabouts) watch(ctx context.Context) {
	for tries := 1; ; tries++ {
		updates, err := w.cfg.Records.WatchObjectBackends(ctx)
		if err == nil {
			for u := range updates {
				if u.Current {
					tries = 1
				}
				if u.Backends != nil {
					w.hear(*u.Backends)
				}
			}
		}
		if ctx.Err() == nil {
			log.WarnContext(ctx, "object_stores_watch_ended", "error", err, "detail", "this node goes by what it last heard, and watches again")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff.Doubling(tries, againFirst, againMost)):
		}
	}
}

// hear has [Whereabouts.Run] go by record, unless it heard of a newer one.
func (w *Whereabouts) hear(record coord.ObjectBackends) {
	w.mu.Lock()
	newer := record.Version > w.newest.Version
	if newer {
		w.newest = record
	}
	w.mu.Unlock()
	if !newer {
		return
	}
	select {
	case w.told <- struct{}{}:
	default:
	}
}

// follow has the node go by the newest record, with each store that this one names tried that it can't reach yet.
func (w *Whereabouts) follow(ctx context.Context) {
	w.mu.Lock()
	record, was := w.newest, w.at
	w.mu.Unlock()
	if record.Version == was.record.Version && was.reached() {
		return
	}
	at := w.open(ctx, record, was)
	if ctx.Err() != nil {
		return // The node stops, which says nothing of what didn't open.
	}
	w.mu.Lock()
	w.at = at
	close(w.turned)
	w.turned = make(chan struct{})
	w.mu.Unlock()
	at.say(ctx, was)
	w.changed()
}

// open is record with each store that it names open where that can be, all at once: as was has it where the record says the
// same of it, and else anew.
func (w *Whereabouts) open(ctx context.Context, record coord.ObjectBackends, was view) view {
	entries := record.Named()
	at := view{record: record, stores: make([]store, len(entries))}
	var opening sync.WaitGroup
	for i, entry := range entries {
		opening.Go(func() { at.stores[i] = w.openOne(ctx, entry, was) })
	}
	opening.Wait()
	at.kept = objstore.Kept{In: at.stores[0].Place, Version: record.Version}
	for _, s := range at.stores[1 : 1+len(record.Also)] {
		at.kept.Also = append(at.kept.Also, s.Place)
	}
	return at
}

// openOne is the store that entry names. One that was open, and doesn't open as the record says now, is reached as before.
func (w *Whereabouts) openOne(ctx context.Context, entry coord.ObjectBackend, was view) store {
	is := store{entry: entry}
	is.Name, is.why = w.name(entry)
	var before store
	if i := slices.IndexFunc(was.stores, func(s store) bool { return s.Name == is.Name }); i >= 0 {
		before = was.stores[i]
	}
	if before.Backend != nil && before.why == nil && bytes.Equal(before.entry.Settings, entry.Settings) {
		return before
	}
	if is.why == nil {
		is.Backend, is.why = w.cfg.Open(ctx, entry)
	}
	if is.why == nil {
		return is
	}
	is.Backend = unopened{is.why}
	if _, never := before.Backend.(unopened); before.Backend != nil && !never {
		is.Backend, is.entry = before.Backend, before.entry
	}
	return is
}

// name is which store entry is. One that this build can't read, by the error, is told from any other by all that the record
// says of it.
func (w *Whereabouts) name(entry coord.ObjectBackend) (string, error) {
	name, err := w.cfg.Name(entry)
	if err != nil {
		return string(entry.Settings), err
	}
	return name, nil
}

// reached reports whether each store that v names can be reached as the record says.
func (v view) reached() bool {
	return !slices.ContainsFunc(v.stores, func(s store) bool { return s.why != nil })
}

// say logs what v has that was hadn't.
func (v view) say(ctx context.Context, was view) {
	if v.record.Version != was.record.Version {
		var also []string
		for _, p := range v.kept.Also {
			also = append(also, p.Name)
		}
		next := ""
		if v.record.Next != nil {
			next = v.stores[len(v.stores)-1].Name
		}
		log.InfoContext(ctx, "object_stores_followed", "in", v.kept.In.Name, "also", also, "next", next, "closed", v.record.Closed,
			"version", v.record.Version)
	}
	failed := func(of view, name string) bool {
		return slices.ContainsFunc(of.stores, func(s store) bool { return s.Name == name && s.why != nil })
	}
	for _, s := range v.stores {
		switch before := failed(was, s.Name); {
		case s.why != nil && !before:
			log.WarnContext(ctx, "object_store_unopened", "store", s.Name, "error", s.why,
				"detail", "what the company's other object stores have is found all the same, and this one is tried again")
		case s.why == nil && before:
			log.InfoContext(ctx, "object_store_opened", "store", s.Name)
		}
	}
}

// Kept is where the files are as the node last heard.
func (w *Whereabouts) Kept() objstore.Kept {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.at.kept
}

// Putting counts the put until it is done. Once the node goes by a record that leaves a store, none begins there any more,
// so whoever waits for those that did ([State.Puts]) waits for the last of them.
func (w *Whereabouts) Putting() (into objstore.Place, done func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	into = w.at.kept.In
	w.puts[into.Name]++
	return into, func() { w.put(into.Name) }
}

// put is that one into the store called name is done.
func (w *Whereabouts) put(name string) {
	w.mu.Lock()
	w.puts[name]--
	last := w.puts[name] == 0 && name != w.at.kept.In.Name
	w.mu.Unlock()
	if last {
		w.changed()
	}
}

// Signed keeps until when a client may put an object into the store called at.
func (w *Whereabouts) Signed(at string, until time.Time) {
	w.mu.Lock()
	later := until.After(w.signed[at])
	if later {
		w.signed[at] = until
	}
	left := at != w.at.kept.In.Name
	w.mu.Unlock()
	if later && left {
		w.changed()
	}
}

// State is how far the node has come with the record.
func (w *Whereabouts) State() State {
	w.mu.Lock()
	defer w.mu.Unlock()
	is := State{Version: w.at.record.Version}
	for _, s := range w.at.stores {
		if s.why != nil {
			is.Unopened = append(is.Unopened, Unopened{Name: s.Name, Why: s.why})
		}
	}
	for name, puts := range w.puts {
		if name != w.at.kept.In.Name {
			is.Puts += puts
		}
	}
	for name, until := range w.signed {
		if name != w.at.kept.In.Name && until.After(is.Signed) {
			is.Signed = until
		}
	}
	return is
}

func (w *Whereabouts) changed() {
	if w.cfg.Changed != nil {
		w.cfg.Changed()
	}
}

// Landed goes by the record as it stands once the object is in the store called at, whichever one the node goes by.
func (w *Whereabouts) Landed(ctx context.Context, at string) error {
	w.mu.Lock()
	record := w.newest
	w.mu.Unlock()
	for {
		stands, err := w.cfg.Records.ObjectBackendsStand(ctx, record.Version)
		if err != nil {
			return fmt.Errorf("ask whether the company's files are still looked for where this one is: %w", err)
		}
		if stands {
			break
		}
		if record, err = w.next(ctx, record.Version); err != nil {
			return err
		}
	}
	is := func(entry coord.ObjectBackend) bool { name, _ := w.name(entry); return name == at }
	if is(record.In) || !record.Closed && slices.ContainsFunc(record.Also, is) {
		return nil
	}
	return ErrLeft
}

// Moved goes by the record as it stands once every store of kept was asked. Where it is another one by now, the answer waits
// until the node goes by that.
func (w *Whereabouts) Moved(ctx context.Context, kept objstore.Kept) (bool, error) {
	w.mu.Lock()
	version, turned := w.at.record.Version, w.turned
	w.mu.Unlock()
	if version != kept.Version {
		return true, nil
	}
	stands, err := w.cfg.Records.ObjectBackendsStand(ctx, version)
	switch {
	case err != nil:
		return false, fmt.Errorf("ask whether the company's files are still where this node looks for them: %w", err)
	case stands:
		return false, nil
	}
	if _, err = w.next(ctx, version); err != nil {
		return false, err
	}
	select {
	case <-turned:
		return true, nil
	case <-ctx.Done():
		return false, context.Cause(ctx)
	case <-time.After(objstore.Stall):
		return false, errors.New("the company's files are being moved, and this node hasn't opened the object store that they go to yet")
	}
}

// next reads the record, which isn't at version any more.
func (w *Whereabouts) next(ctx context.Context, version uint64) (coord.ObjectBackends, error) {
	record, found, err := w.cfg.Records.ObjectBackends(ctx)
	switch {
	case err != nil:
		return record, fmt.Errorf("read where the company's files are: %w", err)
	case !found:
		return record, errors.New("the fleet has no record of where the company's files are any more")
	case record.Version <= version:
		return record, errors.New("the fleet's record of where the company's files are was changed just now, and can't be read yet: try again")
	}
	w.hear(record)
	return record, nil
}
