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

	// Own is each variable of [AddressRule.AsksOwn] the box's login shell gives a value
	// that is no key of the launch's.
	Own map[string]bool

	declared map[string][]*addressPlace // by its name, each endpoint so named
	naming   map[string][]*addressPlace // and each mapping that is it or names it
	asks     map[string]bool
	sets     map[string][]string // each variable a file sets, to what
	over     map[string]string   // each one the login's file sets, over the environment
	files    []addressDoc        // each file of settings
}

// addressDoc is a file of settings as it was read, with the mappings of it that say where
// calls go or whom by.
type addressDoc struct {
	rule   AddressRule
	doc    map[string]any
	places []*addressPlace
}

// Sets has n know what a file of the launch's sets each of variables to.
func (n *AddressNames) Sets(variables map[string][]string) {
	if n.sets == nil {
		n.sets = map[string][]string{}
	}
	for name, values := range variables {
		n.sets[name] = append(n.sets[name], values...)
	}
}

// isSet reports whether variable has a value, by the run's environment or a line of a file's
// that stays ([AddressRule.Knowing]). The login's file is read over the environment, an empty
// value too.
func (n *AddressNames) isSet(variable string, by Launched) bool {
	if value, set := n.over[variable]; set && value == "" {
		return false
	}
	return n.Own[variable] || by.Env[variable] != "" || slices.ContainsFunc(n.sets[variable], func(value string) bool {
		return !slices.Contains(by.astray, variable) || len(by.keysIn(value)) == 0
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

// variablesOf is each variable content, a file of variables, sets to a value, with each
// value a line of it does.
func variablesOf(content []byte) map[string][]string {
	lines, err := linesOf(content)
	if err != nil {
		return nil
	}
	variables := map[string][]string{}
	for _, line := range lines {
		if value := line.valueText(); line.set && value != "" {
			variables[line.name] = append(variables[line.name], value)
		}
	}
	return variables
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
			n.Sets(variablesOf(contents[i]))
			if r.Login {
				n.over = overriding(contents[i])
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
				n.Sets(map[string][]string{name: {text}})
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
	keys := slices.DeleteFunc(w.by.keysNamed(text), func(key string) bool { return !w.routed(key) })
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
// key written out.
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
