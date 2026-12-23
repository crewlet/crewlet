package config

import (
	"iter"
	"reflect"
	"slices"
	"strings"
)

// NamesSetting reports whether dotted is a place in either configuration file as a
// sentence says it (store.path, providers.llm.main.model, roles.sre.sandbox): each part a
// field of what holds it, and an entry of a map or a list said by the name company gives it,
// or left out. A seat and a unit are said by theirs alone, however deep in the chart they
// stand, as the engine's own answers say them. No other name is an entry's, since a host is
// spelled so too, its owner's name between two of a setting's (roles.evil.name); a server's
// own file is not here to ask, so its entries are only left out.
func NamesSetting(dotted string, company *Company) bool {
	parts := strings.Split(dotted, ".")
	if len(parts) < 2 || slices.Contains(parts, "") {
		return false
	}
	if leadsInto(reflect.TypeFor[*Company](), []reflect.Value{reflect.ValueOf(company)}, parts) ||
		leadsInto(reflect.TypeFor[Bootstrap](), nil, parts) {
		return true
	}
	switch {
	case company == nil:
		return false
	case parts[0] == "roles":
		return inAny(company.EachRole(), parts[1:])
	case parts[0] == "units":
		return inAny(company.EachUnit(), parts[1:])
	}
	return false
}

// inAny reports whether parts name one of entries and a field in it.
func inAny[T any](entries iter.Seq2[*T, Path], parts []string) bool {
	all := []*T{}
	for each := range entries {
		all = append(all, each)
	}
	return leadsInto(reflect.TypeFor[[]*T](), []reflect.Value{reflect.ValueOf(all)}, parts)
}

// leadsInto reports whether parts name a field in a value of t, one below another. held is
// each value the company has of t there, whose entries are the ones a part may name. A type
// that reads itself reads its own fields, so its keys are those too.
func leadsInto(t reflect.Type, held []reflect.Value, parts []string) bool {
	if len(parts) == 0 {
		return true
	}
	var below []reflect.Value
	switch t.Kind() {
	case reflect.Pointer:
		for _, v := range held {
			if !v.IsNil() {
				below = append(below, v.Elem())
			}
		}
		return leadsInto(t.Elem(), below, parts)
	case reflect.Struct:
		at, into := fieldAt(t, parts[0])
		if into == nil {
			return false
		}
		for _, v := range held {
			if at != nil {
				below = append(below, v.FieldByIndex(at))
			}
		}
		return leadsInto(into, below, parts[1:])
	case reflect.Map, reflect.Slice:
		// A NAME MAY HAVE DOTS OF ITS OWN (providers.llm.gpt-4.1.model), so it is as many of the
		// parts as an entry goes by.
		for n := range parts {
			named, every := entries(held, strings.Join(parts[:n+1], "."))
			if len(named) > 0 && leadsInto(t.Elem(), named, parts[n+1:]) || n == 0 && leadsInto(t.Elem(), every, parts) {
				return true
			}
		}
	}
	return false
}

// entries is every entry of the maps and lists held, and those of them that go by name: a
// map's by its key, a list's by what tells it from the others.
func entries(held []reflect.Value, name string) (named, every []reflect.Value) {
	for _, v := range held {
		if v.Kind() == reflect.Map {
			for each := v.MapRange(); each.Next(); {
				every = append(every, each.Value())
				if each.Key().Kind() == reflect.String && each.Key().String() == name {
					named = append(named, each.Value())
				}
			}
			continue
		}
		for i := range v.Len() {
			every = append(every, v.Index(i))
			if goesBy(reflect.Indirect(v.Index(i)), name) {
				named = append(named, v.Index(i))
			}
		}
	}
	return named, every
}

// goesBy reports whether entry, one of a list, says it is name's.
func goesBy(entry reflect.Value, name string) bool {
	if entry.Kind() != reflect.Struct {
		return false
	}
	return slices.ContainsFunc([]string{"handle", "id", "name", "key"}, func(key string) bool {
		at, into := fieldAt(entry.Type(), key)
		return at != nil && into.Kind() == reflect.String && entry.FieldByIndex(at).String() == name
	})
}
