package harnessprofile

import (
	"bytes"
	"cmp"
	"fmt"
	"iter"
	"maps"
	"net"
	"net/url"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// addressPlace is a mapping of an [AddressFile] that may say where calls go, with what it
// says of who signs them in. A mapping under it with no address of its own is part of it,
// an item of a list never.
type addressPlace struct {
	// path is where it is, each step a setting's name or a list's index.
	path []any

	// addresses is each address it holds, by its setting's name.
	addresses map[string]string

	// providers is each provider it names, in small letters, and endpoint each name it
	// is itself referred to by ([endpointName]).
	providers []string
	endpoint  []string

	// named is each setting that names a key of the launch's, signed what else signs its
	// calls in, by the launch's variables, own each key that is none of the launch's, and
	// command that one prints it.
	named   []namedKey
	signed  []string
	own     []ownKey
	command bool

	// keys is each setting that may give it a key, whoever's, one of a mapping within it too,
	// and lost that one of its addresses goes ([AddressRule.keysAstray]).
	keys []besideKey
	lost bool

	// more is each setting that names one more key of its provider's ([AddressPart.ProviderKey]).
	more []moreKey

	// keySigns is [AddressPart.KeySigns], and since [AddressPart.KeySignsSince].
	keySigns bool
	since    map[string]string

	// refers is each setting of a vendor's entry that names an endpoint to call, and calls
	// each vendor the harness calls by it, as a key is named for one ([vendorNamed]): by the
	// entry's name, or by the section's word for one that has no entry.
	refers []endpointRef
	calls  []string

	// asOne is the mapping the harness reads as one with it ([AddressPart.AsTop]), and
	// elsewhere that it is in no part of the file's.
	asOne     *addressPlace
	elsewhere bool

	// entries is what its own name is, for an entry of a part whose entries have one.
	entries AddressEntries
}

// usesOwnKey reports whether p's calls are signed by a key of a person's own, at whatever
// address stands beside it.
func (p *addressPlace) usesOwnKey(by Launched, between *AddressNames) bool {
	if len(p.named) > 0 {
		return false
	}
	if p.entries == EntriesVendor { // Which is sent it as it is, a short one too.
		return p.keySigns && p.signsItself(HoldsText, by, between)
	}
	return p.keySigns && p.signsItself(HoldsKey, by, between) && p.signsHere(between)
}

// signsHere reports whether [AddressPart.KeySigns] holds for each provider p names on the
// release installed. A NAME THE HARNESS COULD NOT BE ASKED may be another of such a provider.
func (p *addressPlace) signsHere(between *AddressNames) bool {
	return !slices.ContainsFunc(p.sinceOf(between), func(since string) bool { return !ReleaseAtLeast(between.Release, since) })
}

// sinceOf is the release from which on p's own key signs, for each provider it names that has
// one, "" for a name that may be such a provider's.
func (p *addressPlace) sinceOf(between *AddressNames) []string {
	var since []string
	for _, name := range p.providers {
		if id, known := between.id(name); known {
			name = id
		} else if len(p.since) > 0 && between.unsettled(name) {
			since = append(since, "")
			continue
		}
		if from, later := p.since[name]; later {
			since = append(since, from)
		}
	}
	return since
}

// AsksRelease reports whether a file has a key of a person's own whose calls that key signs
// from a release on ([AddressPart.KeySignsSince]), beside an address, or beside none where by
// brings another key of such a provider's with one ([AddressPart.KeyNeedsAddress]).
func (r AddressRule) AsksRelease(by Launched, between *AddressNames) bool {
	needs := func(p *addressPlace) bool {
		return slices.ContainsFunc(slices.Collect(maps.Keys(p.since)), func(id string) bool {
			return r.Routes[id].takes(by.Keys) && by.places(r.Routes[id])
		})
	}
	return slices.ContainsFunc(between.files, func(file addressDoc) bool {
		return slices.ContainsFunc(file.places, func(p *addressPlace) bool {
			return len(p.own) > 0 && (len(p.at()) > 0 || needs(p)) &&
				slices.ContainsFunc(p.sinceOf(between), func(since string) bool { return since != "" && since != SignsNever })
		})
	})
}

// at is each address p's calls may go to by its own words.
func (p *addressPlace) at() []string {
	at := slices.Collect(maps.Values(p.addresses))
	if p.asOne != nil {
		at = slices.AppendSeq(at, maps.Values(p.asOne.addresses))
	}
	return at
}

// namedKey is a setting that names keys of the launch's, own that it is one a mapping of
// its part has a key of its own by.
type namedKey struct {
	path []any
	keys []string
	own  bool
}

// besideKey is a setting that may give a mapping a key, with each name of its provider;
// byName that no part reads one by it, but its name says it holds a variable's.
type besideKey struct {
	path      []any
	text      string
	providers []string
	byName    bool
}

// moreKey is a setting that names variable for one more key of the mapping's provider.
type moreKey struct {
	path     []any
	variable string
}

type endpointRef struct {
	path []any
	name string
}

// AddressNames is what a launch's [AddressFile]s name between them: a harness has one
// namespace for the endpoints of all its settings, so a mapping that names an endpoint
// and the endpoint itself share the key and the address either names.
type AddressNames struct {
	// IDs is the installed harness's answer ([AddressNames.Answered]) for each of Asks it
	// knows: the provider's id, in small letters, "" for a name it wasn't asked about. Nil
	// where it was asked nothing, or could not be.
	IDs map[string]string

	// Homes is where the installed harness calls each provider of [AddressRule.AsksHomes]
	// and [AddressRule.AsksUsual] that nothing gives an address, by the route's id: "" for one
	// it answers it has none for, and none for a question that wasn't answered.
	Homes map[string]string

	// Release is the installed harness's, where [AddressRule.AsksRelease], "" for one not known.
	Release string

	// Own is each variable the box's login shell was asked for ([AddressRule.AsksOwn],
	// [AddressRule.AsksKeys]) that holds none of the launch's keys there, and what it holds.
	// One the shell leaves as the launch set it is not in it.
	Own map[string]Holding

	// Shell is each address variable ([AddressRule.AsksAddresses]) that the box's login shell
	// has another value of than the launch gives it, and that value, "" for one it takes away.
	Shell map[string]string

	// Has is, for each variable that shell was asked for, whether it is set there: one set to
	// nothing is in no name, and one that isn't set leaves its reference in it.
	Has map[string]bool

	declared map[string][]*addressPlace // by its name, each endpoint so named
	naming   map[string][]*addressPlace // and each mapping that is it or names it

	// Of those, as the launch's keys are known, each worked out once: what signs the calls to
	// an endpoint, and whether every address of one is a key's.
	signing   map[string][]string
	addressed map[string]bool // Of the endpoints that have one.
	home      map[[2]string]bool
	keyless   map[string]bool   // each endpoint's answer of [AddressNames.unkeyed]
	held      map[string]heldBy // what each variable holds ([AddressNames.holding])
	last      *lastKnown        // What [AddressRule.Knowing] answered last.

	asks     map[string]bool
	referred map[string]bool     // each variable a name refers to ([AddressNames.valuesOf])
	given    map[string][]string // each variable a file of settings sets, to what
	meant    []string            // each that a line sets which a launch commented out
	dotenvs  []dotenvDoc         // each file of variables
	files    []addressDoc        // each file of settings

	// Of dotenvs and given, as the launch's keys are known ([AddressNames.settle]): what each
	// variable MAY be set to, what each that fills in is, what the login's file leaves it at,
	// over the environment, and each line of that file to go ([AddressNames.findUnalike]).
	sets    map[string][]string
	fills   map[string][]string
	over    map[string]setTo
	unalike map[lineSet]bool
}

// addressDoc is a file of settings as it was read, with the mappings of it that say where
// calls go or whom by.
type addressDoc struct {
	rule    AddressRule
	content []byte
	doc     map[string]any
	places  []*addressPlace
}

// dotenvDoc is a file of variables as it was read.
type dotenvDoc struct {
	rule AddressRule
	read readings
}

// resolve is read, r's file, with what each assignment may come to in a run that by starts
// ([readings.resolve]). The login's file is read over the environment, any other fills in.
func (n *AddressNames) resolve(r AddressRule, read readings, by Launched) readings {
	return read.resolve(func(name string) (string, bool) {
		if _, changed := n.Own[name]; changed {
			return "", false // By the box's login shell, to no key of the launch's.
		}
		value, set := by.Env[name]
		return value, set
	}, r.Login, n.goes(r, by))
}

// lineSet is an assignment on a line of the file at path.
type lineSet struct {
	path      string
	line      int
	name, raw string
}

// goes picks each assignment of r's file that is to go with its line: one by takes out, and
// each of findUnalike's.
func (n *AddressNames) goes(r AddressRule, by Launched) func(envSet) bool {
	return func(set envSet) bool {
		return by.isAstray(set) || by.hasOther(set) || n.unalike[lineSet{r.Path, set.from, set.name, set.raw}]
	}
}

// findUnalike has n know each line of read, the login's file, that says WHOSE KEY signs a
// route in to one release of the harness and not to another, and reports whether there is a
// new one: alone, bare or passed, where one may find a person's key and another the
// launch's. THE LAST GOES FIRST, until all find the same: no address is right beside both.
func (n *AddressNames) findUnalike(r AddressRule, read readings, by Launched) (found bool) {
	named, goes := map[string][]envSet{}, n.goes(r, by)
	for _, set := range read.sets {
		if !goes(set) {
			named[set.name] = append(named[set.name], set)
		}
	}
	for name, sets := range named {
		if !slices.Contains(by.Keys, name) &&
			!slices.ContainsFunc(r.routesOf(name), func(route SignInRoute) bool { return route.takes(by.Keys) }) {
			continue
		}
		so := make([]ending, len(sets)+1) // What each leaves, with none of those below it.
		for i, set := range sets {
			so[i+1] = so[i].after(set)
		}
		plain := false // One below is, which leaves the variable as it says itself.
		for i := len(sets); i > 0; {
			if !plain && n.alike(name, so[i].setTo(), by) {
				break
			}
			last := sets[i-1]
			odd := last.alone || last.bare || last.passed
			for ; i > 0 && sets[i-1].from == last.from; i-- {
				if odd {
					n.unalike[lineSet{r.Path, last.from, name, sets[i-1].raw}], found = true, true
				}
			}
			plain = plain || !odd
		}
	}
	return found
}

// alike reports whether every release finds the same one's key in variable, the launch's, a
// person's or none, where the login's file leaves it at end. Where that doesn't set it for
// sure, one of them finds what the box's login shell or the run's environment has.
func (n *AddressNames) alike(variable string, end setTo, by Launched) bool {
	brings := slices.Contains(by.Keys, variable)
	_, changed := n.Own[variable]
	launchs, others := !end.sure && brings && !changed, end.empty || !end.sure && (!brings || changed)
	theirs, open := false, false // Open is a reference nothing answers yet.
	for _, value := range end.values {
		held := by.loadedIn(value)
		switch {
		case strings.TrimSpace(value) == "":
		case brings && slices.Contains(held, variable) || !brings && len(held) > 0:
			launchs = true
		default:
			theirs, open = true, open || braced().MatchString(value)
		}
	}
	if open && len(end.values) > 1 {
		return false // It may come to either.
	}
	// A person's beside none leaves the route to the launch's own key, unless their shell sets one.
	return (!launchs || !others && !theirs) && (!theirs || end.sure || changed)
}

// settle has n know what its files set each variable to, less each line that by takes out.
func (n *AddressNames) settle(by Launched) {
	n.sets, n.fills, n.over = map[string][]string{}, map[string][]string{}, map[string]setTo{}
	n.unalike, n.held = map[lineSet]bool{}, map[string]heldBy{}
	add := func(to map[string][]string, name string, values []string) {
		for _, value := range values {
			if strings.TrimSpace(value) != "" {
				to[name] = append(to[name], value)
			}
		}
	}
	for name, values := range n.given {
		add(n.sets, name, values)
		add(n.fills, name, values)
	}
	for _, doc := range n.dotenvs {
		read := n.resolve(doc.rule, doc.read, by)
		for doc.rule.Login && n.findUnalike(doc.rule, read, by) {
			read = n.resolve(doc.rule, doc.read, by)
		}
		for name, end := range read.ends(n.goes(doc.rule, by)) {
			add(n.sets, name, end.values)
			if doc.rule.Login {
				n.over[name] = end
			} else if end.sure {
				add(n.fills, name, end.values)
			}
		}
	}
}

// isSet reports whether variable has a value.
func (n *AddressNames) isSet(variable string, by Launched) bool {
	return n.holding(variable, by) > HoldsBlank
}

// heldBy is what a variable holds, and whether what it is set to leads round to itself.
type heldBy struct {
	holding Holding
	round   bool
}

// holding is what variable holds AS THE HARNESS HAS IT, by the login's file, which is read
// over the rest, an empty value too, the box's login shell, the run's environment, or a line
// of another file's that stays ([AddressRule.Knowing]). ONE WHOSE REFERENCES LEAD ROUND TO A
// VARIABLE AGAIN holds nothing the engine is sure of.
//
// EACH VARIABLE IS ANSWERED ONCE, the ones it refers to before it, and by a list of its own:
// a file may refer from one to the next as often as it has lines.
func (n *AddressNames) holding(variable string, by Launched) Holding {
	type asked struct {
		name  string
		refs  []string // Yet to be answered.
		round bool
	}
	stack, within := []asked{{name: variable, refs: n.fillsFrom(variable, by)}}, map[string]bool{variable: true}
	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		if held, known := n.held[top.name]; known {
			delete(within, top.name)
			if stack = stack[:len(stack)-1]; len(stack) > 0 {
				stack[len(stack)-1].round = stack[len(stack)-1].round || held.round
			}
			continue
		}
		if len(top.refs) == 0 {
			held := heldBy{round: top.round}
			if !held.round {
				held.holding = n.heldAlone(top.name, by)
			}
			if n.held == nil {
				n.held = map[string]heldBy{}
			}
			n.held[top.name] = held
			continue
		}
		ref := top.refs[0]
		if top.refs = top.refs[1:]; within[ref] {
			top.round = true
			continue
		}
		within[ref] = true
		stack = append(stack, asked{name: ref, refs: n.fillsFrom(ref, by)})
	}
	return n.held[variable].holding
}

// outside is what a file read over the environment finds variable to hold there.
func (n *AddressNames) outside(variable string, by Launched) Holding {
	if own, asked := n.Own[variable]; asked {
		return own
	}
	if value, set := by.Env[variable]; set {
		return HoldingOf(value)
	}
	return HoldsNothing
}

// fillsIn is what a line that stays sets variable to where nothing else does.
func (n *AddressNames) fillsIn(variable string, by Launched) []string {
	if n.over[variable].sure || n.outside(variable, by) != HoldsNothing {
		return nil
	}
	if !by.astray[variable] && by.others[variable] == "" {
		return n.fills[variable]
	}
	return slices.DeleteFunc(slices.Clone(n.fills[variable]), func(value string) bool {
		return by.isOther(variable, value) || by.astray[variable] && len(by.keysIn(value)) > 0
	})
}

// fillsFrom is each variable that fillsIn refers to.
func (n *AddressNames) fillsFrom(variable string, by Launched) []string {
	var names []string
	for _, value := range n.fillsIn(variable, by) {
		for _, ref := range braced().FindAllStringSubmatch(value, -1) {
			names = append(names, ref[1])
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// heldAlone is holding, with each variable it refers to answered.
func (n *AddressNames) heldAlone(variable string, by Launched) Holding {
	held, end := n.outside(variable, by), n.over[variable]
	if fills := n.fillsIn(variable, by); len(fills) > 0 {
		held = least(fills, func(value string) Holding {
			return holdingIn(value, func(name string) Holding { return n.held[name].holding })
		})
	}
	if len(end.values) == 0 {
		return held
	}
	set := least(end.values, func(value string) Holding {
		return holdingIn(value, func(name string) Holding { return n.outside(name, by) })
	})
	if end.sure {
		return set
	}
	return min(set, held)
}

// theirs reports whether route is signed in by a person's own keys alone: one of them holds
// what the harness takes for a key ([HoldsKey]), and none of the launch's is beside it. One
// of the launch's that the login's file takes from it counts as theirs.
func (n *AddressNames) theirs(route SignInRoute, by Launched) bool {
	return by.signerOf(route) == "" && (slices.ContainsFunc(by.past, route.isSignedBy) ||
		slices.ContainsFunc(n.keysOf(route, by), func(key string) bool { return n.holding(key, by) == HoldsKey }))
}

// signerOf is the variable by which a key of by's is one of route's own, "" for none: the
// key's itself, or else one that carries it.
func (l Launched) signerOf(route SignInRoute) string {
	signs := func(names []string) string {
		var signing []string
		for _, name := range names {
			if route.isSignedBy(name) {
				signing = append(signing, name)
			}
		}
		if len(signing) == 0 {
			return ""
		}
		return slices.Min(signing)
	}
	return cmp.Or(signs(l.Keys), signs(l.lent()))
}

// keysOf is each variable that is one of route's own keys by its name and that a file, the
// environment or the box's login shell sets.
func (n *AddressNames) keysOf(route SignInRoute, by Launched) []string {
	names := slices.Clone(route.Signs)
	for name := range n.sets {
		if unnumbered(name) != name && route.isSignedBy(name) {
			names = append(names, name)
		}
	}
	for _, set := range []iter.Seq[string]{maps.Keys(by.Env), maps.Keys(n.Own)} {
		for name := range set {
			if unnumbered(name) != name && route.isSignedBy(name) {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// names reports whether address is where the launch's sign-in says route's calls go: one by
// names, or, where by gives a route it signs in none, one at the ORIGIN the installed
// harness itself calls. Unasked or unanswered, none is.
func (n *AddressNames) names(address string, route SignInRoute, by Launched) bool {
	if by.names(address, route) {
		return true
	}
	home, known := originOf(n.Homes[route.ID])
	at, plain := originOf(address)
	return known && plain && at == home && route.homeless(by)
}

// homeless reports whether by brings the route's own key and says no address of it.
func (r SignInRoute) homeless(by Launched) bool {
	return slices.ContainsFunc(by.Keys, r.isSignedBy) && !by.places(r)
}

// AsksHomes is the id of each route by signs in at an address it doesn't say, sorted: where
// that is, the installed harness alone knows.
func (r AddressRule) AsksHomes(by Launched) []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(r.Routes)), func(id string) bool { return !r.Routes[id].homeless(by) })
}

// originOf is address's scheme, host and port, false for one that is no plain
// http(s)://host[:port]/path, which two readers may take for two hosts.
func originOf(address string) (string, bool) {
	address = strings.TrimSpace(address)
	if !plain().MatchString(address) {
		return "", false
	}
	u, err := url.Parse(address)
	if err != nil {
		return "", false
	}
	port := u.Port()
	switch {
	case u.Host == "" || u.Scheme != "https" && u.Scheme != "http":
		return "", false
	case port == "" && u.Scheme == "https":
		port = "443"
	case port == "":
		port = "80"
	}
	return u.Scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port), true
}

// Gather adds what contents name to n, each a copy of the file of the rule beside it in
// rules. One that does not read adds nothing: [AddressRule.LessAddress] answers for it.
// EVERY FILE'S VARIABLES FIRST, since one may hold a key that a mapping of another names.
func (n *AddressNames) Gather(rules []AddressRule, contents [][]byte, by Launched) {
	for i, r := range rules {
		if r.dotenv() {
			if read, err := readEnv(contents[i]); err == nil {
				n.dotenvs = append(n.dotenvs, dotenvDoc{rule: r, read: read})
				n.meant = append(n.meant, takenOutOf(read.lines)...)
			}
			continue
		}
		doc, err := decodeYAML(contents[i])
		if err != nil {
			continue
		}
		n.files = append(n.files, addressDoc{rule: r, content: slices.Clone(contents[i]), doc: doc})
		for name, value := range doc {
			if text := textOf(value); r.Variables && text != "" {
				if n.given == nil {
					n.given = map[string][]string{}
				}
				n.given[name] = append(n.given[name], text)
			}
		}
	}
	if len(n.files) > 0 {
		n.files[0].rule.Knowing(by, n)
	}
}

// parsed is [decodeYAML] of content, FOR READING ALONE: that of n's own file where it is one,
// a parse being the dearest part of a launch's work on its settings.
func (n *AddressNames) parsed(content []byte) (map[string]any, error) {
	for _, file := range n.files {
		if bytes.Equal(file.content, content) {
			return file.doc, nil
		}
	}
	return decodeYAML(content)
}

// place has n know each mapping of its files, with whom of by's each is signed in by.
func (n *AddressNames) place(by Launched) {
	n.declared, n.naming, n.asks = map[string][]*addressPlace{}, map[string][]*addressPlace{}, map[string]bool{}
	n.signing, n.home, n.addressed = map[string][]string{}, map[[2]string]bool{}, map[string]bool{}
	n.keyless = map[string]bool{}
	for i := range n.files {
		r := n.files[i].rule
		n.files[i].places = r.places(n.files[i].doc, by, n)
		callsOf(n.files[i].places)
		for _, p := range n.files[i].places {
			for _, name := range p.endpoint {
				n.declared[name] = append(n.declared[name], p)
				n.addressed[name] = n.addressed[name] || len(p.at()) > 0
			}
			for _, name := range p.names() {
				n.naming[name] = append(n.naming[name], p)
			}
			for _, name := range slices.Concat(p.providers, p.endpoint) {
				if _, known := r.Routes[name]; !known && !r.goesByHost(name) && len(name) <= askedNameMax {
					n.asks[name] = true
				}
			}
		}
	}
}

// callsOf has each vendor's entry of places, all of a file's, know which vendors it calls.
func callsOf(places []*addressPlace) {
	entries := map[string]bool{} // Each entry's, by its section and the vendor.
	for _, p := range places {
		if own, isName := lastName(p.path); p.entries == EntriesVendor && isName {
			p.calls = append(p.calls, vendorNamed(own))
			entries[pathKey(p.path[:len(p.path)-1])+vendorNamed(own)] = true
		}
	}
	for _, p := range places {
		for _, ref := range p.refers {
			if vendor := vendorNamed(ref.name); !entries[pathKey(p.path)+vendor] {
				p.calls = append(p.calls, vendor)
			}
		}
	}
}

// lastName is the last step of path, where it is a name.
func lastName(path []any) (string, bool) {
	if len(path) == 0 {
		return "", false
	}
	name, isName := path[len(path)-1].(string)
	return name, isName
}

// vendorNamed is name as a key is named for a vendor ([vendorOf]).
func vendorNamed(name string) string { return strings.ToUpper(strings.ReplaceAll(name, "-", "_")) }

// pathKey is path as one text, no two paths alike.
func pathKey(path []any) string {
	var b strings.Builder
	for _, step := range path {
		if name, isName := step.(string); isName {
			fmt.Fprintf(&b, "%d:%s,", len(name), name)
		} else {
			fmt.Fprintf(&b, "%d,", step)
		}
	}
	return b.String()
}

// askedNameMax and askedNamesMax bound what of a box's file is put to the harness: its
// own names are some twenty bytes, and there are under a hundred of them.
const (
	askedNameMax  = 64
	askedNamesMax = 100
)

// Asks is each name that is neither a route's nor by the host, sorted: whose it is, the
// installed harness alone knows.
func (n *AddressNames) Asks() []string {
	names := slices.Sorted(maps.Keys(n.asks))
	return names[:min(len(names), askedNamesMax)]
}

// Answered takes ids as the harness's answer for the names of [AddressNames.Asks]. ONE PAST
// THEIR BOUND IS AS ONE IT COULD NOT SAY, never as one it doesn't know.
func (n *AddressNames) Answered(ids map[string]string) {
	if n.IDs = maps.Clone(ids); n.IDs == nil {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(n.asks))[len(n.Asks()):] {
		n.IDs[name] = ""
	}
}

func (n *AddressNames) id(name string) (string, bool) {
	id := n.IDs[name]
	return id, id != ""
}

// unsettled reports whether name is neither the profile's nor one the harness has said of.
func (n *AddressNames) unsettled(name string) bool {
	id, said := n.IDs[name]
	return n.asks[name] && (n.IDs == nil || said && id == "")
}

func (n *AddressNames) declares(provider string) bool {
	return len(n.declared[endpointName(provider)]) > 0
}

// addressesOf is each address of the endpoints named provider.
func (n *AddressNames) addressesOf(provider string) []string {
	var at []string
	for _, p := range n.declared[endpointName(provider)] {
		at = append(at, p.at()...)
	}
	return at
}

// allHome reports whether every address of the endpoints named provider is one the launch's
// sign-in says key's calls go to.
func (n *AddressNames) allHome(provider, key string, r AddressRule, by Launched) bool {
	ask := [2]string{endpointName(provider), key}
	home, known := n.home[ask]
	if !known {
		home = every(n.addressesOf(provider), func(address string) bool { return r.isHome(address, key, by, n) })
		n.home[ask] = home
	}
	return home
}

// unkeyed reports whether an endpoint named provider has no key of its own that the harness
// sends.
func (n *AddressNames) unkeyed(provider string, by Launched) bool {
	name := endpointName(provider)
	lacks, known := n.keyless[name]
	if !known {
		lacks = slices.ContainsFunc(n.declared[name], func(at *addressPlace) bool { return !at.signsItself(HoldsText, by, n) })
		n.keyless[name] = lacks
	}
	return lacks
}

// names is each endpoint p is, or may name as its provider.
func (p *addressPlace) names() []string {
	names := slices.Clone(p.endpoint)
	for _, provider := range p.providers {
		names = append(names, endpointName(provider))
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// endpointName is name as one endpoint is told from another: in small letters, a hyphen
// for a space, and without the prefix a provider setting may refer to it by.
func endpointName(name string) string {
	name = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(name)), "custom:")
	return strings.ReplaceAll(strings.TrimSpace(name), " ", "-")
}

// places is each mapping of doc that may say where calls go or whom by, with what of by's
// keys each names.
func (r AddressRule) places(doc map[string]any, by Launched, between *AddressNames) []*addressPlace {
	w := addressWalk{file: r.AddressFile, by: by, called: func(text string) []string { return r.called(text, by, between) }, parts: r.partSteps(), keyNames: r.keyNames(), routed: map[string]bool{}, vendors: map[string][]string{}}
	for _, route := range r.Routes {
		for _, key := range slices.Concat(route.Signs, route.MaySign) {
			if vendor := vendorOf(key); vendor != "" && !w.routed[key] {
				w.vendors[vendor] = append(w.vendors[vendor], by.carries(key)...)
			}
			w.routed[key] = true
		}
	}
	top := &addressPlace{addresses: map[string]string{}}
	w.places = append(w.places, top)
	for _, part := range r.Parts {
		if w.part = part; part.Part == "" {
			for _, name := range slices.Sorted(maps.Keys(doc)) {
				if text := textOf(doc[name]); text != "" {
					w.read(top, []any{name}, text, false)
				}
			}
		}
	}
	for i, part := range slices.Concat(r.Parts, r.otherParts(doc)) {
		if part.Part == "" {
			continue
		}
		var value any = doc
		var at []any
		steps := strings.Split(part.Part, ".")
		if w.elsewhere = i >= len(r.Parts); w.elsewhere {
			steps = []string{part.Part} // A NAME OF THE BOX'S OWN, dots and all.
		}
		for _, step := range steps {
			in, _ := value.(map[string]any)
			value, at = in[step], append(at, step)
		}
		if value == nil {
			continue
		}
		from := len(w.places)
		w.part, w.depth = part, len(at)
		w.value(value, at, nil)
		if part.AsTop && len(w.places) > from && len(w.places[from].path) == 1 {
			// READ AS ONE: what either names, both do. A key of its own is the part's.
			own := w.places[from]
			own.providers = slices.Concat(own.providers, top.providers)
			own.signed = slices.Concat(own.signed, top.signed)
			top.providers, top.signed, top.own, top.command = own.providers, own.signed, own.own, own.command
			own.asOne, top.asOne = top, own
		}
	}
	return w.places
}

// otherParts is each setting at doc's top that is none of the file's parts, as one that may
// hold any address and any key: where a release reads them there, its profile may be older.
func (r AddressRule) otherParts(doc map[string]any) []AddressPart {
	var parts []AddressPart
	addresses, keys := r.addressNames(), r.keyNames()
	for _, name := range slices.Sorted(maps.Keys(doc)) {
		if !slices.ContainsFunc(r.Parts, func(part AddressPart) bool {
			top, _, _ := strings.Cut(part.Part, ".")
			return top == name
		}) {
			parts = append(parts, AddressPart{Part: name, Address: addresses, Key: keys})
		}
	}
	return parts
}

// addressWalk gathers the places of one part after another.
type addressWalk struct {
	file     AddressFile
	parts    [][]string // Of file's, each as its steps.
	keyNames []string   // Of file's.
	by       Launched
	called   func(text string) []string // [AddressRule.called]
	routed   map[string]bool            // Each variable a provider of the profile's is signed in by.
	vendors  map[string][]string        // Each key of by's that one named for a vendor carries, by the vendor.
	part     AddressPart
	depth    int // Of the part itself, in steps.
	places   []*addressPlace

	elsewhere bool     // The part is none of the file's.
	beside    []string // The provider that the mapping read now names.
}

// value walks what is at path, part of in, nil for a mapping that is a place of its own. PATH
// IS THE WALK'S OWN, which writes the next one over it: whatever keeps one has a copy.
func (w *addressWalk) value(value any, path []any, in *addressPlace) {
	switch value := value.(type) {
	case []any:
		for i, item := range value {
			if text := textOf(item); text != "" && in != nil {
				w.read(in, path, text, false)
				continue
			}
			w.value(item, append(path, i), nil)
		}
	case map[string]any:
		entry := len(path) == w.depth+1 && w.part.Entries.byHost()
		vendor := len(path) == w.depth+1 && w.part.Entries == EntriesVendor
		if in == nil || vendor || !w.part.Entries.byHost() && w.holdsAddress(value) {
			in = &addressPlace{path: slices.Clone(path), addresses: map[string]string{}, elsewhere: w.elsewhere}
			in.keySigns, in.since = w.part.KeySigns, w.part.KeySignsSince
			w.places = append(w.places, in)
			w.named(in, value, entry)
		}
		for _, name := range slices.Sorted(maps.Keys(value)) {
			at := below(path, name)
			text := textOf(value[name])
			w.beside = w.called(textOf(value[w.file.Provider]))
			switch {
			case text != "":
				own := len(path) == len(in.path)
				w.read(in, at, text, own)
				if own && slices.Contains(w.part.Address, name) {
					in.addresses[name] = text
				}
			case w.isPart(at): // Walked as itself.
			case len(path) == w.depth && w.part.Entries.byHost():
				w.value(value[name], at, nil)
			default:
				w.value(value[name], at, in)
			}
		}
	}
}

// below is the path one step under at, IN AT'S OWN MEMORY where there is room, so good until
// the next one there: a walk asks it of every setting, and keeps a clone of those it wants.
func below(at []any, step any) []any { return append(at, step) }

// isPart reports whether path is another part, within the one walked.
func (w *addressWalk) isPart(path []any) bool {
	return slices.ContainsFunc(w.parts, func(steps []string) bool {
		return len(steps) > w.depth && slices.EqualFunc(steps, path, func(step string, at any) bool { return step == at })
	})
}

// partSteps is each part of f's as its steps.
func (f AddressFile) partSteps() [][]string {
	var steps [][]string
	for _, part := range f.Parts {
		steps = append(steps, strings.Split(part.Part, "."))
	}
	return steps
}

func (w *addressWalk) holdsAddress(value map[string]any) bool {
	return slices.ContainsFunc(w.part.Address, func(name string) bool { return textOf(value[name]) != "" })
}

// named gives p, the mapping value, the names its place in its part gives it.
func (w *addressWalk) named(p *addressPlace, value map[string]any, entry bool) {
	own, _ := p.path[len(p.path)-1].(string)
	switch {
	case w.part.Entries == EntriesVendor:
		p.entries = EntriesVendor
		p.signed = slices.Clone(w.vendors[vendorNamed(own)])
	case entry && w.part.Entries == EntriesAlias:
		p.entries = EntriesAlias
	case entry:
		p.entries = EntriesEndpoint
		// A number for a name is a key of no text ([textKeyed]), and the harness reads
		// it as its digits.
		_, digits, _ := strings.Cut(own, " ")
		for _, name := range append([]string{own, digits}, w.called(textOf(value["name"]))...) {
			if name = endpointName(name); name != "" && !slices.Contains(p.endpoint, name) {
				p.endpoint = append(p.endpoint, name)
			}
		}
	}
}

// read has p say what text, a value of the setting at path, says of who signs its calls in;
// own that it is a setting of p's mapping itself, not of one within. At the file's top and
// ELSEWHERE A SETTING NAMES A KEY ONLY BY A NAME THE HARNESS READS ONE BY: a tool server's
// header or variable is no sign-in of a model provider's.
func (w *addressWalk) read(p *addressPlace, path []any, text string, own bool) {
	for len(path) > 1 {
		if _, isName := path[len(path)-1].(string); isName {
			break
		}
		path = path[:len(path)-1] // A LIST GOES WHOLE: no line of it is a setting.
	}
	name := path[len(path)-1].(string)
	if known := slices.Contains(w.keyNames, name); known || w.file.namesVariables(name) {
		p.keys = append(p.keys, besideKey{path: slices.Clone(path), text: text, providers: w.beside, byName: !known})
	}
	isOwn := own && slices.Contains(w.part.Key, name) && p.entries != EntriesAlias
	keys := slices.DeleteFunc(w.by.keysNamed(text, w.file.namesVariables(name)), func(key string) bool { return !w.routed[key] && !w.routed[unnumbered(key)] })
	if (p.elsewhere || len(p.path) == 0) && !slices.Contains(w.keyNames, name) {
		keys = nil
	}
	if own && slices.Contains(w.part.ProviderKey, name) {
		p.more = append(p.more, moreKey{path: slices.Clone(path), variable: w.file.variable(name, text)})
	}
	switch {
	case name == w.file.Provider && p.entries == EntriesVendor:
		if own {
			for _, name := range w.called(text) {
				p.refers = append(p.refers, endpointRef{path: slices.Clone(path), name: name})
			}
		}
	case name == w.file.Provider:
		for _, name := range w.called(text) {
			p.providers = append(p.providers, strings.ToLower(name))
		}
	case len(keys) > 0:
		p.named = append(p.named, namedKey{path: slices.Clone(path), keys: keys, own: isOwn})
	case own && p.entries == EntriesEndpoint && slices.Contains(w.file.KeyCommand, name):
		p.command = true
	case isOwn:
		p.own = append(p.own, ownKey{variable: w.file.variable(name, text), text: text})
	}
	if len(p.path) == 0 && slices.Contains(w.part.Address, name) {
		p.addresses[name] = text
	}
}

// variable is the variable text, a value of the key setting name, refers to, empty for a
// key written out. SO IS $NAME WITHOUT BRACES: every release of Hermes sends those very
// characters as the key (read in 0.23.3, 1.0.8 and 1.1.0).
func (f AddressFile) variable(name, text string) string {
	if slices.Contains(f.KeyVariable, name) {
		return strings.TrimSpace(text)
	}
	if found := refs().FindStringSubmatch(text); found != nil {
		return found[1]
	}
	return ""
}

// containsWord reports whether word is in text with no letter, digit or underscore beside
// it.
func containsWord(text, word string) bool {
	inWord := func(b byte) bool {
		return b == '_' || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
	}
	for from := 0; ; {
		at := strings.Index(text[from:], word)
		if at < 0 {
			return false
		}
		at += from
		end := at + len(word)
		if (at == 0 || !inWord(text[at-1])) && (end == len(text) || !inWord(text[end])) {
			return true
		}
		from = at + 1
	}
}

// pathText is path with a dot before each name, as a part's own is written: for one of the
// profile's own words alone ([AddressRule.placing] says any other).
func pathText(path []any) string {
	var b strings.Builder
	for _, step := range path {
		name, isName := step.(string)
		switch {
		case !isName:
			fmt.Fprintf(&b, "[%d]", step)
		case b.Len() > 0:
			b.WriteString("." + name)
		default:
			b.WriteString(name)
		}
	}
	return b.String()
}

// placing says a setting of content by its place, for a person and a log:
// providers[1].key_env. A NAME THE PROFILE DOESN'T KNOW MAY BE A KEY that somebody wrote in a
// name's place, and no pattern tells every provider's. So such a one is its number among
// those beside it, from 0, or a ? where a merge brings it in.
func (r AddressRule) placing(content []byte) func(path []any) string {
	_, root, err := parseYAML(content)
	if err != nil {
		root = nil
	}
	known, nodes := map[string]bool{r.Provider: true}, nodesOf{}
	for _, name := range slices.Concat(r.addressNames(), r.keyNames(), r.KeyVariable, slices.Concat(r.partSteps()...), slices.Collect(maps.Keys(r.Routes))) {
		known[name] = true
	}
	for _, part := range r.Parts {
		for _, name := range part.WithAddress {
			known[name] = true
		}
	}
	for _, route := range r.Routes {
		for _, key := range route.Signs { // A vendor's entry is called by its name.
			vendor := strings.ToLower(vendorOf(key))
			known[vendor], known[strings.ReplaceAll(vendor, "_", "-")] = true, true
		}
	}
	return func(path []any) string {
		var b strings.Builder
		in := root
		for _, step := range path {
			if in = bodyOf(in); in != nil && in.Kind == yaml.AliasNode {
				in = in.Alias
			}
			name, isName := step.(string)
			switch at := nodes.keyIndex(in, name); {
			case !isName:
				fmt.Fprintf(&b, "[%d]", step)
			case !known[name] && !r.KnowsVariable(name) && at < 0:
				b.WriteString("[?]")
			case !known[name] && !r.KnowsVariable(name):
				fmt.Fprintf(&b, "[%d]", at/2)
			case b.Len() > 0:
				b.WriteString("." + name)
			default:
				b.WriteString(name)
			}
			in = nodes.under(in, step)
		}
		return b.String()
	}
}

// KnowsVariable reports whether a route's profile names the variable name, or the one it is
// a numbered one of.
func (r AddressRule) KnowsVariable(name string) bool {
	for _, route := range r.Routes {
		if route.isSignedBy(name) || slices.Contains(route.addresses(), name) {
			return true
		}
	}
	return false
}
