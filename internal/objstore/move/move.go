// Package move copies into one object store what others hold and it doesn't, so that a company's files can go to another
// store while its nodes work (ADR-4272).
//
// # A pass goes by what the stores list
//
// NOT BY WHAT THE ROWS NAME. A node reads the rows that it holds itself. Those may be behind the others', a newer build
// may keep some in a table that this one knows nothing of, and a put stores its object before any row names it. A pass
// over rows would leave such an object behind and have no way to know. So [Run] copies everything that a listing names
// under [objstore.Namespace]. What nothing names comes along too, and the collector deletes it where it goes as it would
// have where it was.
//
// THE ROWS SAY WHAT AN OBJECT HAS TO BE. The bytes of one that a row names are held to the row's digest and size, and
// those of any other to what its store says of it. Each is asked for again where it went, so what a store took and
// doesn't hold is no copy.
//
// A LISTING MAY LEAVE OUT WHAT ITS STORE HOLDS, and every later one the same: a gateway that counts wrong, a policy that
// hides a part. So before a store is let go the rows are asked what the one that the files went to lacks of all that they
// name, and that is copied by its name ([Options.Proves]). What nothing names by then only the listings can show.
//
// # The order of a move
//
// Whoever moves the files takes the fleet's record of where they are ([coord.ObjectBackends]) through these steps, each
// one write of it at the version that it was read at:
//
//  1. The new store is named as the next one. Every node that runs opens it, and none puts an object there or looks for
//     one yet, so whoever named the wrong store takes it back at once.
//  2. New objects go into it, unless it holds files that aren't the company's ([Others]), and the store that they went
//     into is left. A node that hasn't heard of that yet still puts them where they went. A read asks each store that may
//     hold the object.
//  3. The stores that are left are closed, once no node puts anything there any more: what is put there from then on is
//     found by nobody. Until then a pass copies what is there already.
//  4. A pass copies all that they hold, and what the rows name beside it.
//  5. They are taken out of the record.
//
// NOTHING IS LOST BETWEEN 3 AND 5, whatever a node has heard by then. A put stores its object first and asks the record
// afterwards whether it is found there ([objstore.Keeping]), and nothing may name it before the record said yes. A move
// closes the stores first and lists them afterwards. So one of the two always sees the other: either the put had its yes
// before they were closed, and then its object was there before the listing began, or it hears that it came too late,
// and whoever made it puts the object again. That takes no clock, and nobody's word that every node knows: what step 3
// waits for only saves a put its second try.
//
// THE RECORD SAYS HOW FAR A MOVE IS, and [Next] what comes next: from the record, the store that the files are to be in,
// what the nodes say of themselves and the last pass, and from nothing else. So a [Mover] may end at any moment, and
// whoever looks next goes on. Somebody who wants the files elsewhere on the way, or back, only says where: what comes next
// leads there from wherever they are.
//
// THE BROKER MAY BE PUT BACK FROM AN OLDER COPY OF ITS STORE under a mover that runs on. What was copied into the broker's own bucket
// since is gone then, and the record is as it was, at the same version too where nobody had written it since. But every watch of it
// ends. So what a pass found counts only as long as the mover's node goes by the same record under the same watch.
//
// # What can't be read whole
//
// A FILE THAT NO STORE GIVES BACK WHOLE HOLDS THE MOVE UP ([Report.Damaged]). It is damaged already, but the store that is
// left may be the only thing to repair it from, so somebody has to bring the file back or delete it first. Whether a row
// names it is asked of rows as new as the logs, since the ones that a node holds may be older. What the company isn't owed
// is left behind ([Report.Left]): the engine builds it again, or nothing names it. And what a row names that no store has
// was lost before ([Report.Lost]): there is nothing to wait for. That is said only while the record is the one that the pass
// began at ([Options.Stands]): by a later one the file may have gone into a store that the pass doesn't know.
//
// WHAT A READER GOES ON WITHOUT GOES WHERE THERE IS A PLACE FOR IT ([objstore.Expendable], [Options.Spares]): a box sealed for
// a conversation's next turn takes up to 1,280 MiB, and none is restored from the broker's own bucket. Between two others it
// comes along, since the conversation may well go on.
//
// SO DOES A STORE THAT DOESN'T ANSWER, until it does or somebody gives it up ([coord.ObjectBackend.GivenUp]). It is asked all
// the same then, after every other, by [Tries] passes with [Again] between one and the next, and only what it has left open in
// each of them is as good as not there. ONE QUESTION WITHOUT AN ANSWER SAYS LITTLE: whoever gives up a store that works would
// lose whatever it stumbled over, and all that it holds while a node that has just started doesn't reach it.
//
// ANY OTHER FAILURE IS THAT OBJECT'S ALONE ([Report.Failed]): the pass goes on, and the next one tries it again. Only
// [failedInARow] of them with none done between are the store's, and end the pass.
//
// # What they leave behind
//
// SOMEBODY ELSE'S STORE IS THEIRS TO EMPTY. The one that the fleet keeps itself, the bucket on its broker, takes room that its logs
// need, so the mover empties it ([Own], [NextOwn]): a day after the files have left it, so that whoever changes their mind finds
// them there, not before every node that runs can use the store that they are in, and once a second look has brought along what the
// rows name and only the old one still has.
//
// A REQUEST TO EMPTY IT MAY ARRIVE LATE, when files go there again, and a broker takes no condition with one. But it takes a
// place: all that the store had got up to there. So the record marks that place first ([coord.Emptying]), nobody names the
// store while a mark stands, and the mark goes once nothing up to it is left. What arrives later takes what was gone by then.
//
// NOR MAY IT TAKE SOMETHING OF AN UPLOAD, whose pieces come before what names them, and whose row comes last of all. So a place is
// marked only where every upload up to it is over, or began too long ago for any row to name it still.
//
// # In windows
//
// A store may keep no order, as the broker's doesn't, and hold more names than a node should. So a pass takes the names in
// their own order, [Window] at a time ([objstore.Smallest]), and asks the store that they go to about that range alone.
package move

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/objstore"
)

// Copies is how many objects a pass copies at once.
//
// FOUR. Each is a read from one store and a streamed put into another. A put into a bucket holds one part (8 MiB) in
// memory, so four hold 32 MiB, and four are the reads at once that the broker's stream leader serves beside every other
// read of the fleet's. Past four the link to the bucket sets the pace rather than its answers.
const Copies = 4

// Window is how many names a pass holds in memory at once.
//
// FIFTY THOUSAND, just under ten MB (196 bytes a name, BenchmarkWindow) on the one node that moves the files, which
// may be the one that audits them too. A store that keeps no order is listed whole for each window: twenty times for a
// million objects, some twelve seconds each at the broker's pace of about eighty thousand names a second.
const Window = 50_000

// failedInARow is how many objects in a row may fail, with none done between, before the pass takes it for the store's
// failing: what each of the copiers fails eight times over, minutes where every one of them stalls.
const failedInARow = 8 * Copies

// Shown is how many objects of a kind a report names. It counts all of them.
const Shown = 100

// Rows says what the company's rows say of objects, as collect.References does.
type Rows interface {
	// Named answers, for each of among that a row names and whose object the company is owed, such a row: as this node holds
	// them, or with current no older than the logs were when it was asked, and then whether every row was read that may name
	// one.
	Named(ctx context.Context, among []objstore.Key, current bool) (map[objstore.Key]objstore.Reference, bool, error)

	// Expendable answers which of among a row names whose object a reader goes on without, as this node holds them.
	Expendable(ctx context.Context, among []objstore.Key) (map[objstore.Key]struct{}, error)

	// Lacking hands found each object that a row names, that the company is owed and that in doesn't hold as the row says or,
	// as open says, only didn't answer for, by rows no older than the logs were as it was asked, and without a hash each that
	// something else than a row names and in doesn't have: each once, one after the other, until found answers an error, which
	// it answers then. unread is what it can't read of what may name an object, in a sentence's words, "" for nothing.
	Lacking(ctx context.Context, in objstore.Backend, found func(ref objstore.Reference, open bool) error) (unread string, err error)
}

// Options is what a pass copies.
type Options struct {
	// From is each store that may hold an object, in the order they are read, and To the one that the objects go into.
	From []objstore.Backend
	To   objstore.Backend

	// GivenUp is each other that may and that somebody gave up, as this node reaches it. It is read after From. What it leaves
	// open keeps nothing else from being copied, and is for another pass to ask it again ([Report.Open]), or with Last is as
	// good as not there.
	GivenUp []objstore.Place
	Last    bool

	Rows Rows

	// Proves is whether the pass, once it brought all that is listed, asks the rows what To lacks and brings that too: as the
	// one does after which From are let go. With Owed it does nothing else.
	Proves, Owed bool

	// Spares is whether To is given nothing that a reader goes on without ([Rows.Expendable]).
	Spares bool

	// Stands answers nil while the files are to be found where the pass takes them to be, and else what ends it. It is asked before a file
	// is called lost. Nil is a pass that nobody overtakes.
	Stands func(context.Context) error

	// Seen is handed the report whenever it changed, or nil. The pass waits for it, and calls it from one goroutine at a time.
	Seen func(Report)
}

// Report is what a pass found of the objects that it saw listed, each of them counted once.
type Report struct {
	// Held is what To had already, and Copied what the pass copied into it.
	Held, Copied objstore.Amount

	// Damaged is what no store gives back whole and the company is owed.
	Damaged Objects

	// Failed is what wasn't copied, or not told from what may stay behind, for any other reason.
	Failed Objects

	// Left is how many stay behind that the company isn't owed: To is spared them, or no store gives them back whole. Gone is
	// how many were listed and no store had any more once they were read.
	Left, Gone int

	// Lost is what a row names and no store has, of a pass that asked the rows ([Options.Proves]).
	Lost Objects

	// Proven is whether it did, and read all that may name an object: Unread is what this node can't, "" for nothing.
	Proven bool
	Unread string

	// Open is why one of [Options.GivenUp] left something open, a [SilentError] of the first time, nil for nothing. What it was
	// asked for then is counted nowhere.
	Open error
}

// Done reports whether To holds everything that the pass saw and the company is owed, but for what was lost before, and for
// what is Open.
func (r Report) Done() bool { return r.Damaged.Count == 0 && r.Failed.Count == 0 }

// Objects is how many objects there are of a kind, and the first [Shown] of them.
type Objects struct {
	Count int
	First []Object
}

func (o *Objects) add(one Object) {
	if o.Count++; len(o.First) < Shown {
		o.First = append(o.First, one)
	}
}

// SilentError is that a store to copy from didn't answer: the one at From of [Options.From] and, after those, [Options.GivenUp].
type SilentError struct {
	From int
	Err  error
}

func (e *SilentError) Error() string { return e.Err.Error() }

func (e *SilentError) Unwrap() error { return e.Err }

// Object is one that wasn't copied.
type Object struct {
	// Name is what its store holds it under, and NamedBy the file whose bytes it is, where a row said so.
	Name, NamedBy string
	Why           error
}

// Run copies into opts.To what opts.From hold and it lacks, and returns once it has tried every object. An error ended it
// before that: a store that can't be listed, that fails one object after the other or that has no room, rows that can't be
// read, or ctx. What it copied by then stays, and another pass goes on from there.
func Run(ctx context.Context, opts Options) (Report, error) {
	p, err := newPass(opts)
	if err != nil {
		return Report{}, err
	}
	return p.run(ctx)
}

// pass is one [Run].
type pass struct {
	from   []*side
	to     *side
	rows   Rows
	proves bool
	owed   bool
	spares bool
	last   bool
	stands func(context.Context) error
	window int

	// mu guards the rest: the report, how many objects failed since the last one that didn't, and those that no store gives
	// back whole until [pass.judge] has asked whether the company is owed them.
	mu      sync.Mutex
	report  Report
	seen    func(Report)
	failing int
	damaged []object
}

// object is one that To lacks.
type object struct {
	name string

	// owed is the row that names it, nil where none that this node holds does, asked whether that is how it was found, and
	// unanswered whether To only didn't answer for it then.
	owed              *objstore.Reference
	asked, unanswered bool

	// why is what a store answered for its bytes, of one that no store gives back whole.
	why error
}

func newPass(opts Options) (*pass, error) {
	if len(opts.From)+len(opts.GivenUp) == 0 || opts.To == nil || opts.Rows == nil {
		return nil, errors.New("objstore/move: a pass needs the stores to copy from, the one to copy into and the rows")
	}
	p := &pass{rows: opts.Rows, proves: opts.Proves, owed: opts.Owed, spares: opts.Spares, last: opts.Last, stands: opts.Stands, window: Window,
		seen: opts.Seen}
	for _, b := range opts.From {
		from, err := newSide(b)
		if err != nil {
			return nil, err
		}
		p.from = append(p.from, from)
	}
	for _, place := range opts.GivenUp {
		from := &side{silent: place.Shut}
		if place.Shut == nil {
			var err error
			if from, err = newSide(place.Backend); err != nil {
				return nil, err
			}
		}
		from.givenUp = true
		p.from = append(p.from, from)
	}
	var err error
	p.to, err = newSide(opts.To)
	return p, err
}

func (p *pass) run(ctx context.Context) (Report, error) {
	ctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	var err error
	if !p.owed {
		err = p.copying(ctx, end, p.windows)
	}
	if err == nil && p.proves && p.done() {
		err = p.copying(ctx, end, p.prove)
	}
	if ctx.Err() != nil {
		// WHAT ENDED IT, rather than what the end of it made fail.
		err = context.Cause(ctx)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.report, err
}

// done is whether nothing has kept the pass from bringing everything so far.
func (p *pass) done() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.report.Done()
}

// copying has the copiers bring what find hands them, and returns once each is brought, or judged where no store gives it.
func (p *pass) copying(ctx context.Context, end context.CancelCauseFunc, find func(context.Context, chan<- object) error) error {
	lacking := make(chan object)
	var copiers sync.WaitGroup
	for range Copies {
		copiers.Go(func() {
			for o := range lacking {
				if err := p.bring(ctx, o); err != nil {
					end(err)
				}
			}
		})
	}
	err := find(ctx, lacking)
	close(lacking)
	copiers.Wait()
	if err != nil {
		return err
	}
	return p.judge(ctx)
}

// prove hands the copiers what the rows name and To doesn't give. ONCE NOTHING ELSE IS LEFT TO BRING: what a store didn't give
// before would be found again, and counted twice.
func (p *pass) prove(ctx context.Context, lacking chan<- object) error {
	unread, err := p.rows.Lacking(ctx, p.to.Backend, func(ref objstore.Reference, open bool) error {
		o := object{name: ref.Object.Key.Name(), asked: true, unanswered: open}
		if ref.Object.Hash != "" {
			o.owed = &ref
		}
		return give(ctx, lacking, o)
	})
	if err != nil {
		return fmt.Errorf("objstore/move: ask the rows what the store lacks that the files went to: %w", err)
	}
	p.note(func(r *Report) { r.Proven, r.Unread = unread == "", unread })
	return nil
}

// windows goes through what From hold, a window of names after the other, and hands the copiers what To lacks.
func (p *pass) windows(ctx context.Context, lacking chan<- object) error {
	for after, more := objstore.Namespace, true; more; {
		found, through, again, err := p.next(ctx, after)
		if err != nil {
			return err
		}
		if err = p.hand(ctx, found, lacking); err != nil {
			return err
		}
		after, more = through, again
	}
	return nil
}

// found is what a listing says of a name, and what To holds under it.
type found struct {
	size   int64
	digest objstore.Hash

	// held is whether To holds just that, and other what it holds instead.
	held  bool
	other *objstore.Info
}

// next is the window of names after after, the last of them, and whether there are more.
//
// FROM ARE LISTED BEFORE TO, and each whole or not at all: an entry without a date is one that a listing leaves out
// ([objstore.ErrUndated]), so what may be one of From's ends the pass, and one of To's is copied again.
func (p *pass) next(ctx context.Context, after string) (window map[string]found, through string, more bool, err error) {
	kept := objstore.NewSmallest[string, found](p.window, strings.Compare)
	for at, from := range p.from {
		if err = p.silence(from); err == nil {
			err = from.list(ctx, after, pastOurs, func(i objstore.Info) bool {
				return kept.Add(i.Name, found{size: i.Size, digest: i.Digest})
			})
		}
		switch {
		case err != nil && from.givenUp:
			// WHAT A ROW NAMES IS ASKED FOR BY ITS NAME all the same ([pass.prove]), and for the rest it is listed by the next pass.
			p.note(func(r *Report) { p.leavesOpen(r, &SilentError{at, err}) })
		case err != nil:
			return nil, "", false, fmt.Errorf("objstore/move: list the files to move: %w", &SilentError{at, err})
		}
	}
	window = kept.Held()
	if through, more = kept.Through(); len(window) == 0 {
		return window, through, more, nil
	}
	err = p.to.list(ctx, after, through, func(i objstore.Info) bool {
		if f, ok := window[i.Name]; ok {
			if f.held = fits(i, f.size, f.digest); !f.held {
				f.other = &i
			}
			window[i.Name] = f
		}
		return true
	})
	if err != nil && !errors.Is(err, objstore.ErrUndated) {
		return nil, "", false, fmt.Errorf("objstore/move: list the files where they go: %w", err)
	}
	return window, through, more, nil
}

// fits reports whether what i says of an object is that it has size and digest, which either may not know.
func fits(i objstore.Info, size int64, digest objstore.Hash) bool {
	return i.Size == size && (i.Digest == "" || digest == "" || i.Digest == digest)
}

// hand counts what To holds of a window, and hands the copiers the rest with the rows that name it.
func (p *pass) hand(ctx context.Context, window map[string]found, lacking chan<- object) error {
	var held objstore.Amount
	var lacks, differs []string
	for name, f := range window {
		switch {
		case f.held:
			held.Add(1, f.size)
		case f.other != nil:
			differs = append(differs, name)
		default:
			lacks = append(lacks, name)
		}
	}
	// IN THE ORDER OF THEIR NAMES, about that in which they were stored: to find one object the broker reads a whole block
	// of its log, up to 8 MiB, and keeps it in memory for ten seconds. In any other order it would soon hold most of them.
	slices.Sort(lacks)
	slices.Sort(differs)
	p.note(func(r *Report) { r.Held.Add(held.Objects, held.Bytes) })
	for some := range slices.Chunk(lacks, objstore.WalkPage) {
		names, err := p.given(ctx, some)
		if err != nil {
			return err
		}
		rows, _, err := p.named(ctx, names, false)
		if err != nil {
			return err
		}
		for _, name := range names {
			if err = give(ctx, lacking, object{name: name, owed: rows[name]}); err != nil {
				return err
			}
		}
	}
	return p.settle(ctx, window, differs, lacking)
}

// given is which of names To is given, and counts what it is spared of them.
func (p *pass) given(ctx context.Context, names []string) ([]string, error) {
	if !p.spares {
		return names, nil
	}
	left, err := p.rows.Expendable(ctx, keysOf(names))
	if err != nil {
		return nil, fmt.Errorf("objstore/move: read which objects a reader goes on without: %w", err)
	}
	p.note(func(r *Report) { r.Left += len(left) })
	return slices.DeleteFunc(names, func(name string) bool {
		key, unread := objstore.KeyOfName(name)
		_, spared := left[key]
		return unread == nil && spared
	}), nil
}

// give hands o to a copier, or answers why the pass ended.
func give(ctx context.Context, lacking chan<- object, o object) error {
	select {
	case lacking <- o:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// settle decides which is right of what To holds and what it goes by in From, where they aren't the same: what the row
// says, and what To holds where no row names it.
func (p *pass) settle(ctx context.Context, window map[string]found, differs []string, lacking chan<- object) error {
	for names := range slices.Chunk(differs, objstore.WalkPage) {
		rows, whole, err := p.named(ctx, names, true)
		if err != nil {
			return err
		}
		for _, name := range names {
			row, other := rows[name], window[name].other
			switch {
			case row != nil && !fits(*other, row.Object.Size, row.Object.Hash):
				if err = give(ctx, lacking, object{name: name, owed: row}); err != nil {
					return err
				}
			case row != nil, whole && readable(name):
				p.note(func(r *Report) { r.Held.Add(1, other.Size) })
			default:
				p.note(func(r *Report) { r.Failed.add(Object{Name: name, Why: errUnsettled}) })
			}
		}
	}
	return nil
}

var (
	// errUnsettled is why an object that two stores hold differently wasn't copied.
	errUnsettled = errors.New("the stores hold different bytes under this name, and this node can't read every row that " +
		"may say which are right")
	// errMayBeOwed is said beside what is damaged of an object that may be a file's.
	errMayBeOwed = errors.New("this node can't read every row that may name it")
)

// readable reports whether name is one that this build's rows can name.
func readable(name string) bool {
	_, err := objstore.KeyOfName(name)
	return err == nil
}

// keysOf is the key of each of names that this build's rows can name.
func keysOf(names []string) []objstore.Key {
	keys := make([]objstore.Key, 0, len(names))
	for _, name := range names {
		if key, err := objstore.KeyOfName(name); err == nil {
			keys = append(keys, key)
		}
	}
	return keys
}

// named is the row of each of names that one names, and whether every row was read that may ([Rows]).
func (p *pass) named(ctx context.Context, names []string, current bool) (map[string]*objstore.Reference, bool, error) {
	rows, whole, err := p.rows.Named(ctx, keysOf(names), current)
	if err != nil {
		return nil, false, fmt.Errorf("objstore/move: read which files name the objects: %w", err)
	}
	named := make(map[string]*objstore.Reference, len(rows))
	for key, row := range rows {
		named[key.Name()] = &row
	}
	return named, whole, nil
}

// bring copies o from the first store that gives it back whole. An error ends the pass.
func (p *pass) bring(ctx context.Context, o object) error {
	if o.unanswered {
		// THE STORE THAT THEY GO TO IS ASKED ONCE MORE for what it only didn't answer for: no other ever had what was put there
		// since they go there, and a file isn't lost for one question without an answer.
		held, err := p.to.Stat(ctx, o.name)
		switch {
		case err == nil && (o.owed == nil || fits(held, o.owed.Object.Size, o.owed.Object.Hash)):
			p.answered(func(*Report) {})
			return nil
		case err != nil && !errors.Is(err, objstore.ErrNotFound):
			return p.failed(ctx, o, fmt.Errorf("ask for it where it goes: %w", err))
		}
	}
	var failed, open error
	for at, from := range p.from {
		size, unread, unstored := p.ask(ctx, from, o)
		switch {
		case unstored != nil:
			return p.failed(ctx, o, unstored)
		case unread == nil:
			p.answered(func(r *Report) { r.Copied.Add(1, size) })
			return nil
		case errors.Is(unread, objstore.ErrNotFound):
		case from.givenUp:
			open = &SilentError{at, unread}
		case errors.Is(unread, objstore.ErrCorrupt):
			o.why = unread
		default:
			failed = &SilentError{at, unread}
		}
	}
	if o.asked && o.why == nil {
		o.why = objstore.ErrNotFound // Lost, unless its file was deleted meanwhile, which [pass.judge] asks.
	}
	switch {
	case failed != nil:
		return p.failed(ctx, o, failed)
	case open != nil && p.proves && o.owed != nil && !o.asked:
		p.answered(func(*Report) {}) // It is asked for by its row once more ([pass.prove]).
		return nil
	case open != nil && !p.last:
		p.answered(func(r *Report) { p.leavesOpen(r, open) })
		return nil
	case o.why != nil:
		p.answered(func(*Report) { p.damaged = append(p.damaged, o) })
		return p.judgeSome(ctx)
	}
	p.answered(func(r *Report) { r.Gone++ })
	return nil
}

// ask is [pass.copy], but of a store that was given up no more in this pass once it is silent: once it has left [failedInARow]
// questions in a row open, of which each may take a minute, and doesn't say what time it is either.
func (p *pass) ask(ctx context.Context, from *side, o object) (size int64, unread, unstored error) {
	if !from.givenUp {
		return p.copy(ctx, from, o)
	}
	if why := p.silence(from); why != nil {
		return 0, why, nil
	}
	size, unread, unstored = p.copy(ctx, from, o)
	p.mu.Lock()
	if from.leftOpen++; unread == nil || errors.Is(unread, objstore.ErrNotFound) || errors.Is(unread, objstore.ErrCorrupt) {
		from.leftOpen = 0
	}
	silent := from.leftOpen == failedInARow
	p.mu.Unlock()
	if !silent {
		return size, unread, unstored
	}
	_, why := from.Clock(ctx)
	p.mu.Lock()
	if from.leftOpen = 0; !errors.Is(why, objstore.ErrNoClock) {
		from.silent = why
	}
	p.mu.Unlock()
	return size, unread, unstored
}

// silence is why from isn't asked any more, nil for one that is.
func (p *pass) silence(from *side) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return from.silent
}

// leavesOpen has r say why a store that was given up left something open, the first time in a pass that isn't the last.
func (p *pass) leavesOpen(r *Report, why error) {
	if r.Open == nil && !p.last {
		r.Open = why
	}
}

// copy copies o from one store, and answers how large it is, or why that one doesn't give it back or To doesn't hold it.
func (p *pass) copy(ctx context.Context, from *side, o object) (size int64, unread, unstored error) {
	body, want, err := from.open(ctx, o)
	if err != nil {
		return 0, err, nil
	}
	r := &reader{ReadCloser: body}
	err = p.to.Put(ctx, o.name, r, objstore.PutMeta{})
	_ = body.Close()
	switch {
	case r.failed != nil:
		return 0, r.failed, nil
	case err != nil:
		return 0, nil, fmt.Errorf("store it where it goes: %w", err)
	}
	held, err := p.to.Stat(ctx, o.name)
	switch {
	case err != nil:
		return 0, nil, fmt.Errorf("ask for it where it went: %w", err)
	case !fits(held, want.Size, want.Hash):
		return 0, nil, fmt.Errorf("the store took %d bytes and holds others: %d of them", want.Size, held.Size)
	}
	return want.Size, nil, nil
}

// reader is an object's body, which keeps what ended it other than its end. A put answers a read's failure as its own, and
// only the body can say which of the two stores it was.
type reader struct {
	io.ReadCloser
	failed error
}

func (r *reader) Read(buf []byte) (int, error) {
	n, err := r.ReadCloser.Read(buf)
	if err != nil && err != io.EOF {
		r.failed = err
	}
	return n, err
}

// Most is the body's, so that a put takes a buffer no larger than the object ([objstore.MostOf]).
func (r *reader) Most() (int64, bool) { return objstore.MostOf(r.ReadCloser) }

// failed counts o as one that wasn't copied, and answers what ends the pass: its context, a store without room, or that
// so many failed in a row.
func (p *pass) failed(ctx context.Context, o object, why error) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	one := Object{Name: o.name, Why: why}
	if o.owed != nil {
		one.NamedBy = o.owed.NamedBy
	}
	run := 0
	p.note(func(r *Report) {
		p.failing++
		run = p.failing
		r.Failed.add(one)
	})
	switch {
	case errors.Is(why, objstore.ErrFull):
		return fmt.Errorf("objstore/move: copy %s: %w", o.name, why)
	case run >= failedInARow:
		return fmt.Errorf("objstore/move: %d files in a row couldn't be copied, the last of them %s: %w", run, o.name, why)
	}
	return nil
}

// answered notes an object that the stores answered for, whatever they said.
func (p *pass) answered(fn func(*Report)) {
	p.note(func(r *Report) {
		p.failing = 0
		fn(r)
	})
}

// note changes the report, and hands it on.
func (p *pass) note(fn func(*Report)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fn(&p.report)
	if p.seen != nil {
		p.seen(p.report)
	}
}

// judgeSome is [pass.judge] once there are enough for a question.
func (p *pass) judgeSome(ctx context.Context) error {
	p.mu.Lock()
	enough := len(p.damaged) >= objstore.WalkPage
	p.mu.Unlock()
	if !enough {
		return nil
	}
	return p.judge(ctx)
}

// judge asks of each object that no store gave back whole whether the company is owed it.
func (p *pass) judge(ctx context.Context) error {
	p.mu.Lock()
	damaged := p.damaged
	p.damaged = nil
	p.mu.Unlock()
	for some := range slices.Chunk(damaged, objstore.WalkPage) {
		names := make([]string, len(some))
		for i, o := range some {
			names[i] = o.name
		}
		rows, whole, err := p.named(ctx, names, true)
		if err != nil {
			return err
		}
		lost := func(o object) bool { return rows[o.name] != nil && errors.Is(o.why, objstore.ErrNotFound) }
		if p.stands != nil && slices.ContainsFunc(some, lost) {
			// ASKED ONCE THE ROWS ARE READ: a file that one of them names was put before that. If the record still stands, it went into a
			// store that this pass asked.
			if err = p.stands(ctx); err != nil {
				return err
			}
		}
		p.note(func(r *Report) {
			for _, o := range some {
				switch row := rows[o.name]; {
				case lost(o):
					r.Lost.add(Object{Name: o.name, NamedBy: row.NamedBy, Why: o.why})
				case row != nil:
					r.Damaged.add(Object{Name: o.name, NamedBy: row.NamedBy, Why: o.why})
				case whole && readable(o.name):
					r.Left++
				default:
					r.Failed.add(Object{Name: o.name, Why: errors.Join(o.why, errMayBeOwed)})
				}
			}
		})
	}
	return nil
}
