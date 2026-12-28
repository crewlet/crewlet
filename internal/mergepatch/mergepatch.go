// Package mergepatch applies a JSON merge patch (RFC 7396) to a decoded document. One
// implementation, so that what a preview shows is what the route it previews stores.
package mergepatch

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
)

// Apply is target with patch applied to it, both as a JSON decoder hands them over. AN OBJECT OF
// TARGET IS CHANGED IN PLACE, a patch never.
//
// null removes, and a patch that is no object replaces its target outright, a list with it: the RFC
// has no way to name one item of a list.
func Apply(target, patch any) any {
	object, ok := patch.(map[string]any)
	if !ok {
		return patch
	}
	into, ok := target.(map[string]any)
	if !ok {
		into = map[string]any{}
	}
	for key, value := range object {
		if value == nil {
			delete(into, key)
			continue
		}
		into[key] = Apply(into[key], value)
	}
	return into
}

// Canonical is a copy of v, a decoded JSON value, in the one form that has two equal values equal to
// [reflect.DeepEqual], whichever decoder read them and however the number was written: nil, bool, string,
// int64, uint64 past it, float64 for what isn't whole, []any and map[string]any, neither of them nil. What
// JSON has no form for (a date, an infinity) is refused.
func Canonical(v any) (any, error) {
	switch v := v.(type) {
	case nil, bool, string, int64:
		return v, nil
	case int:
		return int64(v), nil
	case uint64:
		if v > math.MaxInt64 {
			return v, nil
		}
		return int64(v), nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			break
		}
		// 8.0 IS 8: a JSON decoder hands a whole number over as a float. Past 2^53 a float no
		// longer tells whole numbers apart, and stays what it is.
		if v == math.Trunc(v) && math.Abs(v) <= 1<<53 {
			return int64(v), nil
		}
		return v, nil
	case json.Number:
		if i, err := strconv.ParseInt(string(v), 10, 64); err == nil {
			return i, nil
		}
		if u, err := strconv.ParseUint(string(v), 10, 64); err == nil {
			return u, nil
		}
		f, err := v.Float64()
		if err != nil {
			return nil, fmt.Errorf("mergepatch: %s is no number a computer holds: %w", v, err)
		}
		return Canonical(f)
	case []any:
		out := make([]any, 0, len(v))
		for _, item := range v {
			value, err := Canonical(item)
			if err != nil {
				return nil, err
			}
			out = append(out, value)
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			value, err := Canonical(item)
			if err != nil {
				return nil, err
			}
			out[key] = value
		}
		return out, nil
	}
	return nil, fmt.Errorf("mergepatch: %v (%[1]T) is no JSON value", v)
}
