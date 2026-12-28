package module

import (
	"slices"
	"strings"
)

// Condition is what has to hold of a message: every test, all together. An
// "or" between two paths is two events, and between two values of one path a
// list, so a condition is read top to bottom and never worked out.
type Condition []Test

// Test is one path held to its values.
type Test struct {
	Path Path

	// Is passes a message where one of the path's values is one of these. AN EMPTY TEXT
	// AMONG THEM IS A MESSAGE WITH NOTHING THERE ([Path.There]): a vendor that names the
	// kind of an unusual message alone leaves it out of the others, and a file takes those
	// and some of the kinds in one test.
	Is []string

	// Not passes one where none of the path's values is one of these, and with an empty
	// text among them only one that has something there.
	Not []string

	// Has passes one where one of the path's values holds one of these
	// words, whatever their case: some vendors say why in a sentence alone.
	Has []string

	// Present passes one that has anything there ([Path.There]), or, where
	// it is false, one that has nothing. Nil asks neither.
	Present *bool
}

// Holds reports whether d passes every test. No test holds of everything.
func (c Condition) Holds(d Doc) bool {
	for _, t := range c {
		if !t.holds(d) {
			return false
		}
	}
	return true
}

func (t Test) holds(d Doc) bool {
	if t.Present != nil {
		return *t.Present == t.Path.There(d)
	}
	got := t.Path.Values(d)
	in := func(set []string) bool {
		return slices.ContainsFunc(got, func(v string) bool { return slices.Contains(set, v) }) ||
			slices.Contains(set, "") && !t.Path.There(d)
	}
	switch {
	case len(t.Not) > 0:
		return !in(t.Not)
	case len(t.Has) > 0:
		return slices.ContainsFunc(got, func(v string) bool {
			return slices.ContainsFunc(t.Has, func(w string) bool {
				return strings.Contains(strings.ToLower(v), strings.ToLower(w))
			})
		})
	}
	return in(t.Is)
}

// maxTests bounds a condition, and maxAlternatives the values of one test.
const (
	maxTests        = 16
	maxAlternatives = 64
)

// condition reads `{path: value, path: [one, of], path: ["", none, or, one, of], path:
// {present: true}}`.
func (a at) condition() Condition {
	pairs := a.pairs()
	if len(pairs) > maxTests {
		a.fail("has %d tests, and %d is the most", len(pairs), maxTests)
		return nil
	}
	out := make(Condition, 0, len(pairs))
	for _, p := range pairs {
		path, err := ParsePath(p.key)
		if err != nil {
			p.name.fail("is no path into the message: it %s", err)
			continue
		}
		p.name.reads(path)
		t := Test{Path: path}
		words := func(into *[]string) func(at) {
			return func(v at) {
				v.oneOrMore(maxAlternatives, func(one at) {
					if s, ok := one.scalar(); ok {
						*into = append(*into, s)
					}
				})
			}
		}
		if p.value.isMapping() {
			p.value.object(keys{
				"not":     words(&t.Not),
				"has":     words(&t.Has),
				"present": func(v at) { b := v.flag(); t.Present = &b },
			})
			if n := len(p.value.pairs()); n != 1 {
				p.value.fail("takes one of not, has and present, and has %d", n)
			}
		} else {
			words(&t.Is)(p.value)
		}
		out = append(out, t)
	}
	return out
}
