package tomltext

import (
	"bytes"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Encode is v, a value as [Decode] reads one, as TOML IN ONE LAYOUT, so that one value is one text: a table's keys sorted, those
// that hold a table last, and its header its whole path after a blank line, as Codex's own commands write one. A table that
// holds nothing but tables has no header: theirs name it.
func Encode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := toml.NewEncoder(&b)
	enc.Indent = ""
	if err := enc.Encode(unshifted(v)); err != nil {
		return nil, err
	}
	// The library escapes a string's line ends, so a line that begins with a bracket is a header.
	lines := slices.DeleteFunc(strings.Split(b.String(), "\n"), func(line string) bool { return line == "" })
	b.Reset()
	for i, line := range lines {
		if line[0] == '[' {
			// The header of one of a list, `[[a]]`, opens no such name, and stays.
			if i+1 < len(lines) && strings.HasPrefix(strings.TrimLeft(lines[i+1], "["), strings.TrimSuffix(line[1:], "]")+".") {
				continue
			}
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
		}
		b.WriteString(line + "\n")
	}
	return b.Bytes(), nil
}

// withoutZone is how a date or a time that has no zone is written, by the name of the zone the library reads it in.
var withoutZone = map[string]string{
	"datetime-local": "2006-01-02T15:04:05.999999999",
	"date-local":     "2006-01-02",
	"time-local":     "15:04:05.999999999",
}

// unshifted is v with each date and time without a zone as the text it was read from: the library prints one off by what the
// zone of the machine it runs on is from UTC.
func unshifted(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for name, in := range v {
			out[name] = unshifted(in)
		}
		return out
	case []map[string]any:
		out := make([]any, len(v))
		for i, in := range v {
			out[i] = unshifted(in)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, in := range v {
			out[i] = unshifted(in)
		}
		return out
	case time.Time:
		if layout, ok := withoutZone[v.Location().String()]; ok {
			return written(v.Format(layout))
		}
	}
	return v
}

// written is a value as it stands in a text.
type written string

// MarshalTOML is the text.
func (w written) MarshalTOML() ([]byte, error) { return []byte(w), nil }
