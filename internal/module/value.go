package module

import (
	"strings"

	"gopkg.in/yaml.v3"
)

// Value is something an event says: a path into the message, a template whose
// places are such paths (`{repository.full_name}#{issue.number}`), or a list
// of either, of which the first the message has counts. A brace is what tells
// the two apart, so a plain word is always a path.
type Value struct {
	ways []way
}

// way is one path or one template.
type way struct {
	path Path
	text Template
	// places are the text's own, parsed, in [Template.Places]' order.
	places []Path
}

// IsZero reports a value the file did not write.
func (v Value) IsZero() bool { return len(v.ways) == 0 }

// String is the value as the file wrote it.
func (v Value) String() string {
	var out []string
	for _, w := range v.ways {
		out = append(out, w.path.String()+w.text.String())
	}
	return strings.Join(out, ", ")
}

// key is the name of what the value reads: the last key of its path. A
// template, a list of ways and an item of a list have none.
func (v Value) key() string {
	if len(v.ways) != 1 || v.ways[0].path.IsZero() {
		return ""
	}
	steps := v.ways[0].path.steps
	return steps[len(steps)-1].key
}

// Read is the value in d, and false where the message does not have it.
func (v Value) Read(d Doc) (string, bool) {
	if all := v.All(d); len(all) > 0 {
		return all[0], true
	}
	return "", false
}

// All is every value at a path (`assignees[].login`), or a template's one.
func (v Value) All(d Doc) []string {
	for _, w := range v.ways {
		if got := w.all(d); len(got) > 0 {
			return got
		}
	}
	return nil
}

// all reads one way. A template with one part missing has no value: half a
// name is another thing's name, and an event grouped by it would join a
// conversation it is not of.
//
// AN EMPTY TEXT IS NONE, since a vendor writes what it does not have that way as often
// as it leaves it out, and the next way may have it.
func (w way) all(d Doc) []string {
	if !w.path.IsZero() {
		var out []string
		for _, s := range w.path.Values(d) {
			if s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	n, missing := 0, false
	s, _ := w.text.Fill(func(string) (string, error) {
		got, ok := w.places[n].First(d)
		n++
		missing = missing || !ok || got == ""
		return got, nil
	})
	if missing {
		return nil
	}
	return []string{s}
}

func (a at) pathInto() Path {
	s, ok := a.scalar()
	if !ok {
		return Path{}
	}
	p, err := ParsePath(s)
	if err != nil {
		a.fail("is no path into the message: it %s", err)
		return Path{}
	}
	a.reads(p)
	return p
}

// reads notes what the file reads at a that is not in the message's body: a header, and
// what the program fetched, which only an event has ([at.event]).
func (a at) reads(p Path) {
	switch p.root {
	case inHeader:
		a.r.headers = append(a.r.headers, p.steps[0].key)
	case inFetched:
		a.r.fetched = append(a.r.fetched, a)
	}
}

// unfetched reads a part in which nothing fetched may stand, for the reason why gives.
func (a at) unfetched(why string, read func()) {
	n := len(a.r.fetched)
	read()
	for _, f := range a.r.fetched[n:] {
		f.fail("reads what the program fetched, %s", why)
	}
	a.r.fetched = a.r.fetched[:n]
}

const maxWays = 6

func (a at) value() Value {
	var v Value
	add := func(a at) {
		if w, ok := a.way(); ok {
			v.ways = append(v.ways, w)
		}
	}
	if a.node.Kind == yaml.SequenceNode {
		a.list(maxWays, add)
	} else {
		add(a)
	}
	return v
}

func (a at) way() (way, bool) {
	s, ok := a.scalar()
	if !ok {
		return way{}, false
	}
	if !strings.ContainsAny(s, "{}") {
		p := a.pathInto()
		return way{path: p}, !p.IsZero()
	}
	t, err := parseTemplate(s)
	if err != nil {
		a.fail("%s", err)
		return way{}, false
	}
	w := way{text: t}
	for _, place := range t.Places() {
		p, err := ParsePath(place)
		if err != nil {
			a.fail("has {%s}, which is no path into the message: it %s", place, err)
			return way{}, false
		}
		a.reads(p)
		w.places = append(w.places, p)
	}
	return w, true
}
