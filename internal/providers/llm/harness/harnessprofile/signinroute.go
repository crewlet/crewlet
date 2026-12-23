package harnessprofile

import (
	"maps"
	"slices"
	"strings"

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
	// a name of MaySign only where the agent itself turned it on, or an agent's
	// settings for a cloud's own tool would count as its model's.
	Place []string `yaml:"place,omitempty"`

	// Signs is the variables that sign its calls in. Where the route has a switch,
	// only while it is on or its address is set.
	Signs []string `yaml:"signs,omitempty"`

	// MaySign is as Signs, for one that is no sign-in by itself (headers, a switch
	// that skips a cloud's signing) or that other programs read too (a cloud's
	// keys): a sign-in only beside an address of the route, under a switch the
	// agent itself turns on, or in place of the entry's own ([SignIns.displaces]).
	MaySign []string `yaml:"may_sign,omitempty"`
}

// ProviderNamedByModel is the [Profile.ProviderNamedBy] of a harness whose model
// begins with its provider's name and a slash.
const ProviderNamedByModel = "model"

// signs reports whether the route lists name as signing its calls in.
func (r SignInRoute) signs(name string) bool {
	return slices.Contains(r.Signs, name) || slices.Contains(r.MaySign, name)
}

// clone copies r so that no slice is shared.
func (r SignInRoute) clone() SignInRoute {
	r.Address, r.Place = slices.Clone(r.Address), slices.Clone(r.Place)
	r.Signs, r.MaySign = slices.Clone(r.Signs), slices.Clone(r.MaySign)
	return r
}

// IsAddress reports whether name says where this harness's calls go, whatever it
// is named like: one of identity_env, or an address or place of a route.
func (p *Profile) IsAddress(name string) bool {
	stands := func(declared string) bool { return p.standsFor(declared, name) }
	return slices.ContainsFunc(p.IdentityEnv, stands) || slices.ContainsFunc(p.SignInRoutes, func(r SignInRoute) bool {
		return slices.ContainsFunc(r.Address, stands) || slices.ContainsFunc(r.Place, stands)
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
}

// SignIns reads own over entry ([SignIns]).
func (p *Profile) SignIns(own, entry map[string]string, model string) SignIns {
	s := SignIns{profile: p, own: own, entry: entry}
	named := ""
	switch by := p.ProviderNamedBy; {
	case by == ProviderNamedByModel:
		named, _, _ = strings.Cut(model, "/")
	case by != "":
		if named = own[by]; strings.TrimSpace(named) == "" {
			named = entry[by]
		}
	}
	if slices.ContainsFunc(p.SignInRoutes, func(r SignInRoute) bool { return r.ID == strings.TrimSpace(named) }) {
		s.provider = strings.TrimSpace(named)
	}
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
	names := r.Address
	if s.on(r) {
		names = slices.Concat(r.Address, r.Place)
	}
	return s.setOf(names)
}

// setOf is each of the agent's variables that one of names stands for, sorted.
func (s SignIns) setOf(names []string) []string {
	return s.set(func(name string) bool {
		return slices.ContainsFunc(names, func(declared string) bool { return s.profile.standsFor(declared, name) })
	})
}

// claims reports whether the agent makes r its own, so that anything of r it sets
// is meant for its model: it sets r's address, or turns r on by its switch. A
// place beside the entry's switch claims nothing.
func (s SignIns) claims(r SignInRoute) bool {
	return len(s.setOf(r.Address)) > 0 || r.Switch != "" && switchedOn(s.own[r.Switch])
}

// displaces reports whether name, which may sign r in, takes the place of the
// entry's own sign-in there: the entry sets the credential too, to another value,
// and signs r's calls in by nothing that ranks above it.
func (s SignIns) displaces(r SignInRoute, name string) bool {
	return s.on(r) && slices.Contains(r.MaySign, name) && IsCredentialName(name) &&
		strings.TrimSpace(s.entry[name]) != "" && s.entry[name] != s.own[name] &&
		!slices.ContainsFunc(r.Signs, func(certain string) bool { return strings.TrimSpace(s.entry[certain]) != "" })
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
				return slices.ContainsFunc(r.Address, stands) || slices.ContainsFunc(r.Place, stands)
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
// is sent to, sorted.
func (s SignIns) AddressesOf(name string) []string {
	names := s.unrouted()
	for _, r := range s.profile.SignInRoutes {
		if r.Switch == name || s.signsIn(r, name) {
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

// SameRoute reports whether name, one of the entry's, signs in a route that own,
// the agent's sign-ins, take over: one of them signs it in, and the agent sets
// its address or the run's model is on it. ELSEWHERE A SHARED KEY STAYS: it goes
// to the entry's own address, and may be the one the model needs.
func (s SignIns) SameRoute(name string, own []string) bool {
	return slices.ContainsFunc(s.profile.SignInRoutes, func(r SignInRoute) bool {
		return r.signs(name) && (len(s.setOf(r.Address)) > 0 || r.ID == s.provider) &&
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
		for _, name := range slices.Concat(r.Address, r.Place) {
			if !envref.ValidName(strings.TrimSuffix(name, "*")) {
				add("sign_in_routes[%d] %q is not an environment variable name, nor how several begin and a *", i, name)
			}
		}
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
