package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A RUN SIGNS IN ONLY AT THE ADDRESS THAT SIGN-IN WAS CONFIGURED WITH. An agent
// may set where its harness's calls go, what signs them in, or both; its entry
// (providers.llm) has its own of each. WHETHER THE AGENT SIGNS IN ITSELF IS
// DECIDED BY WHAT IT DECLARES, never by what resolved ([ownSignIns]), and a
// launch keeps to one revision's settings ([Engine.agentSignInNow]).

// notThere stands for the value of a name the agent declares and nothing
// resolved, wherever names are judged. It never reaches a box.
const notThere = "${}"

// ownSignIns is the names among declared, an agent's variables each to its text
// or its value, that sign entry's harness in as the agent itself, sorted: those
// the harness signs in by for that entry ([harness.Provider.CredentialEnvNames]).
// A harness that signs in by any credential-named variable
// ([harnessprofile.Profile.EnvSignIn]) names no list, and a tool's token (npm's)
// is no sign-in, so there it is also each one of a vendor the agent sets an
// address of ([addressed]). A blank one signs nothing in.
func ownSignIns(entry *harness.Provider, declared map[string]string) []string {
	profile := entry.Profile()
	names, routes := entry.CredentialEnvNames(), profile.RouteEnv(declared)
	return slices.DeleteFunc(slices.Sorted(maps.Keys(declared)), func(name string) bool {
		return strings.TrimSpace(declared[name]) == "" || !slices.Contains(names, name) &&
			(!profile.EnvSignIn || !harnessprofile.IsCredentialName(name) || !addressed(&profile, routes, name))
	})
}

// addressed reports whether one of routes, the addresses an agent sets, is one
// its credential name is sent to: any of them, or, for a harness of many vendors
// ([harnessprofile.Profile.EnvSignIn]), one of the same vendor, by the word both
// names begin with (OPENAI_API_KEY and OPENAI_BASE_URL).
func addressed(profile *harnessprofile.Profile, routes []string, name string) bool {
	return slices.ContainsFunc(routes, func(route string) bool {
		return !profile.EnvSignIn || vendorWord(route) == vendorWord(name)
	})
}

// vendorWord is the word a variable's name begins with.
func vendorWord(name string) string {
	word, _, _ := strings.Cut(name, "_")
	return word
}

// agentSignIn is an agent's own part of how a run on entry signs in.
type agentSignIn struct {
	entry    *harness.Provider
	declared map[string]string
	routes   []string

	// own is the names the agent signs the harness in by ([ownSignIns]), and
	// lacking what it declares of them and of their addresses that resolved to
	// nothing.
	own, lacking []string

	// unsigned is whether the run starts with no sign-in: every one of own
	// resolved to nothing, or the address they are for did.
	unsigned bool
}

// agentSignInOf judges values, what an agent's variables resolved to, and
// absent, the names of those that resolved to nothing, each to whether it may
// (optional_keys). ONE THAT MAY counts as not declared, so the entry's sign-in
// is used in its place, unless the agent sets the address it is for: that
// address is never the entry's sign-in's.
func agentSignInOf(entry *harness.Provider, values map[string]string, absent map[string]bool) agentSignIn {
	profile := entry.Profile()
	s := agentSignIn{entry: entry, declared: map[string]string{}}
	maps.Copy(s.declared, values)
	for name, optional := range absent {
		if !optional {
			s.declared[name] = notThere
		}
	}
	s.routes = profile.RouteEnv(s.declared)
	for name, optional := range absent {
		if optional && len(profile.RouteEnv(map[string]string{name: notThere})) == 0 &&
			addressed(&profile, s.routes, name) {
			s.declared[name] = notThere
		}
	}
	s.own = ownSignIns(entry, s.declared)
	signed := false
	for _, name := range s.own {
		if s.declared[name] == notThere {
			s.lacking = append(s.lacking, name)
		} else {
			signed = true
		}
	}
	s.unsigned = len(s.own) > 0 && !signed
	for _, route := range s.routes {
		if s.declared[route] == notThere && !slices.Contains(s.lacking, route) &&
			slices.ContainsFunc(s.own, func(name string) bool {
				return addressed(&profile, []string{route}, name)
			}) {
			s.lacking, s.unsigned = append(s.lacking, route), true
		}
	}
	return s
}

// replaces reports whether name, of the entry's env, is a sign-in the agent's own
// stands in place of, there or not. AS ONE UNIT where a harness ranks several
// (ANTHROPIC_API_KEY outranks a plan token, so the company's metered key would
// displace the agent's plan): every one the harness signs in by and, where its
// profile lists sign-ins beyond token and key, every credential
// ([entrySignInName]). By vendor for a harness of many, whose other keys are for
// other models. And any credential the agent declares under the same name.
func (s agentSignIn) replaces(name string) bool {
	profile := s.entry.Profile()
	if !entrySignInName(s.entry, name) {
		return false
	}
	if s.declared[name] == notThere || slices.Contains(s.own, name) {
		return true
	}
	if profile.EnvSignIn {
		return slices.ContainsFunc(s.own, func(own string) bool {
			return vendorWord(own) == vendorWord(name) && addressed(&profile, s.routes, own)
		})
	}
	return len(s.own) > 0 && (len(profile.SignInEnv) > 0 || slices.Contains(s.entry.CredentialEnvNames(), name))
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
	if len(ownSignIns(agent, layerTexts(after))) > 0 {
		maps.Copy(held, after)
		with = "the agent's own address and sign-in as they are now"
	}
	log.WarnContext(ctx, "sandbox_relaunch_on_a_changed_sign_in", "seat", handle, "provider_key", agent.Key(),
		"detail", "the agent's own settings for where its model's calls go or what signs them in were changed "+
			"while the resumed turn's next run waited to start; the run starts with "+with)
	return held, nil
}

// signInLayers is what of layers, the ones handle's agent sets under c, says
// where its harness's calls go or signs it in: its address variables
// ([harnessprofile.Profile.RouteEnv]) and [ownSignIns], less any that hands a
// tool one of the agent's own vendor credentials, never a sign-in.
func signInLayers(c *Company, handle string, agent *harness.Provider,
	layers map[string]declaredLayer) map[string]declaredLayer {

	tools := map[string]string{}
	if c.Config != nil {
		tools = c.Config.SeatCredentialVariables(handle)
	}
	own := maps.Clone(layers)
	maps.DeleteFunc(own, func(_ string, l declaredLayer) bool { return l.fact || namesAny(l.value, tools) })
	texts := layerTexts(own)
	profile := agent.Profile()
	names := append(profile.RouteEnv(texts), ownSignIns(agent, texts)...)
	maps.DeleteFunc(own, func(name string, _ declaredLayer) bool { return !slices.Contains(names, name) })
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
