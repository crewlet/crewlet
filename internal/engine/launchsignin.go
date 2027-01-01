package engine

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"

	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A SIGN-IN'S ADDRESS COMES FROM WHERE IT WAS CONFIGURED, not from a file of the
// box. An agent may set where its harness's calls go, what signs them in, or
// both; its entry (providers.llm) has its own of each. WHETHER THE AGENT SIGNS IN ITSELF IS
// DECIDED BY WHAT IT DECLARES, never by what resolved, and where it does nothing
// its entry signs in by reaches the box: no variable, header or login. Which
// variable is an address and what signs in there is the harness's own table
// ([harnessprofile.Profile.SignInRoutes]), and a launch keeps to one revision's
// settings ([Engine.agentSignInNow]).

// notThere stands for the value of a name the agent declares and nothing
// resolved, wherever names are judged. It never reaches a box.
const notThere = "${}"

// readSignIns is declared, an agent's variables each to its text or its value, read
// against how entry's harness signs in.
func readSignIns(entry *harness.Provider, declared map[string]string) harnessprofile.SignIns {
	profile := entry.Profile()
	return profile.SignIns(declared, entry.SandboxEnv(), entry.ModelArgument())
}

// agentSignIn is an agent's own part of how a run on entry signs in.
type agentSignIn struct {
	entry    *harness.Provider
	profile  harnessprofile.Profile
	declared map[string]string
	uses     harnessprofile.SignIns

	// own is the names the agent signs the harness in by
	// ([harnessprofile.SignIns.Own]), and lacking those that leave the run
	// without a sign-in, for the reason why: what it declares of them and of their
	// addresses that resolved to nothing, where nothing else does.
	own, lacking []string
	why          string

	// withheld is those of own the run is not given: the address each is for is
	// absent, and the entry's is not where the agent configured it.
	withheld []string

	// unsigned is whether the run starts with no sign-in, and entrys whether the
	// entry's is the one it starts with.
	unsigned, entrys bool
}

// agentSignInOf judges values, what an agent's variables resolved to, and
// absent, the names of those that resolved to nothing, each to whether it may
// (optional_keys). ONE THAT MAY counts as not declared, so the entry's sign-in
// is used in its place, unless the agent sets the address it is for: that
// address is never the entry's sign-in's.
func agentSignInOf(entry *harness.Provider, values map[string]string, absent map[string]bool) agentSignIn {
	s := agentSignIn{entry: entry, profile: entry.Profile(), declared: map[string]string{}, why: absentSignIn}
	maps.Copy(s.declared, values)
	for name, optional := range absent {
		if !optional {
			s.declared[name] = notThere
		}
	}
	s.uses = readSignIns(entry, s.declared)
	for _, name := range slices.Sorted(maps.Keys(absent)) {
		if absent[name] && !s.profile.IsAddress(name) && len(s.uses.AddressesOf(name)) > 0 {
			s.declared[name] = notThere
		}
	}
	s.own = s.uses.Own()
	for _, name := range s.own {
		if s.declared[name] == notThere {
			s.lacking = append(s.lacking, name)
		}
		for _, address := range s.uses.AddressesOf(name) {
			if s.declared[address] == notThere {
				s.lacking, s.withheld = append(s.lacking, address), append(s.withheld, name)
			}
		}
	}
	slices.Sort(s.lacking)
	s.lacking, s.withheld = slices.Compact(s.lacking), slices.Compact(s.withheld)
	if s.profile.EnvSignIn {
		s.judgeProvider()
		return s
	}
	// ONE VENDOR: any sign-in of the agent's is the run's, and one that only an
	// address makes a sign-in (a header) stands for none beside a key.
	certain := slices.DeleteFunc(slices.Clone(s.own), func(name string) bool { return !s.uses.Certain(name) })
	if len(certain) == 0 {
		certain = s.own
	}
	s.entrys = len(s.own) == 0
	s.unsigned = !s.entrys && (len(s.withheld) > 0 || !slices.ContainsFunc(certain, s.there))
	if s.unsigned {
		s.withheld = s.own
		if len(s.lacking) == 0 {
			s.lacking, s.why = s.own, turnedOff
		}
	}
	return s
}

// Why a run starts signed in to no model ([agentSignIn.why]).
const (
	absentSignIn = "the agent sets its own model sign-in in role.sandbox and these variables of it resolved to " +
		"nothing, so the run starts signed in to no model; the entry's own sign-in is not used in its place"
	turnedOff = "the agent turns off, by these variables of role.sandbox, the cloud its entry signs in on, and sets " +
		"no model sign-in of its own, so the run starts signed in to no model: take them out, or set one"
	takenOver = "the agent sets, by these variables of role.sandbox, the address of a model provider and its own " +
		"sign-in there; the entry's key for the run's model may be used at that address, so the run is not given it " +
		"and starts signed in to no model: take the address out, or set the model's key beside it"
)

// there reports whether name, one of own, is a sign-in the run has: no switch of a
// cloud whose keys, declared beside it, are all absent.
func (s agentSignIn) there(name string) bool {
	held := func(name string) bool { return s.declared[name] != notThere && !slices.Contains(s.withheld, name) }
	return held(name) && !s.uses.Off(name) && !s.uses.Unkeyed(name, s.own, held)
}

// judgeProvider judges the run's sign-in on a harness of many providers BY THE
// ONE ITS MODEL IS ON: an absent key of another's leaves the entry's for that
// model. Where nothing the engine reads names it, a run with any other sign-in of
// the entry's is not taken for one with none, and none with one of the agent's
// for the entry's, which its refusal would then be held against. NOR IS ONE THE
// ENTRY'S whose every sign-in for that provider is kept out of its box, since the
// agent took over an address one key serves too: a key kept out leaves the run
// with none, and a login, which may hold no sign-in for it, is said to be
// ([agentSignIn.logLeftOut]).
func (s *agentSignIn) judgeProvider() {
	entrys := slices.DeleteFunc(slices.Sorted(maps.Keys(s.entry.SandboxEnv())), func(name string) bool {
		return s.profile.IsAddress(name) || !signInName(&s.profile, name)
	})
	kept := func(name string) bool { return !s.replaces(name) }
	if !s.uses.ProviderKnown() {
		s.entrys = len(s.own) == 0
		s.unsigned = !s.entrys && !slices.ContainsFunc(entrys, kept) && !slices.ContainsFunc(s.own, s.there)
		return
	}
	judged := slices.DeleteFunc(slices.Clone(s.own), func(name string) bool { return !s.uses.SignsProvider(name) })
	entrys = slices.DeleteFunc(entrys, func(name string) bool { return !s.uses.EntrySignsProvider(name) })
	switch {
	case len(judged) > 0:
		s.unsigned = !slices.ContainsFunc(judged, s.there)
	case slices.ContainsFunc(entrys, kept):
		s.entrys = true
	case len(entrys) > 0 && len(s.own) > 0:
		s.unsigned = true
		if len(s.lacking) == 0 {
			s.lacking, s.why = s.addressedOwn(), takenOver
		}
	default:
		s.entrys = !s.replacesLogin() || !keepsLogin(s.entry)
	}
}

// replaces reports whether name, of the entry's env, is a sign-in the agent's own
// stands in place of, there or not. AS ONE UNIT for a harness of one vendor, which
// may rank several (ANTHROPIC_API_KEY outranks a plan token, so the company's
// metered key would displace the agent's plan): every one it signs in by and,
// where it signs in to clouds, every credential ([signInName]), but the switch of
// a route the agent signs in on. By provider for a harness of many, whose other
// keys are for other models. And any credential the agent declares under the same
// name.
func (s agentSignIn) replaces(name string) bool {
	if s.profile.IsAddress(name) || !signInName(&s.profile, name) {
		return false
	}
	if s.declared[name] == notThere || slices.Contains(s.own, name) {
		return true
	}
	if s.profile.EnvSignIn {
		return s.uses.SameRoute(name, s.own)
	}
	return len(s.own) > 0 && (len(s.profile.SignInEnv) > 0 || s.profile.IsSignIn(name)) &&
		(s.unsigned || !s.uses.KeepsSwitch(name, s.own))
}

// replacesLogin reports whether the agent's own sign-in stands in place of the
// login its entry keeps, which is then kept out of the box: a sign-in's address
// comes from where it was configured, not from a file of the box. For a harness of many providers
// only where the agent sets that provider's address: elsewhere the login may be
// the one its model needs.
func (s agentSignIn) replacesLogin() bool {
	return s.unsigned || len(s.own) > 0 && !s.profile.EnvSignIn || len(s.addressedOwn()) > 0
}

// addressedOwn is each of the agent's own sign-ins that it also sets the address
// of, with those addresses.
func (s agentSignIn) addressedOwn() []string {
	var names []string
	for _, name := range s.own {
		if at := s.uses.AddressesOf(name); len(at) > 0 {
			names = append(append(names, name), at...)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// logLeftOut says that seat's run is not given its entry's sign-in where that may
// leave its model with none: where all the agent sets is what only an address
// beside it makes a sign-in (a routing header, say), and where the entry's login,
// on a harness whose one login may be of another vendor than the agent's, is left
// out. A run with none for certain is said already (sandbox_run_not_signed_in).
func (s agentSignIn) logLeftOut(ctx context.Context, seat string) {
	if s.unsigned || len(s.own) == 0 {
		return
	}
	if !s.profile.EnvSignIn {
		if !slices.ContainsFunc(s.own, s.uses.Certain) {
			names := append(s.addressedOwn(), s.own...)
			slices.Sort(names)
			log.WarnContext(ctx, "sandbox_entry_sign_in_left_out", "seat", seat, "provider_key", s.entry.Key(),
				"variables", slices.Compact(names),
				"detail", "the agent sets these variables, which count together as its own model sign-in, so the run "+
					"is not given the entry's; if they do not sign it in, set the agent's own key or token beside "+
					"them, or take out the address or what is beside it")
		}
		return
	}
	if !s.replacesLogin() || !keepsLogin(s.entry) {
		return
	}
	log.WarnContext(ctx, "sandbox_entry_login_left_out", "seat", seat, "provider_key", s.entry.Key(),
		"variables", s.addressedOwn(),
		"detail", "the agent sets these variables, an address of a model provider and its own sign-in there, so "+
			"the run is not handed the login its entry keeps, which may be used at that address; if the run's "+
			"model needs that login, take the address out of the agent's settings, or put the model's key in "+
			"the entry's env")
}

// keepsLogin reports whether entry's box login ([newExecutorRun]) is there: its
// files are named whether or not anybody has signed in.
func keepsLogin(entry *harness.Provider) bool {
	return slices.ContainsFunc(slices.Collect(maps.Values(newExecutorRun(entry).files())), func(source string) bool {
		_, err := os.Stat(source)
		return err == nil
	})
}

// agentSignInNow is declared, the layers a launch of seat under c on agent sets
// ([declaredEnv]), held to now, the RUNNING company, where the agent's own
// address or sign-in differs in its text there.
//
// A FIRST LAUNCH ENDS before its box, as for a re-routed entry ([entryNow]). A
// RESUMED TURN'S RELAUNCH GOES ON, since what the turn holds would be lost, with
// the agent's address and sign-in both as now declares them, or, where now
// declares no sign-in of the agent's, with neither: the entry's own, at its own
// address.
func (e *Engine) agentSignInNow(ctx context.Context, c, now *Company, seat *org.Role, agent *harness.Provider,
	declared map[string]declaredLayer, resumed bool) (map[string]declaredLayer, error) {

	if now == nil || now == c || now.Org == nil {
		return declared, nil
	}
	handle := seat.Handle()
	before, after := signInLayers(c, handle, agent, declared), map[string]declaredLayer(nil)
	if holder := now.Org.AgentSeatByHandle(handle); holder != nil {
		after = signInLayers(now, handle, agent, e.declaredNow(now, holder))
	}
	if maps.EqualFunc(before, after, func(a, b declaredLayer) bool { return a.value == b.value }) {
		return declared, nil
	}
	if !resumed {
		return nil, fmt.Errorf("the agent's own settings for where its model's calls go or what signs them in " +
			"(role.sandbox) were changed while the run waited to start: its next attempt starts with them as they are now")
	}
	held := maps.Clone(declared)
	maps.DeleteFunc(held, func(name string, _ declaredLayer) bool { _, part := before[name]; return part })
	with := "the entry's sign-in, at the entry's address"
	if len(readSignIns(agent, layerTexts(after)).Own()) > 0 {
		maps.Copy(held, after)
		with = "the agent's own address and sign-in as they are now"
	}
	log.WarnContext(ctx, "sandbox_relaunch_on_a_changed_sign_in", "seat", handle, "provider_key", agent.Key(),
		"detail", "the agent's own settings for where its model's calls go or what signs them in were changed "+
			"while the resumed turn's next run waited to start; the run starts with "+with)
	return held, nil
}

// signInLayers is what of layers, the ones handle's agent sets under c, says
// where its harness's calls go or signs it in ([harnessprofile.SignIns]).
func signInLayers(c *Company, handle string, agent *harness.Provider,
	layers map[string]declaredLayer) map[string]declaredLayer {

	own := harnessLayers(c, handle, layers)
	uses := readSignIns(agent, layerTexts(own))
	names := append(uses.Addresses(), uses.Own()...)
	maps.DeleteFunc(own, func(name string, _ declaredLayer) bool { return !slices.Contains(names, name) })
	return own
}

// harnessLayers is layers less the facts the engine sets, and less any that hands
// a tool one of the agent's own vendor credentials, never a sign-in.
func harnessLayers(c *Company, handle string, layers map[string]declaredLayer) map[string]declaredLayer {
	tools := map[string]string{}
	if c.Config != nil {
		tools = c.Config.SeatCredentialVariables(handle)
	}
	own := maps.Clone(layers)
	maps.DeleteFunc(own, func(_ string, l declaredLayer) bool { return l.fact || namesAny(l.value, tools) })
	return own
}

// layerTexts is each layer's text as it is written.
func layerTexts(layers map[string]declaredLayer) map[string]string {
	texts := make(map[string]string, len(layers))
	for name, l := range layers {
		texts[name] = l.value
	}
	return texts
}

// namesAny reports whether value references one of variables.
func namesAny(value string, variables map[string]string) bool {
	return slices.ContainsFunc(envref.Names(value), func(name string) bool { return variables[name] != "" })
}

// declaredNow is [declaredEnv] of seat as c, the company it is of, configures it.
func (e *Engine) declaredNow(c *Company, seat *org.Role) map[string]declaredLayer {
	return declaredEnv(seat, seat.Sandbox, c.defaultSetup(), e.boxDefaults(c.Config, seat.Handle()))
}

// defaultSetup is the company's provider-wide setup steps, none for a company
// with no catalogue.
func (c *Company) defaultSetup() []sandbox.SetupStep {
	if c.catalogue == nil {
		return nil
	}
	return c.catalogue.DefaultSetup()
}
