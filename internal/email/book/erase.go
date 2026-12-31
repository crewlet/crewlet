package book

import (
	"bytes"
	"errors"
	"slices"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/period"
)

// Picks is whether f names r. What is not set in f leaves nothing out, so the empty one
// names every row.
func Picks(v View, f email.Filter, r Row) bool {
	return (f.ID == uuid.Nil || r.ID == f.ID) &&
		(f.Thread == uuid.Nil || r.Thread == f.Thread) &&
		(f.Agent == "" || r.Keys.Agent == f.Agent) &&
		(f.Ref == "" || r.Keys.Ref == f.Ref) &&
		(f.Address.IsZero() || r.Keys.Address == keyOf(v, ColumnAddress, f.Address.Key())) &&
		(len(f.States) == 0 || slices.Contains(f.States, r.State)) &&
		(len(f.Kinds) == 0 || slices.Contains(f.Kinds, r.Kind)) &&
		(f.Before.IsZero() || r.At.Before(f.Before) || r.At.Equal(f.Before) && bytes.Compare(r.ID[:], f.BeforeID[:]) < 0)
}

// namesNothing is whether f leaves no row out. It asks each field what [Picks] asks it: a list
// that is there and empty, or a zero time of another zone, names nothing either.
func namesNothing(f email.Filter) bool {
	return f.ID == uuid.Nil && f.Thread == uuid.Nil && f.Agent == "" && f.Ref == "" && f.Address.IsZero() &&
		len(f.States) == 0 && len(f.Kinds) == 0 && f.Before.IsZero()
}

// ErrNoFilter is a deletion that names nothing, which would delete everything. Whoever
// wants that says so with a time.
var ErrNoFilter = errors.New("say which emails to delete: an address, an agent, or everything older than a time")

// Delete is what becomes of rows that f named, any number of them at a time. They are
// deleted with their bodies, whatever state they are in: a step that is under way finds no
// row and ends. What was used up of a budget stays used up.
//
// Where f names an agent and nothing else, the agent has gone. An email of its that is
// still on its way then goes on without it, and one whose writer waits for a word gets it.
// Each is deleted once it is at rest, and until then nobody finds it by the agent, whose
// handle may be another's by now.
//
// IT IS HELD TO NO LIMIT, so whoever has a right to be forgotten is, whatever a company has
// done to its settings and also where nobody can say how much room there is.
func Delete(v View, f email.Filter, rows []Row) (Change, error) {
	if namesNothing(f) {
		return Change{}, ErrNoFilter
	}
	d, but := begin(v, Limits{}, VerbDelete), f
	but.Agent = ""
	gone := namesNothing(but)
	for _, r := range rows {
		if !gone || r.AtRest() || !d.goesOn(&r) {
			if err := d.drop(r, r.State); err != nil {
				return Change{}, err
			}
			continue
		}
		r.Keys.Agent = ""
		if err := d.step(&r, r.State); err != nil {
			return Change{}, err
		}
	}
	if gone {
		if err := d.forget(f.Agent); err != nil {
			return Change{}, err
		}
	}
	return d.change(), nil
}

// goesOn is whether r still has something to do for somebody else than its agent.
func (d *decision) goesOn(r *Row) bool {
	if r.Holds() {
		// Nobody is left to be woken with it, so the next thing is the fixed sentence. One that was put
		// off for its answer stays so.
		if r.Due.Before(r.AnswerBy) {
			r.Due = r.AnswerBy
		}
		return true
	}
	return r.State == email.StateChecking || r.State == email.StateWaiting
}

// forget takes the numbers of an agent out of the book.
func (d *decision) forget(agent string) error {
	names := []string{CounterFirst}
	for _, s := range Shares() {
		names = append(names, s.Named(CounterReceived), s.Named(CounterSent))
	}
	for _, name := range names {
		c := counter{scopeOf(agent), name}
		counts, err := d.of(c)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(counts, func(k Count) bool { return k.Used != 0 }) {
			continue // asked once more, the book has nothing to write
		}
		none := slices.Clone(counts)
		for i := range none {
			none[i].Used = 0
		}
		d.set(c, none)
	}
	return nil
}

// Used is how much of each limit is used up that a company sets, in the windows that are
// open now: the whole company's first, the space for files at its end, then each agent's. Behind
// every limit there are the shares of it.
func Used(v View, l Limits) ([]email.Used, error) {
	d, err := decide(v, l, "")
	if err != nil {
		return nil, err
	}
	sent, slow, err := d.sentCaps()
	if err != nil {
		return nil, err
	}
	held, err := v.Held()
	if err != nil {
		return nil, err
	}
	var out []email.Used
	add := func(agent string, received, sent coord.Caps, held []Places) error {
		for _, b := range []budget{{counter: counter{name: CounterReceived}, caps: received},
			{counter: counter{name: CounterSent}, caps: sent, held: held}} {
			for _, s := range Shares() {
				name, places := s.Named(b.name), s.among(b.held)
				t, err := d.tally(counter{scopeOf(agent), name})
				if err != nil {
					return err
				}
				usage := t.Usage(scopeOf(agent), l.Windows)
				for _, p := range period.Periods {
					if ceiling, capped := s.Caps(b.caps)[p]; capped {
						in, room := usage.In(p), l.fits(name, t, places, coord.Caps{p: ceiling})
						out = append(out, email.Used{Agent: agent, Counter: name, Period: string(p), Used: in.Used, Held: places,
							Ceiling: ceiling, Until: in.Window.End, May: room.May, Opens: room.Until,
							Slow: slow && agent == "" && b.name == CounterSent && p == period.Day})
					}
				}
			}
		}
		return nil
	}
	if err := add("", l.Received, sent, held); err != nil {
		return nil, err
	}
	for _, s := range Shares() {
		name, ceiling := s.Named(CounterBytes), s.Of(l.Space)
		total, err := d.total(counter{coord.OrgScope, name})
		if err != nil {
			return nil, err
		}
		out = append(out, email.Used{Counter: name, Used: int(total), Ceiling: int(ceiling), May: stores(name, total+1, ceiling).May})
	}
	for _, agent := range l.Agents() {
		received, sent := l.Agent(agent)
		if err := add(agent, received, sent, heldBy(held, agent)); err != nil {
			return nil, err
		}
	}
	return out, nil
}
