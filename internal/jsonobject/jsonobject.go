// Package jsonobject changes one member of a JSON object and leaves the rest as it was written: a
// file another program owns holds more than is known here, so EVERY OTHER MEMBER KEEPS ITS BYTES
// AND ITS PLACE. Two ask: the note helper, of Claude Code's own files in a box (internal/notehelper),
// and the engine, of the state it keeps a seat's servers in (internal/sandbox/executor). It imports
// nothing outside the standard library, so the helper's builds stay small (as internal/repoconfig).
//
// A NAME GIVEN TWICE stays twice, and the last of the two is the one read and changed, as a
// JavaScript reader keeps it.
package jsonobject

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Member is one key of a JSON object and its value.
type Member struct {
	Key   string
	Value json.RawMessage
}

// Members is each member of the JSON object raw in order, duplicates kept; raw holding anything
// else, or more after it, is an error.
func Members(raw []byte) ([]Member, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, errors.Join(errors.New("not a JSON object"), err)
	}
	var members []Member
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := tok.(string)
		if !ok {
			return nil, errors.New("a JSON object's key is no string")
		}
		m := Member{Key: key}
		if err = dec.Decode(&m.Value); err != nil {
			return nil, err
		}
		members = append(members, m)
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more follows the JSON object")
	}
	return members, nil
}

// Last is the index of the last of members called key, the one a reader keeps, -1 for none.
func Last(members []Member, key string) int {
	at := -1
	for i, m := range members {
		if m.Key == key {
			at = i
		}
	}
	return at
}

// Object is the members of the object members hold under key, and its index there, -1 for none.
func Object(members []Member, key string) ([]Member, int, error) {
	at := Last(members, key)
	if at < 0 {
		return nil, at, nil
	}
	held, err := Members(members[at].Value)
	if err != nil {
		return nil, at, fmt.Errorf("its %q: %w", key, err)
	}
	return held, at, nil
}

// Set is members with the object of held under key, at its index at, or last where that is -1.
func Set(members []Member, at int, key string, held []Member) []Member {
	m := Member{Key: key, Value: Join(held)}
	if at < 0 {
		return append(members, m)
	}
	members[at] = m
	return members
}

// Join is the JSON object of members, each value as it was read.
func Join(members []Member) []byte {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range members {
		if i > 0 {
			b.WriteByte(',')
		}
		key, _ := json.Marshal(m.Key)
		b.Write(key)
		b.WriteByte(':')
		b.Write(m.Value)
	}
	b.WriteByte('}')
	return b.Bytes()
}
