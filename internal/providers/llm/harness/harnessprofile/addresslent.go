package harnessprofile

import (
	"maps"
	"reflect"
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
// still holds the key. So goes ANOTHER KEY OF A PROVIDER THE LAUNCH SIGNS IN TO, where
// somebody names an address of it ([AddressNames.others]).
func (r AddressRule) Knowing(by Launched, between *AddressNames) Launched {
	// EACH PART OF A LAUNCH'S WORK ASKS IT, so its last answer is kept for as long as nothing
	// it goes by has changed.
	of := knownOf{path: r.Path, by: Launched{Keys: slices.Clone(by.Keys), Env: maps.Clone(by.Env), Login: maps.Clone(by.Login),
		Values: maps.Clone(by.Values)}, own: maps.Clone(between.Own), shell: maps.Clone(between.Shell), has: maps.Clone(between.Has), ids: maps.Clone(between.IDs), homes: maps.Clone(between.Homes),
		files: len(between.files) + len(between.dotenvs)}
	if raw := by.also == nil && by.past == nil && by.astray == nil && by.others == nil; !raw {
		between.last = nil
		return r.knowing(by, between)
	}
	if between.last == nil || !between.last.of.same(of) {
		between.last = &lastKnown{of: of, known: r.knowing(by, between)}
	}
	return between.last.known
}

// knownOf is what [AddressRule.Knowing] goes by, and lastKnown its answer to that.
type knownOf struct {
	path       string
	by         Launched
	own        map[string]Holding
	shell      map[string]string
	has        map[string]bool
	ids, homes map[string]string
	files      int // They are only ever added to.
}

type lastKnown struct {
	of    knownOf
	known Launched
}

func (k knownOf) same(as knownOf) bool {
	return k.path == as.path && k.files == as.files && reflect.DeepEqual(k.by, as.by) && maps.Equal(k.own, as.own) &&
		maps.Equal(k.shell, as.shell) && maps.Equal(k.has, as.has) && maps.Equal(k.ids, as.ids) && maps.Equal(k.homes, as.homes)
}

func (r AddressRule) knowing(by Launched, between *AddressNames) Launched {
	known := r.learnt(by, between)
	between.place(known)
	if gone := between.strays(r, known); len(gone) > 0 {
		by.astray = maps.Clone(by.astray)
		if by.astray == nil {
			by.astray = map[string]bool{}
		}
		// WHAT ANOTHER THAT GOES CARRIES IS GONE TOO, so a line that names one stays.
		by.also = maps.Clone(known.also)
		for _, name := range gone {
			by.astray[name] = true
			delete(by.also, name)
		}
		known = r.learnt(by, between)
		between.place(known)
	}
	if others := between.others(r, known); len(others) > 0 {
		by.others = others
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
			return by.withLending()
		}
	}
}

// learn has by know what each variable carries. A key a route is signed in by stands for
// itself alone, two of one value too, until a login's file sets it to another. EACH VALUE IS
// READ ONCE, and a key goes on from a variable to each that refers to it.
func (r AddressRule) learn(by *Launched, between *AddressNames) {
	by.also = map[string][]string{}
	type setting struct {
		name  string
		held  []string
		alone bool // A route is signed in by it, and no file sets it.
		is    bool // Or one does.
	}
	var all []setting
	refer := map[string][]int{} // To a variable, by the place of each in all.
	add := func(name, value string) {
		one := setting{name: name, held: by.keysIn(value)}
		if slices.Contains(by.Keys, name) && len(r.routesOf(name)) > 0 {
			_, set := between.over[name]
			one.alone, one.is = !set, set
		}
		for _, ref := range refsIn(value) {
			refer[ref] = append(refer[ref], len(all))
		}
		all = append(all, one)
	}
	for _, name := range slices.Sorted(maps.Keys(by.Env)) {
		if _, changed := between.Own[name]; !changed && !between.over[name].sure {
			add(name, by.Env[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(between.sets)) {
		if !by.astray[name] { // Of whose lines only those that carry a key would say more.
			for _, value := range between.sets[name] {
				add(name, value)
			}
		}
	}
	next := make([]int, len(all))
	for i := range all {
		next[i] = i
	}
	for len(next) > 0 {
		one := &all[next[0]]
		next = next[1:]
		if one.alone || one.is && slices.Contains(one.held, one.name) {
			continue
		}
		for _, key := range one.held {
			if slices.Contains(by.also[one.name], key) {
				continue
			}
			by.also[one.name] = append(by.also[one.name], key)
			for _, i := range refer[one.name] {
				if to := &all[i]; !slices.Contains(to.held, key) {
					to.held, next = append(to.held, key), append(next, i)
				}
			}
		}
	}
}

// isAstray reports whether set is a line that goes for the key it gives another provider
// ([AddressRule.Knowing]).
func (l Launched) isAstray(set envSet) bool {
	return l.astray[set.name] && slices.ContainsFunc(set.values, func(value string) bool { return len(l.keysIn(value)) > 0 })
}

// others is each variable of n's files that may hold a key of a person's own ([Launched.isOther]
// says of which value) for a provider one of by's signs in to, with by's variable there. ONE
// OWNER FOR A PROVIDER'S VARIABLES where an address is at play, since the harness may sign that
// provider's calls in with any of them. WHERE NOBODY NAMES AN ADDRESS several keys are as the
// person has them.
func (n *AddressNames) others(r AddressRule, by Launched) map[string]string {
	others := map[string]string{}
	for _, id := range slices.Sorted(maps.Keys(r.Routes)) {
		route := r.Routes[id]
		signer := by.signerOf(route)
		if signer == "" || !n.placed(route, by) {
			continue
		}
		for _, name := range n.keysOf(route, by) {
			if others[name] == "" && slices.ContainsFunc(n.sets[name], maySign) {
				others[name] = signer
			}
		}
	}
	return others
}

// placed reports whether somebody names an address of route's: the launch or the seat by the
// environment, a shell profile, or a file by a variable, in a line an earlier step commented out too, or in a
// setting beside the provider.
func (n *AddressNames) placed(route SignInRoute, by Launched) bool {
	if by.places(route) || slices.ContainsFunc(route.addresses(), func(name string) bool {
		return n.isSet(name, by) || n.Shell[name] != "" || slices.Contains(n.meant, name)
	}) {
		return true
	}
	return slices.ContainsFunc(n.files, func(file addressDoc) bool {
		return slices.ContainsFunc(file.places, func(p *addressPlace) bool {
			return slices.ContainsFunc(slices.Concat(p.providers, p.endpoint), func(name string) bool {
				if id, known := n.id(name); known {
					name = id
				}
				return name == route.ID
			}) && !every(p.at(), func(address string) bool { return n.names(address, route, by) })
		})
	})
}

// maySign reports whether value, as a file sets it, may be what the harness takes for a key:
// one it surely doesn't signs nothing beside the launch's.
func maySign(value string) bool {
	return HoldingOf(value) == HoldsKey || braced().MatchString(value)
}

// isOther reports whether value, which a line sets the variable name to, is a key of a
// person's own that goes ([AddressNames.others]).
func (l Launched) isOther(name, value string) bool {
	return l.others[name] != "" && strings.TrimSpace(value) != "" && len(l.keysIn(value)) == 0
}

func (l Launched) hasOther(set envSet) bool {
	return slices.ContainsFunc(set.values, func(value string) bool { return l.isOther(set.name, value) })
}

// Beside is each variable that holds a key of a person's own beside by's where no line of a
// file sets it: the seat's environment does, or a shell profile, which the launch leaves.
func (r AddressRule) Beside(by Launched, between *AddressNames) []string {
	by = r.Knowing(by, between)
	var names []string
	for _, route := range r.Routes {
		if by.signerOf(route) == "" || !between.placed(route, by) {
			continue
		}
		for _, name := range between.keysOf(route, by) {
			if !between.over[name].sure && between.outside(name, by) == HoldsKey && len(by.carries(name)) == 0 {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// Overridden is each variable that says where the calls of a route go that by brings a key
// for and a person's own signs in, by the login's file, the seat's environment or a shell
// profile: AN ADDRESS BELONGS TO THE KEYS BESIDE IT, so the launch leaves its own out.
func (r AddressRule) Overridden(by Launched, between *AddressNames) []string {
	var names []string
	for _, route := range r.Routes {
		if between.theirs(route, by) && slices.ContainsFunc(by.past, route.isSignedBy) {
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

// strays is each variable that carries a key of by's and that the harness may call another
// provider with anywhere but at the address that key itself was configured with: at an
// address the files or the environment name for it, or at its own where the settings name it
// with none. A provider the key itself signs in too is held to it as it is. ONE NOTHING
// NAMES IS NOT CALLED: the harness picks none by its key alone.
func (n *AddressNames) strays(r AddressRule, by Launched) []string {
	var gone []string
	hosts := map[string]hostCalls{}
	for _, name := range by.lent() {
		if len(r.routesOf(name)) > 0 {
			if n.straysAt(r, name, by) {
				gone = append(gone, name)
			}
			continue
		}
		vendor := vendorOf(name)
		if vendor == "" {
			continue // Named for none, it signs nothing but where a setting says so.
		}
		// THOSE THAT CARRY THE SAME go by their vendors alone.
		carried := slices.Sorted(slices.Values(by.carries(name)))
		calls, known := hosts[strings.Join(carried, " ")]
		if !known {
			calls = n.hostCalls(r, name, by)
			hosts[strings.Join(carried, " ")] = calls
		}
		if calls.any || calls.vendors[vendor] || calls.usual[vendor] {
			gone = append(gone, name)
		}
	}
	return gone
}

// hostCalls is whose calls go somewhere that a variable's keys were not configured for: each
// vendor's that an address is named for or an entry calls, any's where an address may be any
// host's, and usual those an entry calls at no address of its own.
type hostCalls struct {
	any            bool
	vendors, usual map[string]bool
}

// hostCalls is that of variable, which signs no route in.
func (n *AddressNames) hostCalls(r AddressRule, variable string, by Launched) hostCalls {
	calls := hostCalls{vendors: map[string]bool{}, usual: map[string]bool{}}
	for _, file := range n.files {
		for _, p := range file.places {
			byHost, at := p.byHost(file.rule) && !p.keepsKeyed(by, n), p.at()
			if !byHost && p.entries != EntriesVendor {
				continue
			}
			away := calls.vendors
			if len(at) == 0 {
				away = calls.usual
			}
			strays := len(at) == 0
			for _, address := range at {
				if r.carriedHome(address, variable, by, n) {
					continue
				}
				strays = true
				if vendors, plain := vendorsAt(address); byHost {
					calls.any = calls.any || !plain
					for _, vendor := range vendors {
						calls.vendors[vendor] = true
					}
				}
			}
			for _, vendor := range p.calls {
				away[vendor] = away[vendor] || strays
			}
		}
	}
	return calls
}

// byHost reports whether p's calls may be signed by the key their host is named for.
func (p *addressPlace) byHost(rule AddressRule) bool {
	return len(p.providers) == 0 || p.entries.byHost() || slices.ContainsFunc(p.providers, rule.goesByHost)
}

// straysAt is [AddressNames.strays] for variable, which signs routes in.
func (n *AddressNames) straysAt(r AddressRule, variable string, by Launched) bool {
	home := func(address string) bool { return r.carriedHome(address, variable, by, n) }
	others := func(route SignInRoute) bool {
		return route.isKey(variable) && !route.takes(by.carries(variable))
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
	calls, vendor := n.hostCalls(r, variable, by), vendorOf(variable)
	if vendor != "" && (calls.any || calls.vendors[vendor] || calls.usual[vendor] &&
		!slices.ContainsFunc(r.routesOf(variable), func(route SignInRoute) bool { return others(route) && placed(route) })) {
		return true
	}
	type endpoint struct{ home, some bool }
	named := map[string]endpoint{} // What each name of theirs says, once.
	for _, file := range n.files {
		for _, p := range file.places {
			if p.entries == EntriesVendor {
				continue
			}
			at := p.at()
			for _, name := range p.providers {
				if id, known := n.id(name); known {
					name = id
				}
				route := r.Routes[name]
				if !others(route) {
					continue
				}
				is := endpoint{home: every(at, home), some: len(at) > 0}
				if !is.some {
					var known bool
					if is, known = named[name]; !known {
						at := n.addressesOf(name)
						is = endpoint{home: every(at, home), some: len(at) > 0}
						named[name] = is
					}
				}
				if !is.home || !is.some && !p.keepsKeyed(by, n) && len(p.named) == 0 && !placed(route) {
					return true
				}
			}
		}
	}
	return false
}
