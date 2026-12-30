package move

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objstore/whereabouts"
	"github.com/crewlet/crewlet/internal/words"
)

// Again is how long after a pass that left something behind the next one begins.
//
// TEN MINUTES: a store that didn't answer gets two more tries before a setting that waits calls somebody (half an hour,
// `fleet_setting_waits`), and whoever brought a damaged file back sees the move go on while they still look.
const Again = 10 * time.Minute

// namesSaid is how many nodes a sentence names before it counts the rest.
const namesSaid = 3

// Look is what [Next] goes by.
type Look struct {
	// Record is where the files are, as it was just read, and Wish the store that they are to be in.
	Record coord.ObjectBackends
	Wish   coord.ObjectBackend

	// Without names each store that somebody gave up: what no other has is lost with it.
	Without []string

	// Name says which store an entry is, as [whereabouts.Config] has it.
	Name func(coord.ObjectBackend) (string, error)

	// Nodes is each node that runs.
	Nodes []Node

	// Hinders is what keeps new files from going into Wish besides, in a sentence's words, "" for nothing.
	Hinders string

	// Passed is the last pass that ended, nil for none.
	Passed *Passed

	Now time.Time
}

// Node is one that runs, and what it last said of itself, nil for nothing.
type Node struct {
	Name string
	Says *whereabouts.State
}

// Passed is a pass that ended.
type Passed struct {
	// Version is that of the record, as it was read before the pass began.
	Version uint64

	// Report is what it found, and Err what ended it before it had tried every object ([Run]).
	Report Report
	Err    error
	Ended  time.Time
}

// Step is what comes next: a write of the record or a pass, or neither while there is nothing to do but to wait. It is empty
// once the files are where they are to be and every node that runs reaches them there as it is to.
type Step struct {
	// Write is the record to write, at the version that it was read at, nil for none.
	Write *coord.ObjectBackends

	// Pass is whether a pass is to be under way from Also into In, as the record stands.
	Pass bool

	// Waits is what the files don't go on without, "" for nothing, and GoesBy whether that is over by itself before long, so
	// that nobody has to see to it.
	Waits  string
	GoesBy bool
}

// Next is what comes next of the move that l is a look at. It goes by nothing else, so it doesn't matter who looks, nor
// what became of whoever did before.
func Next(l Look) (Step, error) {
	wish, err := l.Name(l.Wish)
	switch {
	case err != nil:
		return Step{}, fmt.Errorf("objstore/move: read which object store the files are to go into: %w", err)
	case len(l.Nodes) == 0:
		return Step{}, errors.New("objstore/move: nobody says which nodes run")
	}
	r, named := l.Record, l.Record.Named()
	at := slices.IndexFunc(named, func(b coord.ObjectBackend) bool { return l.called(b) == wish })
	switch {
	case at >= 0 && !named[at].Same(l.Wish):
		// THE SAME STORE, REACHED IN ANOTHER WAY, which each node tries before anything goes by it.
		return write(reached(r, at, l.Wish))
	case at == 0 && r.Next != nil:
		// THEY STAY after all: nothing went into the next one.
		r.Next = nil
		return write(r)
	case at < 0 && (r.Next != nil || len(named) < coord.MaxObjectBackends):
		r.Next = &l.Wish
		return write(r)
	case at > 0:
		waits := cmp.Or(l.unopened(wish), l.Hinders)
		if waits == "" {
			return write(turned(r, at))
		}
		// WHAT IS UNDER WAY GOES ON until then, or two stores would be needed for as long as one node can't open a third.
		step := l.empty()
		step.Waits, step.GoesBy = waits, false
		return step, nil
	}
	step := l.empty()
	switch {
	case step.Waits != "":
	case at < 0:
		step.Waits, step.GoesBy = fmt.Sprintf("the files are in as many object stores as they may be, and all go into %s first",
			l.called(r.In)), true
	case len(r.Also) == 0:
		// WHO SAYS NOTHING YET HAS JUST STARTED, and doesn't without the store that the files are in.
		l.Nodes = slices.DeleteFunc(slices.Clone(l.Nodes), func(n Node) bool { return n.Says == nil })
		step.Waits = l.unopened(wish)
	}
	return step, nil
}

// turns reports whether new files go elsewhere by s than they do by r.
func (s Step) turns(l Look) bool {
	return s.Write != nil && l.called(s.Write.In) != l.called(l.Record.In)
}

func write(r coord.ObjectBackends) (Step, error) { return Step{Write: &r}, nil }

// reached is r with the store that it names at at reached as is says.
func reached(r coord.ObjectBackends, at int, is coord.ObjectBackend) coord.ObjectBackends {
	named := r.Named()
	named[at].Settings, named[at].Told = is.Settings, is.Told
	r.In, r.Also = named[0], named[1:1+len(r.Also)]
	if r.Next != nil {
		r.Next = &named[len(named)-1]
	}
	return r
}

// turned is r with new files going into the store that it names at at, and none into any other from then on.
func turned(r coord.ObjectBackends, at int) coord.ObjectBackends {
	named := r.Named()
	if last := len(named) - 1; r.Next != nil && at != last {
		named = named[:last]
	}
	r.In = named[at]
	r.Also, r.Next, r.Closed = slices.Delete(named, at, at+1), nil, false
	return r
}

// empty is what comes next for the files to be in none but the store that new ones go into.
func (l Look) empty() Step {
	r, last := l.Record, l.Passed
	if last != nil && last.Version != r.Version {
		last = nil
	}
	switch {
	case len(r.Also) == 0:
		return Step{}
	case !r.Closed:
		// CLOSED AS SOON AS NOBODY WOULD HAVE TO PUT A FILE AGAIN FOR IT, whatever was copied by then: one pass that begins
		// afterwards is all there needs to be. Until then one goes on ahead.
		waits, goesBy := l.late()
		if waits == "" {
			r.Closed = true
			return Step{Write: &r}
		}
		return Step{Pass: last == nil, Waits: waits, GoesBy: goesBy}
	case last == nil:
		return Step{Pass: true}
	case last.Err == nil && last.Report.Done() && last.Report.Proven:
		r.Also, r.Closed = nil, false
		return Step{Write: &r}
	}
	// GIVEN UP is a store that was tried, so that nothing is lost with it that it would have given back.
	stay := slices.DeleteFunc(slices.Clone(r.Also), func(b coord.ObjectBackend) bool { return slices.Contains(l.Without, l.called(b)) })
	if len(stay) < len(r.Also) {
		r.Also, r.Closed = stay, len(stay) > 0
		return Step{Write: &r}
	}
	return Step{Pass: !l.Now.Before(last.Ended.Add(Again)), Waits: last.why()}
}

// called is which store b is, and all that the record says of it where this build can't read that.
func (l Look) called(b coord.ObjectBackend) string {
	name, err := l.Name(b)
	if err != nil {
		return string(b.Settings)
	}
	return name
}

// hears is each node that goes by the record as it stands, and the names of the others.
func (l Look) hears() (hear []Node, others []words.Said) {
	for _, n := range l.Nodes {
		if n.Says != nil && n.Says.Version == l.Record.Version {
			hear = append(hear, n)
			continue
		}
		others = append(others, words.Said(n.Name))
	}
	return hear, others
}

// unopened is what keeps new files from going into the store called name, "" once every node that runs has it open.
func (l Look) unopened(name string) string {
	hear, others := l.hears()
	var cant []words.Said
	var why error
	for _, n := range hear {
		if i := slices.IndexFunc(n.Says.Unopened, func(u whereabouts.Unopened) bool { return u.Name == name }); i >= 0 {
			cant = append(cant, words.Said(n.Name))
			why = n.Says.Unopened[i].Why
		}
	}
	switch {
	case len(cant) > 0:
		return fmt.Sprintf("%s can't use %s: %v", words.AndMore(cant, namesSaid), name, why)
	case len(others) > 0:
		return fmt.Sprintf("whether %s can use %s isn't known yet", words.AndMore(others, namesSaid), name)
	}
	return ""
}

// late is what may still put a file into a store that is being left, "" for nothing, and whether that is over by itself
// ([Step.GoesBy]). Such a file would have to be put again.
func (l Look) late() (waits string, goesBy bool) {
	hear, others := l.hears()
	puts, signed := 0, false
	for _, n := range hear {
		puts += n.Says.Puts
		signed = signed || n.Says.Signed.After(l.Now)
	}
	switch {
	case len(others) > 0:
		return fmt.Sprintf("whether %s still puts files where they were isn't known yet", words.AndMore(others, namesSaid)), false
	case puts > 0:
		return words.Count(puts, "upload is", "uploads are") + " still going where the files were", true
	case signed:
		return "a browser may still upload a file where they were, for an hour at most", true
	}
	return "", false
}

// why is what kept the pass from bringing everything.
func (p Passed) why() string {
	damaged, failed := p.Report.Damaged, p.Report.Failed
	switch {
	case p.Err != nil:
		return fmt.Sprintf("the files can't be copied: %v", p.Err)
	case damaged.Count > 0:
		return fmt.Sprintf("no object store gives %s back whole: restore from a backup or upload again what the company needs, and "+
			"delete the rest", damaged.said())
	case failed.Count == 0:
		return "whether every file is there can't be told: " + p.Report.Unread
	}
	return fmt.Sprintf("%s couldn't be copied: %v", failed.said(), failed.First[0].Why)
}

// said names the first of them, and says how many more there are.
func (o Objects) said() string {
	first := o.First[0].Name
	if by := o.First[0].NamedBy; by != "" {
		first = by // The file whose bytes it is, which somebody can look for.
	}
	if o.Count == 1 {
		return strconv.Quote(first)
	}
	return fmt.Sprintf("%q and %s", first, words.Count(o.Count-1, "more file", "more files"))
}
