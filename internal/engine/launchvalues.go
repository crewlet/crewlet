package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	awsint "github.com/crewlet/crewlet/internal/aws"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/tools"
)

// launchReadBound is how long one launch waits for the credentials its box is
// given ([sandbox.LaunchRequest.Given]), whatever number it issues: the launch
// holds its box's share of the node's memory meanwhile. The longest bound an
// issuer gives ONE request of its own (AWS's, over Google's and GitHub's), so a
// vendor asked once is cut off no sooner than its own client would leave it; an
// issue of several requests, or one asked again, shares it. They are issued
// side by side, so a slow one takes no other's time. One not issued by then is
// withheld as not answered in time, and the launch goes on.
const launchReadBound = awsint.ClientTimeout

// launchValues is how one launch reads its seat's values: the seat's
// resolution, with what the seat may no longer have hidden from it, and what
// the values that resolve to nothing are waiting for.
type launchValues struct {
	env  *config.Resolver
	mint *seatMint

	// declared is the layers the launch's environment resolves ([declaredEnv]).
	declared map[string]declaredLayer
}

// launchValues is a launch of seat under c, read right before its box is made,
// when the company running is now; declared is the layers its environment
// resolves ([declaredEnv], [Engine.agentSignInNow]).
//
// WHICH NAMES IS c'S TO SAY, the company the rest of the launch was built from,
// or its instructions would name a server its box lacks. WHAT EACH HOLDS IS THE
// RUNNING COMPANY'S: a token is issued as that company connects the seat, and a
// variable the seat's launch would no longer read under it was withdrawn during
// the wait, and is withheld.
//
// THE CREDENTIALS IT ISSUES ARE ISSUED HERE, side by side and within
// [launchReadBound], so every later read of the resolution finds them settled
// and none is asked for under that bound's end.
func (e *Engine) launchValues(ctx context.Context, c, now *Company, seat *org.Role, settings *org.RoleSandbox,
	defaults []sandbox.SetupStep, boxDefaults []seataccess.BoxDefault,
	declared map[string]declaredLayer) launchValues {

	if c == nil {
		return launchValues{env: e.resolver(), declared: declared}
	}
	names := launchNames(c, seat, settings, defaults, boxDefaults, declared)
	holder := seat
	var withdrawn map[string]string
	var moved map[string]bool
	if now == nil || now.Org == nil || now == c {
		now = c
	} else {
		holder = now.Org.AgentSeatByHandle(seat.Handle())
		kept := e.namesNow(now, holder)
		moved = movedServers(c, now, seat, holder)
		for name := range names {
			if !kept[name] {
				if withdrawn == nil {
					withdrawn = map[string]string{}
				}
				withdrawn[name] = ""
			}
		}
	}
	bounded, cancel := context.WithTimeout(ctx, launchReadBound)
	defer cancel()
	env, tokens := e.seatResolver(bounded, now, holder, runTokenLife)
	var issuing sync.WaitGroup
	for t := tokens; t != nil; t = t.next {
		if _, gone := withdrawn[t.name]; names[t.name] && !gone {
			issuing.Go(func() { t.Lookup(t.name) })
		}
	}
	issuing.Wait()
	if withdrawn != nil {
		// ANSWERED WITH NOTHING, in front of every source: a value the store or
		// the environment still holds under the name is not the seat's either.
		env = env.Trying(withdrawn)
	}
	return launchValues{env: env, mint: &seatMint{kinds: e.mintedFor(now, seat.Handle()), token: tokens,
		withdrawn: withdrawn, moved: moved}, declared: declared}
}

// namesNow is [launchNames] of seat as c configures it, none for a seat c does
// not have.
func (e *Engine) namesNow(c *Company, seat *org.Role) map[string]bool {
	if seat == nil {
		return nil
	}
	return launchNames(c, seat, seat.Sandbox, c.defaultSetup(), e.boxDefaults(c.Config, seat.Handle()),
		e.declaredNow(c, seat))
}

// movedServers is each tool server of c that the running company, now, reaches
// otherwise or no longer has: at another url, by another command, or, for one
// the box runs, with other settings, holder's own among them (nil for a seat
// now does not have). A value of now's is never handed to the server c names.
func movedServers(c, now *Company, seat, holder *org.Role) map[string]bool {
	reached := func(c *Company, seat *org.Role) map[string][]string {
		out := make(map[string][]string, len(c.Config.MCPServers))
		for i := range c.Config.MCPServers {
			server := &c.Config.MCPServers[i]
			how := append([]string{string(server.Kind()), server.URL, server.Command}, server.Args...)
			if server.Kind() != config.TransportHTTP {
				env := maps.Clone(server.Env)
				if env == nil {
					env = map[string]string{}
				}
				if seat != nil {
					maps.Copy(env, seat.MCPEnv[server.Name])
				}
				for _, key := range slices.Sorted(maps.Keys(env)) {
					how = append(how, key+"="+env[key])
				}
			}
			out[server.Name] = how
		}
		return out
	}
	then, current := reached(c, seat), reached(now, holder)
	moved := map[string]bool{}
	for name, how := range then {
		if !slices.Equal(how, current[name]) {
			moved[name] = true
		}
	}
	return moved
}

// launchNames is every variable a launch of seat under c reads: its
// environment's (declared), its setup files', the integrations' and its box's own
// servers', each asked of the rule that resolves it, over a source that only
// notes what it is asked.
func launchNames(c *Company, seat *org.Role, settings *org.RoleSandbox, defaults []sandbox.SetupStep,
	boxDefaults []seataccess.BoxDefault, merged map[string]declaredLayer) map[string]bool {

	names := namesRead{}
	env := config.NewResolver(names)
	resolvedValues(env, merged)
	setup := boxSetup(defaults, settings)
	for _, step := range setup {
		for _, body := range step.Files {
			secrets.ReadContent(body, env.LookupOK)
		}
	}
	for _, d := range boxDefaults {
		if _, set := merged[d.Env]; !set || d.Credential {
			env.Missing(d.Value)
		}
	}
	for _, d := range suppliedFiles(setup, boxDefaults) {
		secrets.ReadContent(d.File.Ref, env.LookupOK)
	}
	if settings == nil {
		return names
	}
	for _, name := range settings.MCP.Servers {
		for i := range c.Config.MCPServers {
			server := &c.Config.MCPServers[i]
			if server.Name == name && boxHolds(server, seat) == nil {
				// Only for the names it asks of env: its answer, over a source
				// holding nothing, is that all of them are missing.
				_, _ = resolveServer(server, seat.Handle(), "", seat.MCPEnv[name], env, nil)
			}
		}
	}
	return names
}

// namesRead is a [config.Source] holding nothing, which notes every name it is
// asked for.
type namesRead map[string]bool

// Lookup implements [config.Source].
func (n namesRead) Lookup(name string) (string, bool) {
	n[name] = true
	return "", false
}

// entryNow is the entry a launch of c on agent signs its run in with: agent as
// now, the RUNNING company, has it, its whole environment from that revision.
//
// ONE TAKEN OUT OR RE-ROUTED MEANWHILE ENDS THE LAUNCH before its box
// ([harness.Provider.SameEntry]): a new key belongs to a route this launch's
// model, login and session were not chosen for. Nothing is misconfigured, so no
// [sandbox.Why] classes it: the next attempt picks from the new entries.
//
// NOT A RESUMED TURN'S RELAUNCH, which goes on under agent whole: failing past
// its record, it would end the run and a person's answer the turn holds. A run
// refused on the old key is carried on under the entry as it is then
// ([Engine.signInReplaced]). A key of the agent's own whose VALUE alone was
// replaced for the new route goes to the old one: nothing keeps a value to
// compare, and its settings read the same.
func entryNow(ctx context.Context, c, now *Company, agent *harness.Provider,
	resumed bool) (*harness.Provider, error) {

	if now == nil || now == c {
		return agent, nil
	}
	happened := "was taken out of the company's configuration"
	if now.Models != nil {
		if provider, ok := now.Models.Provider(agent.Key()); ok {
			entry, isHarness := provider.(*harness.Provider)
			if isHarness && agent.SameEntry(entry) {
				return entry, nil
			}
			happened = "was changed to another harness, sign-in or route"
		}
	}
	if !resumed {
		return nil, fmt.Errorf("the entry providers.llm.%s %s while the run waited to start: "+
			"its next attempt picks from the entries as they are now", agent.Key(), happened)
	}
	log.WarnContext(ctx, "sandbox_relaunch_on_a_replaced_entry", "provider_key", agent.Key(),
		"detail", "the entry "+happened+" while the resumed turn's next run waited to start; the run "+
			"starts on the entry as its turn had it, so what the turn holds is not lost")
	return agent, nil
}

// launchGiven is what the box of a launch of seat on agent under c is given
// ([sandbox.LaunchRequest.Given]); surface is the seat's tools, which say how
// many the box's own servers list, and resumed is whether a resumed turn makes
// the launch ([entryNow]).
//
// A RUN ENVIRONMENT THAT DOES NOT RESOLVE IS SAID AND NOT REFUSED. This run is
// the turn's executor itself: refused, the phase fails and the turn with it
// (internal/agent/turn), so every message the seat could answer through its
// bridge would fail for a code-host token a pass may mint in a minute, the
// reason a seat's mailbox does not wait for a tool server held back for its
// credential (toolcredentials.go). The run starts without what is missing, and
// the line says why it is.
func (e *Engine) launchGiven(ctx context.Context, c *Company, seat *org.Role, agent *harness.Provider,
	surface *tools.Surface, resumed bool) (sandbox.Given, error) {

	// ONE RUNNING COMPANY FOR THE WHOLE READ, though an apply lands during it.
	now := e.Company()
	entry, err := entryNow(ctx, c, now, agent, resumed)
	if err != nil {
		return sandbox.Given{}, err
	}
	handle, settings := seat.Handle(), seatSandbox(c, seat.Handle())
	defaults, boxDefaults := c.catalogue.DefaultSetup(), e.boxDefaults(c.Config, seat.Handle())
	declared, err := e.agentSignInNow(ctx, c, now, seat, agent,
		declaredEnv(seat, settings, defaults, boxDefaults), resumed)
	if err != nil {
		return sandbox.Given{}, err
	}
	values := e.launchValues(ctx, c, now, seat, settings, defaults, boxDefaults, declared)

	own := e.runEnvironment(ctx, c, seat, settings, defaults, boxDefaults, values)
	own.logGap(ctx, handle, "the run starts without them")
	own.logFacts(ctx, handle)
	run := newExecutorEnv(entry, own)
	if len(run.withheld) > 0 {
		log.WarnContext(ctx, "sandbox_credential_withheld", "seat", handle, "variables", run.withheld,
			"detail", "the run's harness signs in by these names, so the agent's own integration "+
				"credentials are not put there: run the seat's executor on an entry that signs in by another name")
	}
	signIn := string(entry.SignInID())
	if run.signIn.unsigned {
		signIn = sandbox.NoSignIn
		log.WarnContext(ctx, "sandbox_run_not_signed_in", "seat", handle, "provider_key", entry.Key(),
			"variables", run.signIn.lacking,
			"detail", "the agent sets its own model sign-in in role.sandbox and these variables of it resolved to "+
				"nothing, so the run starts signed in to no model; the entry's own sign-in is not used in its place")
	}
	// THE SEAT'S OWN SERVERS, which the bridge joins once the job has a name:
	// a scoped MCP server is a credential the box holds, and the bridge is the
	// seat's engine-side surface (its colleagues, its channels, its memory,
	// its submission).
	var servers map[string]sandbox.MCPServer
	if settings != nil {
		servers = e.boxServers(ctx, c, seat, settings, values)
	}
	return sandbox.Given{
		Env: run.env, Setup: own.setup, HomePaths: run.homePaths,
		MCPServers: servers, MCPTools: boxServersListed(surface, servers),
		// WHAT OF IT IS A CREDENTIAL, which only this side can tell.
		Secrets: launchSecrets(entry, own, run.env),
		// AND WHAT THE RUN SIGNS IN AS, of the entry whose credentials these are.
		SignInID: signIn,
	}, nil
}
