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
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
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

// THE FIRST STORE IS THE ONE THAT THE FLEET KEEPS ITSELF, and what the files left there stays for so long. An upload into it has ended by then, and no
// row names an object whose key was minted half as long ago.
const (
	stays = time.Minute
	ends  = 20 * time.Minute
)

// apart is how much longer than one of the code's own times somebody here waits. WHAT ENDS AT THE INSTANT AT WHICH THEY WAKE is heard before or after that
// by chance, and the world would be another one in every run.
const apart = time.Microsecond

// untilBack is for how many turns a call is held up that goes on only once files are back in the fleet's own store ([world.returns]), and untilMarked for
// one that does once the record has a mark again: chance alone would hardly ever have it wait for that long.
const (
	untilBack   = 1 << 40
	untilMarked = 1 << 41
)

// likes are what a world may be like, of which each draws one a row, so that much of one thing leaves room for another elsewhere: in one call of
// so many is one held up, one fails, in one turn of so many somebody uploads a file, reads one, wishes the files elsewhere, does so where they are where
// they were wished, and a node starts anew, and the one before it is cut off for so many turns at most. Of so many files that the company names one is in
// no listing, and none for 0. In one turn of so many somebody gives up a store that the files are on their way out of, and never for 0. For so many turns
// the same ones come before others, and for 0 whose turn comes is drawn each time. In one case of so many somebody wants the files back in the fleet's own
// store right when it is being emptied.
//
// IN ONE HALF OF THE WORLDS ALL KINDS OF THINGS GO WRONG, and there the files seldom get where they are wished before somebody wishes them elsewhere. In the
// other half they go to and fro between the fleet's own store and another, which is emptied behind them each time.
var likes = [2]struct{ heldUp, fails, puts, reads, wishes, leaves, starts, cutOff, unlisted, gives, ranks, turns []int }{{
	heldUp: []int{4, 12, 40}, fails: []int{15, 40, 200}, puts: []int{30, 100}, reads: []int{20}, wishes: []int{100, 300, 900}, leaves: []int{300},
	starts: []int{100, 300, 900}, cutOff: []int{50, 1000}, unlisted: []int{0, 3, 10}, gives: []int{0, 60, 300}, ranks: []int{0, 100, 400}, turns: []int{2, 8},
}, {
	heldUp: []int{40, 400}, fails: []int{200, 1000}, puts: []int{100}, reads: []int{50}, wishes: []int{1000}, leaves: []int{40},
	starts: []int{100, 300}, cutOff: []int{50, 1000}, unlisted: []int{0, 3}, gives: []int{0}, ranks: []int{0, 100, 400}, turns: []int{1, 2},
}}

var (
	worldStores = []string{"a", "b", "c"}
	worldNodes  = []string{"node-a", "node-b", "node-c"}
)

// world is a company whose files are moved while its nodes work. Each call of the record or of a store waits for its turn before it does
// anything and again before it is answered, and whose turn comes is drawn. So each world is another order in which all of it may come about, also
// one where a call is held up for longer than a whole move takes.
type world struct {
	t      *testing.T
	ctx    context.Context // ends once the world is over
	seed   uint64
	drawn  *rand.Rand // of the one goroutine that hands out the turns
	record *coordmemory.Fleet
	stores map[string]objstore.Backend
	own    *broker // the first of them

	heldUp, fails, puts, looks, wishes, leaves, starts, cutOff, unlisted, gives, ranks, turnsBack int // what it is like

	mu      sync.Mutex
	calm    bool // no call fails or is held up any more
	turns   int
	waiting []*call
	order   []string // whose turn it was
	times   map[string]int
	ranked  map[string]uint64 // what [world.rank] answers for as long as in is what it was
	in      int
	started map[string]int // how many were under each name
	wish    string
	news    chan struct{}  // closed once somebody wishes them elsewhere
	leap    int            // the turn at which much time goes by where the files wait for that
	left    bool           // new files don't go into the fleet's own store any more, since the last turn
	fresh   bool           // the record has a mark, since then
	crosses bool           // a request to rest that was made under an earlier mark comes just as somebody asks for it to be emptied under this one
	marks   []uint64       // up to where the record ever said that the fleet's own store is to be emptied
	putting map[int]upload // each file that somebody is still putting somewhere, by its number
	hurries string         // the one that is always the next to have a turn
	numbers map[string]int // the file that an object is, by its name
	files   map[int]objstore.Object
	behind  map[int]objstore.Object // the files as a node's rows have them, which are older
	at      coord.ObjectBackends    // where the files are
	is      string                  // that in short
	out     map[string]time.Time    // until when a store gives nobody an answer
	nodes   map[string]*node
	unseen  []*node                      // the ones that work where none of the others sees them
	said    map[string]whereabouts.State // what each node last said of itself
	under   int                          // how many do something with a file
	mover   *node                        // the last one that began to move them
	movers  int
	busy    int    // how many of them have something under way, or look again at once
	waits   string // what the files wait for, as somebody who moves them was told last
	wrong   []string
	first   int  // how many turns there were before the first of those
	asked   int  // how often somebody asked for the time
	emptied bool // the fleet's own store was, since files went there last
	sum     sum

	doing sync.WaitGroup
}

// upload is a file that isn't named yet: the object that it is, and where the fleet's own store has its bytes, 0 for one that got none.
type upload struct {
	key objstore.Key
	at  uint64
}

// sum is how much of what came about: the files that were named, those that were put where nobody looks any more, those that the rows alone said a
// store lacked, the moves that were made, the stores that were given up, and the passes that one of those left something open to; and how often the
// fleet's own store was emptied, how many requests for that came once no mark stood any more, how many to rest came under a later one, and how often
// files went there again afterwards.
type sum struct{ named, late, asked, moved, givenUp, open, emptied, overdue, crossed, back int }

// call is one that waits for its turn, which it doesn't get before so many went by, nor while its way is cut off.
type call struct {
	who   string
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
	still int // where its uploads into a store that the files have left stand still once it is cut off, of so many places
}

// stands is in how many places an upload may stand still: before it is whole, and before anybody hears that it is.
const stands = 2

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

// does has n do something with a file, which goes by that name, and answers who does.
func (w *world) does(n *node, what string, it func(context.Context)) (who string) {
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
	return whoActs(ctx)
}

// draw is a number below n, the same for what in every run of a world.
func (w *world) draw(what string, n int) int {
	w.times[what]++
	return rand.New(w.source(what + strconv.Itoa(w.times[what]))).IntN(n)
}

// source is where the numbers for what come from.
func (w *world) source(what string) *rand.PCG {
	h := fnv.New64a()
	_, _ = io.WriteString(h, what) // It never fails.
	return rand.NewPCG(w.seed, h.Sum64())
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
	c := &call{who: who, what: what, store: store, from: w.turns + after, cut: cut, goes: make(chan struct{})}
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
	if w.ranks > 0 && !w.calm {
		// THE LAST OF THEM WAITS FOR AS LONG AS THE OTHERS HAVE SOMETHING TO DO, while all of a move goes by.
		c = slices.MaxFunc(due, func(a, b *call) int { return cmp.Compare(w.rank(a.who), w.rank(b.who)) })
	}
	if i := slices.IndexFunc(due, func(c *call) bool { return c.who == w.hurries }); i >= 0 {
		c = due[i]
	}
	w.waiting = slices.DeleteFunc(w.waiting, func(other *call) bool { return other == c })
	w.order = append(w.order, strconv.Itoa(w.turns)+": "+c.what)
	close(c.goes)
	return true
}

// rank is that of the one called who, which is another one after so many turns.
func (w *world) rank(who string) uint64 {
	in := w.turns / w.ranks
	if w.ranked == nil || in != w.in {
		w.ranked, w.in = map[string]uint64{}, in
	}
	if _, known := w.ranked[who]; !known {
		w.ranked[who] = w.source(strconv.Itoa(in) + who).Uint64()
	}
	return w.ranked[who]
}

// elapses has that much time go by, and waits for whatever waited for it.
//
//fixedwait:bubble
func (w *world) elapses(d time.Duration) {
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
		l.w.mayBeEmptied(ctx, is)
		l.w.goesBy(is)
	}
	return is, ok, errors.Join(err, l.turn(ctx, "has written %s: %v, %d", said, ok, is.Version))
}

// mayBeEmptied holds what the record is to say next to what makes it harmless that somebody empties the fleet's own store late: A MARK COMES ONLY WHERE NOTHING
// UP TO IT MAY STILL BE NAMED, NOBODY NAMES THE STORE WHILE THERE IS ONE, AND IT GOES ONLY ONCE NOTHING IS THERE UP TO IT. ([world.takes] holds who empties
// it to the marks.) Chance would seldom have a broken one of these cost a file.
func (w *world) mayBeEmptied(ctx context.Context, is coord.ObjectBackends) {
	there, err := w.own.State(context.WithoutCancel(ctx), false)
	var early []int
	w.mu.Lock()
	was, own := w.at, w.own.Name()
	if marked(is) {
		w.marks = append(w.marks, is.Emptying.Through)
		for number, one := range w.putting {
			if one.at > 0 && one.at <= is.Emptying.Through && !tooOld(one.key) {
				early = append(early, number)
			}
		}
	}
	w.mu.Unlock()
	slices.Sort(early)
	named := slices.ContainsFunc(is.Named(), func(b coord.ObjectBackend) bool {
		name, _ := nameOf(b)
		return name == own
	})
	switch {
	case err != nil:
		w.never("ask how %s is: %v", own, err)
	case len(early) > 0:
		w.never("%s is to be emptied up to %d, and the files %v may still be named, which are there by then", own, is.Emptying.Through, early)
	case marked(is) && named:
		w.never("the files are in %s, and somebody may still empty %s up to %d", saidOf(is), own, is.Emptying.Through)
	case marked(was) && !marked(is) && there.First <= was.Emptying.Through:
		w.never("%s was to be emptied up to %d, which nobody does any more, and what it got from %d on is there", own, was.Emptying.Through, there.First)
	}
}

// goesBy has the record say so. What is held up at a store that it gives up goes on soon.
func (w *world) goesBy(is coord.ObjectBackends) {
	w.mu.Lock()
	defer w.mu.Unlock()
	own := w.own.Name()
	in, _ := nameOf(is.In)
	if in == own && w.emptied {
		w.emptied = false
		w.sum.back++
	}
	was, _ := nameOf(w.at.In)
	w.is = saidOf(is)
	w.left = w.left || was == own && in != own
	if in == own && was != own {
		w.returns(2)
	} else if w.is == own {
		w.returns(1)
	}
	if w.leap = w.turns + 300; is.Emptying != nil {
		w.leap = w.turns + 1 + w.draw("lets time go by", 60)
	}
	if len(w.at.Also) > 0 && len(is.Also) == 0 {
		w.sum.moved++
	}
	anew := marked(is) && !marked(w.at)
	w.crosses, w.fresh = w.crosses && marked(is), w.fresh || anew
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
		if anew && c.from >= untilMarked {
			if w.draw(c.what+" crosses", 2) == 0 {
				w.crosses = true
				continue
			}
			c.from = w.turns + 1<<w.draw(c.what+" goes on under a mark", heldUpFor/2)
		}
	}
}

// returns has one in so many of the calls that wait for the files to be back in the fleet's own store go on soon, and as many of the nodes that are cut
// off get through again: some once new files go there, and the rest once all of them are there. The caller holds w.mu.
func (w *world) returns(so int) {
	soon := func(who string) (turn int, ok bool) {
		return w.turns + 1<<w.draw(who+" goes on in", heldUpFor/2+2), w.draw(who+" goes on", so) == 0
	}
	for _, c := range w.waiting {
		if turn, ok := soon(c.what); ok && c.from >= untilBack && c.from < untilMarked {
			c.from = turn
		}
	}
	for i, n := range w.unseen {
		if turn, ok := soon(fmt.Sprintf("%s, %d of the unseen", n.name, i)); ok {
			*n.way.cut = min(*n.way.cut, turn)
		}
	}
}

// wants has somebody wish the files in that store, of which whoever moves them hears at once. The caller holds w.mu.
func (w *world) wants(store string) {
	w.wish = store
	close(w.news)
	w.news = make(chan struct{})
}

// marked reports whether the record says up to where the fleet's own store is to be emptied.
func marked(is coord.ObjectBackends) bool { return is.Emptying != nil && is.Emptying.Through > 0 }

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

// bucket is a store as somebody reaches it, from a node or, for nil, from a browser. Each eighth of a large file takes them so many turns to put there.
type bucket struct {
	objstore.Backend
	w     *world
	name  string
	takes int
	on    *node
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
	if own, is := b.Backend.(*broker); is {
		return b.sends(ctx, own, name, number, body)
	}
	if err = b.w.passes(ctx, number%8*b.takes, new(int), "", fmt.Sprintf("puts %d into %s", number, b.name)); err != nil {
		return err
	}
	err = b.Backend.Put(ctx, name, bytes.NewReader(body), m)
	return errors.Join(err, b.w.turn(ctx, "has put %d into %s", number, b.name))
}

// sends puts it into the store that the fleet keeps itself: the bytes come there first, and what names them a while later. An upload that fails in
// between takes them back, unless it went with its node. ONE THAT NOBODY WAITS FOR, because it is a browser's or none of the others sees its node, stands
// still at either end of that until files go there again.
func (b bucket) sends(ctx context.Context, own *broker, name string, number int, body []byte) error {
	ctx, stop := context.WithTimeout(ctx, ends/2) // One that stands still is given up.
	defer stop()
	if err := b.w.turn(ctx, "sends %d to %s", number, b.name); err != nil {
		return err
	}
	at, err := own.takesIn(name, body)
	if err != nil {
		return err
	}
	begins, over, still := number%8*b.takes, 0, stands
	seen := b.on != nil && b.w.sees(b.on)
	key, _ := objstore.KeyOfName(name)
	b.w.mu.Lock()
	if _, is := b.w.putting[number]; is { // Whoever moves the files puts those that have a name.
		b.w.putting[number] = upload{key, at}
	}
	in, _ := nameOf(b.w.at.In)
	switch {
	case in == b.name:
	case b.on == nil:
		still = b.w.draw(fmt.Sprintf("%d stands still in %s", number, b.name), stands+1)
	case !seen:
		still = b.on.still
	}
	b.w.mu.Unlock()
	switch still {
	case 0:
		begins = untilBack
	case 1:
		begins, over = 0, untilBack
	}
	if err = b.w.passes(ctx, begins, new(int), "", fmt.Sprintf("puts %d into %s", number, b.name)); err == nil {
		own.names(name, body, at)
		return b.w.passes(ctx, over, new(int), "", fmt.Sprintf("has put %d into %s", number, b.name))
	}
	if b.on == nil || b.on.ctx.Err() == nil {
		back, given := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer given()
		if b.w.turn(back, "takes %d back from %s", number, b.name) == nil {
			own.takesBack(at)
		}
	}
	return err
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
	own, is := b.Backend.(*broker)
	if !is {
		return b.Backend.Delete(ctx, name)
	}
	at := own.unnames(name)
	err := b.w.turn(ctx, "takes %d away from %s", b.w.file(name), b.name)
	if err == nil {
		own.takesBack(at)
	}
	return err
}

func (b bucket) Pending(ctx context.Context, visit func(objstore.Pending) error) error {
	if err := b.turn(ctx, "looks for uploads into %s", b.name); err != nil {
		return err
	}
	var under []objstore.Pending
	err := b.Backend.Pending(ctx, func(p objstore.Pending) error { under = append(under, p); return nil })
	if err = answered(b.turn(ctx, "has found %d uploads into %s", len(under), b.name), err); err != nil {
		return err
	}
	for _, p := range under {
		if err = visit(p); err != nil {
			return err
		}
	}
	return nil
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

// own is the store that the fleet keeps itself, as whoever moves the files at a node reaches it.
type own struct {
	*broker
	w  *world
	on *node
}

func (o own) State(ctx context.Context, used bool) (move.OwnState, error) {
	if err := o.w.turn(ctx, "asks how %s is", o.Name()); err != nil {
		return move.OwnState{}, err
	}
	is, err := o.broker.State(ctx, used)
	return is, errors.Join(err, o.w.turn(ctx, "hears how %s is: %+v", o.Name(), is))
}

func (o own) Open(ctx context.Context) (objstore.Backend, error) {
	return bucket{o.broker, o.w, o.Name(), 30, o.on}, o.w.turn(ctx, "opens %s to look at it", o.Name())
}

// Empty comes late for certain where one to rest crosses it, and the files are to go back.
func (o own) Empty(ctx context.Context, through uint64) error {
	o.w.mu.Lock()
	crosses := o.w.crosses && !o.w.calm
	if o.w.crosses = false; crosses {
		for _, c := range o.w.waiting {
			if c.from >= untilMarked {
				c.from = o.w.turns + 1
			}
		}
	}
	if crosses || !o.w.calm && o.w.draw("wants them back", o.w.turnsBack) == 0 {
		o.w.wants(o.Name())
	}
	o.w.mu.Unlock()
	return o.asks(ctx, fmt.Sprintf("empties %s through %d", o.Name(), through), untilBack, crosses, func() error {
		o.w.takes(through)
		return o.broker.Empty(o.w.ctx, through)
	})
}

func (o own) Rest(ctx context.Context) error { return o.rest(ctx, false) }

// rest is [own.Rest], which comes about under the next mark for certain where it is late.
func (o own) rest(ctx context.Context, late bool) error {
	under := o.w.mark()
	return o.asks(ctx, "has "+o.Name()+" rest", untilMarked, late, func() error {
		if o.w.mark() > under {
			o.w.mu.Lock()
			o.w.sum.crossed++
			o.w.mu.Unlock()
		}
		return o.broker.Rest(o.w.ctx)
	})
}

func (o own) Wake(ctx context.Context) error {
	return o.asks(ctx, "wakes "+o.Name(), untilBack, false, func() error { return o.broker.Wake(o.w.ctx) })
}

// mark is up to where the fleet's own store is to be emptied, by the record, 0 for nowhere yet.
func (w *world) mark() uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.at.Emptying == nil {
		return 0
	}
	return w.at.Emptying.Through
}

// asks has it come about at a turn of its own, however late, some of them until then, or this one for certain, and whatever has become of whoever asked
// for it, who waits a while for the answer.
func (o own) asks(ctx context.Context, what string, until int, late bool, it func() error) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	w := o.w
	sent, over := context.WithCancel(context.WithoutCancel(ctx)) // Nobody takes it back, but for the end of the world.
	//nolint:contextcheck // the world's, which ends what is still on its way, whoever asked for it
	context.AfterFunc(w.ctx, over)
	sent, done := w.as(sent, "a request of "+whoActs(ctx)), make(chan error, 1)
	w.mu.Lock()
	after := 0
	switch drawn := w.draw(what+" late", 4); {
	case w.calm:
	case late, drawn == 1:
		after = until
	case drawn == 0:
		after = untilBack
	case drawn == 2:
		after = 1 << w.draw(what+" by", heldUpFor+1)
	}
	w.under++
	w.mu.Unlock()
	w.doing.Go(func() {
		defer over()
		err := w.passes(sent, after, new(int), "", what)
		if err == nil {
			err = it()
		}
		done <- err
		w.mu.Lock()
		w.under--
		w.mu.Unlock()
	})
	waits, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	select {
	case err := <-done:
		return errors.Join(err, w.turn(ctx, "hears that it %s", what))
	case <-waits.Done():
		return context.Cause(waits)
	}
}

// takes is that all goes that the fleet's own store got up to through, before it does. That has to be a mark which the record had, and nothing may be among
// it that the company names and none of the stores has that the files are in.
func (w *world) takes(through uint64) {
	w.mu.Lock()
	at, files, marks := w.at, maps.Clone(w.files), slices.Clone(w.marks)
	w.mu.Unlock()
	if !slices.Contains(marks, through) {
		w.never("%s is emptied up to %d, and the record only ever said %v", w.own.Name(), through, marks)
	}
	goes := w.own.upTo(through)
	for _, number := range slices.Sorted(maps.Keys(files)) {
		name := files[number].Key.Name()
		held := slices.ContainsFunc(at.Named(), func(b coord.ObjectBackend) bool {
			store, _ := nameOf(b)
			_, err := w.stores[store].Stat(w.ctx, name)
			return store != w.own.Name() && err == nil
		})
		if goes[name] && !held {
			w.never("file %d is taken away with all that %s got up to %d, and the files are in %s without it", number, w.own.Name(), through, saidOf(at))
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(goes) > 0 {
		w.emptied = true
		w.sum.emptied++
	}
	if !marked(at) {
		w.sum.overdue++
	}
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
	if name, known := named.Load(string(b.Settings)); known {
		return name.(string), nil
	}
	var is settings
	err := json.Unmarshal(b.Settings, &is)
	if err == nil {
		named.Store(string(b.Settings), is.Store)
	}
	return is.Store, err
}

// named is what [nameOf] answered: each turn of a world asks it several times.
var named sync.Map

// saidOf is a record in short, "b, a > c (closed)" for new files in b, others in a, and c to be opened, and "b, a!" where a was given up. "b ~" is one
// that says that the store which the fleet keeps itself is to be emptied, and "b ~7" up to where.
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
	if b.Emptying != nil {
		if said += " ~"; b.Emptying.Through > 0 {
			said += strconv.FormatUint(b.Emptying.Through, 10)
		}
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
func (w *world) begins(name string) { w.replaces(name, w.drawn.IntN(2) == 0, w.drawn.IntN(w.cutOff)) }

// replaces is [world.begins] where the one that was called so is cut off for so many turns, or else stops.
//
//fixedwait:bubble
func (w *world) replaces(name string, lost bool, turns int) {
	ctx, stop := context.WithCancel(w.as(w.ctx, name))
	n := &node{name: name, way: link{w, new(int)}, ctx: ctx, stop: stop}
	w.mu.Lock()
	if was := w.nodes[name]; was != nil && lost {
		*was.way.cut, was.still = w.turns+turns, w.drawn.IntN(stands)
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
			is := bucket{w.stores[of], w, of, 30, n}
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
			case <-time.After(time.Minute + apart):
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
	for _, name := range worldNodes {
		all = append(all, w.nodes[name])
	}
	return slices.DeleteFunc(append(all, w.unseen...), func(n *node) bool { return n == nil || n.store == nil || n.ctx.Err() != nil })
}

// unheard is a node that works, seen by the others or not, and still puts new files into the fleet's own store, although they don't go there any more,
// nil for none.
func (w *world) unheard(seen bool) *node {
	w.mu.Lock()
	in, _ := nameOf(w.at.In)
	none := in == w.own.Name() || !seen && len(w.unseen) == 0
	w.mu.Unlock()
	if none {
		return nil
	}
	return w.oneOf(slices.DeleteFunc(w.works(), func(n *node) bool { return w.sees(n) != seen || n.at.Kept().In.Name != w.own.Name() }))
}

// tooOld reports whether that key was minted too long ago for a row to be the first that names it.
func tooOld(k objstore.Key) bool {
	return k.Minted().Before(time.Now().Add(-ends / 2)) //fixedwait:stated the world's own clock, which goes on between two turns alone
}

// named has the company name o as the file with that number, unless its key is too old.
func (w *world) named(number int, o objstore.Object) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if tooOld(o.Key) {
		w.sum.late++
		return
	}
	w.files[number] = o
	w.sum.named++
}

func body(number int) string { return fmt.Sprintf("file %d", number) }

// uploads has n take the file with that number, or directly a browser that n gave an address, and answers who does.
func (w *world) uploads(n *node, number int, direct bool) (who string) {
	browser := w.as(w.ctx, "browser") // It goes on when the node has stopped.
	return w.does(n, "upload", func(ctx context.Context) {
		w.mu.Lock()
		w.putting[number] = upload{}
		w.mu.Unlock()
		defer func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			delete(w.putting, number)
		}()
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
				err = bucket{w.stores[signed.URL], w, signed.URL, 100, nil}.Put(browser, o.Key.Name(), strings.NewReader(body(number)), objstore.PutMeta{})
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
	m, err := move.NewMover(move.Config{Records: n.way, Rows: w, Name: nameOf, Kept: n.at.KeptBy, Nodes: w.runs, Now: time.Now,
		Own: own{w.own, w, n}, Stays: stays, Ends: ends, Clock: func() fleettime.Clock { return fleettime.New(time.Now, nil) },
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
			wish, news := entry(w.wish), w.news
			w.mu.Unlock()
			at, err := m.Look(ctx, &wish)
			if at.Report != nil && at.Report.Lost.Count > 0 {
				w.never("whoever moves the files calls %+v lost", at.Report.Lost.First)
			}
			if at.Looked != nil && at.Looked.Report.Lost.Count > 0 {
				w.never("whoever looks again at what they left calls %+v lost", at.Looked.Report.Lost.First)
			}
			w.mu.Lock()
			w.waits = fmt.Sprintf("%q, %v, and %s for %+v", at.Waits, err, w.own.Name(), at.Emptying)
			if at.Report != nil && at.Report.Open != nil && !at.Ended.Equal(open) {
				open = at.Ended
				w.sum.open++
			}
			w.mu.Unlock()
			again := time.Minute
			if of := at.Own; at.Write != nil || err != nil || of.Write != nil || of.Through > 0 || of.Rest || of.Wake {
				again = time.Second
			}
			busy := 0
			if again == time.Second || at.Report != nil && at.Ended.IsZero() || at.Own.Look {
				busy = 1
			}
			w.mu.Lock()
			w.busy += busy
			w.mu.Unlock()
			select {
			case <-over:
			case <-news:
			case <-time.After(again + 2*apart):
			case <-ctx.Done():
			}
			w.mu.Lock()
			w.busy -= busy
			w.mu.Unlock()
			select { // Which of two is seen first is left to chance.
			case <-over:
			default:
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

// lives has all of it go on for a while, and then the files get where they are wished with nothing new beginning, and the fleet's own store is left with
// room for them only if that is where.
//
//fixedwait:bubble
func (w *world) lives() {
	for _, name := range worldNodes {
		w.begins(name)
	}
	if w.seed%2 == 1 {
		// THE FILES HAVE BEEN ELSEWHERE BEFORE in every one of these, and what who emptied the fleet's own store then asked for is on its way still.
		w.goes(func() { _ = own{w.own, w, nil}.rest(w.as(w.ctx, "who looked before"), true) })
	}
	stop, put := func() {}, 0
	for w.turns < worldTurns {
		if !w.goesOn() || w.drawn.IntN(30) == 0 {
			w.elapses([]time.Duration{100 * time.Millisecond, time.Second, 20 * time.Second}[w.drawn.IntN(3)])
		}
		// WHOEVER HASN'T HEARD THAT THE FILES LEFT is what the emptying has to be safe from. Chance would hardly ever have a node be cut off right then,
		// and it have an upload under way as somebody looks whether the store may be emptied.
		if w.left && w.drawn.IntN(2) == 0 {
			if late := w.unheard(true); late != nil {
				w.replaces(late.name, true, 500+w.drawn.IntN(1500))
			}
		}
		w.left = false
		d := w.leaps()
		if d > 0 {
			w.elapses(d)
		}
		// SO DOES WHAT COMES RIGHT AFTER THE MARK, and nobody takes it away for that.
		if late := w.unheard(false); late != nil && (w.fresh || d > 0 && w.drawn.IntN(4) > 0) {
			put++
			w.hurries = w.uploads(late, put, false)
		}
		w.fresh = false
		if w.turns == 100 { // The first files are there by then.
			w.mu.Lock()
			w.wants("b")
			w.mu.Unlock()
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
		if in(w.puts) || w.turns < 100 && in(20) {
			put++
			w.uploads(n, put, in(3))
		}
		if late := w.unheard(false); late != nil && in(w.untilNext()) {
			put++
			w.uploads(late, put, in(3))
		}
		if number, o := w.aFile(); number > 0 && in(w.looks) {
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
		if there := w.is == w.wish; in(w.wishes) || there && in(w.leaves) {
			elsewhere := worldStores[w.drawn.IntN(len(worldStores))]
			if there && elsewhere == w.wish {
				elsewhere = w.own.Name()
			}
			w.wants(elsewhere)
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
			w.elapses(max(5*time.Second, w.leaps()))
		}
		is, _, err := w.record.ObjectBackends(w.ctx)
		own, unread := w.own.State(w.ctx, false)
		err = cmp.Or(err, unread)
		w.mu.Lock()
		movers, over := w.movers, w.under == 0 && saidOf(is) == w.wish && own.Rests == (w.wish != w.own.Name())
		wish, waits := w.wish, w.waits
		w.mu.Unlock()
		switch {
		case err != nil:
			w.never("read how it stands: %v", err)
			return
		case over:
			return
		case w.turns > worldTurns+calmTurns, time.Since(began) > calmTime:
			w.never("the files are in %s after %s of calm, with %+v, and don't get to %s: %s", saidOf(is), time.Since(began), own, wish, waits)
			return
		case movers == 0:
			w.moves()
		}
	}
}

// untilNext is after how many turns, more or less, somebody who hasn't heard puts another file there: as many as anybody does until the store is to be
// emptied, and few between the moment that says up to where and the request for it.
func (w *world) untilNext() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case w.at.Emptying == nil:
		return w.puts
	case !marked(w.at):
		return 200
	}
	return 5
}

// leaps is how much time is to go by now, where the files have waited for a while: until the fleet's own store may be emptied, or an upload into it that
// was cut off counts as one that never ended, or somebody tries again. What is under way when it does fails, so nobody may be busy with them.
func (w *world) leaps() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.turns < w.leap || w.busy > 0 {
		return 0
	}
	w.leap = w.turns + 100
	switch {
	case w.at.Emptying != nil && !marked(w.at):
		return []time.Duration{stays, ends, move.LookAgain}[w.drawn.IntN(3)] + 10*time.Second
	case len(w.at.Also) > 0 || w.at.Next != nil:
		return move.Again + 10*time.Second
	}
	return 0
}

// ends is that each file is where it is to be, whichever node is asked for it.
//
//fixedwait:bubble
func (w *world) ends() {
	w.mu.Lock()
	files := maps.Clone(w.files)
	w.mu.Unlock()
	ctx, stop := context.WithTimeout(w.ctx, time.Minute)
	defer stop()
	for _, number := range slices.Sorted(maps.Keys(files)) {
		var held []byte
		r, err := w.stores[w.wish].Get(ctx, files[number].Key.Name(), 0, -1)
		if err == nil {
			held, err = io.ReadAll(r)
			err = errors.Join(err, r.Close())
		}
		if err != nil || string(held) != body(number) {
			w.never("%s gives %q for file %d: %v", w.wish, held, number, err)
		}
		for _, n := range w.works() {
			w.reads(n, number, files[number])
		}
	}
	for under := 1; under > 0; {
		if !w.goesOn() {
			w.elapses(time.Second)
		}
		w.mu.Lock()
		under = w.under
		w.mu.Unlock()
	}
}

// NOTHING THAT THE COMPANY NAMES IS EVER LOST OR SAID TO BE, while its files go from store to store under its hands: whatever a node has heard by
// then, however long a call takes, whether it is answered or not, whoever moves them and how often that is somebody else, a node that starts anew,
// somebody who changes their mind on the way, and one who gives up a store that works; and while the store that the fleet keeps itself is emptied behind
// them, by requests that arrive whenever they do. And they get where they are wished once that stands still.
//
// Mutations: ask where an object is looked for before it is stored; go by what the node heard of that; say that an object is nowhere without asking;
// drop the others without a pass that began once they were closed, without closing them, or without asking the rows what is lacking; call a file
// lost that the store they go to didn't answer for, or that one which was given up didn't answer for once. Empty the store without a mark, through all that
// it holds by then, or while an upload is under way there or a row may still come; take the mark off, or go by a wish to go there, before all up to it is
// gone; leave the store without room.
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
				all.emptied, all.overdue, all.back = all.emptied+w.sum.emptied, all.overdue+w.sum.overdue, all.back+w.sum.back
				all.crossed += w.sum.crossed
			})
		}
	})
	t.Logf("in %d worlds %d files were named, %d were put too late, %d were asked for by the rows alone, and %d moves were made; "+
		"%d stores were given up, and %d passes went without an answer of one; the fleet's own store was emptied %d times, %d requests for that came "+
		"when no mark stood any more, %d to keep no room came under a later one, and files went there again %d times",
		ran, all.named, all.late, all.asked, all.moved, all.givenUp, all.open, all.emptied, all.overdue, all.crossed, all.back)
	if ran == worlds && (all.named < 10*worlds || all.late < worlds/4 || all.asked < worlds || all.moved < worlds || all.givenUp < worlds/2 || all.open < worlds/2 ||
		all.emptied < worlds/2 || all.overdue < worlds/2 || all.crossed < worlds/20 || all.back < worlds/4) {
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
		if len(once) < worldTurns/4 {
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
	w := &world{t: t, seed: seed, drawn: rand.New(rand.NewPCG(seed, 0)), record: coordmemory.NewFleet(), stores: map[string]objstore.Backend{}, own: newBroker(),
		times: map[string]int{}, started: map[string]int{}, wish: "a", news: make(chan struct{}), numbers: map[string]int{}, files: map[int]objstore.Object{},
		behind: map[int]objstore.Object{}, putting: map[int]upload{}, nodes: map[string]*node{}, said: map[string]whereabouts.State{}, out: map[string]time.Time{}}
	for _, name := range worldStores {
		w.stores[name] = memobj.New()
	}
	w.stores[w.own.Name()] = w.own
	one, is := func(of []int) int { return of[w.drawn.IntN(len(of))] }, likes[seed%2]
	w.heldUp, w.fails, w.puts, w.looks = one(is.heldUp), one(is.fails), one(is.puts), one(is.reads)
	w.wishes, w.leaves, w.starts, w.cutOff, w.unlisted = one(is.wishes), one(is.leaves), one(is.starts), one(is.cutOff), one(is.unlisted)
	w.gives, w.ranks, w.turnsBack = one(is.gives), one(is.ranks), one(is.turns)
	record, ok, err := w.record.SetObjectBackends(t.Context(), coord.ObjectBackends{In: entry("a")})
	if err != nil || !ok {
		t.Fatalf("SetObjectBackends = %v, %v", ok, err)
	}
	w.at = record
	return w
}
