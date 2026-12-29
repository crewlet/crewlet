package booktest

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// New is an empty book in memory. l is asked anew for every decision, and its Now is the
// clock of this book.
//
// It keeps rows and numbers behind one mutex, which is all that a store of the book has to
// do. What becomes of an email is decided by internal/email/book alone.
func New(l func() book.Limits) Book {
	return &twin{limits: l, rows: map[uuid.UUID]book.Row{}, bodies: map[uuid.UUID]email.Body{},
		counts: map[counter][]book.Count{}, blocked: map[string]string{}, moved: make(chan struct{})}
}

type twin struct {
	limits func() book.Limits

	mu      sync.Mutex
	rows    map[uuid.UUID]book.Row
	bodies  map[uuid.UUID]email.Body
	counts  map[counter][]book.Count // one for each period
	blocked map[string]string
	moved   chan struct{} // closed by the next change
}

type counter struct{ scope, name string }

// view is the twin while its mutex is held.
type view struct{ *twin }

// Key is not secret here, and nobody has to guess it.
func (v view) Key(text string) string { return "key of " + text }

func (v view) Rows(p book.Pick) ([]book.Row, error) {
	var rows []book.Row
	in := column(p)
	for _, r := range v.rows {
		//fixedwait:stated the clock of the book, which its caller sets
		if in(r) && (p.Since.IsZero() || !r.At.Before(p.Since)) && (len(p.Kinds) == 0 || slices.Contains(p.Kinds, r.Kind)) &&
			(len(p.States) == 0 || slices.Contains(p.States, r.State)) && (len(p.Whos) == 0 || slices.Contains(p.Whos, r.Party.Who)) {
			rows = append(rows, r)
		}
	}
	slices.SortFunc(rows, newest)
	if p.Most > 0 && len(rows) > p.Most {
		rows = rows[:p.Most]
	}
	return rows, nil
}

// column is whether a row has p's key in p's column. Ids are compared as they are, since
// there is a text to be made of each otherwise.
func column(p book.Pick) func(r book.Row) bool {
	id, err := uuid.Parse(p.Key)
	switch {
	case p.Key == "":
		return func(book.Row) bool { return false }
	case err != nil:
		return func(r book.Row) bool { return r.Key(p.Column) == p.Key }
	case p.Column == book.ColumnID:
		return func(r book.Row) bool { return r.ID == id }
	case p.Column == book.ColumnThread:
		return func(r book.Row) bool { return r.Thread == id }
	case p.Column == book.ColumnAnswers:
		return func(r book.Row) bool { return r.Answers == id }
	}
	return func(r book.Row) bool { return r.Key(p.Column) == p.Key }
}

// newest is the order of rows by their time, and by their id where that is equal, both
// falling. Ids in it stand as their texts would.
func newest(a, b book.Row) int {
	return cmp.Or(b.At.Compare(a.At), bytes.Compare(b.ID[:], a.ID[:])) //fixedwait:stated the clock of the book, which its caller sets
}

func (v view) Due(s book.Span) ([]book.Row, error) {
	var rows []book.Row
	for _, r := range v.rows {
		//fixedwait:stated the clock of the book, which its caller sets
		if !r.AtRest() && slices.Contains(s.States, r.State) && r.Due.After(s.After) && !r.Due.After(s.Until) {
			rows = append(rows, r)
		}
	}
	slices.SortFunc(rows, func(a, b book.Row) int {
		return cmp.Or(a.Due.Compare(b.Due), bytes.Compare(a.ID[:], b.ID[:])) //fixedwait:stated the clock of the book, which its caller sets
	})
	rows = rows[min(s.Skip, len(rows)):]
	return rows[:min(s.Most, len(rows))], nil
}

func (v view) Held(agent string) (company, its book.Places, err error) {
	for _, r := range v.rows {
		if !r.Holds() {
			continue
		}
		places := []*book.Places{&company}
		if r.Keys.Agent == agent {
			places = append(places, &its)
		}
		for _, p := range places {
			if p.All++; r.New {
				p.New++
			}
		}
	}
	return company, its, nil
}

func (v view) Counts(scope, name string) ([]book.Count, error) {
	return v.counts[counter{scope, name}], nil
}

func (v view) Blocked(address string) (string, error) { return v.blocked[address], nil }

// write puts a change into the book. bodies gives the body of each row that gets one.
func (v view) write(c book.Change, body email.Body) {
	if c.Empty() {
		return
	}
	for _, r := range c.Rows {
		v.rows[r.ID] = r
	}
	for _, id := range c.Files {
		v.bodies[id] = body
	}
	for _, k := range c.Counts {
		of := counter{k.Scope, k.Counter}
		others := slices.DeleteFunc(slices.Clone(v.counts[of]), func(o book.Count) bool { return o.Period == k.Period })
		v.counts[of] = append(others, k)
	}
	for _, b := range c.Blocks {
		v.blocked[b.Address] = b.Why
	}
	for _, id := range c.Gone {
		delete(v.rows, id)
		delete(v.bodies, id)
	}
	close(v.moved)
	v.moved = make(chan struct{})
}

func (b *twin) Look(_ context.Context, a email.Arrival) (email.Standing, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return book.Look(view{b}, b.limits(), a)
}

func (b *twin) Take(_ context.Context, a email.Arrival) (email.Standing, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, s, err := book.Take(view{b}, b.limits(), a)
	if err != nil {
		return email.Standing{}, err
	}
	if len(c.Files) > 0 && a.Original != nil {
		// The file is safe before the row is there, or the email is not taken.
		if n, err := io.Copy(io.Discard, a.Original); err != nil || n != a.Size {
			return email.Standing{}, fmt.Errorf("booktest: read the email: %d bytes of %d: %w", n, a.Size, cmp.Or(err, io.ErrUnexpectedEOF))
		}
	}
	view{b}.write(c, email.Body{Text: a.Copy})
	return s, nil
}

func (b *twin) Returned(_ context.Context, to mailtext.Address) (uuid.UUID, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return book.Returned(view{b}, to)
}

func (b *twin) Write(_ context.Context, d email.Draft) (email.Standing, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, s, err := book.Write(view{b}, b.limits(), d)
	if err == nil {
		view{b}.write(c, d.Body)
	}
	return s, err
}

func (b *twin) Await(ctx context.Context, id uuid.UUID) (email.Standing, error) {
	for {
		b.mu.Lock()
		r, found := b.rows[id]
		moved := b.moved
		b.mu.Unlock()
		if !found {
			return email.Standing{}, email.ErrLost
		}
		if s, said := book.Said(r); said {
			return s, nil
		}
		select {
		case <-moved:
		case <-ctx.Done():
			return email.Standing{}, ctx.Err()
		}
	}
}

// change is a verb that only changes the book. What it changes stands also where the step
// is not the caller's.
func (b *twin) change(decide func(v book.View, l book.Limits) (book.Change, error)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, err := decide(view{b}, b.limits())
	if err == nil || errors.Is(err, email.ErrLost) {
		view{b}.write(c, email.Body{})
	}
	return err
}

func (b *twin) Close(_ context.Context, id uuid.UUID, noMail bool) error {
	return b.change(func(v book.View, l book.Limits) (book.Change, error) { return book.Close(v, l, id, noMail) })
}

func (b *twin) Due(_ context.Context, r email.Ripe) ([]email.Message, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return book.Due(view{b}, b.limits(), r)
}

func (b *twin) Claim(_ context.Context, seen email.Message, by string) (m email.Message, err error) {
	err = b.change(func(v book.View, l book.Limits) (c book.Change, err error) {
		c, m, err = book.Claim(v, l, seen, by)
		return c, err
	})
	return m, err
}

func (b *twin) Ahead(_ context.Context, id uuid.UUID, by string) error {
	return b.change(func(v book.View, l book.Limits) (book.Change, error) { return book.Ahead(v, l, id, by) })
}

func (b *twin) End(_ context.Context, id uuid.UUID, by string, o email.Outcome) error {
	return b.change(func(v book.View, l book.Limits) (book.Change, error) { return book.End(v, l, id, by, o) })
}

func (b *twin) Body(_ context.Context, id uuid.UUID) (email.Body, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, found := b.rows[id]; !found {
		return email.Body{}, email.ErrLost
	}
	return b.bodies[id], nil
}

func (b *twin) List(_ context.Context, f email.Filter) (shown []email.Message, more bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	l := b.limits()
	rows := b.named(f)
	slices.SortFunc(rows, func(a, b book.Row) int {
		if f.Largest {
			return cmp.Or(cmp.Compare(b.Size, a.Size), newest(a, b))
		}
		return newest(a, b)
	})
	shown = make([]email.Message, len(rows))
	for i, r := range rows {
		shown[i] = book.Show(l, r)
	}
	return shown, false, nil
}

// named is the rows that f names, in any order.
func (b *twin) named(f email.Filter) []book.Row {
	var rows []book.Row
	for _, r := range b.rows {
		if book.Picks(view{b}, f, r) {
			rows = append(rows, r)
		}
	}
	return rows
}

func (b *twin) Used(context.Context) ([]email.Used, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return book.Used(view{b}, b.limits())
}

func (b *twin) WayIn(context.Context) (last time.Time, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, r := range b.rows {
		//fixedwait:stated the clock of the book, which its caller sets
		if r.SPF && r.At.After(last) {
			last = r.At
		}
	}
	return last, nil
}

func (b *twin) Delete(_ context.Context, f email.Filter) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, err := book.Delete(view{b}, f, b.named(f))
	if err == nil {
		view{b}.write(c, email.Body{})
	}
	return len(c.Gone), err
}
