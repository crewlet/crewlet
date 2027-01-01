package emaildomain

import (
	"cmp"
	"context"
	"math"
	"slices"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/statelog"
)

const (
	// ListMost is the most emails one list shows: a screen of them many times over. Where their
	// words are long it shows fewer, as many as one answer between two nodes may hold
	// ([statelog.RowsOf]).
	ListMost = 500

	// deleteMost is the most emails one record deletes. Of an agent that has gone, those
	// that are still on their way go on without it, each a step of its own, and so many of
	// the longest fit a record ([MaxRecordBytes]).
	deleteMost = 200
)

// List is the emails that f names, the newest first or the largest, [ListMost] at most, and
// whether there are more behind the last of them. The next ones begin there
// ([email.Filter.BeforeID]).
//
// IT ASKS FOR NO LIMITS, since it shows none of them: how large the file store is, and whether the
// log lost records, each wait for an answer of their own. Of all a decision asks for it needs the clock.
func (l *Log) List(ctx context.Context, f email.Filter) (shown []email.Message, more bool, err error) {
	if f.UpToDate {
		if err = l.catchUp(ctx); err != nil {
			return nil, false, err
		}
	}
	now, err := l.clock(ctx)
	if err != nil {
		return nil, false, err
	}
	err = l.read(ctx, asItStands, func(v *view) error {
		rows, unread := v.named(f, ListMost+1)
		held := statelog.RowsOf(ctx)
		for _, r := range rows {
			m := book.Show(now, r)
			if more = len(shown) == ListMost || !held.TakeEncoded(m); more {
				break
			}
			shown = append(shown, m)
		}
		return unread
	})
	return shown, more, err
}

// Delete deletes the first emails that f names, in one record, and says how many went and
// whether there may be more ([Decided]).
//
// ON ROWS THAT HOLD THE WHOLE LOG: whoever is told that an address was erased is told of
// the email too that another server took a moment ago. One that goes on behind a call before
// is asked on rows that hold that one's record, and so all from before it.
func (l *Log) Delete(ctx context.Context, f email.Filter, goesOn bool) (Decided, error) {
	if !goesOn {
		if err := l.catchUp(ctx); err != nil {
			return Decided{}, err
		}
	}
	var named, dropped int
	at, err := l.decide(ctx, book.VerbDelete, nil, func(v book.View, _ book.Limits) (book.Change, error) {
		rows, err := v.(*view).named(f, deleteMost)
		if err != nil {
			return book.Change{}, err
		}
		change, err := book.Delete(v, f, rows)
		named, dropped = len(rows), len(change.Gone)
		return change, err
	})
	if err != nil {
		return Decided{}, err
	}
	return Decided{Gone: dropped, More: !at.IsZero() && named == deleteMost, At: at}, nil
}

// The statements that find what a filter names. Each begins with the one place that has the
// fewest others ([book.Where]) and holds the rows there to the rest of the filter.
const (
	restOfFilter = ` AND (? = '' OR id = ?) AND (? = '' OR thread = ?) AND (? = '' OR ref = ?)
		AND (? = '' OR address_key = ?) AND (? = '' OR agent_key = ?) AND at <= ? AND (at < ? OR id < ?)
		AND (? = '[]' OR state IN (SELECT value FROM json_each(?))) AND (? = '[]' OR kind IN (SELECT value FROM json_each(?)))`
	newestFirst  = ` ORDER BY at DESC, id DESC LIMIT ?`
	largestFirst = ` ORDER BY size DESC, at DESC, id DESC LIMIT ?`

	newestOfAll   = `INDEXED BY email_messages_at_idx WHERE at >= 0`
	newestInState = `INDEXED BY email_messages_state_idx WHERE state = ?`
	largestOfAll  = `INDEXED BY email_messages_size_idx WHERE size != 0`
)

// named is the emails f names, the newest first or the largest, most of them at most.
func (v *view) named(f email.Filter, most int) ([]book.Row, error) {
	states, err := list(f.States)
	if err != nil {
		return nil, err
	}
	kinds, err := list(f.Kinds)
	if err != nil {
		return nil, err
	}
	before := int64(math.MaxInt64)
	if !f.Before.IsZero() {
		before = micros(f.Before)
	}
	column, key := book.Where(v, f)
	rest := func(lead ...any) []any {
		address := ""
		if !f.Address.IsZero() {
			_, address = book.Where(v, email.Filter{Address: f.Address})
		}
		for _, term := range []string{idText(f.ID), idText(f.Thread), f.Ref, address, f.Agent} {
			lead = append(lead, term, term)
		}
		return append(lead, before, before, idText(f.BeforeID), states, states, kinds, kinds, most)
	}
	switch {
	case f.Largest && (column == "" || column == book.ColumnAgent):
		return v.query(selectRows+largestOfAll+restOfFilter+largestFirst, rest()...)
	case f.Largest:
		return v.query(selectRows+at(column)+restOfFilter+largestFirst, rest(key)...)
	case column != "":
		return v.query(selectRows+at(column)+restOfFilter+newestFirst, rest(key)...)
	case len(f.States) == 0, len(f.States) > len(email.States)/2:
		// MOST STATES are nearly every email there is, so they are read by time and the few others
		// passed over: 10,000 of 40,000 in ten states take a second that way, and ten by the next.
		return v.query(selectRows+newestOfAll+restOfFilter+newestFirst, rest()...)
	}
	// A FEW STATES are read one after another, each in its order, and laid together: asked for
	// at once, all of theirs would be sorted for the few that are shown.
	var rows []book.Row
	for _, state := range f.States {
		its, err := v.query(selectRows+newestInState+restOfFilter+newestFirst, rest(string(state))...)
		if err != nil {
			return nil, err
		}
		rows = append(rows, its...)
	}
	slices.SortFunc(rows, func(a, b book.Row) int {
		return cmp.Or(b.At.Compare(a.At), cmp.Compare(b.ID.String(), a.ID.String()))
	})
	return rows[:min(most, len(rows))], nil
}
