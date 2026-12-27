package harnessprofile

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// HostSignIn is what a call on the engine's own host states of its sign-in: Content is the
// harness's settings file at Path, under the home, with it, nil where that file stays as it
// is seeded, and Variable names Provider as the call's, both empty where nothing is named.
type HostSignIn struct {
	Path               string
	Content            []byte
	Variable, Provider string

	// Says is the provider the call's command names ([Profile.ProviderArgs]), empty for none: the
	// call's own, where the sign-in is stated for something beside it alone.
	Says string

	// Unsaid is why the harness didn't say whom the call goes to, nil where it wasn't asked or did.
	// Nothing is stated then.
	Unsaid error
}

// ProviderNamesScript has a harness say which provider each name of a JSON list is
// ([ProviderNamesSaid] reads its answer): Hermes's, by its own table of names, and for no name
// the one it picks by itself.
//
//go:embed hermes_providers.py
var ProviderNamesScript []byte

// ProviderNamesSaid reads the answer of [ProviderNamesScript] in stdout, its last line: each
// name the harness knows, to its provider's id. ok is false where it gave none.
func ProviderNamesSaid(stdout string) (ids map[string]string, ok bool) {
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	said, ok := strings.CutPrefix(strings.TrimSpace(lines[len(lines)-1]), "crewlet-providers ")
	if !ok || json.Unmarshal([]byte(said), &ids) != nil {
		return nil, false
	}
	return ids, true
}

// HostSignIn is what a call states whose environment is env and whose home read reads, nil
// for a file it hasn't: what a launch states in a box ([AddressRule.Stated],
// [ProviderNaming.Of]), in the settings the home is seeded with. NOBODY'S OWN SETTINGS ARE
// THERE, so a sign-in of the call's is the entry's or its login's. What an operator's
// overrides seed there still goes first: a provider named, or an address for the stated one.
// A PROVIDER IS STATED UNDER EACH OF ITS NAMES that the call uses, since the harness looks its
// settings up by the very name: whose is which, means says for those the profile doesn't know.
// IT IS STATED WHERE IT IS CALLED, as in a box (hermes_carry.py's Calls): for the call itself, with
// model, the one it is made with, or for something beside it. A call whose provider the harness
// can't say ends where the settings hold an address or a key, and else goes on with nothing stated.
func (p *Profile) HostSignIn(env map[string]string, model string, read func(rel string) ([]byte, error),
	means func(names []string) (map[string]string, error)) (HostSignIn, error) {

	rules := p.AddressRules()
	if len(rules) == 0 {
		return HostSignIn{}, nil
	}
	by := Launched{Env: env, Login: map[string]string{}}
	// What names a provider: the settings, and the login's own file, which the call has as well.
	var files []AddressRule
	var contents [][]byte
	for _, name := range slices.Sorted(maps.Keys(env)) {
		if strings.TrimSpace(env[name]) != "" && rules[0].IsKey(name) {
			by.Keys = append(by.Keys, name)
		}
	}
	for _, rel := range p.CredentialPaths {
		rule := p.FileRule(path.Base(rel))
		if !rule.dotenv() {
			continue
		}
		content, err := read(rel)
		if err != nil {
			return HostSignIn{}, err
		}
		brought, err := rule.Brings(content)
		if err != nil {
			return HostSignIn{}, err
		}
		files = append(files, rules[0].OfLogin(rel))
		contents = append(contents, content)
		by.Keys = append(by.Keys, brought.Keys...)
		maps.Copy(by.Login, brought.Addresses)
	}
	settings, naming, stated := rules[0], p.Naming(), rules[0].Stated(by)
	at := HostSignIn{Path: settings.Path}
	at.Variable, at.Provider = naming.Of(by)
	if len(stated) == 0 && at.Variable == "" {
		return HostSignIn{}, nil
	}
	var content []byte
	for _, rule := range rules {
		held, err := read(rule.Path)
		if err != nil {
			return HostSignIn{}, err
		}
		if files, contents = append(files, rule), append(contents, held); rule.Path == settings.Path {
			content = held
		}
	}
	for i, file := range files {
		if at.Variable != "" && naming.SaidIn(file, contents[i], by) {
			at.Variable, at.Provider = "", ""
		}
	}
	doc, err := decodeYAML(content)
	if err != nil {
		return HostSignIn{}, fmt.Errorf("the settings seeded at %s can't be read, so the call's sign-in can't be stated there: %w", settings.Path, err)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	changed := false
	if at.Variable != "" {
		less, names, lessErr := naming.LessAuto(settings, content)
		if lessErr != nil {
			return HostSignIn{}, lessErr
		}
		if len(names) > 0 {
			if doc, err = decodeYAML(less); err != nil {
				return HostSignIn{}, err
			}
			changed = true
		}
	}
	var other map[string]string
	run := cmp.Or(at.Provider, naming.runsOn(files, contents, by))
	chooses := "" // The question whether model names a provider itself, which goes before one named elsewhere.
	if settings.mayChoose(doc, model) {
		chooses = chosenBy + model
	}
	if len(stated) > 0 {
		if other, err = naming.others(files, contents, by, run == "", chooses, means); err != nil {
			if settings.holdsOwn(doc) {
				return HostSignIn{}, fmt.Errorf("the harness doesn't say which provider the call goes to, or a name in its settings means; set model.provider, and name each provider by its id, in the settings seeded at %s: %w",
					settings.Path, err)
			}
			at.Unsaid, stated = err, nil
		}
	}
	chosen, asked := "", ""
	if chooses != "" {
		chosen, asked, _ = strings.Cut(other[chooses], " ")
		delete(other, chooses) // An answer to a question, and no name to state anything under.
	}
	run = cmp.Or(chosen, run, other[""])
	id := func(name string) string {
		name = strings.ToLower(strings.TrimSpace(name))
		return cmp.Or(settings.Routes[name].ID, other[name], name)
	}
	beside := namedBeside(doc)
	for _, one := range stated {
		var models []string
		switch here := id(run) == one.Provider; {
		case here && model != "":
			models = []string{model}
			if under, rest, _ := strings.Cut(model, "/"); asked == "" && id(under) == one.Provider {
				asked = rest
			}
			if asked != "" && asked != model {
				models = append(models, asked) // As the harness asks the provider for it.
			}
		case here:
		case slices.ContainsFunc(beside, func(name string) bool { return id(name) == one.Provider }):
			if chosen == "" {
				at.Says = run // Or a model written with the entry's name goes there.
			}
		default:
			continue
		}
		names := []string{one.Provider}
		for _, name := range slices.Sorted(maps.Keys(other)) {
			if other[name] == one.Provider {
				names = append(names, name)
			}
		}
		for _, name := range names {
			own, stateErr := settings.stateIn(doc, one, name, models)
			switch {
			case stateErr != nil:
				return HostSignIn{}, stateErr
			case own && name == at.Provider:
				at.Variable, at.Provider = "", ""
			case !own:
				changed = true
			}
		}
	}
	if !changed {
		return at, nil
	}
	at.Content, err = yaml.Marshal(doc)
	return at, err
}

// besideParts are the parts of the settings that hold what isn't beside the call's own model: that
// one, and the entries a provider's name is looked up in.
var besideParts = []string{"model", "provider", statedPart, namedPart}

// namedBeside is each provider doc names for something beside the call's own model.
func namedBeside(doc map[string]any) []string {
	var names []string
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			for setting, held := range value {
				if name := textOf(held); setting == "provider" && name != "" {
					names = append(names, name)
				}
				walk(held)
			}
		case []any:
			for _, held := range value {
				walk(held)
			}
		}
	}
	for part, value := range doc {
		if !slices.Contains(besideParts, part) {
			walk(value)
		}
	}
	return names
}

// holdsOwn reports whether doc gives something beside the call's own model an address or a key.
func (r AddressRule) holdsOwn(doc map[string]any) bool {
	settings := slices.Concat(r.addressNames(), r.keyNames(), r.KeyVariable, r.KeyCommand)
	var holds func(value any) bool
	holds = func(value any) bool {
		switch value := value.(type) {
		case map[string]any:
			for setting, held := range value {
				if slices.Contains(settings, setting) && textOf(held) != "" || holds(held) {
					return true
				}
			}
		case []any:
			return slices.ContainsFunc(value, holds)
		}
		return false
	}
	return slices.ContainsFunc(r.Parts, func(part AddressPart) bool {
		return !part.AsTop && part.Entries != EntriesVendor && holds(doc[part.Part])
	})
}

// chosenBy goes before a call's model, as its command gives it, in the question which provider
// that model names.
const chosenBy = "-m "

// mayChoose reports whether model may name its provider itself: written `provider:model`, or as
// something doc has an entry for, a provider or an alias.
func (r AddressRule) mayChoose(doc map[string]any, model string) bool {
	return model != "" && (strings.Contains(model, ":") || slices.ContainsFunc(r.Parts, func(part AddressPart) bool {
		var held any = doc
		for step := range strings.SplitSeq(part.Part, ".") {
			in, _ := held.(map[string]any)
			held = in[step]
		}
		entries, _ := held.(map[string]any)
		listed, _ := held.([]any)
		return part.Entries != "" && len(entries)+len(listed) > 0
	}))
}

// others is each name for a provider that a call signed in with by uses, in its environment or in
// contents, the copies of rules' files, and that the profile doesn't know, to its provider's id
// as means has it; where the call's own is open, that one under no name; and under chooses, if
// anything, the one its model names.
func (n ProviderNaming) others(rules []AddressRule, contents [][]byte, by Launched, open bool, chooses string,
	means func(names []string) (map[string]string, error)) (map[string]string, error) {

	between := &AddressNames{}
	between.Gather(rules, contents, by)
	asks := between.Asks()
	named := []string{by.Env[n.Variable]}
	for i, rule := range rules {
		named = append(named, n.set(rule, contents[i])...)
	}
	for _, name := range named {
		name = strings.ToLower(strings.TrimSpace(name))
		if _, known := rules[0].Routes[name]; !known && namesProvider(name) && !slices.Contains(asks, name) {
			asks = append(asks, name)
		}
	}
	if open {
		asks = append(asks, "")
	}
	if chooses != "" {
		asks = append(asks, chooses)
	}
	if len(asks) == 0 {
		return nil, nil
	}
	ids, err := means(asks)
	if err == nil && open && ids[""] == "" && ids[chooses] == "" {
		err = errors.New("it named none")
	}
	return ids, err
}

// stateIn states one in doc's own entry of name, which is its provider's. own is that doc has
// an endpoint of that name already, which stays as it is: by an address in the entry, or by the
// name it is shown under, which the harness takes for any name but a provider's id. models are the
// call's ([StatedSignIn.Settings]).
func (r AddressRule) stateIn(doc map[string]any, one StatedSignIn, name string, models []string) (own bool, err error) {
	at := slices.IndexFunc(r.Parts, func(part AddressPart) bool { return part.Part == statedPart })
	if at < 0 {
		return false, errors.New("the harness's settings have no part that names a provider's address")
	}
	named, _ := doc[namedPart].([]any)
	if slices.ContainsFunc(named, func(endpoint any) bool {
		held, _ := endpoint.(map[string]any)
		return endpointName(textOf(held["name"])) == name
	}) {
		return true, nil
	}
	providers, isMap := doc[statedPart].(map[string]any)
	if !isMap {
		if doc[statedPart] != nil {
			return false, fmt.Errorf("the settings seeded at %s hold no mapping under %s", r.Path, statedPart)
		}
		providers = map[string]any{}
		doc[statedPart] = providers
	}
	says := func(entry map[string]any) bool {
		return slices.ContainsFunc(r.Parts[at].Address, func(setting string) bool { return textOf(entry[setting]) != "" })
	}
	under := name
	for _, spelled := range slices.Backward(slices.Sorted(maps.Keys(providers))) { // The first by name, of two.
		if endpointName(spelled) == name {
			under = spelled
		}
		if entry, _ := providers[spelled].(map[string]any); name != one.Provider && endpointName(textOf(entry["name"])) == name && says(entry) {
			return true, nil
		}
	}
	entry, isMap := providers[under].(map[string]any)
	if !isMap {
		entry = map[string]any{}
		providers[under] = entry
	}
	if says(entry) {
		return true, nil
	}
	// What stands there of another key or another address goes: EACH KEY BESIDE ITS OWN ADDRESS.
	for _, setting := range slices.Concat(r.Parts[at].Key, r.KeyCommand, r.Parts[at].WithAddress) {
		delete(entry, setting)
	}
	settings := one.Settings(models...)
	if both := modelsBeside(entry["models"], settings["models"]); both != nil {
		settings["models"] = both
	}
	maps.Copy(entry, settings)
	return false, nil
}

// modelsBeside is theirs, what an entry says of its models, with what stated says beside it. WHAT
// AN ENTRY SAYS OF A MODEL ITSELF STAYS, in either form the harness reads: a mapping by the
// model's name, or a list.
func modelsBeside(theirs, stated any) any {
	ours, _ := stated.(map[string]any)
	if len(ours) == 0 {
		return theirs
	}
	both := map[string]any{}
	switch held := theirs.(type) {
	case map[string]any:
		maps.Copy(both, held)
	case []any:
		for _, row := range held {
			said, _ := row.(map[string]any)
			name := cmp.Or(textOf(said["id"]), textOf(said["name"]), textOf(row))
			of := map[string]any{}
			maps.Copy(of, said)
			delete(of, "id")
			delete(of, "name")
			both[name] = of
		}
	}
	for name, says := range ours {
		of := maps.Clone(says.(map[string]any))
		held, _ := both[name].(map[string]any)
		maps.Copy(of, held)
		both[name] = of
	}
	return both
}

// statedPart is the part of the settings that has an entry for each provider, and namedPart
// the one that lists endpoints by names of their own.
const (
	statedPart = "providers"
	namedPart  = "custom_providers"
)
