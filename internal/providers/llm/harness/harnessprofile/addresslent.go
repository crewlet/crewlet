package harnessprofile

import (
	"maps"
	"slices"
	"strings"
)

// Knowing is by, knowing each variable that holds a key of by's: one of the run's
// environment, by its value, or of the launch's files, IN AS MANY STEPS AS IT TAKES.
//
// A LOGIN'S FILE IS READ OVER THE ENVIRONMENT: a key it sets to something else, an empty
// value too, is by's no longer, and what it is set to may be another of by's.
//
// A LINE THAT GIVES A KEY OF BY'S TO ANOTHER PROVIDER THAT IS CALLED ELSEWHERE GOES
// ([AddressNames.strays]), and all is read as if it weren't there: without the address
// beside it, that provider is called at its own. One the environment sets has no line, and
// still holds the key.
func (r AddressRule) Knowing(by Launched, between *AddressNames) Launched {
	known := r.learnt(by, between)
	between.place(known)
	for _, name := range known.lent() {
		if between.strays(r, name, known) {
			by.astray = append(slices.Clone(by.astray), name)
		}
	}
	if len(by.astray) > 0 {
		// WHAT ANOTHER THAT GOES CARRIES IS GONE TOO, so a line that names one stays.
		by.also = maps.Clone(known.also)
		maps.DeleteFunc(by.also, func(name string, _ []string) bool { return slices.Contains(by.astray, name) })
		known = r.learnt(by, between)
		between.place(known)
	}
	return known
}

// learnt is by with what each variable carries, and past each key of by's that a login's
// file or the box's login shell sets to something else: ONLY WHERE EVERY READING OF THE
// FILE SAYS SO ([setTo]). One that goes past may make another do so.
func (r AddressRule) learnt(by Launched, between *AddressNames) Launched {
	between.settle(by)
	by.past = nil
	for _, key := range by.Keys {
		if _, changed := between.Own[key]; changed && !between.over[key].sure {
			by.past = append(by.past, key)
		}
	}
	for keys := by.Keys; ; {
		by.Keys = slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return slices.Contains(by.past, key) })
		r.learn(&by, between)
		past := len(by.past)
		for _, key := range by.Keys {
			if end := between.over[key]; end.sure && !slices.ContainsFunc(end.values, func(value string) bool {
				return slices.Contains(by.loadedIn(value), key)
			}) {
				by.past = append(by.past, key)
			}
		}
		if len(by.past) == past {
			return by
		}
	}
}

// learn has by know what each variable carries. A key a route is signed in by stands for
// itself alone, two of one value too, until a login's file sets it to another.
func (r AddressRule) learn(by *Launched, between *AddressNames) {
	by.also = map[string][]string{}
	learn := func(name, value string) bool {
		held := by.keysIn(value)
		if _, set := between.over[name]; slices.Contains(by.Keys, name) && len(r.routesOf(name)) > 0 &&
			(!set || slices.Contains(held, name)) {
			return false
		}
		keys := slices.DeleteFunc(held, func(key string) bool { return slices.Contains(by.also[name], key) })
		by.also[name] = append(by.also[name], keys...)
		return len(keys) > 0
	}
	for name, value := range by.Env {
		if _, changed := between.Own[name]; !changed && !between.over[name].sure {
			learn(name, value)
		}
	}
	for more := true; more; {
		more = false
		for name, values := range between.sets {
			for _, value := range values {
				more = !by.isAstray(envSet{name: name, values: []string{value}}) && learn(name, value) || more
			}
		}
	}
}

// isAstray reports whether set is a line that goes for the key it gives another provider
// ([AddressRule.Knowing]).
func (l Launched) isAstray(set envSet) bool {
	return slices.Contains(l.astray, set.name) && slices.ContainsFunc(set.values, func(value string) bool { return len(l.keysIn(value)) > 0 })
}

// Overridden is each variable that says where the calls of a route go that by brings a key
// for and a person's own signs in, by the login's file or before by's: AN ADDRESS BELONGS TO
// THE KEY BESIDE IT, so the launch leaves its own out.
func (r AddressRule) Overridden(by Launched, between *AddressNames) []string {
	var names []string
	for _, route := range r.Routes {
		if between.theirs(route, by) && slices.ContainsFunc(route.Signs, func(key string) bool {
			return slices.Contains(by.Keys, key) || slices.Contains(by.past, key)
		}) {
			names = append(names, route.addresses()...)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// carries is each key of the launch's that variable holds: itself, for one that is, or what
// it was set to. THE ONE ANSWER TO WHOSE KEY A VARIABLE IS, for a setting, a command, a
// provider's calls and a host alike.
func (l Launched) carries(variable string) []string {
	if slices.Contains(l.Keys, variable) {
		return append([]string{variable}, l.also[variable]...)
	}
	return l.also[variable]
}

// lent is each variable, none of the launch's keys itself, that carries one.
func (l Launched) lent() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(l.also)), func(name string) bool {
		return len(l.also[name]) == 0 || slices.Contains(l.Keys, name)
	})
}

// strays reports whether the harness may call another provider that variable, which carries
// a key of by's, signs in anywhere but at the address that key itself was configured with:
// at an address the files or the environment name for it, or at its own where the settings
// name it with none. A provider the key itself signs in too is held to it as it is. ONE
// NOTHING NAMES IS NOT CALLED: the harness picks none by its key alone.
func (n *AddressNames) strays(r AddressRule, variable string, by Launched) bool {
	home := func(address string) bool { return r.carriedHome(address, variable, by, n) }
	others := func(route SignInRoute) bool {
		return route.takes([]string{variable}) && !route.takes(by.carries(variable))
	}
	placed := func(route SignInRoute) bool { // Every address of its variables is home by now.
		return slices.ContainsFunc(route.addresses(), func(name string) bool { return n.isSet(name, by) })
	}
	for _, route := range r.Routes {
		if others(route) && slices.ContainsFunc(route.addresses(), func(name string) bool {
			at := n.sets[name]
			if !n.over[name].sure && by.Env[name] != "" {
				at = append(slices.Clone(at), by.Env[name])
			}
			return !every(at, home)
		}) {
			return true
		}
	}
	for _, file := range n.files {
		for _, p := range file.places {
			at := p.at()
			if (len(p.providers) == 0 || p.entries.byHost() || slices.ContainsFunc(p.providers, file.rule.goesByHost)) &&
				!p.ownKey && !every(at, func(address string) bool { return len(keysAt(address, []string{variable})) == 0 || home(address) }) {
				return true
			}
			if p.entries == EntriesVendor {
				if file.callsVendor(p, vendorOf(variable)) && !every(at, home) || file.callsVendor(p, vendorOf(variable)) && len(at) == 0 &&
					!slices.ContainsFunc(r.routesOf(variable), func(route SignInRoute) bool { return others(route) && placed(route) }) {
					return true
				}
				continue
			}
			for _, name := range p.providers {
				if id, known := n.id(name); known {
					name = id
				}
				route := r.Routes[name]
				if !others(route) {
					continue
				}
				if len(at) == 0 {
					at = n.addressesOf(name)
				}
				if !every(at, home) || len(at) == 0 && !p.ownKey && len(p.named) == 0 && !placed(route) {
					return true
				}
			}
		}
	}
	return false
}

// callsVendor reports whether p, a vendor's entry or the section of them, has the harness
// call vendor: by the entry's name, or by the section's word for one that has no entry.
func (f addressDoc) callsVendor(p *addressPlace, vendor string) bool {
	is := func(name string) bool {
		return vendor != "" && strings.ToUpper(strings.ReplaceAll(name, "-", "_")) == vendor
	}
	if own, _ := p.path[len(p.path)-1].(string); is(own) {
		return true
	}
	return slices.ContainsFunc(p.refers, func(ref endpointRef) bool {
		return is(ref.name) && !slices.ContainsFunc(f.places, func(other *addressPlace) bool {
			return slices.EqualFunc(other.path[:max(0, len(other.path)-1)], p.path, func(a, b any) bool { return a == b }) &&
				len(other.path) > 0 && is(textOf(other.path[len(other.path)-1]))
		})
	})
}
