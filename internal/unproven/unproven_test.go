package unproven_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/unproven"
)

// conn is a connection that only remembers that it was closed.
type conn struct{ closed bool }

func (c *conn) Close() error {
	c.closed = true
	return nil
}

func TestTheNextOneTakesTheOldestsPlace(t *testing.T) {
	t.Parallel()
	u := unproven.New(2)
	first, second, third := &conn{}, &conn{}, &conn{}
	u.Take(first)
	u.Take(second)
	if first.closed || second.closed {
		t.Fatal("a connection was closed while there was room")
	}
	u.Take(third)
	if !first.closed || second.closed || third.closed {
		t.Errorf("closed: the oldest %v, the next %v, the newest %v; want the oldest alone",
			first.closed, second.closed, third.closed)
	}
	if n := u.Len(); n != 2 {
		t.Errorf("%d are held, want 2", n)
	}
}

func TestOneThatHasProvenItselfIsNeverClosed(t *testing.T) {
	t.Parallel()
	u := unproven.New(1)
	proven := &conn{}
	u.Take(proven)
	u.Leave(proven)
	u.Leave(proven)
	if n := u.Len(); n != 0 {
		t.Errorf("%d are held, want none", n)
	}
	u.Take(&conn{})
	u.Take(&conn{})
	if proven.closed {
		t.Error("a connection that had left was closed for the room of a later one")
	}
}
