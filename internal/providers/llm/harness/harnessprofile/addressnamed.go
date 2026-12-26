package harnessprofile

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// inSettings is a reference as a harness follows it in a value of its settings, never in a
// setting's own name: ${NAME} or ${env:NAME}, one that nothing sets staying as it is written.
var inSettings = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\$\{\s*(?:env:)?\s*([^}:]*?)\s*\}`) })

// calledMax bounds what a name may be told as, more than the values one variable has in a file.
const calledMax = 64

// called is each name that text, a setting that names a provider or an endpoint, may be to the
// harness: text itself where it refers to nothing. A NAME IS KNOWN OR UNKNOWN ONLY ONCE ITS
// REFERENCES ARE FOLLOWED, so nobody is asked about one before. One of too many readings may
// be any provider of the profile's.
func (r AddressRule) called(text string, by Launched, between *AddressNames) []string {
	refs := inSettings().FindAllStringSubmatchIndex(text, -1)
	names, from := []string{""}, 0
	for _, ref := range refs {
		values := between.valuesOf(text[ref[2]:ref[3]], by)
		if values == nil {
			values = []string{text[ref[0]:ref[1]]}
		}
		if len(names)*len(values) > calledMax {
			return slices.Sorted(maps.Keys(r.Routes))
		}
		var next []string
		for _, name := range names {
			for _, value := range values {
				next = append(next, name+text[from:ref[0]]+value)
			}
		}
		names, from = next, ref[1]
	}
	for i := range names {
		names[i] = strings.TrimSpace(names[i] + text[from:])
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// calledOne is the one name text is to the harness, "" where it may be more than one.
func (r AddressRule) calledOne(text string, by Launched, between *AddressNames) string {
	if names := r.called(text, by, between); len(names) == 1 {
		return names[0]
	}
	return ""
}

// valuesOf is each value variable may have as the harness reads its settings: what the login's
// file leaves it at, and where that isn't sure, what the box's login shell or the environment
// has, or with nothing there a line of another file. Nil where nothing sets it.
func (n *AddressNames) valuesOf(variable string, by Launched) []string {
	if variableName().MatchString(variable) && !n.over[variable].sure {
		if n.referred == nil {
			n.referred = map[string]bool{}
		}
		n.referred[variable] = true
	}
	end := n.over[variable]
	values := slices.Clone(end.values)
	if end.empty {
		values = append(values, "")
	}
	if !end.sure {
		value, set := by.Env[variable]
		if has, differs := n.Shell[variable]; differs {
			value, set = has, has != ""
		}
		if has, asked := n.Has[variable]; asked {
			set = has
		}
		if set {
			values = append(values, value)
		}
		if value == "" {
			values = append(values, n.sets[variable]...)
		}
	}
	slices.Sort(values)
	return slices.Compact(values)
}

// AsksNamed is each variable that a name in the files refers to and the login's file doesn't
// surely set, sorted: the box's login shell may.
func (n *AddressNames) AsksNamed() []string { return slices.Sorted(maps.Keys(n.referred)) }
