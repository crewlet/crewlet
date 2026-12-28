package logging

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"slices"
	"time"
)

// Line is one line of a node's own copy ([SetKept]), read back.
type Line struct {
	At    time.Time
	Level slog.Level
	// Component is the subsystem that logged it and Event its fixed name.
	Component string
	Event     string

	raw []byte
}

// ownKeys are the names of a line's own fields. THE FIRST OF EACH IS THE LINE'S: the handler
// and [Get] write those before anything else, and another of the same name is an attribute
// that whoever logged the line gave it.
var ownKeys = [...]string{slog.TimeKey, slog.LevelKey, slog.MessageKey, componentKey}

// ownNames is which of [ownKeys] a line has had.
type ownNames [len(ownKeys)]bool

// takes reports whether name, which comes next, is one of the line's own.
func (had *ownNames) takes(name string) bool {
	i := slices.Index(ownKeys[:], name)
	if i < 0 || had[i] {
		return false
	}
	had[i] = true
	return true
}

// decoder reads what the handler writes, straight from raw. One name may stand twice there: the
// attributes of a logger and those of the call follow each other.
func decoder(raw []byte) *jsontext.Decoder {
	return jsontext.NewDecoder(bytes.NewBuffer(raw), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
}

// errHalfLine is a line that a full disk or a crash cut.
var errHalfLine = errors.New("logging: not one whole line")

// ParseLine reads raw, which the line holds on to: see [Line.Clone].
func ParseLine(raw []byte) (Line, error) {
	l, d := Line{raw: raw}, decoder(raw)
	var had ownNames
	err := eachMember(d, func(name string) error {
		if !had.takes(name) {
			return d.SkipValue()
		}
		switch name {
		case slog.TimeKey:
			return jsonv2.UnmarshalDecode(d, &l.At)
		case slog.LevelKey:
			return jsonv2.UnmarshalDecode(d, &l.Level)
		case slog.MessageKey:
			return jsonv2.UnmarshalDecode(d, &l.Event)
		}
		return jsonv2.UnmarshalDecode(d, &l.Component)
	})
	if err != nil {
		return Line{}, err
	}
	if _, err := d.ReadToken(); !errors.Is(err, io.EOF) || l.At.IsZero() {
		return Line{}, errHalfLine
	}
	return l, nil
}

// eachMember has read take the value of each member of the object that d stands before, named.
func eachMember(d *jsontext.Decoder, read func(name string) error) error {
	if d.PeekKind() != '{' {
		return errHalfLine
	}
	if _, err := d.ReadToken(); err != nil {
		return err
	}
	for d.PeekKind() != '}' {
		name, err := d.ReadToken()
		if err != nil {
			return err
		}
		if err := read(name.String()); err != nil {
			return err
		}
	}
	_, err := d.ReadToken()
	return err
}

// Clone is l with its own copy of what it was read from, for a reader that goes on to use those bytes.
func (l Line) Clone() Line {
	l.raw = bytes.Clone(l.raw)
	return l
}

// Said is what a line says beside its fields.
type Said struct {
	// Error is what it failed with ([isErrorKey]) and Detail what the engine makes of that ([detailKey]): the sentences
	// of a line, as [ErrorLine.Text] has them. An error can quote whoever answered.
	Error, Detail string
	// Rest is every other attribute, in the order they were written and as the console format has them. THE PART THAT
	// NAMES WHO DID SOMETHING, for a reader who may not be told.
	Rest string
}

// String is all of it in the console format, the sentences last.
func (s Said) String() string {
	out := []byte(s.Rest)
	for _, of := range []struct{ key, text string }{{"error", s.Error}, {detailKey, s.Detail}} {
		if of.text == "" {
			continue
		}
		if len(out) > 0 {
			out = append(out, ' ')
		}
		out = appendValue(append(append(out, of.key...), '='), of.text)
	}
	return string(out)
}

// Said is what the line says beside its fields.
func (l Line) Said() Said {
	var (
		had  ownNames
		out  Said
		rest []byte
	)
	d := decoder(l.raw)
	_ = eachMember(d, func(name string) (err error) { // Whole, or it would be no Line.
		sentence := d.PeekKind() == '"'
		switch {
		case had.takes(name):
			return d.SkipValue()
		case sentence && isErrorKey(name) && out.Error == "":
			return jsonv2.UnmarshalDecode(d, &out.Error)
		case sentence && name == detailKey && out.Detail == "":
			return jsonv2.UnmarshalDecode(d, &out.Detail)
		}
		rest, err = appendMember(rest, d, name)
		return err
	})
	out.Rest = string(rest)
	return out
}

// appendMember writes the value that d stands before as name's, and a group's each under its dotted name.
func appendMember(out []byte, d *jsontext.Decoder, name string) ([]byte, error) {
	if d.PeekKind() == '{' {
		err := eachMember(d, func(of string) (err error) {
			out, err = appendMember(out, d, name+"."+of)
			return err
		})
		return out, err
	}
	value, err := d.ReadValue()
	if err != nil {
		return out, err
	}
	if len(out) > 0 {
		out = append(out, ' ')
	}
	out = append(appendValue(out, name), '=')
	if value.Kind() != '"' {
		return append(out, value...), nil
	}
	text, err := jsontext.AppendUnquote(nil, value)
	return appendValue(out, string(text)), err
}
