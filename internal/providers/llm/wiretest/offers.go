package wiretest

import (
	"encoding/json"
	"maps"
	"slices"
)

// Offers is every tool the request states, by name, whoever runs it: those in
// [Request.Tools], and beside them a provider's own, which nothing here calls
// and which goes by its type where it has no name. An entry of a shape this
// does not know goes by its keys, so nothing on offer is left out unsaid.
func (r Request) Offers() []Tool {
	var body struct {
		Tools []map[string]any `json:"tools"`
		Input json.RawMessage  `json:"input"`
	}
	_ = json.Unmarshal(r.Body, &body) // a body that did not read was refused, so is no Request
	var items []struct {
		Type  string           `json:"type"`
		Tools []map[string]any `json:"tools"`
	}
	_ = json.Unmarshal(body.Input, &items) // an input that is plain text holds none
	for _, item := range items {
		if item.Type == "additional_tools" {
			body.Tools = append(body.Tools, item.Tools...)
		}
	}
	out := stated(body.Tools, "")
	for _, t := range r.Tools {
		if t.Through != "" {
			out = append(out, Tool{Name: t.Name, Namespace: t.Namespace, Through: t.Through})
		}
	}
	return out
}

// stated names each entry of a request's tool list, a group's by its members.
func stated(entries []map[string]any, group string) []Tool {
	var out []Tool
	for _, entry := range entries {
		name, _ := entry["name"].(string)
		if fn, ok := entry["function"].(map[string]any); ok && name == "" {
			name, _ = fn["name"].(string)
		}
		kind, _ := entry["type"].(string)
		if declared, ok := entry["functionDeclarations"]; ok { // Gemini's one entry of every function
			out = append(out, stated(objects(declared), group)...)
			if len(entry) == 1 {
				continue
			}
			entry = maps.Clone(entry)
			delete(entry, "functionDeclarations")
		}
		if members, ok := entry["tools"]; ok {
			out = append(out, stated(objects(members), name)...)
			continue
		}
		switch {
		case name != "":
			out = append(out, Tool{Name: name, Namespace: group})
		case kind != "":
			out = append(out, Tool{Name: kind, Namespace: group})
		default:
			for _, key := range slices.Sorted(maps.Keys(entry)) {
				out = append(out, Tool{Name: key, Namespace: group})
			}
		}
	}
	return out
}

// objects is the objects of a decoded array.
func objects(v any) []map[string]any {
	list, _ := v.([]any)
	var out []map[string]any
	for _, one := range list {
		if o, ok := one.(map[string]any); ok {
			out = append(out, o)
		}
	}
	return out
}
