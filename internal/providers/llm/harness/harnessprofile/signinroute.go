package harnessprofile

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/envref"
)

// SignInRoute is one place a harness's model calls go by its environment, and
// what signs them there: a model provider, a cloud or a gateway. An entry and an
// agent each set variables of it, and whose sign-in goes where is read off
// [Profile.SignInRoutes] alone ([Profile.SignIns]).
type SignInRoute struct {
	// ID is the provider as the harness names it.
	ID string `yaml:"id"`

	// Switch is the variable that turns the route on (CLAUDE_CODE_USE_BEDROCK);
	// empty for one that needs none.
	Switch string `yaml:"switch,omitempty"`

	// Address is the variables that say where its calls go. A name ending in "*"
	// stands for a family, as in [Profile.IdentityEnv].
	Address []string `yaml:"address,omitempty"`

	// Place is as Address, for a variable other programs read too (a cloud's
	// region, profile or project): an address only where the route is on, and for
	// a name of MaySign only where the agent claims the route ([SignIns.claims]),
	// or an agent's settings for a cloud's own tool would count as its model's.
	Place []string `yaml:"place,omitempty"`

	// Endpoint is as Place, for one that sends the calls to whoever it names
	// (AWS_ENDPOINT_URL), where a place leaves them with their cloud: an address
	// like any other where the route is on, or where nothing names the run's
	// provider. Elsewhere it is a tool's, and claims nothing.
	Endpoint []string `yaml:"endpoint,omitempty"`

	// Regional is the call of the route's that is not the model's and that an
	// agent's settings for its tools move too; nil for none.
	Regional *RegionalService `yaml:"regional,omitempty"`

	// Signs is the variables that sign its calls in. Where the route has a switch,
	// only while it is on or its address is set.
	Signs []string `yaml:"signs,omitempty"`

	// MaySign is as Signs, for one that is no sign-in by itself (headers, a switch
	// that skips a cloud's signing) or that other programs read too (a cloud's
	// keys): a sign-in only beside an address of the route, under a switch the
	// agent itself turns on, or in place of the entry's own ([SignIns.displaces]).
	MaySign []string `yaml:"may_sign,omitempty"`

	// ByHost says that the key its address's host is named for may sign its calls in
	// too, whichever that is ([keysAt]).
	ByHost bool `yaml:"by_host,omitempty"`

	// NamedByLaunch says that a launch that brings the route's key and an address of it
	// names it as the run's provider, where nobody names one ([ProviderNaming]).
	NamedByLaunch bool `yaml:"named_by_launch,omitempty"`

	// NamedAfter is each route the harness itself picks before this one, by its id, for a
	// launch that brings keys of both: one that does leaves the choice to the harness.
	NamedAfter []string `yaml:"named_after,omitempty"`

	// StatedBy is the one of Signs with which a launch that brings it and an address of the
	// route states the provider in the run's own settings, key and address in one entry
	// ([AddressRule.Stated]); empty for none.
	StatedBy string `yaml:"stated_by,omitempty"`

	// Skip is the one of MaySign that turns off the signing of the route's calls by
	// a cloud's keys (CLAUDE_CODE_SKIP_BEDROCK_AUTH); empty for none.
	Skip string `yaml:"skip,omitempty"`

	// SkipValue is the one value of Skip the harness takes as on, where it takes
	// one (pi's 1); empty for one that takes any but an off ([switchedOn]).
	SkipValue string `yaml:"skip_value,omitempty"`

	// Hosts is the service names its calls go to where nothing else names an
	// address, which a private network may answer for itself (a VPC endpoint), so
	// the engine's proxy admits them wherever they resolve ([Profile.RouteHosts]).
	// A "*" stands for part of a label (a region), and {VARIABLE} for its value. A
	// SERVICE'S NAME, NEVER A CLOUD'S DOMAIN: a private load balancer's name is
	// under that too.
	Hosts []string `yaml:"hosts,omitempty"`

	// MetadataHeader is the header, "Name: value", its cloud's metadata address
	// requires of a client asking for a token, where the harness asks through its
	// proxy; empty for a route that asks nothing there or asks past it.
	MetadataHeader string `yaml:"metadata_header,omitempty"`
}

// enabled reports whether env puts the harness on the route: its switch is on, or
// it needs none.
func (r SignInRoute) enabled(env map[string]string) bool {
	return r.Switch == "" || switchedOn(env[r.Switch])
}

// RouteHosts is the [SignInRoute.Hosts] of every route env puts the harness on,
// each {VARIABLE} filled; a name whose variable is unset or no label is left out.
func (p *Profile) RouteHosts(env map[string]string) []string {
	return hostsOf(slices.DeleteFunc(slices.Clone(p.SignInRoutes), func(r SignInRoute) bool { return !r.enabled(env) }), env)
}

// ModelHosts is the [SignInRoute.Hosts] of the routes that a run's model is on alone
// ([Profile.modelRoutes]).
func (p *Profile) ModelHosts(env map[string]string, model string) []string {
	return hostsOf(p.modelRoutes(env, model), env)
}

// SignsAsMachine reports whether a run's model is on a cloud that env holds nothing to
// sign in to: its calls are then signed by the identity of the machine it runs on.
func (p *Profile) SignsAsMachine(env map[string]string, model string) bool {
	return slices.ContainsFunc(p.modelRoutes(env, model), func(r SignInRoute) bool {
		return r.Skip != "" && !slices.ContainsFunc(slices.Concat(r.Signs, r.MaySign), func(name string) bool {
			return strings.TrimSpace(env[name]) != ""
		})
	})
}

// modelRoutes is the routes that a run's model is on: those env switches the harness
// to, else the one that model names, where it does ([ProviderNamedByModel]), else every
// route that needs no switch.
func (p *Profile) modelRoutes(env map[string]string, model string) []SignInRoute {
	var switched, others []SignInRoute
	provider, _, _ := strings.Cut(model, "/")
	for _, r := range p.SignInRoutes {
		switch {
		case r.Switch != "" && switchedOn(env[r.Switch]):
			switched = append(switched, r)
		case r.Switch == "" && (p.ProviderNamedBy != ProviderNamedByModel || r.ID == provider):
			others = append(others, r)
		}
	}
	if len(switched) > 0 {
		return switched
	}
	return others
}

// hostsOf is the hosts of routes, as [Profile.RouteHosts] answers them.
func hostsOf(routes []SignInRoute, env map[string]string) []string {
	var out []string
	for _, r := range routes {
		for _, host := range r.Hosts {
			filled := true
			host = hostVariable.ReplaceAllStringFunc(host, func(v string) string {
				value := strings.ToLower(env[strings.Trim(v, "{}")])
				filled = filled && hostLabel.MatchString(value)
				return value
			})
			if filled {
				out = append(out, host)
			}
		}
	}
	return out
}

// MetadataHeaders is the [SignInRoute.MetadataHeader] of every route env puts the
// harness on.
func (p *Profile) MetadataHeaders(env map[string]string) []string {
	var out []string
	for _, r := range p.SignInRoutes {
		if r.MetadataHeader != "" && r.enabled(env) && !slices.Contains(out, r.MetadataHeader) {
			out = append(out, r.MetadataHeader)
		}
	}
	return out
}

// hostVariable is a {VARIABLE} of a route's host, hostLabel one label of a name,
// and routeHost a whole name: its last two labels are written out, so no pattern
// stands for a domain.
var (
	hostVariable = regexp.MustCompile(`\{[A-Z][A-Z0-9_]*\}`)
	hostLabel    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	routeHost    = regexp.MustCompile(`^([a-z0-9*-]+\.)*[a-z0-9-]+\.[a-z]+$`)
)

// validateReach holds the route's hosts and metadata header to their shape.
func (r SignInRoute) validateReach(where string, add func(string, ...any)) {
	for _, host := range r.Hosts {
		if !routeHost.MatchString(hostVariable.ReplaceAllString(host, "x")) {
			add("%s.hosts names %q: give a service's name in lower case, its last two labels written out", where, host)
		}
	}
	if name, value, found := strings.Cut(r.MetadataHeader, ": "); r.MetadataHeader != "" && (!found || name == "" || value == "") {
		add("%s.metadata_header is %q: give the header as \"Name: value\"", where, r.MetadataHeader)
	}
}

// RegionalService is a service of AWS a harness signs in to beside its model's.
// WHERE THE ENTRY SIGNS A RUN IN and the agent sets one of Over, the launch sets
// Variable, which AWS's SDKs read before any of them, to the service's address in
// the run's region ([SignIns.Regional]): the call goes where the sign-in belongs,
// and the agent's tools keep their address.
type RegionalService struct {
	// Variable is the service's own endpoint variable (AWS_ENDPOINT_URL_BEDROCK),
	// and Service its name in its host (bedrock).
	Variable string `yaml:"variable"`
	Service  string `yaml:"service"`

	// Over is the variables that move the call or how a sign-in for it is fetched:
	// an endpoint, or a file or a profile of one that may hold one.
	Over []string `yaml:"over"`
}

// ProviderNamedByModel is the [Profile.ProviderNamedBy] of a harness whose model
// begins with its provider's name and a slash.
const ProviderNamedByModel = "model"

// StatedSignIn is a provider as a launch states it in the run's own settings: by which
// variables its key and its address are, never their values.
type StatedSignIn struct {
	Provider, Key, Address string
}

// Settings is s as an entry of Hermes's `providers`, the one harness that has any stated.
// Both by their variables, which Hermes reads in every settings file of its, so neither value
// is written. Hermes takes an entry with an address for an endpoint of its own, "custom" in
// its messages, and speaks the API the entry names to it. IT KEEPS A PROMPT'S CACHE there only
// for a model whose name it knows, or which the entry says so of, each by its own name: so of
// each of models. A box's launch says it itself, with Hermes's own answer in the place of
// true (hermes_carry.py's keeps_cache). A call on the host doesn't ask: Hermes keeps none there
// for one vendor's model alone, which passes such a mark over.
func (s StatedSignIn) Settings(models ...string) map[string]any {
	entry := map[string]any{"base_url": "${" + s.Address + "}", "key_env": s.Key}
	if api := statedAPIs[s.Provider]; api != "" {
		entry["api_mode"], entry["transport"] = api, api
		if len(models) > 0 {
			said := map[string]any{}
			for _, model := range models {
				said[model] = map[string]any{"prompt_caching": true}
			}
			entry["models"] = said
		}
	}
	return entry
}

// statedAPIs is the API of each provider whose own isn't what Hermes speaks to an endpoint
// that names none.
var statedAPIs = map[string]string{"anthropic": "anthropic_messages"}

// Stated is each provider that a launch which signs its run in with by states in the run's
// own settings ([SignInRoute.StatedBy]), by its id. EACH KEY STANDS BESIDE ITS OWN ADDRESS,
// so none where the launch says no address of it, or brings another key of the provider's.
func (r AddressRule) Stated(by Launched) []StatedSignIn {
	var stated []StatedSignIn
	for _, id := range slices.Sorted(maps.Keys(r.Routes)) {
		route := r.Routes[id]
		if route.StatedBy == "" || !slices.Contains(by.Keys, route.StatedBy) ||
			slices.ContainsFunc(route.Signs, func(key string) bool { return key != route.StatedBy && slices.Contains(by.Keys, key) }) {
			continue
		}
		if at := slices.IndexFunc(route.Address, by.says); at >= 0 {
			stated = append(stated, StatedSignIn{Provider: route.ID, Key: route.StatedBy, Address: route.Address[at]})
		}
	}
	return stated
}

// ProviderNaming is how a launch names its run's provider where nobody else does.
type ProviderNaming struct {
	// Variable names it ([Profile.ProviderNamedBy]), and Routes is each route it
	// names ([SignInRoute.NamedByLaunch]).
	Variable string
	Routes   []SignInRoute

	// first is each route the harness picks before one of Routes, by that one's id
	// ([SignInRoute.NamedAfter]).
	first map[string][]SignInRoute
}

// Naming is the profile's [ProviderNaming], the zero one where it names no route.
func (p *Profile) Naming() ProviderNaming {
	n := ProviderNaming{Variable: p.ProviderNamedBy, first: map[string][]SignInRoute{}}
	for _, r := range p.SignInRoutes {
		if !r.NamedByLaunch {
			continue
		}
		n.Routes = append(n.Routes, r)
		for _, other := range p.SignInRoutes {
			if slices.Contains(r.NamedAfter, other.ID) {
				n.first[r.ID] = append(n.first[r.ID], other)
			}
		}
	}
	if len(n.Routes) == 0 {
		return ProviderNaming{}
	}
	return n
}

// Of is the variable a launch that signs its run in with by sets, and to which provider:
// one it gives a key and an address, where by's environment names none and by brings no key
// of one the harness picks before it. Both are empty otherwise. What the harness's files say
// goes first ([ProviderNaming.SaidIn]).
func (n ProviderNaming) Of(by Launched) (variable, provider string) {
	if namesProvider(by.Env[n.Variable]) {
		return "", ""
	}
	for _, r := range n.Routes {
		if slices.ContainsFunc(n.first[r.ID], func(first SignInRoute) bool { return slices.ContainsFunc(by.Keys, first.isSignedBy) }) {
			continue
		}
		if by.places(r) && slices.ContainsFunc(r.Signs, func(key string) bool {
			return strings.TrimSpace(by.Env[key]) != "" || slices.Contains(by.Keys, key)
		}) {
			return n.Variable, r.ID
		}
	}
	return "", ""
}

// SaidIn reports whether content, a copy of rule's file, says where the run's model is
// called: it names a provider, by the variable or beside the model, or gives the model an
// address that isn't by's.
func (n ProviderNaming) SaidIn(rule AddressRule, content []byte, by Launched) bool {
	if len(n.set(rule, content)) > 0 {
		return true
	}
	if rule.dotenv() {
		return false
	}
	doc, err := decodeYAML(content)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(rule.Parts, func(part AddressPart) bool {
		settings := doc
		if part.Part != "" {
			settings, _ = doc[part.Part].(map[string]any)
		}
		if part.Part != "" && !part.AsTop {
			return false
		}
		return namesProvider(textOf(settings[rule.Provider])) || slices.ContainsFunc(part.Address, func(name string) bool {
			at := textOf(settings[name])
			return at != "" && !slices.ContainsFunc(n.Routes, func(r SignInRoute) bool { return by.names(at, r) })
		})
	})
}

// set is each provider that content, a copy of rule's file, names by the variable.
func (n ProviderNaming) set(rule AddressRule, content []byte) []string {
	var values []string
	if rule.dotenv() {
		if said := lastSets(content)[n.Variable]; said.sure {
			values = said.values
		}
	} else if doc, err := decodeYAML(content); err == nil && rule.Variables {
		values = []string{textOf(doc[n.Variable])}
	}
	return slices.DeleteFunc(slices.Clone(values), func(value string) bool { return !namesProvider(value) })
}

// runsOn is the provider the harness's own files, rules' with the copies contents, or by's environment
// name for the run's model, as the harness reads them: its settings, then its .env, then the
// environment. Empty where none does, and the harness picks one.
func (n ProviderNaming) runsOn(rules []AddressRule, contents [][]byte, by Launched) string {
	var dotenv, settings []string
	for i, rule := range rules {
		if rule.dotenv() {
			dotenv = append(dotenv, n.set(rule, contents[i])...)
			continue
		}
		doc, err := decodeYAML(contents[i])
		if err != nil {
			continue
		}
		for _, part := range rule.Parts {
			held := doc
			if part.Part != "" {
				held, _ = doc[part.Part].(map[string]any)
			}
			if name := textOf(held[rule.Provider]); (part.Part == "" || part.AsTop) && namesProvider(name) {
				settings = append(settings, name)
			}
		}
	}
	for _, name := range slices.Concat(settings, dotenv, []string{by.Env[n.Variable]}) {
		if namesProvider(name) {
			return strings.TrimSpace(name)
		}
	}
	return ""
}

// LessAuto is content, a copy of rule's file, with each setting commented out that says no
// more than that the harness picks the provider itself, with its name, for a
// launch that names one ([ProviderNaming.Of]).
func (n ProviderNaming) LessAuto(rule AddressRule, content []byte) (rest []byte, names []string, err error) {
	picks := func(value string) bool { return value != "" && !namesProvider(value) }
	if rule.dotenv() {
		read, readErr := readEnv(content)
		if readErr != nil {
			return nil, nil, readErr
		}
		less, taken := read.less(content, nil, func(set envSet) string {
			if set.name == n.Variable && picks(set.raw) {
				return whyOpen
			}
			return ""
		})
		return less, taken.Settings(), nil
	}
	doc, err := decodeYAML(content)
	if err != nil {
		//nolint:nilerr // [AddressRule.LessAddress] answers for a file nobody can read.
		return content, nil, nil
	}
	var out []goneSetting
	if rule.Variables && picks(textOf(doc[n.Variable])) {
		out = append(out, goneSetting{path: []any{n.Variable}, why: whyOpen})
	}
	for _, part := range rule.Parts {
		settings, at := doc, []any{rule.Provider}
		if part.Part != "" {
			settings, _ = doc[part.Part].(map[string]any)
			at = []any{part.Part, rule.Provider}
		}
		if (part.Part == "" || part.AsTop) && picks(textOf(settings[rule.Provider])) {
			out = append(out, goneSetting{path: at, why: whyOpen})
		}
	}
	if len(out) == 0 {
		return content, nil, nil
	}
	for _, one := range out {
		names = append(names, pathText(one.path))
	}
	if rest, err = settingsOut(content, out); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", strings.Join(names, ", "), err)
	}
	return rest, names, nil
}

// namesProvider reports whether value, of a variable that names the run's provider, does.
func namesProvider(value string) bool {
	value = strings.TrimSpace(value)
	return value != "" && !strings.EqualFold(value, "auto")
}

// signs reports whether the route lists name as signing its calls in.
func (r SignInRoute) signs(name string) bool {
	return slices.Contains(r.Signs, name) || slices.Contains(r.MaySign, name)
}

// where is every variable that says where the route's calls go.
func (r SignInRoute) where() []string { return slices.Concat(r.Address, r.Endpoint, r.Place) }

// clone copies r so that no slice is shared.
func (r SignInRoute) clone() SignInRoute {
	r.Address, r.Place, r.Endpoint = slices.Clone(r.Address), slices.Clone(r.Place), slices.Clone(r.Endpoint)
	r.Signs, r.MaySign, r.Hosts = slices.Clone(r.Signs), slices.Clone(r.MaySign), slices.Clone(r.Hosts)
	r.NamedAfter = slices.Clone(r.NamedAfter)
	if r.Regional != nil {
		regional := *r.Regional
		regional.Over = slices.Clone(regional.Over)
		r.Regional = &regional
	}
	return r
}

// IsAddress reports whether name says where this harness's calls go, whatever it
// is named like: one of identity_env, or an address, endpoint or place of a route.
func (p *Profile) IsAddress(name string) bool {
	stands := func(declared string) bool { return p.standsFor(declared, name) }
	return slices.ContainsFunc(p.IdentityEnv, stands) || slices.ContainsFunc(p.SignInRoutes, func(r SignInRoute) bool {
		return slices.ContainsFunc(r.where(), stands)
	})
}

// IsSignIn reports whether name is part of how this harness signs in: its token
// and key variables, sign_in_env, subscription_env, and what a route is switched
// on or signed in by.
func (p *Profile) IsSignIn(name string) bool {
	_, subscription := p.SubscriptionEnv[name]
	return subscription || p.listed(name) || slices.ContainsFunc(p.SignInRoutes, func(r SignInRoute) bool {
		return r.Switch == name || r.signs(name)
	})
}

// listed reports whether name signs this harness in whatever else is set.
func (p *Profile) listed(name string) bool {
	return name != "" && (name == p.TokenEnv || name == p.APIKeyEnv || slices.Contains(p.SignInEnv, name))
}

// SignIns is own, an agent's variables each to its text or value, read against
// [Profile.SignInRoutes] over entry, its entry's, whose model is model.
type SignIns struct {
	profile    *Profile
	own, entry map[string]string
	provider   string

	// unnamed is whether nothing names the provider of a harness of many: the
	// harness picks it, so any route may be the one in use.
	unnamed bool
}

// SignIns reads own over entry ([SignIns]).
func (p *Profile) SignIns(own, entry map[string]string, model string) SignIns {
	s := SignIns{profile: p, own: own, entry: entry}
	named := ""
	switch by := p.ProviderNamedBy; {
	case by == ProviderNamedByModel:
		if provider, _, found := strings.Cut(model, "/"); found {
			named = provider
		}
	case by != "":
		if named = own[by]; strings.TrimSpace(named) == "" {
			named = entry[by]
		}
	}
	if slices.ContainsFunc(p.SignInRoutes, func(r SignInRoute) bool { return r.ID == strings.TrimSpace(named) }) {
		s.provider = strings.TrimSpace(named)
	}
	s.unnamed = p.ProviderNamedBy != "" && strings.TrimSpace(named) == ""
	return s
}

// ProviderKnown reports whether the route the run's model is on is known, for a
// harness of many providers.
func (s SignIns) ProviderKnown() bool { return s.provider != "" }

// SignsProvider reports whether name, one of the agent's, signs in the provider
// of the run's model ([SignIns.ProviderKnown]).
func (s SignIns) SignsProvider(name string) bool {
	return s.provider != "" && slices.ContainsFunc(s.profile.SignInRoutes, func(r SignInRoute) bool {
		return r.ID == s.provider && s.signsIn(r, name)
	})
}

// EntrySignsProvider is as SignsProvider, for a name of the entry's.
func (s SignIns) EntrySignsProvider(name string) bool {
	return s.provider != "" && slices.ContainsFunc(s.profile.SignInRoutes, func(r SignInRoute) bool {
		return r.ID == s.provider && r.signs(name)
	})
}

// on reports whether r is the route in use: the model's provider's, or the one
// its switch turns on, the agent's before the entry's. AN ENTRY'S SWITCH is off
// once the agent signs in on another route, since it goes with the entry's sign-in.
func (s SignIns) on(r SignInRoute) bool {
	if r.Switch == "" {
		return s.provider == r.ID && s.provider != ""
	}
	if value, set := s.own[r.Switch]; set {
		return switchedOn(value)
	}
	return switchedOn(s.entry[r.Switch]) && !slices.ContainsFunc(slices.Collect(maps.Keys(s.own)), func(name string) bool {
		return strings.TrimSpace(s.own[name]) != "" && !r.signs(name) && s.profile.listed(name) && !s.Off(name)
	})
}

// switchedOn reports whether value, a switch's, turns it on.
func switchedOn(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "0", "false", "no", "off":
		return false
	}
	return true
}

// Off reports whether name is a switch the agent sets to off: no sign-in, but the
// end of one of the entry's that needs it on.
func (s SignIns) Off(name string) bool {
	value, set := s.own[name]
	return set && !switchedOn(value) && slices.ContainsFunc(s.profile.SignInRoutes, func(r SignInRoute) bool {
		return r.Switch == name
	})
}

// addresses is each of the agent's variables that is an address of r, sorted.
func (s SignIns) addresses(r SignInRoute) []string {
	if s.on(r) {
		return s.setOf(slices.Concat(r.Address, s.endpoints(r), r.Place))
	}
	return s.claiming(r)
}

// claiming is each of the agent's variables that sends r's calls to an address it
// chose, sorted: its address, and its endpoint where r is or may be the route in use.
func (s SignIns) claiming(r SignInRoute) []string {
	if s.on(r) || s.unnamed {
		return s.setOf(slices.Concat(r.Address, s.endpoints(r)))
	}
	return s.setOf(r.Address)
}

// endpoints is r's endpoints less those its regional address goes before.
func (s SignIns) endpoints(r SignInRoute) []string {
	if s.regional(r) == "" {
		return r.Endpoint
	}
	return slices.DeleteFunc(slices.Clone(r.Endpoint), func(name string) bool { return slices.Contains(r.Regional.Over, name) })
}

// regional is where the entry's sign-in belongs for r's regional service: the
// address the entry sets, or its region's own. "" for a route with none, one the
// agent names an address of its own for, or where the run's region is not known;
// and where the entry signs in by none of r's names, a web identity say, which is
// first sent elsewhere for keys.
func (s SignIns) regional(r SignInRoute) string {
	if r.Regional == nil || !s.on(r) || strings.TrimSpace(s.own[r.Regional.Variable]) != "" ||
		!slices.ContainsFunc(slices.Collect(maps.Keys(s.entry)), func(name string) bool {
			return r.signs(name) && strings.TrimSpace(s.entry[name]) != ""
		}) {
		return ""
	}
	for _, name := range []string{r.Regional.Variable, "AWS_ENDPOINT_URL"} {
		if at := strings.TrimSpace(s.entry[name]); at != "" {
			return at
		}
	}
	return awsAddress(r.Regional.Service, s.awsRegion())
}

// Regional is the variables a launch sets over the agent's in a run its entry signs
// in, each to its address ([RegionalService]); none where the agent moves nothing.
func (s SignIns) Regional() map[string]string {
	pins := map[string]string{}
	for _, r := range s.profile.SignInRoutes {
		if at := s.regional(r); at != "" && len(s.setOf(r.Regional.Over)) > 0 {
			pins[r.Regional.Variable] = at
		}
	}
	return pins
}

// awsRegion is the region the run's environment names, "" for none.
func (s SignIns) awsRegion() string {
	for _, name := range []string{"AWS_REGION", "AWS_DEFAULT_REGION"} {
		region, set := s.own[name]
		if !set {
			region = s.entry[name]
		}
		if region = strings.TrimSpace(region); region != "" {
			return region
		}
	}
	return ""
}

// AWSPartition is a partition of AWS whose services' hosts end in Domain. Regions is
// its regions' names, as an expression both Go and a box's grep -E read.
type AWSPartition struct{ Regions, Domain string }

// Address is service's own address in region, one of the partition's.
func (p AWSPartition) Address(service, region string) string {
	return "https://" + service + "." + region + "." + p.Domain
}

// AWSPartitions is the partitions whose hosts are known. Another's region has no
// address here, and neither does what is no region.
func AWSPartitions() []AWSPartition {
	return []AWSPartition{
		{Regions: `^((us|eu|ap|sa|ca|me|af|il|mx)|us-gov)-[a-z]+-[0-9]+$`, Domain: "amazonaws.com"},
		{Regions: `^cn-[a-z]+-[0-9]+$`, Domain: "amazonaws.com.cn"},
	}
}

var awsRegions = sync.OnceValue(func() []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, p := range AWSPartitions() {
		out = append(out, regexp.MustCompile(p.Regions))
	}
	return out
})

// awsAddress is service's own address in region, "" where it is not known
// ([AWSPartitions]).
func awsAddress(service, region string) string {
	for i, p := range AWSPartitions() {
		if awsRegions()[i].MatchString(region) {
			return p.Address(service, region)
		}
	}
	return ""
}

// setOf is each of the agent's variables that one of names stands for, sorted.
func (s SignIns) setOf(names []string) []string {
	return s.set(func(name string) bool {
		return slices.ContainsFunc(names, func(declared string) bool { return s.profile.standsFor(declared, name) })
	})
}

// claims reports whether the agent makes r its own, so that anything of r it sets
// is meant for its model: it sets r's address ([SignIns.claiming]), or turns r on
// by its switch. A place beside the entry's switch claims nothing.
func (s SignIns) claims(r SignInRoute) bool {
	return len(s.claiming(r)) > 0 || r.Switch != "" && switchedOn(s.own[r.Switch])
}

// displaces reports whether name, which may sign r in, takes the place of the
// entry's own sign-in there: the entry sets the credential too, to another value,
// and signs r's calls in by nothing that ranks above it, nor skips signing them,
// when its keys sign nothing and what does (a header) would be lost to a tool's.
func (s SignIns) displaces(r SignInRoute, name string) bool {
	return s.on(r) && !s.entrySkips(r) && slices.Contains(r.MaySign, name) && IsCredentialName(name) &&
		strings.TrimSpace(s.entry[name]) != "" && s.entry[name] != s.own[name] &&
		!slices.ContainsFunc(r.Signs, func(certain string) bool { return strings.TrimSpace(s.entry[certain]) != "" })
}

// entrySkips reports whether the entry turns off the signing of r's calls, and the
// agent does not turn it on again.
func (s SignIns) entrySkips(r SignInRoute) bool {
	if value, set := s.own[r.Skip]; set && !r.skips(value) {
		return false
	}
	return r.Skip != "" && r.skips(s.entry[r.Skip])
}

// skips reports whether value, of r's Skip, turns the signing off.
func (r SignInRoute) skips(value string) bool {
	if r.SkipValue != "" {
		return value == r.SkipValue
	}
	return switchedOn(value)
}

// signsIn reports whether name, one of the agent's, would sign r's calls in as
// the agent.
func (s SignIns) signsIn(r SignInRoute, name string) bool {
	return slices.Contains(r.Signs, name) ||
		slices.Contains(r.MaySign, name) && (s.claims(r) || s.displaces(r, name))
}

// set is each of the agent's variables that is not blank and that match takes, sorted.
func (s SignIns) set(match func(string) bool) []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(s.own)), func(name string) bool {
		return strings.TrimSpace(s.own[name]) == "" || !match(name)
	})
}

// unrouted is each of the agent's variables of identity_env that no route holds,
// as an override may add: on a harness of one vendor, an address of every sign-in.
func (s SignIns) unrouted() []string {
	return s.set(func(name string) bool {
		stands := func(declared string) bool { return s.profile.standsFor(declared, name) }
		return !s.profile.EnvSignIn && slices.ContainsFunc(s.profile.IdentityEnv, stands) &&
			!slices.ContainsFunc(s.profile.SignInRoutes, func(r SignInRoute) bool {
				return slices.ContainsFunc(r.where(), stands)
			})
	})
}

// Addresses is each of the agent's variables that says where its harness's calls
// go or which provider's they are, sorted.
func (s SignIns) Addresses() []string {
	names := s.unrouted()
	for _, r := range s.profile.SignInRoutes {
		names = append(names, s.addresses(r)...)
	}
	names = append(names, s.set(func(name string) bool { return name == s.profile.ProviderNamedBy })...)
	slices.Sort(names)
	return slices.Compact(names)
}

// AddressesOf is each of the agent's variables that is an address name's sign-in
// is sent to, sorted. A KEY THAT ONLY DISPLACES THE ENTRY'S HAS NONE: the region
// beside it is the agent's tool's, and says nothing of where its model's calls go.
func (s SignIns) AddressesOf(name string) []string {
	names := s.unrouted()
	for _, r := range s.profile.SignInRoutes {
		if r.Switch == name || slices.Contains(r.Signs, name) || slices.Contains(r.MaySign, name) && s.claims(r) {
			names = append(names, s.addresses(r)...)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// Own is each of the agent's variables that signs its harness in as the agent
// itself, sorted: those the harness always signs in by, those of a route in use
// or of one whose address the agent sets, and, for a harness that signs in by any
// credential-named variable ([Profile.EnvSignIn]), one the entry sets too. Any
// other credential is a tool's. A switch set to off is one only where the entry
// has it on.
func (s SignIns) Own() []string {
	return s.set(func(name string) bool {
		if s.profile.IsAddress(name) || s.Off(name) && !switchedOn(s.entry[name]) {
			return false
		}
		_, entrys := s.entry[name]
		return s.profile.listed(name) || s.profile.EnvSignIn && entrys && IsCredentialName(name) || s.signsRoute(name)
	})
}

// signsRoute reports whether name, set by the agent, signs one of the routes in.
func (s SignIns) signsRoute(name string) bool {
	return slices.ContainsFunc(s.profile.SignInRoutes, func(r SignInRoute) bool {
		return s.signsIn(r, name) && (s.claims(r) || s.on(r) || r.Switch == "" && !s.profile.EnvSignIn)
	})
}

// Certain reports whether name is a sign-in by itself, not one only an address
// beside it makes one ([SignInRoute.MaySign]).
func (s SignIns) Certain(name string) bool {
	return s.profile.listed(name) || !slices.ContainsFunc(s.profile.SignInRoutes, func(r SignInRoute) bool {
		return slices.Contains(r.MaySign, name)
	}) || slices.ContainsFunc(s.profile.SignInRoutes, func(r SignInRoute) bool { return slices.Contains(r.Signs, name) })
}

// KeepsSwitch reports whether name is the entry's switch of a route the agent
// signs in on itself with one of own: it says where the calls go, not whose they
// are, and without it the agent's sign-in would be sent nowhere.
func (s SignIns) KeepsSwitch(name string, own []string) bool {
	return slices.ContainsFunc(s.profile.SignInRoutes, func(r SignInRoute) bool {
		return r.Switch == name && s.on(r) &&
			slices.ContainsFunc(own, func(mine string) bool { return s.signsIn(r, mine) })
	})
}

// Unkeyed reports whether name, a switch the agent sets, turns on a route none of
// own, the agent's sign-ins there, signs in: there says which of them the run has.
// NEVER BESIDE A FILE AWS'S SDKS SIGN IN BY, which the engine does not read.
func (s SignIns) Unkeyed(name string, own []string, there func(string) bool) bool {
	if strings.TrimSpace(s.own["AWS_PROFILE"]) != "" || strings.TrimSpace(s.own["AWS_WEB_IDENTITY_TOKEN_FILE"]) != "" {
		return false
	}
	return slices.ContainsFunc(s.profile.SignInRoutes, func(r SignInRoute) bool {
		keys := slices.DeleteFunc(slices.Clone(own), func(mine string) bool { return !r.signs(mine) })
		return r.Switch == name && len(keys) > 0 && !slices.ContainsFunc(keys, there)
	})
}

// SameRoute reports whether name, one of the entry's, signs in a route that own,
// the agent's sign-ins, take over: one of them signs it in, and the agent sets
// its address or the run's model is on it. ELSEWHERE A SHARED KEY STAYS: it goes
// to the entry's own address, and may be the one the model needs.
func (s SignIns) SameRoute(name string, own []string) bool {
	return slices.ContainsFunc(s.profile.SignInRoutes, func(r SignInRoute) bool {
		return r.signs(name) && (len(s.claiming(r)) > 0 || r.ID == s.provider) &&
			slices.ContainsFunc(own, func(mine string) bool { return s.signsIn(r, mine) })
	})
}

// validateSignInRoutes holds [Profile.SignInRoutes] and [Profile.ProviderNamedBy]
// to a shape the engine can read.
func (p *Profile) validateSignInRoutes(add func(string, ...any)) {
	seen := map[string]bool{}
	for i, r := range p.SignInRoutes {
		if strings.TrimSpace(r.ID) == "" || seen[r.ID] {
			add("sign_in_routes[%d] needs an id of its own, not %q", i, r.ID)
		}
		seen[r.ID] = true
		for _, name := range slices.Concat(r.Signs, r.MaySign) {
			if !envref.ValidName(name) {
				add("sign_in_routes[%d] %q is not an environment variable name", i, name)
			}
		}
		for _, name := range r.where() {
			if !envref.ValidName(strings.TrimSuffix(name, "*")) {
				add("sign_in_routes[%d] %q is not an environment variable name, nor how several begin and a *", i, name)
			}
		}
		if at := r.Regional; at != nil && (at.Service == "" || len(at.Over) == 0 || !slices.Contains(r.Endpoint, at.Variable)) {
			add("sign_in_routes[%d] regional needs a service, what it goes over, and one of the route's endpoint variables", i)
		}
		if r.Skip != "" && !slices.Contains(r.MaySign, r.Skip) {
			add("sign_in_routes[%d] skip %q is not one of the route's may_sign", i, r.Skip)
		}
		if r.ByHost && len(r.Address) == 0 {
			add("sign_in_routes[%d] by_host is set without an address, whose host names the key", i)
		}
		if r.NamedByLaunch && (len(r.Address) == 0 || len(r.Signs) == 0 || p.ProviderNamedBy == "" || p.ProviderNamedBy == ProviderNamedByModel) {
			add("sign_in_routes[%d] named_by_launch needs an address, a key that signs and the variable provider_named_by names", i)
		}
		for _, first := range r.NamedAfter {
			if !r.NamedByLaunch || first == r.ID || !slices.ContainsFunc(p.SignInRoutes, func(other SignInRoute) bool { return other.ID == first }) {
				add("sign_in_routes[%d] named_after %q needs named_by_launch, and is another route's id", i, first)
			}
		}
		if r.StatedBy != "" && p.HomeDaemon == nil {
			add("sign_in_routes[%d] stated_by needs a home_daemon: a home's settings are one call's at a time", i)
		}
		if r.StatedBy != "" && (len(r.Address) == 0 || !slices.Contains(r.Signs, r.StatedBy)) {
			add("sign_in_routes[%d] stated_by needs an address, and is one of the route's signs", i)
		}
		if r.SkipValue != "" && r.Skip == "" {
			add("sign_in_routes[%d] skip_value is set without skip", i)
		}
		r.validateReach(fmt.Sprintf("sign_in_routes[%d]", i), add)
		if r.Switch != "" && !envref.ValidName(r.Switch) {
			add("sign_in_routes[%d] %q is not an environment variable name", i, r.Switch)
		}
	}
	if by := p.ProviderNamedBy; by != "" && by != ProviderNamedByModel && !envref.ValidName(by) {
		add("provider_named_by %q is neither %q nor an environment variable name", by, ProviderNamedByModel)
	}
	if p.ProviderNamedBy != "" && !p.EnvSignIn {
		add("provider_named_by is set without env_sign_in: only a harness of many providers has one to name")
	}
}
