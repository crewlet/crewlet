package move_test

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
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

// broker is the store that the fleet keeps itself, which is a: a log, in which an object is its bytes and after them the entry that names it, each of
// them counted. What is taken out of it is all up to one of them. So an entry whose bytes went is listed like any other, and gives none.
type broker struct {
	mu      sync.Mutex
	last    uint64
	sent    map[uint64]sent
	entries map[string]logged
	rests   bool                    // it has room for one small object
	wakes   bool                    // one of its servers still has no more than that
	each    int                     // how often each of them was asked for
	did     []string                // what it was asked to do
	says    func(what string) error // what comes of a call beside, nil for nothing
}

type sent struct {
	name  string
	data  []byte
	began time.Time
}

type logged struct {
	objstore.Info
	at, sent uint64
	struck   bool // somebody deleted it with a tool of their own, which leaves an entry of no bytes behind
}

func newBroker() *broker {
	return &broker{sent: map[uint64]sent{}, entries: map[string]logged{}}
}

// call is one that somebody made.
func (b *broker) call(ctx context.Context, what string) error {
	if ctx.Err() != nil || b.says == nil {
		return ctx.Err()
	}
	return b.says(what)
}

// takesIn stores the bytes of an upload, and answers their place.
func (b *broker) takesIn(name string, data []byte) (uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.rests && len(b.sent)+len(b.entries) > 1 {
		return 0, objstore.ErrFull
	}
	b.last++
	b.sent[b.last] = sent{name, data, time.Now()}
	return b.last, nil
}

// names has the entry follow that names them, whether or not they are still there.
func (b *broker) names(name string, data []byte, at uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.sent, b.entries[name].sent)
	b.last++
	b.entries[name] = logged{objstore.Info{Name: name, Size: int64(len(data)), Written: time.Now(), Digest: objstore.HashOf(data)}, b.last, at, false}
}

// strikes has somebody delete it with a tool of their own.
func (b *broker) strikes(name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.sent, b.entries[name].sent)
	b.last++
	b.entries[name] = logged{objstore.Info{Name: name, Written: time.Now()}, b.last, b.last, true}
}

// takesBack has the bytes go that came at that place.
func (b *broker) takesBack(at uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.sent, at)
}

// unnames has the entry go, and answers where the bytes are that it named.
func (b *broker) unnames(name string) (at uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	at = b.entries[name].sent
	delete(b.entries, name)
	return at
}

// upTo is each object of which something would go with all that it got up to there.
func (b *broker) upTo(through uint64) map[string]bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	goes := map[string]bool{}
	for name, one := range b.entries {
		if min(one.at, one.sent) <= through {
			goes[name] = true
		}
	}
	return goes
}

func (b *broker) Put(ctx context.Context, name string, r io.Reader, _ objstore.PutMeta) error {
	data, err := io.ReadAll(r)
	if err = cmp.Or(err, b.call(ctx, "put")); err != nil {
		return err
	}
	at, err := b.takesIn(name, data)
	if err == nil {
		b.names(name, data, at)
	}
	return err
}

func (b *broker) Get(ctx context.Context, name string, off, n int64) (io.ReadCloser, error) {
	if err := cmp.Or(objstore.CheckRead(ctx, off, n), b.call(ctx, "get")); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	is, found := b.entries[name]
	if !found || is.struck {
		return nil, objstore.ErrNotFound
	}
	data := b.sent[is.sent].data
	data = data[min(off, int64(len(data))):]
	if n >= 0 {
		data = data[:min(n, int64(len(data)))]
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (b *broker) Stat(ctx context.Context, name string) (objstore.Info, error) {
	if err := b.call(ctx, "stat"); err != nil {
		return objstore.Info{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	is, found := b.entries[name]
	if !found || is.struck {
		return objstore.Info{}, objstore.ErrNotFound
	}
	return is.Info, nil
}

func (b *broker) Delete(ctx context.Context, name string) error {
	if err := b.call(ctx, "delete"); err != nil {
		return err
	}
	b.takesBack(b.unnames(name))
	return nil
}

func (b *broker) List(ctx context.Context, visit func(objstore.Info) error) error {
	if err := b.call(ctx, "list"); err != nil {
		return err
	}
	b.mu.Lock()
	all := slices.SortedFunc(maps.Values(b.entries), func(a, b logged) int { return cmp.Compare(a.at, b.at) })
	b.mu.Unlock()
	for _, one := range all {
		if err := visit(one.Info); err != nil {
			return err
		}
	}
	return nil
}

func (b *broker) Pending(ctx context.Context, visit func(objstore.Pending) error) error {
	if err := b.call(ctx, "pending"); err != nil {
		return err
	}
	b.mu.Lock()
	all := maps.Clone(b.sent)
	for _, one := range b.entries {
		delete(all, one.sent)
	}
	b.mu.Unlock()
	for _, at := range slices.Sorted(maps.Keys(all)) {
		one := objstore.Pending{Name: all[at].name, ID: strconv.FormatUint(at, 10), Started: all[at].began}
		one.Name, one.Unreadable = strings.CutPrefix(one.Name, "newer:")
		if one.Unreadable {
			one.Name = ""
		}
		if err := visit(one); err != nil {
			return err
		}
	}
	return nil
}

func (b *broker) Abandon(ctx context.Context, p objstore.Pending) error {
	if err := b.call(ctx, "abandon"); err != nil {
		return err
	}
	at, err := strconv.ParseUint(p.ID, 10, 64)
	b.takesBack(at)
	return err
}

func (b *broker) Clock(ctx context.Context) (time.Time, error) {
	return time.Now(), b.call(ctx, "clock")
}

func (*broker) Name() string { return "a" }

func (b *broker) State(ctx context.Context, used bool) (move.OwnState, error) {
	if err := b.call(ctx, "state"); err != nil {
		return move.OwnState{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if used {
		b.each++
	}
	is := move.OwnState{Kept: true, Rests: b.rests, Wakes: used && b.wakes, First: b.last + 1, Last: b.last}
	for at, one := range b.sent {
		is.First, is.Bytes = min(is.First, at), is.Bytes+int64(len(one.data))
	}
	for _, one := range b.entries {
		is.First = min(is.First, one.at)
	}
	return is, nil
}

func (b *broker) Open(ctx context.Context) (objstore.Backend, error) { return b, b.call(ctx, "open") }

// does is something that it is asked to do.
func (b *broker) does(ctx context.Context, what string, it func()) error {
	if err := b.call(ctx, what); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.did = append(b.did, what)
	it()
	return nil
}

func (b *broker) Empty(ctx context.Context, through uint64) error {
	return b.does(ctx, fmt.Sprintf("empty through %d", through), func() {
		maps.DeleteFunc(b.sent, func(at uint64, _ sent) bool { return at <= through })
		maps.DeleteFunc(b.entries, func(_ string, one logged) bool { return one.at <= through })
	})
}

func (b *broker) Rest(ctx context.Context) error {
	return b.does(ctx, "rest", func() { b.rests = true })
}

func (b *broker) Wake(ctx context.Context) error {
	return b.does(ctx, "wake", func() { b.rests = false })
}

// looking is what the store waits for that is to be emptied, while somebody looks at it once more.
const looking = "each file is being looked for once more where it is now"

// WHAT COMES NEXT OF THE STORE THAT THE FLEET KEEPS ITSELF, which is a: what the files left there stays for a day, and then for as long as a node that runs
// can't use the store that they are in, is looked at once more, and goes up to a place that the record marks before. The mark stands until nothing up to
// there is left, and until then nobody names the store. Then it rests, until files are to go there again: while they only leave it it needs no room. Whatever
// keeps it once the day is over is said, and that somebody looks at it once more is over by itself.
//
// Mutations: each of the cases says which.
func TestWhatComesNextOfTheStoreThatTheFilesLeft(t *testing.T) {
	t.Parallel()
	holds, empty := move.OwnState{Kept: true, First: 3, Last: 9}, move.OwnState{Kept: true, First: 10, Last: 9}
	rests, since := move.OwnState{Kept: true, Rests: true, First: 10, Last: 9}, move.OwnState{Kept: true, First: 8, Last: 9}
	wakes := move.OwnState{Kept: true, Wakes: true, First: 3, Last: 9} // but for a copy of it
	late := move.OwnState{Kept: true, Rests: true, First: 3, Last: 9}  // what it was told to do arrived once it held files again
	looked := func(version, through uint64, waits string, ago time.Duration) *move.Looked {
		return &move.Looked{Version: version, Through: through, Waits: waits, Ended: noon.Add(-ago)}
	}
	const under, cant, moving = "1 upload into it hasn't ended yet", "node-b can't use b: access denied", "the files aren't all where they are to be yet"
	for name, tc := range map[string]struct {
		is      string
		wanted  bool // they are to be there
		own     move.OwnState
		early   time.Duration // for how long what is there stays yet, by a record that says until when
		hinders string        // what keeps a node from the store that they are in
		looked  *move.Looked
		writes  string
		step    move.OwnStep // but for what it writes
	}{
		// They are there, or on their way.
		"they are there":                  {is: "a", own: holds},
		"they are on their way out":       {is: "b, a (closed)", own: empty},
		"they are, and it has no room":    {is: "b, a (closed)", own: late},
		"they are, and a copy has none":   {is: "b, a (closed)", own: wakes},
		"they were, and are to come back": {is: "b, a (closed)", wanted: true, own: late, step: move.OwnStep{Wake: true}},
		"they are to go there":            {is: "b > a", own: empty},
		"it has no room for them":         {is: "a", own: rests, step: move.OwnStep{Wake: true}},
		"it has none for them yet":        {is: "b > a", wanted: true, own: rests, step: move.OwnStep{Wake: true}},
		"a copy of it has none":           {is: "a", own: wakes, step: move.OwnStep{Wake: true}},
		"a copy has none for them yet":    {is: "b > a", wanted: true, own: wakes, step: move.OwnStep{Wake: true}},
		"there is none yet":               {is: "b > a", wanted: true},
		"they are to, once there is room": {is: "d, c, b", wanted: true, own: holds},
		"nothing is there, and they are":  {is: "b", wanted: true, own: empty},

		// They have left it.
		"there never was one":            {is: "b"},
		"it rests":                       {is: "b", own: rests},
		"nothing is there":               {is: "b", own: empty, step: move.OwnStep{Rest: true}},
		"nothing is, and they go on":     {is: "c, b", own: empty, step: move.OwnStep{Rest: true}},
		"it holds what they left":        {is: "b", own: holds, writes: "b ~"},
		"whatever a copy has room for":   {is: "b", own: wakes, writes: "b ~"},
		"whether it rests or not":        {is: "b", own: late, writes: "b ~"},
		"while they go on":               {is: "c, b", own: holds},
		"while they are to go on":        {is: "b > c", own: holds},
		"before the day is over":         {is: "b ~", own: holds, early: 1},
		"before that whoever needs it":   {is: "b ~", own: holds, early: 1, hinders: cant},
		"before that, and they go on":    {is: "b > c ~", own: holds, early: 1},
		"once it is":                     {is: "b ~", own: holds, step: move.OwnStep{Look: true, Waits: looking, GoesBy: true}},
		"once it is, and they go on":     {is: "b > c ~", own: holds, step: move.OwnStep{Waits: moving}},
		"once it is, and are copied":     {is: "c, b (closed) ~", own: holds, step: move.OwnStep{Waits: moving}},
		"once it is, and they are to":    {is: "b ~", wanted: true, own: holds},
		"once it is, and a node can't":   {is: "b ~", own: holds, hinders: cant, step: move.OwnStep{Waits: cant}},
		"and there is none any more":     {is: "b ~", writes: "b"},
		"nor for a node that can't":      {is: "b ~", hinders: cant, writes: "b"},
		"looked at before another write": {is: "b ~", own: holds, looked: looked(6, 9, "", 0), step: move.OwnStep{Look: true, Waits: looking, GoesBy: true}},
		"and what kept it then is over":  {is: "b ~", own: holds, looked: looked(6, 0, under, 0), step: move.OwnStep{Look: true, Waits: looking, GoesBy: true}},
		"looked at, and more came since": {is: "b ~", own: holds, looked: looked(7, 8, "", 0), writes: "b ~8"},
		"looked at not long ago":         {is: "b ~", own: holds, looked: looked(7, 9, "", move.LookAgain-1), writes: "b ~9"},
		"looked at too long ago":         {is: "b ~", own: holds, looked: looked(7, 9, "", move.LookAgain), step: move.OwnStep{Look: true, Waits: looking, GoesBy: true}},
		"looked at while they go on":     {is: "b > c ~", own: holds, looked: looked(7, 9, "", 0), step: move.OwnStep{Waits: moving}},
		"looked at, and a node can't":    {is: "b ~", own: holds, hinders: cant, looked: looked(7, 9, "", 0), step: move.OwnStep{Waits: cant}},
		"looked at while one still puts": {is: "b ~", own: holds, looked: looked(7, 0, under, move.LookAgain-1), step: move.OwnStep{Waits: under}},
		"and it is looked at again":      {is: "b ~", own: holds, looked: looked(7, 0, under, move.LookAgain), step: move.OwnStep{Look: true, Waits: under}},

		// It is emptied.
		"up to the mark":                   {is: "b ~7", own: holds, step: move.OwnStep{Through: 7}},
		"to there, though a node can't":    {is: "b ~7", own: holds, hinders: cant, step: move.OwnStep{Through: 7}},
		"while they go on elsewhere":       {is: "c, b ~7", own: holds, step: move.OwnStep{Through: 7}},
		"while they are to come back":      {is: "b ~7", wanted: true, own: holds, step: move.OwnStep{Through: 7}},
		"to the last that is marked":       {is: "b ~3", own: holds, step: move.OwnStep{Through: 3}},
		"though it rests already":          {is: "b ~9", own: late, step: move.OwnStep{Through: 9}},
		"though it does, and they are to":  {is: "b ~9", wanted: true, own: late, step: move.OwnStep{Through: 9}},
		"it is empty":                      {is: "b ~9", own: empty, writes: "b"},
		"it is, and they go on":            {is: "c, b ~9", own: empty, step: move.OwnStep{Rest: true}},
		"it is, and rests":                 {is: "b ~9", own: rests, writes: "b"},
		"it rests, and they go on":         {is: "c, b ~9", own: rests},
		"it was deleted meanwhile":         {is: "b ~9", writes: "b"},
		"something came since":             {is: "b ~7", own: since, writes: "b"},
		"something did, and they go on":    {is: "c, b ~7", own: since, step: move.OwnStep{Waits: moving}},
		"it is, and they are to come back": {is: "b ~9", wanted: true, own: empty, writes: "b"},
		"something came, and they are to":  {is: "b ~7", wanted: true, own: since, writes: "b"},
		"it rests, and they are to":        {is: "b ~9", wanted: true, own: rests, writes: "b"},
		"they are to, past others":         {is: "d, c, b ~7", wanted: true, own: since, writes: "d, c, b"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := func(at time.Time) fleettime.Clock { return fleettime.New(func() time.Time { return at }, nil) }
			read := func() coord.ObjectBackends {
				r := recordOf(tc.is)
				if r.Emptying != nil {
					r.Emptying.From = clock(noon).DeadlineIn(tc.early)
				}
				return r
			}
			record := read()
			own := func(b coord.ObjectBackend) bool {
				name, _ := nameOf(b)
				return name == "a"
			}
			named := slices.ContainsFunc(record.Named(), own)
			goes := named && (tc.wanted || own(record.In))
			step := move.NextOwn(move.OwnLook{Record: record, Named: named, Goes: goes, Wished: tc.wanted, Is: tc.own, Hinders: tc.hinders,
				Looked: tc.looked, Stays: 24 * time.Hour, Clock: clock(noon), Now: noon})
			writes := ""
			if step.Write != nil {
				writes = saidOf(*step.Write)
				if step.Write.Version != record.Version {
					t.Errorf("it is written over version %d, want the one it was read at", step.Write.Version)
				}
				from := clock(noon).DeadlineIn(24 * time.Hour)
				if record.Emptying != nil {
					from = record.Emptying.From
				}
				if is := step.Write.Emptying; is != nil && !is.From.Equal(from) {
					t.Errorf("what is there stays until %s, want %s", is.From.Shown(), from.Shown())
				}
			}
			step.Write = nil
			if writes != tc.writes || step != tc.step {
				t.Errorf("what comes next is to write %q, and %+v\nwant %q, and %+v", writes, step, tc.writes, tc.step)
			}
			if !reflect.DeepEqual(record, read()) {
				t.Errorf("the look's own record says %q afterwards", saidOf(record))
			}
		})
	}
}

// claims is what the company's rows name.
type claims struct {
	files  map[objstore.Key]objstore.Reference
	unread bool // not every row can be read that may name one
}

func (c *claims) Named(_ context.Context, among []objstore.Key, _ bool) (map[objstore.Key]objstore.Reference, bool, error) {
	named := map[objstore.Key]objstore.Reference{}
	for _, key := range among {
		if ref, is := c.files[key]; is {
			named[key] = ref
		}
	}
	return named, !c.unread, nil
}

func (*claims) Expendable(context.Context, []objstore.Key) (map[objstore.Key]struct{}, error) {
	return nil, nil
}

func (c *claims) Lacking(ctx context.Context, in objstore.Backend, found func(objstore.Reference, bool) error) (string, error) {
	for _, key := range slices.SortedFunc(maps.Keys(c.files), func(a, b objstore.Key) int { return strings.Compare(a.Name(), b.Name()) }) {
		_, err := in.Stat(ctx, key.Name())
		if err == nil {
			continue
		}
		if err = found(c.files[key], !errors.Is(err, objstore.ErrNotFound)); err != nil {
			return "", err
		}
	}
	return "", nil
}

// left is a company whose files have left a, the store that the fleet keeps itself, for b, with somebody who empties it a day later. Its one node goes by
// the record as it stands, and has every store open, unless it says or has anything else.
type left struct {
	*testing.T
	fleet *coordmemory.Fleet
	own   *broker
	to    objstore.Backend
	rows  *claims
	says  func(*whereabouts.State)
	has   func(*objstore.Kept) (goes bool)
	ended uint64 // how many of its watches did
	*move.Mover
}

// unwritten is a record that nobody can write.
type unwritten struct{ move.Records }

func (unwritten) SetObjectBackends(context.Context, coord.ObjectBackends) (coord.ObjectBackends, bool, error) {
	return coord.ObjectBackends{}, false, errDenied
}

// unasked is a store that tells nobody whether it has an object.
type unasked struct{ objstore.Backend }

func (unasked) Stat(context.Context, string) (objstore.Info, error) {
	return objstore.Info{}, errDenied
}

func newLeft(t *testing.T, said string) *left {
	t.Helper()
	l := &left{T: t, fleet: coordmemory.NewFleet(), own: newBroker(), to: memobj.New(), rows: &claims{files: map[objstore.Key]objstore.Reference{}}}
	record := recordOf(said)
	record.Version = 0
	if _, ok, err := l.fleet.SetObjectBackends(t.Context(), record); err != nil || !ok {
		t.Fatalf("SetObjectBackends = %v, %v", ok, err)
	}
	l.with(func(*move.Config) {})
	return l
}

// with has somebody else look from now on, who is made like that.
func (l *left) with(change func(*move.Config)) {
	l.Helper()
	cfg := l.config()
	change(&cfg)
	mover, err := move.NewMover(cfg)
	if err != nil {
		l.Fatal(err)
	}
	l.Mover = mover
}

func (l *left) config() move.Config {
	return move.Config{Records: l.fleet, Rows: l.rows, Name: nameOf, Now: time.Now, Own: l.own, Stays: 24 * time.Hour, Ends: 24 * time.Hour,
		Clock: func() fleettime.Clock { return fleettime.New(time.Now, nil) },
		Kept: func(record coord.ObjectBackends) (kept objstore.Kept, since uint64, goes bool) {
			for i, b := range record.Named()[:1+len(record.Also)] {
				name, _ := nameOf(b)
				place := objstore.Place{Name: name, Backend: l.to}
				if name == "a" {
					place.Backend = l.own
				}
				if i == 0 {
					kept.In = place
				} else {
					kept.Also = append(kept.Also, place)
				}
			}
			goes = reflect.DeepEqual(record, l.record())
			if l.has != nil {
				goes = l.has(&kept)
			}
			return kept, record.Version + l.ended, goes // Another number with each of the two, since neither goes down here.
		},
		Nodes: func(_ context.Context, record coord.ObjectBackends) ([]move.Node, error) {
			is := &whereabouts.State{Version: record.Version}
			if l.says != nil {
				l.says(is)
			}
			return []move.Node{{Name: "node-a", Says: is}}, nil
		}}
}

func (l *left) record() coord.ObjectBackends {
	l.Helper()
	record, _, err := l.fleet.ObjectBackends(l.Context())
	if err != nil {
		l.Fatal(err)
	}
	return record
}

// file has each of in hold one under a key of its own, which the rows name where it is called something.
func (l *left) file(called, data string, in ...objstore.Backend) (name string) {
	l.Helper()
	key := objstore.KeyAt(time.Now())
	for _, b := range in {
		if err := b.Put(l.Context(), key.Name(), strings.NewReader(data), objstore.PutMeta{}); err != nil {
			l.Fatal(err)
		}
	}
	if called != "" {
		l.rows.files[key] = objstore.Reference{Object: objstore.Object{Key: key, Size: int64(len(data)), Hash: objstore.HashOf([]byte(data))}, NamedBy: called}
	}
	return key.Name()
}

// asks has it come about when somebody asks for the nth time from now how the store is that the fleet keeps itself, as each look does once, and a second
// look before it begins to look and once it has.
func (l *left) asks(nth int, it func() error) {
	l.own.says = func(what string) error {
		if what != "state" {
			return nil
		}
		if nth--; nth == 0 {
			return it()
		}
		return nil
	}
}

// looks has somebody look who wants the files in wish, waits for what goes on then, and has the record say want afterwards.
func (l *left) looks(wish, want string) move.Progress {
	l.Helper()
	at, err := l.Look(l.Context(), new(entry(wish)))
	if err != nil {
		l.Fatal(err)
	}
	synctest.Wait()
	if is := saidOf(l.record()); is != want {
		l.Fatalf("the record says %q after %+v, want %q", is, at, want)
	}
	return at
}

// in is what b lists.
func (l *left) in(b objstore.Backend) (names []string) {
	l.Helper()
	if err := b.List(l.Context(), func(i objstore.Info) error { names = append(names, i.Name); return nil }); err != nil {
		l.Fatal(err)
	}
	slices.Sort(names)
	return names
}

// WHAT A SECOND LOOK FOUND SAYS NOTHING ONCE THE BROKER'S STORE WENT BACK: a file that somebody has deleted since may be there again, and the collector has
// taken it away where the files are. Only the store that is to be emptied still has it, so another look brings it along first.
//
// Mutation: go by the last second look of that record.
func TestWhatASecondLookFoundIsForgottenWhereTheStoreWentBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := newLeft(t, "b")
		name := l.file("ENG/a.md", "one", l.own)
		named := l.rows.files
		l.rows.files = map[objstore.Key]objstore.Reference{}
		l.looks("b", "b ~")
		time.Sleep(24 * time.Hour)
		if at := l.looks("b", "b ~"); !at.Own.Look || len(l.in(l.to)) != 0 {
			t.Fatalf("the premise: %+v, and the other one holds %q", at.Own, l.in(l.to))
		}
		l.rows.files = named
		l.ended++
		if at := l.looks("b", "b ~"); !at.Own.Look || at.Looked != nil {
			t.Errorf("once the store went back: %+v, and somebody has found %+v", at.Own, at.Looked)
		}
		if at := l.looks("b", "b ~2"); at.Looked == nil || at.Looked.Report.Copied.Objects != 1 || !slices.Equal(l.in(l.to), []string{name}) {
			t.Errorf("the look that began since came to %+v, and the other one holds %q", at.Looked, l.in(l.to))
		}
	})
}

// WHAT THE FILES LEFT IN THE STORE THAT THE FLEET KEEPS ITSELF IS TAKEN AWAY A DAY LATER, and it keeps no room for them from then on. A file that the store
// lacks by then that they went to is brought along before, and one that nobody names any more isn't. Whoever asks hears how much is there and until when.
//
// Mutations: take it away at once; without looking at it once more; bring along all that is listed there; say nothing of it; leave the store as large as it
// was, or the word that it is emptied in the record.
func TestWhatTheFilesLeftBehindIsTakenAwayADayLater(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := newLeft(t, "b")
		both, only := l.file("ENG/a.md", "one", l.own, l.to), l.file("ENG/b.md", "two", l.own)
		l.file("", "three", l.own)
		from := time.Now().Add(24 * time.Hour)
		stays := func(at move.Progress, step move.OwnStep) {
			t.Helper()
			at.Own.Write = nil
			if is := at.Emptying; is == nil || is.Bytes != 11 || !is.From.Shown().Equal(from) || is.Waits != step.Waits || at.Own != step || at.Waits != "" {
				t.Errorf("a look says %+v of it with %+v and %q, want 11 bytes until %s and %+v", is, at.Own, at.Waits, from, step)
			}
			if held := l.in(l.own); len(held) != 3 {
				t.Errorf("it holds %q, want all three", held)
			}
		}
		stays(l.looks("b", "b ~"), move.OwnStep{})
		stays(l.looks("b", "b ~"), move.OwnStep{})
		time.Sleep(24*time.Hour - 1)
		stays(l.looks("b", "b ~"), move.OwnStep{})
		if held := l.in(l.to); !slices.Equal(held, []string{both}) {
			t.Errorf("before the day is over the other one holds %q", held)
		}
		time.Sleep(time.Nanosecond)
		at := l.looks("b", "b ~")
		if stays(at, move.OwnStep{Look: true, Waits: looking, GoesBy: true}); at.Looked != nil {
			t.Errorf("a look that has only begun is said to have found %+v", at.Looked)
		}
		at = l.looks("b", "b ~6")
		stays(at, move.OwnStep{})
		if is := at.Looked; is == nil || is.Report.Copied != (objstore.Amount{Objects: 1, Bytes: 3}) || is.Through != 6 || !is.Ended.Equal(time.Now()) {
			t.Errorf("the second look came to %+v, want one file of 3 bytes brought along", is)
		}
		if held, want := l.in(l.to), slices.Sorted(slices.Values([]string{both, only})); !slices.Equal(held, want) || at.Report != nil {
			t.Errorf("the other one holds %q, want %q, and nobody to call it a pass: %+v", held, want, at.Report)
		}
		if at = l.looks("b", "b ~6"); at.Own != (move.OwnStep{Through: 6}) || len(l.in(l.own)) != 0 {
			t.Errorf("once it is marked: %+v, and it holds %q", at.Own, l.in(l.own))
		}
		if at = l.looks("b", "b"); at.Emptying != nil || len(l.own.did) != 1 {
			t.Errorf("once nothing is there it is said to be on its way with %+v, and was asked to %q", at.Emptying, l.own.did)
		}
		if at = l.looks("b", "b"); at.Own != (move.OwnStep{Rest: true}) || at.Emptying != nil {
			t.Errorf("once nobody says that anything is left there: %+v, and it is said to be on its way with %+v", at.Own, at.Emptying)
		}
		if at = l.looks("b", "b"); at.Own != (move.OwnStep{}) || at.Emptying != nil || !slices.Equal(l.own.did, []string{"empty through 6", "rest"}) {
			t.Errorf("after all of it: %+v, %+v, and it was asked to %q", at.Own, at.Emptying, l.own.did)
		}
		if l.own.each != 0 {
			t.Errorf("each of its servers was asked for %d times what it has of a store that no file goes into", l.own.each)
		}
	})
}

// A NODE THAT CAN'T USE THE STORE THAT THE FILES WENT TO FINDS THEM WHERE THEY WERE for as long as it runs: nothing goes there before it can, and whoever
// asks hears which node that is. Once it is marked that nothing there is needed any more it goes, whatever becomes of a node by then.
//
// Mutations: empty it all the same; say nothing of that; wait for a node under a mark too.
func TestTheStoreStaysForANodeThatCantUseTheOther(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const cantUse = "node-a can't use b: access denied"
		l := newLeft(t, "b")
		name := l.file("ENG/a.md", "one", l.own, l.to)
		l.looks("b", "b ~")
		l.says = cant("b")
		if at := l.looks("b", "b ~"); at.Waits != cantUse || at.Emptying == nil || at.Emptying.Waits != "" {
			t.Errorf("before the day is over they wait for %q, and it for %+v; want %q, and nothing", at.Waits, at.Emptying, cantUse)
		}
		time.Sleep(24 * time.Hour)
		for range 2 {
			if at := l.looks("b", "b ~"); at.Own != (move.OwnStep{Waits: cantUse}) || at.Emptying == nil || at.Emptying.Waits != cantUse || at.Looked != nil {
				t.Errorf("once it is it does %+v, waits for %+v, and somebody has found %+v; want it to wait for %q", at.Own, at.Emptying, at.Looked, cantUse)
			}
		}
		l.says = nil
		l.looks("b", "b ~")
		l.looks("b", "b ~2")
		if held := l.in(l.own); !slices.Equal(held, []string{name}) {
			t.Errorf("as it is marked it holds %q, want %q", held, name)
		}
		l.says = cant("b")
		if at := l.looks("b", "b ~2"); at.Own != (move.OwnStep{Through: 2}) || len(l.in(l.own)) != 0 {
			t.Errorf("under the mark it does %+v, and holds %q; want it emptied", at.Own, l.in(l.own))
		}
	})
}

// NOTHING IS TAKEN AWAY WHILE SOMETHING THERE IS OR MAY BE NEEDED, and whoever asks hears what: an upload that is under way, of which a part would go; what
// isn't the company's; all that is left of a file. One that never ended goes with the rest, unless a row names what it was of and it is nowhere else. So does
// what is left of somebody else's that they deleted, or never put there whole, since nobody could take that out.
//
// Mutations: mark it all the same, for each of them; take every upload for one that is under way, or none, or only those of which nothing names anything
// yet; ask nobody what it was of, or take silence for an answer; go by where it stood after the look, or before it alone; go by a listing alone for what is
// somebody else's, or by its size.
func TestNothingIsTakenAwayThatMayBeNeeded(t *testing.T) {
	t.Parallel()
	const (
		pieces = `pieces there may be all that is left of "ENG/a.md": upload again what the company needs, and delete the rest`
		cant   = "what is there can't be looked at: "
	)
	begins := func(l *left, name string) {
		l.Helper()
		if _, err := l.own.takesIn(name, []byte("part")); err != nil {
			l.Fatal(err)
		}
	}
	const theirs = `somebody has to take out first what isn't the company's: "notes.txt"`
	fails := func(l *left, call string, why error) {
		l.own.says = func(what string) error {
			if what == call {
				return why
			}
			return nil
		}
	}
	puts := func(l *left, data string) {
		l.Helper()
		if err := l.own.Put(l.Context(), "notes.txt", strings.NewReader(data), objstore.PutMeta{}); err != nil {
			l.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		before func(l *left) // a day before
		then   func(l *left)
		waits  string // "" where it is marked
	}{
		"there is nothing else":      {},
		"an upload has just begun":   {then: func(l *left) { begins(l, objstore.KeyAt(time.Now()).Name()) }, waits: "1 upload into it hasn't ended yet"},
		"two that name nothing have": {then: func(l *left) { begins(l, ""); begins(l, "") }, waits: "2 uploads into it haven't ended yet"},
		"one has for a moment less than a day": {before: func(l *left) {
			l.looks("b", "b ~")
			time.Sleep(time.Nanosecond) //fixedwait:simulated the least time that there is, by the clock of the case's bubble
			begins(l, objstore.KeyAt(time.Now()).Name())
		}, waits: "1 upload into it hasn't ended yet"},
		"one never ended":                  {before: func(l *left) { begins(l, objstore.KeyAt(time.Now()).Name()) }},
		"one that names nothing never did": {before: func(l *left) { begins(l, "") }},
		"one of a file never did":          {before: func(l *left) { begins(l, l.file("ENG/a.md", "part")) }, waits: pieces},
		"one of a file that is held":       {before: func(l *left) { begins(l, l.file("ENG/a.md", "part", l.to)) }},
		"one of a file held otherwise": {before: func(l *left) {
			name := l.file("ENG/a.md", "part")
			if err := l.to.Put(l.Context(), name, strings.NewReader("part of it"), objstore.PutMeta{}); err != nil {
				l.Fatal(err)
			}
			begins(l, name)
		}, waits: pieces},
		"one of a file, and rows can't be read": {before: func(l *left) { begins(l, l.file("", "")); l.rows.unread = true },
			waits: cant + "read which files the pieces there are of: this node can't read every row that may name it"},
		"one of a file that nobody can ask for": {before: func(l *left) { begins(l, l.file("ENG/a.md", "part")) }, then: func(l *left) { l.to = unasked{l.to} },
			waits: cant + "ask for a file that there are pieces of where it went: access denied"},
		"one that a newer build began":       {before: func(l *left) { begins(l, "newer:x") }, waits: "only a newer build can read what 1 upload left there"},
		"somebody else's object":             {before: func(l *left) { puts(l, "x") }, waits: theirs},
		"somebody else's of no bytes":        {before: func(l *left) { puts(l, "") }, waits: theirs},
		"somebody else's that none can read": {before: func(l *left) { puts(l, "") }, then: func(l *left) { fails(l, "stat", objstore.ErrCorrupt) }, waits: theirs},
		"one of theirs that nobody can ask for": {before: func(l *left) { puts(l, "") }, then: func(l *left) { fails(l, "stat", errDenied) },
			waits: cant + `ask for "notes.txt" there: access denied`},
		"what somebody else deleted":         {before: func(l *left) { puts(l, "x"); l.own.strikes("notes.txt") }},
		"somebody else's upload never ended": {before: func(l *left) { begins(l, "notes.txt") }},
		"somebody else's has just begun":     {then: func(l *left) { begins(l, "notes.txt") }, waits: "1 upload into it hasn't ended yet"},
		"a file has been there for a moment less than a day": {before: func(l *left) {
			l.looks("b", "b ~")
			time.Sleep(time.Nanosecond) //fixedwait:simulated the least time that there is, by the clock of the case's bubble
			l.file("", "late", l.own)
		}, waits: "1 upload into it hasn't ended yet"},
		"something is put there at last": {then: func(l *left) {
			l.asks(3, func() error { l.file("", "late", l.own); return nil })
		}, waits: "something is still being put there"},
		"a file that is damaged there": {before: func(l *left) {
			name := l.file("ENG/a.md", "part", l.own)
			l.own.names(name, []byte("part"), 0)
		}, waits: `no object store gives "ENG/a.md" back whole: restore from a backup or upload again what the company needs, and delete the rest`},
		"a file that is nowhere":        {before: func(l *left) { l.file("ENG/a.md", "part") }},
		"it can't be opened":            {then: func(l *left) { fails(l, "open", errDenied) }, waits: cant + "access denied"},
		"it can't be listed":            {then: func(l *left) { fails(l, "list", errDenied) }, waits: cant + "list it: access denied"},
		"nor can the uploads into it":   {then: func(l *left) { fails(l, "pending", errDenied) }, waits: cant + "list the uploads into it: access denied"},
		"nobody can say how late it is": {then: func(l *left) { fails(l, "clock", errDenied) }, waits: cant + "access denied"},
		"nor what it got meanwhile": {then: func(l *left) {
			l.asks(3, func() error { return errDenied })
		}, waits: cant + "access denied"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				l := newLeft(t, "b")
				l.file("ENG/plan.md", "plan", l.own, l.to)
				if tc.before != nil {
					tc.before(l)
				}
				l.looks("b", "b ~")
				time.Sleep(l.record().Emptying.From.Until(fleettime.New(time.Now, nil)))
				if tc.then != nil {
					tc.then(l)
				}
				l.looks("b", "b ~")
				l.own.says = nil
				is, err := l.own.State(t.Context(), false)
				if err != nil {
					t.Fatal(err)
				}
				want, held := "b ~", l.in(l.own)
				if tc.waits == "" {
					want = fmt.Sprintf("b ~%d", is.Last)
				}
				if at := l.looks("b", want); at.Emptying == nil || at.Emptying.Waits != tc.waits || at.Waits != "" {
					t.Errorf("it is said to wait for %+v, and the files for %q\nwant %q, and nothing", at.Emptying, at.Waits, tc.waits)
				}
				if now := l.in(l.own); !slices.Equal(now, held) || l.own.did != nil {
					t.Errorf("it holds %q of %q, and was asked to %q", now, held, l.own.did)
				}
			})
		})
	}
}

// SOMEBODY WHO WANTS THE FILES BACK THERE HAS THEM GO BACK AT ONCE until it is marked up to where all goes, and finds what they left. From then on they wait
// until that is gone, since a request to take it away may be on its way still, and hear what keeps it.
//
// Mutations: name the store while a mark stands, or never again; take away what they left once somebody wants them back; let it rest before they come; say
// that it goes by where it doesn't.
func TestTheFilesGoBackToTheStoreThatTheyLeft(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		early := newLeft(t, "b")
		name := early.file("ENG/a.md", "one", early.own, early.to)
		early.looks("b", "b ~")
		if at := early.looks("a", "b > a"); at.Emptying != nil || at.Waits != "" {
			t.Errorf("before it is marked they go back with %+v, and %q", at.Emptying, at.Waits)
		}
		if held := early.in(early.own); !slices.Equal(held, []string{name}) || early.own.did != nil {
			t.Errorf("it holds %q of %q, and was asked to %q", held, name, early.own.did)
		}

		l := newLeft(t, "b ~2")
		l.file("", "old", l.own)
		l.own.says = func(what string) error {
			if strings.HasPrefix(what, "empty") {
				return errDenied
			}
			return nil
		}
		at := l.looks("a", "b ~2")
		if want := "what the files left behind in the broker's own bucket can't be taken away yet: access denied"; at.Waits != want || at.GoesBy {
			t.Errorf("while it can't be emptied they wait for %q, which goes by: %v; want %q", at.Waits, at.GoesBy, want)
		}
		if is := at.Emptying; is == nil || is.Bytes != 3 || is.Waits != "it can't be emptied yet: access denied" {
			t.Errorf("and it is said to be on its way with %+v", is)
		}
		l.own.says = nil
		at = l.looks("a", "b ~2")
		if want := "what the files left behind in the broker's own bucket is being taken away first"; at.Waits != want || !at.GoesBy || len(l.in(l.own)) != 0 {
			t.Errorf("once it can be they wait for %q, which goes by: %v, and it holds %q; want %q", at.Waits, at.GoesBy, l.in(l.own), want)
		}
		for _, want := range []string{"b", "b > a", "a, b"} {
			l.looks("a", want)
		}
		if want := []string{"empty through 2"}; !slices.Equal(l.own.did, want) {
			t.Errorf("it was asked to %q, want %q", l.own.did, want)
		}
	})
}

// A SECOND LOOK ENDS WITH THE RECORD THAT IT BEGAN AT, as a pass does: once somebody wants the files elsewhere, what it finds says nothing of the store that
// they go to then. No second one begins beside it, nobody calls it a pass, and of one that was ended nobody hears.
//
// Mutations: let it go on; keep what it found, or what one did that was ended; begin another at each look; say that a pass is under way.
func TestASecondLookEndsWithTheRecordItBeganAt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := newLeft(t, "b")
		to := &gate{Backend: memobj.New(), open: make(chan struct{})}
		l.to = to
		l.file("ENG/a.md", "one", l.own)
		l.looks("b", "b ~")
		time.Sleep(24 * time.Hour)
		for range 2 {
			if at := l.looks("b", "b ~"); !at.Own.Look || at.Looked != nil || at.Report != nil || to.waits.Load() != 1 {
				t.Fatalf("a look answers %+v and %+v, and that a pass did %+v, and %d files are being brought along; want one, and no pass", at.Own, at.Looked,
					at.Report, to.waits.Load())
			}
		}
		l.End()
		if at := l.looks("b", "b ~"); !at.Own.Look || at.Looked != nil || to.waits.Load() != 1 {
			t.Errorf("after one that was ended a look answers %+v and %+v, and %d files are being brought along; want another", at.Own, at.Looked, to.waits.Load())
		}
		l.looks("c", "b > c ~")
		if at := l.looks("b", "b ~"); at.Own != (move.OwnStep{Waits: "the files aren't all where they are to be yet"}) || at.Looked != nil || to.waits.Load() != 0 {
			t.Errorf("once they are wanted elsewhere: %+v and %+v, and %d files are being brought along", at.Own, at.Looked, to.waits.Load())
		}
		close(to.open)
		l.looks("b", "b ~")
		if at := l.looks("b", "b ~2"); at.Looked == nil || at.Looked.Report.Copied.Objects != 1 {
			t.Errorf("the next one came to %+v, want the file brought along", at.Looked)
		}
		if at := l.looks("b", "b ~2"); at.Looked != nil {
			t.Errorf("of the record that says so now somebody is said to have found %+v", at.Looked)
		}
	})
}

// NOR DOES A SECOND LOOK CALL A FILE LOST THAT WENT ELSEWHERE SINCE IT BEGAN, whoever asks for what it found: the rows that it goes by are as they are by then.
//
// Mutation: leave it unasked whether the record still stands.
func TestASecondLookCallsNoFileLostThatWentElsewhere(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		since string // what the record says by the time it asks the rows, "" for what it did
		lost  bool
	}{
		"while they are where they were":    {lost: true},
		"once somebody has them go further": {since: "c, b ~"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				l := newLeft(t, "b")
				l.file("", "old", l.own)
				l.looks("b", "b ~")
				time.Sleep(24 * time.Hour)
				goesOn := make(chan struct{})
				l.asks(2, func() error { <-goesOn; return nil })
				if at := l.looks("b", "b ~"); !at.Own.Look {
					t.Fatalf("the premise: %+v", at.Own)
				}
				l.says = func(*whereabouts.State) { // The next look has read the record, and the second one ends before that goes on.
					if tc.since != "" {
						record := recordOf(tc.since)
						record.Version = l.record().Version
						if _, ok, err := l.fleet.SetObjectBackends(t.Context(), record); err != nil || !ok {
							t.Fatalf("SetObjectBackends = %v, %v", ok, err)
						}
					}
					l.file("ENG/a.md", "one", memobj.New())
					close(goesOn)
					synctest.Wait()
				}
				at, err := l.Look(t.Context(), toB)
				if err != nil {
					t.Fatal(err)
				}
				if lost := at.Looked != nil && at.Looked.Report.Lost.Count > 0; lost != tc.lost {
					t.Errorf("it came to %+v, want one said to be lost: %v", at.Looked, tc.lost)
				}
			})
		})
	}
}

// WHAT IS WRONG WITH THE STORE THAT IS EMPTIED KEEPS NO FILE FROM GOING ELSEWHERE, and is said beside it. Where they are to be in it, or are, it is what
// they wait for, unless they wait for something else that nobody is about to change. What failed is said besides, also where nobody waits for it. Once
// nothing is there it is said to be emptied, whether it rests or not, and while they only leave it nobody minds that it has no room.
//
// Mutations: end the look with it; say nothing of it, or in the place of what else they wait for; leave the store without room once files go there again, or
// one of its servers, or wake it at each look; have them go there while one of its servers has none; say that something is left where nothing is; ask for
// room while they leave it, or for none once they are to come back.
func TestTheStoreThatTheFleetKeepsItselfIsInNobodysWay(t *testing.T) {
	t.Parallel()
	denies := func(call string) func(string) error {
		return func(what string) error {
			if what == call {
				return errDenied
			}
			return nil
		}
	}
	synctest.Test(t, func(t *testing.T) {
		l := newLeft(t, "b")
		l.file("", "old", l.own)
		l.with(func(c *move.Config) { c.Records = unwritten{l.fleet} })
		if at := l.looks("b", "b"); at.Own != (move.OwnStep{}) || at.Emptying == nil || at.Emptying.Waits != "it can't be emptied yet: access denied" ||
			at.Waits != "" || !errors.Is(at.OwnFails, errDenied) {
			t.Errorf("where nobody can write that it is to be emptied it does %+v (%v), is said to be on its way with %+v, and they wait for %q", at.Own,
				at.OwnFails, at.Emptying, at.Waits)
		}

		l = newLeft(t, "b ~")
		l.own.says = denies("state")
		for _, want := range []string{"b > c ~", "c, b ~"} {
			at := l.looks("c", want)
			if is := at.Emptying; is == nil || is.Waits != "it can't be emptied yet: ask how much is there: access denied" || at.Waits != "" ||
				!errors.Is(at.OwnFails, errDenied) {
				t.Errorf("on the way to %q it is said to be on its way with %+v (%v), and they wait for %q", want, is, at.OwnFails, at.Waits)
			}
		}

		l = newLeft(t, "b ~2")
		l.file("", "old", l.own)
		l.own.says = denies("rest")
		l.looks("b", "b ~2") // Which empties it.
		l.looks("b", "b")
		if at := l.looks("b", "b"); at.Own != (move.OwnStep{}) || !errors.Is(at.OwnFails, errDenied) || at.Emptying != nil || at.Waits != "" {
			t.Errorf("where it holds nothing and can't be made to rest it does %+v (%v), is said to be on its way with %+v, and they wait for %q", at.Own, at.OwnFails,
				at.Emptying, at.Waits)
		}
		l.own.says = nil
		if at := l.looks("b", "b"); at.Own != (move.OwnStep{Rest: true}) || at.OwnFails != nil {
			t.Errorf("once it can it does %+v, and %v failed", at.Own, at.OwnFails)
		}

		l = newLeft(t, "b ~2")
		l.file("", "old", l.own)
		l.own.says = denies("rest")
		l.looks("b", "b ~2")
		for _, want := range []string{"b > c ~2", "c, b ~2", "c, b (closed) ~2"} {
			l.looks("c", want)
		}
		if at := l.looks("c", "c, b (closed) ~2"); !errors.Is(at.OwnFails, errDenied) || at.Emptying != nil || at.Waits != "" {
			t.Errorf("where that is so and they go on elsewhere %v fails, it is said to be on its way with %+v, and they wait for %q", at.OwnFails, at.Emptying, at.Waits)
		}

		for wish, waits := range map[string]string{"b": "", "a": "the broker's own bucket has no room for files: access denied"} {
			l = newLeft(t, "b, a")
			l.own.rests, l.own.says = true, denies("wake")
			l.looks(wish, "b, a (closed)")
			if at := l.looks(wish, "b, a (closed)"); at.Waits != waits || (at.OwnFails == nil) != (waits == "") || (l.own.each == 0) != (waits == "") {
				t.Errorf("as they leave it for b, and are to be in %s, they wait for %q (%v), and its servers were asked %d times; want %q", wish, at.Waits,
					at.OwnFails, l.own.each, waits)
			}
		}

		l = newLeft(t, "a")
		l.own.rests, l.own.says = true, denies("wake")
		if at := l.looks("a", "a"); at.Waits != "the broker's own bucket has no room for files: access denied" || at.GoesBy || at.Emptying != nil {
			t.Errorf("without room they wait for %q, which goes by: %v, and it is said to be emptied with %+v", at.Waits, at.GoesBy, at.Emptying)
		}
		l.own.says = nil
		for range 2 {
			l.looks("a", "a")
		}
		if !slices.Equal(l.own.did, []string{"wake"}) || l.own.rests {
			t.Errorf("it was asked to %q, and rests: %v; want it woken once", l.own.did, l.own.rests)
		}
		l.own.wakes = true // Whoever looked before is gone, or a server came back without the room.
		if at := l.looks("a", "a"); at.Own != (move.OwnStep{Wake: true}) || at.Waits != "" {
			t.Errorf("where one of its servers has no room any more it does %+v, and they wait for %q; want it woken", at.Own, at.Waits)
		}

		// ON THE WAY BACK NO FILE GOES THERE BEFORE IT HAS ROOM, and what keeps it from that is said in the place of that it is to get some.
		l = newLeft(t, "b > a")
		for _, denied := range []struct{ call, waits string }{{"state", "how much room there is in the broker's own bucket can't be told: access denied"},
			{"wake", "the broker's own bucket has no room for files: access denied"}} {
			l.own.rests, l.own.says = true, denies(denied.call)
			if at := l.looks("a", "b > a"); at.Waits != denied.waits || at.GoesBy || at.Own.Wake {
				t.Errorf("where nobody can %s it they wait for %q, which goes by: %v, and it did %+v; want %q", denied.call, at.Waits, at.GoesBy,
					at.Own, denied.waits)
			}
		}
		l.own.says = nil
		if at := l.looks("a", "b > a"); at.Waits != "the broker's own bucket is given room for files first" || !at.GoesBy || !at.Own.Wake {
			t.Errorf("as it is woken they wait for %q, which goes by: %v, and it is asked for %+v", at.Waits, at.GoesBy, at.Own)
		}
		l.own.wakes = true
		if at := l.looks("a", "b > a"); at.Waits != "the broker's own bucket is given room for files first" || !at.GoesBy || !at.Own.Wake {
			t.Errorf("while one of its servers has none they wait for %q, which goes by: %v, and it is asked for %+v", at.Waits, at.GoesBy, at.Own)
		}
		l.own.wakes = false
		l.looks("a", "a, b")

		l = newLeft(t, "b > a")
		l.says, l.own.rests, l.own.says = cant("a"), true, denies("wake")
		if at := l.looks("a", "b > a"); at.Waits != "node-a can't use a: access denied" || at.GoesBy {
			t.Errorf("where a node can't use it either they wait for %q, which goes by: %v", at.Waits, at.GoesBy)
		}
	})
}

// WHO LOOKS DOES ONE THING, AND ONLY WHAT IT CAN TELL: as it has the record say another, nothing is done to the store that is emptied by what that said
// before. And nobody looks at that store once more who doesn't go by the record as it stands yet, or doesn't reach the store that the files are in.
//
// Mutations: do what comes next of both at once; look all the same, for each of the two; say how much is left there where nothing is.
func TestNothingIsDoneToTheStoreByAnotherRecord(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := newLeft(t, "b")
		if at := l.looks("c", "b > c"); at.Own != (move.OwnStep{}) || l.own.did != nil {
			t.Errorf("as they are to go elsewhere it does %+v, and has asked the store to %q", at.Own, l.own.did)
		}
		l = newLeft(t, "b")
		l.file("", "old", l.own)
		l.looks("b", "b ~")
		time.Sleep(24 * time.Hour)
		if at := l.looks("c", "b > c ~"); at.Own != (move.OwnStep{Waits: looking, GoesBy: true}) || at.Emptying == nil || at.Emptying.Waits != looking {
			t.Errorf("and once the day is over it does %+v, and waits for %+v", at.Own, at.Emptying)
		}
		if at := l.looks("c", "c, b ~"); at.Looked != nil || l.own.did != nil {
			t.Errorf("somebody has found %+v by the record of before, and asked the store to %q", at.Looked, l.own.did)
		}
		for name, has := range map[string]func(*objstore.Kept) bool{
			"goes by another":           func(*objstore.Kept) bool { return false },
			"can't open where they are": func(k *objstore.Kept) bool { k.In.Backend, k.In.Shut = nil, errDenied; return true },
		} {
			l = newLeft(t, "b")
			l.has = has
			l.file("", "old", l.own)
			l.looks("b", "b ~")
			time.Sleep(24 * time.Hour)
			for range 2 {
				if at := l.looks("b", "b ~"); at.Looked != nil || at.Emptying == nil || at.Emptying.Waits != looking {
					t.Errorf("one that %s has looked at it: %+v, and it waits for %+v", name, at.Looked, at.Emptying)
				}
			}
			l.has = nil
			l.looks("b", "b ~")
			l.looks("b", "b ~2")
		}
		l.looks("b", "b ~2")
		if at, held := l.looks("c", "b > c ~2"), l.in(l.own); at.Emptying != nil || held != nil {
			t.Errorf("as they are to go elsewhere right after it was emptied, it holds %q, and %+v is said to be left there", held, at.Emptying)
		}
	})
}

// A STORE THAT A LATER BUILD SAYS THE FILES ARE IN MAY BE THE ONE THAT THE FLEET KEEPS ITSELF, in words that this one can't read. So nothing is taken away
// while the record names one.
//
// Mutation: take it for another.
func TestNothingIsTakenAwayUnderAStoreThatCannotBeRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := newLeft(t, "b ~2")
		l.file("", "old", l.own)
		record := l.record()
		record.In, record.Next = unknown, new(entry("b"))
		if _, ok, err := l.fleet.SetObjectBackends(t.Context(), record); err != nil || !ok {
			t.Fatalf("SetObjectBackends = %v, %v", ok, err)
		}
		l.with(func(c *move.Config) {
			c.Name, c.Kept = readable, func(coord.ObjectBackends) (none objstore.Kept, since uint64, goes bool) { return none, 0, false }
			c.Hinders = func(context.Context, coord.ObjectBackend, bool) (string, error) { return "not yet", nil }
		})
		at, err := l.Look(t.Context(), new(entry("b")))
		if err != nil || at.Waits != "not yet" || at.Own != (move.OwnStep{}) || at.Emptying != nil || l.own.did != nil {
			t.Errorf("a look does %+v, says %+v and %q (%v), and it was asked to %q", at.Own, at.Emptying, at.Waits, err, l.own.did)
		}
	})
}

// A MOVER THAT EMPTIES A STORE KNOWS WHEN: without how long what is there stays, how long an upload takes and the fleet's clock there is none.
//
// Mutation: make one without any of the three.
func TestAMoverKnowsWhenToEmptyAStore(t *testing.T) {
	t.Parallel()
	l := newLeft(t, "b")
	for name, without := range map[string]func(*move.Config){"nothing": func(*move.Config) {}, "how long it stays": func(c *move.Config) { c.Stays = 0 },
		"how long an upload takes": func(c *move.Config) { c.Ends = 0 }, "the clock": func(c *move.Config) { c.Clock = nil }} {
		cfg := l.config()
		without(&cfg)
		if _, err := move.NewMover(cfg); (err == nil) != (name == "nothing") {
			t.Errorf("without %s: %v", name, err)
		}
	}
}

// A ROW THAT NAMES SOMETHING WHILE THE STORE IS LOOKED AT AGAIN IS SEEN, since the rows are asked last: nothing up to the place goes that one names.
//
// Mutation: ask them before the place is taken.
func TestTheRowsAreAskedOnceThePlaceIsTaken(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := newLeft(t, "b")
		late := objstore.KeyAt(time.Now())
		if err := l.own.Put(t.Context(), late.Name(), strings.NewReader("late"), objstore.PutMeta{}); err != nil {
			t.Fatal(err)
		}
		l.looks("b", "b ~")
		time.Sleep(24 * time.Hour)
		l.asks(3, func() error {
			l.rows.files[late] = objstore.Reference{Object: objstore.Object{Key: late, Size: 4, Hash: objstore.HashOf([]byte("late"))}, NamedBy: "ENG/a.md"}
			return nil
		})
		l.looks("b", "b ~")
		if at := l.looks("b", "b ~2"); at.Looked == nil || at.Looked.Report.Copied.Objects != 1 || !slices.Equal(l.in(l.to), []string{late.Name()}) {
			t.Errorf("the second look came to %+v, and the other store holds %q; want the file brought along", at.Looked, l.in(l.to))
		}
	})
}
