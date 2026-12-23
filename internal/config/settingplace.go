package config

import (
	"reflect"
	"strings"
)

// NamesSetting reports whether dotted is a place in either configuration file as a
// sentence says it (store.path, providers.llm.main, roles.sre.sandbox): each part a field
// of what holds it, and an entry of a map or a list said by its own name or left out.
// Below a value whose reading is its type's own, any name will do.
func NamesSetting(dotted string) bool {
	parts := strings.Split(dotted, ".")
	return len(parts) > 1 && !strings.Contains(dotted, "..") &&
		(leadsInto(reflect.TypeFor[Company](), parts) || leadsInto(reflect.TypeFor[Bootstrap](), parts))
}

// leadsInto reports whether parts name a field in a value of t, one below another.
func leadsInto(t reflect.Type, parts []string) bool {
	if len(parts) == 0 {
		return true
	}
	t = decodedAs(t)
	if t == nil {
		return true
	}
	switch t.Kind() {
	case reflect.Struct:
		into := fieldFor(t, parts[0])
		return into != nil && leadsInto(into, parts[1:])
	case reflect.Map:
		return leadsInto(t.Elem(), parts[1:])
	case reflect.Slice:
		return leadsInto(t.Elem(), parts) || leadsInto(t.Elem(), parts[1:])
	}
	return false
}
