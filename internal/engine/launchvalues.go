package engine

import (
	"context"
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

// launchReadBound is how long one launch's whole read of what its box is given
// may take ([sandbox.LaunchRequest.Given]), whatever number of credentials it
// issues: the launch holds its box's share of the node's memory meanwhile. The
// longest bound an issuer gives one request of its own (AWS's, over Google's
// and GitHub's), so no vendor is cut off sooner than its own client would
// leave it; the credentials are issued side by side, so a slow one takes no
// other's time. One not issued by then is withheld with its reason, and the
// launch goes on.
const launchReadBound = awsint.ClientTimeout

// launchValues is how one launch reads its seat's values: the seat's
// resolution, with what the seat may no longer have hidden from it, and what
// the values that resolve to nothing are waiting for.
type launchValues struct {
	env  *config.Resolver
	mint *seatMint
}

// launchValues is a launch of seat under c, read NOW, after the launch's waits.
//
// WHICH NAMES IS c'S TO SAY, the company the rest of the launch was built from,
// or its instructions would name a server its box lacks. WHAT EACH HOLDS IS THE
// RUNNING COMPANY'S: a token is issued as that company connects the seat, and a
// variable the seat's launch would no longer read under it was withdrawn during
// the wait, and is withheld.
//
// THE CREDENTIALS IT ISSUES ARE ISSUED HERE, side by side and until ctx ends,
// so every later read of the resolution finds them settled.
func (e *Engine) launchValues(ctx context.Context, c *Company, seat *org.Role, settings *org.RoleSandbox,
	defaults []sandbox.SetupStep, boxDefaults []seataccess.BoxDefault) launchValues {

	if c == nil {
		return launchValues{env: e.resolver()}
	}
	names := launchNames(c, seat, settings, defaults, boxDefaults)
	now, holder := e.Company(), seat
	var withdrawn map[string]string
	if now == nil || now.Org == nil || now == c {
		now = c
	} else {
		holder = now.Org.AgentSeatByHandle(seat.Handle())
		kept := e.namesNow(now, holder)
		for name := range names {
			if !kept[name] {
				if withdrawn == nil {
					withdrawn = map[string]string{}
				}
				withdrawn[name] = ""
			}
		}
	}
	env, tokens := e.seatResolver(ctx, now, holder, runTokenLife)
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
		withdrawn: withdrawn}}
}

// namesNow is [launchNames] of seat as c configures it, none for a seat c does
// not have.
func (e *Engine) namesNow(c *Company, seat *org.Role) map[string]bool {
	if seat == nil {
		return nil
	}
	var defaults []sandbox.SetupStep
	if c.catalogue != nil {
		defaults = c.catalogue.DefaultSetup()
	}
	return launchNames(c, seat, seat.Sandbox, defaults, e.boxDefaults(c.Config, seat.Handle()))
}

// launchNames is every variable a launch of seat under c reads: its
// environment's, its setup files', the integrations' and its box's own
// servers', each asked of the rule that resolves it, over a source that only
// notes what it is asked.
func launchNames(c *Company, seat *org.Role, settings *org.RoleSandbox, defaults []sandbox.SetupStep,
	boxDefaults []seataccess.BoxDefault) map[string]bool {

	names := namesRead{}
	env := config.NewResolver(names)
	merged := declaredEnv(seat, settings, defaults, boxDefaults)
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

// launchGiven is what the box of a launch of seat on agent under c is given
// ([sandbox.LaunchRequest.Given]), within [launchReadBound]; surface is the
// seat's tools, which say how many the box's own servers list.
//
// A RUN ENVIRONMENT THAT DOES NOT RESOLVE IS SAID AND NOT REFUSED. This run is
// the turn's executor itself: refused, the phase fails and the turn with it
// (internal/agent/turn), so every message the seat could answer through its
// bridge would fail for a code-host token a pass may mint in a minute, the
// reason a seat's mailbox does not wait for a tool server held back for its
// credential (toolcredentials.go). The run starts without what is missing, and
// the line says why it is.
func (e *Engine) launchGiven(ctx context.Context, c *Company, seat *org.Role, agent *harness.Provider,
	surface *tools.Surface) sandbox.Given {

	ctx, cancel := context.WithTimeout(ctx, launchReadBound)
	defer cancel()
	handle, settings := seat.Handle(), seatSandbox(c, seat.Handle())
	defaults, boxDefaults := c.catalogue.DefaultSetup(), e.boxDefaults(c.Config, seat.Handle())
	values := e.launchValues(ctx, c, seat, settings, defaults, boxDefaults)

	own := e.runEnvironment(ctx, c, seat, settings, defaults, boxDefaults, values)
	own.logGap(ctx, handle, "the run starts without them")
	own.logFacts(ctx, handle)
	run := newExecutorEnv(agent, own)
	if len(run.withheld) > 0 {
		log.WarnContext(ctx, "sandbox_credential_withheld", "seat", handle, "variables", run.withheld,
			"detail", "the run's harness signs in by these names, so the agent's own integration "+
				"credentials are not put there: run the seat's executor on an entry that signs in by another name")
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
		Secrets: launchSecrets(agent, own, run.env),
	}
}
