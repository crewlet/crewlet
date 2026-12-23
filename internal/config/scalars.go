package config

import (
	"fmt"
	"math"
	"reflect"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// What each scalar of a document is decoded INTO, found before the decoder runs.
//
// The decoder says what a scalar became, never what it was about to become.
// Two readings are decided before it runs, walking the node beside the type
// the decoder will read it into, by its rules for which key lands where:
//
//   - a Tier A `${VAR}` is substituted before decoding ([ParseBootstrap]); into
//     a text field it stays text, into a number or switch it reads as the same
//     characters written there (`port: ${API_PORT}` is `port: 8080`);
//   - a fractional number for an integer field is TRUNCATED silently
//     (`api.port: 8080.9` ran as 8080) so it is refused first, as is a
//     non-FINITE one (`.nan`, `.inf`; see [refuseNonFinite]).

// unmarshalerType is the interface of a type whose YAML reading is its own.
var unmarshalerType = reflect.TypeFor[yaml.Unmarshaler]()

// durationType is the one integer kind the decoder reads from TEXT ("30s").
var durationType = reflect.TypeFor[time.Duration]()

// decodedAs is the type a value of t is decoded as — pointers stripped, as
// the decoder allocates through them — or nil where that reading is not the
// type's own fields: a custom unmarshaler decides the shape of everything
// below it (and re-enters [decodeKnown], which walks its own node), and an
// interface takes whatever it is given.
func decodedAs(t reflect.Type) reflect.Type {
	for t != nil {
		if t.Implements(unmarshalerType) || (t.Kind() != reflect.Pointer && reflect.PointerTo(t).Implements(unmarshalerType)) {
			return nil
		}
		switch t.Kind() {
		case reflect.Pointer:
			t = t.Elem()
		case reflect.Interface:
			return nil
		default:
			return t
		}
	}
	return nil
}

// fieldFor is the type a struct decodes one key into, by yaml.v3's own rule:
// the tag's name, or the field's name lowercased, and a `,inline` struct's
// keys as the parent's. Nil for a key the struct does not define, which the
// decoder refuses itself.
func fieldFor(t reflect.Type, key string) reflect.Type {
	_, into := fieldAt(t, key)
	return into
}

// fieldAt is [fieldFor] with where a value of t holds that field, nil where an
// inlined map takes the key.
func fieldAt(t reflect.Type, key string) ([]int, reflect.Type) {
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("yaml")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if inlined(f) {
			switch inner := decodedAs(f.Type); {
			case inner == nil:
			case inner.Kind() == reflect.Struct:
				if at, got := fieldAt(inner, key); got != nil {
					return append([]int{i}, at...), got
				}
			case inner.Kind() == reflect.Map:
				return nil, inner.Elem()
			}
			continue
		}
		if f.PkgPath != "" {
			continue
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		if name == key {
			return []int{i}, f.Type
		}
	}
	return nil, nil
}

// eachScalar walks node as the decoder will read it into t, handing visit
// every scalar with the type it lands in — nil where that is not known (see
// [decodedAs]) — and its authored path.
//
// An ALIAS is not followed: its anchor is visited where it is written, once,
// which is what a caller that rewrites a scalar in place needs — the same
// node reached twice would be rewritten twice.
func eachScalar(node *yaml.Node, t reflect.Type, path Path, visit func(n *yaml.Node, into reflect.Type, path Path)) {
	if node == nil {
		return
	}
	t = decodedAs(t)
	switch node.Kind {
	case yaml.DocumentNode:
		for _, child := range node.Content {
			eachScalar(child, t, path, visit)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			var into reflect.Type
			switch {
			case t == nil:
			case t.Kind() == reflect.Struct:
				into = fieldFor(t, key.Value)
			case t.Kind() == reflect.Map:
				into = t.Elem()
			}
			eachScalar(value, into, entry(path, key.Value), visit)
		}
	case yaml.SequenceNode:
		var into reflect.Type
		if t != nil && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
			into = t.Elem()
		}
		for i, child := range node.Content {
			eachScalar(child, into, idx(path, i), visit)
		}
	case yaml.ScalarNode:
		visit(node, t, path)
	}
}

// literalKind reports whether a value of t is read from a scalar as a NUMBER
// or a SWITCH — a Go kind whose text the decoder parses — rather than taken
// as text. A named type keeps its kind, so a `…Seconds int` is a number.
// time.Duration is an int64 the decoder reads from text ("30s"), so it is
// deliberately NOT one: its value is the text, and it stays text.
func literalKind(t reflect.Type) bool {
	if t == nil || t == durationType {
		return false
	}
	switch t.Kind() {
	case reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	}
	return false
}

// integerKind reports whether t holds whole numbers only.
func integerKind(t reflect.Type) bool {
	if t == nil {
		return false
	}
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return t != durationType
	}
	return false
}

// refuseFractions is every fractional number node holds where t takes a whole
// one, as faults on the nodes that carry them — in the coordinates of node,
// which is what [decodeNode] hands back.
//
// The number is read by the decoder itself, so `1e3` is the whole number it
// is and `8080.9` is not, in every spelling YAML has for one. A scalar that
// is not a number at all is left to the decoder, which refuses it on its own.
func refuseFractions(node *yaml.Node, t reflect.Type) problems {
	var out problems
	eachScalar(node, t, nil, func(n *yaml.Node, into reflect.Type, _ Path) {
		if !integerKind(into) || n.ShortTag() != "!!float" {
			return
		}
		var f float64
		if n.Decode(&f) != nil || math.IsInf(f, 0) || math.IsNaN(f) || f == math.Trunc(f) {
			return
		}
		out = append(out, &Fault{Kind: ErrShape, pos: positionOf(n, false), Detail: fmt.Sprintf(
			"%s is not a whole number, and this setting counts whole units: the "+
				"fraction would be dropped rather than read, running it as %.0f. "+
				"Write the whole number you mean", n.Value, math.Trunc(f))})
	})
	return out
}

// refuseNonFinite is every number node holds that is not finite (YAML's
// `.nan`, `.inf`, `-.inf`, in any spelling) where t takes a fractional one,
// as faults on the nodes that carry them, in [refuseFractions]' coordinates.
//
// THE DECODER READS ONE FAITHFULLY, and nothing after it notices. NaN fails
// every comparison, so `lease_ttl_seconds: .nan` passed "must not be
// negative" and an infinity passes every lower bound; converting either to a
// duration is undefined in Go (on amd64 the most negative one), so a node ran
// leases and timeouts on a value nobody wrote. No setting has a meaning for
// one, so it is refused here, once, for every field. A whole-number field
// needs nothing: the decoder refuses a non-finite number there. A Tier A
// `${VAR}` resolving to `.nan` is refused too, as it is substituted first.
func refuseNonFinite(node *yaml.Node, t reflect.Type) problems {
	var out problems
	eachScalar(node, t, nil, func(n *yaml.Node, into reflect.Type, _ Path) {
		if into == nil || (into.Kind() != reflect.Float32 && into.Kind() != reflect.Float64) ||
			n.ShortTag() != "!!float" {
			return
		}
		var f float64
		if n.Decode(&f) != nil || !(math.IsInf(f, 0) || math.IsNaN(f)) {
			return
		}
		out = append(out, &Fault{Kind: ErrShape, pos: positionOf(n, false), Detail: fmt.Sprintf(
			"%s is not a finite number, and no setting has a meaning for one: it "+
				"passes the bounds a value is checked against and has no duration "+
				"to convert to. Write the number you mean", n.Value)})
	})
	return out
}
