package harnessprofile

import (
	"bytes"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/words"
)

// AddressFile is a file of a harness's own beside its login that says where a model
// provider's calls go: its settings in YAML, or, for a name that ends in `.env`, variables.
//
// EVERY PLACE THE HARNESS MAY READ IS LISTED, in no order: which of them it reads first
// is its own, and moves with its releases.
type AddressFile struct {
	// Path is the file, relative to the home.
	Path string `yaml:"path"`

	// Provider is the setting that names the provider a mapping's calls go to, and
	// KeyCommand each whose command prints an endpoint's key, which counts as its own.
	// KeyVariable is each setting of a [AddressPart]'s Key that holds a variable's name. A
	// key of the launch's named under any other counts too ([Launched.keysNamed]).
	Provider    string   `yaml:"provider,omitempty"`
	KeyCommand  []string `yaml:"key_command,omitempty"`
	KeyVariable []string `yaml:"key_variable,omitempty"`

	// Parts are the settings at the file's top that hold model providers. An address
	// counts by its NAME, at any depth under one, never by a list of whole paths.
	Parts []AddressPart `yaml:"parts,omitempty"`

	// ByHost is each name of a provider the harness calls at the address with the key
	// its host is named for (DEEPSEEK_API_KEY at llm.deepseek.example) and no other; one
	// that ends in a colon is each name it begins. A file that names no provider is one.
	ByHost []string `yaml:"by_host,omitempty"`

	// Variables says that a setting at the top of the file whose name is a variable's
	// is that variable, where the run's environment sets none. All a `.env` file has.
	Variables bool `yaml:"variables,omitempty"`
}

// AddressPart is one part of an [AddressFile].
type AddressPart struct {
	// Part is the setting at the file's top, or one within another by a dot
	// (model.aliases), which is then no part of that; empty for the top's own alone.
	Part string `yaml:"part,omitempty"`

	// Address is each setting that may hold an address there. One that is a reference
	// to a variable, ${VAR}, is the run's.
	Address []string `yaml:"address"`

	// Entries says what names each of its entries, empty for a part whose mappings
	// name their provider.
	Entries AddressEntries `yaml:"entries,omitempty"`

	// Key is each setting that gives a mapping there a key of its own, the key itself or
	// the name of its variable: ONLY ONE EVERY RELEASE READS THERE. An alias's is none
	// that keeps an address: where its variable is unset, the host's key goes.
	Key []string `yaml:"key,omitempty"`

	// KeySigns says that such a key signs the calls of the part's entries whichever provider
	// they name, so the address beside it is the key's own. ONLY WHERE EVERY RELEASE IS KNOWN
	// TO SEND NO OTHER THERE.
	KeySigns bool `yaml:"key_signs,omitempty"`

	// KeySignsSince is, by a provider's id, the first release on which KeySigns holds for it,
	// where that isn't every one, or [SignsNever]. On an older release, or where the box's
	// isn't known, such a key keeps no address beside that provider ([AddressNames.Release]).
	KeySignsSince map[string]string `yaml:"key_signs_since,omitempty"`

	// WriteAddress is each provider, or each vendor for a part whose entries are, whose
	// entries there get the launch's address written in where they have none
	// ([AddressRule.Settle]). ONLY WHERE EVERY RELEASE IS KNOWN TO USE ONE WRITTEN THERE.
	WriteAddress []string `yaml:"write_address,omitempty"`

	// KeyNeedsAddress is each provider for which a key of a person's own there, beside no
	// address, is given the provider's usual one ([AddressNames.Homes]) by a launch that brings
	// another of that provider's: EACH KEY STANDS BESIDE ITS OWN ADDRESS. Only one the harness
	// calls in the same way with its usual address written out.
	KeyNeedsAddress []string `yaml:"key_needs_address,omitempty"`

	// KeyNeverAlone is each provider for which such a key is commented out instead: the harness
	// states no usual address for it, picks one by something else, or calls another way once
	// one is written out.
	KeyNeverAlone []string `yaml:"key_never_alone,omitempty"`

	// ChainNeedsAddress and ChainNeverAlone are the same two for an entry of a list within the part,
	// a helper's own fallbacks, WHICH THE HARNESS MAY CALL IN ANOTHER WAY than the helper itself.
	// Neither set, the part's hold for those too.
	ChainNeedsAddress []string `yaml:"chain_needs_address,omitempty"`
	ChainNeverAlone   []string `yaml:"chain_never_alone,omitempty"`

	// KeyUnsure is each key setting that some of the part's entries read and some pass over: AN
	// ENTRY'S NAME DOESN'T TELL WHETHER THE HARNESS READS IT THERE, so such a key is given no
	// address and is commented out. Each mapping in the part is an entry then.
	KeyUnsure []string `yaml:"key_unsure,omitempty"`

	// WithAddress is each setting of an endpoint there that says how its address is called: what
	// goes with each request, how it is encoded, which certificate is trusted. IT GOES WITH THAT
	// ADDRESS, and where the run's own settings give the entry one ([AddressRule.Stated]).
	WithAddress []string `yaml:"with_address,omitempty"`

	// ProviderKey is each setting there that names a variable the harness takes for one more
	// key of the provider the part names, whatever address it calls that one at.
	ProviderKey []string `yaml:"provider_key,omitempty"`

	// AsTop says that the harness reads the part's own settings and the top's as one.
	AsTop bool `yaml:"as_top,omitempty"`
}

// SignsNever is [AddressPart.KeySignsSince] of a provider for which KeySigns holds on no
// release known.
const SignsNever = "never"

// AddressEntries is what the name of an entry in an [AddressPart] is.
type AddressEntries string

const (
	// EntriesEndpoint is an endpoint's own name, which any provider setting may refer to.
	EntriesEndpoint AddressEntries = "endpoint"
	// EntriesVendor is a vendor's, whose key signs the entry's calls in.
	EntriesVendor AddressEntries = "vendor"
	// EntriesAlias is another name of a model.
	EntriesAlias AddressEntries = "alias"
)

// Valid reports whether e is one of the above, or empty.
func (e AddressEntries) Valid() bool {
	return e == "" || e == EntriesEndpoint || e == EntriesVendor || e == EntriesAlias
}

// byHost reports whether the harness calls an entry at its address with the key the host
// is named for, whichever provider it names beside it.
func (e AddressEntries) byHost() bool { return e == EntriesEndpoint || e == EntriesAlias }

// AddressRule is an [AddressFile] with what each provider's calls are signed by, for a
// launch that holds the file to the address its sign-in was configured with.
type AddressRule struct {
	AddressFile

	// Routes is by its id, as the harness names its provider.
	Routes map[string]SignInRoute

	// Login says that it is the harness's login file ([AddressRule.OfLogin]).
	Login bool
}

// OfLogin is the rule of a `.env` file at path the harness keeps its login in, for a key of
// the launch's that ANOTHER PROVIDER'S VARIABLE CARRIES: the addresses of the keys
// themselves are [FileRule.LessAddresses]'s.
func (r AddressRule) OfLogin(path string) AddressRule {
	return AddressRule{AddressFile: AddressFile{Path: path, Variables: true}, Routes: r.Routes, Login: true}
}

// IsKey reports whether variable, as an entry sets it, is a key that may sign a route in: one
// that a route or a host is signed in by, or by its name a credential. A version or a model
// beside it is none, and nothing of a person's is the launch's for holding one.
func (r AddressRule) IsKey(variable string) bool {
	return len(r.routesOf(variable)) > 0 || vendorOf(variable) != "" || IsCredentialName(variable)
}

// Launched is what a launch signs its run in with, and where it says that goes.
type Launched struct {
	// Keys is each variable it brings that may sign a route in, by the run's
	// environment or by a login's file.
	Keys []string

	// Env is the run's environment, and Login what a login's file names.
	Env   map[string]string
	Login map[string]string // digests ([Brought.Addresses])

	// Values is what a login's file sets a key to ([FileRule.KeyValues]). Env has those
	// of the environment's.
	Values map[string]string

	// also is each other variable whose value is or names one of Keys, with which, past each
	// of Keys a login's file or the box's login shell sets to something else, and astray each variable of also whose
	// line in the launch's files goes ([AddressRule.Knowing]).
	also   map[string][]string
	past   []string
	astray map[string]bool

	// others is each variable of a person's own whose lines go as well, since one of Keys signs
	// the same provider in, by that one ([AddressNames.others]).
	others map[string]string

	// lending is also by the vendors of its names, as [Launched.lentTo] made it.
	lending *lending
}

// valueIn reports whether text holds what key is set to.
func (l Launched) valueIn(text, key string) bool {
	return slices.ContainsFunc([]string{l.Env[key], l.Values[key]}, func(word string) bool {
		return word != "" && containsWord(text, word)
	})
}

// loadedIn is each key that value, of a line in a file of variables, comes to once loaded:
// its loader follows ${NAME} alone, and a name written otherwise is a word like any other.
func (l Launched) loadedIn(value string) []string {
	followed := l.keysIn(strings.Join(braced().FindAllString(value, -1), " "))
	return slices.DeleteFunc(l.keysIn(value), func(key string) bool {
		return !slices.Contains(followed, key) && !l.valueIn(value, key)
	})
}

// keysIn is each key text names, BY ITS VARIABLE OR BY ITS VALUE: a setup step may have
// written either. Another variable that holds one counts where text refers to it.
func (l Launched) keysIn(text string) []string {
	refs := refsIn(text)
	return slices.DeleteFunc(slices.Concat(l.Keys, l.past), func(key string) bool {
		if slices.Contains(l.Keys, key) && containsWord(text, key) || l.valueIn(text, key) {
			return false
		}
		return !slices.ContainsFunc(refs, func(ref string) bool { return slices.Contains(l.also[ref], key) })
	})
}

// refsIn is each variable text refers to ([referred]), once.
func refsIn(text string) []string {
	if !strings.Contains(text, "$") {
		return nil
	}
	var names []string
	for _, ref := range referred().FindAllStringSubmatch(text, -1) {
		names = append(names, ref[1]+ref[2])
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// keysNamed is keysIn of a setting's text, with each key of a variable whose name is a word
// of it, a hyphen being part of one, where words has it that the setting names variables
// ([AddressFile.namesVariables]). What a command reads without naming it, no rule on names
// sees.
func (l Launched) keysNamed(text string, words bool) []string {
	keys := l.keysIn(text)
	if !words {
		return keys
	}
	for _, word := range eachWord().FindAllString(text, -1) {
		for _, key := range l.carries(word) {
			if !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	return keys
}

// lending is each key of the launch's that a variable named for a vendor carries, by that
// vendor, and all of them, for an address that may be any host's.
type lending struct {
	to  map[string][]string
	all []string

	// numbered is each such variable that has another's name and a number, by the other's.
	numbered map[string][]string
}

// lends reports whether variable, none of the launch's keys itself, carries one.
func (l Launched) lends(variable string) bool {
	return len(l.also[variable]) > 0 && !slices.Contains(l.Keys, variable)
}

// withLending is l with what [Launched.lentTo] answers by.
func (l Launched) withLending() Launched {
	l.lending = &lending{to: map[string][]string{}, numbered: map[string][]string{}}
	for _, name := range l.lent() {
		if base := unnumbered(name); base != name {
			l.lending.numbered[base] = append(l.lending.numbered[base], name)
		}
		if vendor := vendorOf(name); vendor != "" {
			l.lending.to[vendor] = append(l.lending.to[vendor], l.also[name]...)
			l.lending.all = append(l.lending.all, l.also[name]...)
		}
	}
	slices.Sort(l.lending.all)
	l.lending.all = slices.Compact(l.lending.all)
	return l
}

// lentTo is each key that a variable carries which address's host is named for.
func (l Launched) lentTo(address string) []string {
	vendors, isPlain := vendorsAt(address)
	if !isPlain {
		return l.lending.all
	}
	var keys []string
	for _, vendor := range vendors {
		keys = append(keys, l.lending.to[vendor]...)
	}
	return keys
}

// AddressRules is the rule of each of the profile's AddressFiles, in their order.
func (p *Profile) AddressRules() []AddressRule {
	routes := make(map[string]SignInRoute, len(p.SignInRoutes))
	for _, r := range p.SignInRoutes {
		routes[r.ID] = r
	}
	var rules []AddressRule
	for _, f := range p.AddressFiles {
		rules = append(rules, AddressRule{AddressFile: f, Routes: routes})
	}
	return rules
}

// Concerns reports whether by brings a key of any route's, or one a host may be named
// for: a file is looked at for no other launch.
func (r AddressRule) Concerns(by Launched) bool {
	for _, route := range r.Routes {
		if route.takes(by.Keys) {
			return true
		}
	}
	return slices.ContainsFunc(by.Keys, func(key string) bool { return vendorOf(key) != "" })
}

// takes reports whether any of keys signs the route in, or may.
func (r SignInRoute) takes(keys []string) bool {
	return slices.ContainsFunc(keys, r.isKey)
}

// isKey reports whether key signs the route in, or may.
func (r SignInRoute) isKey(key string) bool {
	return r.isSignedBy(key) || slices.Contains(r.MaySign, key) || slices.Contains(r.MaySign, unnumbered(key))
}

// isSignedBy reports whether key is one of the route's own. A NUMBERED ONE COUNTS AS THE ONE
// IT IS NAMED AFTER: the harness takes NAME_2, NAME_3 and so on for more keys of a provider.
func (r SignInRoute) isSignedBy(key string) bool {
	return slices.Contains(r.Signs, key) || slices.Contains(r.Signs, unnumbered(key))
}

// unnumbered is name without the number, 2 or more, behind its last underscore, and name
// itself where it has none.
func unnumbered(name string) string {
	at := strings.LastIndexByte(name, '_')
	if at <= 0 {
		return name
	}
	number := name[at+1:]
	if number == "" || number[0] == '0' || number == "1" || strings.Trim(number, "0123456789") != "" {
		return name
	}
	return name[:at]
}

// numberedNext is the variable the harness looks for after name: NAME_2, or that of name's
// number and one more.
func numberedNext(name string) string {
	base := unnumbered(name)
	if base == name {
		return name + "_2"
	}
	number, err := strconv.Atoi(name[len(base)+1:])
	if err != nil {
		return name // Past what a number holds, and looked for by none.
	}
	return base + "_" + strconv.Itoa(number+1)
}

// LessAddress is content, a copy of the file, with each address commented out where a key
// by brings may sign the calls to it and by does not name it for that key; taken is each,
// with why, and content itself and none otherwise. between is what the launch's files name
// between them ([AddressNames.Gather]).
//
// A KEY OF THE LAUNCH'S STAYS NAMED AT THE LAUNCH'S OWN ADDRESS, or with none beside it at
// the key's own provider ([AddressRule.goesHome]), in whichever mapping of the file it is. An address
// is held to the keys that stay and to every provider its mapping names, or the file does.
// A KEY OF A PERSON'S OWN GOES WITH ITS ADDRESS ([AddressRule.keysAstray]).
//
// EVERY OTHER BYTE STAYS where each setting is a line of its own beside others; else (a flow
// mapping, an anchor's) the file is written anew, the setting empty, what it was in a comment.
func (r AddressRule) LessAddress(content []byte, by Launched, between *AddressNames) (rest []byte, taken AllTakenOut, err error) {
	by = r.Knowing(by, between)
	if r.dotenv() {
		return r.lessVariables(content, by, between)
	}
	doc, err := between.parsed(content)
	if err != nil {
		if !isTooMuch(err) && !r.mayName(content, by) {
			return content, nil, nil
		}
		return nil, nil, fmt.Errorf("reading it as YAML: %w", err)
	}
	places := r.places(doc, by, between)
	all := map[string]bool{}
	for _, p := range places {
		for _, name := range p.providers {
			all[name] = all[name] || !p.elsewhere
		}
	}
	named := r.allOf(all, between)
	var out []goneSetting
	gone := map[string]bool{}
	goes := func(path []any, why string) {
		out, gone[pathKey(path)] = append(out, goneSetting{path: path, why: why}), true
	}
	for _, p := range places {
		signed, stays := r.signs(p, by, between)
		for _, name := range slices.Sorted(maps.Keys(p.addresses)) {
			if !r.keeps(p.addresses[name], p, signed, stays, named, by, between) {
				goes(append(slices.Clone(p.path), name), whyAddress)
				delete(p.addresses, name)
				p.lost = true
			}
		}
	}
	for _, key := range slices.Concat(r.keysAstray(places, by, between), r.keysMore(places, by, between)) {
		if !gone[pathKey(key.path)] {
			goes(key.path, key.why)
		}
	}
	for _, p := range places { // BY THE ADDRESSES THAT STAY.
		for _, named := range p.named {
			if !gone[pathKey(named.path)] && !r.goesHome(p, named.keys, by, between) {
				goes(named.path, whyKey)
			}
		}
		if len(p.addresses) == 0 {
			for _, ref := range p.refers {
				if r.lendsKey(p, ref.name, by, between) {
					goes(ref.path, whyNoKey)
				}
			}
		}
	}
	if r.Variables {
		for _, name := range slices.Sorted(maps.Keys(doc)) {
			if value := textOf(doc[name]); value == "" {
				continue
			} else if by.isOther(name, value) {
				goes([]any{name}, whyOther(by.others[name]))
			} else if r.moves(name, value, by, between) {
				goes([]any{name}, whyMoves(name, by))
			}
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
	if rest, err = entriesOut(content, out, r.emptied(doc, out, by, between), place); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", someOf(taken.Settings()), err)
	}
	return rest, taken, nil
}

// keysAstray is each setting of places by which a key of a person's own would be left without
// the address it belongs to: one of its mapping's goes, or, where that has none, one of an
// endpoint it names. The launch's own keys are [AddressRule.goesHome]'s. Where a key would have
// kept the address, had it been set, that is what each says.
func (r AddressRule) keysAstray(places []*addressPlace, by Launched, between *AddressNames) []goneSetting {
	lost := map[string]bool{} // Each endpoint, by its name.
	for _, p := range places {
		for _, name := range p.endpoint {
			lost[name] = lost[name] || p.lost
		}
	}
	var astray []goneSetting
	for _, p := range places {
		beside := p.lost || p.asOne != nil && p.asOne.lost ||
			len(p.at()) == 0 && slices.ContainsFunc(p.names(), func(name string) bool { return lost[name] })
		for _, key := range p.keys {
			own := len(key.path) == len(p.path)+1
			if own && !beside || !own && !slices.ContainsFunc(key.providers, func(name string) bool { return lost[endpointName(name)] }) ||
				key.byName && between.holding(key.text, by) < HoldsKey ||
				slices.ContainsFunc(p.named, func(named namedKey) bool { return pathKey(named.path) == pathKey(key.path) }) {
				continue
			}
			why, needs := whyBeside, HoldsKey
			if p.entries != "" {
				needs = HoldsText // Sent as it is.
			}
			name, _ := lastName(key.path)
			its := ownKey{variable: r.variable(name, key.text), text: key.text}
			if held := its.holding(by, between); held < needs && (p.keySigns || p.entries == EntriesEndpoint) {
				why = whyNone(its.variable != "", held)
			}
			astray = append(astray, goneSetting{path: key.path, why: why})
		}
	}
	return astray
}

// keysMore is each setting that names one more key for a provider the launch's signs in to
// ([AddressPart.ProviderKey]), where somebody names an address of it ([AddressNames.placed]),
// with why it goes. A name the harness could not say may be any such provider's, unless an
// endpoint of the files' own has it. THE VARIABLE IT NAMES STAYS, wherever it is set: an endpoint or a
// fallback of a person's own may be called by the same one.
func (r AddressRule) keysMore(places []*addressPlace, by Launched, between *AddressNames) []goneSetting {
	var more []goneSetting
	for _, p := range places {
		for _, name := range p.providers {
			if id, known := between.id(name); known {
				name = id
			}
			signs := func(route SignInRoute) bool { return by.signerOf(route) != "" && between.placed(route, by) }
			why := whyUnsaid
			if route := r.Routes[name]; signs(route) {
				why = whyOther(by.signerOf(route))
			} else if !between.unsettled(name) || between.declares(name) || every(slices.Collect(maps.Keys(r.Routes)), func(id string) bool { return !signs(r.Routes[id]) }) {
				continue
			}
			for _, key := range p.more {
				if len(by.carries(key.variable)) == 0 {
					more = append(more, goneSetting{path: key.path, why: why})
				}
			}
		}
	}
	return more
}

// lessVariables is [AddressRule.LessAddress] of a file of variables.
func (r AddressRule) lessVariables(content []byte, by Launched, between *AddressNames) (rest []byte, taken AllTakenOut, err error) {
	if err = Fits(content); err != nil {
		return nil, nil, err
	}
	read, err := readEnv(content)
	if err == nil {
		err = asWritten(read.lines)
	}
	if err != nil {
		return nil, nil, err
	}
	if read = between.resolve(r, read, by); read.past != nil {
		return nil, nil, read.past
	}
	rest, taken = read.less(content, r.KnowsVariable, func(set envSet) string {
		if between.unalike[lineSet{r.Path, set.from, set.name, set.raw}] {
			return whyUnalike
		}
		if by.hasOther(set) {
			return whyOther(by.others[set.name])
		}
		if by.isAstray(set) || by.Login[set.name] != digestOf(set.raw) && slices.ContainsFunc(set.values, func(value string) bool {
			// AN EMPTY ONE HIDES THE LAUNCH'S OWN where the file is read over it.
			return (r.Login || strings.TrimSpace(value) != "") && r.moves(set.name, value, by, between)
		}) {
			return whyMoves(set.name, by)
		}
		return ""
	})
	return rest, taken, nil
}

// whyMoves is why a line goes that sets the variable name ([AddressRule.moves]).
func whyMoves(name string, by Launched) string {
	if by.astray[name] {
		return whyLent
	}
	return whyAddress
}

// mayName reports whether content, which this parser refuses and the harness may not,
// may name an address, a key of the launch's, or a provider it would write its address
// beside: one of the settings as it is written, or whatever it may be written as, by an
// escape or in another encoding.
func (r AddressRule) mayName(content []byte, by Launched) bool {
	if !utf8.Valid(content) || bytes.ContainsAny(content, "\\\x00") {
		return true
	}
	names := r.addressNames()
	inContent := map[string]bool{}
	for _, word := range eachName().FindAllString(string(content), -1) {
		inContent[word] = true
	}
	held := slices.ContainsFunc(by.lent(), func(name string) bool {
		return inContent[name] || !variableName().MatchString(name) // Which may be more words than one.
	})
	if held || len(by.keysIn(string(content))) > 0 {
		names = append(names, r.keyNames()...)
	}
	if slices.ContainsFunc(names, func(name string) bool { return containsWord(string(content), name) }) ||
		slices.ContainsFunc(r.writesFor(by), func(name string) bool { return containsWord(strings.ToLower(string(content)), name) }) {
		return true
	}
	for _, route := range r.Routes {
		says := route.addresses()
		if route.takes(by.Keys) {
			says = append(says, route.Signs...) // Another key of a provider the launch signs in to.
		}
		if r.Variables && slices.ContainsFunc(says, func(name string) bool { return bytes.Contains(content, []byte(name)) }) {
			return true
		}
	}
	return false
}

// signs is what may sign p's calls in at an address, by its own words and those of each
// mapping that shares an endpoint with it, and whether p has one of the launch's as its own
// that stays there.
func (r AddressRule) signs(p *addressPlace, by Launched, between *AddressNames) (signed []string, stays bool) {
	for _, name := range p.names() {
		if !between.declares(name) {
			continue
		}
		shared, known := between.signing[name]
		if !known {
			for _, with := range between.naming[name] {
				one, _ := r.signsAlone(with, by, between)
				shared = append(shared, one...)
			}
			slices.Sort(shared)
			shared = slices.Compact(shared)
			between.signing[name] = shared
		}
		signed = append(signed, shared...)
	}
	own, stays := r.signsAlone(p, by, between)
	signed = append(signed, own...)
	slices.Sort(signed)
	return slices.Compact(signed), stays
}

// signsAlone is signs by p's own words.
func (r AddressRule) signsAlone(p *addressPlace, by Launched, between *AddressNames) (signed []string, stays bool) {
	signed = slices.Clone(p.signed)
	for _, named := range p.named {
		if r.goesHome(p, named.keys, by, between) {
			signed, stays = append(signed, named.keys...), stays || named.own
		}
	}
	return signed, stays
}

// goesHome reports whether p, which names keys of the launch's, may go on naming them: at an
// address by names for each of them, or, with none there, at the key's own provider or at one
// it may sign in whose address the launch says.
func (r AddressRule) goesHome(p *addressPlace, keys []string, by Launched, between *AddressNames) bool {
	return every(keys, func(key string) bool {
		named := func(address string) bool { return r.isHome(address, key, by, between) }
		if at := p.at(); len(at) > 0 {
			return every(at, named)
		}
		if p.entries == EntriesVendor {
			return slices.Contains(p.signed, key)
		}
		providers := p.providers
		if p.entries == EntriesEndpoint {
			providers = p.endpoint
		}
		return len(providers) > 0 && every(providers, func(name string) bool {
			if p.entries != EntriesEndpoint && between.addressed[endpointName(name)] {
				return between.allHome(name, key, r, by)
			}
			if id, known := between.id(name); known {
				name = id
			}
			route := r.Routes[name]
			return !r.goesByHost(name) && (route.isSignedBy(key) || route.isKey(key) && by.places(route))
		})
	})
}

// isHome reports whether address is one the launch's sign-in says key's calls go to.
func (r AddressRule) isHome(address, key string, by Launched, between *AddressNames) bool {
	return slices.ContainsFunc(r.routesOf(key), func(route SignInRoute) bool { return between.names(address, route, by) })
}

// lendsKey reports whether the vendor's key may sign the calls of p, a vendor's entry with no
// address of its own, at the endpoint name: one that has no key of its own, or only one whose
// variable nothing sets, at an address by doesn't name. ONLY THE REFERENCE GOES, since no
// other setting that calls the endpoint is signed by that key.
func (r AddressRule) lendsKey(p *addressPlace, name string, by Launched, between *AddressNames) bool {
	return !every(p.signed, func(key string) bool { return between.allHome(name, key, r, by) }) && between.unkeyed(name, by)
}

func every(all []string, is func(string) bool) bool {
	return !slices.ContainsFunc(all, func(one string) bool { return !is(one) })
}

// keeps reports whether address may stay in the mapping p, whose calls signed signs in: no
// key by brings goes there, or by names it for each that may. all is every provider the
// file names. IN NO PART OF THE PROFILE'S an address is one of a model provider's only
// beside a provider that is known, or that the harness could not say.
func (r AddressRule) keeps(address string, p *addressPlace, signed []string, stays bool,
	all allNamed, by Launched, between *AddressNames) bool {

	if p.entries == EntriesVendor && p.usesOwnKey(by, between) {
		return true // Its vendor's key signs nothing beside one of its own.
	}
	if r.ownNamed(p, by, between) {
		return true
	}
	if !every(signed, func(key string) bool { return r.isHome(address, key, by, between) }) {
		return false
	}
	if p.usesOwnKey(by, between) {
		return true
	}
	// A KEY OF ITS OWN GOES WITH IT, and no other by the host alone.
	stays = stays || p.keepsKeyed(by, between)
	atHost := stays || r.keepsAtHost(address, by, between)
	providers := p.providers
	if p.elsewhere {
		return every(providers, func(name string) bool {
			return !r.goesByHost(name) && !r.isProvider(name, between) && !between.unsettled(name) || r.keepsBeside(address, name, atHost, by, between)
		})
	}
	if p.entries == EntriesVendor && len(p.signed) > 0 {
		atHost = true // Its vendor's key signs its calls, whichever the host is named for.
	}
	if p.entries.byHost() {
		providers = nil
	}
	if len(providers) == 0 {
		if !atHost {
			return false
		}
		if !stays && p.entries == "" && !p.signsItself(HoldsText, by, between) &&
			(all.strange || slices.ContainsFunc(all.routes, func(route SignInRoute) bool { return !r.isHomeOf(address, route, by, between) })) {
			return false
		}
	}
	for _, name := range p.endpoint {
		if r.isProvider(name, between) {
			providers = append(slices.Clone(providers), name)
		}
	}
	return !slices.ContainsFunc(providers, func(name string) bool { return !r.keepsBeside(address, name, atHost, by, between) })
}

// ownNamed reports whether p is an endpoint of a person's own that has a name of a provider the
// launch states ([AddressRule.Stated]), with a key of its own that holds a value: listed among the
// person's own, where the name chooses nothing but it. THE HARNESS CALLS IT WITH THAT KEY ALONE,
// whoever names it, so it is no address of the provider's. One with no key is held to the provider's.
func (r AddressRule) ownNamed(p *addressPlace, by Launched, between *AddressNames) bool {
	if p.entries != EntriesEndpoint || len(p.path) == 0 || len(p.named) > 0 || !p.signsItself(HoldsText, by, between) {
		return false
	}
	_, listed := p.path[len(p.path)-1].(int)
	return listed && slices.ContainsFunc(p.endpoint, func(name string) bool { return r.statedAs(name, by, between) })
}

// allNamed is what every provider a file names says of an address that may stay beside one
// that goes by the host ([AddressRule.keepsBeside]): each route among them is asked, and
// STRANGE is one that neither the profile nor the harness knows, nor the files declare.
type allNamed struct {
	routes  []SignInRoute
	strange bool
}

// allOf is names, those of them that are true.
func (r AddressRule) allOf(names map[string]bool, between *AddressNames) allNamed {
	var all allNamed
	met := map[string]bool{}
	for name, counts := range names {
		if !counts || r.goesByHost(name) {
			continue
		}
		id := name
		if _, known := r.Routes[id]; !known {
			if id, known = between.id(name); !known {
				all.strange = all.strange || !between.declares(name)
				continue
			}
			if r.goesByHost(id) {
				continue
			}
		}
		route, known := r.Routes[id]
		if all.strange = all.strange || !known; known && !met[id] {
			met[id], all.routes = true, append(all.routes, route)
		}
	}
	return all
}

// keepsBeside is [AddressRule.keeps] for one provider's name. ONE NEITHER THE PROFILE NOR
// THE HARNESS KNOWS may be any route's, unless it is an endpoint's of the files' own.
// atHost is whether address may stay beside one that goes by the host.
func (r AddressRule) keepsBeside(address, provider string, atHost bool, by Launched, between *AddressNames) bool {
	if r.goesByHost(provider) {
		return atHost
	}
	id := provider
	if _, known := r.Routes[id]; !known {
		declared := between.declares(provider)
		if declared && !atHost {
			return false
		}
		if id, known = between.id(provider); !known {
			return declared
		}
		if r.goesByHost(id) {
			return atHost
		}
	}
	route, known := r.Routes[id]
	return known && r.isHomeOf(address, route, by, between)
}

// isHomeOf reports whether address is where the launch says route's calls go, for each key
// it brings that signs them in: ONE THAT A VARIABLE OF THE ROUTE'S CARRIES is held to the
// address that key itself was configured with.
func (r AddressRule) isHomeOf(address string, route SignInRoute, by Launched, between *AddressNames) bool {
	return (!route.takes(by.Keys) || between.names(address, route, by)) && r.isHomeOfLent(address, route, by, between)
}

func (r AddressRule) isHomeOfLent(address string, route SignInRoute, by Launched, between *AddressNames) bool {
	home := func(name string) bool { return !by.lends(name) || r.carriedHome(address, name, by, between) }
	return every(slices.Concat(route.Signs, route.MaySign), func(name string) bool {
		return home(name) && every(by.lending.numbered[name], home)
	})
}

// carriedHome reports whether address is one of each key that variable carries.
func (r AddressRule) carriedHome(address, variable string, by Launched, between *AddressNames) bool {
	return every(by.carries(variable), func(key string) bool { return r.isHome(address, key, by, between) })
}

// keepsAtHost is [AddressRule.keeps] for a mapping whose calls are signed by the key the
// address's host is named for.
func (r AddressRule) keepsAtHost(address string, by Launched, between *AddressNames) bool {
	return r.lentHome(address, by, between) && every(keysAt(address, by.Keys), func(name string) bool {
		return r.carriedHome(address, name, by, between)
	})
}

// lentHome reports whether address is one of each key that a variable carries which its host
// is named for.
func (r AddressRule) lentHome(address string, by Launched, between *AddressNames) bool {
	return every(by.lentTo(address), func(key string) bool { return r.isHome(address, key, by, between) })
}

// isProvider reports whether name, an endpoint's own, is a provider's too: a route's id,
// or one the installed harness knows. Unasked or unknown, it is an endpoint's alone.
func (r AddressRule) isProvider(name string, between *AddressNames) bool {
	if _, known := r.Routes[name]; known {
		return true
	}
	_, known := between.id(name)
	return known
}

func (r AddressRule) goesByHost(provider string) bool {
	return provider == "" || slices.ContainsFunc(r.ByHost, func(name string) bool {
		return provider == name || strings.HasSuffix(name, ":") && strings.HasPrefix(provider, name)
	})
}

// routesOf is each route key signs in, or may.
func (r AddressRule) routesOf(key string) []SignInRoute {
	var routes []SignInRoute
	for _, route := range r.Routes {
		if route.isKey(key) {
			routes = append(routes, route)
		}
	}
	return routes
}

// moves reports whether the variable name, set to value where by sets none, would be the
// address of a key by brings, or give one to a provider called elsewhere. A LOGIN'S FILE IS READ OVER THE ENVIRONMENT, so there the
// launch's own is only the line the login came with.
func (r AddressRule) moves(name, value string, by Launched, between *AddressNames) bool {
	if by.astray[name] {
		return len(by.keysIn(value)) > 0
	}
	if r.Login && by.Login[name] == digestOf(value) || !r.Login && (by.Env[name] != "" || by.Login[name] != "") {
		return false
	}
	return r.sendsTo(name, value, by, between)
}

// sendsTo is [AddressRule.moves] of a variable whose value is what the harness reads.
func (r AddressRule) sendsTo(name, value string, by Launched, between *AddressNames) bool {
	keys := by.Keys
	if r.Login { // Of a key it doesn't set, [FileRule.LessAddresses] answers for the address.
		keys = slices.DeleteFunc(slices.Clone(keys), func(key string) bool { _, set := between.over[key]; return !set })
	}
	for _, route := range r.Routes {
		if !standsIn(route.Address, name) && !standsIn(route.Endpoint, name) {
			continue
		}
		if !r.isHomeOfLent(value, route, by, between) ||
			route.ByHost && !r.lentHome(value, by, between) {
			return true
		}
		if !between.names(value, route, by) && (route.takes(keys) || route.ByHost && len(keysAt(value, keys)) > 0) {
			return true
		}
	}
	return false
}

// Named is what of the file may be an address, for an error a person reads.
func (f AddressFile) Named() string {
	var said []words.Said
	if names := f.addressNames(); len(names) > 0 {
		said = append(said, words.Said("each "+words.Or(names)+" of a model provider"))
	}
	if f.Variables {
		said = append(said, "each variable that is a provider's address")
	}
	return words.And(said)
}

// addressNames is each setting that may hold an address in any part, sorted.
func (f AddressFile) addressNames() []string {
	var names []string
	for _, part := range f.Parts {
		names = append(names, part.Address...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// keyNames is each setting that gives a mapping a key in any part, a command's too, sorted.
func (f AddressFile) keyNames() []string {
	names := slices.Clone(f.KeyCommand)
	for _, part := range f.Parts {
		names = append(names, part.Key...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// namesVariables reports whether the setting called name says a variable or a command by its
// words. BY ITS OWN NAME BESIDE THE PROFILE'S LIST: the next release may read a variable by
// a setting no profile has.
func (f AddressFile) namesVariables(name string) bool {
	return slices.Contains(f.KeyVariable, name) || slices.Contains(f.KeyCommand, name) ||
		slices.ContainsFunc([]string{"env", "variable", "cmd", "command"}, func(word string) bool {
			return strings.Contains(strings.ToLower(name), word)
		})
}

func (f AddressFile) dotenv() bool { return strings.HasSuffix(f.Path, ".env") }

// addresses is each variable that says where the route's calls go.
func (r SignInRoute) addresses() []string { return slices.Concat(r.Address, r.Endpoint) }

// names reports whether the launch says itself that route's calls go to address: by an
// address variable of the route's, a last slash or /v1 aside, or address refers to one. A
// REFERENCE TO ANY OTHER VARIABLE NAMES NOTHING: a file of the box may set it anew.
func (l Launched) names(address string, route SignInRoute) bool {
	bare := func(s string) string {
		return strings.TrimRight(strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(s), "/"), "/v1"), "/")
	}
	referred := ""
	if found := refs().FindStringSubmatch(address); found != nil {
		referred = found[1]
	}
	address = bare(address)
	return slices.ContainsFunc(route.addresses(), func(name string) bool {
		value, digest := l.Env[name], l.Login[name]
		if value == "" && digest == "" {
			return false
		}
		return name == referred || value != "" && bare(value) == address ||
			digest != "" && slices.ContainsFunc([]string{"", "/", "/v1", "/v1/"}, func(end string) bool { return digest == digestOf(address+end) })
	})
}

// places reports whether the launch says where route's calls go.
func (l Launched) places(route SignInRoute) bool {
	return slices.ContainsFunc(route.addresses(), func(name string) bool { return l.Env[name] != "" || l.Login[name] != "" })
}

// refs finds a text that is a reference to a variable, ${VAR} or ${env:VAR}, and no more.
var refs = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^\s*\$\{\s*(?:env:)?\s*(\w+)\s*\}\s*$`) })

// eachName finds each word of a text a variable may be named by.
var eachName = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\w+`) })

// eachWord finds each word of a text.
var eachWord = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`[\w-]+`) })

// referred finds each variable text refers to: ${NAME}, ${env:NAME}, $NAME, and ${NAME with
// whatever a shell takes behind it.
var referred = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\$(?:\{\s*(?:env:)?\s*(\w+)|(\w+))`)
})

// plain finds the host of an address that is no more than scheme://host[:port]/path.
var plain = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9+.-]*://)?([A-Za-z0-9._-]+|\[[0-9A-Fa-f:.]+\])(?::[0-9]*)?(?:/[A-Za-z0-9._~/-]*)?$`)
})

// keysAt is each of keys that is named for a part of address's host
// (DEEPSEEK_API_KEY at llm.deepseek.example). AN ADDRESS THAT SAYS MORE THAN A HOST AND A
// PATH MAY BE ANY HOST, since two readers of it need not agree on one. A host of a
// single part names a machine beside the box, never a vendor.
func keysAt(address string, keys []string) []string {
	vendors, plain := vendorsAt(address)
	return slices.DeleteFunc(slices.Clone(keys), func(key string) bool {
		vendor := vendorOf(key)
		return vendor == "" || plain && !slices.Contains(vendors, vendor)
	})
}

// vendorsAt is each vendor address's host may be named for ([vendorNamed]), false for an
// address that may be any host.
func vendorsAt(address string) (vendors []string, isPlain bool) {
	found := plain().FindStringSubmatch(strings.TrimSpace(address))
	if found == nil {
		return nil, false
	}
	parts := strings.Split(strings.Trim(found[1], "."), ".")
	if len(parts) < 2 {
		return nil, true
	}
	for i, part := range parts {
		parts[i] = vendorNamed(part)
	}
	return parts, true
}

// vendorOf is what key is named for, DEEPSEEK of DEEPSEEK_API_KEY, "" for another name.
func vendorOf(key string) string {
	vendor, _ := strings.CutSuffix(key, "_API_KEY")
	if vendor == key {
		return ""
	}
	return vendor
}

// addressFileFaults is what is wrong with the profile's AddressFiles.
func (p *Profile) addressFileFaults(add func(format string, args ...any)) {
	for i, f := range p.AddressFiles {
		if f.Path == "" || path.IsAbs(f.Path) || path.Clean(f.Path) != f.Path || strings.HasPrefix(f.Path, "..") {
			add("address_files[%d] path %q is no path under the home: name the file relative to it", i, f.Path)
		}
		if f.dotenv() {
			if !f.Variables || f.Provider != "" || len(f.Parts)+len(f.ByHost)+len(f.KeyCommand) > 0 {
				add("address_files[%d] path %q is a file of variables: set variables and no more", i, f.Path)
			}
			continue
		}
		if f.Provider == "" {
			add("address_files[%d] provider is empty: name the setting that names a mapping's provider", i)
		}
		if slices.ContainsFunc(f.ByHost, func(name string) bool { return name == "" || name != strings.ToLower(name) }) {
			add("address_files[%d] by_host holds a name no provider is read by: write each in small letters", i)
		}
		if len(f.Parts) == 0 {
			add("address_files[%d] names no parts: name each setting at the file's top that holds model providers", i)
		}
		for _, part := range f.Parts {
			if len(part.Address) == 0 || slices.Contains(part.Address, "") {
				add("address_files[%d] part %q names no address: name each setting that may hold one there", i, part.Part)
			}
			if !part.Entries.Valid() || part.Entries != "" && (part.Part == "" || part.AsTop) {
				add("address_files[%d] part %q has entries %q: set endpoint, vendor or alias, on a part of its own, or leave it out",
					i, part.Part, part.Entries)
			}
			if part.KeySigns && len(part.Key) == 0 {
				add("address_files[%d] part %q has key_signs and no key: name each setting that holds one there, or leave it out", i, part.Part)
			}
			for provider, since := range part.KeySignsSince {
				if !part.KeySigns || provider != strings.ToLower(provider) || since != SignsNever && (since == "" || Release(since) != since) {
					add("address_files[%d] part %q has key_signs_since %q for %q: set it beside key_signs, a release as "+
						"MAJOR.MINOR.PATCH or never, by a provider's id in small letters", i, part.Part, since, provider)
				}
			}
			if len(part.KeyNeedsAddress)+len(part.KeyNeverAlone) > 0 && (part.Part == "" || part.Entries != "" || !part.KeySigns) {
				add("address_files[%d] part %q has key_needs_address or key_never_alone: set it on a part of its own that "+
					"names its provider and has key_signs", i, part.Part)
			}
			if len(part.ChainNeedsAddress)+len(part.ChainNeverAlone) > 0 && len(part.KeyNeedsAddress)+len(part.KeyNeverAlone) == 0 {
				add("address_files[%d] part %q has chain_needs_address or chain_never_alone: set it beside key_needs_address or "+
					"key_never_alone", i, part.Part)
			}
			for _, lists := range []struct {
				name         string
				needs, never []string
			}{{"key", part.KeyNeedsAddress, part.KeyNeverAlone}, {"chain", part.ChainNeedsAddress, part.ChainNeverAlone}} {
				if both := slices.IndexFunc(lists.never, func(id string) bool { return slices.Contains(lists.needs, id) }); both >= 0 {
					add("address_files[%d] part %q names %q under %s_needs_address and %[4]s_never_alone: leave it under one", i, part.Part,
						lists.never[both], lists.name)
				}
			}
			if len(part.ProviderKey) > 0 && (part.Part == "" || part.Entries != "" || slices.ContainsFunc(part.ProviderKey,
				func(name string) bool { return !slices.Contains(f.KeyVariable, name) })) {
				add("address_files[%d] part %q has provider_key: set it on a part of its own that names its provider, "+
					"each name one of key_variable", i, part.Part)
			}
			if len(part.KeyUnsure) > 0 && (len(part.KeyNeedsAddress)+len(part.KeyNeverAlone) == 0 ||
				slices.ContainsFunc(part.KeyUnsure, func(name string) bool {
					return slices.Contains(part.Key, name) || !slices.Contains(f.KeyVariable, name)
				})) {
				add("address_files[%d] part %q has key_unsure: set it beside key_needs_address or key_never_alone, each name one of "+
					"key_variable and none of key", i, part.Part)
			}
			if len(part.WithAddress) > 0 && part.Entries != EntriesEndpoint {
				add("address_files[%d] part %q has with_address: set it on a part whose entries are %s", i, part.Part, EntriesEndpoint)
			}
			if len(part.WriteAddress) > 0 && (part.Part == "" || part.AsTop || part.Entries.byHost()) {
				add("address_files[%d] part %q has write_address: set it on a part of its own whose entries name their "+
					"provider or are a vendor's", i, part.Part)
			}
		}
	}
}
