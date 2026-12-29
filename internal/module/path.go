package module

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

// Doc is one message a path reads: a webhook's delivery, or an answer.
type Doc struct {
	// Body is the decoded JSON, its numbers [json.Number]: an id of
	// eighteen digits is not the same id as a float.
	Body any

	// Header and Query give one value by name, and false for one that is
	// not there. Nil where the message has none.
	Header func(name string) (string, bool)
	Query  func(name string) (string, bool)

	// Fetched is what the module's program looked up for a delivery ([Event.Fetch]), an
	// object decoded as Body is, and nil where nothing was.
	Fetched any
}

// Decode is text as a message's JSON, and nil where it is none. A number keeps its
// digits.
func Decode(text string) any {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return nil
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil // more than one document
	}
	return v
}

// Path is where a value stands in a message: `issue.assignees[].login`.
//
//   - `a.b` is a key in an object, and `a["x.y"]` one with other characters.
//   - `a[0]` is an item of a list, and `a[]` every one of them.
//   - `header.X-Event` and `query.token` read the request that carried the
//     message, and `body.header` an object the message itself calls that.
//   - `fetched.text` reads what the module's program looked up for the delivery.
type Path struct {
	text  string
	root  root
	steps []step
}

// root is what a path begins in.
type root string

const (
	inBody    root = ""
	inHeader  root = "header"
	inQuery   root = "query"
	inFetched root = "fetched"
)

// step is one move: into a key, to an item, or over every item.
type step struct {
	key   string
	index int
	kind  stepKind
}

type stepKind int

const (
	stepKey stepKind = iota
	stepItem
	stepEach
)

// IsZero reports a path the file did not write.
func (p Path) IsZero() bool { return p.text == "" }

// String is the path as the file wrote it.
func (p Path) String() string { return p.text }

// Values is the text of every value at the path, in order. A value that is
// absent, null, an object or a list is none: a definition compares and shows
// words, and an object's are no one's to choose.
func (p Path) Values(d Doc) []string {
	switch p.root {
	case inHeader:
		return lookUp(d.Header, p.steps[0].key)
	case inQuery:
		return lookUp(d.Query, p.steps[0].key)
	}
	var out []string
	for _, v := range p.in(p.document(d)) {
		if s, ok := scalarText(v); ok {
			out = append(out, s)
		}
	}
	return out
}

// All is everything at the path, for whoever reads JSON: a word or a number as its text, as
// [Path.Values] has it, and an object or a list whole. null is nothing.
func (p Path) All(d Doc) []any {
	var out []any
	if p.root == inHeader || p.root == inQuery {
		for _, s := range p.Values(d) {
			out = append(out, s)
		}
		return out
	}
	for _, v := range p.in(p.document(d)) {
		if s, ok := scalarText(v); ok {
			v = s
		}
		if v != nil {
			out = append(out, v)
		}
	}
	return out
}

// document is what p's steps go into, for one that is of neither a header nor the query.
func (p Path) document(d Doc) any {
	if p.root == inFetched {
		return d.Fetched
	}
	return d.Body
}

// There reports whether anything stands at the path. An object or a list with something
// in it does, though it has no text: a vendor that lists what went wrong lists objects.
func (p Path) There(d Doc) bool {
	if p.root == inHeader || p.root == inQuery {
		return len(p.Values(d)) > 0
	}
	return slices.ContainsFunc(p.in(p.document(d)), func(v any) bool {
		switch v := v.(type) {
		case nil:
			return false
		case map[string]any:
			return len(v) > 0
		case []any:
			return len(v) > 0
		}
		return true
	})
}

// in is all that stands at the path in a document, in order.
func (p Path) in(body any) []any {
	x, isXML := body.(xmlBody)
	if isXML {
		body = map[string]any(x)
	}
	at := []any{body}
	for _, s := range p.steps {
		var next []any
		for _, v := range at {
			if _, list := v.([]any); isXML && !list && s.kind != stepKey {
				v = []any{v} // XML has no lists: one element is all there was to list
			}
			next = append(next, s.from(v)...)
		}
		at = next
	}
	return at
}

// First is the first value at the path, and false for none.
func (p Path) First(d Doc) (string, bool) {
	if all := p.Values(d); len(all) > 0 {
		return all[0], true
	}
	return "", false
}

func lookUp(read func(string) (string, bool), name string) []string {
	if read == nil {
		return nil
	}
	if v, ok := read(name); ok {
		return []string{v}
	}
	return nil
}

func (s step) from(v any) []any {
	switch s.kind {
	case stepKey:
		if m, ok := v.(map[string]any); ok {
			if inner, ok := m[s.key]; ok {
				return []any{inner}
			}
		}
	case stepItem:
		if l, ok := v.([]any); ok && s.index < len(l) {
			return []any{l[s.index]}
		}
	case stepEach:
		if l, ok := v.([]any); ok {
			return l
		}
	}
	return nil
}

func scalarText(v any) (string, bool) {
	switch v := v.(type) {
	case string:
		return v, true
	case json.Number:
		return v.String(), true
	case bool:
		return strconv.FormatBool(v), true
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), true
	}
	return "", false
}

// maxSteps bounds a path. The deepest one today's integrations read is seven.
const maxSteps = 16

// ParsePath takes a path apart. Its error says what is wrong with s after the words
// "it is no path: it".
func ParsePath(s string) (Path, error) {
	p := Path{text: s}
	if rest, ok := strings.CutPrefix(s, "$."); ok {
		return Path{}, fmt.Errorf("begins with $, and a path begins with its first key: write %s", rest)
	}
	for _, r := range []root{inHeader, inQuery} {
		if name, ok := strings.CutPrefix(s, string(r)+"."); ok {
			if name == "" || strings.ContainsAny(name, " []\"") {
				return Path{}, fmt.Errorf("names no %s: write %s.<name>", map[root]string{inHeader: "header", inQuery: "query value"}[r], r)
			}
			p.root, p.steps = r, []step{{key: name}}
			return p, nil
		}
	}
	rest, inside := strings.CutPrefix(s, "body")
	if inner, ok := strings.CutPrefix(s, string(inFetched)+"."); ok {
		p.root, rest = inFetched, inner
	}
	switch {
	case p.root == inFetched && rest == "":
		return Path{}, errors.New("names nothing that was fetched: write fetched.<name>")
	case inside && rest == "":
		return Path{}, errors.New("is the whole message, which is not one value")
	case inside && rest[0] == '.':
		rest = rest[1:]
	case inside && rest[0] != '[':
		rest = s // a key that only begins with those letters
	}
	for first := true; rest != ""; first = false {
		var st step
		var err error
		if rest[0] == '[' {
			st, rest, err = parseBracket(rest)
		} else {
			if !first {
				if rest[0] != '.' {
					return Path{}, errors.New("needs a dot between two keys")
				}
				rest = rest[1:]
			}
			end := strings.IndexAny(rest, ".[")
			if end < 0 {
				end = len(rest)
			}
			st, rest = step{key: rest[:end]}, rest[end:]
			switch {
			case st.key == "":
				err = errors.New("has a dot with no key beside it")
			case !isPlainKey(st.key):
				err = fmt.Errorf("has the key %q: write [\"%s\"] for one with other characters than letters, digits, - and _", st.key, st.key)
			}
		}
		if err != nil {
			return Path{}, err
		}
		if p.steps = append(p.steps, st); len(p.steps) > maxSteps {
			return Path{}, fmt.Errorf("is more than %d steps deep", maxSteps)
		}
	}
	if len(p.steps) == 0 {
		return Path{}, errors.New("is empty")
	}
	return p, nil
}

// parseBracket reads `[0]`, `[]` or `["a key"]` off the front of s.
func parseBracket(s string) (step, string, error) {
	if strings.HasPrefix(s, `["`) {
		key, rest, ok := strings.Cut(s[2:], `"]`)
		if !ok || key == "" {
			return step{}, "", errors.New(`opens [" and does not close it with "]`)
		}
		return step{key: key}, rest, nil
	}
	inner, rest, ok := strings.Cut(s[1:], "]")
	if !ok {
		return step{}, "", errors.New("opens a bracket it does not close")
	}
	if inner == "" {
		return step{kind: stepEach}, rest, nil
	}
	n, err := strconv.ParseUint(inner, 10, 16)
	if err != nil {
		return step{}, "", fmt.Errorf("has [%s]: write [0] for an item, [] for every one, or [\"key\"]", inner)
	}
	return step{kind: stepItem, index: int(n)}, rest, nil
}

// isPlainKey reports a key that needs no brackets.
func isPlainKey(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '-' && r != '$'
	})
}
