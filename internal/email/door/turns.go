package door

import (
	"context"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
)

// topic is the conversation of a message, as far as the message itself says it. It misses one that
// goes on by two emails that name none in common, and what comes to another server. The book sees
// both, and has such a message read once more ([email.Joined]).
type topic struct {
	message [32]byte // the same for each copy of it
	writer  string
	ids     []string // its own, and those that it goes on from
}

func topicOf(a email.Arrival) topic {
	same, _ := book.Prints(a)
	return topic{message: same, writer: a.Writer.Address.Key(), ids: append([]string{a.MessageID}, a.Refers...)}
}

// goesOnWith is whether two messages of one writer are of one conversation. Nobody else holds his up by
// naming it. Copies of one message share a check, so they don't wait for each other.
func (t topic) goesOnWith(other topic) bool {
	return t.writer == other.writer && t.message != other.message && slices.ContainsFunc(t.ids, func(id string) bool {
		return id != "" && slices.Contains(other.ids, id)
	})
}

// turn waits until no other place has a message of the same conversation. This one is read with that
// one, so a word about it would be asked for in vain before that one is in the book. It is false where
// ctx ended first.
func (p *place) turn(ctx context.Context, t topic) bool {
	start := time.Now()
	defer func() { p.since = p.since.Add(time.Since(start)) }() // it waits for a model, which costs its network nothing
	for {
		before := p.crowd.before(p, t)
		if before == nil {
			return true
		}
		select {
		case <-before.left:
		case <-ctx.Done():
			return false
		}
	}
}

// before is a place whose message goes before that of p. Without one p has its turn, until it is left.
func (c *crowd) before(p *place, t topic) *place {
	c.mu.Lock()
	defer c.mu.Unlock()
	for other, has := range c.turns {
		if t.goesOnWith(has) {
			return other
		}
	}
	c.turns[p] = t
	return nil
}
