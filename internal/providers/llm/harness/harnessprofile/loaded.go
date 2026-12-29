package harnessprofile

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
)

// loadLimit is how many loads are remembered before the memo starts over: a company's entries in
// each form they are asked for in (their own overrides, a helper's, the search's), eighty of them and
// more, while each draft of them in an editor is another.
const loadLimit = 256

// loads is what [Load] remembers. A merge writes and reads the whole profile as YAML twice, tens of
// milliseconds of a processor, and one write of a company's settings asks for the profile of each of
// its entries dozens of times.
var loads loadMemo

// loadMemo holds each load by what it was asked for, a refused one too: a load hangs on nothing else.
type loadMemo struct {
	mu   sync.Mutex
	made map[string]func() (Profile, error)
}

// load is the profile that read makes of name and overrides, read the first time only. Each caller
// gets a copy, since it may write to it.
func (m *loadMemo) load(name string, overrides map[string]any,
	read func(string, map[string]any) (Profile, error),
) (Profile, error) {
	asked, sayable := appendData(strconv.AppendQuote(nil, name), overrides)
	if !sayable {
		return read(name, overrides)
	}
	key := string(asked)
	m.mu.Lock()
	made, ok := m.made[key]
	if !ok {
		if m.made == nil || len(m.made) >= loadLimit {
			m.made = map[string]func() (Profile, error){}
		}
		made = sync.OnceValues(func() (Profile, error) { return read(name, overrides) })
		m.made[key] = made
	}
	m.mu.Unlock()
	p, err := made()
	return p.Clone(), err
}

// appendData appends to text all that v says, two values alike only where they are equal, and false for a
// v that holds more than words, numbers, lists and maps, as a decoded document does: a pointer can only
// be named by its address, which may hold another value later.
func appendData(text []byte, v any) (_ []byte, sayable bool) {
	switch v := v.(type) {
	case string:
		return strconv.AppendQuote(text, v), true
	case nil, bool, int, int64, uint64, float64:
		return fmt.Append(text, v), true
	case []any:
		text = append(text, '[')
		for _, item := range v {
			if text, sayable = appendData(text, item); !sayable {
				return nil, false
			}
			text = append(text, ',')
		}
		return append(text, ']'), true
	case map[string]any:
		text = append(text, '{')
		for _, name := range slices.Sorted(maps.Keys(v)) {
			if text, sayable = appendData(append(strconv.AppendQuote(text, name), ':'), v[name]); !sayable {
				return nil, false
			}
			text = append(text, ',')
		}
		return append(text, '}'), true
	}
	return nil, false
}
