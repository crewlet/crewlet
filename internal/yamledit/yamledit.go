// Package yamledit changes a YAML document in its own text: a JSON merge patch applied to the
// entries it names, with every other byte left as somebody wrote it.
//
// # Why not decode, change and encode again
//
// An encoder writes the whole document anew. gopkg.in/yaml.v3's node tree carries comments and
// order across, and still loses blank lines, indentation, quoting and the columns comments were
// set in. The documents this is for are files people keep, often in git: a change of one number
// has to be a change of one line, or nobody can read what changed.
//
// # How an edit is known to be right
//
// The parser says where each value starts and nothing of where it ends, so the ends are read here,
// from the text, by the style a value is written in. THAT READING IS NEVER TRUSTED ALONE: the
// edited text is parsed again and has to hold exactly what the patch makes of the document that was
// there. A text that doesn't is not handed out, and the document is left to a person
// ([ByHandError]).
//
// # What else is left to a person
//
// An anchor, with all that repeats it, a merge key and a tag make one place of the text mean
// something in another, or a value something its text doesn't show, and where a name is given twice
// nobody knows which one is meant: a document holding any is refused whole. So is one the parser
// counts the characters or the lines of otherwise than this package does. And no item comes to a
// list or a mapping in brackets, or leaves it, where a comment stands between two: which one it
// speaks of can't be told from commas.
//
// # What a patch says
//
// RFC 7396: an object merges into the one that is there, null removes, and anything else replaces
// what is there, a list as a whole. In the text only the items of a list that move are touched. ONE
// DIFFERENCE: a patch that only removes what isn't there changes nothing, where the RFC leaves an
// empty object behind.
//
// WHAT IS REMOVED TAKES ITS OWN COMMENTS WITH IT: the one beside it, on its line and the lines that
// carry it on, and those inside it, set deeper than it is. One above it, or below it and no deeper,
// stays, for nobody can tell whether it speaks of what goes or of what is left.
package yamledit

import (
	"fmt"
	"maps"
	"reflect"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/mergepatch"
)

// ByHandError says why a document isn't changed here, for a person to change it instead.
type ByHandError struct {
	// Why is a clause: "line 12 says what type a value is (!!str)".
	Why string
}

func (e *ByHandError) Error() string { return "yamledit: change the document by hand: " + e.Why }

func byHand(format string, args ...any) error {
	return &ByHandError{Why: fmt.Sprintf(format, args...)}
}

// Merge is src with patch, a decoded JSON object, applied to it, and src itself where that changes
// nothing. src holds one mapping, or nothing.
func Merge(src []byte, patch map[string]any) ([]byte, error) {
	asked, err := mergepatch.Canonical(patch)
	if err != nil {
		return nil, err
	}
	doc, err := read(src)
	if err != nil {
		return nil, err
	}
	moves := moving(doc.tree, asked.(map[string]any))
	if len(moves) == 0 {
		return src, nil
	}
	e := newEditor(doc)
	if err = e.merge(moves); err != nil {
		return nil, err
	}
	out := e.written()
	is, err := read(out)
	if err != nil || !reflect.DeepEqual(any(is.tree), mergepatch.Apply(doc.tree, moves)) {
		return nil, byHand("it is written in a way that can't be changed for sure without writing it anew")
	}
	return out, nil
}

// document is a text and what its parser makes of it.
type document struct {
	text
	// root is its mapping, nil where the text holds nothing.
	root *yaml.Node
	tree map[string]any
}

// read parses src, refusing what is left to a person.
func read(src []byte) (*document, error) {
	doc := &document{text: newText(src), tree: map[string]any{}}
	if err := doc.countable(); err != nil {
		return nil, err
	}
	var parsed yaml.Node
	if err := yaml.Unmarshal(src, &parsed); err != nil {
		return nil, fmt.Errorf("yamledit: read the document: %w", err)
	}
	if len(parsed.Content) == 0 || parsed.Content[0].Tag == nullTag {
		return doc, nil
	}
	doc.root = parsed.Content[0]
	if doc.root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("yamledit: the document is no mapping of names to their values")
	}
	if err := plain(doc.root); err != nil {
		return nil, err
	}
	tree, err := nodeValue(doc.root)
	if err != nil {
		return nil, err
	}
	doc.tree = tree.(map[string]any)
	return doc, nil
}

// plain is nil where every place under n means what stands there and nothing else.
func plain(n *yaml.Node) error {
	switch {
	case n.Anchor != "": // It stands before whatever repeats it.
		return byHand("line %d names a part that others repeat (&%s)", n.Line, n.Anchor)
	case n.Style&yaml.TaggedStyle != 0:
		return byHand("line %d says what type a value is (%s)", n.Line, n.Tag)
	}
	named := map[string]bool{}
	for i, inner := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 {
			switch {
			case inner.Kind != yaml.ScalarNode:
				return byHand("line %d has a key that is no name", inner.Line)
			case inner.Tag == mergeTag:
				return byHand("line %d merges another part of the document in (<<)", inner.Line)
			case named[inner.Value]:
				return byHand("line %d gives %s a second time", inner.Line, inner.Value)
			}
			named[inner.Value] = true
		}
		if err := plain(inner); err != nil {
			return err
		}
	}
	return nil
}

// moving is what of patch changes was. A removal of what isn't there is no change, and neither is
// a value that is there already, which so keeps the way it is written.
func moving(was, patch map[string]any) map[string]any {
	out := map[string]any{}
	for _, key := range slices.Sorted(maps.Keys(patch)) {
		old, there := was[key]
		switch value := patch[key].(type) {
		case nil:
			if there {
				out[key] = nil
			}
		case map[string]any:
			into, holds := old.(map[string]any)
			if old != nil && !holds {
				out[key] = value
			} else if moves := moving(into, value); len(moves) > 0 || len(value) == 0 && !holds {
				out[key] = moves
			}
		default:
			if !there || !reflect.DeepEqual(old, value) {
				out[key] = value
			}
		}
	}
	return out
}
