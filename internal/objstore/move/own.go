package move

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/words"
)

// ownSaid is the store that the fleet keeps itself in a sentence's words, whose name in the record says little to whoever reads it.
const ownSaid = "the broker's own bucket"

// Own is the store that the fleet keeps itself, the bucket on its broker, as a [Mover] empties it once the files have left it.
type Own interface {
	// Name is what [Config.Name] calls it.
	Name() string

	// State is how it is, by the one that decides that for all. With used, as while files go there or are about to, each copy of it is
	// asked besides that may have to go on without the others ([OwnState.Wakes]), and it is an error where that can't be told.
	State(ctx context.Context, used bool) (OwnState, error)

	// Open is the store itself, to be read. It makes none where there is none, and doesn't wake it.
	Open(ctx context.Context) (objstore.Backend, error)

	// Empty takes away all that it got up to through and nothing that came later, however late the request for it arrives.
	Empty(ctx context.Context, through uint64) error

	// Rest has it keep no room for files, and Wake as much as a new one.
	Rest(ctx context.Context) error
	Wake(ctx context.Context) error
}

// OwnState is how the store is that the fleet keeps itself.
type OwnState struct {
	// Kept is whether there is one, and one that something can be taken out of.
	Kept bool

	// Rests is whether it keeps no room for files ([Own.Rest]), and Wakes whether it was given some again and a copy of it that may have
	// to go on without the others hasn't it yet, which nobody says of one that isn't used.
	Rests, Wakes bool

	// Last is the newest that it ever got, by its own count, and First the oldest that is still there, the one after Last where
	// nothing is. Neither ever goes down.
	First, Last uint64

	// Bytes is how much it holds.
	Bytes int64
}

// empty reports whether nothing is there.
func (s OwnState) empty() bool { return !s.Kept || s.First > s.Last }

// OwnLook is what [NextOwn] goes by.
type OwnLook struct {
	// Record is where the files are, as it was just read, Named whether it names the store that the fleet keeps itself, Goes whether
	// new ones go into that then or are to, and Wished whether that is where they all are to be.
	Record              coord.ObjectBackends
	Named, Goes, Wished bool

	Is OwnState

	// Hinders is what keeps a node that runs from the store that the files are in, in a sentence's words, "" for nothing: it still
	// serves what it finds here.
	Hinders string

	// Looked is the last second look that ended, nil for none.
	Looked *Looked

	// Stays is how long what they left there stays, by the fleet's Clock.
	Stays time.Duration
	Clock fleettime.Clock
	Now   time.Time
}

// OwnStep is what comes next of the store that the fleet keeps itself: one of these at most, and none while there is nothing to
// do or only to wait.
type OwnStep struct {
	// Write is the record to write, at the version that it was read at, nil for none.
	Write *coord.ObjectBackends

	// Look is whether a second look at what is only there is to be under way.
	Look bool

	// Through is up to where all that it got is to be taken away, 0 for nothing.
	Through uint64

	Rest, Wake bool

	// Waits is what keeps it from being emptied though it is time, "" for nothing, and GoesBy whether that is only that somebody
	// looks at it once more, so that nobody has to see to it.
	Waits  string
	GoesBy bool
}

// LookAgain is how long after a second look the next one begins, whatever that found: it says nothing of the store any more by then.
//
// AN HOUR. The broker reads about the whole bucket from disk for each. What one finds is mostly an upload that has to be a day old
// first, or a person's to see to, and the store that files are in is listed no more often either, by the collector.
const LookAgain = time.Hour

// Looked is a second look at the store that is to be emptied, which ended.
type Looked struct {
	// Version is that of the record, as it was read before.
	Version uint64

	// Report is what it brought after all, into the store that the files are in.
	Report Report

	// Through is up to where all that the store got can be taken away, 0 for not yet, and Waits why not.
	Through uint64
	Waits   string
	Ended   time.Time
}

// NextOwn is what comes next of the store that the fleet keeps itself. It goes by nothing else than l, as [Next] does.
func NextOwn(l OwnLook) OwnStep {
	r, is := l.Record, l.Is
	// BY WHAT IS THERE, AND NOT BY WHETHER IT RESTS: a request for that, too, may arrive once files are there again.
	empty, moving := is.empty(), len(r.Also) > 0 || r.Next != nil
	through, due := uint64(0), false
	if r.Emptying != nil {
		through, due = r.Emptying.Through, r.Emptying.From.Passed(l.Clock)
	}
	over := func() OwnStep {
		r.Emptying = nil
		return OwnStep{Write: &r}
	}
	switch {
	case l.Named:
		// ALSO ONCE FILES GO THERE: a request to rest may arrive as late as that. One that they only leave needs no room.
		return OwnStep{Wake: l.Goes && is.Kept && (is.Rests || is.Wakes)}
	case is.Kept && is.First <= through:
		return OwnStep{Through: through}
	case l.Wished && through > 0:
		return over() // And [Next] names it.
	case l.Wished:
		return OwnStep{}
	case !moving && r.Emptying != nil && (empty || through > 0):
		return over() // What came since the mark is looked at like all that was there before.
	case is.Kept && empty && !is.Rests:
		// ONLY ONCE NOTHING IS SAID TO BE LEFT THERE: a server may refuse it for as long as nobody restarts it.
		return OwnStep{Rest: true}
	case moving && due && !empty:
		// ANOTHER VERSION OF THE RECORD WOULD HAVE THE PASS UNDER WAY BEGIN ANEW, and what the store lacks that they go to can't
		// be told before they are there.
		return OwnStep{Waits: "the files aren't all where they are to be yet"}
	case moving, empty:
		return OwnStep{}
	case r.Emptying == nil:
		r.Emptying = &coord.Emptying{From: l.Clock.DeadlineIn(l.Stays)}
		return OwnStep{Write: &r}
	case !due:
		return OwnStep{}
	case l.Hinders != "":
		return OwnStep{Waits: l.Hinders}
	}
	const looking = "each file is being looked for once more where it is now"
	switch last := l.Looked; {
	case last == nil, last.Version != r.Version:
		return OwnStep{Look: true, Waits: looking, GoesBy: true}
	case !l.Now.Before(last.Ended.Add(LookAgain)):
		return OwnStep{Look: true, Waits: cmp.Or(last.Waits, looking), GoesBy: last.Waits == ""}
	case last.Through > 0:
		marked := *r.Emptying
		marked.Through, r.Emptying = last.Through, &marked
		return OwnStep{Write: &r}
	default:
		return OwnStep{Waits: last.Waits}
	}
}

// own is how the record has the store that the fleet keeps itself: named is whether it names it, and goes whether new files go into it then
// or are to. told is whether this build can read each that it names: one that it can't may be that one, as a newer build says it.
func (l Look) own() (named, goes, told bool) {
	told = true
	for _, b := range l.Record.Named() {
		name, unread := l.Name(b)
		named, told = named || unread == nil && name == l.Own, told && unread == nil
	}
	return named, named && (l.called(l.Record.In) == l.Own || l.called(l.Wish) == l.Own), told
}

// empties does what comes next of the store that the fleet keeps itself, which is so, as look has the record, and says in at how far that
// is on its way to hold nothing. While the record is about to be another it only says so.
//
// A MOVE BETWEEN OTHERS WAITS FOR NONE OF IT. What fails is said beside it, and the next look tries it again.
func (m *Mover) empties(ctx context.Context, look Look, is OwnState, at *Progress) {
	r := look.Record
	named, goes, told := look.own()
	if !told {
		return
	}
	wished := look.called(look.Wish) == look.Own
	var step OwnStep
	err := look.OwnUnread
	if err != nil {
		err = fmt.Errorf("ask how much is there: %w", err)
	} else {
		m.holds = is.Bytes
		m.mu.Lock()
		looked := m.looked
		m.mu.Unlock()
		step = NextOwn(OwnLook{Record: r, Named: named, Goes: goes, Wished: wished, Is: is, Hinders: at.Waits, Looked: looked,
			Stays: m.cfg.Stays, Clock: m.cfg.Clock(), Now: look.Now})
		if at.Write != nil {
			step = OwnStep{Waits: step.Waits, GoesBy: step.GoesBy}
		}
		err = m.does(ctx, step, r)
	}
	if at.OwnFails = err; err == nil {
		at.Own = step
	}
	marked := r.Emptying != nil && r.Emptying.Through > 0
	if step.Write != nil {
		r.Emptying = step.Write.Emptying
	}
	wrong := "" // What keeps the files from going into it or from being there.
	switch {
	case err == nil:
	case step.Wake:
		wrong = fmt.Sprintf("%s has no room for files: %v", ownSaid, err)
	case wished && marked:
		wrong = fmt.Sprintf("what the files left behind in %s can't be taken away yet: %v", ownSaid, err)
	}
	if wrong != "" && (at.Waits == "" || at.GoesBy) {
		at.Waits, at.GoesBy = wrong, false
	}
	if r.Emptying == nil || wished && !marked || look.OwnUnread == nil && is.empty() {
		return
	}
	at.Emptying = &coord.FilesEmptying{Bytes: m.holds, From: r.Emptying.From, Waits: step.Waits}
	if err != nil {
		at.Emptying.Waits = fmt.Sprintf("it can't be emptied yet: %v", err)
	}
}

// does is step, done as record stands.
func (m *Mover) does(ctx context.Context, step OwnStep, record coord.ObjectBackends) error {
	switch {
	case step.Write != nil:
		_, _, err := m.cfg.Records.SetObjectBackends(ctx, *step.Write) // Another's write that came first is no failure.
		return err
	case step.Look:
		m.looksAgain(ctx, record)
	case step.Through > 0:
		return m.cfg.Own.Empty(ctx, step.Through)
	case step.Rest:
		return m.cfg.Own.Rest(ctx)
	case step.Wake:
		return m.cfg.Own.Wake(ctx)
	}
	return nil
}

// looksAgain has a second look under way, unless something is, or this node doesn't go by that record yet or doesn't reach the
// store that the files are in.
func (m *Mover) looksAgain(ctx context.Context, record coord.ObjectBackends) {
	kept := m.cfg.Kept()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.passes != nil || kept.Version != record.Version || kept.In.Shut != nil {
		return
	}
	one := &passes{version: record.Version, second: true}
	m.goes(ctx, one, func(ctx context.Context) (keep func()) {
		looked := m.looks(ctx, kept.In.Backend, func(ctx context.Context) error { return m.stands(ctx, one) })
		looked.Version, looked.Ended = record.Version, m.cfg.Now()
		return func() { m.looked = &looked }
	})
}

// looks answers up to where the store that the fleet keeps itself can be emptied, once it has brought into to what the rows name, to
// lacks and only that one still has.
//
// THE PLACE COMES FIRST AND THE ROWS AFTER IT, so that none can be missed that names something up to there. WHAT IS LISTED THERE AND NO
// ROW NAMES STAYS THERE: it came along when they left, and what somebody deleted since would be back.
//
// It ends where stands says so ([Options.Stands]).
func (m *Mover) looks(ctx context.Context, to objstore.Backend, stands func(context.Context) error) (l Looked) {
	from, err := m.cfg.Own.Open(ctx)
	if err == nil {
		l.Through, l.Waits, err = m.settled(ctx, from, to)
	}
	if err != nil {
		l.Through, l.Waits = 0, fmt.Sprintf("what is there can't be looked at: %v", err)
	}
	if l.Waits != "" {
		return l
	}
	var pass Passed
	pass.Report, pass.Err = Run(ctx, Options{From: []objstore.Backend{from}, To: to, Rows: m.cfg.Rows, Proves: true, Owed: true, Stands: stands})
	if l.Report = pass.Report; !pass.whole() {
		l.Through, l.Waits = 0, pass.why()
	}
	return l
}

// settled is up to where from, the store that the fleet keeps itself, holds whole objects of the company's that no row will name if none
// does yet, and 0 with what there is besides.
//
// WHAT ISN'T THE COMPANY'S GOES ONLY WITH WHOEVER PUT IT THERE. It is asked for by its name, since a listing hands on what somebody
// else deleted too, as an object of no bytes: nobody could take that out, and it goes with the rest.
//
// NO UPLOAD MAY BE UNDER WAY THERE, or some of one would be taken away. An object is stored in pieces, and the message that names it
// comes last: if the first pieces went and the rest came afterwards, it would be listed like a whole one, and a move back into the
// store would go by that. AN OBJECT IS ONE UNTIL IT IS AS OLD as [Config.Ends] says: a node that heard of none of this may have put it
// there, and find that files go there again when it asks whether it may name it. What began longer ago never ends, and goes with
// the rest.
func (m *Mover) settled(ctx context.Context, from, to objstore.Backend) (through uint64, waits string, err error) {
	before, err := m.cfg.Own.State(ctx, false)
	if err != nil {
		return 0, "", err
	}
	at, err := from.Clock(ctx)
	if err != nil {
		return 0, "", err
	}
	ours := func(name string) bool { return strings.HasPrefix(name, objstore.Namespace) }
	under, unread, ended := 0, 0, []string(nil)
	err = from.Pending(ctx, func(u objstore.Pending) error {
		switch {
		case at.Sub(u.Started) < m.cfg.Ends:
			under++
		case u.Unreadable:
			unread++
		case ours(u.Name):
			ended = append(ended, u.Name)
		}
		return nil
	})
	if err != nil {
		return 0, "", fmt.Errorf("list the uploads into it: %w", err)
	}
	var others Objects
	var hollow []string
	err = from.List(ctx, func(i objstore.Info) error {
		switch {
		case !ours(i.Name) && i.Size > 0:
			others.add(Object{Name: i.Name})
		case !ours(i.Name):
			hollow = append(hollow, i.Name)
		case at.Sub(i.Written) < m.cfg.Ends:
			under++
		}
		return nil
	})
	if err != nil {
		return 0, "", fmt.Errorf("list it: %w", err)
	}
	for _, name := range hollow {
		switch _, err = from.Stat(ctx, name); {
		case errors.Is(err, objstore.ErrNotFound):
		case err == nil, errors.Is(err, objstore.ErrCorrupt):
			others.add(Object{Name: name})
		default:
			return 0, "", fmt.Errorf("ask for %q there: %w", name, err)
		}
	}
	only, err := m.onlyPieces(ctx, ended, to)
	if err != nil {
		return 0, "", err
	}
	after, err := m.cfg.Own.State(ctx, false)
	switch {
	case err != nil:
		return 0, "", err
	case others.Count > 0:
		return 0, fmt.Sprintf("somebody has to take out first what isn't the company's: %s", others.said()), nil
	case only.Count > 0:
		return 0, fmt.Sprintf("pieces there may be all that is left of %s: upload again what the company needs, and delete the rest", only.said()), nil
	case unread > 0:
		return 0, fmt.Sprintf("only a newer build can read what %s left there", words.Count(unread, "upload", "uploads")), nil
	case under > 0:
		return 0, words.Count(under, "upload into it hasn't", "uploads into it haven't") + " ended yet", nil
	case after.Last != before.Last:
		return 0, "something is still being put there", nil
	}
	return before.Last, "", nil
}

// onlyPieces is which of names a row names and to doesn't hold as it says. There are pieces of each in the store that is to be
// emptied and nothing that names them, as where that was lost of a file.
func (m *Mover) onlyPieces(ctx context.Context, names []string, to objstore.Backend) (Objects, error) {
	var only Objects
	for some := range slices.Chunk(names, objstore.WalkPage) {
		keys := keysOf(some)
		rows, whole, err := m.cfg.Rows.Named(ctx, keys, true)
		if err == nil && !whole {
			err = errMayBeOwed
		}
		if err != nil {
			return only, fmt.Errorf("read which files the pieces there are of: %w", err)
		}
		for _, key := range keys {
			row, named := rows[key]
			if !named {
				continue
			}
			held, unheld := to.Stat(ctx, key.Name())
			switch {
			case errors.Is(unheld, objstore.ErrNotFound), unheld == nil && !fits(held, row.Object.Size, row.Object.Hash):
				only.add(Object{Name: key.Name(), NamedBy: row.NamedBy})
			case unheld != nil:
				return only, fmt.Errorf("ask for a file that there are pieces of where it went: %w", unheld)
			}
		}
	}
	return only, nil
}
