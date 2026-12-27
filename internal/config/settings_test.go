package config

import (
	"reflect"
	"strings"
	"testing"
)

// A SETTING IS SAID AS THE SCHEMA HAS IT: every one of them, with its type, all that it takes, whether it holds a
// credential, and what it does. Whoever offers a change of one goes by this, and the node by rules that the schema is
// held to.
//
// Mutations: leave a block's settings out; say a fraction's type for a whole number's; leave out the closed set of a
// list's entries, a bound, or that a list's entries hold a credential.
func TestASettingIsSaidAsTheSchemaHasIt(t *testing.T) {
	t.Parallel()
	doc := schemaDoc(t, TierBootstrap)
	defs, _ := doc["$defs"].(map[string]any)
	want := map[string]Setting{}
	var walk func(path string, node map[string]any)
	walk = func(path string, node map[string]any) {
		description, _ := node["description"].(string)
		if ref, ok := node["$ref"].(string); ok {
			node = defs[strings.TrimPrefix(ref, "#/$defs/")].(map[string]any)
		}
		if fields, ok := node["properties"].(map[string]any); ok {
			for name, field := range fields {
				walk(strings.TrimPrefix(path+"."+name, "."), field.(map[string]any))
			}
			return
		}
		s := schemaSays(t, node)
		entries, _ := node["items"].(map[string]any)
		if s.Type == SettingObject {
			entries, _ = node["additionalProperties"].(map[string]any)
		}
		if entries != nil {
			if ref, ok := entries["$ref"].(string); ok {
				entries = defs[strings.TrimPrefix(ref, "#/$defs/")].(map[string]any)
			}
			each := schemaSays(t, entries)
			s.Items, s.Enum = each.Type, each.Enum
			fields, _ := entries["properties"].(map[string]any)
			for _, field := range fields {
				s.Secret = s.Secret || field.(map[string]any)[secretKeyword] == true
			}
		}
		s.Path, s.Description, s.SettingRule, s.FleetWide = path, description, RuleOf(path), FleetWide(path)
		want[path] = s
	}
	walk("", doc)

	got := Settings()
	if len(got) != len(want) || len(got) < 100 {
		t.Fatalf("%d settings are said, and the schema has %d", len(got), len(want))
	}
	for _, s := range got {
		if wants, ok := want[s.Path]; !ok || !reflect.DeepEqual(s, wants) {
			t.Errorf("%s is said as %+v, and the schema has %+v", s.Path, s, wants)
		}
		if !s.Type.Valid() || s.Description == "" {
			t.Errorf("%s is of the type %q, described as %q", s.Path, s.Type, s.Description)
		}
	}
}

// schemaSays is what node, which is no reference, says of a value, in a [Setting]'s words.
func schemaSays(t *testing.T, node map[string]any) Setting {
	t.Helper()
	s := Setting{Secret: node[secretKeyword] == true}
	for _, branch := range append([]any{node}, anyOf(node)...) {
		is, _ := branch.(map[string]any)
		types, _ := is["type"].([]any)
		if is["enum"] != nil {
			s.Type, s.Enum = SettingString, closedSet(t, is)
		}
		if s.Type != "" || len(types) == 0 {
			continue
		}
		s.Type = SettingType(types[0].(string)) // The one it is read as comes first, and what else is read as it after that.
		s.Minimum, s.Maximum = boundIn(is, "minimum"), boundIn(is, "maximum")
	}
	return s
}

func boundIn(node map[string]any, name string) *float64 {
	n, ok := node[name].(float64)
	if !ok {
		return nil
	}
	return &n
}
