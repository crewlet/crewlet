package seataccess

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/envref"
)

// BoxValue is what a variable or a file of a seat's box is set to: known by what
// it reads when the company's document is judged, and filled when a box is
// launched.
type BoxValue interface {
	// String is the value as configured, never what it is filled with.
	String() string

	// Secret reports whether it carries one of the seat's credentials, which
	// makes it the integration's to set and no person's ([BoxSet]).
	Secret() bool

	// Fill works it out from the variables it names. It asks read for EVERY
	// one of them, whatever the others hold: a launch learns the names from a
	// read that answers nothing, and issues and withholds by them.
	Fill(read func(name string) (string, bool)) BoxFill
}

// BoxFill is a [BoxValue] filled.
type BoxFill struct {
	// Text is the value, cut where the box's own home stands in it: its path
	// differs by cell and is known only once the box is. One piece is a value
	// that names no home, and none at all one there is nothing to set to.
	Text []string

	// Secrets is each credential in it, for the scrub of the run's output.
	Secrets []string

	// Missing is the variables it needs that hold nothing, and Left why it is
	// left out for another reason, in words for a log. Either leaves it unset.
	Missing []string
	Left    string
}

// Whole is the text of a value with no home in it.
func (f BoxFill) Whole() string { return strings.Join(f.Text, "") }

// BoxRef is a variable's value as a document writes one: a literal, or text with
// `${VAR}` references in it, each expanded.
type BoxRef string

// String implements [BoxValue].
func (r BoxRef) String() string { return string(r) }

// Secret implements [BoxValue]: one that is a reference whole. A setting may be
// one too, so of a variable it is [BoxSet.Credentials] that says.
func (r BoxRef) Secret() bool { return wholeRef(string(r)) }

// Fill implements [BoxValue]. A reference to nothing, or to an empty value, is
// missing.
func (r BoxRef) Fill(read func(name string) (string, bool)) BoxFill {
	var out BoxFill
	text, _ := envref.Expand(string(r), func(name string) (string, bool) {
		v, _ := read(name)
		switch {
		case v == "" && !slices.Contains(out.Missing, name):
			out.Missing = append(out.Missing, name)
		case strings.TrimSpace(v) != "" && !slices.Contains(out.Secrets, v):
			out.Secrets = append(out.Secrets, v)
		}
		return v, true
	})
	out.Text = []string{text}
	return out
}

// BoxContent is a file's content as a setup step's is: a reference whole is that
// variable's value byte for byte, and anything else is the content itself, whose
// own `${…}` belong to whatever reads the file.
type BoxContent string

// String implements [BoxValue].
func (c BoxContent) String() string { return string(c) }

// Secret implements [BoxValue].
func (c BoxContent) Secret() bool { return wholeRef(string(c)) }

// Fill implements [BoxValue].
func (c BoxContent) Fill(read func(name string) (string, bool)) BoxFill {
	if name, whole := envref.Whole(string(c)); whole {
		return BoxRef("${" + name + "}").Fill(read)
	}
	return BoxFill{Text: []string{string(c)}, Secrets: []string{string(c)}}
}

func wholeRef(s string) bool {
	_, whole := envref.Whole(s)
	return whole
}
