package ask

import (
	"encoding/json"
	"fmt"
	"slices"
	"sync"

	"github.com/crewlet/crewlet/internal/module/host/protocol"
)

// The bounds of what a program may have remembered for one connection: a cursor,
// a list of zones, a role's id. A node holds a hundred modules' at the most, and what
// is larger is asked for again.
const (
	maxKeys  = 256
	maxKey   = 200
	maxValue = 64 << 10
	maxState = 1 << 20
)

// state is what a program has the engine remember for it: in this node's memory, for
// as long as the connection is to the same package. Nothing may rest on it, since
// another node has its own and a restart empties it.
//
// WHAT WAS LEARNT WITH OTHER CREDENTIALS IS FORGOTTEN. A program is told that there is a
// key and never which, so it could not know that another account's is in its place.
type state struct {
	mu    sync.Mutex
	with  uint64 // what the company had given when it was learnt ([Question].with)
	of    map[string]json.RawMessage
	bytes int
}

func (s *state) read(with uint64, key string) json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.with != with {
		return nil
	}
	return slices.Clone(s.of[key])
}

// write remembers value under key, or forgets key where value is null.
func (s *state) write(with uint64, key string, value json.RawMessage) error {
	if key == "" || len(key) > maxKey {
		return protocol.Refusal(fmt.Sprintf("a key has between 1 and %d characters", maxKey))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.with != with {
		s.with, s.of, s.bytes = with, nil, 0
	}
	was, there := s.of[key]
	size := s.bytes - len(was)
	if string(value) == "null" {
		delete(s.of, key)
		s.bytes = size
		return nil
	}
	switch {
	case len(value) > maxValue:
		return protocol.Refusal(fmt.Sprintf("a value has at most %d KB", maxValue>>10))
	case !there && len(s.of) == maxKeys:
		return protocol.Refusal(fmt.Sprintf("the connection has %d keys already, which is the most", maxKeys))
	case size+len(value) > maxState:
		return protocol.Refusal(fmt.Sprintf("the connection's values come to more than %d KB with this one", maxState>>10))
	}
	if s.of == nil {
		s.of = map[string]json.RawMessage{}
	}
	s.of[key], s.bytes = slices.Clone(value), size+len(value)
	return nil
}
