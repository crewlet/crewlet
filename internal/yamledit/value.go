package yamledit

import (
	"fmt"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/mergepatch"
)

// WHAT A DOCUMENT HOLDS AND WHAT A PATCH ASKS FOR ARE HELD IN ONE FORM, [mergepatch.Canonical]'s and
// [untyped], so that two are the same value where [reflect.DeepEqual] says so.

// The parser's own tags this package tells apart.
const (
	nullTag  = "!!null"
	boolTag  = "!!bool"
	strTag   = "!!str"
	intTag   = "!!int"
	floatTag = "!!float"
	mergeTag = "!!merge"
)

// untyped is a scalar JSON has no form for (a date, `.inf`), by its kind and its own text.
type untyped struct{ tag, text string }

// nodeValue is what n holds, n being [plain].
func nodeValue(n *yaml.Node) (any, error) {
	switch n.Kind {
	case yaml.MappingNode:
		out := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			value, err := nodeValue(n.Content[i+1])
			if err != nil {
				return nil, err
			}
			out[n.Content[i].Value] = value
		}
		return out, nil
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for _, item := range n.Content {
			value, err := nodeValue(item)
			if err != nil {
				return nil, err
			}
			out = append(out, value)
		}
		return out, nil
	}
	switch n.Tag {
	case nullTag:
		return nil, nil
	case strTag:
		return n.Value, nil
	case boolTag, intTag, floatTag:
		var held any
		if err := n.Decode(&held); err != nil {
			return nil, fmt.Errorf("yamledit: read line %d: %w", n.Line, err)
		}
		if value, err := mergepatch.Canonical(held); err == nil {
			return value, nil
		}
	}
	return untyped{n.Tag, n.Value}, nil
}
