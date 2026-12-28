package call

import (
	"fmt"
	"slices"
	"strings"
)

// Blank is where an id goes that an earlier request of the same plan brings, in an address
// or a body. Until then what brings it stands there in braces, from byte At on: {edit.id}.
// That one of them is there, and not only words like those, is for the list of them to say.
type Blank struct {
	At int    `json:"at"`
	Of string `json:"of"`
}

func (b Blank) words() string { return "{" + b.Of + "}" }

// Append is text with a blank for of behind it, and blanks with that one.
func Append(text []byte, blanks []Blank, of string) ([]byte, []Blank) {
	b := Blank{At: len(text), Of: of}
	return append(text, b.words()...), append(blanks, b)
}

// Wants are what brings the ids that r needs, each once.
func (r Passed) Wants() []string {
	var out []string
	for _, b := range slices.Concat(r.InURL, r.InBody) {
		if !slices.Contains(out, b.Of) {
			out = append(out, b.Of)
		}
	}
	return out
}

// Filled is r with an id in each of its blanks, as it is: of letters, digits and _.:/- it
// reads the same in an address, in JSON and in a form. What it comes to is judged again as
// every request is.
func (r Passed) Filled(id func(of string) string) Passed {
	if len(r.InURL) > 0 {
		r.URL = filled(r.URL, r.InURL, id)
	}
	if len(r.InBody) > 0 {
		r.Files = slices.Clone(r.Files)
		for i := range r.Files {
			r.Files[i].At = len(filled(string(r.Body[:r.Files[i].At]), before(r.InBody, r.Files[i].At), id))
		}
		r.Body = []byte(filled(string(r.Body), r.InBody, id))
	}
	r.InURL, r.InBody = nil, nil
	return r
}

// before are those of blanks that begin before byte at. No file stands inside one.
func before(blanks []Blank, at int) []Blank {
	n := slices.IndexFunc(blanks, func(b Blank) bool { return b.At >= at })
	if n < 0 {
		return blanks
	}
	return blanks[:n]
}

func filled(text string, blanks []Blank, id func(string) string) string {
	var b strings.Builder
	from := 0
	for _, blank := range blanks {
		b.WriteString(text[from:blank.At])
		b.WriteString(id(blank.Of))
		from = blank.At + len(blank.words())
	}
	b.WriteString(text[from:])
	return b.String()
}

// some is an id for a request that is only judged. It is a text in JSON as well as a number.
func some(string) string { return "0" }

// marks are ids that stand nowhere else in the address, each to be found again in it once
// it is written as it goes out.
func (r Passed) marks() map[string]string {
	out, n := map[string]string{}, 0
	for _, b := range r.InURL {
		for out[b.Of] == "" {
			if mark := fmt.Sprintf("Q%dZ", n); !strings.Contains(r.URL, mark) {
				out[b.Of] = mark
			}
			n++
		}
	}
	return out
}
