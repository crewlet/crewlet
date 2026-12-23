package harnessprofile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
)

// KeepLogin is what a refresh carries back of home, the credential file named
// name that a home's harness left, over shared, the shared login's copy
// ([FileRule.Carry]).
func (p *Profile) KeepLogin(name string, home, shared []byte) ([]byte, error) {
	return p.FileRule(name).Carry(home, shared)
}

// subjectPart is the last part of an identity key path that reads the value
// there as a JWT and holds its subject claims ([subjectOf]) rather than the
// token: the account a token was issued to, which a refresh keeps.
const subjectPart = "@subject"

// identityAt is the value at path in doc: a `*` part stands for every key of
// the object there, the values beneath it by key, a key holding none of the
// rest of path as [absentIdentity], so an entry losing it is told apart; a
// last [subjectPart] reads a JWT's subject claims, a value that is no JWT
// holding none.
func identityAt(doc any, path []string) (any, bool) {
	if len(path) == 0 {
		return doc, true
	}
	if path[0] == subjectPart {
		claims, ok := jwtClaims(doc)
		if !ok {
			return nil, false
		}
		return subjectOf(claims), true
	}
	object, ok := doc.(map[string]any)
	if !ok {
		return nil, false
	}
	if path[0] != "*" {
		next, held := object[path[0]]
		if !held {
			return nil, false
		}
		return identityAt(next, path[1:])
	}
	each := make(map[string]any, len(object))
	for key, next := range object {
		if v, held := identityAt(next, path[1:]); held {
			each[key] = v
		} else {
			each[key] = absentIdentity{}
		}
	}
	return each, true
}

// entriesAt is the path of each object of doc that pattern names, a `*` part standing
// for every key there; doc's own, empty, for no pattern.
func entriesAt(doc map[string]any, pattern []string) [][]string {
	if len(pattern) == 0 {
		return [][]string{{}}
	}
	keys := pattern[:1]
	if pattern[0] == "*" {
		keys = slices.Sorted(maps.Keys(doc))
	}
	var out [][]string
	for _, key := range keys {
		if below, ok := doc[key].(map[string]any); ok {
			for _, rest := range entriesAt(below, pattern[1:]) {
				out = append(out, append([]string{key}, rest...))
			}
		}
	}
	return out
}

// absentIdentity stands, under a `*` part, for an entry holding no value at
// the rest of the path ([identityAt]).
type absentIdentity struct{}

// carryKey sets the value at path in dst, the shared copy, to src's, a home's:
// a `*` part walks every key of an object, or index of an array, that both
// hold, so an entry the home added is never carried. Only a leaf dst already
// holds takes a value, and only one of its kind ([sameLeaf]): a value the home
// lacks or emptied, or of another kind, leaves dst's. A path ending at an object, or at an
// array holding anything but strings or numbers, carries nothing.
func carryKey(dst, src any, path []string) {
	if len(path) == 0 {
		return
	}
	if path[0] == "*" {
		switch d := dst.(type) {
		case map[string]any:
			s, _ := src.(map[string]any)
			for key, next := range d {
				if from, held := s[key]; held {
					carryKey(next, from, path[1:])
				}
			}
		case []any:
			s, _ := src.([]any)
			for i := range min(len(d), len(s)) {
				carryKey(d[i], s[i], path[1:])
			}
		}
		return
	}
	d, ok := dst.(map[string]any)
	if !ok {
		return
	}
	s, _ := src.(map[string]any)
	from, held := s[path[0]]
	if !held {
		return
	}
	if len(path) == 1 {
		// AN EMPTIED STRING IS NO REFRESH: a harness empties the tokens of a
		// refused one, and the shared login may still sign in.
		if current, present := d[path[0]]; present && from != "" && sameLeaf(current, from) {
			d[path[0]] = from
		}
		return
	}
	if next, present := d[path[0]]; present {
		carryKey(next, from, path[1:])
	}
}

// sameLeaf reports whether from may replace current, a leaf of the shared
// copy: a scalar of current's kind ([sameScalar]), or, where current is an
// array, an array, with every element of both one kind of scalar (Claude
// Code's scopes, which a refresh rewrites whole). An object is never carried,
// whole or in an array, so a home cannot plant one in the shared login.
func sameLeaf(current, from any) bool {
	held, isArray := current.([]any)
	if !isArray {
		return sameScalar(current, from)
	}
	next, isArray := from.([]any)
	if !isArray {
		return false
	}
	elements := append(slices.Clone(held), next...)
	for _, element := range elements {
		if !sameScalar(elements[0], element) {
			return false
		}
	}
	return true
}

// sameScalar reports whether a and b are both strings, or both numbers of one
// decoder's kind: a JSON number, a TOML integer or a TOML float.
func sameScalar(a, b any) bool {
	switch a.(type) {
	case string:
		_, ok := b.(string)
		return ok
	case json.Number:
		_, ok := b.(json.Number)
		return ok
	case int64:
		_, ok := b.(int64)
		return ok
	case float64:
		_, ok := b.(float64)
		return ok
	}
	return false
}

// withoutCommentLines is content with every line opening with `//` set aside:
// Copilot CLI's plaintext login file opens with two.
func withoutCommentLines(content []byte) []byte {
	var out []byte
	for line := range bytes.Lines(content) {
		if !bytes.HasPrefix(bytes.TrimSpace(line), []byte("//")) {
			out = append(out, line...)
		}
	}
	return out
}

// jsonObject is content read as one JSON object, its numbers as written. A
// key twice in one object, or anything after the object, is refused: two
// readers could take a different one of two values.
func jsonObject(content []byte) (map[string]any, error) {
	if err := noDuplicateKeys(json.NewDecoder(bytes.NewReader(content))); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(content))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, errors.New("not a JSON object")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more follows the JSON object")
	}
	return doc, nil
}

// noDuplicateKeys reads one JSON value from dec, refusing an object that names
// a key twice.
func noDuplicateKeys(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for dec.More() {
			key, keyErr := dec.Token()
			if keyErr != nil {
				return keyErr
			}
			name, _ := key.(string)
			if seen[name] {
				return fmt.Errorf("the key %q is named twice", name)
			}
			seen[name] = true
			if valueErr := noDuplicateKeys(dec); valueErr != nil {
				return valueErr
			}
		}
	case '[':
		for dec.More() {
			if valueErr := noDuplicateKeys(dec); valueErr != nil {
				return valueErr
			}
		}
	}
	_, err = dec.Token()
	return err
}

// lookupKey is the value at path in doc.
func lookupKey(doc map[string]any, path []string) (any, bool) {
	for _, key := range path[:len(path)-1] {
		next, ok := doc[key].(map[string]any)
		if !ok {
			return nil, false
		}
		doc = next
	}
	v, ok := doc[path[len(path)-1]]
	return v, ok
}

// setKey puts v at path in doc, making each object on the way.
func setKey(doc map[string]any, path []string, v any) {
	for _, key := range path[:len(path)-1] {
		next, ok := doc[key].(map[string]any)
		if !ok {
			next = map[string]any{}
			doc[key] = next
		}
		doc = next
	}
	doc[path[len(path)-1]] = v
}

// dropKey takes what is at path out of doc, and with it each object on the way
// that is left empty.
func dropKey(doc map[string]any, path []string) {
	if len(path) == 1 {
		delete(doc, path[0])
		return
	}
	next, ok := doc[path[0]].(map[string]any)
	if !ok {
		return
	}
	if dropKey(next, path[1:]); len(next) == 0 {
		delete(doc, path[0])
	}
}

// moveKey moves what is at path in from to into, nil to keep none.
func moveKey(into, from map[string]any, path []string) {
	value, held := lookupKey(from, path)
	if !held {
		return
	}
	if into != nil {
		setKey(into, path, value)
	}
	dropKey(from, path)
}

// settingPaths is the path to each value of doc that is no object, or an empty
// one, below prefix, sorted.
func settingPaths(doc map[string]any, prefix []string) [][]string {
	var paths [][]string
	for _, key := range slices.Sorted(maps.Keys(doc)) {
		path := append(slices.Clone(prefix), key)
		if below, ok := doc[key].(map[string]any); ok && len(below) > 0 {
			paths = append(paths, settingPaths(below, path)...)
			continue
		}
		paths = append(paths, path)
	}
	return paths
}

// overlay puts every value of src into dst, an object both hold merged.
func overlay(dst, src map[string]any) {
	for key, value := range src {
		from, isObject := value.(map[string]any)
		if into, both := dst[key].(map[string]any); isObject && both {
			overlay(into, from)
			continue
		}
		dst[key] = value
	}
}
