package estate

import (
	"context"
	"sync"

	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// Session is THIS NODE's read-your-writes floor: the furthest position any
// write it made, or anything it was told to wait for, reached per log stream.
// Every request carries the floor on its operation's own domain's log, and
// whichever data node answers, this one included, waits to have applied it.
//
// It is the NODE's, shared by every seat on it: conservative, never short of a
// seat's own writes. A read this node answers ITSELF consults it too, since
// its seats may have written through another data node while this copy was
// out of service (package doc, "Read-your-writes: ONE floor table per node,
// consulted for local reads too").
type Session struct {
	mu sync.Mutex
	// highWater is the furthest position observed on each stream.
	highWater map[string]statelog.Position
	// seen is the furthest identity rows an answer about who may act came from
	// ([opSpec.decides]). Apart from highWater, which nothing lowers: a write is
	// this node's own, and an answer only somebody else's reading of the log.
	seen iamdomain.Through
}

// NewSession is an empty session: no write observed yet.
func NewSession() *Session {
	return &Session{highWater: map[string]statelog.Position{}}
}

// Observe raises the floor on at's stream to at, where at is further than
// what the session holds — every write result, local or remote, and every
// position a caller is told to wait for. A position with no stream or no
// sequence names nothing to wait for and is ignored. Nothing lowers a floor.
func (s *Session) Observe(at statelog.Position) {
	if s == nil || at.Stream == "" || at.Seq == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if held, ok := s.highWater[at.Stream]; !ok || at.Packed() > held.Packed() {
		s.highWater[at.Stream] = at
	}
}

// Await is [Session.Observe] in the shape the tool seams wait in: nothing is
// waited for HERE, since whichever data node answers the next read waits.
func (s *Session) Await(_ context.Context, at statelog.Position) error {
	s.Observe(at)
	return nil
}

// Floors is the session's floor on each of streams that has one, in the
// order streams names them.
func (s *Session) Floors(streams []string) []statelog.Position {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []statelog.Position
	for _, stream := range streams {
		if at, ok := s.highWater[stream]; ok {
			out = append(out, at)
		}
	}
	return out
}

// Saw raises what answers about who may act were read from to at, so none that
// comes later is from before one this node already gave. An answer arriving out of
// order raises nothing.
func (s *Session) Saw(at iamdomain.Through) {
	if s == nil || !at.Known() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.seen.Known() || at.Supersedes(s.seen) {
		s.seen = at
	}
}

// Seen is the rows the next answer about who may act must come from, or later ones,
// and unknown before the first.
func (s *Session) Seen() iamdomain.Through {
	if s == nil {
		return iamdomain.Through{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seen
}

// Lower takes what was seen down from a position past the log's end to that end
// ([reply.End]), ONLY WHILE IT IS STILL from: an answer heard meanwhile raised it to
// one the log holds. To the end and no further, which every node comes to hold.
func (s *Session) Lower(from, end iamdomain.Through) {
	if s == nil || !end.Known() || end.At.Generation != from.At.Generation || end.At.Seq > from.At.Seq {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen.At == from.At && s.seen.KeyedTo.Equal(from.KeyedTo) {
		s.seen = end
	}
}
