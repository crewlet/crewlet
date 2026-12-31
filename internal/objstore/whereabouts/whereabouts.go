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
// Both go by the record itself: it is read, and most of the members say by a write that they take that it stands
// ([coord.ObjectStores.ObjectBackendsStand]). So a node that is cut off from the others gets no answer and says so,
// rather than one that was right when it last heard.
//
// # A node goes by a newer record at once, and opens each store by itself
//
// It hears of one from the watch, or from one of the two answers above, which may find that the files moved before the
// watch says so. What the record names and the node hasn't open is opened meanwhile, each store by a goroutine of its own
// that tries until it opens ([Whereabouts.Run]): ONE THAT DOESN'T ANSWER TAKES A MINUTE AND MORE TO GIVE UP, and holds up
// neither another store nor the next record, which may be the one that takes it back.
//
// A STORE THAT ISN'T OPEN HOLDS UP NOTHING THAT ANOTHER HAS: what is in the others is found, and new objects are put if
// theirs is open. Of an object that none of the others has nobody is told that it is nowhere, for the one that isn't open
// may have it. [State] says which it is and why.
//
// AS LONG AS THE NODE DOESN'T REACH EACH STORE THAT MAY HOLD FILES IT ASKS EVERY ONE THAT IT HAS OPEN, also one that the
// record names no more: what the files left there is still in it. In the store that the fleet keeps itself that stays for as long
// as a node that runs can't use the one that they went to, and in any other until somebody deletes it. So such a node serves what
// it could serve before.
//
// THE STORE THAT THE FILES GO INTO NEXT IS OPENED AHEAD ([coord.ObjectBackends.Next]), so that whoever moves them turns to
// none that a node can't reach. Nothing is looked for in it before that.
//
// A STORE IS REACHED AS IT WAS UNTIL IT OPENS ANEW. How it is reached changes with what the record says of it, or with what
// this only names, as a credential in the company's secret store, which is asked for each minute ([Opened.Renewed]). So one
// that is mistyped, or of which only the half was changed yet, takes no file from anybody, and [State] says why it doesn't open.
//
// # Which of two records is the newer
//
// A VERSION ORDERS WHAT ONE WATCH SAYS, AND NOTHING BEYOND THAT. The broker may be put back from an older copy of its store while
// the nodes run on. Each watch ends then (internal/coord/kv), and the record goes on from the version that the copy has. It may
// come to the very one that the node goes by and say something else, so two records are the same by all that they say. And what
// counts is when one was asked for:
//
//   - IT TAKES THE PLACE OF THE ONE THAT THE NODE WENT BY WHEN IT ASKED, whatever the two versions.
//   - OF ONE THAT THE NODE CAME TO GO BY SINCE ONLY IF ITS VERSION IS HIGHER: a put may have found that one while a watch was
//     yet to say what came before it, and the node doesn't go back.
//
// What a watch says first is the record as the leader had it once the watch was asked for, and what it says after that came
// later. WHAT WAS ONLY READ IS NOTHING TO GO BY: a member that is behind gives an older one, at a lower version too. The node
// asks whether it stands first, which such a member can't say.
//
// THE FLEET IS ASKED ABOUT WHAT WAS JUST READ, each time, and not about what the node goes by: it compares versions alone, and
// would say of a record that is gone that it stands, for another that came to its version.
//
// WHAT SOMEBODY FOUND OUT WHERE THE FILES ARE COUNTS UNDER ONE WATCH ([Whereabouts.KeptBy]): once that ended the store may have
// gone back with the record as it was, and without what the broker's own bucket got since.
package whereabouts

import (
	"context"
	"errors"
	"fmt"
	"reflect"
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

// startWait is how long a node that starts waits for a store that no new objects go into.
//
// TEN SECONDS: a bucket that answers is open after the half a dozen requests that this takes, within a second or two. What
// only one has that is slower is read as soon as it opens, which the node goes on to try.
const startWait = 10 * time.Second

// renewedEvery is how often it is asked whether a store is reached in another way by now ([Opened.Renewed]).
//
// A MINUTE: whoever changes a credential leaves the one before good for longer than that, and it costs a node two small reads.
const renewedEvery = time.Minute

// ErrLeft is an object that went into a store that the company's files have been moved out of since.
var ErrLeft = errors.New("the company's files were moved to another object store meanwhile: put it again")

// ErrNotYet is why the node doesn't reach a store that it hasn't tried to open as the record says by now.
var ErrNotYet = errors.New("it is being opened")

// errRenewed is why the node doesn't reach a store as it is to be reached by now, once that is found out.
var errRenewed = errors.New("its credentials were changed, and it is being opened with them")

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
	Open func(context.Context, coord.ObjectBackend) (Opened, error)
}

// Opened is an object store that a node has open.
type Opened struct {
	Backend objstore.Backend

	// Renewed reports whether it would be reached in another way if it were opened now, by something that the record only names.
	// Nil is never. It gives up by itself where nobody answers.
	Renewed func(context.Context) (bool, error)
}

// Whereabouts is where the company's files are, as one node last heard. It is safe for concurrent use.
type Whereabouts struct {
	cfg  Config
	told chan struct{} // of one: a store may be there to open

	mu      sync.Mutex
	at      view
	words   uint64                // how often the node came to go by a record, and a watch of it ended
	hears   bool                  // whether a watch is on that has said what it says first
	opening []coord.ObjectBackend // the stores that somebody opens ([Whereabouts.opens])
	puts    map[string]int        // those under way, by the store that each goes into
	signed  map[string]time.Time  // until when a client may put into a store by itself
	tells   func()                // whom [Whereabouts.Run] tells that the state is another, nil before it
}

// view is the newest record that a node heard of, with each store that it names in its order ([coord.ObjectBackends.Named]),
// and what the node had open besides, as long as it is asked on. It is never changed.
type view struct {
	record coord.ObjectBackends
	word   uint64 // [Whereabouts.words] as the node came to go by it
	stores []store
	left   []store
	kept   objstore.Kept
	over   chan struct{} // closed once the node goes by another record
}

// store is one of them: what the record says of it, what the node reaches it as, and why that isn't as it is to be, nil where
// it is.
type store struct {
	objstore.Place
	said, as coord.ObjectBackend
	renewed  func(context.Context) (bool, error) // [Opened.Renewed]
	why      error
}

// State is how far a node has come with the record, for whoever moves the files.
type State struct {
	// Version is that of the record that the node goes by.
	Version uint64

	// Next is the store that this has the files go into next ([coord.ObjectBackends.Next]), nil for none, and NextAt its place
	// among those that it names.
	Next   *coord.ObjectBackend
	NextAt int

	// Unopened is each store that the record names and that the node doesn't reach as it says.
	Unopened []Unopened

	// Puts is how many objects are on their way into a store that new ones don't go into any more.
	Puts int

	// Signed is until when a client may put one into such a store by itself, at an address that this node gave it, and zero
	// where it gave none. WHAT IT GAVE BEFORE IT LAST STARTED ISN'T IN IT: whoever comes with that later is refused
	// ([Whereabouts.Landed]) and puts the object once more, as where the node never came back.
	Signed time.Time
}

// Unopened is a store that a node doesn't reach, at its place among those that the record names ([coord.ObjectBackends.Named]).
type Unopened struct {
	At   int
	Name string
	Why  error
}

// Open has a node go by record, as it just read it, and fails where it can't reach the store that new objects go into. Any
// other that may hold some gets [startWait], and [Whereabouts.Run] tries on.
func Open(ctx context.Context, cfg Config, record coord.ObjectBackends) (*Whereabouts, error) {
	w := &Whereabouts{cfg: cfg, told: make(chan struct{}, 1), puts: map[string]int{}, signed: map[string]time.Time{}}
	w.at = w.follows(view{}, record)
	soon, enough := context.WithTimeout(ctx, startWait)
	defer enough()
	var opening sync.WaitGroup
	for _, entry := range record.Also {
		opening.Go(func() {
			opened, err := w.open(soon, entry)
			if err == nil || soon.Err() == nil {
				w.tried(entry, opened, err)
			}
		})
	}
	in, err := w.open(ctx, record.In)
	if err != nil {
		enough() // The node doesn't start, whatever comes of the others.
	}
	opening.Wait()
	if err != nil {
		return nil, fmt.Errorf("open the object store that the company's files go into (%s): %w", w.at.stores[0].Name, err)
	}
	w.tried(record.In, in, nil)
	w.at.say(ctx)
	return w, nil
}

// Run has the node hear of each newer record, and opens the stores that this names, until ctx ends. It calls changed each time
// that [Whereabouts.State] may say something else, which must not wait.
func (w *Whereabouts) Run(ctx context.Context, changed func()) {
	w.mu.Lock()
	w.tells = changed
	w.mu.Unlock()
	var working sync.WaitGroup
	defer working.Wait()
	working.Go(func() { w.watch(ctx) })
	working.Go(func() { w.renews(ctx) })
	for {
		for _, entry := range w.toOpen() {
			working.Go(func() { w.opens(ctx, entry) })
		}
		select {
		case <-ctx.Done():
			return
		case <-w.told:
		}
	}
}

// toOpen is each store that the node doesn't reach as the record says and that nobody opens yet, which whoever asks does.
func (w *Whereabouts) toOpen() (entries []coord.ObjectBackend) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range w.at.stores {
		if s.why != nil && !slices.ContainsFunc(w.opening, s.said.Same) {
			entries = append(entries, s.said)
		}
	}
	w.opening = append(w.opening, entries...)
	return entries
}

// opens tries to open the store that entry names until the node reaches it so, or the record says so of none any more.
func (w *Whereabouts) opens(ctx context.Context, entry coord.ObjectBackend) {
	for tries := 1; ; tries++ {
		over, lacks := w.lacks(entry)
		if !lacks {
			return
		}
		opened, err := w.open(ctx, entry)
		if ctx.Err() != nil {
			return // The node stops, which says nothing of what didn't open.
		}
		was, named := w.tried(entry, opened, err)
		if !named {
			continue
		}
		w.changed()
		if err == nil {
			log.InfoContext(ctx, "object_store_opened", "store", was.Name, "tries", tries)
			continue
		}
		if tries == 1 {
			detail := "what the company's other object stores have is found all the same, and this one is tried again"
			if !was.shut() {
				detail = "this node reaches it as before until it opens as it is to be reached now, which is tried again"
			}
			log.WarnContext(ctx, "object_store_unopened", "store", was.Name, "error", err, "detail", detail)
		}
		select {
		case <-ctx.Done():
			return
		case <-over:
			tries = 0 // Somebody has written the record since, maybe because the store opens by now.
		case <-time.After(backoff.Doubling(tries, againFirst, againMost)):
		}
	}
}

// lacks reports whether the record says entry of a store that the node doesn't reach so, and over is closed once it goes by
// another record. Whoever opens that store ends where not, and the next time somebody else does.
func (w *Whereabouts) lacks(entry coord.ObjectBackend) (over <-chan struct{}, is bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if slices.ContainsFunc(w.at.stores, func(s store) bool { return s.why != nil && s.said.Same(entry) }) {
		return w.at.over, true
	}
	w.opening = slices.DeleteFunc(w.opening, entry.Same)
	return nil, false
}

// renews asks each minute whether a store that the node has open is reached in another way by now, and has it opened anew then.
func (w *Whereabouts) renews(ctx context.Context) {
	look := time.NewTicker(renewedEvery)
	defer look.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-look.C:
		}
		w.mu.Lock()
		stores := w.at.stores
		w.mu.Unlock()
		for _, s := range stores {
			if s.why != nil || s.renewed == nil {
				continue
			}
			renewed, err := s.renewed(ctx)
			switch {
			case ctx.Err() != nil:
				return
			case err != nil:
				log.WarnContext(ctx, "object_store_unasked", "store", s.Name, "error", err,
					"detail", "whether this node reaches it with other credentials by now isn't known; it uses the ones it has, and asks again")
			case renewed:
				log.InfoContext(ctx, "object_store_renewed", "store", s.Name,
					"detail", "the credentials that this node reaches it with were changed, and it is opened with them")
				w.outdated(s.said)
			}
		}
	}
}

// outdated is that the store that entry names is reached in another way by now, which it is opened in then.
func (w *Whereabouts) outdated(entry coord.ObjectBackend) {
	w.mu.Lock()
	at := w.at
	at.stores = slices.Clone(at.stores)
	for i, s := range at.stores {
		if s.why == nil && s.said.Same(entry) {
			at.stores[i].why = errRenewed
		}
	}
	w.at = at
	w.mu.Unlock()
	w.another()
}

// open opens the store that entry names, where this build can read which that is.
func (w *Whereabouts) open(ctx context.Context, entry coord.ObjectBackend) (Opened, error) {
	if _, err := w.cfg.Name(entry); err != nil {
		return Opened{}, err
	}
	return w.cfg.Open(ctx, entry)
}

// tried has the node go by what came of opening the store that entry names, which it reaches as opened from now on where why is
// nil. It answers what that store was before, none where the record says so of none any more.
func (w *Whereabouts) tried(entry coord.ObjectBackend, opened Opened, why error) (was store, named bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	i := slices.IndexFunc(w.at.stores, func(s store) bool { return s.said.Same(entry) })
	if i < 0 {
		return store{}, false
	}
	was = w.at.stores[i]
	is := was
	switch {
	case why == nil:
		is = store{Place: objstore.Place{Name: was.Name, Backend: opened.Backend}, said: entry, as: entry, renewed: opened.Renewed}
	case was.shut():
		is = beyond(was.Name, entry, why)
	default:
		is.why = why
	}
	at := w.at
	at.stores = slices.Clone(at.stores)
	at.stores[i] = is
	w.at = at.settled()
	return was, true
}

// watch hears of each record, and again once a watch has ended.
func (w *Whereabouts) watch(ctx context.Context) {
	for tries := 1; ; tries++ {
		asked := w.Kept().Word
		updates, err := w.cfg.Records.WatchObjectBackends(ctx)
		if err == nil {
			for u := range updates {
				if u.Backends != nil {
					asked = w.hear(ctx, *u.Backends, asked) // What it says next takes the place of this one.
				}
				if u.Current {
					tries = 1
					w.watched(true)
				}
			}
			w.watched(false)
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

// watched is that a watch has said what it says first, or has ended.
func (w *Whereabouts) watched(on bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.hears = on; !on {
		w.words++
	}
}

// hear has the node go by record, which was asked for while it went by the word asked, unless it goes by another by now whose
// version is no lower. It answers the word that record is to the node, and asked where it doesn't go by that.
func (w *Whereabouts) hear(ctx context.Context, record coord.ObjectBackends, asked uint64) (word uint64) {
	w.mu.Lock()
	was := w.at
	switch {
	case reflect.DeepEqual(record, was.record):
		w.mu.Unlock()
		return was.word
	case was.word != asked && record.Version <= was.record.Version:
		w.mu.Unlock()
		return asked
	}
	at := w.follows(was, record)
	w.at = at
	w.mu.Unlock()
	close(was.over)
	at.say(ctx)
	w.another()
	return at.word
}

// another is that the node goes by something else from now on, so that a store may be there to open.
func (w *Whereabouts) another() {
	w.changed()
	select {
	case w.told <- struct{}{}:
	default:
	}
}

// follows is what the node goes by from now on, which hears of record and went by v before.
func (w *Whereabouts) follows(v view, record coord.ObjectBackends) view {
	w.words++
	next, had := view{record: record, word: w.words, over: make(chan struct{})}, slices.Concat(v.stores, v.left)
	for _, entry := range record.Named() {
		next.stores = append(next.stores, w.carried(had, entry))
	}
	next.left = slices.DeleteFunc(had, func(s store) bool {
		return s.shut() || slices.ContainsFunc(next.stores, func(named store) bool { return named.Name == s.Name })
	})
	return next.settled()
}

// carried is the store that entry names as far as the node, which had those, has it once the record says so.
func (w *Whereabouts) carried(had []store, entry coord.ObjectBackend) store {
	name, _ := w.name(entry)
	i := slices.IndexFunc(had, func(s store) bool { return s.Name == name })
	if i < 0 {
		return beyond(name, entry, ErrNotYet)
	}
	is := had[i]
	switch {
	case is.said.Same(entry):
	case is.shut():
		return beyond(name, entry, ErrNotYet)
	case is.as.Same(entry):
		is.said, is.why = entry, nil
	default:
		is.said, is.why = entry, ErrNotYet
	}
	return is
}

// settled is v with what an [objstore.Store] goes by: the stores that may hold files, and as long as the node doesn't reach
// each of those every one that it has open.
func (v view) settled() view {
	asked := v.stores[:1+len(v.record.Also)]
	if slices.ContainsFunc(asked, store.shut) {
		asked = slices.Concat(v.stores, v.left)
	} else {
		v.left = nil
	}
	v.kept = objstore.Kept{In: asked[0].Place, Word: v.word}
	for _, s := range asked[1:] {
		v.kept.Also = append(v.kept.Also, s.Place)
	}
	return v
}

// beyond is the store called name, of which the record says said, as long as it is beyond the node's reach, and why.
func beyond(name string, said coord.ObjectBackend, why error) store {
	shut := fmt.Errorf("this node doesn't reach the object store: %w", why)
	return store{Place: objstore.Place{Name: name, Backend: unopened{shut}, Shut: shut}, said: said, why: why}
}

// shut reports whether the node doesn't reach s at all.
func (s store) shut() bool { return s.Shut != nil }

// name is which store entry is. One that this build can't read, by the error, is told from any other by all that the record
// says of it.
func (w *Whereabouts) name(entry coord.ObjectBackend) (string, error) {
	name, err := w.cfg.Name(entry)
	if err != nil {
		return string(entry.Settings), err
	}
	return name, nil
}

// say logs what the node goes by.
func (v view) say(ctx context.Context) {
	var also []string
	for _, s := range v.stores[1 : 1+len(v.record.Also)] {
		also = append(also, s.Name)
	}
	next := ""
	if v.record.Next != nil {
		next = v.stores[len(v.stores)-1].Name
	}
	log.InfoContext(ctx, "object_stores_followed", "in", v.kept.In.Name, "also", also, "next", next, "closed", v.record.Closed,
		"version", v.record.Version)
}

// Kept is where the files are as the node last heard.
func (w *Whereabouts) Kept() objstore.Kept {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.at.kept
}

// KeptBy is where they are by record, for whoever goes by what it finds there for longer, and false while the node goes by
// another: one that it is yet to hear of, or that a store which went back has lost, at the same version too. So it is with no
// watch on, since ONLY THE END OF ONE TELLS OF SUCH A STORE. since is another number, never one of before, with each record and
// each watch.
func (w *Whereabouts) KeptBy(record coord.ObjectBackends) (kept objstore.Kept, since uint64, ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.at.kept, w.words, w.hears && reflect.DeepEqual(record, w.at.record)
}

// Reached is the store called name as the node has it open, whatever the record says of what goes there, and false where it doesn't, or the
// record names none like it.
func (w *Whereabouts) Reached(name string) (objstore.Backend, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	i := slices.IndexFunc(w.at.stores, func(s store) bool { return s.Name == name && !s.shut() })
	if i < 0 {
		return nil, false
	}
	return w.at.stores[i].Backend, true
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
	is := State{Version: w.at.record.Version, Next: w.at.record.Next}
	if is.Next != nil {
		is.NextAt = len(w.at.stores) - 1
	}
	for i, s := range w.at.stores {
		if s.why != nil {
			is.Unopened = append(is.Unopened, Unopened{At: i, Name: s.Name, Why: s.why})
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

// Record is the record that the node goes by.
func (w *Whereabouts) Record() coord.ObjectBackends {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.at.record
}

func (w *Whereabouts) changed() {
	w.mu.Lock()
	tells := w.tells
	w.mu.Unlock()
	if tells != nil {
		tells()
	}
}

// Landed goes by the record as it stands once the object is in the store called at, whichever one the node goes by.
func (w *Whereabouts) Landed(ctx context.Context, at string) error {
	record, err := w.standing(ctx)
	if err != nil {
		return fmt.Errorf("ask whether the company's files are still looked for where this one is: %w", err)
	}
	is := func(entry coord.ObjectBackend) bool { name, _ := w.name(entry); return name == at }
	if is(record.In) || !record.Closed && slices.ContainsFunc(record.Also, is) {
		return nil
	}
	return ErrLeft
}

// Moved goes by the record as it stands once every store of kept was asked. Where it is another one by now, so does the node
// before this answers.
func (w *Whereabouts) Moved(ctx context.Context, kept objstore.Kept) (bool, error) {
	if w.Kept().Word != kept.Word {
		return true, nil
	}
	if _, err := w.standing(ctx); err != nil {
		return false, fmt.Errorf("ask whether the company's files are still where this node looks for them: %w", err)
	}
	return w.Kept().Word != kept.Word, nil
}

// standing is the record as it stands, READ AND THEN ASKED ABOUT: the one that the node goes by may be gone and another be at its
// version. The node goes by what this answers before it does, or by one that it heard of since.
func (w *Whereabouts) standing(ctx context.Context) (coord.ObjectBackends, error) {
	for refused := uint64(0); ; {
		record, found, err := w.cfg.Records.ObjectBackends(ctx)
		switch {
		case err != nil:
			return record, fmt.Errorf("read where they are: %w", err)
		case !found:
			return record, errors.New("the fleet has no record of where they are any more")
		}
		asked := w.Kept().Word
		stands, err := w.cfg.Records.ObjectBackendsStand(ctx, record.Version)
		switch {
		case err != nil:
			return record, err
		case stands:
			w.hear(ctx, record, asked)
			return record, nil
		case record.Version <= refused:
			return record, errors.New("the fleet's record of that was changed just now, and can't be read yet: try again")
		}
		refused = record.Version
	}
}
