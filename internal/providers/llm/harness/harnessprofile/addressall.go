package harnessprofile

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// LessAll is content with EACH SETTING COMMENTED OUT THAT MAY SAY whose key signs a call of a
// model provider's or where one goes, whoever's it is, and taken each: for files in which each
// one that [AddressRule.Settle] took out has brought another to light, more often than a
// launch follows. The launch's own stays, a line its login came with or an address it wrote,
// and so does what says neither. [AddressRule.Settle] still has to find what is left right.
func (r AddressRule) LessAll(content []byte, by Launched) (rest []byte, taken AllTakenOut, err error) {
	if r.dotenv() {
		if err = Fits(content); err != nil {
			return nil, nil, err
		}
		read, readErr := readEnv(content)
		if readErr != nil {
			return nil, nil, readErr
		}
		rest, taken = read.less(content, r.KnowsVariable, func(set envSet) string {
			if by.Login[set.name] == digestOf(set.raw) || !r.saysWho(set.name) && !refersOrHolds(set.raw, by) {
				return ""
			}
			return whyAll
		})
		return rest, taken, nil
	}
	doc, root, err := parseYAML(content)
	if err != nil {
		//nolint:nilerr // Settle answers for a file that does not read.
		return content, nil, nil
	}
	ours := map[string]bool{}
	for _, was := range writtenIn(root, nil) {
		ours[pathKey(append(slices.Clone(was.in), was.name))] = true
	}
	var out []goneSetting
	settings := slices.Concat(r.addressNames(), r.keyNames())
	var under func(value any, at []any, part bool)
	under = func(value any, at []any, part bool) {
		switch value := value.(type) {
		case []any:
			for i, item := range value {
				under(item, append(at, i), part)
			}
		case map[string]any:
			// IN NO PART OF THE PROFILE'S one counts beside a provider alone, by its name.
			part = part || textOf(value[r.Provider]) != ""
			for _, name := range slices.Sorted(maps.Keys(value)) {
				to := below(at, name)
				texts := textsOf(value[name])
				switch {
				case ours[pathKey(to)]:
				case len(texts) == 0:
					under(value[name], to, part)
				case part && (slices.Contains(settings, name) || r.namesVariables(name) || refersOrHolds(texts, by)):
					out = append(out, goneSetting{path: slices.Clone(to), why: whyAll})
				}
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(doc)) {
		texts := textsOf(doc[name])
		switch {
		case len(texts) == 0:
			under(doc[name], []any{name}, slices.ContainsFunc(r.Parts, func(part AddressPart) bool {
				top, _, _ := strings.Cut(part.Part, ".")
				return top == name
			}))
		case slices.Contains(settings, name) || r.Variables && r.saysWho(name) || refersOrHolds(texts, by):
			out = append(out, goneSetting{path: []any{name}, why: whyAll})
		}
	}
	if len(out) == 0 {
		return content, nil, nil
	}
	place := r.placing(content)
	for _, one := range out {
		taken = append(taken, TakenOut{Setting: place(one.path), Why: one.why})
	}
	taken = taken.sorted()
	if rest, err = settingsOut(content, out); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", someOf(taken.Settings()), err)
	}
	return rest, taken, nil
}

// saysWho reports whether the variable name is a key's or an address's by its name.
func (r AddressRule) saysWho(name string) bool {
	if r.IsKey(name) {
		return true
	}
	for _, route := range r.Routes {
		if standsIn(route.Address, name) || standsIn(route.Endpoint, name) {
			return true
		}
	}
	return false
}

// refersOrHolds reports whether text refers to a variable or holds a key of by's.
func refersOrHolds(text string, by Launched) bool {
	return strings.Contains(text, "$") || len(by.keysIn(text)) > 0
}

// textsOf is what value says where it is a text, or a list of nothing else, "" for any other.
func textsOf(value any) string {
	list, isList := value.([]any)
	if !isList {
		return textOf(value)
	}
	var texts []string
	for _, item := range list {
		text := textOf(item)
		if text == "" {
			return ""
		}
		texts = append(texts, text)
	}
	return strings.Join(texts, "\n")
}
