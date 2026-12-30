package move

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/objstore"
)

// others is whether b holds files that aren't c's.
func (c *company) others(b objstore.Backend) (bool, error) {
	c.t.Helper()
	held, err := Holds(c.t.Context(), b)
	if err != nil {
		c.t.Fatal(err)
	}
	return Others(c.t.Context(), held, c.rows)
}

// FILES THAT NONE OF THE COMPANY'S ROWS NAME ARE SOMEBODY ELSE'S, in a store that none of its own went into yet: one that a row names makes the
// store the company's, whatever else is in it. Whoever can't tell says so. What the collector leaves alone as well, for its name or for want of a
// date, is nobody's concern.
//
// Mutations: go by the rows as this node has them; count what no key is the name of; take a store for the company's own where a row couldn't be
// read, or for somebody else's; have rows asked where there is nothing to ask of.
func TestWhoseFilesAStoreHolds(t *testing.T) {
	t.Parallel()
	errRows := errors.New("no database")
	for name, tc := range map[string]struct {
		holds  func(c *company)
		others bool
		why    string // what there is no answer for, "" where there is one
	}{
		"nothing":                       {holds: func(c *company) { c.rows.fails = errRows }},
		"files that no row names":       {holds: func(c *company) { c.stray("one"); c.stray("another") }, others: true},
		"one that a row names":          {holds: func(c *company) { c.stray("one"); c.file("ENG/plan.md", "a plan"); c.stray("another") }},
		"what isn't named as a file is": {holds: func(c *company) { c.hold(c.at, "files/README", "x"); c.hold(c.at, "probe/1", "x") }},
		"a file without a date":         {holds: func(c *company) { c.at.undated = map[string]bool{c.stray("one"): true} }},
		"one of two without a date": {others: true, holds: func(c *company) {
			c.at.undated = map[string]bool{c.stray("one"): true}
			c.stray("another")
		}},
		"one whose row this node hasn't got yet": {holds: func(c *company) {
			key, err := objstore.KeyOfName(c.file("ENG/plan.md", "a plan"))
			if err != nil {
				c.t.Fatal(err)
			}
			c.rows.unseen[key] = true
		}},
		"files that no row names that can be read": {why: "can't read every row", holds: func(c *company) {
			c.stray("one")
			c.rows.broken = true
		}},
		"one that a row names beside some that can't be read": {holds: func(c *company) {
			c.file("ENG/plan.md", "a plan")
			c.rows.broken = true
		}},
		"files, and no rows to go by": {why: errRows.Error(), holds: func(c *company) {
			c.stray("one")
			c.rows.fails = errRows
		}},
	} {
		c := newCompany(t)
		tc.holds(c)
		for kind, b := range map[string]objstore.Backend{"": c.at, ", which lists all or nothing": listsWhole{c.at}} {
			others, err := c.others(b)
			if others != tc.others || (err != nil) != (tc.why != "") || err != nil && !strings.Contains(err.Error(), tc.why) {
				t.Errorf("a store%s with %s holds another company's: %v, %v; want %v, %q", kind, name, others, err, tc.others, tc.why)
			}
		}
	}
}

// NO MORE OF A STORE'S FILES ARE HELD THAN ONE QUESTION OF THE ROWS TAKES, however many there are: the first of them by name, from a store that
// keeps an order, one that says that it does and doesn't, and one that lists all or nothing. The first alone is asked for no more than that, nor
// for what else stands in the bucket before them.
//
// Mutations: hold all of them, or whichever come first; list to the end where there is an order, or from where the bucket begins.
func TestTheFirstFilesOfAStoreStandForTheRest(t *testing.T) {
	t.Parallel()
	const files = objstore.WalkPage + 100
	c := newCompany(t)
	for i := range 20 {
		c.hold(c.at, fmt.Sprintf("backups/%d", i), "something else's")
	}
	var want []string
	for i := range files {
		if name := c.stray(fmt.Sprint(i)); i < objstore.WalkPage {
			want = append(want, name)
		}
	}
	for kind, b := range map[string]func() objstore.Backend{
		"in order":       func() objstore.Backend { return c.at },
		"out of order":   func() objstore.Backend { c.at.reorder = slices.Reverse[[]objstore.Info]; return c.at },
		"all or nothing": func() objstore.Backend { return listsWhole{c.at} },
	} {
		c.at.reorder, c.at.listed = nil, 0
		store := b()
		held, err := Holds(t.Context(), store)
		var got []string
		for _, key := range held {
			got = append(got, key.Name())
		}
		if slices.Sort(got); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %d are held, %v; want the first %d", kind, len(got), err, len(want))
		}
		if kind == "in order" && c.at.listed > objstore.WalkPage+1 {
			t.Errorf("%d are listed for the first %d", c.at.listed, objstore.WalkPage)
		}
		if others, askErr := c.others(store); askErr != nil || !others {
			t.Errorf("%s: whether they are another company's: %v, %v", kind, others, askErr)
		}
	}
}

// refuses is a store that lists nothing for whoever asks.
type refuses struct {
	objstore.Backend
	why error
}

func (r refuses) List(context.Context, func(objstore.Info) error) error { return r.why }

// A STORE THAT GIVES NO LISTING HOLDS WHATEVER IT HOLDS: nobody takes it for an empty one.
//
// Mutations: take it for one.
func TestAStoreThatListsNothingIsNoEmptyOne(t *testing.T) {
	t.Parallel()
	why := errors.New("access denied")
	if held, err := Holds(t.Context(), refuses{newStore(), why}); !errors.Is(err, why) || held != nil {
		t.Errorf("it holds %v, %v", held, err)
	}
}
