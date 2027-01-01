package emaildomain_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/emaildomain"
)

// What a company without keys is answered: one that never had an email, and one that lost a key.

// questions are all that n is asked without a decision, each by what it is.
func questions(t testing.TB, n *node) map[string]func() (any, error) {
	list := func(f email.Filter) func() (any, error) {
		return func() (any, error) {
			shown, more, err := n.List(t.Context(), f)
			return []any{shown, more}, err
		}
	}
	return map[string]func() (any, error){
		"Look":     func() (any, error) { return n.Look(t.Context(), arrival(t, 9)) },
		"Returned": func() (any, error) { return n.Returned(t.Context(), address(t, "engine.x@agents.example.com")) },
		"Said": func() (any, error) {
			standing, said, err := n.rows.Said(t.Context(), uuid.Nil)
			return []any{standing, said}, err
		},
		"Due":                    func() (any, error) { return n.Due(t.Context(), email.Ripe{States: email.States, Most: 9}) },
		"Body":                   func() (any, error) { return n.Body(t.Context(), uuid.Nil) },
		"Used":                   func() (any, error) { return n.Used(t.Context()) },
		"WayIn":                  func() (any, error) { return n.WayIn(t.Context()) },
		"List":                   list(email.Filter{}),
		"List, of an address":    list(email.Filter{Address: address(t, theirAddress)}),
		"List, of an agent":      list(email.Filter{Agent: "maya", States: []email.State{email.StateHeld}}),
		"List, of the largest":   list(email.Filter{Largest: true}),
		"List, of all up to now": list(email.Filter{UpToDate: true}),
	}
}

// A QUESTION MAKES NO KEY. A company that never had an email has none, and is answered as one whose
// book is empty, at no record more: whoever only looks has a few seconds, and two keys take a busy
// node longer. The first email that is decided about has them made.
//
// Mutation: ask for made keys in Log.read, hand on that there are none, or have the whole log read
// in Log.withoutKeys whatever the node says of its rows; or decide with the keys as they are.
func TestAQuestionMakesNoKey(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	for name, ask := range questions(t, n) {
		n.noKeys.Store(false)
		n.barriers.Store(0)
		want, wantErr := ask()
		costs := n.barriers.Swap(0)
		n.noKeys.Store(true)
		got, err := ask()
		if !reflect.DeepEqual(got, want) || fmt.Sprint(err) != fmt.Sprint(wantErr) {
			t.Errorf("%s: a company without keys is answered %+v, %v; want %+v, %v, as from an empty book", name, got, err, want, wantErr)
		}
		if cost := n.barriers.Load(); cost != costs {
			t.Errorf("%s: it costs a company without keys %d records, want %d", name, cost, costs)
		}
	}
	if n.made.Load() != 0 || !n.noKeys.Load() {
		t.Errorf("the questions had the keys made %d times", n.made.Load())
	}
	first := n.accepted(t, 1)
	if n.made.Load() != 1 {
		t.Errorf("the first email had the keys made %d times, want once", n.made.Load())
	}
	if shown, _, err := n.List(t.Context(), email.Filter{}); err != nil || len(shown) != 1 || shown[0].ID != first {
		t.Errorf("after it the book shows %+v, %v", shown, err)
	}
}

// A COMPANY THAT LOST A KEY HEARS THAT, AND NEVER THAT THERE ARE NO EMAILS: whoever is told so puts
// the key back. A server hears it too whose rows are behind, and hold nothing of what the key had
// sealed: it asks for the whole log first.
//
// Mutation: pass over what the node says of its rows in Log.withoutKeys, or over what they hold.
func TestALostKeyIsNoEmptyBook(t *testing.T) {
	t.Parallel()
	a, b := pair(t)
	hears := b.hold()
	b.barrier.Store(&hears)
	b.lag.Store(1)
	a.accepted(t, 1)
	a.noKeys.Store(true)
	b.noKeys.Store(true)
	for name, ask := range questions(t, a) {
		if got, err := ask(); !errors.Is(err, emaildomain.ErrKeyDeleted) {
			t.Errorf("%s: without the key the server says %+v, %v, want that it was deleted", name, got, err)
		}
	}
	if shown, _, err := b.List(t.Context(), email.Filter{}); !errors.Is(err, emaildomain.ErrKeyDeleted) {
		t.Errorf("a server that is behind shows %+v, %v, want that the key was deleted", shown, err)
	}
	if got := b.barriers.Load(); got != 1 {
		t.Errorf("it asked for the whole log %d times, want once", got)
	}
	if a.made.Load()+b.made.Load() != 0 {
		t.Error("a key was made in the place of a lost one")
	}
}

// askedWith is n's log for questions alone, with the company's keys as keys says.
func askedWith(t testing.TB, n *node, keys emaildomain.KeySource) *emaildomain.Log {
	t.Helper()
	log, err := emaildomain.NewLog(emaildomain.Options{Publisher: n.publisher, Reader: n.reader, Keys: keys,
		MakeKeys: func(context.Context) (*emaildomain.Keys, error) { return nil, errors.New("a question makes none") },
		Clock:    func(context.Context) (time.Time, error) { return monday, nil },
		Limits:   func(context.Context) (book.Limits, error) { return atMonday(), nil },
		Room:     func(context.Context) (int64, error) { return 1 << 30, nil }})
	if err != nil {
		t.Fatal(err)
	}
	return log
}

// AN EMAIL THAT COMES WHILE SOMEBODY LOOKS FOR THE KEYS IS SHOWN. It is the first one, and had them
// made meanwhile: called a lost key it would send an administrator to the backup.
//
// Mutation: look for the keys once in Log.read.
func TestAnEmailThatComesWithTheKeysIsShown(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	n.noKeys.Store(true)
	var first uuid.UUID
	keys := testKeys(t)
	log := askedWith(t, n, func(context.Context) (*emaildomain.Keys, error) {
		if first != uuid.Nil {
			return keys, nil
		}
		//nolint:contextcheck // The email is another party's, under the test's context: never the ctx of whoever asks for the keys.
		first = n.accepted(t, 1)
		return nil, emaildomain.ErrNoKeys
	})
	if shown, _, err := log.List(t.Context(), email.Filter{}); err != nil || len(shown) != 1 || shown[0].ID != first {
		t.Errorf("the list shows %+v, %v, want the email that came", shown, err)
	}
}

// KEYS THAT CAN'T BE READ ARE NOT MISSING: whoever asks hears what stood in the way, and never that
// there are no emails, which nobody knows then.
//
// Mutation: take every failure of the keys in Log.read for ErrNoKeys.
func TestKeysThatCantBeReadAreNoEmptyBook(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	away := errors.New("the store of the keys is away")
	log := askedWith(t, n, func(context.Context) (*emaildomain.Keys, error) { return nil, away })
	if shown, _, err := log.List(t.Context(), email.Filter{}); !errors.Is(err, away) {
		t.Errorf("where the keys can't be read the list shows %+v, %v, want what stood in the way", shown, err)
	}
}
