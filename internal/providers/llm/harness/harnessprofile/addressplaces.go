package harnessprofile

import (
	"fmt"
	"maps"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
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
	// calls in, by the launch's variables, and ownKey that it holds or names a key that is
	// none of the launch's: own is the variable of each, empty for one written out.
	named  []namedKey
	signed []string
	ownKey bool
	own    []string

	// needs is each provider p's own key is used for beside an address alone
	// ([AddressPart.KeyNeedsAddress]).
	needs []string

	// refers is each setting of a vendor's entry that names an endpoint to call.
	refers []endpointRef

	// asOne is the mapping the harness reads as one with it ([AddressPart.AsTop]), and
	// elsewhere that it is in no part of the file's.
	asOne     *addressPlace
	elsewhere bool

	// entries is what its own name is, for an entry of a part whose entries have one.
	entries AddressEntries
}

// usesOwnKey reports whether p's calls are signed by a key of a person's own that is set,
// at whatever address stands beside it.
func (p *addressPlace) usesOwnKey(by Launched, between *AddressNames) bool {
	return len(p.own) > 0 && len(p.named) == 0 &&
		every(p.own, func(variable string) bool { return variable == "" || between.isSet(variable, by) }) &&
		slices.ContainsFunc(p.providers, func(name string) bool {
			if id, known := between.id(name); known {
				name = id
			}
			return slices.Contains(p.needs, name)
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

type endpointRef struct {
	path []any
	name string
}

// AddressNames is what a launch's [AddressFile]s name between them: a harness has one
// namespace for the endpoints of all its settings, so a mapping that names an endpoint
// and the endpoint itself share the key and the address either names.
type AddressNames struct {
	// IDs is the installed harness's answer for each of Asks it knows: the provider's
	// id, in small letters. Nil where it was not asked, or could not be.
	IDs map[string]string

	// Homes is where the installed harness calls each provider of [AddressRule.AsksHomes]
	// and [AddressRule.AsksUsual] that nothing gives an address, by the route's id.
	Homes map[string]string

	// Own is each variable the box's login shell was asked for ([AddressRule.AsksOwn],
	// [AddressRule.AsksKeys]) that holds none of the launch's keys there, and whether it has
	// a value. One the shell leaves as the launch set it is not in it.
	Own map[string]bool

	declared map[string][]*addressPlace // by its name, each endpoint so named
	naming   map[string][]*addressPlace // and each mapping that is it or names it
	asks     map[string]bool
	given    map[string][]string // each variable a file of settings sets, to what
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
	rule   AddressRule
	doc    map[string]any
	places []*addressPlace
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
		return by.isAstray(set) || n.unalike[lineSet{r.Path, set.from, set.name, set.raw}]
	}
}

// findUnalike has n know each line of read, the login's file, that says WHOSE KEY signs a
// route in to one release of the harness and not to another, and reports whether there is a
// new one: alone, bare or passed, where one may find a person's key and another the
// launch's. THE LAST GOES FIRST, until all find the same: no address is right beside both.
func (n *AddressNames) findUnalike(r AddressRule, read readings, by Launched) (found bool) {
	named, goes := map[string]readings{}, n.goes(r, by)
	for _, set := range read.sets {
		of := named[set.name]
		of.sets = append(of.sets, set)
		named[set.name] = of
	}
	for name, of := range named {
		if !slices.Contains(by.Keys, name) &&
			!slices.ContainsFunc(r.routesOf(name), func(route SignInRoute) bool { return route.takes(by.Keys) }) {
			continue
		}
		for _, last := range slices.Backward(of.sets) {
			if n.alike(name, of.ends(goes)[name], by) {
				break
			}
			if goes(last) || !last.alone && !last.bare && !last.passed {
				continue
			}
			for _, set := range of.sets {
				if set.from == last.from {
					n.unalike[lineSet{r.Path, set.from, name, set.raw}], found = true, true
				}
			}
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
	n.unalike = map[lineSet]bool{}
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

// isSet reports whether variable has a value AS THE HARNESS ASKS IT ([holdsValue]), by the
// login's file, which is read over the rest, an empty value too, the box's login shell, the
// run's environment, or a line of another file's that stays ([AddressRule.Knowing]).
func (n *AddressNames) isSet(variable string, by Launched) bool {
	return n.hasValue(variable, by, nil)
}

// hasValue is isSet, within the variables of from, which refer to it: one that refers to
// itself has none.
func (n *AddressNames) hasValue(variable string, by Launched, from []string) bool {
	if slices.Contains(from, variable) {
		return false
	}
	own, asked := n.Own[variable]
	outside := func(name string) bool {
		value, changed := n.Own[name]
		return value || !changed && strings.TrimSpace(by.Env[name]) != ""
	}
	if end := n.over[variable]; end.sure {
		return every(end.values, func(value string) bool { return holdsValue(value, outside) })
	}
	return own || !asked && strings.TrimSpace(by.Env[variable]) != "" ||
		slices.ContainsFunc(n.fills[variable], func(value string) bool {
			return (!slices.Contains(by.astray, variable) || len(by.keysIn(value)) == 0) &&
				holdsValue(value, func(name string) bool { return n.hasValue(name, by, append(slices.Clone(from), variable)) })
		})
}

// theirs reports whether a key of a person's own signs route in: the first of its keys that
// is set, which the harness takes, carries none of the launch's. One of the launch's that the
// login's file empties counts as theirs.
func (n *AddressNames) theirs(route SignInRoute, by Launched) bool {
	for _, key := range route.Signs {
		if slices.Contains(by.Keys, key) || slices.Contains(by.past, key) || n.isSet(key, by) {
			return len(by.carries(key)) == 0
		}
	}
	return false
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
	return slices.ContainsFunc(r.Signs, func(key string) bool { return slices.Contains(by.Keys, key) }) && !by.places(r)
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
			}
			continue
		}
		doc, err := decodeYAML(contents[i])
		if err != nil {
			continue
		}
		n.files = append(n.files, addressDoc{rule: r, doc: doc})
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

// place has n know each mapping of its files, with whom of by's each is signed in by.
func (n *AddressNames) place(by Launched) {
	n.declared, n.naming, n.asks = map[string][]*addressPlace{}, map[string][]*addressPlace{}, map[string]bool{}
	for i := range n.files {
		r := n.files[i].rule
		n.files[i].places = r.places(n.files[i].doc, by)
		for _, p := range n.files[i].places {
			for _, name := range p.endpoint {
				n.declared[name] = append(n.declared[name], p)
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

func (n *AddressNames) id(name string) (string, bool) {
	id, known := n.IDs[name]
	return id, known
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

// sharing is each mapping that is or names an endpoint p is or names.
func (n *AddressNames) sharing(p *addressPlace) []*addressPlace {
	var with []*addressPlace
	for _, name := range p.names() {
		if len(n.declared[name]) > 0 {
			with = append(with, n.naming[name]...)
		}
	}
	return with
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
func (r AddressRule) places(doc map[string]any, by Launched) []*addressPlace {
	w := addressWalk{file: r.AddressFile, by: by, routed: func(key string) bool { return len(r.routesOf(key)) > 0 }}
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
			top.providers, top.signed, top.ownKey = own.providers, own.signed, own.ownKey
			own.asOne, top.asOne = top, own
		}
	}
	return w.places
}

// otherParts is each setting at doc's top that is none of the file's parts, as one that may
// hold any address and any key: where a release reads them there, its profile may be older.
func (r AddressRule) otherParts(doc map[string]any) []AddressPart {
	var parts []AddressPart
	for _, name := range slices.Sorted(maps.Keys(doc)) {
		if !slices.ContainsFunc(r.Parts, func(part AddressPart) bool {
			top, _, _ := strings.Cut(part.Part, ".")
			return top == name
		}) {
			parts = append(parts, AddressPart{Part: name, Address: r.addressNames(), Key: r.keyNames()})
		}
	}
	return parts
}

// addressWalk gathers the places of one part after another.
type addressWalk struct {
	file   AddressFile
	by     Launched
	routed func(key string) bool // A provider of the profile's is signed in by it.
	part   AddressPart
	depth  int // Of the part itself, in steps.
	places []*addressPlace

	elsewhere bool // The part is none of the file's.
}

// value walks what is at path, part of in, nil for a mapping that is a place of its own.
func (w *addressWalk) value(value any, path []any, in *addressPlace) {
	switch value := value.(type) {
	case []any:
		for i, item := range value {
			at := append(slices.Clone(path), i)
			if text := textOf(item); text != "" && in != nil {
				w.read(in, path, text, false)
				continue
			}
			w.value(item, at, nil)
		}
	case map[string]any:
		entry := len(path) == w.depth+1 && w.part.Entries.byHost()
		vendor := len(path) == w.depth+1 && w.part.Entries == EntriesVendor
		if in == nil || vendor || !w.part.Entries.byHost() && w.holdsAddress(value) {
			in = &addressPlace{path: path, addresses: map[string]string{}, elsewhere: w.elsewhere}
			w.places = append(w.places, in)
			w.named(in, value, entry)
			if len(path) == w.depth {
				in.needs = w.part.KeyNeedsAddress
			}
		}
		for _, name := range slices.Sorted(maps.Keys(value)) {
			at := append(slices.Clone(path), name)
			text := textOf(value[name])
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

// isPart reports whether path is another part, within the one walked.
func (w *addressWalk) isPart(path []any) bool {
	return slices.ContainsFunc(w.file.Parts, func(part AddressPart) bool {
		steps := strings.Split(part.Part, ".")
		return len(steps) > w.depth && slices.EqualFunc(steps, path, func(step string, at any) bool { return step == at })
	})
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
		for _, key := range w.by.Keys {
			if w.routed(key) && vendorOf(key) == strings.ToUpper(strings.ReplaceAll(own, "-", "_")) {
				p.signed = append(p.signed, key)
			}
		}
		for _, name := range w.by.lent() {
			if w.routed(name) && vendorOf(name) == strings.ToUpper(strings.ReplaceAll(own, "-", "_")) {
				p.signed = append(p.signed, w.by.carries(name)...)
			}
		}
	case entry && w.part.Entries == EntriesAlias:
		p.entries = EntriesAlias
	case entry:
		p.entries = EntriesEndpoint
		// A number for a name is a key of no text ([textKeyed]), and the harness reads
		// it as its digits.
		_, digits, _ := strings.Cut(own, " ")
		for _, name := range []string{own, digits, textOf(value["name"])} {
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
	isOwn := own && slices.Contains(w.part.Key, name) && p.entries != EntriesAlias
	keys := slices.DeleteFunc(w.by.keysNamed(text, w.file.namesVariables(name)), func(key string) bool { return !w.routed(key) })
	if (p.elsewhere || len(p.path) == 0) && !slices.Contains(w.file.keyNames(), name) {
		keys = nil
	}
	switch {
	case name == w.file.Provider && p.entries == EntriesVendor:
		if own {
			p.refers = append(p.refers, endpointRef{path: path, name: text})
		}
	case name == w.file.Provider:
		p.providers = append(p.providers, strings.ToLower(text))
	case len(keys) > 0:
		p.named = append(p.named, namedKey{path: path, keys: keys, own: isOwn})
	case own && p.entries == EntriesEndpoint && slices.Contains(w.file.KeyCommand, name):
		p.ownKey = true
	case isOwn:
		p.ownKey, p.own = true, append(p.own, w.file.variable(name, text))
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

// pathText is path for a person: fallback_providers[0].base_url. A NAME IS THE BOX'S OWN
// WORDS, so one that is no plain name is quoted and cut short.
func pathText(path []any) string {
	var b strings.Builder
	for _, step := range path {
		name, isName := step.(string)
		if !isName {
			fmt.Fprintf(&b, "[%d]", step)
			continue
		}
		if len(name) > askedNameMax {
			name = name[:askedNameMax] + "…"
		}
		if strings.ContainsFunc(name, func(c rune) bool {
			return c != '_' && c != '-' && (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z')
		}) {
			name = strconv.QuoteToASCII(name)
		}
		if b.Len() > 0 {
			b.WriteByte('.')
		}
		b.WriteString(name)
	}
	return b.String()
}
