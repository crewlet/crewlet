package harnessprofile

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// writtenMark begins the comment beside an address the launch wrote into a harness's settings.
// IT NAMES THAT ADDRESS, by which a later launch knows its own: a harness that changes the value
// may keep the comment beside it, and an address that differs is a person's.
const writtenMark = "# Written by Crewlet: "

// The rest of that comment, beside the launch's own address and a provider's usual one.
const (
	writtenRest = ", the address this key's sign-in was configured with."
	usualRest   = ", this provider's own address, for the key named here."
)

// Settled is an [AddressFile]'s content as a launch leaves it.
type Settled struct {
	Content []byte

	// TakenOut is each setting commented out ([AddressRule.LessAddress]).
	TakenOut AllTakenOut

	// Written is each address written in, `setting: "${VARIABLE}"`, or a provider's usual
	// one as it is.
	Written []string

	// LeftOnly reports that Content differs only by entries a save during a run before left
	// empty ([AddressRule.lessLeftOver]), which may stay where the file can't be changed.
	LeftOnly bool
}

// Settle is content held to the address of each sign-in by brings: what names another is
// commented out, and an entry of [AddressPart.WriteAddress] that has none is given the
// launch's.
//
// Beside a key of a person's own that needs an address it is the provider's usual one
// ([AddressPart.KeyNeedsAddress]).
//
// The launch's is written as a REFERENCE to the launch's variable, which follows the entry's address
// when that changes. A line an earlier launch wrote is taken back first where this one
// would not write it ([AddressRule.LessWritten]).
func (r AddressRule) Settle(content []byte, by Launched, between *AddressNames) (Settled, error) {
	less := r.lessLeftOver(content, by, between)
	out, err := r.settled(less, by, between)
	out.LeftOnly = err == nil && !bytes.Equal(less, content) && bytes.Equal(out.Content, less)
	return out, err
}

// lessLeftOver is content without each entry for a provider the launch states that is a mapping of
// nothing: WHAT A RUN'S SAVE LEFT EMPTY OF ITS OWN SETTINGS, AND NO CLEAR TOOK OUT, since the run was
// killed. It goes before the rest is judged, or a mark would keep what is the engine's own in a
// person's file for good. A file it can't be taken out of as lines is as it was.
func (r AddressRule) lessLeftOver(content []byte, by Launched, between *AddressNames) []byte {
	if r.dotenv() || len(r.Stated(by)) == 0 {
		return content
	}
	doc, err := between.parsed(content)
	if err != nil {
		return content // The judging says so.
	}
	var left []goneSetting
	for _, part := range r.Parts {
		section, _ := doc[part.Part].(map[string]any)
		if part.Entries != EntriesEndpoint || len(section) == 0 {
			continue
		}
		var entries []goneSetting
		for name, entry := range section {
			if hollow(entry) && r.statedAs(name, by, between) {
				entries = append(entries, goneSetting{path: []any{part.Part, name}})
			}
		}
		if len(entries) == len(section) {
			entries = []goneSetting{{path: []any{part.Part}}}
		}
		left = append(left, entries...)
	}
	if len(left) == 0 {
		return content
	}
	if rest, err := linesCommented(content, left); err == nil {
		return rest
	}
	if lines, err := blockwise(content, left); err == nil {
		if rest, err := linesCommented(lines, left); err == nil {
			return rest
		}
	}
	return content
}

// hollow reports whether value is a mapping that says nothing, as the box's script asks it.
func hollow(value any) bool {
	held, is := value.(map[string]any)
	for _, v := range held {
		is = is && hollow(v)
	}
	return is
}

// settled is [AddressRule.Settle] of a file with nothing left over in it.
func (r AddressRule) settled(content []byte, by Launched, between *AddressNames) (Settled, error) {
	content, err := r.LessWritten(content, by, between)
	if err != nil {
		return Settled{}, err
	}
	out := Settled{}
	if out.Content, out.TakenOut, err = r.LessAddress(content, by, between); err != nil || r.dotenv() {
		return out, err
	}
	doc, err := between.parsed(out.Content)
	if err != nil {
		//nolint:nilerr // It names no address and no key, or LessAddress had refused it.
		return out, nil
	}
	adds := r.unaddressed(doc, r.Knowing(by, between), between)
	var unset []goneSetting
	for _, add := range adds {
		for name, why := range add.less {
			unset = append(unset, goneSetting{path: append(slices.Clone(add.in), name), why: why})
		}
	}
	entries := r.emptied(doc, unset, by, between)
	if len(adds)+len(entries) == 0 {
		return out, nil
	}
	adds = slices.DeleteFunc(adds, func(add addedSetting) bool { return add.name == "" })
	var unknown []string
	place := r.placing(out.Content)
	for _, add := range adds {
		value := add.value
		if value == "" {
			value, unknown = "<the address of "+add.usual+">", append(unknown, add.usual)
		}
		out.Written = append(out.Written, place(append(slices.Clone(add.in), add.name))+`: "`+value+`"`)
	}
	if len(unknown) > 0 {
		return out, fmt.Errorf("the harness in the box does not say where it calls %s", strings.Join(unknown, ", "))
	}
	if len(unset)+len(entries) > 0 {
		for _, one := range unset {
			out.TakenOut = append(out.TakenOut, TakenOut{Setting: place(one.path), Why: one.why})
		}
		out.TakenOut = out.TakenOut.sorted()
		if out.Content, err = entriesOut(out.Content, unset, entries); err != nil {
			return out, fmt.Errorf("%s: %w", someOf(out.TakenOut.Settings()), err)
		}
	}
	if out.Content, err = settingsAdded(out.Content, r.Provider, adds); err != nil {
		return out, fmt.Errorf("%s: %w", someOf(out.Written), err)
	}
	return out, nil
}

// addedSetting is a setting to write into the mapping at in, which may be empty or not
// there yet.
type addedSetting struct {
	in          []any
	name, value string

	// usual is the provider whose usual address it is, empty for the launch's own. Its
	// value is empty where the harness did not say it.
	usual string

	// less is each setting beside it to be commented out, with why: one whose key the harness
	// takes for none, or, with no name, a key that needs an address the launch can't write.
	less map[string]string
}

// goneEntry is an entry, or the part it is the only one of, and the settings that are all it holds.
type goneEntry struct {
	path     []any
	settings []goneSetting
}

// statedAs reports whether an entry by name is one of a provider the launch states
// ([AddressRule.Stated]), under any name of its.
func (r AddressRule) statedAs(name string, by Launched, between *AddressNames) bool {
	id, _ := between.id(endpointName(name))
	return slices.ContainsFunc(r.Stated(by), func(one StatedSignIn) bool { return one.Provider == endpointName(name) || one.Provider == id })
}

// emptied is each entry of doc for a provider the launch states that says nothing once gone is taken
// out of it, and in their place the part that holds no other.
func (r AddressRule) emptied(doc map[string]any, gone []goneSetting, by Launched, between *AddressNames) []goneEntry {
	var all []goneEntry
	for _, part := range r.Parts {
		section, _ := doc[part.Part].(map[string]any)
		if part.Entries != EntriesEndpoint || len(section) == 0 {
			continue
		}
		whole := goneEntry{path: []any{part.Part}}
		var entries []goneEntry
		for _, name := range slices.Sorted(maps.Keys(section)) {
			held, isMap := section[name].(map[string]any)
			if !isMap && section[name] != nil || !r.statedAs(name, by, between) {
				continue
			}
			one, says := goneEntry{path: []any{part.Part, name}}, false
			for setting, value := range held {
				at := slices.IndexFunc(gone, func(g goneSetting) bool { return slices.Equal(g.path, append(slices.Clone(one.path), setting)) })
				if at >= 0 {
					one.settings = append(one.settings, gone[at])
				} else if value = emptyAsNone(value); value != nil && value != "" {
					says = true
				}
			}
			if !says {
				entries, whole.settings = append(entries, one), append(whole.settings, one.settings...)
			}
		}
		if len(entries) == len(section) {
			entries = []goneEntry{whole}
		}
		all = append(all, entries...)
	}
	return all
}

// entriesOut is content with each of settings commented out, and WITH THEM THE ENTRY THAT HOLDS NOTHING
// ELSE, its name's line too: of one left empty a harness's own save makes what its next start can't
// read. Its mark names each setting by its place, and the part its lines belong under where that stays.
func entriesOut(content []byte, settings []goneSetting, entries []goneEntry) ([]byte, error) {
	if len(entries) == 0 {
		return settingsOut(content, settings)
	}
	doc, err := decodeYAML(content)
	if err != nil {
		return nil, err
	}
	out, called := withPlaces(content, settings), entryNames{}
	for _, entry := range entries {
		var names []string
		for _, one := range entry.settings {
			names = append(names, called.standsAt(doc, one.path))
			out = slices.DeleteFunc(out, func(alone goneSetting) bool { return slices.Equal(alone.path, one.path) })
		}
		slices.Sort(names)
		under := ""
		if len(entry.path) > 1 {
			under = called.standsAt(doc, entry.path[:len(entry.path)-1])
		}
		out = append(out, goneSetting{path: entry.path, why: whyEntry(names, under)})
	}
	if rest, err := linesCommented(content, out); err == nil {
		return rest, nil
	}
	if lines, err := blockwise(content, out); err == nil {
		if rest, err := linesCommented(lines, out); err == nil {
			return rest, nil
		}
	}
	return settingsOut(content, settings)
}

func (s addedSetting) mark() string {
	if s.usual != "" {
		return writtenMark + s.value + usualRest
	}
	return writtenMark + s.value + writtenRest
}

// stands reports whether was, as an earlier launch wrote it, is what this one would write.
// A usual address the harness did not say this time stands.
func (s addedSetting) stands(was addedSetting) bool {
	return slices.Equal(s.in, was.in) && s.name == was.name && (s.usual == "") == (was.usual == "") && (s.value == was.value || s.value == "")
}

// unaddressed is the address each entry of [AddressPart.WriteAddress] in doc lacks, where
// the launch brings its key and says one.
func (r AddressRule) unaddressed(doc map[string]any, by Launched, between *AddressNames) []addedSetting {
	var adds []addedSetting
	r.addressable(doc, by, between, func(entry map[string]any, at []any, part AddressPart, keys []string, id string) {
		adds = append(adds, r.lacks(entry, at, part, keys, id, by, between)...)
	})
	return append(adds, r.lentAddress(doc, by, between)...)
}

// lentAddress is each key setting, or command that prints a key, of an endpoint in doc with no
// address that has a name of a provider the launch states ([AddressRule.Stated]), and what goes
// with an address there ([AddressPart.WithAddress]). THE RUN'S OWN SETTINGS MAY GIVE THAT ENTRY AN
// ADDRESS, so each is commented out, and an entry that holds nothing else whole: what they state in
// a line's place, the harness leaves out of the file when it saves its settings.
func (r AddressRule) lentAddress(doc map[string]any, by Launched, between *AddressNames) []addedSetting {
	var less []addedSetting
	for _, part := range r.Parts {
		section, _ := doc[part.Part].(map[string]any)
		if part.Entries != EntriesEndpoint {
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(section)) {
			entry, _ := section[name].(map[string]any)
			says := func(setting string) bool { return textOf(entry[setting]) != "" }
			if !r.statedAs(name, by, between) || slices.ContainsFunc(part.Address, says) {
				continue
			}
			goes := map[string]string{}
			for _, setting := range slices.Concat(part.Key, r.KeyCommand, part.WithAddress) {
				if emptyAsNone(entry[setting]) != nil && entry[setting] != "" {
					goes[setting] = whyBeside
				}
			}
			if len(goes) > 0 {
				less = append(less, addedSetting{in: []any{part.Part, name}, less: goes})
			}
		}
	}
	return less
}

// addressable visits each entry of doc the launch may write an address into, at its place,
// with the keys that may sign its calls and its route's id, empty for a vendor's.
func (r AddressRule) addressable(doc map[string]any, by Launched, between *AddressNames,
	visit func(entry map[string]any, at []any, part AddressPart, keys []string, id string)) {

	for _, part := range r.Parts {
		if len(part.WriteAddress) == 0 {
			continue
		}
		var value any = doc
		var at []any
		for _, step := range strings.Split(part.Part, ".") {
			in, _ := value.(map[string]any)
			value, at = in[step], append(at, step)
		}
		if part.Entries == EntriesVendor {
			section, _ := value.(map[string]any)
			for _, vendor := range part.WriteAddress {
				entry, isEntry := section[vendor].(map[string]any)
				if !isEntry && (section[vendor] != nil || !strings.EqualFold(r.calledOne(textOf(section[r.Provider]), by, between), vendor)) {
					continue
				}
				signed := slices.DeleteFunc(slices.Clone(by.Keys), func(key string) bool {
					return vendorOf(key) != vendorNamed(vendor)
				})
				visit(entry, append(slices.Clone(at), vendor), part, signed, "")
			}
			continue
		}
		walk := addressWalk{parts: r.partSteps(), depth: len(at)}
		writes := part.minds()
		var under func(value any, at []any)
		under = func(value any, at []any) {
			switch value := value.(type) {
			case []any:
				for i, item := range value {
					under(item, append(at, i))
				}
			case map[string]any:
				name := strings.ToLower(r.calledOne(textOf(value[r.Provider]), by, between))
				id := name
				if known, ok := between.id(name); ok {
					id = known
				}
				// AN ENDPOINT OF A PERSON'S OWN BY THAT NAME says its address itself.
				if slices.Contains(writes, id) && !between.declares(name) {
					visit(value, slices.Clone(at), part, by.Keys, id)
				}
				for _, name := range slices.Sorted(maps.Keys(value)) {
					switch value[name].(type) {
					case []any, map[string]any:
						if to := below(at, name); !walk.isPart(to) {
							under(value[name], to)
						}
					}
				}
			}
		}
		under(value, at)
	}
}

// minds is each provider or vendor whose entries there a launch may write an address into, or
// take a key out of that has none.
func (p AddressPart) minds() []string {
	return slices.Concat(p.WriteAddress, p.KeyNeedsAddress, p.KeyNeverAlone, p.ChainNeedsAddress, p.ChainNeverAlone)
}

// writesFor is each provider or vendor the launch minds an entry of that has no address,
// wherever in the file one stands ([AddressRule.unaddressed]).
func (r AddressRule) writesFor(by Launched) []string {
	var names []string
	for _, part := range r.Parts {
		for _, name := range part.minds() {
			for _, route := range r.Routes {
				signs := route.ID == name && route.takes(by.Keys) || part.Entries == EntriesVendor && slices.ContainsFunc(by.Keys, func(key string) bool {
					return slices.Contains(route.Signs, key) && vendorOf(key) == vendorNamed(name)
				})
				if signs && slices.ContainsFunc(route.Address, by.says) {
					names = append(names, name)
				}
			}
		}
	}
	return names
}

// lacks is the address entry, the mapping at in, lacks where one of keys signs its calls in:
// the launch's for the route id, or, for "", for the first of the key's own. ONE WITH A KEY
// OF A PERSON'S OWN LACKS NONE of the launch's: that key is its provider's. So is a variable
// of theirs named under any setting. A setting whose key the harness takes for none is to go
// ([AddressRule.AsksOwn]).
func (r AddressRule) lacks(entry map[string]any, in []any, part AddressPart, keys []string, id string,
	by Launched, between *AddressNames) []addedSetting {

	if slices.ContainsFunc(part.Address, func(name string) bool { return textOf(entry[name]) != "" }) {
		return nil
	}
	unset, needs := map[string]string{}, HoldsKey
	if id == "" {
		needs = HoldsText // A vendor's entry sends its own as it is.
	}
	var own []string
	var held bool
	for _, name := range slices.Sorted(maps.Keys(entry)) {
		text := strings.TrimSpace(textOf(entry[name]))
		isKey := slices.Contains(r.keyNames(), name)
		if text == "" || name == r.Provider || !isKey && (!r.namesVariables(name) || between.holding(text, by) < HoldsKey) {
			continue
		}
		key := ownKey{variable: r.variable(name, text), text: text}
		switch {
		case len(by.keysNamed(text, r.namesVariables(name))) > 0:
			held = true
		case id == "" && !slices.Contains(part.Key, name):
			unset[name] = whyUnread
		case isKey && key.holding(by, between) < needs:
			unset[name] = whyNone(key.variable != "", key.holding(by, between))
		default:
			own = append(own, name)
		}
	}
	if len(own) > 0 {
		for _, name := range own {
			if slices.Contains(part.KeyUnsure, name) {
				unset[name] = whyUnsure
			}
		}
		unsure := slices.ContainsFunc(own, func(name string) bool { return slices.Contains(part.KeyUnsure, name) })
		own = slices.DeleteFunc(own, func(name string) bool { return !slices.Contains(part.Key, name) })
		if held || len(own) == 0 && !unsure { // Or the harness reads none of them there.
			return nil
		}
		return r.lacksUsual(own, unset, in, part, id, by, between)
	}
	if id != "" && !slices.Contains(part.WriteAddress, id) {
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(r.Routes)) {
		route := r.Routes[name]
		if id != "" && name != id || !route.takes(keys) || between.theirs(route, by) || id == "" && !slices.ContainsFunc(route.Signs, func(key string) bool { return slices.Contains(keys, key) }) {
			continue
		}
		for _, variable := range route.Address {
			if by.says(variable) {
				return []addedSetting{{in: in, name: part.Address[0], value: "${" + variable + "}", less: unset}}
			}
		}
	}
	return nil
}

// lacksUsual is the usual address of the provider id, which the mapping at in needs beside own,
// each setting there with a key of a person's own ([AddressPart.KeyNeedsAddress]), without
// those of unset. WHERE NONE IS TO BE WRITTEN each of own goes ([AddressPart.KeyNeverAlone]), as
// where the harness answers that it has none, and on a release where such a key does not sign beside an address either, and beside none of own
// ([AddressPart.KeyUnsure]) none is written. None where the launch signs in there itself, or
// brings no key and address of the provider's.
func (r AddressRule) lacksUsual(own []string, unset map[string]string, in []any, part AddressPart, id string,
	by Launched, between *AddressNames) []addedSetting {

	needs, alone := part.usualFor(in)
	route, never := r.Routes[id], slices.Contains(alone, id)
	if !never && !slices.Contains(needs, id) || !part.isEntry(in) || !route.takes(by.Keys) ||
		between.theirs(route, by) || !by.places(route) {
		return nil
	}
	home, answered := between.Homes[id]
	if since, later := part.KeySignsSince[id]; never || later && !ReleaseAtLeast(between.Release, since) || answered && home == "" {
		for _, name := range own {
			unset[name] = whyBeside
		}
		return []addedSetting{{in: in, less: unset}}
	}
	if home != "" && by.names(home, route) {
		return nil
	}
	if len(own) == 0 {
		return []addedSetting{{in: in, usual: id, less: unset}}
	}
	return []addedSetting{{in: in, name: part.Address[0], value: home, usual: id, less: unset}}
}

// usualFor is the providers whose usual address the mapping at in needs beside a key of a
// person's own, and those whose key can't stand there without one: p's, or for an entry of a
// list within it those of its chain, where p has any.
func (p AddressPart) usualFor(in []any) (needs, never []string) {
	if _, listed := in[len(in)-1].(int); listed && strings.HasPrefix(pathText(in), p.Part+".") &&
		len(p.ChainNeedsAddress)+len(p.ChainNeverAlone) > 0 {
		return p.ChainNeedsAddress, p.ChainNeverAlone
	}
	return p.KeyNeedsAddress, p.KeyNeverAlone
}

// isEntry reports whether the mapping at in is p's own, one of a list within it, or one p holds by
// a name of its own ([AddressPart.KeyUnsure]).
func (p AddressPart) isEntry(in []any) bool {
	at := pathText(in)
	if _, listed := in[len(in)-1].(int); listed {
		return strings.HasPrefix(at, p.Part+"[") || strings.HasPrefix(at, p.Part+".")
	}
	if len(p.KeyUnsure) > 0 {
		return len(in) == 1+len(strings.Split(p.Part, "."))
	}
	return at == p.Part
}

// AsksOwn is each variable that a key setting of content names, or that one a file sets
// refers to, sorted: the box's login shell may set it, or set it anew ([AddressNames.Own]).
// None that the login's file sets, or that isn't written as a variable's name.
func (r AddressRule) AsksOwn(content []byte, by Launched, between *AddressNames) []string {
	if r.dotenv() {
		return nil
	}
	doc, err := between.parsed(content)
	if err != nil {
		return nil // Settle answers for it.
	}
	known, writes := r.Knowing(by, between), r.writesFor(by)
	var names []string
	asked := map[string]bool{}
	ask := func(variable string) {
		if !asked[variable] && len(known.carries(variable)) == 0 {
			names = append(names, between.unsaid(variable)...)
		}
		asked[variable] = true
	}
	for _, p := range r.places(doc, known, between) {
		for _, key := range p.own {
			ask(key.variable)
		}
	}
	keyNames := r.keyNames()
	r.addressable(doc, known, between, func(entry map[string]any, _ []any, _ AddressPart, _ []string, id string) {
		if !slices.Contains(writes, id) {
			return
		}
		for _, name := range keyNames {
			ask(r.variable(name, textOf(entry[name])))
		}
	})
	slices.Sort(names)
	return slices.Compact(names)
}

// AsksKeys is each variable the box's login shell is asked for whose key signs the calls of
// a route by brings a key for, sorted: that key itself, by the run's environment, WHICH A
// SHELL PROFILE MAY SET ANEW, and what the harness may sign that route in by instead. None
// that the login's file sets, which is read over the shell.
func (r AddressRule) AsksKeys(by Launched, between *AddressNames) []string {
	var names []string
	for _, key := range by.Keys {
		if by.Env[key] != "" {
			names = append(names, key)
		}
		for _, route := range r.routesOf(key) {
			for _, other := range between.keysOf(route, by) {
				names = append(names, other, numberedNext(other)) // The harness looks for none past one that is missing.
			}
		}
	}
	var asks []string
	for _, name := range names {
		asks = append(asks, between.unsaid(name)...)
	}
	slices.Sort(asks)
	return slices.Compact(asks)
}

// AsksAddresses is each variable the box's login shell is asked for that says where a
// provider's calls go, or that a name in the files refers to, sorted: a profile may set it,
// over the launch's.
func (r AddressRule) AsksAddresses(between *AddressNames) []string {
	names := between.AsksNamed()
	for _, route := range r.Routes {
		names = append(names, route.addresses()...)
	}
	names = slices.DeleteFunc(names, func(name string) bool { return !variableName().MatchString(name) })
	slices.Sort(names)
	return slices.Compact(names)
}

// Held is each variable that says where the calls go which a key by brings may sign, by known
// ([AddressRule.Knowing]), as a run sets it once its login shell has read its profile, "" for
// one it takes away: the launch's own, or what that shell has where a file might say it too
// ([AddressRule.moves]). moved is those the shell has another value of that doesn't stay,
// sorted. EACH ONE, NOT THOSE ALONE: a profile may set another in the run than it did when it
// was asked.
func (r AddressRule) Held(by Launched, between *AddressNames) (held map[string]string, moved []string) {
	held = map[string]string{}
	for _, route := range r.Routes {
		signs := by.signerOf(route) != "" || route.takes(by.Keys)
		if !signs && !route.ByHost && !slices.ContainsFunc(by.past, route.isSignedBy) {
			continue
		}
		for _, name := range route.addresses() {
			if !variableName().MatchString(name) {
				continue
			}
			value, differs := between.Shell[name]
			if goes := differs && (value != "" && r.sendsTo(name, value, by, between) || value == "" && signs); goes || !differs {
				value = by.Env[name]
				if goes {
					moved = append(moved, name)
				}
			}
			held[name] = value
		}
	}
	slices.Sort(moved)
	return held, slices.Compact(moved)
}

// BringsAddress reports whether by brings a route's key and says where its calls go.
func (r AddressRule) BringsAddress(by Launched) bool {
	for _, route := range r.Routes {
		if route.takes(by.Keys) && by.places(route) {
			return true
		}
	}
	return false
}

// unsaid is each variable that the box's login shell has to say what variable holds by:
// itself, and those that what a file sets it to refers to.
func (n *AddressNames) unsaid(variable string) []string {
	end, names := n.over[variable], []string{variable}
	if end.sure {
		names = nil // Read over whatever the shell sets.
	}
	for _, value := range slices.Concat(end.values, n.fills[variable]) {
		for _, ref := range braced().FindAllStringSubmatch(value, -1) {
			names = append(names, ref[1])
		}
	}
	return slices.DeleteFunc(names, func(name string) bool { return !variableName().MatchString(name) })
}

// variableName finds a text that is a variable's name.
var variableName = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`) })

// AsksUsual is each provider whose usual address Settle needs for content, by its route's
// id, sorted.
func (r AddressRule) AsksUsual(content []byte, by Launched, between *AddressNames) []string {
	if r.dotenv() {
		return nil
	}
	doc, err := between.parsed(content)
	if hasWritten(content) {
		var root *yaml.Node
		if doc, root, err = parseYAML(content); err == nil {
			for _, was := range writtenIn(root, nil) {
				dropValue(doc, append(slices.Clone(was.in), was.name))
			}
		}
	}
	if err != nil {
		return nil // Settle answers for a file that does not read.
	}
	var ids []string
	for _, add := range r.unaddressed(doc, r.Knowing(by, between), between) {
		if add.usual != "" {
			ids = append(ids, add.usual)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// says reports whether the launch itself sets variable.
func (l Launched) says(variable string) bool { return l.Env[variable] != "" || l.Login[variable] != "" }

// hasWritten reports whether content may hold an address that an earlier launch wrote.
func hasWritten(content []byte) bool {
	return bytes.Contains(content, []byte(writtenMark))
}

// LessWritten is content without each address an earlier launch wrote that by would not
// write today: it brings no such address, which leaves a reference nothing sets, or the
// entry has another provider since, or a key of a person's own.
func (r AddressRule) LessWritten(content []byte, by Launched, between *AddressNames) ([]byte, error) {
	if r.dotenv() || !hasWritten(content) {
		return content, nil
	}
	doc, root, err := parseYAML(content)
	if err != nil {
		return nil, fmt.Errorf("reading it as YAML: %w", err)
	}
	written := writtenIn(root, nil)
	bare, err := decodeYAML(content)
	if err != nil {
		return nil, err
	}
	for _, was := range written {
		dropValue(bare, append(slices.Clone(was.in), was.name))
	}
	adds := map[string]addedSetting{} // One for each entry.
	for _, add := range r.unaddressed(bare, r.Knowing(by, between), between) {
		adds[pathKey(add.in)] = add
	}
	var stale [][]any
	for _, was := range written {
		if add, adds := adds[pathKey(was.in)]; !adds || !add.stands(was) {
			stale = append(stale, append(slices.Clone(was.in), was.name))
		}
	}
	if len(stale) == 0 {
		return content, nil
	}
	lines, nodes := bytes.SplitAfter(content, []byte("\n")), nodesOf{}
	for _, path := range stale {
		if key := nodes.keyAt(root, path); key != nil && key.Line <= len(lines) {
			lines[key.Line-1] = nil
		}
		dropValue(doc, path)
	}
	rest := bytes.Join(lines, nil)
	if now, err := decodeYAML(rest); err == nil && reflect.DeepEqual(emptyAsNone(now), emptyAsNone(doc)) {
		return rest, nil
	}
	whole, nodes := writtenOut(root), nodesOf{}
	drop := map[*yaml.Node]bool{}
	for _, path := range stale {
		if key := nodes.keyAt(whole, path); key != nil {
			drop[key] = true
		}
	}
	for in := range nodes { // Each mapping that holds one was looked through.
		var kept []*yaml.Node
		for i := 0; i+1 < len(in.Content); i += 2 {
			if !drop[in.Content[i]] {
				kept = append(kept, in.Content[i], in.Content[i+1])
			}
		}
		in.Content = kept
	}
	return encodedAs(whole, doc)
}

// writtenIn is each address in node, which is at at, an earlier launch wrote.
func writtenIn(node *yaml.Node, at []any) []addedSetting {
	var found []addedSetting
	switch node = bodyOf(node); {
	case node == nil:
	case node.Kind == yaml.SequenceNode:
		for i, item := range node.Content {
			found = append(found, writtenIn(item, append(at, i))...)
		}
	case node.Kind == yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			for _, one := range []addedSetting{{}, {usual: "one"}} {
				if one.value = value.Value; one.value != "" && value.LineComment == one.mark() {
					one.in, one.name = slices.Clone(at), keyName(key)
					found = append(found, one)
				}
			}
			if len(value.Content) > 0 {
				found = append(found, writtenIn(value, append(at, keyName(key)))...)
			}
		}
	}
	return found
}

// settingsAdded is content with adds, held to mean what it did beside them: a line for
// each, or the file written anew where one has no place for a line.
func settingsAdded(content []byte, provider string, adds []addedSetting) ([]byte, error) {
	doc, root, err := parseYAML(content)
	if err != nil {
		return nil, err
	}
	for _, add := range adds {
		setValue(doc, add)
	}
	if rest, ok := linesAdded(content, root, provider, adds); ok {
		if now, err := decodeYAML(rest); err == nil && reflect.DeepEqual(now, doc) {
			return rest, nil
		}
	}
	whole, nodes := writtenOut(root), nodesOf{}
	for _, add := range adds {
		in := bodyOf(whole)
		for _, step := range add.in {
			unflowed(in)
			next := nodes.under(in, step)
			if name, isName := step.(string); isName && next == nil && in.Kind == yaml.MappingNode {
				next = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
				nodes[in][name] = len(in.Content)
				in.Content = append(in.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}, next)
			}
			if next == nil {
				return nil, errNotRight
			}
			if next.ShortTag() == "!!null" {
				*next = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", HeadComment: next.HeadComment, FootComment: next.FootComment}
			}
			in = next
		}
		unflowed(in)
		value := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: add.value, LineComment: add.mark()}
		if at := nodes.keyIndex(in, add.name); at >= 0 { // Empty, a note of what it was above it.
			in.Content[at].HeadComment = commentsOf(in.Content[at].HeadComment, in.Content[at+1].LineComment)
			in.Content[at+1] = value
			continue
		}
		in.Content = append(in.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: add.name}, value)
	}
	return encodedAs(whole, doc)
}

// linesAdded is content with a line for each of adds: below the setting provider, which
// names the entry's, or above the entry's first.
func linesAdded(content []byte, root *yaml.Node, provider string, adds []addedSetting) ([]byte, bool) {
	setting := func(in *yaml.Node, name string) (*yaml.Node, bool) {
		if in = bodyOf(in); in == nil || in.Kind != yaml.MappingNode || in.Style&yaml.FlowStyle != 0 || len(in.Content) == 0 {
			return nil, false
		}
		for i := 0; i+1 < len(in.Content); i += 2 {
			if in.Content[i].Value == name {
				return in.Content[i], true
			}
		}
		return in.Content[0], false
	}
	lines := bytes.SplitAfter(content, []byte("\n"))
	above, below, nodes := map[int][]string{}, map[int][]string{}, nodesOf{}
	for _, add := range adds {
		line := func(column int) string {
			return strings.Repeat(" ", column-1) + add.name + `: "` + add.value + `" ` + add.mark()
		}
		in := nodes.at(root, add.in)
		if key, named := setting(in, provider); key != nil {
			if named {
				below[key.Line] = append(below[key.Line], line(key.Column))
			} else {
				above[key.Line] = append(above[key.Line], line(key.Column))
			}
			continue
		}
		own, isName := add.in[len(add.in)-1].(string)
		switch {
		case !isName || in != nil && in.ShortTag() != "!!null":
			return nil, false
		case in != nil:
			key := nodes.keyAt(root, add.in)
			below[key.Line] = append(below[key.Line], line(key.Column+2))
		default:
			key, named := setting(nodes.at(root, add.in[:len(add.in)-1]), provider)
			if !named {
				return nil, false
			}
			below[key.Line] = append(below[key.Line], strings.Repeat(" ", key.Column-1)+own+":", line(key.Column+2))
		}
	}
	var rest []byte
	for i, text := range lines {
		end := "\n"
		if bytes.HasSuffix(text, []byte("\r\n")) {
			end = "\r\n"
		}
		for _, line := range above[i+1] {
			rest = append(rest, line+end...)
		}
		rest = append(rest, text...)
		if len(below[i+1]) > 0 && !bytes.HasSuffix(text, []byte("\n")) {
			rest = append(rest, end...)
		}
		for _, line := range below[i+1] {
			rest = append(rest, line+end...)
		}
	}
	return rest, true
}

// encodedAs is node as text, which has to read as doc.
func encodedAs(node *yaml.Node, doc map[string]any) ([]byte, error) {
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(node); err != nil {
		return nil, err
	}
	now, err := decodeYAML(out.Bytes())
	if err != nil || !reflect.DeepEqual(emptyAsNone(now), emptyAsNone(doc)) {
		return nil, errors.Join(errors.New("it could not be changed there and all else left as it is"), err)
	}
	return out.Bytes(), nil
}

// emptyAsNone is value with nil for each mapping that holds nothing, as a harness reads one.
func emptyAsNone(value any) any {
	switch value := value.(type) {
	case map[string]any:
		if len(value) == 0 {
			return nil
		}
		out := make(map[string]any, len(value))
		for key, v := range value {
			out[key] = emptyAsNone(v)
		}
		return out
	case []any:
		out := make([]any, len(value))
		for i, v := range value {
			out[i] = emptyAsNone(v)
		}
		return out
	}
	return value
}

// setValue sets add in doc, its parent made where it is not there or empty.
func setValue(doc map[string]any, add addedSetting) {
	var in any = doc
	for _, step := range add.in {
		switch step := step.(type) {
		case string:
			held := in.(map[string]any)
			if held[step] == nil {
				held[step] = map[string]any{}
			}
			in = held[step]
		case int:
			in = in.([]any)[step]
		}
	}
	in.(map[string]any)[add.name] = add.value
}
