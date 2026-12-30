package move_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/objstore/move"
	"github.com/crewlet/crewlet/internal/objstore/whereabouts"
)

// How many worlds there are, and how much goes on in each: the turns until nothing new begins, for how long a call is held up at most, as a power
// of two, and how many turns and how much time the files may take to get where they are to be afterwards.
const (
	worlds     = 200
	worldTurns = 3000
	heldUpFor  = 10
	calmTurns  = 20_000
	calmTime   = 24 * time.Hour
)

// A STORE THAT SOMEBODY GAVE UP WORKS ALL THE SAME, but for the outage that had them do it, which is over in fewer minutes than this. After that one of so
// many of its calls fails, however many do elsewhere, and none is held up longer than this, as a power of two. What it left without an answer for as
// long as it is asked would be lost by their word.
const (
	outage  = 6
	hiccup  = 200
	briefly = 3
)

// likes are what a world may be like, of which each draws one a row, so that much of one thing leaves room for another elsewhere: in one call of
// so many is one held up, one fails, in one turn of so many somebody uploads a file, wishes the files elsewhere, and a node starts anew, and the
// one before it is cut off for so many turns at most. Of so many files that the company names one is in no listing, and none for 0. In one turn of so
// many somebody gives up a store that the files are on their way out of, and never for 0.
var likes = struct{ heldUp, fails, puts, wishes, starts, cutOff, unlisted, gives []int }{
	heldUp: []int{4, 12, 40}, fails: []int{15, 40, 200}, puts: []int{30, 100}, wishes: []int{100, 300, 900}, starts: []int{100, 300, 900},
	cutOff: []int{50, 1000}, unlisted: []int{0, 3, 10}, gives: []int{0, 60, 300},
}

var worldStores = []string{"a", "b", "c"}

// world is a company whose files are moved while its nodes work. Each call of the record or of a store waits for its turn before it does
// anything and again before it is answered, and whose turn comes is drawn. So each world is another order in which all of it may come about, also
// one where a call is held up for longer than a whole move takes.
type world struct {
	t      *testing.T
	ctx    context.Context // ends once the world is over
	seed   uint64
	drawn  *rand.Rand // of the one goroutine that hands out the turns
	record *coordmemory.Fleet
	stores map[string]*memobj.Backend

	heldUp, fails, puts, wishes, starts, cutOff, unlisted, gives int // what it is like

	mu      sync.Mutex
	calm    bool // no call fails or is held up any more
	turns   int
	waiting []*call
	order   []string // whose turn it was
	times   map[string]int
	started map[string]int // how many were under each name
	wish    string
	numbers map[string]int // the file that an object is, by its name
	files   map[int]objstore.Object
	behind  map[int]objstore.Object // the files as a node's rows have them, which are older
	at      coord.ObjectBackends    // where the files are
	out     map[string]time.Time    // until when a store gives nobody an answer
	nodes   map[string]*node
	unseen  []*node                      // the ones that work where none of the others sees them
	said    map[string]whereabouts.State // what each node last said of itself
	under   int                          // how many do something with a file
	mover   *node                        // the last one that began to move them
	movers  int
	waits   string // what the files wait for, as somebody who moves them was told last
	wrong   []string
	first   int // how many turns there were before the first of those
	asked   int // how often somebody asked for the time
	sum     sum

	doing sync.WaitGroup
}

// sum is how much of what came about: the files that were named, those that were put where nobody looks any more, those that the rows alone said a
// store lacked, the moves that were made, the stores that were given up, and the passes that one of those left something open to.
type sum struct{ named, late, asked, moved, givenUp, open int }

// call is one that waits for its turn, which it doesn't get before so many went by, nor while its way is cut off.
type call struct {
	what  string
	store string // the one that is to answer it, "" for none
	from  int
	cut   *int // the turn until which that is
	goes  chan struct{}
}

// node is one of the company's, which the others know by its name. The next one that is started under that takes it over.
type node struct {
	name  string
	way   link // to the record
	at    *whereabouts.Whereabouts
	store *objstore.Store
	ctx   context.Context
	stop  context.CancelFunc
}

var errNoAnswer = errors.New("no answer")

// never notes what must never be.
func (w *world) never(format string, args ...any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.wrong) == 0 {
		w.first = len(w.order)
	}
	w.wrong = append(w.wrong, fmt.Sprintf("turn %d: ", w.turns)+fmt.Sprintf(format, args...))
}

// goes has it go on beside whatever else does, and waits until it asks for its first turn. ONLY THEN DOES THE NEXT THING BEGIN OR CHANGE: whoever
// moves the files reads where they are wished before that, and a wish that is another one a moment later would be read in some runs of a world alone.
func (w *world) goes(it func()) {
	w.doing.Go(it)
	synctest.Wait()
}

// does has n do something with a file, which goes by that name.
func (w *world) does(n *node, what string, it func(context.Context)) {
	ctx := w.as(n.ctx, what)
	w.mu.Lock()
	w.under++
	w.mu.Unlock()
	w.goes(func() {
		it(ctx)
		w.mu.Lock()
		w.under--
		w.mu.Unlock()
	})
}

// draw is a number below n, the same for what in every run of a world.
func (w *world) draw(what string, n int) int {
	w.times[what]++
	h := fnv.New64a()
	_, _ = fmt.Fprint(h, what, w.times[what]) // It never fails.
	return rand.New(rand.NewPCG(w.seed, h.Sum64())).IntN(n)
}

// turn waits until it is that call's turn, and answers that it failed for some.
func (w *world) turn(ctx context.Context, format string, args ...any) error {
	return w.passes(ctx, 0, new(int), "", fmt.Sprintf(format, args...))
}

// passes is a turn that comes once so many others went by, on a way that is cut off until the turn that cut says. Of what is said meanwhile half
// is lost. Where a store answers it, that is the one.
func (w *world) passes(ctx context.Context, after int, cut *int, store, what string) error {
	if ctx.Err() != nil {
		return context.Cause(ctx) // Chance has it whether somebody who is stopped still calls, so that draws nothing.
	}
	who := whoActs(ctx)
	if who == "" {
		w.never("nobody knows who %s", what)
	}
	what = who + " " + what
	w.mu.Lock()
	c := &call{what: what, store: store, from: w.turns + after, cut: cut, goes: make(chan struct{})}
	fails := false
	if !w.calm {
		one, long := w.fails, heldUpFor
		switch {
		case *cut > w.turns:
			one = 2
		case w.givenUp(store):
			if one, long = hiccup, briefly; time.Now().Before(w.out[store]) { //fixedwait:stated the world's own clock, which goes on between two turns alone
				one = 1
			}
		}
		if w.draw(what+" held up", w.heldUp) == 0 {
			c.from += 1 << w.draw(what+" for", long)
		}
		fails = w.draw(what+" fails", one) == 0
	}
	w.waiting = append(w.waiting, c)
	w.mu.Unlock()
	select {
	case <-c.goes:
	case <-ctx.Done():
		w.mu.Lock()
		i := slices.Index(w.waiting, c)
		if i >= 0 {
			w.waiting = slices.Delete(w.waiting, i, i+1)
		}
		w.mu.Unlock()
		if i >= 0 {
			return context.Cause(ctx)
		}
		// ITS TURN HAD COME ALREADY, and which of the two is seen first isn't drawn.
	}
	if fails {
		return errNoAnswer
	}
	return nil
}

// givenUp reports whether store was, as the record stands.
func (w *world) givenUp(store string) bool {
	return slices.ContainsFunc(w.at.Also, func(b coord.ObjectBackend) bool {
		name, _ := nameOf(b)
		return b.GivenUp && name == store
	})
}

// actor is the key of a context's word on who acts.
type actor struct{}

// as is ctx for another one that acts under that name, where ctx is of one already, on that one's behalf. EACH IS CALLED DIFFERENTLY: if two
// waited for a turn by the same name, it would be left to chance whose it is.
func (w *world) as(ctx context.Context, name string) context.Context {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started[name]++
	name = fmt.Sprintf("%s.%d", name, w.started[name])
	if on := whoActs(ctx); on != "" {
		name += " on " + on
	}
	return context.WithValue(ctx, actor{}, name)
}

// whoActs is the name of the one that ctx is of.
func whoActs(ctx context.Context) string {
	name, _ := ctx.Value(actor{}).(string)
	return name
}

// goesOn hands out one turn, waits for what comes of it, and reports whether anybody took it. While all that wait are held up nobody does.
//
// WHO COMES NEXT DOESN'T HANG ON WHICH GOROUTINE WAS THE FASTER ONE: everybody waits again before a turn is drawn, and before it is asked how
// anything stands. So a world is the same in every run.
func (w *world) goesOn() bool {
	synctest.Wait()
	defer synctest.Wait()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.turns++
	var due []*call
	for _, c := range w.waiting {
		if w.calm || max(c.from, *c.cut) <= w.turns {
			due = append(due, c)
		}
	}
	if len(due) == 0 {
		return false
	}
	slices.SortStableFunc(due, func(a, b *call) int { return cmp.Or(cmp.Compare(a.from, b.from), strings.Compare(a.what, b.what)) })
	c := due[w.drawn.IntN(len(due))]
	w.waiting = slices.DeleteFunc(w.waiting, func(other *call) bool { return other == c })
	w.order = append(w.order, fmt.Sprintf("%d: %s", w.turns, c.what))
	close(c.goes)
	return true
}

// rests has that much time go by, and waits for whatever waited for it.
//
//fixedwait:bubble
func (w *world) rests(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// link is one node's way to the record, and to what the others know of it: each call and each answer has its turn, and may fail.
type link struct {
	w   *world
	cut *int // the turn until which it is cut off
}

func (l link) turn(ctx context.Context, format string, args ...any) error {
	return l.w.passes(ctx, 0, l.cut, "", fmt.Sprintf(format, args...))
}

func (l link) ObjectBackends(ctx context.Context) (coord.ObjectBackends, bool, error) {
	if err := l.turn(ctx, "reads the record"); err != nil {
		return coord.ObjectBackends{}, false, err
	}
	is, found, err := l.w.record.ObjectBackends(ctx)
	return is, found, errors.Join(err, l.turn(ctx, "has read %d", is.Version))
}

func (l link) SetObjectBackends(ctx context.Context, b coord.ObjectBackends) (coord.ObjectBackends, bool, error) {
	said := saidOf(b)
	if err := l.turn(ctx, "writes %s over %d", said, b.Version); err != nil {
		return coord.ObjectBackends{}, false, err
	}
	is, ok, err := l.w.record.SetObjectBackends(ctx, b)
	if ok {
		l.w.goesBy(is)
	}
	return is, ok, errors.Join(err, l.turn(ctx, "has written %s: %v, %d", said, ok, is.Version))
}

// goesBy has the record say so. What is held up at a store that it gives up goes on soon.
func (w *world) goesBy(is coord.ObjectBackends) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.at.Also) > 0 && len(is.Also) == 0 {
		w.sum.moved++
	}
	for _, b := range is.Also {
		if name, _ := nameOf(b); b.GivenUp && !w.givenUp(name) {
			w.sum.givenUp++
			w.out[name] = time.Now().Add(time.Duration(w.draw("gives up "+name, outage)) * time.Minute)
		}
	}
	w.at = is
	for _, c := range w.waiting {
		if w.givenUp(c.store) {
			c.from = min(c.from, w.turns+1<<briefly)
		}
	}
}

func (l link) ObjectBackendsStand(ctx context.Context, version uint64) (bool, error) {
	if err := l.turn(ctx, "asks whether %d stands", version); err != nil {
		return false, err
	}
	is, err := l.w.record.ObjectBackendsStand(ctx, version)
	return is, errors.Join(err, l.turn(ctx, "hears that %d stands: %v", version, is))
}

func (l link) WatchObjectBackends(ctx context.Context) (<-chan coord.ObjectBackendsUpdate, error) {
	ctx, stop := context.WithCancel(ctx)
	updates, err := l.w.record.WatchObjectBackends(ctx)
	if err != nil {
		stop()
		return nil, err
	}
	out := make(chan coord.ObjectBackendsUpdate)
	l.w.doing.Go(func() {
		defer close(out)
		defer stop()
		for u := range updates {
			if u.Backends != nil && l.turn(ctx, "hears of %d", u.Backends.Version) != nil {
				return // The watch ends, and the node begins another.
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

// bucket is a store as somebody reaches it. Each eighth of a large file takes them so many turns to put there.
type bucket struct {
	*memobj.Backend
	w     *world
	name  string
	takes int
}

// turn is [world.turn] of a call that it answers.
func (b bucket) turn(ctx context.Context, format string, args ...any) error {
	return b.w.passes(ctx, 0, new(int), b.name, fmt.Sprintf(format, args...))
}

// file is which one an object's name is of.
func (w *world) file(name string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.numbers[name]
}

func (b bucket) Put(ctx context.Context, name string, r io.Reader, m objstore.PutMeta) error {
	body, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	number := 0
	if _, err = fmt.Sscanf(string(body), "file %d", &number); err != nil {
		return err
	}
	b.w.mu.Lock()
	b.w.numbers[name] = number
	b.w.mu.Unlock()
	if err = b.w.passes(ctx, number%8*b.takes, new(int), "", fmt.Sprintf("puts %d into %s", number, b.name)); err != nil {
		return err
	}
	err = b.Backend.Put(ctx, name, bytes.NewReader(body), m)
	return errors.Join(err, b.w.turn(ctx, "has put %d into %s", number, b.name))
}

func (b bucket) Get(ctx context.Context, name string, off, n int64) (io.ReadCloser, error) {
	if err := b.turn(ctx, "reads %d from %s", b.w.file(name), b.name); err != nil {
		return nil, err
	}
	body, err := b.Backend.Get(ctx, name, off, n)
	if err != nil {
		return nil, answered(b.turn(ctx, "finds no %d in %s", b.w.file(name), b.name), err)
	}
	return body, b.turn(ctx, "has read %d from %s", b.w.file(name), b.name)
}

func (b bucket) Stat(ctx context.Context, name string) (objstore.Info, error) {
	if err := b.turn(ctx, "looks for %d in %s", b.w.file(name), b.name); err != nil {
		return objstore.Info{}, err
	}
	is, err := b.Backend.Stat(ctx, name)
	return is, answered(b.turn(ctx, "has looked for %d in %s: %v", b.w.file(name), b.name, err == nil), err)
}

func (b bucket) Delete(ctx context.Context, name string) error {
	if err := b.w.turn(ctx, "deletes %d from %s", b.w.file(name), b.name); err != nil {
		return err
	}
	return b.Backend.Delete(ctx, name)
}

func (b bucket) List(ctx context.Context, visit func(objstore.Info) error) error {
	if err := b.turn(ctx, "lists %s", b.name); err != nil {
		return err
	}
	var held []objstore.Info
	err := b.Backend.List(ctx, func(i objstore.Info) error { held = append(held, i); return nil })
	if err = answered(b.turn(ctx, "has listed %d in %s", len(held), b.name), err); err != nil {
		return err
	}
	for _, i := range held {
		if b.w.leavesOut(i.Name) {
			continue
		}
		if err = visit(i); err != nil {
			return err
		}
	}
	return nil
}

// leavesOut is whether no listing says anything of the object called name, which is one that the company names then.
func (w *world) leavesOut(name string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	number := w.numbers[name]
	_, named := w.files[number]
	return named && w.unlisted > 0 && number%w.unlisted == 0
}

// ListRange has none: a bucket is listed whole.
func (b bucket) ListRange(context.Context, string, string, func(objstore.Info) error) error {
	return objstore.ErrUnordered
}

func (b bucket) DirectUpload() (bool, string) { return true, "" }

// PresignPut answers the store's name for an address.
func (b bucket) PresignPut(_ context.Context, _ string, r objstore.PresignRequest) (objstore.Presigned, error) {
	return objstore.Presigned{URL: b.name, Expires: time.Now().Add(r.Expires)}, nil
}

// answered is what a caller hears: that no answer came, or the answer.
func answered(lost, is error) error {
	if lost != nil {
		return lost
	}
	return is
}

type settings struct {
	Store string `json:"store"`
}

func entry(name string) coord.ObjectBackend {
	is, _ := json.Marshal(settings{name}) // A string, which has no way to fail.
	return coord.ObjectBackend{Settings: is}
}

func nameOf(b coord.ObjectBackend) (string, error) {
	var is settings
	err := json.Unmarshal(b.Settings, &is)
	return is.Store, err
}

// saidOf is a record in short, "b, a > c (closed)" for new files in b, others in a, and c to be opened, and "b, a!" where a was given up.
func saidOf(b coord.ObjectBackends) string {
	said, _ := nameOf(b.In)
	for _, also := range b.Also {
		name, _ := nameOf(also)
		if said += ", " + name; also.GivenUp {
			said += "!"
		}
	}
	if b.Next != nil {
		name, _ := nameOf(*b.Next)
		said += " > " + name
	}
	if b.Closed {
		said += " (closed)"
	}
	return said
}

// clock is a little later each time that it is asked: objects are listed by the moment that each was named at, and two of the same would come in
// another order in every run of a world.
func (w *world) clock() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.asked++
	return time.Now().Add(time.Duration(w.asked) * time.Millisecond)
}

// begins has the node called name go by the record, once it can. The one that was called so stops, or is cut off for a while, so that none of
// the others sees it any more, and goes on.
//
//fixedwait:bubble
func (w *world) begins(name string) {
	lost := w.drawn.IntN(2) == 0
	ctx, stop := context.WithCancel(w.as(w.ctx, name))
	n := &node{name: name, way: link{w, new(int)}, ctx: ctx, stop: stop}
	w.mu.Lock()
	if was := w.nodes[name]; was != nil && lost {
		*was.way.cut = w.turns + w.drawn.IntN(w.cutOff)
		w.unseen = append(w.unseen, was)
	} else if was != nil {
		was.stop()
	}
	if len(w.unseen) > len(w.nodes) {
		w.unseen[0].stop()
		w.unseen = w.unseen[1:]
	}
	w.nodes[name] = n
	delete(w.said, name)
	w.mu.Unlock()
	changed := make(chan struct{}, 1)
	cfg := whereabouts.Config{Records: n.way, Name: nameOf,
		Open: func(ctx context.Context, b coord.ObjectBackend) (whereabouts.Opened, error) {
			of, err := nameOf(b)
			is := bucket{w.stores[of], w, of, 30}
			if err == nil {
				err = is.turn(ctx, "opens %s", of)
			}
			return whereabouts.Opened{Backend: is}, err
		}}
	w.goes(func() {
		defer stop()
		var at *whereabouts.Whereabouts
		for at == nil {
			record, _, err := cfg.Records.ObjectBackends(ctx)
			if err == nil {
				at, err = whereabouts.Open(ctx, cfg, record)
			}
			if err != nil {
				select {
				case <-time.After(time.Second):
				case <-ctx.Done():
					return
				}
			}
		}
		store, err := objstore.NewStoreKept(at, w.clock)
		if err != nil {
			w.never("NewStoreKept: %v", err)
			return
		}
		w.mu.Lock()
		n.at, n.store = at, store
		w.mu.Unlock()
		w.doing.Go(func() {
			at.Run(ctx, func() {
				select {
				case changed <- struct{}{}:
				default:
				}
			})
		})
		for ctx.Err() == nil {
			is := at.State() // As it was before anybody hears of it.
			if n.way.turn(ctx, "says how far it is") == nil {
				w.mu.Lock()
				if w.nodes[name] == n {
					w.said[name] = is
				}
				w.mu.Unlock()
			}
			select {
			case <-changed:
			case <-time.After(time.Minute):
			case <-ctx.Done():
			}
		}
	})
}

// one is a node that works, nil while none does.
func (w *world) one() *node { return w.oneOf(w.works()) }

func (w *world) oneOf(works []*node) *node {
	if len(works) == 0 {
		return nil
	}
	return works[w.drawn.IntN(len(works))]
}

// sees reports whether n is one that the others see.
func (w *world) sees(n *node) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return n != nil && w.nodes[n.name] == n
}

// works is each node that does, the unseen ones after the others.
func (w *world) works() []*node {
	w.mu.Lock()
	defer w.mu.Unlock()
	var all []*node
	for _, name := range slices.Sorted(maps.Keys(w.nodes)) {
		all = append(all, w.nodes[name])
	}
	return slices.DeleteFunc(append(all, w.unseen...), func(n *node) bool { return n.store == nil || n.ctx.Err() != nil })
}

// named has the company name o as the file with that number.
func (w *world) named(number int, o objstore.Object) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.files[number] = o
	w.sum.named++
}

func body(number int) string { return fmt.Sprintf("file %d", number) }

// uploads has n take the file with that number, or a browser that n gave an address.
func (w *world) uploads(n *node, number int) {
	direct := w.drawn.IntN(3) == 0
	browser := w.as(w.ctx, "browser") // It goes on when the node has stopped.
	w.does(n, "upload", func(ctx context.Context) {
		var o objstore.Object
		var err error
		if !direct {
			o, err = n.store.Put(ctx, strings.NewReader(body(number)), 100, objstore.PutMeta{})
		} else {
			o = objstore.Object{Key: n.store.Mint(), Size: int64(len(body(number))), Hash: objstore.HashOf([]byte(body(number)))}
			var signed objstore.Presigned
			signed, err = n.store.PresignPut(ctx, o.Key, objstore.PresignRequest{Size: o.Size, ContentType: "text/plain", SHA256: o.Hash,
				Expires: 10 * time.Second})
			if err == nil {
				err = bucket{w.stores[signed.URL], w, signed.URL, 150}.Put(browser, o.Key.Name(), strings.NewReader(body(number)), objstore.PutMeta{})
			}
			if err == nil {
				err = n.store.Landed(ctx, o)
			}
		}
		if errors.Is(err, whereabouts.ErrLeft) || errors.Is(err, objstore.ErrNotFound) {
			w.mu.Lock()
			w.sum.late++
			w.mu.Unlock()
		}
		if err == nil && n.way.turn(ctx, "names %d", number) == nil {
			w.named(number, o)
		}
	})
}

// aFile is one that the company names, 0 for none.
func (w *world) aFile() (number int, o objstore.Object) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.files) == 0 {
		return 0, objstore.Object{}
	}
	number = slices.Sorted(maps.Keys(w.files))[w.drawn.IntN(len(w.files))]
	return number, w.files[number]
}

// reads has n read the file with that number, which has to be found for as long as it is named.
func (w *world) reads(n *node, number int, o objstore.Object) {
	whole := w.drawn.IntN(2) == 0
	w.does(n, "read", func(ctx context.Context) {
		got := body(number)
		var err error
		if whole {
			var r io.ReadCloser
			if r, err = n.store.Open(ctx, o); err == nil {
				var read []byte
				read, err = io.ReadAll(r)
				err = errors.Join(err, r.Close())
				got = string(read)
			}
		} else {
			_, err = n.store.Stat(ctx, o.Key)
		}
		w.mu.Lock()
		_, is := w.files[number]
		w.mu.Unlock()
		if is && (errors.Is(err, objstore.ErrNotFound) || err == nil && got != body(number)) {
			w.never("%s is told of file %d: %q, %v", whoActs(ctx), number, got, err)
		}
	})
}

// deletes has nobody name the file with that number any more, and n delete its object.
func (w *world) deletes(n *node, number int, o objstore.Object) {
	w.mu.Lock()
	delete(w.files, number)
	w.mu.Unlock()
	w.does(n, "delete", func(ctx context.Context) { _ = n.store.Delete(ctx, o.Key) }) // What stays behind is nobody's.
}

// givesUp has somebody at n give up one of the stores that the files are on their way out of.
func (w *world) givesUp(n *node) {
	which := w.drawn.IntN(len(worldStores))
	w.does(n, "giving up", func(ctx context.Context) {
		record, _, err := n.way.ObjectBackends(ctx)
		if err != nil || len(record.Also) == 0 {
			return
		}
		store, _ := nameOf(record.Also[which%len(record.Also)])
		if without, left := move.GiveUp(record, store, nameOf); left {
			_, _, _ = n.way.SetObjectBackends(ctx, without) // Without an answer they didn't.
		}
	})
}

// Named is what the rows say, as a node has read them or as they are.
func (w *world) Named(_ context.Context, among []objstore.Key, current bool) (map[objstore.Key]objstore.Reference, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	files := w.behind
	if current {
		files = w.files
	}
	named := map[objstore.Key]objstore.Reference{}
	for number, o := range files {
		if slices.Contains(among, o.Key) {
			named[o.Key] = objstore.Reference{Object: o, NamedBy: body(number)}
		}
	}
	return named, true, nil
}

// Expendable is none: each file is one that somebody waits for.
func (*world) Expendable(context.Context, []objstore.Key) (map[objstore.Key]struct{}, error) {
	return nil, nil
}

// Lacking is what the rows as they are name and in doesn't give.
func (w *world) Lacking(ctx context.Context, in objstore.Backend, found func(objstore.Reference, bool) error) (string, error) {
	w.mu.Lock()
	files := maps.Clone(w.files)
	w.mu.Unlock()
	for _, number := range slices.Sorted(maps.Keys(files)) {
		_, err := in.Stat(ctx, files[number].Key.Name())
		if err == nil {
			continue
		}
		if ctx.Err() != nil { // The pass is over, and how much of this comes about yet is nobody's to say.
			return "", ctx.Err()
		}
		w.mu.Lock()
		w.sum.asked++
		w.mu.Unlock()
		if err = found(objstore.Reference{Object: files[number], NamedBy: body(number)}, !errors.Is(err, objstore.ErrNotFound)); err != nil {
			return "", err
		}
	}
	return "", nil
}

// moves has a node that the others see take the files where they are wished, where one works, until stop is called or that node ends.
//
//fixedwait:bubble
func (w *world) moves() (stop context.CancelFunc) {
	n := w.oneOf(slices.DeleteFunc(w.works(), func(n *node) bool { return !w.sees(n) }))
	if n == nil {
		return func() {}
	}
	ctx, stop := context.WithCancel(w.as(n.ctx, "mover"))
	over := make(chan struct{}, 1) // a pass is
	m, err := move.NewMover(move.Config{Records: n.way, Rows: w, Name: nameOf, Kept: n.at.Kept, Nodes: w.runs, Now: time.Now,
		Changed: func() {
			select {
			case over <- struct{}{}:
			default:
			}
		}})
	if err != nil {
		w.never("NewMover: %v", err)
		return stop
	}
	w.mu.Lock()
	w.mover = n
	w.movers++
	w.mu.Unlock()
	w.goes(func() {
		defer stop()
		defer m.End()
		var open time.Time // when the last pass ended that something was left open to
		for ctx.Err() == nil {
			w.mu.Lock()
			wish := entry(w.wish)
			w.mu.Unlock()
			at, err := m.Look(ctx, &wish)
			if at.Report != nil && at.Report.Lost.Count > 0 {
				w.never("whoever moves the files calls %+v lost", at.Report.Lost.First)
			}
			w.mu.Lock()
			w.waits = fmt.Sprintf("%q, %v", at.Waits, err)
			if at.Report != nil && at.Report.Open != nil && !at.Ended.Equal(open) {
				open = at.Ended
				w.sum.open++
			}
			w.mu.Unlock()
			again := time.Minute
			if at.Write != nil || err != nil {
				again = time.Second
			}
			select {
			case <-over:
			case <-time.After(again):
			case <-ctx.Done():
			}
		}
		w.mu.Lock()
		w.movers--
		w.mu.Unlock()
	})
	return stop
}

// runs is each node that runs, with what it said last.
func (w *world) runs(context.Context, coord.ObjectBackends) (nodes []move.Node, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, name := range slices.Sorted(maps.Keys(w.nodes)) {
		one := move.Node{Name: name}
		if is, ok := w.said[name]; ok {
			one.Says = &is
		}
		nodes = append(nodes, one)
	}
	return nodes, nil
}

// lives has all of it go on for a while, and then the files get where they are wished with nothing new beginning.
//
//fixedwait:bubble
func (w *world) lives() {
	for _, name := range []string{"node-a", "node-b", "node-c"} {
		w.begins(name)
	}
	stop, put := func() {}, 0
	for w.turns < worldTurns {
		if !w.goesOn() || w.drawn.IntN(30) == 0 {
			w.rests([]time.Duration{100 * time.Millisecond, time.Second, 20 * time.Second}[w.drawn.IntN(3)])
		}
		if !w.sees(w.mover) || w.drawn.IntN(150) == 0 {
			if w.drawn.IntN(2) == 0 {
				stop() // Else it goes on beside the new one.
			}
			stop = w.moves()
		}
		n := w.one()
		if n == nil {
			continue
		}
		in := func(so int) bool { return w.drawn.IntN(so) == 0 }
		if in(w.puts) {
			put++
			w.uploads(n, put)
		}
		if number, o := w.aFile(); number > 0 && in(20) {
			w.reads(n, number, o)
		} else if number > 0 && in(4*w.puts) {
			w.deletes(n, number, o)
		}
		if in(w.starts) {
			w.begins(n.name)
		}
		if w.gives > 0 && in(w.gives) {
			w.givesUp(n)
		}
		w.mu.Lock()
		if in(w.wishes) {
			w.wish = worldStores[w.drawn.IntN(len(worldStores))]
		}
		if in(60) {
			w.behind = maps.Clone(w.files)
		}
		w.mu.Unlock()
	}
	w.mu.Lock()
	w.calm, w.behind = true, maps.Clone(w.files)
	w.mu.Unlock()
	for began := time.Now(); ; {
		if !w.goesOn() {
			w.rests(time.Second)
		}
		is, _, err := w.record.ObjectBackends(w.ctx)
		w.mu.Lock()
		movers, over := w.movers, w.under == 0 && saidOf(is) == w.wish
		wish, waits := w.wish, w.waits
		w.mu.Unlock()
		switch {
		case err != nil:
			w.never("ObjectBackends: %v", err)
			return
		case over:
			return
		case w.turns > worldTurns+calmTurns, time.Since(began) > calmTime:
			w.never("the files are in %s after %s of calm, and don't get to %s: %s", saidOf(is), time.Since(began), wish, waits)
			return
		case movers == 0:
			w.moves()
		}
	}
}

// ends is that each file is where it is to be, whichever node is asked for it.
//
//fixedwait:bubble
func (w *world) ends() {
	w.mu.Lock()
	files := maps.Clone(w.files)
	w.mu.Unlock()
	for _, number := range slices.Sorted(maps.Keys(files)) {
		if _, err := w.stores[w.wish].Stat(w.ctx, files[number].Key.Name()); err != nil {
			w.never("file %d isn't in %s: %v", number, w.wish, err)
		}
		for _, n := range w.works() {
			w.reads(n, number, files[number])
		}
	}
	for under := 1; under > 0; {
		if !w.goesOn() {
			w.rests(time.Second)
		}
		w.mu.Lock()
		under = w.under
		w.mu.Unlock()
	}
}

// NOTHING THAT THE COMPANY NAMES IS EVER LOST OR SAID TO BE, while its files go from store to store under its hands: whatever a node has heard by
// then, however long a call takes, whether it is answered or not, whoever moves them and how often that is somebody else, a node that starts anew,
// somebody who changes their mind on the way, and one who gives up a store that works. And they get where they are wished once that stands still.
//
// Mutations: ask where an object is looked for before it is stored; go by what the node heard of that; say that an object is nowhere without asking;
// drop the others without a pass that began once they were closed, without closing them, or without asking the rows what is lacking; call a file
// lost that the store they go to didn't answer for, or that one which was given up didn't answer for once.
func TestNothingIsLostOnTheWay(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var all sum
	ran := 0
	t.Run("in a world", func(t *testing.T) {
		for seed := range uint64(worlds) {
			t.Run(fmt.Sprint(seed), func(t *testing.T) {
				t.Parallel()
				w := inAWorld(t, seed)
				for _, wrong := range w.wrong {
					t.Error(wrong)
				}
				if len(w.wrong) > 0 {
					t.Logf("the turns before the first of those:\n%s", strings.Join(w.order[max(0, w.first-300):w.first], "\n"))
				}
				mu.Lock()
				defer mu.Unlock()
				ran++
				all.named, all.late = all.named+w.sum.named, all.late+w.sum.late
				all.asked, all.moved = all.asked+w.sum.asked, all.moved+w.sum.moved
				all.givenUp, all.open = all.givenUp+w.sum.givenUp, all.open+w.sum.open
			})
		}
	})
	t.Logf("in %d worlds %d files were named, %d were put too late, %d were asked for by the rows alone, and %d moves were made; "+
		"%d stores were given up, and %d passes went without an answer of one", ran, all.named, all.late, all.asked, all.moved, all.givenUp, all.open)
	if ran == worlds && (all.named < 10*worlds || all.late < worlds/4 || all.asked < worlds || all.moved < worlds || all.givenUp < worlds/2 || all.open < worlds/2) {
		t.Errorf("in %d worlds that came about: %+v, too little to say much", worlds, all)
	}
}

// A WORLD IS THE SAME IN EVERY RUN, so that one in which something is lost can be looked at again, by its number, and what came about in all of
// them is one figure each.
//
// Mutation: hand out a turn while somebody still goes on; have two that work at the same time be called the same; count what a pass still did
// once it was over; wish the files elsewhere before whoever was to move them has read where to.
func TestAWorldIsTheSameInEveryRun(t *testing.T) {
	t.Parallel()
	for seed := range uint64(16) {
		is, was := inAWorld(t, seed), inAWorld(t, seed)
		if is.sum != was.sum {
			t.Errorf("world %d came to %+v once and to %+v again", seed, is.sum, was.sum)
		}
		once, again := is.order, was.order
		if len(once) < worldTurns/2 {
			t.Errorf("world %d has %d turns, too few to say much", seed, len(once))
		}
		if slices.Equal(once, again) {
			continue
		}
		i := 0
		for i < min(len(once), len(again)) && once[i] == again[i] {
			i++
		}
		t.Errorf("world %d, of %d turns once and %d again, is another one after\n%s", seed, len(once), len(again),
			strings.Join(once[max(0, i-5):min(i+1, len(once))], "\n"))
	}
}

// inAWorld is that one, once it is over.
func inAWorld(t *testing.T, seed uint64) (w *world) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		w = newWorld(t, seed)
		ctx, over := context.WithCancel(t.Context())
		w.ctx = ctx
		w.lives()
		if len(w.wrong) == 0 {
			w.ends()
		}
		over()
		w.doing.Wait()
	})
	return w
}

// newWorld is one whose files are in a, and are to be in b.
func newWorld(t *testing.T, seed uint64) *world {
	w := &world{t: t, seed: seed, drawn: rand.New(rand.NewPCG(seed, 0)), record: coordmemory.NewFleet(), stores: map[string]*memobj.Backend{},
		times: map[string]int{}, started: map[string]int{}, wish: "b", numbers: map[string]int{}, files: map[int]objstore.Object{},
		behind: map[int]objstore.Object{}, nodes: map[string]*node{}, said: map[string]whereabouts.State{}, out: map[string]time.Time{}}
	for _, name := range worldStores {
		w.stores[name] = memobj.New()
	}
	one := func(of []int) int { return of[w.drawn.IntN(len(of))] }
	w.heldUp, w.fails, w.puts = one(likes.heldUp), one(likes.fails), one(likes.puts)
	w.wishes, w.starts, w.cutOff, w.unlisted = one(likes.wishes), one(likes.starts), one(likes.cutOff), one(likes.unlisted)
	w.gives = one(likes.gives)
	is, ok, err := w.record.SetObjectBackends(t.Context(), coord.ObjectBackends{In: entry("a")})
	if err != nil || !ok {
		t.Fatalf("SetObjectBackends = %v, %v", ok, err)
	}
	w.at = is
	return w
}
